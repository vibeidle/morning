package http

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"gorm.io/gorm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	management "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
)

type tableWire map[string]any

func portJSON(t *testing.T, v any) jsontext.Value {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func portDecode[T any](t *testing.T, raw jsontext.Value) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode: %v; %.600s", err, raw)
	}
	return v
}

func (f tablePortFixture) envelope(t *testing.T, method, path string, body any, key, authorization string, status int) jsontext.Value {
	t.Helper()
	var raw jsontext.Value
	if body != nil {
		raw = portJSON(t, body)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(raw))
	if len(raw) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	req.Header.Set("Authorization", authorization)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s: want %d, got %d: %.800s", method, path, status, w.Code, w.Body.Bytes())
	}
	return w.Body.Bytes()
}

func (f tablePortFixture) http(t *testing.T, method, path string, body any, key, authorization string, status int) jsontext.Value {
	t.Helper()
	raw := f.envelope(t, method, path, body, key, authorization, status)
	var envelope struct {
		Code string         `json:"code"`
		Data jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || (status == 200) != (envelope.Code == "ok") {
		t.Fatalf("bad envelope: %.800s, %v", raw, err)
	}
	return envelope.Data
}

func (f tablePortFixture) resource(t *testing.T, verb, path string, input any) jsontext.Value {
	t.Helper()
	return f.http(t, verb, "/workspace"+path, input, "", "Bearer synthetic", 200)
}
func (f tablePortFixture) tool(t *testing.T, name string, input any) jsontext.Value {
	t.Helper()
	if name == "call" {
		ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true})
		selected, err := f.registry.Resolve(name, name, "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := f.registry.Execute(ctx, selected, portJSON(t, input), true, false)
		if err != nil {
			t.Fatal(err)
		}
		return jsontext.Value(raw)
	}
	wire := f.http(t, "POST", "/call", tableWire{"name": name, "args": input}, "", "synthetic", 200)
	out := portDecode[CallFunctionResp](t, wire)
	if !jsontext.Value(out.Output).IsValid() {
		t.Fatalf("%s: %.600s", name, out.Output)
	}
	return jsontext.Value(out.Output)
}
func committed(t *testing.T, raw jsontext.Value) model.WorkspaceWriteResult {
	t.Helper()
	r := portDecode[model.WorkspaceWriteResult](t, raw)
	if r.Status != "committed" || r.Committed == nil || !*r.Committed || len(r.Items) == 0 {
		t.Fatalf("expected committed receipt: %.1000s", raw)
	}
	return r
}
func (f tablePortFixture) create(t *testing.T, input tableWire) (string, model.WorkspaceWriteItem) {
	t.Helper()
	item := committed(t, f.resource(t, "POST", "/tables", input)).Items[0]
	if item.NodeID.Validate() != nil || item.DefaultViewID.Validate() != nil || item.DefinitionETag == "" || item.DefaultViewETag == "" {
		t.Fatalf("missing creation identity: %+v", item)
	}
	return "/tables/" + string(item.NodeID), item
}

func TestCreateTableFullText(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		fields := []TableFieldInput{{Name: "Title", Kind: "text"}, {Name: "Count", Kind: "number"}, {Name: "Notes", Kind: "text"}}
		for _, mode := range []string{"default", "opt-out", "chat"} {
			t.Run(mode, func(t *testing.T) {
				location := "/data/" + mode + ".data"
				var raw jsontext.Value
				if mode == "chat" {
					args := tableWire{"table": location, "fields": fields}
					raw = fixture.tool(t, "call", tableWire{"name": "table.create", "args": args})
				} else {
					input := TableCreateReq{Path: location, Fields: fields}
					if mode == "opt-out" {
						input.FullText = []string{}
					}
					raw = fixture.resource(t, "POST", "/tables", input)
				}
				path := "/tables/" + string(committed(t, raw).Items[0].NodeID)
				definition := portDecode[model.TableRead](t, fixture.resource(t, "GET", path, nil))
				want := []base.WorkspaceFieldID{definition.Fields[0].ID, definition.Fields[2].ID}
				if mode == "opt-out" {
					want = []base.WorkspaceFieldID{}
				}
				if definition.FullText == nil || !slices.Equal(definition.FullText, want) {
					t.Errorf("fullText = %v, want %v", definition.FullText, want)
				}
				row := tableWire{"Title": "compass", "Count": 7, "Notes": "lantern"}
				inserted := committed(t, fixture.resource(t, "POST", path+"/rows", tableWire{"rows": []tableWire{row}})).Items[0]
				for _, word := range []string{"compass", "lantern"} {
					search := tableWire{"query": word, "table": tableWire{"path": location}}
					items := portDecode[WorkspaceSearchResp](t, fixture.resource(t, "POST", "/search", search)).Items
					if mode == "opt-out" {
						if len(items) != 0 {
							t.Errorf("search %q: got %v, want no rows", word, items)
						}
					} else if len(items) != 1 || items[0].RowID != string(inserted.RowID) {
						t.Errorf("search %q: got %v, want row %s", word, items, inserted.RowID)
					}
				}
			})
		}
	})
}

func TestTablePortsRejectRetiredBusinessConstraints(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		const tablePath = "/data/ports.data"
		path, table := fixture.create(t, tableWire{"path": tablePath, "fields": []tableWire{
			{"name": "Name", "kind": "text"},
			{"name": "Link", "kind": "relation", "config": tableWire{"table": tablePath}},
		}})
		committed(t, fixture.resource(t, "POST", path+"/rows", tableWire{"rows": []tableWire{{"Name": "Anchor"}}}))
		readRows := func(t *testing.T) []TableRowValueResp {
			t.Helper()
			return portDecode[RowsPageResp](t, fixture.resource(t, "POST", path+"/rows/query", tableWire{"limit": 100})).Items
		}
		before := readRows(t)
		if len(before) != 1 {
			t.Fatalf("expected one original row: %+v", before)
		}
		locator := tableWire{"key": tableWire{"Name": "Anchor"}}
		rows := []tableWire{{"Name": "Second"}}
		fields := []tableWire{{"name": "Name", "kind": "text"}}
		fieldsRequired := []tableWire{{"name": "Name", "kind": "text", "required": false}}
		for _, tc := range []struct {
			name, tool, method, resource, code, diagnostic string
			body, args                                     tableWire
			resourceStatus                                 int
		}{
			{"rowKey", "table.create", "POST", "/tables", "invalid_config", "unexpected rowKey", tableWire{"path": "/data/retired.data", "fields": fields, "rowKey": []string{"Name"}}, tableWire{"table": "/data/retired.data", "fields": fields, "rowKey": []string{"Name"}}, 400},
			{"required", "table.create", "POST", "/tables", "invalid_config", "unexpected required", tableWire{"path": "/data/retired.data", "fields": fieldsRequired}, tableWire{"table": "/data/retired.data", "fields": fieldsRequired}, 200},
			{"exact", "table.query", "POST", path + "/rows/query", "invalid_reference", "/rows/0", tableWire{"rows": []tableWire{locator}}, nil, 400},
			{"update", "table.upsert", "PATCH", path + "/rows", "invalid_reference", "/updates/0/row", tableWire{"updates": []tableWire{{"row": locator, "set": tableWire{"Name": "Changed"}}}}, nil, 200},
			{"relation", "table.upsert", "POST", path + "/rows", "invalid_reference", "/rows/0/Link", tableWire{"rows": []tableWire{{"Link": locator}}}, nil, 200},
			{"onKeyConflict", "table.upsert", "POST", path + "/rows", "invalid_field", "unexpected onKeyConflict", tableWire{"rows": rows, "onKeyConflict": "keep"}, nil, 400},
		} {
			t.Run(tc.name, func(t *testing.T) {
				unchanged := func(t *testing.T) {
					t.Helper()
					if after := readRows(t); !reflect.DeepEqual(after, before) {
						t.Fatalf("rejected input changed rows: got %+v, want %+v", after, before)
					}
				}
				args := tc.args
				if args == nil {
					args = tableWire{"table": table.NodeID}
					maps.Copy(args, tc.body)
				}
				call := tableWire{"name": tc.tool, "args": args}
				checkReceipt := func(t *testing.T, raw jsontext.Value, fieldPath string) *model.WorkspaceError {
					t.Helper()
					receipt := portDecode[model.WorkspaceWriteResult](t, raw)
					if receipt.Status != "failed" || receipt.Error == nil || receipt.Committed == nil || *receipt.Committed {
						t.Fatalf("expected failed uncommitted receipt: %s", raw)
					}
					if fieldPath != "" && receipt.Error.FieldPath != fieldPath {
						t.Fatalf("want failure at %q, got %s", fieldPath, raw)
					}
					return receipt.Error
				}
				toolDetail := tc.diagnostic
				if tc.name == "exact" {
					toolDetail = "Expected a reference to the configured target"
				}
				receiptPath := ""
				if tc.name == "relation" {
					receiptPath = tc.diagnostic
				}
				check := func(t *testing.T, status int, detail string) {
					t.Helper()
					if status != http.StatusBadRequest || !strings.Contains(detail, toolDetail) {
						t.Fatalf("want 400 rejection naming %q, got %d: %q", toolDetail, status, detail)
					}
				}
				t.Run("resource", func(t *testing.T) {
					data := fixture.http(t, tc.method, "/workspace"+tc.resource, tc.body, "", "synthetic", tc.resourceStatus)
					var problem *model.WorkspaceError
					if tc.resourceStatus == http.StatusOK {
						fieldPath := ""
						if tc.name == "relation" {
							fieldPath = tc.diagnostic
						}
						problem = checkReceipt(t, data, fieldPath)
					} else {
						problem = new(portDecode[model.WorkspaceError](t, data))
					}
					if problem.Code != tc.code {
						t.Fatalf("want %s, got %s", tc.code, data)
					}
					unchanged(t)
				})
				t.Run("catalog_http", func(t *testing.T) {
					if tc.resourceStatus == http.StatusOK {
						result := portDecode[CallFunctionResp](t, fixture.http(t, "POST", "/call", call, "", "synthetic", 200))
						if problem := checkReceipt(t, jsontext.Value(result.Output), receiptPath); problem.Code != tc.code {
							t.Fatalf("want %s, got %+v", tc.code, problem)
						}
						unchanged(t)
						return
					}
					result := portDecode[basehttp.Response](t, fixture.envelope(t, "POST", "/call", call, "", "synthetic", 400))
					if result.Code == "" || result.Code == "ok" || !strings.Contains(result.Message, toolDetail) {
						t.Fatalf("want 400 rejection naming %q, got %+v", toolDetail, result)
					}
				})
				t.Run("chat_dispatch", func(t *testing.T) {
					ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true})
					selected, input, err := fixture.catalog.ResolveCall(ctx, agenttool.ResolvedTool{ID: "call"}, portJSON(t, call))
					if err != nil {
						t.Fatal(err)
					}
					output, err := fixture.catalog.Execute(ctx, selected, input)
					if tc.resourceStatus == http.StatusOK {
						if err != nil {
							t.Fatal(err)
						}
						if problem := checkReceipt(t, jsontext.Value(output), receiptPath); problem.Code != tc.code {
							t.Fatalf("want %s, got %+v", tc.code, problem)
						}
						unchanged(t)
						return
					}
					if err == nil || output != "" || !agenttool.IsCorrectable(err) {
						t.Fatalf("want a correctable rejection without execution, got %s (%v)", output, err)
					}
					report := errors.Describe(err)
					check(t, errhttp.Status(report.Kind), report.Detail)
				})
			})
		}
	})
}

func TestTableReceiptRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		path, table := fixture.create(t, tableWire{"path": "/data/replay.data"})
		path = "/workspace" + path + "/rows"
		insert := func(name string) tableWire {
			return tableWire{"rows": []tableWire{{"Name": name}}, "requestID": uuid.NewV7().String()}
		}
		good, bad := insert("Once"), insert("Invalid")
		bad["rows"] = []tableWire{{"Absent": "invalid"}}
		original := committed(t, fixture.http(t, "POST", path, good, "", "synthetic", 200))
		failed := portDecode[model.WorkspaceWriteResult](t, fixture.http(t, "POST", path, bad, "", "synthetic", 200))
		if failed.Error == nil || failed.Error.Code != "unknown_field" {
			t.Fatal(failed)
		}
		var failNext atomic.Bool
		queries := handle.Write().Callback().Query()
		const fault = "test:fail_first_receipt_read"
		if err := queries.Before("gorm:query").Register(fault, func(tx *gorm.DB) {
			if tx.Statement.Table == "workspace_receipts" && failNext.Swap(false) {
				_ = tx.AddError(stderrors.New("injected receipt read failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := queries.Remove(fault); err != nil {
				t.Error(err)
			}
		})
		replay := func(t *testing.T, body tableWire, status int) jsontext.Value {
			t.Helper()
			failNext.Store(true)
			raw := fixture.http(t, "POST", path, body, "", "synthetic", status)
			if failNext.Load() {
				t.Fatal("receipt lookup did not encounter the fault")
			}
			return raw
		}
		t.Run("committed", func(t *testing.T) {
			result := committed(t, replay(t, good, 200))
			if result.RequestID != original.RequestID || result.Items[0].RowID != original.Items[0].RowID {
				t.Fatal(result)
			}
		})
		t.Run("failed", func(t *testing.T) {
			result := portDecode[model.WorkspaceWriteResult](t, replay(t, bad, 200))
			if result.RequestID != failed.RequestID || result.Status != "failed" || result.Committed == nil || *result.Committed || result.Error == nil || result.Error.Code != failed.Error.Code {
				t.Fatal(result)
			}
		})
		t.Run("different intent", func(t *testing.T) {
			other := insert("Different")
			other["requestID"] = original.RequestID
			if problem := portDecode[model.WorkspaceError](t, replay(t, other, 409)); problem.Code != "idempotency_conflict" {
				t.Fatal(problem)
			}
		})
		t.Run("unknown", func(t *testing.T) {
			body := insert("Uncertain")
			result := portDecode[model.WorkspaceWriteResult](t, replay(t, body, 500))
			if result.RequestID != body["requestID"] || result.Status != "outcome_unknown" || result.Committed != nil || len(result.Items) != 0 {
				t.Fatal(result)
			}
		})
		t.Run("different principal", func(t *testing.T) {
			ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: "other-admin", Kind: auth.APIKey, APIKeyID: "other-admin", Admin: true})
			failNext.Store(true)
			result, err := fixture.domain.Insert(ctx, portJSON(t, table.NodeID), portJSON(t, good), "")
			if err == nil || failNext.Load() || result.RequestID != original.RequestID || result.Status != "outcome_unknown" || result.Committed != nil || len(result.Items) != 0 {
				t.Fatal(result, err)
			}
		})
		t.Run("file receipt", func(t *testing.T) {
			ctx := auth.WithPrincipal(t.Context(), fixture.accounts.principal.Load())
			patch := "*** Begin Patch\n*** Request ID: " + uuid.NewV7().String() + "\n*** Add File: /data/once.md\n+once\n*** End Patch\n"
			first, err := fixture.domain.ApplyPatch(ctx, patch)
			if err != nil || first.Status != "committed" {
				t.Fatal(first, err)
			}
			failNext.Store(true)
			result, err := fixture.domain.ApplyPatch(ctx, patch)
			if err != nil || failNext.Load() || result.Status != "committed" || result.RequestID != first.RequestID || len(result.Items) != 1 || result.Items[0].NodeID != first.Items[0].NodeID {
				t.Fatal(result, err)
			}
		})
	})
}

func TestTableFieldInputPointers(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		path, created := fixture.create(t, tableWire{"path": "/data/fields.data", "fields": []tableWire{{"name": "Stage", "kind": "select"}}})
		bad := tableWire{"name": "Amount", "kind": "number", "config": tableWire{"format": "not-a-format"}}
		check := func(t *testing.T, raw jsontext.Value, pointer string) {
			t.Helper()
			result := portDecode[model.WorkspaceWriteResult](t, raw)
			lookup := fixture.resource(t, "GET", "/writes/"+result.RequestID, nil)
			for _, receipt := range []model.WorkspaceWriteResult{result, portDecode[model.WorkspaceWriteResult](t, lookup)} {
				if receipt.Status != "failed" || len(receipt.Items) != 1 {
					t.Fatal(receipt)
				}
				for _, problem := range []*model.WorkspaceError{receipt.Error, receipt.Items[0].Error} {
					if problem == nil {
						t.Fatal("missing field diagnostic")
					}
					if problem.Code != "invalid_config" || problem.FieldPath != pointer {
						t.Fatalf("want %s for submitted field, got %s at %q", pointer, problem.Code, problem.FieldPath)
					}
				}
			}
		}
		t.Run("field resource", func(t *testing.T) {
			check(t, fixture.resource(t, "POST", path+"/fields", tableWire{"ifDefinitionETag": created.DefinitionETag, "field": bad}), "/field/config/format")
		})
		t.Run("catalog operation", func(t *testing.T) {
			check(t, fixture.tool(t, "table.column", tableWire{"op": "add", "table": created.NodeID, "ifDefinitionETag": created.DefinitionETag, "field": bad}), "/field/config/format")
		})
		t.Run("option admission", func(t *testing.T) {
			patch := tableWire{"ifDefinitionETag": created.DefinitionETag, "optionOps": []tableWire{{"op": "add", "name": "New", "before": nil}}}
			problem := portDecode[model.WorkspaceError](t, fixture.http(t, "PATCH", "/workspace"+path+"/fields/Stage", patch, "", "synthetic", 400))
			if problem.Code != "invalid_field" || problem.FieldPath != "/optionOps/0/before" {
				t.Fatal(problem)
			}
		})
		t.Run("direct conversion", func(t *testing.T) {
			input := tableWire{"ifDefinitionETag": created.DefinitionETag, "to": tableWire{"kind": "number", "config": tableWire{"format": "bad"}}}
			result := portDecode[model.WorkspaceWriteResult](t, fixture.http(t, "POST", "/workspace"+path+"/fields/Stage/convert", input, "", "synthetic", 200))
			if result.Status != "failed" || result.Error.Code != "invalid_config" || result.Error.FieldPath != "/to/config/format" {
				t.Fatal(result)
			}
		})
	})
}

