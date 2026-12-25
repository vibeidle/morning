package agent_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestRecordedAgentHTTP exercises real HTTP, the Agent tool loop, and persistence without replacing the Agent/LLM implementation.
func TestRecordedAgentHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		store := db.New(handle)
		runID, stepID := base.NewRunID(), base.NewStepRunID()
		config, err := sqltype.ParseJSON([]byte(`{"goal":"look up a code"}`))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateRun(t.Context(), model.Run{ID: runID, AutomationID: "test-task", Config: config, Status: "running", StartedAt: time.Now(), DeadlineAt: time.Now().Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateStep(t.Context(), model.StepRun{ID: stepID, RunID: runID, Name: "agent", Status: "running", StartedAt: time.Now()}, nil); err != nil {
			t.Fatal(err)
		}
		modelCalls := 0
		toolServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var args struct {
				Number int `json:"number"`
			}
			if err := json.UnmarshalRead(r.Body, &args); err != nil || args.Number != 7 {
				t.Error("incorrect tool arguments")
			}
			fmt.Fprint(w, "code-731")
		}))
		defer toolServer.Close()
		modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			modelCalls++
			var body struct {
				Input      []jsontext.Value `json:"input"`
				Tools      []jsontext.Value `json:"tools"`
				ToolChoice string           `json:"tool_choice"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil {
				t.Error(err)
			}
			for _, input := range body.Input {
				if strings.Contains(string(input), "private-original-id") {
					t.Error("audit mapping leaked to model")
				}
			}
			if len(body.Tools) != 1 {
				t.Error("selected tool not sent to model")
			}
			w.Header().Set("Content-Type", "application/json")
			if modelCalls == 1 {
				fmt.Fprint(w, `{"id":"first","model":"actual-model","status":"completed","output":[{"type":"reasoning","encrypted_content":"opaque-signature"},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{\"number\":7}"}],"usage":{"input_tokens":11,"output_tokens":5}}`)
			} else {
				if body.ToolChoice != "none" {
					t.Error("final model round still allows tools")
				}
				if len(body.Input) != 4 || !strings.Contains(string(body.Input[1]), "opaque-signature") || !strings.Contains(string(body.Input[3]), "code-731") {
					t.Error("tool round trip lost original protocol context")
				}
				fmt.Fprint(w, `{"id":"second","model":"actual-model","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"code-731"}]}],"usage":{"input_tokens":31,"output_tokens":3}}`)
			}
		}))
		defer modelServer.Close()
		resolved, err := tool.ResolveHTTP("lookup", "Lookup", "Get code", tool.HTTPToolConfig{URL: toolServer.URL, Method: "POST", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object","properties":{"number":{"type":"integer"}},"required":["number"],"additionalProperties":false}`)})
		if err != nil {
			t.Fatal(err)
		}

		agentStore := agentdb.New(handle)
		service := agent.NewService(agentStore)
		defer service.Close()
		session, err := agentStore.Resolve(t.Context(), "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		result, err := service.Run(t.Context(), agent.Call{References: []agent.Reference{{Ref: "[E1]", ID: "private-original-id", Label: "Alice"}}, SessionID: session.ID, RunID: runID, StepRunID: stepID, Model: llm.New(modelServer.Client(), nil), Tools: &tool.HTTP{Client: toolServer.Client()}, Request: agent.Request{MaxSteps: 2, TimeoutSeconds: 20, Tools: []tool.ResolvedTool{resolved}, Model: llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", ProviderID: "test", ModelID: "logical", ForwardID: "actual-model", BaseURL: modelServer.URL, Info: llm.ModelInfo{Kind: "llm", ContextWindow: 1000, ToolCalling: true}}, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "lookup 7")}}}})
		if err != nil {
			t.Fatal(err)
		}
		if result.Response.Text != "code-731" {
			t.Fatal(result)
		}
		entries, err := agentStore.Entries(t.Context(), session.ID, "", 0, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 4 || entries[0].Role != "user" || entries[1].Role != "assistant" || entries[2].Role != "tool" || entries[3].Role != "assistant" {
			t.Fatal(entries)
		}
		receipt, err := entries[0].Execution.Decode[agentmodel.Execution]()
		if err != nil || receipt.Status != "succeeded" {
			t.Fatal(receipt, err)
		}
		var snapshot struct {
			References []agent.Reference `json:"references"`
		}
		if err := json.Unmarshal(receipt.Config, &snapshot); err != nil || len(snapshot.References) != 1 || snapshot.References[0].ID != "private-original-id" {
			t.Fatal("reference audit missing", snapshot, err)
		}
		if entries[1].Status != "succeeded" || entries[3].ReportedModel != "actual-model" {
			t.Fatal(entries)
		}
		for index, want := range map[int]llm.Usage{1: {Input: 11, Output: 5, Total: 16}, 3: {Input: 31, Output: 3, Total: 34}} {
			usage, err := entries[index].Usage.Decode[llm.Usage]()
			if err != nil || usage != want {
				t.Fatalf("entry %d usage = %+v, %v; want %+v", index, usage, err, want)
			}
		}
		if entries[2].AssistantEntryID != entries[1].ID || entries[2].ProviderCallID != "call-1" {
			t.Fatal(entries[2])
		}
		first, err := agentStore.Content(t.Context(), entries[1].RequestContentID)
		if err != nil {
			t.Fatal(err)
		}
		second, err := agentStore.Content(t.Context(), entries[3].RequestContentID)
		if err != nil {
			t.Fatal(err)
		}
		var a, b agentmodel.RequestSnapshot
		if err := json.Unmarshal([]byte(first.Data), &a); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(second.Data), &b); err != nil {
			t.Fatal(err)
		}
		if a.InputEstimate.Total <= 0 || b.InputEstimate.Total <= a.InputEstimate.Total || a.InputEstimate.Media != 0 {
			t.Fatal("missing outbound estimates", a.InputEstimate, b.InputEstimate)
		}
		if a.Inputs[0].ContentID != b.Inputs[0].ContentID {
			t.Fatal("unchanged model input duplicated")
		}
		output, err := agentStore.Content(t.Context(), entries[2].ContentID)
		if err != nil || !strings.Contains(output.Data, "code-731") {
			t.Fatal(output, err)
		}
		if err := store.FinishRun(t.Context(), runID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteRun(t.Context(), runID); err != nil {
			t.Fatal(err)
		}
		if _, err := agentStore.Session(t.Context(), session.ID); err != nil {
			t.Fatal("Run deletion removed independent context", err)
		}
		other, err := agentStore.Resolve(t.Context(), "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		keptContent := agentdb.NewContent(other.ID, "text", []byte("second session original"))
		keptEntry := agentmodel.Entry{SessionID: other.ID, Kind: "message", Role: "user", Source: "input", Status: "succeeded", ContentID: keptContent.ID}
		if err := agentStore.Append(t.Context(), &keptEntry, keptContent); err != nil {
			t.Fatal(err)
		}
		assertOther := func() {
			t.Helper()
			got, err := agentStore.Entry(t.Context(), keptEntry.ID)
			if err != nil || !reflect.DeepEqual(got, keptEntry) {
				t.Fatalf("other session entry changed: %+v, %v", got, err)
			}
			content, err := agentStore.Content(t.Context(), keptContent.ID)
			if err != nil || !reflect.DeepEqual(content, keptContent) || content.Data != "second session original" || content.Bytes != 23 {
				t.Fatalf("other session content changed: %+v, %v", content, err)
			}
			gotSession, err := agentStore.Session(t.Context(), other.ID)
			if err != nil || gotSession.LastSeq != 1 {
				t.Fatalf("other session metadata changed: %+v, %v", gotSession, err)
			}
		}
		assertOther()
		if err := service.Delete(t.Context(), session.ID); err != nil {
			t.Fatal(err)
		}
		assertOther()
		var count int64
		if err := handle.Read().Model(&trace.Content{}).Where("agent_session_id = ?", session.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("Session cleanup retained contents", count, err)
		}
		if err := handle.Read().Model(&agentmodel.Entry{}).Where("session_id = ?", session.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("Session cleanup retained entries", count, err)
		}
	})
}

