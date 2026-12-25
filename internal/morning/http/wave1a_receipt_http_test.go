package http

import (
	"fmt"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestW1A1HTTPReceiptSummaryAndDetailsRemoved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTablePortFixture(t, store, h)
		path, _ := f.create(t, tableWire{
			"path":   "/data/w1a1-http-receipt.data",
			"fields": []tableWire{{"name": "Title", "kind": "text"}},
		})
		rows := make([]tableWire, 1000)
		for i := range rows {
			rows[i] = tableWire{"Title": fmt.Sprintf("http-row-%04d", i)}
		}
		reqID := uuid.NewV7().String()
		raw := f.http(t, "POST", "/workspace"+path+"/rows", tableWire{"rows": rows}, reqID, "synthetic", 200)
		res := portDecode[model.WorkspaceWriteResult](t, raw)
		if res.Status != "committed" || len(res.Items) != 1000 {
			t.Fatalf("expected 1000 committed items, got status=%s items=%d", res.Status, len(res.Items))
		}
		summaryRaw := f.http(t, "GET", "/workspace/writes/"+reqID, nil, "", "synthetic", 200)
		summary := portDecode[model.WorkspaceWriteResult](t, summaryRaw)
		if summary.Status != "committed" || summary.RequestID != reqID {
			t.Fatalf("unexpected HTTP receipt summary: %+v", summary)
		}
		f.envelope(t, "GET", "/workspace/writes/"+reqID+"/details", nil, "", "synthetic", 404)
	})
}