func TestRemovedTableFieldKindsRejectedAcrossEntrypoints(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		path, created := fixture.create(t, tableWire{"path": "/data/removed-kinds.data"})
		for _, kind := range []string{"json", "formula"} {
			t.Run(kind, func(t *testing.T) {
				field := tableWire{"name": "Rejected", "kind": kind}
				check := func(t *testing.T, raw jsontext.Value) {
					t.Helper()
					result := portDecode[model.WorkspaceWriteResult](t, raw)
					if result.Status != "failed" || len(result.Items) != 1 || result.Items[0].Error == nil || result.Items[0].Error.Code != "invalid_config" || result.Items[0].Error.Message != "Unknown field kind" {
						t.Fatalf("removed %s kind was not rejected: %+v", kind, result)
					}
				}
				t.Run("HTTP", func(t *testing.T) {
					check(t, fixture.resource(t, "POST", path+"/fields", tableWire{"ifDefinitionETag": created.DefinitionETag, "field": field}))
				})
				t.Run("table.column tool", func(t *testing.T) {
					check(t, fixture.tool(t, "table.column", tableWire{"op": "add", "table": created.NodeID, "ifDefinitionETag": created.DefinitionETag, "field": field}))
				})
			})
		}
		etag := created.DefinitionETag
		for _, kind := range []string{"identity", "message", "session"} {
			t.Run("native-"+kind, func(t *testing.T) {
				httpRes := committed(t, fixture.resource(t, "POST", path+"/fields", tableWire{
					"ifDefinitionETag": etag,
					"field":            tableWire{"name": "HTTP_" + kind, "kind": kind, "config": tableWire{"multiple": true}},
				}))
				etag = httpRes.Items[0].DefinitionETag
				toolRes := committed(t, fixture.tool(t, "table.column", tableWire{
					"op":               "add",
					"table":            created.NodeID,
					"ifDefinitionETag": etag,
					"field":            tableWire{"name": "Tool_" + kind, "kind": kind},
				}))
				etag = toolRes.Items[0].DefinitionETag
			})
		}
	})
}

func TestLosslessTableConversionCommitsWithoutPreview(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		for _, sample := range []string{"empty", "convertible"} {
			t.Run(sample, func(t *testing.T) {
				path, created := fixture.create(t, tableWire{"path": "/data/" + sample + ".data", "fields": []tableWire{{"name": "Amount", "kind": "text"}}})
				if sample == "convertible" {
					committed(t, fixture.resource(t, "POST", path+"/rows", tableWire{"rows": []tableWire{{"Amount": "12"}}}))
				}
				converted := committed(t, fixture.resource(t, "POST", path+"/fields/Amount/convert", tableWire{"ifDefinitionETag": created.DefinitionETag, "to": tableWire{"kind": "number"}}))
				definition := portDecode[model.TableRead](t, fixture.resource(t, "GET", path, nil))
				if definition.Fields[0].Kind != "number" || definition.DefinitionETag != converted.Items[0].DefinitionETag {
					t.Fatalf("expected one committed conversion, got %s at %s", definition.Fields[0].Kind, definition.DefinitionETag)
				}
				if sample == "convertible" {
					rows := portDecode[model.RowsPage](t, fixture.resource(t, "POST", path+"/rows/query", tableWire{}))
					if len(rows.Items) != 1 || string(rows.Items[0].Values[string(definition.Fields[0].ID)]) != "12" {
						t.Fatalf("convertible value was not kept as a number: %+v", rows.Items)
					}
				}
			})
		}
	})
}

func TestWorkspaceFieldTableGuardPorts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		path, created := fixture.create(t, tableWire{"path": "/data/field-guard.data", "fields": []TableFieldInput{{Name: "Notes", Kind: "text"}}})
		observed := portDecode[model.TableRead](t, fixture.resource(t, "GET", path, nil))
		guard := func(extra tableWire) tableWire {
			extra["ifTableMatch"] = "older-table-version"
			extra["ifDefinitionETag"] = observed.DefinitionETag
			return extra
		}
		fieldPath := path + "/fields/Notes"
		query := url.Values{"ifTableMatch": {"older-table-version"}, "ifDefinitionETag": {observed.DefinitionETag}, "force": {"true"}}
		for _, test := range []struct {
			name string
			call func(*testing.T) jsontext.Value
		}{
			{"add", func(t *testing.T) jsontext.Value {
				return fixture.resource(t, "POST", path+"/fields", guard(tableWire{"field": TableFieldInput{Name: "New", Kind: "text"}}))
			}},
			{"configure", func(t *testing.T) jsontext.Value {
				return fixture.resource(t, "PATCH", fieldPath, guard(tableWire{"name": "Renamed"}))
			}},
			{"convert", func(t *testing.T) jsontext.Value {
				return fixture.resource(t, "POST", fieldPath+"/convert", guard(tableWire{"force": true, "to": tableWire{"kind": "number"}}))
			}},
			{"remove", func(t *testing.T) jsontext.Value {
				return fixture.resource(t, "DELETE", fieldPath+"?"+query.Encode(), nil)
			}},
			{"agent", func(t *testing.T) jsontext.Value {
				args := guard(tableWire{"op": "convert", "table": created.NodeID, "force": true, "field": "Notes", "to": tableWire{"kind": "number"}})
				return fixture.tool(t, "call", tableWire{"name": "table.column", "args": args})
			}},
		} {
			t.Run(test.name, func(t *testing.T) {
				result := portDecode[model.WorkspaceWriteResult](t, test.call(t))
				if result.Status != "failed" || result.Error == nil || result.Error.Code != "etag_conflict" || result.Error.CurrentETag != observed.TableETag {
					t.Fatalf("guard did not reach the field service: %+v", result)
				}
			})
		}
	})
}

func TestWorkspaceFieldTableGuardPresencePorts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		newTable := func(name string) (string, model.TableRead, string) {
			path, _ := fixture.create(t, tableWire{"path": "/data/" + name + ".data", "fields": []TableFieldInput{{Name: "Notes", Kind: "text"}, {Name: "Title", Kind: "text"}}})
			row := committed(t, fixture.resource(t, "POST", path+"/rows", tableWire{"rows": []tableWire{{"Notes": "not numeric", "Title": "original title"}}})).Items[0]
			created := portDecode[model.TableRead](t, fixture.resource(t, "GET", path, nil))
			return path, created, string(row.RowID)
		}
		assertOriginal := func(t *testing.T, path string, definition model.TableRead, rowID string) {
			t.Helper()
			current := portDecode[model.TableRead](t, fixture.resource(t, "GET", path, nil))
			rows := portDecode[RowsPageResp](t, fixture.resource(t, "POST", path+"/rows/query", tableWire{"limit": 10}))
			fields := make(map[string]model.TableFieldInfo)
			for _, field := range current.Fields {
				fields[field.Name] = field
			}
			if fields["Notes"].Kind != "text" || len(rows.Items) != 1 || rows.Items[0].RowID != rowID || rows.Items[0].Values[string(fields["Notes"].ID)] != "not numeric" || rows.Items[0].Values[string(fields["Title"].ID)] != "original title" {
				t.Fatalf("rejected field edit changed original value: definition=%+v rows=%+v", current.Fields, rows.Items)
			}
		}
		assertConflict := func(t *testing.T, raw jsontext.Value, current string) {
			t.Helper()
			result := portDecode[model.WorkspaceWriteResult](t, raw)
			if result.Status != "failed" || result.Error == nil || result.Error.Code != "etag_conflict" || result.Error.CurrentETag != current {
				t.Fatalf("expected etag_conflict with current ETag %q, got %+v", current, result)
			}
		}

		t.Run("convert_empty_body_value", func(t *testing.T) {
			path, definition, rowID := newTable("guard-empty-convert")
			raw := fixture.resource(t, "POST", path+"/fields/Notes/convert", tableWire{"ifDefinitionETag": definition.DefinitionETag, "ifTableMatch": "", "force": true, "to": tableWire{"kind": "number"}})
			assertConflict(t, raw, definition.TableETag)
			assertOriginal(t, path, definition, rowID)
		})

		t.Run("delete_empty_query_value", func(t *testing.T) {
			path, definition, rowID := newTable("guard-empty-delete")
			query := url.Values{"ifDefinitionETag": {definition.DefinitionETag}, "ifTableMatch": {""}, "force": {"true"}}
			raw := fixture.resource(t, "DELETE", path+"/fields/Notes?"+query.Encode(), nil)
			assertConflict(t, raw, definition.TableETag)
			assertOriginal(t, path, definition, rowID)
		})

		t.Run("forced_omitted_guard_rejected", func(t *testing.T) {
			path, definition, rowID := newTable("guard-omitted-forced")
			convertBody := tableWire{"ifDefinitionETag": definition.DefinitionETag, "force": true, "to": tableWire{"kind": "number"}}
			convertErr := portDecode[model.WorkspaceError](t, fixture.http(t, "POST", "/workspace"+path+"/fields/Notes/convert", convertBody, "", "Bearer synthetic", http.StatusBadRequest))
			if convertErr.Code != "invalid_field" || convertErr.FieldPath != "/ifTableMatch" {
				t.Fatalf("expected invalid_field at /ifTableMatch for convert without guard, got %+v", convertErr)
			}
			assertOriginal(t, path, definition, rowID)

			deleteQuery := url.Values{"ifDefinitionETag": {definition.DefinitionETag}, "force": {"true"}}
			deleteErr := portDecode[model.WorkspaceError](t, fixture.http(t, "DELETE", "/workspace"+path+"/fields/Notes?"+deleteQuery.Encode(), nil, "", "Bearer synthetic", http.StatusBadRequest))
			if deleteErr.Code != "invalid_field" || deleteErr.FieldPath != "/ifTableMatch" {
				t.Fatalf("expected invalid_field at /ifTableMatch for delete without guard, got %+v", deleteErr)
			}
			assertOriginal(t, path, definition, rowID)

			agentCall := tableWire{"name": "table.column", "args": tableWire{"op": "convert", "table": definition.ID, "ifDefinitionETag": definition.DefinitionETag, "force": true, "field": "Notes", "to": tableWire{"kind": "number"}}}
			agentResp := portDecode[basehttp.Response](t, fixture.envelope(t, "POST", "/call", agentCall, "", "synthetic", http.StatusBadRequest))
			if agentResp.Code == "" || agentResp.Code == "ok" || !strings.Contains(agentResp.Message, "ifTableMatch") {
				t.Fatalf("expected 400 referencing ifTableMatch for table.column without guard, got %+v", agentResp)
			}
			assertOriginal(t, path, definition, rowID)

			ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true})
			selected, input, err := fixture.catalog.ResolveCall(ctx, agenttool.ResolvedTool{ID: "call"}, portJSON(t, agentCall))
			if err != nil {
				t.Fatal(err)
			}
			output, err := fixture.catalog.Execute(ctx, selected, input)
			if err == nil || output != "" || !agenttool.IsCorrectable(err) {
				t.Fatalf("expected correctable invalid_field for chat table.column without guard, got output=%q err=%v", output, err)
			}
			report := errors.Describe(err)
			if errhttp.Status(report.Kind) != http.StatusBadRequest || !strings.Contains(report.Detail, "ifTableMatch") {
				t.Fatalf("expected 400 referencing ifTableMatch for chat table.column without guard, got %+v", report)
			}
			assertOriginal(t, path, definition, rowID)
		})

		t.Run("lossless_omitted_guard_commits", func(t *testing.T) {
			path, definition, rowID := newTable("guard-omitted-lossless")
			committed(t, fixture.resource(t, "PATCH", path+"/fields/Notes", tableWire{"ifDefinitionETag": definition.DefinitionETag, "name": "Remarks"}))
			current := portDecode[model.TableRead](t, fixture.resource(t, "GET", path, nil))
			rows := portDecode[RowsPageResp](t, fixture.resource(t, "POST", path+"/rows/query", tableWire{"limit": 10}))
			fields := make(map[string]model.TableFieldInfo)
			for _, field := range current.Fields {
				fields[field.Name] = field
			}
			if _, ok := fields["Remarks"]; !ok || len(rows.Items) != 1 || rows.Items[0].RowID != rowID || rows.Items[0].Values[string(fields["Remarks"].ID)] != "not numeric" {
				t.Fatalf("lossless edit without ifTableMatch did not commit cleanly: definition=%+v rows=%+v", current.Fields, rows.Items)
			}
		})
	})
}

func TestWorkspaceFieldReceiptIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		path, creation := f.create(t, tableWire{"path": "/data/leads"})
		read := func() model.TableRead { return portDecode[model.TableRead](t, f.resource(t, "GET", path, nil)) }
		d := read()
		if d.ID != creation.NodeID || d.Name != "leads" || len(d.Fields) != 1 || d.Primary == nil || *d.Primary != d.Fields[0].ID || d.DefaultView.View.ID != creation.DefaultViewID || d.DefaultView.ViewETag != creation.DefaultViewETag {
			t.Fatalf("bare table or view: %+v", d)
		}
		add := func(name, tag string) model.WorkspaceWriteItem {
			return committed(t, f.resource(t, "POST", path+"/fields", tableWire{"field": tableWire{"name": name, "kind": "text"}, "ifDefinitionETag": tag})).Items[0]
		}
		original := add("A/B", d.DefinitionETag)
		literal := add("A%2FB", original.DefinitionETag)
		rename := committed(t, f.resource(t, "PATCH", path+"/fields/A%2FB", tableWire{"ifDefinitionETag": literal.DefinitionETag, "name": "Old"})).Items[0]
		second := committed(t, f.tool(t, "call", tableWire{"name": "table.column", "args": tableWire{"op": "add", "table": creation.NodeID, "ifDefinitionETag": rename.DefinitionETag, "field": tableWire{"name": "A/B", "kind": "text"}}})).Items[0]
		patched := committed(t, f.resource(t, "PATCH", path+"/fields/A%252FB", tableWire{"ifDefinitionETag": second.DefinitionETag, "description": "literal percent"})).Items[0]
		d = read()
		if want := []base.WorkspaceFieldID{d.Fields[0].ID}; !slices.Equal(d.FullText, want) {
			t.Errorf("adding fields changed fullText to %v, want %v", d.FullText, want)
		}
		if len(d.Fields) != 4 || original.FieldID.Validate() != nil || original.FieldID != d.Fields[1].ID || rename.FieldID != original.FieldID || literal.FieldID != d.Fields[2].ID || patched.FieldID != literal.FieldID || second.FieldID != d.Fields[3].ID || second.FieldID == original.FieldID || d.Fields[1].Name != "Old" || d.Fields[2].Name != "A%2FB" || d.Fields[2].Description != "literal percent" || d.Fields[3].Name != "A/B" {
			t.Fatalf("fieldID after rename and same-name replacement: HTTP add=%s rename=%s literal=%s catalog add=%s; fields=%+v", original.FieldID, rename.FieldID, patched.FieldID, second.FieldID, d.Fields)
		}
		view := committed(t, f.resource(t, "POST", path+"/views", tableWire{"name": "Filtered"})).Items[0]
		viewPath := path + "/views/" + string(view.ViewID)
		old := portDecode[model.ViewRead](t, f.resource(t, "GET", viewPath, nil))
		updated := committed(t, f.resource(t, "PATCH", viewPath, tableWire{"ifViewETag": old.ViewETag, "name": "Selected"})).Items[0]
		page := portDecode[model.RowsPage](t, f.resource(t, "POST", path+"/rows/query", tableWire{"view": view.ViewID}))
		if page.Kind != "rows" || page.ViewID != view.ViewID || page.ViewETag == old.ViewETag || page.ViewETag != updated.ViewETag || len(page.Items) != 0 || page.DefinitionETag != d.DefinitionETag {
			t.Fatalf("empty page published wrong view version: %+v", page)
		}
		plain := portDecode[map[string]jsontext.Value](t, f.resource(t, "POST", path+"/rows/query", tableWire{}))
		if plain["viewETag"] != nil || plain["viewID"] != nil {
			t.Fatalf("invented view: %v", plain)
		}
		removed := committed(t, f.resource(t, "DELETE", path+"/views/"+string(creation.DefaultViewID)+"?ifViewETag="+url.QueryEscape(d.DefaultView.ViewETag), nil)).Items[0]
		newDefault := portDecode[model.ViewRead](t, f.resource(t, "GET", path+"/views/"+string(removed.DefaultViewID), nil))
		if !newDefault.IsDefault || newDefault.View.ID != view.ViewID || newDefault.ViewETag != removed.DefaultViewETag {
			t.Fatalf("default successor: %+v %+v", removed, newDefault)
		}
	})
}

func TestWorkspaceCatalogCellFacts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		location := "/data/leads.data"
		path, created := f.create(t, tableWire{"path": location, "fields": []any{tableWire{"name": "Customer", "kind": "text", "primary": true}, tableWire{"name": "Status", "kind": "select", "config": tableWire{"options": []any{tableWire{"name": "New"}, tableWire{"name": "Won"}}}}, tableWire{"name": "Skills", "kind": "multiSelect"}}})
		d := portDecode[model.TableRead](t, f.resource(t, "GET", path, nil))
		status, skills := d.Fields[1], d.Fields[2]
		newID, wonID := status.Config.Options[0].ID, status.Config.Options[1].ID
		insert := committed(t, f.tool(t, "table.upsert", tableWire{"table": location, "rows": []any{tableWire{"Customer": "Customer X", "Status": "New"}}, "returning": tableWire{"fields": []string{"Status"}}})).Items[0]
		if string(portDecode[map[string]jsontext.Value](t, insert.Values)[string(status.ID)]) != fmt.Sprintf("%q", newID) {
			t.Fatal(insert)
		}
		args := tableWire{"table": location, "updates": []any{tableWire{"row": insert.RowID, "set": tableWire{"Status": "Won"}}}}
		normal := f.tool(t, "table.upsert", args)
		got := committed(t, normal).Items[0]
		if got.RowID != insert.RowID || portDecode[map[string]string](t, got.Old)[string(status.ID)] != string(newID) || portDecode[map[string]string](t, got.Values)[string(status.ID)] != string(wonID) {
			t.Fatalf("exact row edit: %+v", got)
		}
		unknown := f.tool(t, "table.upsert", tableWire{"table": location, "updates": []any{tableWire{"row": got.RowID, "set": tableWire{"Status": "Wno"}}}})
		issue := portDecode[model.WorkspaceWriteResult](t, unknown).Items[0].Error
		if issue == nil || issue.Code != "unknown_option" || !slices.Equal(issue.ValidOptions, []string{"New", "Won"}) || issue.OptionsPage == nil || !issue.OptionsPage.Complete {
			t.Fatalf("unknown option: %s", unknown)
		}
		t.Logf("one-cell args=%d, receipt=%d, unknown-option receipt=%d UTF-8 bytes", len(portJSON(t, args)), len(normal), len(unknown))
		opened := committed(t, f.tool(t, "table.upsert", tableWire{"table": location, "createOptions": true, "updates": []any{tableWire{"row": got.RowID, "set": tableWire{"Status": wonID, "Skills": []string{"Go"}}}}, "returning": tableWire{"fields": []string{"Customer"}}})).Items[0]
		if len(opened.CreatedOptions) != 1 || opened.CreatedOptions[0].Name != "Go" || opened.CreatedOptions[0].FieldID != skills.ID || opened.CreatedOptions[0].ID.Validate() != nil || opened.DefinitionETag != created.DefinitionETag {
			t.Fatal(opened)
		}
		afterCreate := portDecode[model.TableRead](t, f.resource(t, "GET", path, nil))
		if len(afterCreate.Fields[2].Config.Options) != 1 || afterCreate.Fields[2].Config.Options[0].Name != "Go" || afterCreate.DefinitionETag != created.DefinitionETag {
			t.Fatalf("created option not persisted with stable definitionETag: %+v", afterCreate)
		}
		edit := tableWire{"ifDefinitionETag": opened.DefinitionETag, "optionOps": []any{tableWire{"op": "remove", "id": wonID}}}
		fieldPath := path + "/fields/" + string(status.ID)
		edit["preview"] = true
		preview := portDecode[model.TableImpact](t, f.resource(t, "PATCH", fieldPath, edit))
		if preview.Action != "removeOption" || preview.Kind != "preview" {
			t.Fatal(preview)
		}
		delete(edit, "preview")
		edit["force"] = true
		edit["ifTableMatch"] = preview.TableETag
		committed(t, f.resource(t, "PATCH", fieldPath, edit))
		conflict := portDecode[model.WorkspaceWriteResult](t, f.tool(t, "table.upsert", tableWire{"table": location, "updates": []any{tableWire{"row": got.RowID, "expect": tableWire{"Status": wonID}, "set": tableWire{"Status": "New"}}}}))
		if conflict.Status != "failed" || conflict.Error == nil || conflict.Error.Code != "cell_conflict" || !slices.Equal(conflict.Error.CurrentMissing, []base.WorkspaceFieldID{status.ID}) {
			t.Fatalf("removed option CAS: %+v", conflict)
		}
		next := committed(t, f.resource(t, "POST", path+"/rows", tableWire{"rows": []any{tableWire{"Customer": "Customer X"}}})).Items[0]
		found := portDecode[model.RowsPage](t, f.tool(t, "table.query", tableWire{"table": location, "titleContains": "Customer X", "fields": []string{}}))
		if len(found.Items) != 2 || found.Items[0].RowID != got.RowID || found.Items[1].RowID != next.RowID || next.RowID == got.RowID {
			t.Fatalf("duplicate display titles: %+v", found)
		}
	})
}

func TestTablePreviewRequestIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		path, created := fixture.create(t, tableWire{"path": "/data/preview-id.data"})
		for _, pair := range []struct{ body, header, code string }{
			{uuid.NewV7().String(), uuid.NewV7().String(), "invalid_field"},
			{"", "", "invalid_field"},
			{"invalid", "", "invalid_field"},
			{"00000000-0000-7000-8000-000000000000", "", "expired_request"},
		} {
			input := tableWire{"ifDefinitionETag": created.DefinitionETag, "to": tableWire{"kind": "number"}, "requestID": pair.body}
			failure := fixture.http(t, "POST", "/workspace"+path+"/fields/Name/convert", input, pair.header, "synthetic", 400)
			if portDecode[model.WorkspaceError](t, failure).Code != pair.code {
				t.Fatalf("preview request identity: %s", failure)
			}
		}
		failure := fixture.http(t, "POST", "/workspace/tables", tableWire{"path": "/data/empty-key.data", "requestID": ""}, "", "synthetic", 400)
		if portDecode[model.WorkspaceError](t, failure).Code != "invalid_field" {
			t.Fatalf("empty creation request ID: %s", failure)
		}
		var count int64
		if err := handle.Read().Model(&model.WorkspaceReceipt{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("invalid inputs must leave only the creation receipt: %d %v", count, err)
		}
	})
}

func TestTableDropAfterMove(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		const observed, moved = "/data/observed.data", "/data/renamed.data"
		path, _ := fixture.create(t, tableWire{"path": observed})
		read := func() model.TableRead { return portDecode[model.TableRead](t, fixture.resource(t, "GET", path, nil)) }
		original := read()
		query := url.Values{"expectedPath": {observed}, "ifDefinitionETag": {original.DefinitionETag}, "ifTableMatch": {original.TableETag}}
		preview := portDecode[model.TableImpact](t, fixture.resource(t, "DELETE", path+"?"+query.Encode()+"&preview=true", nil))
		if preview.Kind != "preview" || preview.Path != observed {
			t.Fatal(preview)
		}
		committed(t, fixture.resource(t, "POST", "/files/move", tableWire{"path": observed, "destination": moved, "ifMatch": original.TableETag, "requestID": uuid.NewV7().String()}))
		receipt := portDecode[model.WorkspaceWriteResult](t, fixture.resource(t, "DELETE", path+"?"+query.Encode(), nil))
		if receipt.Status != "failed" || receipt.Committed == nil || *receipt.Committed || receipt.Error == nil || receipt.Error.Code != "path_conflict" {
			t.Fatalf("drop after move must fail with path_conflict: %v", receipt.Error)
		}
		if current := read(); current.ID != original.ID || current.Path != moved {
			t.Fatal(current)
		}
	})
}

func TestWorkspaceSchemaContinuation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		options := make([]tableWire, 101)
		for i := range options {
			options[i] = tableWire{"name": fmt.Sprintf("%03d-%s", i, strings.Repeat("选", 100))}
		}
		path, creation := f.create(t, tableWire{"path": "/data/dictionary.data", "fields": []any{tableWire{"name": "A/B", "kind": "select", "config": tableWire{"options": options}}}})
		args := tableWire{"table": creation.NodeID, "fields": []string{"A/B"}}
		var all []model.TableOption
		var cursor string
		seen := map[string]bool{}
		for {
			raw := f.tool(t, "table.schema", args)
			page := portDecode[struct {
				Text     string                 `json:"text"`
				Fields   []model.TableFieldInfo `json:"fields"`
				Complete bool                   `json:"complete"`
				Next     string                 `json:"nextCursor"`
			}](t, raw)
			if len(raw) > 32<<10 || !strings.Contains(page.Text, "/data/dictionary.data") {
				t.Fatalf("encoded page %d: %.300s", len(raw), raw)
			}
			for _, field := range page.Fields {
				if field.OptionsPage == nil || field.OptionsPage.Offset != len(all) || field.OptionsPage.Total != 101 || !strings.Contains(page.Text, string(field.ID)) {
					t.Fatalf("dictionary slice: %+v", field.OptionsPage)
				}
				all = append(all, field.Config.Options...)
			}
			if page.Complete {
				break
			}
			if page.Next == "" || seen[page.Next] {
				t.Fatal("missing or repeated continuation")
			}
			if cursor == "" {
				cursor = page.Next
			}
			seen[page.Next] = true
			args["cursor"] = page.Next
		}
		if len(all) != 101 || cursor == "" {
			t.Fatalf("read %d options", len(all))
		}
		for i, opt := range all {
			if opt.Name != options[i]["name"] || opt.ID.Validate() != nil {
				t.Fatalf("wrong option %d: %+v", i, opt)
			}
		}
		miss := portDecode[model.WorkspaceWriteResult](t, f.tool(t, "table.upsert", tableWire{"table": creation.NodeID, "rows": []tableWire{{"A/B": "absent"}}}))
		issue := miss.Error
		if issue == nil || issue.Code != "unknown_option" || issue.OptionsPage == nil || issue.TableID != creation.NodeID || issue.FieldID.Validate() != nil || issue.DefinitionETag != creation.DefinitionETag {
			t.Fatal(miss)
		}
		prefix, position := len(issue.ValidOptions), issue.OptionsPage
		if prefix == 0 || prefix >= len(all) || position.Offset != 0 || position.Total != len(all) || position.Complete || position.NextCursor == "" || !strings.Contains(issue.Message+" "+issue.Hint, fmt.Sprintf("Showing options 1…%d of %d", prefix, len(all))) {
			t.Fatalf("unknown option prefix %d/%d: %+v, hint=%q", prefix, len(all), position, issue.Hint)
		}
		for index, name := range issue.ValidOptions {
			if name != all[index].Name {
				t.Fatalf("wrong prefix at %d: %s", index, name)
			}
		}
		resume := tableWire{"table": issue.TableID, "fields": []base.WorkspaceFieldID{issue.FieldID}, "cursor": position.NextCursor}
		for offset := prefix; offset < len(all); {
			page := portDecode[struct {
				Fields []model.TableFieldInfo `json:"fields"`
				Next   string                 `json:"nextCursor"`
			}](t, f.tool(t, "table.schema", resume))
			if len(page.Fields) != 1 || page.Fields[0].ID != issue.FieldID {
				t.Fatal(page.Fields)
			}
			field := page.Fields[0]
			end := offset + len(field.Config.Options)
			if end <= offset || end > len(all) || field.OptionsPage == nil || field.OptionsPage.Offset != offset || !slices.Equal(field.Config.Options, all[offset:end]) {
				t.Fatalf("continuation skipped or repeated options at %d: %+v", offset, field.OptionsPage)
			}
			offset, resume["cursor"] = end, page.Next
		}
		full := portDecode[map[string]jsontext.Value](t, f.tool(t, "table.schema", tableWire{"table": creation.NodeID, "fields": []string{"A/B"}, "full": true}))
		if full["text"] != nil || full["views"] != nil || !slices.Equal(portDecode[[]model.TableFieldInfo](t, full["fields"])[0].Config.Options, all) {
			t.Fatal("full field differs from pages")
		}
		committed(t, f.resource(t, "PATCH", path, tableWire{"ifDefinitionETag": creation.DefinitionETag, "name": "Renamed"}))
		args["cursor"] = cursor
		f.http(t, "POST", "/call", tableWire{"name": "table.schema", "args": args}, "", "synthetic", 409)
		resume["cursor"] = position.NextCursor
		f.http(t, "POST", "/call", tableWire{"name": "table.schema", "args": resume}, "", "synthetic", 409)
	})
}

