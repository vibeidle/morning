//go:build darwin || linux

package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/internal/testutil/execjobtest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestPluginRedactInputAndExecRedactStdin(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "local-secret"
		const secret = "nk_live_secret_123"
		f := setup(t, h)
		dir := t.TempDir()
		reader := execjobtest.Script(t, dir, "read-secret", `read -r token
printf 'received:%s\n' "$token"
`)
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        pkg,
				Description: "Secret redaction fixture",
				Version:     "1.0.0",
				Permissions: []string{model.PluginPermExec},
				Tools: map[string]model.PluginTool{
					"bind": {
						Description:  "Bind secret via stdin",
						Script:       "bind.js",
						ReadOnly:     false,
						RedactInput:  true,
						InputSchema:  jsontext.Value(`{"type":"object","required":["apiKey","script"],"properties":{"apiKey":{"type":"string"},"script":{"type":"string"},"reject":{"type":"boolean"}},"additionalProperties":false}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"bind.js": []byte(`export default input => {
					if (input.reject) {
						try { morning.exec.start({ argv: [], stdin: input.apiKey, redactStdin: true }); } catch {}
						return { rejected: true };
					}
					const started = morning.exec.start({ argv: [input.script], stdin: input.apiKey + "\n", redactStdin: true });
					const waited = morning.exec.wait({ jobID: started.jobID, timeoutSeconds: 5 });
					return { stdout: waited.stdout };
				}`),
			},
		}
		install(t, f, bundle)

		out, runResult := execResult[struct {
			Stdout string `json:"stdout"`
		}](t, f, pkg, "bind", map[string]any{"apiKey": secret, "script": reader})
		if out.Stdout != "received:"+secret+"\n" {
			t.Fatalf("child process did not receive complete stdin: %q", out.Stdout)
		}

		readReceipt := func(receiptID string) []scriptmodel.Record {
			t.Helper()
			encoded, err := f.catalog.Call(f.ctx, "system.audit", "", raw(t, map[string]string{"kind": "script_receipt", "id": receiptID}))
			if err != nil {
				t.Fatal(err)
			}
			var records []scriptmodel.Record
			if err := json.Unmarshal([]byte(encoded), &records); err != nil {
				t.Fatal(err)
			}
			return records
		}

		records := readReceipt(runResult.ReceiptID)
		if len(records) < 2 {
			t.Fatalf("expected parent and exec.start records, got %d", len(records))
		}
		var sawExecute, sawExecStart bool
		for _, rec := range records {
			if strings.Contains(rec.Input, secret) {
				t.Fatalf("record %s (%s) leaked plaintext secret: %s", rec.ID, rec.Name, rec.Input)
			}
			if rec.Name == "execute" {
				sawExecute = true
				if rec.Input != "[REDACTED]" {
					t.Fatalf("execute record input = %q, want [REDACTED]", rec.Input)
				}
			}
			if rec.Name == "exec.start" {
				sawExecStart = true
				if !strings.Contains(rec.Input, "[REDACTED]") {
					t.Fatalf("exec.start record input not redacted: %s", rec.Input)
				}
			}
		}
		if !sawExecute || !sawExecStart {
			t.Fatalf("missing expected records: execute=%t exec.start=%t", sawExecute, sawExecStart)
		}

		_, rejectedResult := execResult[map[string]any](t, f, pkg, "bind", map[string]any{"apiKey": secret, "script": reader, "reject": true})
		rejectedRecords := readReceipt(rejectedResult.ReceiptID)
		for _, rec := range rejectedRecords {
			if strings.Contains(rec.Input, secret) {
				t.Fatalf("rejected record %s (%s) leaked plaintext secret: %s", rec.ID, rec.Name, rec.Input)
			}
		}
	})
}

func TestPluginWriteOnlyConfigAndExecRedactEnvAudit(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		const pkg = "local-envsecret"
		const secret = "sk-secret-value-123456"
		f := setup(t, h)
		dir := t.TempDir()
		echoEnv := execjobtest.Script(t, dir, "echo-env", `printf 'env:%s\n' "$TOKEN"`)
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        pkg,
				Description: "WriteOnly config + exec redactEnv fixture",
				Version:     "1.0.0",
				Permissions: []string{model.PluginPermExec},
				Config:      jsontext.Value(`{"endpoint":"http://default","token":""}`),
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"endpoint": { "type": "string" },
						"token": { "type": "string", "writeOnly": true },
						"skip": { "type": "boolean" }
					}
				}`),
				Tools: map[string]model.PluginTool{
					"run": {
						Description:  "Pass secret config via redactEnv",
						Script:       "run.js",
						ReadOnly:     false,
						InputSchema:  jsontext.Value(`{"type":"object","required":["script"],"properties":{"script":{"type":"string"}},"additionalProperties":false}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"echo": {
						Description:  "Return secret config in nested call",
						Script:       "echo.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"fail": {
						Description:  "Throw error containing secret config",
						Script:       "fail.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"run.js": []byte(`export default input => {
					const nested = morning.call("local-envsecret.echo", {});
					const started = morning.exec.start({ argv: [input.script], env: { TOKEN: morning.context.config.token }, redactEnv: true });
					const waited = morning.exec.wait({ jobID: started.jobID, timeoutSeconds: 5 });
					return { stdout: waited.stdout, nested: nested.token, endpoint: morning.context.config.endpoint, skip: morning.context.config.skip };
				}`),
				"echo.js": []byte(`export default () => ({ token: morning.context.config.token })`),
				"fail.js": []byte(`export default () => { throw new Error("failed with " + morning.context.config.token); }`),
			},
		}
		install(t, f, bundle)
		if _, err := f.service.SetConfig(f.ctx, pkg, jsontext.Value(`{"endpoint":"http://custom","token":"`+secret+`","skip":true}`), false); err != nil {
			t.Fatal(err)
		}

		out, runResult := execResult[struct {
			Stdout   string `json:"stdout"`
			Nested   string `json:"nested"`
			Endpoint string `json:"endpoint"`
			Skip     bool   `json:"skip"`
		}](t, f, pkg, "run", map[string]any{"script": echoEnv})
		if out.Stdout != "env:"+secret+"\n" || out.Nested != secret || out.Endpoint != "http://custom" || !out.Skip {
			t.Fatalf("child process output unexpected: %+v", out)
		}

		readReceipt := func(receiptID string) []scriptmodel.Record {
			t.Helper()
			encoded, err := f.catalog.Call(f.ctx, "system.audit", "", raw(t, map[string]string{"kind": "script_receipt", "id": receiptID}))
			if err != nil {
				t.Fatal(err)
			}
			var records []scriptmodel.Record
			if err := json.Unmarshal([]byte(encoded), &records); err != nil {
				t.Fatal(err)
			}
			return records
		}

		records := readReceipt(runResult.ReceiptID)
		var sawExecute, sawInstalled, sawExecStart, sawExecWait bool
		for _, rec := range records {
			for col, text := range map[string]string{"input": rec.Input, "output": rec.Output, "error": rec.Error} {
				if strings.Contains(text, secret) {
					t.Fatalf("record %s (%s) leaked plaintext secret in %s: %s", rec.ID, rec.Name, col, text)
				}
			}
			if rec.Name == "execute" {
				sawExecute = true
				if !strings.Contains(rec.Input, `"token":"[REDACTED]"`) || !strings.Contains(rec.Input, `"endpoint":"http://custom"`) {
					t.Fatalf("execute record environment not redacted properly: %s", rec.Input)
				}
				if !strings.Contains(rec.Output, "[REDACTED]") {
					t.Fatalf("execute record output not scrubbed: %s", rec.Output)
				}
			}
			if rec.Name == "installed_function" {
				sawInstalled = true
				if !strings.Contains(rec.Output, "[REDACTED]") {
					t.Fatalf("installed_function record output not scrubbed: %s", rec.Output)
				}
			}
			if rec.Name == "exec.start" {
				sawExecStart = true
				if !strings.Contains(rec.Input, `"TOKEN":"[REDACTED]"`) {
					t.Fatalf("exec.start record env not redacted preserving key: %s", rec.Input)
				}
			}
			if rec.Name == "exec.wait" {
				sawExecWait = true
				if !strings.Contains(rec.Output, "[REDACTED]") {
					t.Fatalf("exec.wait record output not scrubbed: %s", rec.Output)
				}
			}
		}
		if !sawExecute || !sawInstalled || !sawExecStart || !sawExecWait {
			t.Fatalf("missing expected records: execute=%v installed=%v exec.start=%v exec.wait=%v", sawExecute, sawInstalled, sawExecStart, sawExecWait)
		}

		failSnap, err := f.service.Accept(f.ctx, pkg+".fail", jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		failResult, failErr := f.service.Run(f.ctx, failSnap, nil)
		if failErr == nil || failResult.ReceiptID == "" {
			t.Fatalf("expected error and receipt from fail function, got result=%+v err=%v", failResult, failErr)
		}
		failRecords := readReceipt(failResult.ReceiptID)
		var sawFailRecord bool
		for _, rec := range failRecords {
			for col, text := range map[string]string{"input": rec.Input, "output": rec.Output, "error": rec.Error} {
				if strings.Contains(text, secret) {
					t.Fatalf("failed record %s (%s) leaked plaintext secret in %s: %s", rec.ID, rec.Name, col, text)
				}
			}
			if rec.Name == "execute" && rec.Status == "failed" {
				sawFailRecord = true
			}
		}
		if !sawFailRecord {
			t.Fatalf("missing failed execute record: %+v", failRecords)
		}

		accepted, err := f.service.Accept(f.ctx, pkg+".run", raw(t, map[string]any{"script": echoEnv}))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(accepted.Config), secret) || string(accepted.Config) != "{}" {
			t.Fatalf("accepted snapshot.Config should stay empty object, got %s", accepted.Config)
		}
	})
}
