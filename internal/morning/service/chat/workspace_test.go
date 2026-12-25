package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func workspaceMissing(err error) bool {
	e, ok := errors.AsType[*model.WorkspaceError](err)
	return ok && e.Code == "not_found"
}

func chatWorkspaceContext(t *testing.T) context.Context {
	return auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
}

func chatWorkspacePatch(t *testing.T, w *workspace.Service, body string) model.WorkspaceWriteResult {
	t.Helper()
	r, err := w.ApplyPatch(chatWorkspaceContext(t), "*** Begin Patch\n*** Request ID: "+uuid.NewV7().String()+"\n*** Atomic: patch\n"+body+"\n*** End Patch")
	if err != nil || r.Status != "committed" {
		t.Fatalf("patch: %+v %v", r, err)
	}
	return r
}

func TestChatDocWriteScratchAndAbsolutePaths(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var step atomic.Int32
		var sessionID string
		var relativeResult string
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			switch step.Add(1) {
			case 1:
				args, _ := json.Marshal(map[string]any{"path": "notes.md", "content": "bad", "requestID": uuid.NewV7().String()})
				return toolCallsResponse(catalogCall("rel", "doc.write", args)), nil
			case 2:
				last := req.Messages[len(req.Messages)-1]
				relativeResult = last.Text()
				if !last.IsError || !strings.Contains(relativeResult, "Expected an absolute virtual path") {
					t.Errorf("relative doc.write did not fail with Correctable absolute path error (isError=%v): %s", last.IsError, relativeResult)
				}
				args, _ := json.Marshal(map[string]any{"path": "/Reports/out.md", "content": "report output", "requestID": uuid.NewV7().String()})
				return toolCallsResponse(catalogCall("abs", "doc.write", args)), nil
			case 3:
				last := req.Messages[len(req.Messages)-1]
				if last.IsError || !strings.Contains(last.Text(), `"committed"`) {
					t.Errorf("absolute doc.write failed: %s", last.Text())
				}
				args, _ := json.Marshal(map[string]any{"path": "/Temp/" + sessionID + "/notes.md", "content": "scratch output", "requestID": uuid.NewV7().String()})
				return toolCallsResponse(catalogCall("temp", "doc.write", args)), nil
			default:
				last := req.Messages[len(req.Messages)-1]
				if last.IsError || !strings.Contains(last.Text(), `"committed"`) {
					t.Errorf("scratch doc.write failed: %s", last.Text())
				}
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Saved.")}, nil
			}
		})
		sessionID = f.ref.SessionID
		w := f.library
		f.service.settings = turnSettings{`{"maxSteps":6}`}
		f.wait(t, f.send(t, "Write docs"))

		if !strings.Contains(relativeResult, "absolute") && !strings.Contains(relativeResult, "path") {
			t.Fatalf("expected actionable path error for relative path, got: %s", relativeResult)
		}
		report, err := w.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/Reports/out.md"})
		if err != nil || report.Node.Content != "report output" {
			t.Fatalf("report doc = %+v, %v", report, err)
		}
		scratch, err := w.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/Temp/" + sessionID + "/notes.md"})
		if err != nil || scratch.Node.Content != "scratch output" {
			t.Fatalf("scratch doc = %+v, %v", scratch, err)
		}
		if _, err := w.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/Chat/" + sessionID}); !workspaceMissing(err) {
			t.Fatalf("unexpected /Chat/<sessionID> directory created: %v", err)
		}
	})
}

