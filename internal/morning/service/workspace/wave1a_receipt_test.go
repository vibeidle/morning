package workspace

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"uuid"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestW1A1DualLayerReceipt1000Rows(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, _ := f.table("/data/w1a1-receipt.data", `{"name":"Receipts","fields":[{"name":"Title","kind":"text"}]}`)

		var sumBytesQueries atomic.Int64
		cbName := "w1a1_detect_sum_bytes_" + uuid.NewV7().String()
		if err := h.Write().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil {
				sql := strings.ToUpper(tx.Statement.SQL.String())
				if strings.Contains(sql, "WORKSPACE_RECEIPTS") && strings.Contains(sql, "SUM(") {
					sumBytesQueries.Add(1)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Write().Callback().Query().Remove(cbName)
		})

		rows := make([]record, 1000)
		for i := range rows {
			rows[i] = record{"Title": fmt.Sprintf("row-%04d", i)}
		}
		reqID := uuid.NewV7().String()
		res, err := f.s.Insert(f.ctx, wire(t, id), wire(t, record{"rows": rows}), reqID)
		if err != nil {
			t.Fatalf("Insert 1000 rows failed: %v", err)
		}
		if res.Status != "committed" || res.Committed == nil || !*res.Committed {
			t.Fatalf("expected committed status, got %+v", res)
		}
		if len(res.Items) != 1000 {
			t.Fatalf("expected 1000 synchronous items, got %d", len(res.Items))
		}
		seenIDs := make(map[base.WorkspaceRowID]bool, 1000)
		for i, item := range res.Items {
			if item.Status != "applied" || item.RowID == "" || item.Action != "insert" {
				t.Fatalf("item[%d] invalid: %+v", i, item)
			}
			if seenIDs[item.RowID] {
				t.Fatalf("duplicate rowID at %d: %s", i, item.RowID)
			}
			seenIDs[item.RowID] = true
		}
		if got := sumBytesQueries.Load(); got != 0 {
			t.Fatalf("write path executed %d SUM(bytes) scans on workspace_receipts, want 0", got)
		}

		if h.Read().Migrator().HasColumn("workspace_receipts", "details") {
			t.Fatalf("workspace_receipts still has details column")
		}
		var persisted model.WorkspaceReceipt
		if err := h.Read().Where("request_id = ?", reqID).First(&persisted).Error; err != nil {
			t.Fatalf("load persisted receipt: %v", err)
		}
		if len(persisted.Result.Bytes()) >= 4<<10 {
			t.Fatalf("persisted receipt result = %d bytes, want < 4096", len(persisted.Result.Bytes()))
		}

		summary, err := f.s.Receipt(f.ctx, reqID)
		if err != nil {
			t.Fatalf("Receipt(%s) failed: %v", reqID, err)
		}
		if summary.Status != "committed" || summary.RequestID != reqID {
			t.Fatalf("unexpected receipt summary: %+v", summary)
		}
		if summary.Summary == nil || summary.Summary.Applied != 1000 || len(summary.Summary.FirstRowIDs) != 32 {
			t.Fatalf("expected compact summary with applied=1000 and 32 firstRowIDs, got %+v", summary.Summary)
		}
		if summary.Summary.FirstRowIDs[0] != res.Items[0].RowID || summary.Summary.FirstRowIDs[31] != res.Items[31].RowID {
			t.Fatalf("summary firstRowIDs mismatch synchronous items")
		}
	})
}