func TestTablePortOrderedReads(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := newTablePortFixture(t, store, handle)
		path, target := f.create(t, tableWire{"path": "/data/people.data"})
		people := committed(t, f.resource(t, "POST", path+"/rows", tableWire{"rows": []any{tableWire{"Name": "One"}, tableWire{"Name": "Two"}}})).Items
		row1, row2 := people[0].RowID, people[1].RowID
		queries := func(t *testing.T, path string, id base.WorkspaceNodeID, args tableWire) []jsontext.Value {
			t.Helper()
			httpResult := f.resource(t, "POST", path+"/rows/query", args)
			args["table"] = id
			return []jsontext.Value{httpResult, f.tool(t, "table.query", args)}
		}
		for _, raw := range queries(t, path, target.NodeID, tableWire{"rows": []base.WorkspaceRowID{row2, row1, row2, base.NewWorkspaceRowID()}, "fields": []string{"Name"}}) {
			r := portDecode[model.ExactResult](t, raw)
			if r.Kind != "exact" || len(r.Fields) != 1 || len(r.Items) != 4 || r.Items[0].Row.RowID != row2 || r.Items[1].Row.RowID != row1 || r.Items[2].Row.RowID != row2 || r.Items[3].Row != nil || r.Items[3].Error.Code != "not_found" {
				t.Fatalf("ordered exact: %s", raw)
			}
		}
		path, root := f.create(t, tableWire{"path": "/data/relations.data", "fields": []any{tableWire{"name": "Links", "kind": "relation", "config": tableWire{"table": target.NodeID, "multiple": true}}, tableWire{"name": "Name", "kind": "text", "primary": true}}})
		d := portDecode[model.TableRead](t, f.resource(t, "GET", path, nil))
		links, name := d.Fields[0].ID, d.Fields[1].ID
		inserted := committed(t, f.resource(t, "POST", path+"/rows", tableWire{"rows": []any{tableWire{"Links": []base.WorkspaceRowID{row1, row2, row1}, "Name": "Root"}}})).Items[0]
		if result := handle.Write().Where("id = ? AND table_id = ?", row2, target.NodeID).Delete(&model.WorkspaceRow{}); result.Error != nil || result.RowsAffected != 1 {
			t.Fatal("remove one synthetic expansion target:", result.Error, result.RowsAffected)
		}
		check := func(row model.TableRowValue, expandKey string) {
			t.Helper()
			result := portDecode[[]model.ExactItem](t, row.Expanded[expandKey])
			if row.RowID != inserted.RowID || len(result) != 3 || result[0].Row == nil || result[0].Row.RowID != row1 || result[0].Error != nil || result[1].Row != nil || result[1].Error == nil || result[1].Error.Code != "not_found" || result[2].Row == nil || result[2].Row.RowID != row1 {
				t.Fatalf("expansion misplaced missing target: %s", row.Expanded[expandKey])
			}
		}
		for i, raw := range queries(t, path, root.NodeID, tableWire{"view": root.DefaultViewID, "fields": []any{links}, "expand": []any{links}}) {
			page := portDecode[model.RowsPage](t, raw)
			if page.Kind != "rows" || page.ViewID != root.DefaultViewID || page.ViewETag != root.DefaultViewETag || len(page.Items) != 1 || !bytes.Contains(raw, []byte(`"pagination"`)) {
				t.Fatal(string(raw))
			}
			expandKey := string(links)
			if i == 1 {
				expandKey = "Links"
			}
			check(page.Items[0], expandKey)
		}
		for i, raw := range queries(t, path, root.NodeID, tableWire{"rows": []any{inserted.RowID}, "fields": []any{name, links}, "expand": []any{links}}) {
			r := portDecode[model.ExactResult](t, raw)
			gotFieldIDs := make([]base.WorkspaceFieldID, len(r.Fields))
			for j, fh := range r.Fields {
				gotFieldIDs[j] = fh.ID
			}
			if r.Kind != "exact" || !slices.Equal(gotFieldIDs, []base.WorkspaceFieldID{name, links}) || len(r.Items) != 1 || r.Items[0].Error != nil || r.Items[0].Row == nil {
				t.Fatal(string(raw))
			}
			expandKey := string(links)
			if i == 1 {
				expandKey = "Links"
			}
			check(*r.Items[0].Row, expandKey)
		}
	})
}

func TestTableSchemaOversizedOption(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTablePortFixture(t, store, handle)
		label := strings.Repeat("界", 12<<10)
		path, created := fixture.create(t, tableWire{"path": "/data/large-option.data", "fields": []tableWire{{"name": "Stage", "kind": "select", "config": tableWire{"options": []tableWire{{"name": label}}}}}})
		normal := fixture.tool(t, "table.schema", tableWire{"table": created.NodeID})
		page := portDecode[struct {
			Fields   []model.TableFieldInfo `json:"fields"`
			Complete bool                   `json:"complete"`
		}](t, normal)
		if len(normal) > 32<<10 || page.Complete || len(page.Fields) != 1 || len(page.Fields[0].Config.Options) != 0 {
			t.Fatalf("one oversized option must not masquerade as a complete dictionary, encoded %d bytes", len(normal))
		}
		field := page.Fields[0]
		fallback := "/api/v1/workspace" + path
		if field.OptionsPage == nil || field.OptionsPage.Total != 1 || field.OptionsPage.Complete || field.OptionsPage.DetailsRef != fallback {
			t.Fatal(field.OptionsPage)
		}
		full := portDecode[struct {
			Fields []model.TableFieldInfo `json:"fields"`
		}](t, fixture.tool(t, "table.schema", tableWire{"table": created.NodeID, "fields": []string{string(field.ID)}, "full": true}))
		definition := portDecode[model.TableRead](t, fixture.resource(t, "GET", path, nil))
		if len(full.Fields) != 1 || len(full.Fields[0].Config.Options) != 1 || full.Fields[0].Config.Options[0].Name != label || !slices.Equal(full.Fields[0].Config.Options, definition.Fields[0].Config.Options) {
			t.Fatal("full-field and HTTP fallback must recover the same unabridged name and option ID")
		}
		receipt := portDecode[model.WorkspaceWriteResult](t, fixture.tool(t, "table.upsert", tableWire{"table": created.NodeID, "rows": []tableWire{{"Stage": "typo"}}}))
		issue := receipt.Error
		if issue == nil || issue.Code != "unknown_option" || issue.TableID != created.NodeID || issue.FieldID != field.ID || issue.DefinitionETag != created.DefinitionETag || issue.OptionsPage == nil || issue.OptionsPage.Complete || issue.OptionsPage.DetailsRef != fallback {
			t.Fatalf("incomplete option error omitted its recovery identity: %+v", issue)
		}
	})
}

func TestTablePortBatchOutcomes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		path, table := f.create(t, tableWire{"path": "/data/batch.data"})
		missing := tableWire{"kind": "check", "table": "/data/missing.data"}
		batch := func(items ...tableWire) tableWire { return tableWire{"items": items} }
		for _, raw := range []jsontext.Value{f.resource(t, "POST", "/batches", batch(missing)), f.tool(t, "table.batch", batch(missing))} {
			r := portDecode[model.WorkspaceWriteResult](t, raw)
			if r.Status != "failed" || r.Committed == nil || *r.Committed || len(r.Items) != 1 || r.Items[0].Error.Code != "not_found" || r.Items[0].Status != "failed" || r.Error.Code != "not_found" {
				t.Fatal(string(raw))
			}
		}
		input := tableWire{"kind": "table_insert", "table": table.NodeID, "rows": []any{tableWire{"Name": "First"}}, "returning": tableWire{"fields": []string{"Name"}}}
		rolled := portDecode[model.WorkspaceWriteResult](t, f.resource(t, "POST", "/batches", batch(input, missing)))
		if rolled.Status != "failed" || rolled.Items[0].Status != "rolled_back" || rolled.Items[0].RowID != "" {
			t.Fatal(rolled)
		}
		key := uuid.NewV7().String()
		written := committed(t, f.http(t, "POST", "/workspace/batches", batch(input), key, "synthetic", 200))
		item := written.Items[0]
		if written.RequestID != key || !bytes.Contains(item.Values, []byte(`"First"`)) {
			t.Fatal(written)
		}
		checked := committed(t, f.resource(t, "POST", "/batches", batch(tableWire{"kind": "checkRow", "table": table.NodeID, "row": item.RowID, "etag": item.ETag}))).Items[0]
		if checked.Status != "unchanged" || checked.RowID != item.RowID {
			t.Fatal(checked)
		}
		deleteBody := tableWire{"rows": []any{tableWire{"row": item.RowID, "etag": item.ETag}}, "returning": tableWire{"fields": []string{"Name"}}}
		f.http(t, "POST", "/workspace"+path+"/rows/delete", deleteBody, "", "synthetic", 400)
		delete(deleteBody, "returning")
		committed(t, f.resource(t, "POST", path+"/rows/delete", deleteBody))
		replay := committed(t, f.http(t, "POST", "/workspace/batches", batch(input), key, "synthetic", 200))
		if replay.Items[0].RowID != item.RowID || replay.Items[0].ETag != item.ETag || !bytes.Equal(replay.Items[0].Values, item.Values) {
			t.Fatal(replay)
		}
		if page := portDecode[model.RowsPage](t, f.resource(t, "POST", path+"/rows/query", tableWire{})); len(page.Items) != 0 {
			t.Fatal("replay inserted another row")
		}
		for _, extra := range []tableWire{{"progress": nil}, {"ifUncovered": false}} {
			extra["items"] = []tableWire{input}
			f.http(t, "POST", "/workspace/batches", extra, "", "synthetic", 400)
		}
	})
}