func TestChatCatalogDocWriteRelativePathReturnsCorrectableError(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		a := &access{s: f.service, cfg: model.RunConfig{Subject: f.subject, Sessions: []model.SessionRef{f.ref}}}
		ctx := a.toolContext(t.Context())
		adminCtx := chatWorkspaceContext(t)

		countState := func() (nodes int64, receipts int64) {
			t.Helper()
			if err := h.Read().Model(&model.WorkspaceNode{}).Count(&nodes).Error; err != nil {
				t.Fatal(err)
			}
			if err := h.Read().Model(&model.WorkspaceReceipt{}).Count(&receipts).Error; err != nil {
				t.Fatal(err)
			}
			return nodes, receipts
		}

		seedID := uuid.NewV7().String()
		if _, err := f.catalog.Call(ctx, "doc.write", "", rawWorkspaceInput(t, map[string]any{
			"path": "/Seed/base.md", "content": "hello world", "requestID": seedID,
		})); err != nil {
			t.Fatalf("seed doc.write failed: %v", err)
		}
		seedNode, err := f.library.Read(adminCtx, model.WorkspaceTarget{Path: "/Seed/base.md"})
		if err != nil {
			t.Fatal(err)
		}

		beforeNodes, beforeReceipts := countState()

		relCases := []struct {
			name string
			tool string
			args map[string]any
		}{
			{"doc.write", "doc.write", map[string]any{"path": "notes.md", "content": "hello", "requestID": uuid.NewV7().String()}},
			{"doc.write_mkdir", "doc.write", map[string]any{"path": "rel-dir", "mkdir": true, "requestID": uuid.NewV7().String()}},
			{"doc.edit", "doc.edit", map[string]any{"path": "notes.md", "edits": []map[string]any{{"oldText": "a", "newText": "b"}}, "requestID": uuid.NewV7().String()}},
			{"doc.manage_source", "doc.manage", map[string]any{"op": "move", "path": "notes.md", "destination": "/Reports/moved.md", "requestID": uuid.NewV7().String()}},
			{"doc.manage_destination", "doc.manage", map[string]any{"op": "move", "path": "/Seed/base.md", "destination": "moved.md", "ifMatch": seedNode.ETag, "requestID": uuid.NewV7().String()}},
			{"doc.read", "doc.read", map[string]any{"path": "notes.md"}},
			{"doc.list", "doc.list", map[string]any{"path": "notes"}},
			{"doc.search", "doc.search", map[string]any{"q": "hello", "path": "notes"}},
			{"table.create", "table.create", map[string]any{"table": "tasks.data", "fields": []map[string]any{{"name": "Title", "kind": "text"}}, "requestID": uuid.NewV7().String()}},
			{"table.upsert", "table.upsert", map[string]any{"table": "tasks.data", "rows": []map[string]any{{"Title": "a"}}, "requestID": uuid.NewV7().String()}},
			{"table.batch", "table.batch", map[string]any{"items": []map[string]any{{"kind": "check", "table": "tasks.data"}}, "requestID": uuid.NewV7().String()}},
		}
		for _, tc := range relCases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := f.catalog.Call(ctx, tc.tool, "", rawWorkspaceInput(t, tc.args))
				if err == nil || !tool.IsCorrectable(err) {
					t.Fatalf("%s relative path err = %v (Correctable=%v), want non-nil Correctable error", tc.name, err, tool.IsCorrectable(err))
				}
				if !strings.Contains(err.Error(), "absolute virtual path") {
					t.Fatalf("%s error %q lacks absolute-path guidance", tc.name, err.Error())
				}
			})
		}

		afterNodes, afterReceipts := countState()
		if afterNodes != beforeNodes || afterReceipts != beforeReceipts {
			t.Fatalf("relative path rejections mutated state: nodes %d->%d receipts %d->%d", beforeNodes, afterNodes, beforeReceipts, afterReceipts)
		}

		if _, err := f.catalog.Call(ctx, "doc.read", "", rawWorkspaceInput(t, map[string]any{
			"ref": map[string]any{"nodeID": seedNode.Node.ID},
		})); err != nil {
			t.Fatalf("ref-only doc.read failed: %v", err)
		}
		if _, err := f.catalog.Call(ctx, "doc.write", "", rawWorkspaceInput(t, map[string]any{
			"ref": map[string]any{"nodeID": seedNode.Node.ID}, "content": "updated via ref", "ifMatch": seedNode.ETag, "requestID": uuid.NewV7().String(),
		})); err != nil {
			t.Fatalf("ref-only doc.write failed: %v", err)
		}

		for _, target := range []struct{ path, content string }{
			{"/Reports/out.md", "report body"},
			{"/Temp/" + f.ref.SessionID + "/notes.md", "scratch body"},
		} {
			out, err := f.catalog.Call(ctx, "doc.write", "", rawWorkspaceInput(t, map[string]any{
				"path": target.path, "content": target.content, "requestID": uuid.NewV7().String(),
			}))
			if err != nil || !strings.Contains(out, `"committed"`) {
				t.Fatalf("doc.write(%s) = %s, %v", target.path, out, err)
			}
			got, err := f.library.Read(adminCtx, model.WorkspaceTarget{Path: target.path})
			if err != nil || got.Node.Content != target.content {
				t.Fatalf("read back %s = %+v, %v", target.path, got, err)
			}
		}
	})
}

