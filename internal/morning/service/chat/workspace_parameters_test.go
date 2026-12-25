package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestChatCorrectsWorkspaceParameters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, entry, function, parameter string }{
		{"execute_outputDir", "execute", "local-place.write", "outputDir"},
		{"call_outputDir", "call", "local-place.write", "outputDir"},
		{"execute_table", "execute", "local-place.write", "table"},
		{"call_table", "call", "local-place.write", "table"},
		{"execute_missing", "execute", "doc.read", "path"},
		{"call_missing", "call", "doc.read", "path"},
		{"execute_invalid_write", "execute", "doc.write", "requestID"},
		{"call_invalid_write", "call", "doc.write", "requestID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				var requests atomic.Int32
				var defaultDirectory string
				reason := tc.parameter
				if tc.parameter == "path" {
					reason = "Target path is missing"
				}
				if tc.parameter == "requestID" {
					reason = "Request ID must be canonical UUIDv7"
				}
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					step := requests.Add(1)
					if step <= 2 {
						var observed model.WorkspaceNode
						readErr := store.WorkspaceRead(t.Context(), func(tx *db.WorkspaceTx) error {
							var err error
							observed, err = tx.Node(model.WorkspaceTarget{Path: defaultDirectory})
							return err
						})
						if step == 1 && !workspaceMissing(readErr) {
							t.Errorf("new Chat already has directory: %s err=%v", defaultDirectory, readErr)
						}
						if step == 2 && !workspaceMissing(readErr) {
							t.Errorf("rejected first call created workspace directory before correction: path=%s node=%s err=%v", defaultDirectory, observed.ID, readErr)
						}
					}
					var req struct {
						Input []struct {
							Type   string `json:"type"`
							Output string `json:"output"`
						} `json:"input"`
					}
					if err := json.UnmarshalRead(r.Body, &req); err != nil {
						t.Error(err)
						w.WriteHeader(500)
						return
					}
					if step == 2 {
						seen := false
						hint := "absolute virtual path"
						if tc.parameter == "outputDir" {
							hint = "Chat supplies the output directory"
						}
						if tc.parameter == "path" || tc.parameter == "requestID" {
							hint = reason
						}
						for _, item := range req.Input {
							if item.Type == "function_call_output" && strings.Contains(item.Output, reason) && strings.Contains(item.Output, hint) {
								seen = true
							}
						}
						if !seen {
							t.Errorf("next model request lacks actionable parameter failure: %+v", req)
						}
					}
					var output []any
					if step <= 2 {
						input := map[string]any{tc.parameter: map[string]string{"path": "relative/target"}}
						if step == 2 {
							input = map[string]any{}
							if tc.parameter == "table" {
								input["table"] = map[string]string{"path": "/Plugins/local-place/items.data"}
							}
						}
						if tc.parameter == "path" {
							input = map[string]any{"path": "/topic/missing"}
							if step == 2 {
								input["path"] = "/data"
							}
						}
						if tc.parameter == "requestID" {
							input = map[string]any{"path": "/data/corrected.md", "content": "corrected", "requestID": "bad"}
							if step == 2 {
								input["requestID"] = uuid.NewV7().String()
							}
						}
						args := map[string]any{"name": tc.function, "args": input}
						if tc.entry == "execute" {
							args = map[string]any{"code": `export default input => morning.call("` + tc.function + `",input)`, "input": input}
						}
						encoded, err := json.Marshal(args)
						if err != nil {
							t.Error(err)
							w.WriteHeader(500)
							return
						}
						id := "failed"
						if step == 2 {
							id = "corrected"
						}
						output = []any{map[string]any{"type": "function_call", "call_id": id, "name": tc.entry, "arguments": string(encoded)}}
					} else {
						output = []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": "Corrected workspace input."}}}}
					}
					w.Header().Set("Content-Type", "application/json")
					if err := json.MarshalWrite(w, map[string]any{"id": "fixture", "status": "completed", "output": output}); err != nil {
						t.Error(err)
					}
				}))
				t.Cleanup(provider.Close)
				client := llm.New(provider.Client(), nil)
				f := newTurnFixture(t, store, h, func(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
					req.Model.BaseURL = provider.URL
					return client.Generate(ctx, req, emit)
				})
				defaultDirectory = "/Chat/" + f.ref.SessionID
				w, catalog, engine := f.library, f.catalog, f.engine
				accepted := &parameterMethodRuntime{service: engine}
				packages := plugin.New(store, catalog, accepted, w, t.TempDir())
				packages.SetAutoApprove(true)
				if err := packages.Initialize(chatWorkspaceContext(t)); err != nil {
					t.Fatal(err)
				}
				ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: f.subject, Management: true})
				if tc.function == "local-place.write" {
					bundle := model.PluginBundle{
						Manifest: model.PluginManifest{
							Name: "local-place", Version: "1.0.0", Description: "Local place", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite}, Templates: []string{"items.data"},
							Tools: map[string]model.PluginTool{"write": {
								Script: "write.js", ReadOnly: false, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`true`),
								Parameters: map[string]string{tc.parameter: tc.parameter},
							}},
						},
						Files: map[string][]byte{"items.data": []byte(`{"name":"Items","fields":[{"name":"text","kind":"text"}]}`), "write.js": []byte(`export default () => ({written:true})`)},
					}
					if _, err := packages.Install(ctx, bundle, ""); err != nil {
						t.Fatal(err)
					}
				}
				catalog.SetInstalledFunctions(packages)
				f.service.settings = turnSettings{`{"maxSteps":4}`}
				if tc.function == "local-place.write" {
					f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4}`}
				}
				f.wait(t, f.send(t, "Correct a workspace parameter"))
				turn := turnMessage(t, f)
				if turn.Status != "succeeded" || turn.Content != "Corrected workspace input." || requests.Load() != 3 {
					t.Fatalf("turn stopped instead of correction: %+v requests=%d", turn, requests.Load())
				}
				if tc.parameter == "requestID" {
					written, err := w.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/data/corrected.md"})
					if err != nil || written.Node.Content != "corrected" {
						t.Fatalf("corrected write: %q %v", written.Node.Content, err)
					}
				}
				if tc.parameter == "table" || tc.parameter == "outputDir" {
					var input map[string]jsontext.Value
					if err := json.Unmarshal(accepted.input, &input); err != nil {
						t.Fatal(err)
					}
					var target model.WorkspaceTarget
					if err := json.Unmarshal(input[tc.parameter], &target); err != nil {
						t.Fatal(err)
					}
					wantPath := "/Plugins/local-place/items.data"
					if tc.parameter == "outputDir" {
						wantPath = "/Plugins/local-place"
						if target.Ref == nil || *target.Ref != accepted.pool {
							t.Fatalf("Chat did not supply the accepted pool: %s", accepted.input)
						}
					}
					if target.Ref == nil || target.Ref.NodeID == "" || target.Ref.AdmissionPath != wantPath {
						t.Fatalf("corrected input was not accepted with stable/default target: %s", accepted.input)
					}
				}
				failed, corrected := false, false
				for _, block := range turnBlocks(t, store, f.ref, turn.ID).Items {
					if block.Type != model.SubmessageTypeTool {
						continue
					}
					data, err := block.DecodeSubmessageData()
					if err != nil {
						t.Fatal(err)
					}
					switch data.CallID {
					case "failed":
						failed = block.Status == "failed" && strings.Contains(data.Error, reason)
						if tc.entry == "execute" && !strings.Contains(data.Output, `"writeAttempted":false`) {
							t.Fatalf("failed execute retained write mark: %+v", data)
						}
					case "corrected":
						corrected = block.Status == "succeeded"
					}
				}
				if !failed || !corrected {
					t.Fatalf("failure/correction blocks absent: failed=%v corrected=%v", failed, corrected)
				}
				if tc.entry == "execute" {
					var calls []scriptmodel.Record
					if err := h.Read().Where("status = ?", "failed").Find(&calls).Error; err != nil {
						t.Fatal(err)
					}
					sawRoot, sawCall := false, false
					for _, call := range calls {
						if call.WriteAttempted {
							t.Fatalf("rejected binding recorded a write: %+v", call)
						}
						sawRoot = sawRoot || call.Name == "execute"
						sawCall = sawCall || call.Name == tc.function
					}
					if !sawRoot || !sawCall {
						t.Fatalf("failed call receipts missing: %+v", calls)
					}
				}
			})
		})
	}
}

// Parameter acceptance is under test; method bodies only read the accepted target through the real runtime.
type parameterMethodRuntime struct {
	service *scriptservice.Service
	input   jsontext.Value
	pool    model.WorkspaceBinding
}

func (r *parameterMethodRuntime) Run(ctx context.Context, req runtime.Request) (runtime.Result, error) {
	r.input = append(jsontext.Value(nil), req.Input...)
	var input map[string]jsontext.Value
	if err := json.Unmarshal(req.Input, &input); err != nil {
		return runtime.Result{}, err
	}
	var env struct {
		Pool model.WorkspaceBinding `json:"pool"`
	}
	if err := json.Unmarshal(req.Environment, &env); err != nil {
		return runtime.Result{}, err
	}
	r.pool = env.Pool
	req.Code = `export default input => { morning.call("doc.read",input.table||input.outputDir); return {read:true}; }`
	return r.service.Run(ctx, req)
}