func TestW1A1FilePatchInProgressReceiptBoundedAndResumable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		longDir := "/data/" + strings.Repeat("segment-", 36)
		dirRes, err := f.s.ApplyPatch(f.ctx, fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Add Directory: %s\n*** End Patch\n", uuid.NewV7().String(), longDir))
		if err != nil || dirRes.Status != "committed" {
			t.Fatalf("seed long directory: %+v %v", dirRes, err)
		}

		reqID := uuid.NewV7().String()
		var moderate strings.Builder
		fmt.Fprintf(&moderate, "*** Begin Patch\n*** Request ID: %s\n", reqID)
		for i := range 20 {
			fmt.Fprintf(&moderate, "*** Add File: %s/doc-%02d.md\n+section %d\n", longDir, i, i)
		}
		moderate.WriteString("*** End Patch\n")

		var failAt atomic.Bool
		failAt.Store(true)
		cbName := "w1a1_interrupt_file_patch_" + uuid.NewV7().String()
		if err := h.Write().Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
			if !failAt.Load() || tx.Statement == nil {
				return
			}
			if node, ok := tx.Statement.Dest.(*model.WorkspaceNode); ok && node.Name == "doc-05.md" {
				tx.AddError(fmt.Errorf("synthetic interruption at section 5"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = h.Write().Callback().Create().Remove(cbName)
		})

		partial, err := f.s.ApplyPatch(f.ctx, moderate.String())
		if err == nil || partial.Status != "in_progress" || len(partial.Items) != 20 {
			t.Fatalf("expected interrupted in_progress patch with 20 items, got status=%s items=%d err=%v", partial.Status, len(partial.Items), err)
		}
		if partial.Items[0].Status != "applied" || partial.Items[0].Path != longDir+"/doc-00.md" || partial.Items[5].Status != "not_executed" {
			t.Fatalf("unexpected partial section state: item0=%+v item5=%+v", partial.Items[0], partial.Items[5])
		}
		var persisted model.WorkspaceReceipt
		if err := h.Read().Where("request_id = ?", reqID).First(&persisted).Error; err != nil {
			t.Fatalf("load persisted in_progress receipt: %v", err)
		}
		if len(persisted.Result.Bytes()) > model.MaxWorkspaceReceiptBytes {
			t.Fatalf("persisted in_progress receipt = %d bytes, want <= %d", len(persisted.Result.Bytes()), model.MaxWorkspaceReceiptBytes)
		}

		firstETag := partial.Items[0].ETag
		failAt.Store(false)
		resumed, err := f.s.ApplyPatch(f.ctx, moderate.String())
		if err != nil || resumed.Status != "committed" || len(resumed.Items) != 20 || resumed.Items[0].ETag != firstETag {
			t.Fatalf("resumed patch failed: status=%s items=%d etag0=%s want=%s err=%v", resumed.Status, len(resumed.Items), resumed.Items[0].ETag, firstETag, err)
		}
		if err := h.Read().Where("request_id = ?", reqID).First(&persisted).Error; err != nil {
			t.Fatalf("load committed receipt: %v", err)
		}
		if len(persisted.Result.Bytes()) >= model.MaxWorkspaceReceiptSummaryBytes {
			t.Fatalf("persisted committed receipt = %d bytes, want < %d", len(persisted.Result.Bytes()), model.MaxWorkspaceReceiptSummaryBytes)
		}

		oversizedID := uuid.NewV7().String()
		var oversized strings.Builder
		fmt.Fprintf(&oversized, "*** Begin Patch\n*** Request ID: %s\n", oversizedID)
		for i := range 100 {
			fmt.Fprintf(&oversized, "*** Add File: /data/%soversized-%03d.md\n+note\n", strings.Repeat("yearly-report/", 47), i)
		}
		oversized.WriteString("*** End Patch\n")
		rejected, err := f.s.ApplyPatch(f.ctx, oversized.String())
		if failure := business(err); failure == nil || failure.Code != "limit_exceeded" || rejected.Status != "failed" {
			t.Fatalf("expected >64KiB file-atomic patch rejected with limit_exceeded, got status=%s err=%v", rejected.Status, err)
		}
		var count int64
		if err := h.Read().Model(&model.WorkspaceReceipt{}).Where("request_id = ?", oversizedID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("oversized rejected patch persisted %d receipts (err=%v), want 0", count, err)
		}
	})
}