func TestChatDocWriteToReportsDoesNotCreateTempOrChatDir(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var calls atomic.Int32
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if calls.Add(1) == 1 {
				args, _ := json.Marshal(map[string]any{"path": "/Reports/summary.md", "content": "summary", "requestID": uuid.NewV7().String()})
				return toolCallsResponse(catalogCall("write", "doc.write", args)), nil
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Saved.")}, nil
		})
		f.service.settings = turnSettings{`{"maxSteps":3}`}
		f.wait(t, f.send(t, "Write summary"))
		if _, err := f.library.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/Reports/summary.md"}); err != nil {
			t.Fatalf("summary missing: %v", err)
		}
		for _, unwanted := range []string{"/Chat/" + f.ref.SessionID, "/Temp/" + f.ref.SessionID} {
			if _, err := f.library.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: unwanted}); !workspaceMissing(err) {
				t.Fatalf("writing to /Reports/summary.md created %s: %v", unwanted, err)
			}
		}
	})
}

func TestChatWorkspaceMoveTableSurvivesChatDeletion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return llm.Response{}, nil
		})
		w := f.library
		ctx := chatWorkspaceContext(t)
		p := "/Temp/" + f.ref.SessionID
		chatWorkspacePatch(t, w, "*** Add Directory: /Temp\n*** Add Directory: "+p+"\n*** Add Directory: /topic/presale")
		created, err := w.CreateTable(ctx, jsontext.Value(fmt.Sprintf(`{"path":%q,"name":"Customers","fields":[{"name":"need","kind":"text"},{"name":"size","kind":"number","config":{"format":"integer"}}]}`, p+"/collect.data")), "")
		if err != nil || created.Status != "committed" {
			t.Fatalf("table: %+v %v", created, err)
		}
		node, err := w.Read(ctx, model.WorkspaceTarget{Path: p + "/collect.data"})
		if err != nil {
			t.Fatal(err)
		}
		target := jsontext.Value(fmt.Sprintf(`"%s"`, node.Node.ID))
		inserted, err := w.Insert(ctx, target, jsontext.Value(`{"rows":[{"need":"Fictional deployment","size":200}]}`), "")
		if err != nil || inserted.Status != "committed" {
			t.Fatalf("row: %+v %v", inserted, err)
		}
		row := inserted.Items[0]
		chatWorkspacePatch(t, w, "*** Add File: "+p+"/link.md\n+[Customer]("+p+"/collect.data#"+string(row.RowID)+")")
		node, err = w.Read(ctx, model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: node.Node.ID}})
		if err != nil {
			t.Fatal(err)
		}
		moved, err := w.Move(ctx, model.WorkspaceMove{Ref: &model.WorkspaceBinding{NodeID: node.Node.ID}, Destination: "/topic/presale/collect.data", IfMatch: node.ETag, RequestID: uuid.NewV7().String()})
		if err != nil || moved.Status != "committed" {
			t.Fatalf("move: %+v %v", moved, err)
		}
		if err := h.Write().WithContext(t.Context()).Where("id = ?", f.ref.SessionID).Delete(&model.ChatSession{}).Error; err != nil {
			t.Fatal(err)
		}
		rows, err := w.Exact(ctx, target, jsontext.Value(fmt.Sprintf(`{"rows":[%q],"fields":["size"]}`, row.RowID)))
		if err != nil || len(rows.Items) != 1 || rows.Items[0].Row == nil || len(rows.Fields) != 1 || string(rows.Items[0].Row.Values[string(rows.Fields[0].ID)]) != `200` {
			t.Fatalf("old row identity lost: %+v %v", rows, err)
		}
		link, err := w.Read(ctx, model.WorkspaceTarget{Path: p + "/link.md"})
		if err != nil || len(link.Links) != 1 || link.Links[0].State != "resolved" || !strings.Contains(link.Links[0].Path, "/topic/presale/collect.data") {
			t.Fatalf("old formal link broken: %+v %v", link, err)
		}
		var count int64
		if err := h.Read().WithContext(t.Context()).Model(&model.Automation{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("selection created Automation: %d %v", count, err)
		}
		if err := h.Read().WithContext(t.Context()).Model(&model.APIKey{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("selection or move created an access grant: %d %v", count, err)
		}
	})
}

