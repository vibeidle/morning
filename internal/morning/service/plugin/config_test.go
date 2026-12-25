package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func configurableBundle(name, version string) model.PluginBundle {
	return model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        name,
			Version:     version,
			Description: "Configurable fixture",
			Config:      jsontext.Value(`{"endpoint":"http://default","token":""}`),
			ConfigSchema: jsontext.Value(`{
				"type": "object",
				"properties": {
					"endpoint": { "type": "string" },
					"token": { "type": "string", "writeOnly": true },
					"skip": { "type": "boolean" }
				},
				"additionalProperties": false
			}`),
			Tools: map[string]model.PluginTool{
				"inspect": {
					Description:  "Return effective runtime config",
					Script:       "inspect.js",
					ReadOnly:     true,
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
			Hooks: map[string]model.PluginHook{
				model.HookPrepare: {Script: "prepare.js"},
			},
		},
		Files: map[string][]byte{
			"inspect.js": []byte(`export default () => ({ config: morning.context.config })`),
			"prepare.js": []byte(`export default () => ({ appendInstructions: "cfg:" + morning.context.config.endpoint + ":" + morning.context.config.token })`),
		},
	}
}

func TestPluginConfigSchemaValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*model.PluginBundle)
		valid  bool
	}{
		{
			name: "valid configSchema and defaults",
			change: func(b *model.PluginBundle) {
				b.Manifest.Config = jsontext.Value(`{"endpoint":"http://default","token":""}`)
				b.Manifest.ConfigSchema = jsontext.Value(`{"type":"object","properties":{"endpoint":{"type":"string"},"token":{"type":"string","writeOnly":true}}}`)
			},
			valid: true,
		},
		{
			name: "non-object configSchema rejected",
			change: func(b *model.PluginBundle) {
				b.Manifest.ConfigSchema = jsontext.Value(`true`)
			},
			valid: false,
		},
		{
			name: "non-object root type rejected",
			change: func(b *model.PluginBundle) {
				b.Manifest.ConfigSchema = jsontext.Value(`{"type":"string"}`)
			},
			valid: false,
		},
		{
			name: "invalid json schema rejected",
			change: func(b *model.PluginBundle) {
				b.Manifest.ConfigSchema = jsontext.Value(`{"type":"not-a-type"}`)
			},
			valid: false,
		},
		{
			name: "defaults violating configSchema rejected",
			change: func(b *model.PluginBundle) {
				b.Manifest.Config = jsontext.Value(`{"endpoint":123}`)
				b.Manifest.ConfigSchema = jsontext.Value(`{"type":"object","properties":{"endpoint":{"type":"string"}}}`)
			},
			valid: false,
		},
		{
			name: "config without configSchema accepted",
			change: func(b *model.PluginBundle) {
				b.Manifest.Config = jsontext.Value(`{"endpoint":"http://default"}`)
				b.Manifest.ConfigSchema = nil
			},
			valid: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := todoBundle()
			tc.change(&b)
			err := Validate(b)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, err=%v", tc.valid, err)
			}
		})
	}
}

