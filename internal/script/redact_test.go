package script

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type redactRecords struct {
	mu   sync.Mutex
	rows []model.Record
}

func (m *redactRecords) Save(_ context.Context, r model.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, r)
	return nil
}

type redactHost struct{}

func (redactHost) Resolve(_ context.Context, name string, _ jsontext.Value) (Operation, error) {
	if name == "fail_with_secret" {
		return Operation{
			ReadOnly: true,
			Invoke: func(context.Context, *State, string) (jsontext.Value, error) {
				return nil, errors.Define("test.secret_error", errors.InvalidArgument, `boom: sk-secret-"quoted"\token-987654`, "")
			},
		}, nil
	}
	return Operation{
		ReadOnly: true,
		Invoke: func(context.Context, *State, string) (jsontext.Value, error) {
			return jsontext.Value(`{"ok":true}`), nil
		},
	}, nil
}

func TestDefaultLimitsDeadlineAndAuditRedaction(t *testing.T) {
	t.Parallel()
	if got := DefaultLimits().DeadlineSeconds; got != 240 {
		t.Fatalf("DefaultLimits().DeadlineSeconds = %d, want 240", got)
	}

	const secret = "nk_live_secret_123"
	engine := New()
	defer engine.Close()
	records := &redactRecords{}
	limits := DefaultLimits()
	limits.WriteBytes = 40

	_, err := engine.Run(t.Context(), Request{
		Installed:   true,
		RedactInput: true,
		Filename:    "auth-bind.js",
		Code:        `export default input => { morning.exec.start({ argv: ["bin"], stdin: input.apiKey, redactStdin: true }); return { ok: true }; }`,
		Input:       jsontext.Value(`{"apiKey":"` + secret + `"}`),
	}, "owner", redactHost{}, records, limits)
	if err == nil {
		t.Fatal("expected oversized exec.start rejection under 64B WriteBytes")
	}

	records.mu.Lock()
	defer records.mu.Unlock()
	if len(records.rows) == 0 {
		t.Fatal("no audit records written")
	}
	for _, row := range records.rows {
		if strings.Contains(row.Input, secret) {
			t.Fatalf("record %s (%s) leaked secret in rejected/parent path: %s", row.ID, row.Name, row.Input)
		}
		if row.Name == "execute" && row.Input != "[REDACTED]" {
			t.Fatalf("execute record input = %q, want [REDACTED]", row.Input)
		}
		if row.Name == "exec.start" && !strings.Contains(row.Input, "[REDACTED]") {
			t.Fatalf("rejected exec.start input not redacted: %s", row.Input)
		}
	}
}

func TestAuditEnvironmentAndExecRedactEnv(t *testing.T) {
	t.Parallel()
	const token = `sk-secret-"quoted"\token-987654`
	const stdinSecret = "stdin-secret-value-123"
	tokenJSON, _ := json.Marshal(token)
	tokenEscaped := string(tokenJSON[1 : len(tokenJSON)-1])
	engine := New()
	defer engine.Close()
	records := &redactRecords{}

	res, err := engine.Run(t.Context(), Request{
		Installed:        true,
		Filename:         "cfg.js",
		Environment:      jsontext.Value(`{"config":{"endpoint":"http://custom","token":` + string(tokenJSON) + `,"stdinSecret":"` + stdinSecret + `"}}`),
		AuditEnvironment: jsontext.Value(`{"config":{"endpoint":"http://custom","token":"[REDACTED]","stdinSecret":"[REDACTED]"}}`),
		SecretValues:     []string{token, stdinSecret},
		Code: `export default () => {
			morning.exec.start({ argv: ["bin"], env: { API_TOKEN: morning.context.config.token, MODE: "prod" }, stdin: morning.context.config.stdinSecret, redactEnv: true, redactStdin: true });
			return { token: morning.context.config.token, endpoint: morning.context.config.endpoint };
		}`,
		Input: jsontext.Value(`{}`),
	}, "owner", redactHost{}, records, DefaultLimits())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !strings.Contains(string(res.Output), tokenEscaped) || !strings.Contains(string(res.Output), "http://custom") {
		t.Fatalf("VM did not receive unredacted environment: %s", res.Output)
	}

	_, errRun := engine.Run(t.Context(), Request{
		Installed:        true,
		Filename:         "err.js",
		Environment:      jsontext.Value(`{"config":{"token":` + string(tokenJSON) + `}}`),
		AuditEnvironment: jsontext.Value(`{"config":{"token":"[REDACTED]"}}`),
		SecretValues:     []string{token},
		Code:             `export default () => morning.call("fail_with_secret", {})`,
		Input:            jsontext.Value(`{}`),
	}, "owner", redactHost{}, records, DefaultLimits())
	if errRun == nil {
		t.Fatal("expected error from err.js")
	}

	records.mu.Lock()
	defer records.mu.Unlock()
	var sawExecute, sawExecStart, sawError bool
	for _, row := range records.rows {
		for col, text := range map[string]string{"input": row.Input, "output": row.Output, "error": row.Error} {
			for _, needle := range []string{token, tokenEscaped, stdinSecret} {
				if strings.Contains(text, needle) {
					t.Fatalf("record %s (%s) leaked secret in %s: %s", row.ID, row.Name, col, text)
				}
			}
		}
		if row.Name == "execute" && row.Status == "succeeded" {
			sawExecute = true
			if !strings.Contains(row.Input, `"token":"[REDACTED]"`) || !strings.Contains(row.Input, `"endpoint":"http://custom"`) {
				t.Fatalf("execute audit environment unexpected: %s", row.Input)
			}
			if !strings.Contains(row.Output, `"[REDACTED]"`) {
				t.Fatalf("execute audit output was not scrubbed: %s", row.Output)
			}
		}
		if row.Name == "execute" && row.Status == "failed" {
			sawError = true
			if !strings.Contains(row.Error, "[REDACTED]") {
				t.Fatalf("failed execute error was not scrubbed: %s", row.Error)
			}
		}
		if row.Name == "exec.start" {
			sawExecStart = true
			if !strings.Contains(row.Input, `"API_TOKEN":"[REDACTED]"`) || !strings.Contains(row.Input, `"MODE":"[REDACTED]"`) || !strings.Contains(row.Input, `"stdin":"[REDACTED]"`) {
				t.Fatalf("exec.start audit input unexpected: %s", row.Input)
			}
		}
	}
	if !sawExecute || !sawExecStart || !sawError {
		t.Fatalf("missing audit records: execute=%v exec.start=%v error=%v", sawExecute, sawExecStart, sawError)
	}

	nonObj := redactAuditInput("exec.start", jsontext.Value(`{"argv":["bin"],"env":["not-obj"],"redactEnv":true}`), nil)
	if strings.Contains(nonObj, "not-obj") || !strings.Contains(nonObj, `"env":"[REDACTED]"`) {
		t.Fatalf("non-object env not redacted to fallback string: %s", nonObj)
	}
	malformed := redactAuditInput("exec.start", jsontext.Value(`{"redactEnv":true,"env":{"K":"`+tokenEscaped+`"`), nil)
	if strings.Contains(malformed, tokenEscaped) || malformed != "[REDACTED]" {
		t.Fatalf("malformed redactEnv payload not redacted: %s", malformed)
	}
}
