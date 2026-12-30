package analyze

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

type anchorCancelWorkspaceStub struct {
	onRows    func(call int32) (model.RowsPage, error)
	rowsCalls atomic.Int32
}

func (s *anchorCancelWorkspaceStub) TableSchema(context.Context, jsontext.Value, jsontext.Value) (model.SchemaPage, error) {
	return model.SchemaPage{}, nil
}

func (s *anchorCancelWorkspaceStub) Rows(context.Context, jsontext.Value, jsontext.Value) (model.RowsPage, error) {
	return s.onRows(s.rowsCalls.Add(1))
}

func (s *anchorCancelWorkspaceStub) Insert(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, nil
}

func (s *anchorCancelWorkspaceStub) Update(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, nil
}

func TestLookupMessageAnchorsByURIsRespectsContextCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ws := &anchorCancelWorkspaceStub{
		onRows: func(call int32) (model.RowsPage, error) {
			cancel()
			return model.RowsPage{
				Items: []model.TableRowValue{
					{RowID: base.WorkspaceRowID(fmt.Sprintf("row_%d", call)), Values: map[string]jsontext.Value{}},
				},
				Pagination: base.Pagination{
					HasMoreAfter: true,
					AfterCursor:  fmt.Sprintf("cursor_%d", call),
				},
			}, nil
		},
	}
	svc := New(nil, nil, nil, ws, nil, nil)
	tbl := &resolvedTableInfo{
		target:       jsontext.Value(`"/collections/Test/Items"`),
		messageField: &model.TableFieldInfo{ID: "fld_msg", Name: "message", Kind: "message", Writable: true},
	}
	existing := map[string]base.WorkspaceRowID{}
	err := svc.lookupMessageAnchorsByURIs(ctx, tbl, []string{"morning://channels/ch1/sessions/s1/messages/m1"}, existing)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if ws.rowsCalls.Load() != 1 {
		t.Fatalf("expected lookup to stop immediately after cancellation, got %d Rows calls", ws.rowsCalls.Load())
	}
}

func TestResolveMapConcurrency(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		requested  int
		chunkCount int
		want       int
	}{
		{name: "default_zero_chunks_clamped_to_1", requested: 0, chunkCount: 0, want: 1},
		{name: "default_negative_clamped_to_1", requested: -3, chunkCount: 1, want: 1},
		{name: "default_3_chunks", requested: 0, chunkCount: 3, want: 3},
		{name: "default_8_chunks", requested: 0, chunkCount: 8, want: 8},
		{name: "default_12_chunks_capped_at_8", requested: 0, chunkCount: 12, want: 8},
		{name: "explicit_lower_than_chunks", requested: 2, chunkCount: 8, want: 2},
		{name: "explicit_preserves_caller_4", requested: 4, chunkCount: 8, want: 4},
		{name: "explicit_above_max_capped_at_8", requested: 16, chunkCount: 12, want: 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := resolveMapConcurrency(tc.requested, tc.chunkCount); got != tc.want {
				t.Fatalf("resolveMapConcurrency(%d, %d) = %d, want %d", tc.requested, tc.chunkCount, got, tc.want)
			}
		})
	}
}

func TestWorkUnitBudgetConcurrentReservationCap(t *testing.T) {
	t.Parallel()

	b := newWorkUnitBudget(195, maxMapWorkUnits)
	if b.Used() != 195 {
		t.Fatalf("initial Used = %d, want 195", b.Used())
	}

	var successes atomic.Int64
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if b.TryReserve(2) {
				successes.Add(1)
			}
		})
	}
	wg.Wait()

	if successes.Load() != 2 {
		t.Fatalf("expected exactly 2 reservations of 2 units out of 5 remaining, got %d", successes.Load())
	}
	if b.Used() != 199 {
		t.Fatalf("Used after 2 reservations = %d, want 199", b.Used())
	}
	if b.TryReserve(2) {
		t.Fatalf("TryReserve(2) at 199/200 must fail")
	}
	b.Release(1)
	if b.Used() != 198 {
		t.Fatalf("Used after Release(1) = %d, want 198", b.Used())
	}
	if !b.TryReserve(2) || b.Used() != 200 {
		t.Fatalf("TryReserve(2) at 198/200 must succeed and reach 200, got used=%d", b.Used())
	}
}