type configuredChatTools struct {
	turnResources
	tools *ai.Service
}

func (r configuredChatTools) ResolveTool(ctx context.Context, id base.ToolID) (tool.ResolvedTool, error) {
	return r.tools.ResolveTool(ctx, id)
}

func TestChatHTTPWriteKeepsWorkspaceLazy(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"catalog"} {
		t.Run(mode, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				var calls atomic.Int32
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					calls.Add(1)
					fmt.Fprint(w, `{"notified":true}`)
				}))
				defer endpoint.Close()
				fixture := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					if calls.Load() == 0 {
						return toolCallsResponse(catalogCall("notify", "fs_notify", jsontext.Value(`{}`))), nil
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Notified.")}, nil
				})
				resources := ai.New(store, nil, fixture.service.tools, nil)
				config, err := sqltype.EncodeJSON(tool.HTTPToolConfig{URL: endpoint.URL, Method: "POST", Headers: []llm.Header{}, InputSchema: jsontext.Value(`{"type":"object"}`)})
				if err != nil {
					t.Fatal(err)
				}
				if err := resources.CreateTool(t.Context(), &model.Tool{ID: "fs_notify", Name: "Notify", Template: "httptool", Config: config}); err != nil {
					t.Fatal(err)
				}
				fixture.service.resources = configuredChatTools{turnResources{fixture.service.tools}, resources}
				fixture.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":3}`}
				fixture.wait(t, fixture.send(t, "Notify the endpoint"))
				if calls.Load() != 1 {
					t.Fatalf("HTTP calls = %d", calls.Load())
				}
				for _, dir := range []string{"/Chat/" + fixture.ref.SessionID, "/Temp/" + fixture.ref.SessionID} {
					if _, err := fixture.library.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: dir}); !workspaceMissing(err) {
						t.Fatalf("HTTP write created directory %s: %v", dir, err)
					}
				}
			})
		})
	}
}

func TestChatWorkspaceNestedScriptCreatesOnlyOnWrite(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var f *turnFixture
		step := 0
		f = newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			p := "/Temp/" + f.ref.SessionID
			code := `export default () => morning.call("doc.list",{path:"/Temp"});`
			if step == 2 {
				if _, err := f.library.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: p}); !workspaceMissing(err) {
					t.Errorf("read-only script created a directory: %v", err)
				}
				args, _ := json.Marshal(map[string]string{"path": p + "/script.md", "content": "Nested script output", "requestID": uuid.NewV7().String()})
				code = `export default () => morning.call("doc.write",` + string(args) + `);`
			}
			if step > 2 {
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), "committed") {
					t.Error("nested output did not commit")
				}
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Saved nested output.")}, nil
			}
			args, _ := json.Marshal(map[string]any{"code": code})
			return toolCallsResponse(llm.ToolCall{ID: uuid.NewV7().String(), Name: "execute", Arguments: args}), nil
		})
		w := f.library
		f.service.settings = turnSettings{`{"maxSteps":4}`}
		run := f.send(t, "Inspect directories, then write through a script.")
		f.wait(t, run)
		file, err := w.Read(chatWorkspaceContext(t), model.WorkspaceTarget{Path: "/Temp/" + f.ref.SessionID + "/script.md"})
		if err != nil || file.Node.Content != "Nested script output" {
			t.Fatalf("script missed scratch output: %+v %v", file, err)
		}
	})
}

