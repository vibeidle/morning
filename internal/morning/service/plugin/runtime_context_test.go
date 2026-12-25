package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stdruntime "runtime"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestRuntimeContextOSArchAndExecGatedHomeDir(t *testing.T) {
	wantHome := t.TempDir()
	t.Setenv("HOME", wantHome)
	t.Setenv("USERPROFILE", wantHome)
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const (
			execPkg      = "local-ctx-exec"
			execPlainCfg = "local-ctx-exec-nocfg"
			plainPkg     = "local-ctx-plain"
			secret       = "ctx-secret-token-value"
		)
		f := setup(t, h)

		inspectJS := []byte(`export default () => ({
			os: morning.context.os,
			arch: morning.context.arch,
			homeDir: morning.context.homeDir ?? null,
			homeDirType: typeof morning.context.homeDir,
			hasHomeDir: "homeDir" in morning.context,
		})`)

		execBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        execPkg,
				Description: "Plugin with exec permission",
				Version:     "1.0.0",
				Permissions: []string{model.PluginPermExec},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"apiKey": { "type": "string", "writeOnly": true }
					}
				}`),
				Config: jsontext.Value(`{"apiKey":"` + secret + `"}`),
				Tools: map[string]model.PluginTool{
					"inspect": {
						Description:  "Inspect runtime context",
						Script:       "inspect.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"inspect.js": inspectJS,
			},
		}

		plainBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        plainPkg,
				Description: "Plugin without exec permission",
				Version:     "1.0.0",
				Tools: map[string]model.PluginTool{
					"inspect": {
						Description:  "Inspect runtime context",
						Script:       "inspect.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"delegate": {
						Description:  "Call exec plugin across package boundary",
						Script:       "delegate.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"inspect.js":  inspectJS,
				"delegate.js": []byte(`export default () => morning.call("` + execPkg + `.inspect", {})`),
			},
		}

		execNoCfgBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        execPlainCfg,
				Description: "Plugin with exec permission and no config",
				Version:     "1.0.0",
				Permissions: []string{model.PluginPermExec},
				Tools: map[string]model.PluginTool{
					"ping": {
						Description:  "Return constant result without reading homeDir",
						Script:       "ping.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"ping.js": []byte(`export default () => ({ ok: true })`),
			},
		}

		install(t, f, execBundle)
		install(t, f, execNoCfgBundle)
		install(t, f, plainBundle)

		type contextSnapshot struct {
			OS          string  `json:"os"`
			Arch        string  `json:"arch"`
			HomeDir     *string `json:"homeDir"`
			HomeDirType string  `json:"homeDirType"`
			HasHomeDir  bool    `json:"hasHomeDir"`
		}
		runInspect := func(pkg, fn string) (contextSnapshot, string) {
			t.Helper()
			snapshot, err := f.service.Accept(f.ctx, pkg+"."+fn, jsontext.Value(`{}`))
			if err != nil {
				t.Fatalf("Accept(%s.%s): %v", pkg, fn, err)
			}
			res, err := f.service.Run(f.ctx, snapshot, nil)
			if err != nil {
				t.Fatalf("Run(%s.%s): %v", pkg, fn, err)
			}
			var got contextSnapshot
			if err := json.Unmarshal(res.Output, &got); err != nil {
				t.Fatalf("Unmarshal(%s.%s): %s: %v", pkg, fn, res.Output, err)
			}
			return got, res.ReceiptID
		}

		withExec, receiptID := runInspect(execPkg, "inspect")
		if withExec.OS != stdruntime.GOOS || withExec.Arch != stdruntime.GOARCH {
			t.Fatalf("exec plugin os/arch = (%q, %q), want (%q, %q)", withExec.OS, withExec.Arch, stdruntime.GOOS, stdruntime.GOARCH)
		}
		if !withExec.HasHomeDir || withExec.HomeDirType != "string" || withExec.HomeDir == nil || *withExec.HomeDir != wantHome {
			t.Fatalf("exec plugin homeDir = %+v, want %q", withExec, wantHome)
		}
		encoded, err := f.catalog.Call(f.ctx, "system.audit", "", raw(t, map[string]string{"kind": "script_receipt", "id": receiptID}))
		if err != nil {
			t.Fatalf("system.audit: %v", err)
		}
		var records []scriptmodel.Record
		if err := json.Unmarshal([]byte(encoded), &records); err != nil {
			t.Fatalf("decode audit records: %v", err)
		}
		if len(records) == 0 {
			t.Fatal("expected audit records for exec plugin")
		}
		var sawExecute bool
		for _, rec := range records {
			for col, text := range map[string]string{"input": rec.Input, "output": rec.Output, "definition": rec.Definition, "error": rec.Error} {
				if strings.Contains(text, secret) {
					t.Fatalf("audit record %s (%s) leaked writeOnly secret in %s: %s", rec.ID, rec.Name, col, text)
				}
			}
			if rec.Name == "execute" {
				sawExecute = true
				if !strings.Contains(rec.Input, `"apiKey":"[REDACTED]"`) || !strings.Contains(rec.Input, `"os":"`+stdruntime.GOOS+`"`) || !strings.Contains(rec.Input, `"arch":"`+stdruntime.GOARCH+`"`) {
					t.Fatalf("execute audit environment unexpected: %s", rec.Input)
				}
				if strings.Contains(rec.Input, wantHome) || strings.Contains(rec.Input, `"homeDir"`) {
					t.Fatalf("execute audit environment leaked homeDir: %s", rec.Input)
				}
			}
		}
		if !sawExecute {
			t.Fatalf("missing execute audit record: %+v", records)
		}

		noCfgSnap, err := f.service.Accept(f.ctx, execPlainCfg+".ping", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("Accept(%s.ping): %v", execPlainCfg, err)
		}
		noCfgRes, err := f.service.Run(f.ctx, noCfgSnap, nil)
		if err != nil {
			t.Fatalf("Run(%s.ping): %v", execPlainCfg, err)
		}
		noCfgAudit, err := f.catalog.Call(f.ctx, "system.audit", "", raw(t, map[string]string{"kind": "script_receipt", "id": noCfgRes.ReceiptID}))
		if err != nil {
			t.Fatalf("system.audit noCfg: %v", err)
		}
		if strings.Contains(noCfgAudit, wantHome) || strings.Contains(noCfgAudit, `"homeDir"`) {
			t.Fatalf("no-config exec audit leaked homeDir: %s", noCfgAudit)
		}

		withoutExec, _ := runInspect(plainPkg, "inspect")
		if withoutExec.OS != stdruntime.GOOS || withoutExec.Arch != stdruntime.GOARCH {
			t.Fatalf("plain plugin os/arch = (%q, %q), want (%q, %q)", withoutExec.OS, withoutExec.Arch, stdruntime.GOOS, stdruntime.GOARCH)
		}
		if withoutExec.HasHomeDir || withoutExec.HomeDirType != "undefined" || withoutExec.HomeDir != nil {
			t.Fatalf("plain plugin leaked homeDir = %+v, want undefined/omitted", withoutExec)
		}

		delegated, _ := runInspect(plainPkg, "delegate")
		if delegated.OS != stdruntime.GOOS || delegated.Arch != stdruntime.GOARCH {
			t.Fatalf("delegated os/arch = (%q, %q), want (%q, %q)", delegated.OS, delegated.Arch, stdruntime.GOOS, stdruntime.GOARCH)
		}
		if delegated.HasHomeDir || delegated.HomeDirType != "undefined" || delegated.HomeDir != nil {
			t.Fatalf("cross-plugin call without caller exec permission leaked homeDir = %+v, want undefined/omitted", delegated)
		}
	})
}