func TestTablePortTransportBudgets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		path, table := f.create(t, tableWire{"path": "/data/paste.data"})
		seed := make([]tableWire, 99)
		for pos := range seed {
			seed[pos] = tableWire{"Name": fmt.Sprintf("Row %d", pos)}
		}
		rows := committed(t, f.resource(t, "POST", path+"/rows", tableWire{"rows": seed})).Items
		updates := make([]tableWire, len(rows))
		for pos, item := range rows {
			updates[pos] = tableWire{"row": item.RowID, "set": tableWire{"Name": fmt.Sprintf("Edited %d", pos)}}
		}
		insert := tableWire{"kind": "table_insert", "table": table.NodeID, "rows": []any{tableWire{"Name": "Appended"}}}
		paste := tableWire{"items": []tableWire{{"kind": "table_update", "table": table.NodeID, "updates": updates}, insert}}
		key := uuid.NewV7().String()
		r := committed(t, f.http(t, "POST", "/workspace/batches", paste, key, "synthetic", 200))
		if len(r.Items) != 100 || r.RequestID != key || r.Items[99].RowID == "" || r.Items[99].Action != "insert" || !bytes.Contains(r.Items[98].Old, []byte(`"Row 98"`)) {
			t.Fatal("paste receipt lost statuses, old value or appended identity", r.Status, len(r.Items))
		}
		patch := func(name, extra string) string {
			return "*** Begin Patch\n" + extra + "*** Add File: /data/" + name + ".md\n+" + strings.Repeat("x", 700<<10) + "\n*** End Patch"
		}
		key = uuid.NewV7().String()
		mixed := tableWire{"items": []tableWire{{"kind": "patch", "patch": patch("first", "")}, {"kind": "patch", "patch": patch("second", "")}, insert}}
		r = committed(t, f.http(t, "POST", "/workspace/batches", mixed, key, "synthetic", 200))
		if r.RequestID != key || len(r.Items) != 3 || r.Items[0].NodeID == "" || r.Items[1].NodeID == r.Items[0].NodeID || r.Items[2].RowID == "" {
			t.Fatalf("mixed batch: %+v", r)
		}
		f.http(t, "POST", "/workspace/batches", tableWire{"items": []tableWire{{"kind": "patch", "patch": patch("wrong", "*** Request ID: "+uuid.NewV7().String()+"\n")}}}, uuid.NewV7().String(), "synthetic", 400)
	})
}

func TestTablePortCellRecovery(t *testing.T) {
	databasetest.Serial("pin the process time zone before starting HTTP and database workers")
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	previous := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = previous })
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		path, table := f.create(t, tableWire{"path": "/data/cells.data", "fields": []tableWire{{"name": "Payload", "kind": "text"}, {"name": "Time", "kind": "date", "config": tableWire{"withTime": true, "timezone": "Asia/Shanghai"}}, {"name": "Free", "kind": "text"}}})
		d := portDecode[model.TableRead](t, f.resource(t, "GET", path, nil))
		large := strings.Repeat("x", (256<<10)-len(d.Fields[0].ID)-9)
		r := committed(t, f.resource(t, "POST", path+"/rows", tableWire{"rows": []tableWire{{"Payload": large}}, "returning": tableWire{"fields": []string{"Payload"}}}))
		persisted := f.http(t, "GET", "/workspace/writes/"+r.RequestID, nil, "", "synthetic", 200)
		if len(persisted) >= model.MaxWorkspaceReceiptSummaryBytes {
			t.Fatalf("persisted receipt exceeds 4 KiB summary budget: %d", len(persisted))
		}
		f.envelope(t, "GET", "/workspace/writes/"+r.RequestID+"/details", nil, "", "synthetic", 404)
		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error { return tx.ReceiptCapacity(time.Now().Add(8*24*time.Hour), 0) }); err != nil {
			t.Fatal(err)
		}
		f.http(t, "GET", "/workspace/writes/"+r.RequestID, nil, "", "synthetic", 404)
		exact := tableWire{"rows": []any{r.Items[0].RowID}, "fields": []any{d.Fields[0].ID}, "cellOnly": true}
		raw := f.resource(t, "POST", path+"/rows/query", exact)
		exact["table"] = table.NodeID
		for _, value := range []jsontext.Value{raw, f.tool(t, "table.query", exact)} {
			read := portDecode[model.ExactResult](t, value)
			if len(value) > 258<<10 || portDecode[string](t, read.Items[0].Row.Values[string(d.Fields[0].ID)]) != large {
				t.Fatalf("cellOnly changed complete value (encoded=%d)", len(value))
			}
		}
		f.http(t, "POST", "/workspace"+path+"/rows/query", tableWire{"rows": []any{r.Items[0].RowID}}, "", "synthetic", 413)
		const instant = "2026-11-21T01:00:00.123456789Z"
		const local = "2026-11-21T09:00:00.123456789+08:00"
		timed := committed(t, f.resource(t, "POST", path+"/rows", tableWire{"rows": []tableWire{{"Time": instant, "Free": instant, "Payload": "9007199254740993"}}, "returning": tableWire{"fields": []string{"Time", "Free", "Payload"}}})).Items[0]
		q := tableWire{"rows": []any{timed.RowID}, "includeMeta": true}
		resource := f.resource(t, "POST", path+"/rows/query", q)
		q["table"] = table.NodeID
		check := func(source string, cells map[string]jsontext.Value, k0, k1, k2 string) {
			t.Helper()
			if payload, date, text := cells[k0], cells[k1], cells[k2]; string(payload) != `"9007199254740993"` || string(date) != `"`+local+`"` || string(text) != `"`+instant+`"` {
				t.Errorf("%s: Payload=%s Time=%s Free=%s", source, payload, date, text)
			}
		}
		check("receipt", portDecode[map[string]jsontext.Value](t, timed.Values), string(d.Fields[0].ID), string(d.Fields[1].ID), string(d.Fields[2].ID))
		for source, wire := range map[string]jsontext.Value{"HTTP": resource, "table.query": f.tool(t, "table.query", q)} {
			items := portDecode[model.ExactResult](t, wire).Items
			if len(items) != 1 || items[0].Row == nil || items[0].Row.RowID != timed.RowID {
				t.Fatalf("%s: %s", source, wire)
			}
			if source == "table.query" {
				check(source, items[0].Row.Values, "Payload", "Time", "Free")
			} else {
				check(source, items[0].Row.Values, string(d.Fields[0].ID), string(d.Fields[1].ID), string(d.Fields[2].ID))
			}
		}
	})
}

func TestTableResourceAuthority(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		path, table := f.create(t, tableWire{"path": "/data/private.data"})
		for _, authz := range []string{"synthetic", "Bearer synthetic"} {
			f.http(t, "GET", "/workspace"+path, nil, "", authz, 200)
		}
		f.accounts.principal.Store(&auth.Principal{Subject: "fixture-key", Kind: auth.APIKey, APIKeyID: "fixture-key", MorningAccess: true, AllChannels: true})
		count := 0
		for _, r := range f.router.Routes() {
			if !strings.Contains(r.Path, "/workspace/tables") && !strings.HasSuffix(r.Path, "/workspace/batches") {
				continue
			}
			count++
			p := strings.NewReplacer(":id", string(table.NodeID), ":vid", string(table.DefaultViewID), ":fid", "Name").Replace(strings.TrimPrefix(r.Path, "/api/v1"))
			for _, authz := range []string{"synthetic", "Bearer synthetic", ""} {
				want := 403
				if authz == "" {
					want = 401
				}
				f.http(t, r.Method, p, nil, "", authz, want)
			}
		}
		if count != 19 {
			t.Fatalf("only tested %d table routes", count)
		}
		for _, entry := range []string{"table.query", "table.schema", "table.aggregate", "table.upsert", "table.delete", "table.create", "table.column", "table.view", "table.batch"} {
			f.http(t, "POST", "/call", tableWire{"name": entry, "args": tableWire{}}, "", "synthetic", 403)
		}
	})
}

