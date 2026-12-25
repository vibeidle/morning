package script

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
)

func TestRunOwnedDecoupledFromInstalledAndPreGeneratedReceiptAndLog(t *testing.T) {
	t.Parallel()
	records := &memoryRecords{}
	host := hostFunc(func(_ context.Context, name string, raw jsontext.Value) (Operation, error) {
		return Operation{ReadOnly: true, Invoke: func(_ context.Context, _ *State, _ string) (jsontext.Value, error) {
			return jsontext.Value(`{"echo":` + string(raw) + `}`), nil
		}}, nil
	})

	padding := "// " + strings.Repeat("a", MaxSource+1024) + "\n"
	code := padding + `export default async () => {
		morning.log("step-start", { secret: "sk-topsecret", count: 2 });
		const res = await Promise.all([
			morning.llm.generate({ parallel: true, prompt: "p1" }),
			morning.llm.generate({ parallel: true, prompt: "p2" }),
		]);
		morning.log("step-done");
		return { count: res.length };
	}`

	preID := "call_pregenerated_receipt_01"
	result, err := New().Run(t.Context(), Request{
		Installed:    false,
		RunOwned:     true,
		ReceiptID:    preID,
		SecretValues: []string{"sk-topsecret"},
		Code:         code,
	}, "owner-1", host, records, DefaultLimits())
	if err != nil {
		t.Fatalf("RunOwned user script failed: %v", err)
	}
	if result.ReceiptID != preID {
		t.Fatalf("ReceiptID = %q, want %q", result.ReceiptID, preID)
	}
	if result.WriteAttempted {
		t.Fatal("morning.log should not set WriteAttempted")
	}
	if string(result.Output) != `{"count":2}` {
		t.Fatalf("output = %s, want {\"count\":2}", result.Output)
	}

	records.mu.Lock()
	defer records.mu.Unlock()
	logs := 0
	for _, rec := range records.rows {
		if rec.RootID != preID {
			t.Fatalf("record %s rootID = %q, want %q", rec.ID, rec.RootID, preID)
		}
		if rec.Name == "log" {
			logs++
			if rec.WriteAttempted {
				t.Fatalf("log record marked WriteAttempted: %+v", rec)
			}
			if strings.Contains(rec.Input, "sk-topsecret") {
				t.Fatalf("log record leaked secret: %s", rec.Input)
			}
		}
	}
	if logs != 2 {
		t.Fatalf("expected 2 log records, got %d", logs)
	}
}
