package http

import (
	"encoding/json/v2"
	"net/http/httptest"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWave2B2NodesKindTableAndRecordPageHTTP(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)

		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			for _, spec := range []struct{ path, kind string }{
				{"/CRM", "directory"},
				{"/CRM/Readme.md", "document"},
				{"/Ops", "directory"},
				{"/Ops/Notes.md", "document"},
			} {
				if _, err := tx.CreateNode(spec.path, spec.kind, "hello"); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		customersPath, customers := f.create(t, tableWire{"path": "/CRM/Customers", "fields": []tableWire{
			{"name": "Name", "kind": "text", "primary": true},
			{"name": "Bio", "kind": "text"},
			{"name": "Tier", "kind": "select", "config": tableWire{"options": []tableWire{{"name": "VIP"}}}},
		}})
		_, deals := f.create(t, tableWire{"path": "/CRM/Deals"})
		_, tickets := f.create(t, tableWire{"path": "/Ops/Tickets"})

		getNodes := func(query string) []WorkspaceNodeMatchResp {
			req := httptest.NewRequest("GET", "/api/v1/workspace/nodes?"+query, nil)
			req.Header.Set("Authorization", "Bearer synthetic")
			rec := httptest.NewRecorder()
			f.router.ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatalf("GET /nodes?%s status=%d body=%s", query, rec.Code, rec.Body.String())
			}
			var resp SuccessResp[[]WorkspaceNodeMatchResp]
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			return resp.Data
		}

		allTables := getNodes("kind=table&limit=100")
		if len(allTables) != 3 {
			t.Fatalf("expected 3 tables, got %d: %+v", len(allTables), allTables)
		}
		byID := map[string]WorkspaceNodeMatchResp{}
		for _, item := range allTables {
			if item.Kind != "table" || item.NodeID == "" || item.ParentID == "" || item.Path == "" {
				t.Fatalf("unexpected table node match: %+v", item)
			}
			byID[item.NodeID] = item
		}
		if byID[string(customers.NodeID)].ParentID != byID[string(deals.NodeID)].ParentID {
			t.Fatalf("expected Customers and Deals to share parentID, got %+v vs %+v", byID[string(customers.NodeID)], byID[string(deals.NodeID)])
		}
		if byID[string(customers.NodeID)].ParentID == byID[string(tickets.NodeID)].ParentID {
			t.Fatalf("expected Tickets in /Ops to have distinct parentID")
		}

		filtered := getNodes("kind=table&q=cust&limit=100")
		if len(filtered) != 1 || filtered[0].NodeID != string(customers.NodeID) {
			t.Fatalf("expected only Customers, got %+v", filtered)
		}

		read1 := portDecode[model.TableRead](t, f.resource(t, "GET", customersPath, nil))
		var bioID, tierID string
		for _, fld := range read1.Fields {
			if fld.Name == "Bio" {
				bioID = string(fld.ID)
			}
			if fld.Name == "Tier" {
				tierID = string(fld.ID)
			}
		}
		committed(t, f.resource(t, "PATCH", customersPath, tableWire{
			"ifDefinitionETag": read1.DefinitionETag,
			"recordPage": tableWire{
				"mode":      "full_page",
				"preset":    "doc_first",
				"titleSize": "large",
				"sections": []tableWire{
					{"id": "sec_meta", "title": "", "direction": "horizontal", "fieldIDs": []string{tierID}},
					{"id": "sec_bio", "title": "", "showTitle": false, "direction": "vertical", "columns": 1, "labelPosition": "top", "fieldIDs": []string{bioID}},
				},
			},
		}))
		read2 := portDecode[model.TableRead](t, f.resource(t, "GET", customersPath, nil))
		if read2.RecordPage == nil || read2.RecordPage.Mode != "full_page" || len(read2.RecordPage.Sections) != 2 || read2.RecordPage.Sections[1].LabelPosition != "top" || string(read2.RecordPage.Sections[1].FieldIDs[0]) != bioID {
			t.Fatalf("expected persisted recordPage, got %+v", read2.RecordPage)
		}

		vBefore := read2.DefaultView
		committed(t, f.resource(t, "PATCH", customersPath+"/views/"+string(vBefore.View.ID), tableWire{
			"ifViewETag":    vBefore.ViewETag,
			"rowHeight":     "medium",
			"frozenFieldID": tierID,
		}))
		read3 := portDecode[model.TableRead](t, f.resource(t, "GET", customersPath, nil))
		if read3.DefaultView.QueryRev != vBefore.QueryRev {
			t.Fatalf("expected QueryRev unchanged, before=%q after=%q", vBefore.QueryRev, read3.DefaultView.QueryRev)
		}
		if read3.DefaultView.View.RowHeight != "medium" || string(read3.DefaultView.View.FrozenFieldID) != tierID {
			t.Fatalf("unexpected view presentation: %+v", read3.DefaultView.View)
		}
	})
}