func TestTableScriptPorts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		for _, name := range []string{"table.schema", "table.query", "table.aggregate", "table.upsert", "table.delete", "table.create", "table.column", "table.view", "table.batch"} {
			found := portDecode[model.ToolSearch](t, f.tool(t, "search", tableWire{"q": name}))
			if len(found.Items) == 0 || found.Items[0].Name != name {
				t.Fatalf("%s not discoverable: %+v", name, found.Items)
			}
		}
		for _, name := range []string{"table_describe", "table_get", "table_query", "table_write", "table_define", "workspace_progress", "workspace_record_failure", "workspace_method_batch", "table.outputSchema", "table_fields", "table_rows", "workspace_apply"} {
			if _, err := f.registry.Resolve(name, name, "", "", nil); err == nil {
				t.Errorf("old or script-only tool registered: %s", name)
			}
		}
		for _, p := range []string{"/tables/describe", "/tables/get", "/tables/query", "/tables/write", "/progress/read", "/progress/failures"} {
			for _, r := range f.router.Routes() {
				if r.Path == "/api/v1/workspace"+p {
					t.Errorf("retired route registered: %s %s", r.Method, r.Path)
				}
			}
		}
		path, table := f.create(t, tableWire{"path": "/data/script.data", "fields": []tableWire{{"name": "Customer", "kind": "text", "primary": true}, {"name": "Status", "kind": "select", "description": "Sales stage", "config": tableWire{"options": []tableWire{{"name": "New"}, {"name": "Won"}}}}}})
		d := portDecode[model.TableRead](t, f.resource(t, "GET", path, nil))
		const code = `export default table => {
  const proposal = morning.call('table.outputSchema',{table,fields:['Status']});
  const checks = morning.call('schema.validate',{schema:proposal.schema,values:[{}, {Status:'Won'}, {Status:'Missing'}]});
  const refs = ['identity-ref','session-ref','message-ref','file-ref','row-ref'].map(format=>morning.call('schema.validate',{schema:{type:'string',format},values:['not-a-reference']})[0]);
  const incomplete=morning.call('table.upsert',{table,rows:[{Status:'Won'}]});
  const saved=['A','B'].map(Customer=>morning.call('table.upsert',{table,rows:[{Customer,Status:'New'}]}));
  return {proposal,checks,refs,incomplete,saved,stats:morning.call('table.aggregate',{table,aggregate:[{name:'count',op:'count'}]})};
}`
		res := portDecode[runtime.Result](t, f.tool(t, "execute", tableWire{"code": code, "input": table.NodeID}))
		type check struct {
			Valid bool   `json:"valid"`
			Error string `json:"error"`
		}
		var out struct {
			Proposal   model.TableOutputSchema      `json:"proposal"`
			Checks     []check                      `json:"checks"`
			Refs       []check                      `json:"refs"`
			Incomplete model.WorkspaceWriteResult   `json:"incomplete"`
			Saved      []model.WorkspaceWriteResult `json:"saved"`
			Stats      model.StatsPage              `json:"stats"`
		}
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatal(err)
		}
		field := d.Fields[1].ID
		if out.Proposal.TableID != table.NodeID || out.Proposal.DefinitionETag != table.DefinitionETag || !slices.Equal(out.Proposal.Fields, []model.TableOutputField{{Name: "Status", FieldID: field}}) || !bytes.Contains(out.Proposal.Schema, []byte(`"Sales stage"`)) || out.Incomplete.Status != "committed" || len(out.Checks) != 3 || !out.Checks[0].Valid || !out.Checks[1].Valid || out.Checks[2].Valid {
			t.Fatalf("sparse proposals vs final write: %.3000s", res.Output)
		}
		if len(out.Refs) != 5 || slices.ContainsFunc(out.Refs, func(v check) bool { return v.Valid || v.Error == "" }) {
			t.Fatalf("missing syntactic reference diagnostics: %+v", out.Refs)
		}
		if len(out.Saved) != 2 || out.Saved[0].Status != "committed" || out.Saved[1].Status != "committed" || out.Saved[0].RequestID == out.Saved[1].RequestID || out.Stats.Kind != "aggregate" || len(out.Stats.Items) != 1 || len(out.Stats.Items[0]) != 1 || out.Stats.Items[0]["count"] != float64(3) {
			t.Fatalf("nested writes or programmatic stats: %+v %+v", out.Saved, out.Stats)
		}
		entries := portDecode[[]scriptmodel.Record](t, f.tool(t, "system.audit", tableWire{"kind": "script_receipt", "id": res.ReceiptID}))
		ids := map[string]bool{}
		for _, entry := range entries {
			if entry.Name == "table.upsert" {
				var receipt model.WorkspaceWriteResult
				if err := json.Unmarshal([]byte(entry.Output), &receipt); err != nil {
					t.Fatal(err)
				}
				if _, err := uuid.Parse(receipt.RequestID); err != nil {
					t.Fatalf("nested write request ID %q: %v", receipt.RequestID, err)
				}
				ids[receipt.RequestID] = true
			}
		}
		if len(ids) != 3 || !ids[out.Saved[0].RequestID] || !ids[out.Saved[1].RequestID] || !ids[out.Incomplete.RequestID] {
			t.Fatalf("nested call receipts differ from the writes the script saw: %v", ids)
		}
	})
}

func TestWave0TableQueryToolNeverSilentlyTruncates(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := newTablePortFixture(t, store, handle)
		location := "/data/w05-tool-guard.data"
		path, _ := f.create(t, tableWire{
			"path": location,
			"fields": []any{
				tableWire{"name": "Title", "kind": "text", "primary": true},
				tableWire{"name": "Body", "kind": "text"},
			},
		})
		longBody := strings.Repeat("中文长文本摘要记录ABC123-", 110)
		rows := make([]any, 100)
		for i := range rows {
			rows[i] = tableWire{"Title": fmt.Sprintf("Row %03d", i+1), "Body": longBody}
		}
		inserted := committed(t, f.resource(t, "POST", path+"/rows", tableWire{"rows": rows}))
		rowIDs := make([]string, len(inserted.Items))
		for i, item := range inserted.Items {
			rowIDs[i] = string(item.RowID)
		}

		ctx := management.WithAccess(t.Context(), management.Access{Subject: "fixture-key", Management: true})
		selected, err := f.registry.Resolve("table.query", "table.query", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.registry.Execute(ctx, selected, portJSON(t, tableWire{
			"table":  location,
			"rows":   rowIDs,
			"fields": []string{"Title", "Body"},
		}), true, false); err == nil || !strings.Contains(err.Error(), "limit_exceeded") {
			t.Fatalf("table.query without previewText must fail with limit_exceeded, got err=%v", err)
		}

		if _, err := f.registry.Execute(ctx, selected, portJSON(t, tableWire{
			"table":       location,
			"rows":        rowIDs,
			"fields":      []string{"Title", "Body"},
			"previewText": true,
		}), true, false); err == nil {
			t.Fatalf("table.query must reject unknown previewText argument")
		}

		f.envelope(t, "POST", "/workspace"+path+"/rows/query", tableWire{
			"rows":   rowIDs,
			"fields": []string{"Title", "Body"},
		}, "", "Bearer synthetic", http.StatusRequestEntityTooLarge)

		previewRaw := f.resource(t, "POST", path+"/rows/query", tableWire{
			"rows":        rowIDs,
			"fields":      []string{"Title", "Body"},
			"previewText": true,
		})
		preview := portDecode[model.ExactResult](t, previewRaw)
		if len(preview.Items) != 100 || preview.Items[0].Row == nil || len(preview.Items[0].Row.TruncatedFields) == 0 {
			t.Fatalf("HTTP exact query with previewText:true must return 100 truncated rows, got len=%d", len(preview.Items))
		}
	})
}

func TestTableSettingsRenameHTTPReceipt(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := newTablePortFixture(t, store, handle)
		path, orders := f.create(t, tableWire{
			"path": "/data/Orders",
			"fields": []tableWire{
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Code", "kind": "text"},
			},
		})
		f.create(t, tableWire{
			"path":   "/data/Archive",
			"fields": []tableWire{{"name": "Title", "kind": "text", "primary": true}},
		})

		before := portDecode[TableReadResp](t, f.resource(t, "GET", path, nil))
		renamed := committed(t, f.resource(t, "PATCH", path, tableWire{
			"ifDefinitionETag": orders.DefinitionETag,
			"name":             "Enterprise Orders",
			"primary":          string(before.Fields[1].ID),
		}))
		etag := renamed.Items[0].DefinitionETag
		if etag == "" || etag == before.DefinitionETag {
			t.Fatalf("rename did not advance definition ETag: before=%q after=%q", before.DefinitionETag, etag)
		}
		after := portDecode[TableReadResp](t, f.resource(t, "GET", path, nil))
		if after.Name != "Enterprise Orders" || after.Path != "/data/Enterprise Orders" || after.DefinitionETag != etag || !after.Fields[1].Primary || after.Fields[0].Primary {
			t.Fatalf("unexpected table after HTTP rename: %+v", after)
		}

		dup := portDecode[model.WorkspaceWriteResult](t, f.resource(t, "PATCH", path, tableWire{
			"ifDefinitionETag": etag,
			"name":             "Archive",
			"primary":          string(before.Fields[0].ID),
		}))
		if dup.Status != "failed" || dup.Error == nil || dup.Error.Code != "key_conflict" {
			t.Fatalf("duplicate rename receipt = %+v, want failed key_conflict", dup)
		}
		afterDup := portDecode[TableReadResp](t, f.resource(t, "GET", path, nil))
		if afterDup.Name != "Enterprise Orders" || afterDup.Path != "/data/Enterprise Orders" || afterDup.DefinitionETag != etag || !afterDup.Fields[1].Primary {
			t.Fatalf("duplicate rename did not roll back: %+v", afterDup)
		}

		bad := portDecode[model.WorkspaceWriteResult](t, f.resource(t, "PATCH", path, tableWire{
			"ifDefinitionETag": etag,
			"name":             "bad/name",
		}))
		if bad.Status != "failed" || bad.Error == nil || bad.Error.Code != "invalid_field" || bad.Error.FieldPath != "/name" {
			t.Fatalf("slash rename receipt = %+v, want failed invalid_field at /name", bad)
		}
		afterBad := portDecode[TableReadResp](t, f.resource(t, "GET", path, nil))
		if afterBad.Name != "Enterprise Orders" || afterBad.Path != "/data/Enterprise Orders" || afterBad.DefinitionETag != etag {
			t.Fatalf("invalid rename did not roll back: %+v", afterBad)
		}
	})
}