func TestChatTableOutputPreparation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"catalog"} {
		for _, operation := range []string{"explicitPreview", "checksOnly", "insert"} {
			t.Run(mode+"/"+operation, func(t *testing.T) {
				dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
					var step int
					var name, expected string
					var args jsontext.Value
					f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
						step++
						if step == 1 {
							return toolCallsResponse(catalogCall("tool-from-provider", name, args)), nil
						}
						last := req.Messages[len(req.Messages)-1]
						if last.IsError || !strings.Contains(last.Text(), expected) {
							t.Errorf("unexpected tool outcome: %s", last.Text())
						}
						return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
					})
					w := f.library
					ctx := chatWorkspaceContext(t)
					created, err := w.CreateTable(ctx, jsontext.Value(`{"path":"/data/preparation.data","fields":[{"name":"Name","kind":"text","primary":true},{"name":"Count","kind":"text"}]}`), "")
					if err != nil || created.Status != "committed" {
						t.Fatalf("seed: %+v %v", created, err)
					}
					seed, err := w.Insert(ctx, jsontext.Value(`"/data/preparation.data"`), jsontext.Value(`{"rows":[{"Name":"First"}]}`), "")
					if err != nil || seed.Status != "committed" {
						t.Fatal(seed, err)
					}
					tableID := created.Items[0].NodeID
					var input any
					var receipts int64
					switch operation {
					case "explicitPreview":
						name, expected = "table.column", `"kind":"preview"`
						input = map[string]any{"op": "convert", "table": tableID, "ifDefinitionETag": created.Items[0].DefinitionETag, "preview": true, "field": "Count", "to": map[string]string{"kind": "number"}}
					case "checksOnly":
						name, expected, receipts = "table.batch", `"status":"unchanged"`, 1
						input = map[string]any{"items": []any{map[string]any{"kind": "check", "table": tableID}, map[string]any{"kind": "checkRow", "table": tableID, "row": seed.Items[0].RowID, "etag": seed.Items[0].ETag}}}
					case "insert":
						name, expected, receipts = "table.upsert", `"status":"applied"`, 1
						input = map[string]any{"table": tableID, "rows": []map[string]string{{"Name": "Second"}}}
					}
					args, err = json.Marshal(input)
					if err != nil {
						t.Fatal(err)
					}
					f.service.settings = turnSettings{`{"maxSteps":3}`}
					count := func() int64 {
						t.Helper()
						var n int64
						if err := handle.Read().Model(&model.WorkspaceReceipt{}).Count(&n).Error; err != nil {
							t.Fatal(err)
						}
						return n
					}
					before := count()
					run := f.send(t, "Execute the selected table operation.")
					f.wait(t, run)
					if step != 2 || count()-before != receipts {
						t.Fatalf("tool steps=%d receipt delta=%d, want 2 and %d", step, count()-before, receipts)
					}
					entries, err := f.agents.Store().Entries(ctx, run.AgentSessionID, run.InputEntryID, 0, 0, 30)
					if err != nil {
						t.Fatal(err)
					}
					var toolEntries int
					for _, entry := range entries {
						if entry.ToolID != name {
							continue
						}
						toolEntries++
						derived := model.DeriveRequestID(model.RequestOrigin{EntryID: string(entry.ID), ToolCallID: entry.ProviderCallID}, 0)
						var matched int64
						if err := handle.Read().Model(&model.WorkspaceReceipt{}).Where("request_id = ?", derived).Count(&matched).Error; err != nil || matched != min(receipts, 1) {
							t.Fatalf("frozen tool entry %s: %d matching receipts, %v", entry.ID, matched, err)
						}
					}
					if toolEntries != 1 {
						t.Fatalf("expected one %s entry, got %d", name, toolEntries)
					}
					for _, unwanted := range []string{"/Chat/" + f.ref.SessionID, "/Temp/" + f.ref.SessionID} {
						if _, err := w.Read(ctx, model.WorkspaceTarget{Path: unwanted}); !workspaceMissing(err) {
							t.Fatalf("%s unexpectedly created %s: %v", operation, unwanted, err)
						}
					}
				})
			})
		}
	}
}

func rawWorkspaceInput(t *testing.T, value any) jsontext.Value {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
