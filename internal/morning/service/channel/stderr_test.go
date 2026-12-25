package channel

import (
	"bytes"
	"context"
	jsonv1 "encoding/json"
	"strings"
	"testing"
)

// TestChildStderrRedactsStructuredEnvironment splits credentials and JSON escapes at arbitrary pipe-write boundaries.
func TestChildStderrRedactsStructuredEnvironment(t *testing.T) {
	t.Parallel()
	secret := "synthetic-api<&>key"
	raw, err := jsonv1.Marshal(map[string]string{"level": "error", "message": secret, "component": "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, secret, line string
	}{
		{"Go JSON", secret, string(raw)},
		{"Unicode escapes", secret, `{"level":"error","component":"fixture","message":"\u0073ynthetic-api\u003C\u0026\u003Ekey"}`},
		{"escaped slash", "synthetic/credential", `{"level":"error","component":"fixture","message":"synthetic\/credential"}`},
		{"escaped controls", "synthetic\t\"\\\ncredential", `{"level":"error","component":"fixture","message":"synthetic\u0009\u0022\u005c\u000acredential"}`},
		{"duplicate keys", secret, `{"level":"error","level":"error","component":"fixture","message":"synthetic-api\u003c\u0026\u003ekey"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			writer := &childStderr{ctx: t.Context(), channel: "ch_fixture", output: &logs, redact: childRedactor([]string{"LICENSE=" + tc.secret})}
			for _, part := range []string{tc.line[:len(tc.line)/2], tc.line[len(tc.line)/2:] + "\n"} {
				if _, err := writer.Write([]byte(part)); err != nil {
					t.Fatal(err)
				}
			}
			text := strings.TrimSuffix(strings.TrimPrefix(logs.String(), "Channel ch_fixture: "), "\n")
			var record map[string]string
			if err := jsonv1.Unmarshal([]byte(text), &record); err != nil {
				t.Fatal(err)
			}
			if record["message"] == tc.secret {
				t.Fatalf("configured credential survives ordinary structured stderr: %s", logs.String())
			}
			if record["message"] != "[redacted]" || record["level"] != "error" || record["component"] != "fixture" {
				t.Fatalf("safe structured stderr lost: %s", logs.String())
			}
			if writer.failure != "" {
				t.Fatalf("ordinary stderr became a process diagnostic: %q", writer.failure)
			}
		})
	}
}

func TestChildStderr(t *testing.T) {
	t.Parallel()
	valid := `{"code":"example.failed","message":"Example failure."}`
	for _, tc := range []struct {
		name, line string
		valid      bool
	}{
		{"valid", valid, true},
		{"plain", "password=private", false},
		{"prefix", "prefix " + valid, false},
		{"malformed", `{"code":`, false},
		{"number", `{"code":1,"message":"m"}`, false},
		{"empty", `{"code":"","message":"m"}`, false},
		{"null", `{"code":"c","message":null}`, false},
		{"extra", `{"code":"c","message":"m","detail":"secret"}`, false},
		{"duplicate", `{"code":"c","code":"d","message":"m"}`, false},
		{"two objects", valid + valid, false},
		{"4096", valid + strings.Repeat(" ", 4096-len(valid)), true},
		{"4097", valid + strings.Repeat(" ", 4097-len(valid)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			writer := &childStderr{ctx: context.Background(), channel: "ch_fixture", output: &logs}
			for _, part := range []string{tc.line[:len(tc.line)/2], tc.line[len(tc.line)/2:] + "\n", "trailing text\n"} {
				if _, err := writer.Write([]byte(part)); err != nil {
					t.Fatal(err)
				}
			}
			writer.flush()
			want := ""
			if tc.valid {
				want = "example.failed: Example failure."
			}
			if writer.failure != want {
				t.Fatalf("failure %q want %q", writer.failure, want)
			}
			for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
				if !strings.HasPrefix(line, "Channel ch_fixture: ") {
					t.Fatalf("unprefixed stderr: %q", line)
				}
			}
		})
	}
}

func TestChildStderrKeepsLastValidLine(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	writer := &childStderr{ctx: t.Context(), channel: "ch_fixture", output: &logs}
	input := "\n" + `{"code":"first","message":"First."}` + "\n" + `{"code":"last","message":"Last."}` + "\nplain\n"
	if _, err := writer.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	if writer.failure != "last: Last." {
		t.Fatalf("last valid diagnostic lost: %q", writer.failure)
	}
	if !strings.HasPrefix(logs.String(), "Channel ch_fixture: \n") {
		t.Fatal("blank stderr line was not prefixed")
	}
}

func TestChildStderrRedactsEnvironment(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		"license=secret-value\n",
		"multiline-first\nmultiline-last\n",
		"invalid-\xff-secret\n",
		`prefix {"message":"synthetic-api\u003c\u0026\u003ekey","level":"error"}` + "\n",
		`{"code":"example.failed","message":"secret-value"}` + "\n",
		`{"code":"example.failed","message":"secret-\u0076alue"}` + "\n",
		strings.Repeat("x", 4093) + "secret-value\n",
		strings.Repeat("x", 5000) + "secret-value",
	} {
		var logs bytes.Buffer
		writer := &childStderr{ctx: t.Context(), channel: "ch_fixture", output: &logs, redact: childRedactor([]string{"LICENSE=secret-value", "JSON=synthetic-api<&>key", "EMPTY=", "MULTILINE=multiline-first\nmultiline-last", "INVALID=invalid-\xff-secret"})}
		for _, chunk := range []string{input[:len(input)/2], input[len(input)/2:]} {
			if _, err := writer.Write([]byte(chunk)); err != nil {
				t.Fatal(err)
			}
		}
		writer.flush()
		if strings.Contains(logs.String(), "secret-value") || strings.Contains(writer.failure, "secret-value") || strings.Contains(logs.String(), "multiline-") || strings.Contains(logs.String(), "invalid-") || strings.Contains(logs.String(), `secret-\u0076alue`) || strings.Contains(logs.String(), "synthetic-api") {
			t.Fatal("credential exposed in stderr or diagnostic")
		}
		if logs.Len() == 0 || strings.HasPrefix(input, "{") && writer.failure != "example.failed: [redacted]" {
			t.Fatalf("safe diagnostic lost: %q", writer.failure)
		}
	}
}