func TestRestartModelOutputSchema(t *testing.T) {
	t.Parallel()
	const answerSchema = `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`
	for _, tc := range []struct {
		name   string
		schema jsontext.Value
		answer string
	}{
		{"plain_text", nil, "yes"},
		{"strict_schema", jsontext.Value(answerSchema), `{"answer":"yes"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
				ctx := t.Context()
				service := agent.NewService(agentdb.New(handle))
				defer service.Close()
				var wantText any
				if tc.schema != nil {
					if err := json.Unmarshal([]byte(`{"format":{"type":"json_schema","name":"result","strict":true,"schema":`+answerSchema+`}}`), &wantText); err != nil {
						t.Fatal(err)
					}
				}
				var mu sync.Mutex
				var original []byte
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					if original == nil {
						original = body
						var fields map[string]any
						if err := json.Unmarshal(body, &fields); err != nil {
							t.Error(err)
						} else if text, ok := fields["text"]; ok != (tc.schema != nil) || !reflect.DeepEqual(text, wantText) {
							t.Errorf("in-flight body = %s, want text = %v", body, wantText)
						}
						service.SuspendChat()
						return
					}
					if !bytes.Equal(body, original) {
						t.Errorf("resumed body = %s, in-flight body = %s", body, original)
					}
					fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, tc.answer)
				}))
				defer provider.Close()
				req := request("give me an answer", "")
				req.Model.Model.Info.Kind = llm.KindLLM
				req.Model.Model.BaseURL = provider.URL
				req.Model.Model.SchemaMode = "native"
				req.Model.OutputSchema, req.Model.Strict = tc.schema, tc.schema != nil
				call := agent.Call{CheckpointHost: jsontext.Value(`{}`), Request: req, Model: llm.New(provider.Client(), nil)}
				run, err := service.Start(ctx, call, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := service.Wait(ctx, run); err != nil {
					t.Fatal(err)
				}
				restarted := agent.NewService(agentdb.New(handle))
				defer restarted.Close()
				_, interrupted, err := restarted.Execution(ctx, run)
				if err != nil || interrupted.Checkpoint == nil || interrupted.Checkpoint.Phase != agentmodel.PhaseInFlight {
					t.Fatalf("expected in-flight checkpoint: %+v, %v", interrupted, err)
				}
				modelEntry := interrupted.Checkpoint.ModelEntryID
				if tc.schema == nil {
					entry, err := restarted.Store().Entry(ctx, modelEntry)
					if err != nil {
						t.Fatal(err)
					}
					content, err := restarted.Store().Content(ctx, entry.RequestContentID)
					if err != nil {
						t.Fatal(err)
					}
					var snapshot struct {
						Prepared map[string]jsontext.Value `json:"prepared"`
					}
					if err := json.Unmarshal([]byte(content.Data), &snapshot); err != nil {
						t.Fatal(err)
					}
					if _, ok := snapshot.Prepared["OutputSchema"]; snapshot.Prepared == nil || ok {
						t.Fatalf("plain text snapshot must omit OutputSchema: %s", content.Data)
					}
				}
				call.SessionID, call.RestartEntryID = run.SessionID, run.InputEntryID
				result, err := restarted.Run(ctx, call)
				if err != nil || result.Response.Text != tc.answer {
					t.Fatalf("resumed answer = %q, %v; want %q", result.Response.Text, err, tc.answer)
				}
				_, finished, err := restarted.Execution(ctx, run)
				if err != nil || finished.Status != "succeeded" || len(finished.OutputEntryIDs) != 1 || finished.OutputEntryIDs[0] != modelEntry {
					t.Fatalf("original input did not finish with model entry %s: %+v, %v", modelEntry, finished, err)
				}
			})
		})
	}
}

func TestFailedRequestKeepsEstimateAndReportedUsage(t *testing.T) {
	t.Parallel()
	for _, withUsage := range []bool{false, true} {
		t.Run(fmt.Sprint(withUsage), func(t *testing.T) {
			service := sessionService(t)
			model := generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
				r := llm.Response{}
				if withUsage {
					r.Usage = &llm.Usage{Input: 123, Output: 7, Total: 130}
					r.Metadata = jsontext.Value(`{"providerTokens":130}`)
				}
				return r, fmt.Errorf("connection interrupted")
			})
			_, err := service.Run(t.Context(), agent.Call{Scope: "failure", Key: "estimate", Request: request("read the facts", "summarize"), Model: model})
			if err == nil {
				t.Fatal("failure hidden")
			}
			session, err := service.Store().Resolve(t.Context(), "", "failure", "estimate")
			if err != nil {
				t.Fatal(err)
			}
			entries, err := service.Store().Entries(t.Context(), session.ID, "", 0, 0, 100)
			if err != nil || len(entries) != 2 {
				t.Fatal(entries, err)
			}
			row := entries[1]
			if row.Status != "failed" || row.Usage.IsSQLNull() == withUsage {
				t.Fatal("usage invented or dropped", row.Status, row.Usage)
			}
			if withUsage {
				usage, err := row.Usage.Decode[llm.Usage]()
				if err != nil || usage.Input != 123 || !strings.Contains(string(row.Metadata.Bytes()), "130") {
					t.Fatal("failed provider usage lost", usage, err)
				}
			}
			content, err := service.Store().Content(t.Context(), row.RequestContentID)
			if err != nil {
				t.Fatal(err)
			}
			var snapshot agentmodel.RequestSnapshot
			if err := json.Unmarshal([]byte(content.Data), &snapshot); err != nil || snapshot.InputEstimate.Total <= 0 {
				t.Fatal("failed request estimate lost", err)
			}
		})
	}
}