func TestPluginConfigLifecycleMaskingAndPersistence(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "local-cfg"
		const secret = "sk-secret-value-123456"
		maskedSecret := model.MaskKey(secret)

		f := setup(t, h)
		install(t, f, configurableBundle(pkg, "1.0.0"))
		install(t, f, todoBundle())

		if _, err := f.service.GetConfig(f.ctx, "local.missing"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing package err = %v, want ErrNotFound", err)
		}
		if _, err := f.service.GetConfig(f.ctx, "local-todo"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("non-configurable package err = %v, want ErrInvalidArgument", err)
		}

		managed, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		cfgIdx := slices.IndexFunc(managed, func(p model.PluginSummary) bool { return p.Name == pkg })
		todoIdx := slices.IndexFunc(managed, func(p model.PluginSummary) bool { return p.Name == "local-todo" })
		if cfgIdx < 0 || !managed[cfgIdx].Configurable {
			t.Fatalf("expected %s configurable=true in ManagementList: %+v", pkg, managed)
		}
		if todoIdx < 0 || managed[todoIdx].Configurable {
			t.Fatalf("expected local-todo configurable=false in ManagementList: %+v", managed)
		}

		initial, err := f.service.GetConfig(f.ctx, pkg)
		if err != nil {
			t.Fatal(err)
		}
		if initial.Overridden || initial.Name != pkg {
			t.Fatalf("initial config unexpected: %+v", initial)
		}

		updated, err := f.service.SetConfig(f.ctx, pkg, jsontext.Value(`{"endpoint":"http://custom","token":"`+secret+`","skip":true}`), false)
		if err != nil {
			t.Fatal(err)
		}
		if !updated.Overridden || strings.Contains(string(updated.Config), secret) || !strings.Contains(string(updated.Config), maskedSecret) {
			t.Fatalf("updated config must mask secret: %+v", updated)
		}

		got, err := f.service.GetConfig(f.ctx, pkg)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Overridden || strings.Contains(string(got.Config), secret) || !strings.Contains(string(got.Config), maskedSecret) {
			t.Fatalf("GET config leaked or missed mask: %+v", got)
		}

		if _, err := f.service.SetConfig(f.ctx, pkg, jsontext.Value(`{"endpoint":123}`), false); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("schema violation err = %v, want ErrInvalidArgument", err)
		}
		if _, err := f.service.SetConfig(f.ctx, pkg, jsontext.Value(`{"endpoint":"http://bad"}`), true); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("reset with config err = %v, want ErrInvalidArgument", err)
		}

		second, err := f.service.SetConfig(f.ctx, pkg, jsontext.Value(`{"endpoint":"http://custom-2","token":"`+maskedSecret+`","skip":true}`), false)
		if err != nil {
			t.Fatal(err)
		}
		if !second.Overridden || strings.Contains(string(second.Config), secret) || !strings.Contains(string(second.Config), maskedSecret) {
			t.Fatalf("second PUT response unexpected: %+v", second)
		}

		if err := f.service.SetEnabled(f.ctx, pkg, false); err != nil {
			t.Fatal(err)
		}
		if err := f.service.SetEnabled(f.ctx, pkg, true); err != nil {
			t.Fatal(err)
		}
		install(t, f, configurableBundle(pkg, "2.0.0"))

		res, err := f.catalog.Call(f.ctx, pkg+".inspect", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		var inspected struct {
			Config struct {
				Endpoint string `json:"endpoint"`
				Token    string `json:"token"`
				Skip     bool   `json:"skip"`
			} `json:"config"`
		}
		if err := json.Unmarshal([]byte(res), &inspected); err != nil {
			t.Fatal(err)
		}
		if inspected.Config.Endpoint != "http://custom-2" || inspected.Config.Token != secret || !inspected.Config.Skip {
			t.Fatalf("runtime config after second PUT + toggle + reinstall = %+v", inspected.Config)
		}

		hookReq, err := f.service.AgentHooks(true).Prepare(f.ctx, llm.Request{Instructions: "base"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(hookReq.Instructions, "cfg:http://custom-2:"+secret) {
			t.Fatalf("hook did not receive effective config: %q", hookReq.Instructions)
		}

		omittedRes, err := f.service.SetConfig(f.ctx, pkg, jsontext.Value(`{"endpoint":"http://custom-3","skip":false}`), false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(omittedRes.Config), maskedSecret) {
			t.Fatalf("omitting writeOnly key should retain previous secret: %s", omittedRes.Config)
		}

		resetRes, err := f.service.SetConfig(f.ctx, pkg, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if resetRes.Overridden || !strings.Contains(string(resetRes.Config), `"endpoint":"http://default"`) {
			t.Fatalf("reset response unexpected: %+v", resetRes)
		}

		afterReset, err := f.catalog.Call(f.ctx, pkg+".inspect", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(afterReset, secret) || !strings.Contains(afterReset, `"endpoint":"http://default"`) {
			t.Fatalf("runtime config after reset unexpected: %s", afterReset)
		}
	})
}

func TestBuiltinPluginConfigPersistsAcrossInitialize(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		manifest := `{"name":"builtin-cfg","version":"1.0.0","description":"Builtin cfg","config":{"mode":"default"},"configSchema":{"type":"object","properties":{"mode":{"type":"string"},"secret":{"type":"string","writeOnly":true}}},"tools":{"read":{"description":"Read","script":"read.js","readOnly":true,"inputSchema":{"type":"object"},"outputSchema":{"type":"object"}}}}`
		f.service.SetBuiltinFS(fstest.MapFS{
			"builtin-cfg/plugin.json": {Data: []byte(manifest)},
			"builtin-cfg/read.js":     {Data: []byte(`export default () => ({ config: morning.context.config })`)},
		})
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}
		const secret = "builtin-secret-999999"
		updated, err := f.service.SetConfig(f.ctx, "builtin-cfg", jsontext.Value(`{"mode":"custom","secret":"`+secret+`"}`), false)
		if err != nil {
			t.Fatal(err)
		}
		if !updated.Overridden || strings.Contains(string(updated.Config), secret) {
			t.Fatalf("builtin config update unexpected: %+v", updated)
		}
		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatal(err)
		}
		out, err := f.catalog.Call(f.ctx, "builtin-cfg.read", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, `"mode":"custom"`) || !strings.Contains(out, secret) {
			t.Fatalf("builtin config lost after Initialize: %s", out)
		}
	})
}
