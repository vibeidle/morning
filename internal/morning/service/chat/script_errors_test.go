package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChatScriptErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code, detail string
		write, audit       bool
	}{
		{"format", `return 37;`, "probe.js:1:1", false, false},
		{"commonjs", `module.exports = async () => 37;`, "default function", false, false},
		{"output", `export default () => ({requestID: morning.requestID})`, "$.requestID", false, false},
		{"write_then_throw", `export default () => { morning.call('fixture_write',{}); throw Error("after write") }`, "Do not infer", true, false},
		{"audit", `return 37;`, "Internal error", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				var requests atomic.Int32
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					step := requests.Add(1)
					w.Header().Set("Content-Type", "application/json")
					var output []any
					if step <= 2 {
						code, id := tc.code, "failed"
						if step == 2 {
							code, id = `export default () => 37`, "corrected"
						}
						args, _ := json.Marshal(map[string]string{"filename": "probe.js", "code": code})
						output = []any{map[string]any{"type": "function_call", "call_id": id, "name": "execute", "arguments": string(args)}}
					} else {
						output = []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": "Corrected to 37"}}}}
					}
					raw, _ := json.Marshal(map[string]any{"id": "fixture", "status": "completed", "output": output})
					_, _ = w.Write(raw)
				}))
				t.Cleanup(provider.Close)
				client := llm.New(provider.Client(), nil)
				var audit scriptservice.Records = scriptdb.New(h)
				if tc.audit {
					audit = failedScriptAudit{scriptdb.New(h)}
				}
				f := newTurnFixture(t, store, h, func(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
					if requests.Load() == 1 {
						found := false
						for _, msg := range req.Messages {
							if msg.Role == llm.RoleTool && msg.ToolCallID == "failed" {
								found = true
								if !msg.IsError || !strings.Contains(msg.Text(), tc.detail) || !strings.Contains(msg.Text(), "export a default function returning JSON") {
									t.Errorf("model did not receive actionable failure: %+v", msg)
								}
								if tc.write && !strings.HasPrefix(msg.Text(), "Note: this tool failed after execution started and side effects may have occurred;") {
									t.Errorf("write-after script failure missing prepended warning: %q", msg.Text())
								}
							}
						}
						if !found || tc.audit {
							t.Error("invalid continuation after script failure")
						}
					}
					req.Model.BaseURL = provider.URL
					return client.Generate(ctx, req, emit)
				}, withScriptRecords(audit))
				writes := 0
				if err := f.service.tools.Register(tool.Entry{Definition: tool.ToolDefinition{ID: "fixture_write", Name: "Fixture write", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: func(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
					writes++
					return "null", nil
				}}); err != nil {
					t.Fatal(err)
				}
				f.service.settings = turnSettings{`{"maxSteps":4}`}
				if tc.write {
					f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4}`}
				}
				f.wait(t, f.send(t, "Run the script"))
				turn := turnMessage(t, f)
				wantStatus, wantRequests, wantWrites := "succeeded", 3, 0
				if tc.audit {
					wantStatus, wantRequests = "failed", 1
				}
				if tc.write {
					wantWrites = 1
				}
				if turn.Status != wantStatus || requests.Load() != int32(wantRequests) || writes != wantWrites {
					t.Fatalf("turn=%+v requests=%d writes=%d", turn, requests.Load(), writes)
				}
				if wantStatus == "succeeded" && turn.Content != "Corrected to 37" {
					t.Fatalf("correction did not finish: %+v", turn)
				}
				failed := false
				for _, block := range turnBlocks(t, store, f.ref, turn.ID).Items {
					if block.Type != model.SubmessageTypeTool {
						continue
					}
					data, err := block.DecodeSubmessageData()
					if err != nil {
						t.Fatal(err)
					}
					if data.CallID != "failed" {
						continue
					}
					failed = true
					if block.Status != "failed" || !strings.Contains(data.Error, tc.detail) {
						t.Fatalf("failed tool projection: %+v %+v", block, data)
					}
					if tc.write && !strings.Contains(data.Output, `"writeAttempted":true`) {
						t.Fatalf("write receipt missing: %+v", data)
					}
				}
				if !failed {
					t.Fatal("failed tool block missing")
				}
				var rows []scriptmodel.Record
				if err := h.Read().Find(&rows).Error; err != nil {
					t.Fatal(err)
				}
				if !tc.audit {
					failedRoots := 0
					for _, row := range rows {
						if row.Name == "execute" && row.Status == "failed" {
							failedRoots++
						}
						if row.Status == "succeeded" && !tc.write && row.Output != "37" {
							t.Fatalf("corrected script returned the wrong output: %+v", row)
						}
						if !tc.write && row.Name != "execute" {
							t.Fatalf("failed script made a catalog call: %+v", row)
						}
					}
					if failedRoots != 1 {
						t.Fatalf("failed receipt missing: %+v", rows)
					}
				}
			})
		})
	}
}

type stalledModelStream struct{}

func (stalledModelStream) RoundTrip(req *http.Request) (*http.Response, error) {
	reader, writer := io.Pipe()
	go func() {
		_, _ = io.WriteString(writer, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial answer\"}\n\n")
		<-req.Context().Done()
		_ = writer.CloseWithError(req.Context().Err())
	}()
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
}

func TestChatDeadlineDuringScriptModelStream(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Error(err)
				}
			})
			client := llm.New(&http.Client{Transport: stalledModelStream{}}, nil)
			stream := compactionModel(func(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
				req.Model.BaseURL, req.Model.Info.Streaming = "http://model.test", true
				return client.Generate(ctx, req, emit)
			})
			fixture := newTurnFixture(t, store, handle, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
				return toolCallsResponse(llm.ToolCall{ID: "script", Name: "execute", Arguments: jsontext.Value(`{"code":"export default () => morning.llm.generate({prompt:'Summarize'})"}`)}), nil
			}, withScriptModel(stream))
			fixture.service.settings = turnSettings{`{"timeoutSeconds":3}`}
			run := fixture.send(t, "Run the script")
			fixture.wait(t, run)
			want := errors.ErrDeadlineExceeded.Error()
			var receipt scriptmodel.Record
			if err := handle.Read().Where("name = ?", "llm.request").Take(&receipt).Error; err != nil {
				t.Fatal(err)
			}
			if receipt.Status != "failed" || receipt.Error != want {
				t.Errorf("model request receipt: %s, %q", receipt.Status, receipt.Error)
			}
			var partial llm.Response
			if err := json.Unmarshal([]byte(receipt.Output), &partial); err != nil || partial.Status != "interrupted" || partial.Message.Text() != "partial answer" {
				t.Errorf("partial response: %s, err=%v", receipt.Output, err)
			}
			var entry agentmodel.Entry
			if err := handle.Read().Where("input_entry_id = ? AND tool_id = ?", run.InputEntryID, "execute").Take(&entry).Error; err != nil {
				t.Fatal(err)
			}
			if entry.Status != "failed" || !strings.Contains(entry.Error, want) {
				t.Errorf("execute entry: %s, %q", entry.Status, entry.Error)
			}
			turn := turnMessage(t, fixture)
			if failure := turnOf(t, turn).Turn.Error; turn.Status != "failed" || failure != want {
				t.Errorf("chat turn: %s, %q", turn.Status, failure)
			}
		})
	})
}

type failedScriptAudit struct{ *scriptdb.Store }

func (s failedScriptAudit) Save(ctx context.Context, row scriptmodel.Record) error {
	if row.Status == "failed" {
		return errors.ErrUnavailable
	}
	return s.Store.Save(ctx, row)
}
