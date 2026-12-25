package workspace

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"uuid"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type receiptStep struct {
	action  string
	request int
	ticket  int
}

const (
	receiptTable       = "/data/tickets.data"
	invalidBatch       = 1
	interruptedRequest = 2
)

func receiptRequestIDs() [3]string {
	return [3]string{uuid.NewV7().String(), uuid.NewV7().String(), uuid.NewV7().String()}
}

func receiptSequence(seed uint64) []receiptStep {
	random := rand.New(rand.NewPCG(seed, 0))
	var steps []receiptStep
	for request := range 3 {
		ticket := 1 + random.IntN(1000)
		for _, value := range []int{ticket, ticket, ticket + 1, ticket + 1} {
			steps = append(steps, receiptStep{"write", request, value})
		}
		for range 1 + random.IntN(3) {
			steps = append(steps, receiptStep{action: "read", request: request})
		}
	}
	random.Shuffle(len(steps), func(first, second int) { steps[first], steps[second] = steps[second], steps[first] })
	for index, step := range steps {
		if step.request == interruptedRequest && step.action == "write" {
			step.action = "interrupt"
			return slices.Insert(steps, random.IntN(index+1), step)
		}
	}
	return steps
}

func (step receiptStep) input(t *testing.T, id string) jsontext.Value {
	t.Helper()
	values := []record{{"ticket": step.ticket}}
	if step.request == invalidBatch {
		values = append(values, record{"ticket": false})
	}
	return wire(t, record{"rows": values, "requestID": id})
}

func requireReceiptError(t *testing.T, where string, err error, code string) {
	t.Helper()
	if failure, ok := stderrors.AsType[*model.WorkspaceError](err); !ok || failure.Code != code {
		t.Fatalf("%s: got %v, want %s", where, err, code)
	}
}

func persistedReceipt(t *testing.T, where string, result model.WorkspaceWriteResult, err error) string {
	t.Helper()
	if err != nil || !result.Persisted {
		t.Fatalf("%s: want persisted receipt, got %+v, %v", where, result, err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("%s: encode receipt: %v", where, err)
	}
	return string(raw)
}

func TestWorkspaceReceiptSequenceIdentity(t *testing.T) {
	t.Parallel()
	for seed := range uint64(64) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			type admission struct {
				ticket  int
				receipt model.WorkspaceReceipt
			}
			admitted := map[int]admission{}
			ids := receiptRequestIDs()
			for index, step := range receiptSequence(seed) {
				if step.action != "write" {
					continue
				}
				where := fmt.Sprintf("seed=%d step=%d %+v", seed, index+1, step)
				sum, err := digest(step.input(t, ids[step.request]))
				if err != nil {
					t.Fatalf("%s: digest: %v", where, err)
				}
				first, exists := admitted[step.request]
				if !exists {
					admitted[step.request] = admission{step.ticket, model.WorkspaceReceipt{Operation: "table_insert", Digest: sum}}
					continue
				}
				err = first.receipt.CheckReplay("table_insert", sum)
				if step.ticket != first.ticket {
					requireReceiptError(t, where, err, "idempotency_conflict")
				} else if err != nil {
					t.Fatalf("%s: identical input rejected: %v", where, err)
				}
			}
		})
	}
}

func TestWorkspaceReceiptSequence(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}
	for _, backend := range []database.Backend{database.SQLite, database.PostgreSQL} {
		t.Run(string(backend), func(t *testing.T) {
			for _, seed := range []uint64{1, 7, 23} {
				t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
					runReceiptSequence(t, seed, databasetest.Open(t, backend))
				})
			}
		})
	}
}

func runReceiptSequence(t *testing.T, seed uint64, handle *database.Handle) {
	t.Helper()
	store := db.New(handle)
	dbtest.SeedWorkspaceDirectories(t, store)
	service := New(store, nil)
	ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
	tid, def := fixture(t, store, handle).table(receiptTable, `{"fields":[{"name":"ticket","kind":"number","config":{"format":"integer"}}]}`)
	injected := stderrors.New("injected receipt storage failure")
	interrupt := false
	creates := handle.Write().Callback().Create()
	if err := creates.Before("gorm:create").Register("receipt_sequence_fault", func(tx *gorm.DB) {
		if interrupt && tx.Statement.Table == (model.WorkspaceReceipt{}).TableName() {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("seed=%d step=setup: register fault: %v", seed, err)
	}
	t.Cleanup(func() {
		if err := creates.Remove("receipt_sequence_fault"); err != nil {
			t.Errorf("seed=%d step=cleanup: remove fault: %v", seed, err)
		}
	})
	ids := receiptRequestIDs()
	type record struct {
		ticket int
		result string
	}
	receipts := map[string]record{}
	rows := map[base.WorkspaceRowID]int{}
	checkReceipt := func(where, id string) {
		t.Helper()
		got, err := service.Receipt(ctx, id)
		if want, exists := receipts[id]; exists {
			if read := persistedReceipt(t, where, got, err); read != want.result {
				t.Fatalf("%s: read receipt %s; want original %s", where, read, want.result)
			}
		} else {
			requireReceiptError(t, where, err, "not_found")
		}
	}
	checkRows := func(where string) {
		t.Helper()
		var stored []model.WorkspaceRow
		if err := store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
			var err error
			stored, err = tx.QueryWorkspaceRows("r.table_id = ?", []any{tid}, "r.id ASC", 1000)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		got := map[base.WorkspaceRowID]int{}
		for _, row := range stored {
			values, err := row.Values.Decode[map[base.WorkspaceFieldID]int]()
			if err != nil {
				t.Fatal(err)
			}
			got[row.ID] = values[def.Fields[0].ID]
		}
		if len(stored) != len(rows) || !maps.Equal(got, rows) {
			t.Fatalf("%s: stored rows %v, want %v", where, got, rows)
		}
	}
	steps := receiptSequence(seed)
	for index, step := range steps {
		where := fmt.Sprintf("seed=%d step=%d %+v", seed, index+1, step)
		id := ids[step.request]
		if step.action == "read" {
			checkReceipt(where, id)
			continue
		}
		interrupt = step.action == "interrupt"
		got, err := service.Insert(ctx, wire(t, tid), step.input(t, id), "")
		if interrupt {
			interrupt = false
			if !stderrors.Is(err, injected) || got.Status != "outcome_unknown" || got.Committed != nil || got.Persisted || len(got.Items) != 0 {
				t.Fatalf("%s: interrupted write %+v, %v; want unknown and not persisted", where, got, err)
			}
		} else if first, exists := receipts[id]; exists {
			if step.ticket != first.ticket {
				requireReceiptError(t, where, err, "idempotency_conflict")
			} else if replay := persistedReceipt(t, where, got, err); replay != first.result {
				t.Fatalf("%s: replay %s; want original %s", where, replay, first.result)
			}
		} else {
			original := persistedReceipt(t, where, got, err)
			if got.RequestID != id || got.Committed == nil {
				t.Fatalf("%s: want terminal receipt for %s, got %s", where, id, original)
			}
			if step.request == invalidBatch {
				if got.Status != "failed" || *got.Committed || got.Error == nil || got.Error.Code != "invalid_number" || len(got.Items) != 2 || got.Items[0].Status != "rolled_back" || got.Items[1].Status != "failed" {
					t.Fatalf("%s: want failed batch with first insert rolled back, got %+v", where, got)
				}
			} else {
				if got.Status != "committed" || !*got.Committed || len(got.Items) != 1 || got.Items[0].Status != "applied" || got.Items[0].RowID == "" || got.Items[0].ETag == "" {
					t.Fatalf("%s: want committed insert with row identity and guard, got %+v", where, got)
				}
				rowID := got.Items[0].RowID
				if _, exists := rows[rowID]; exists {
					t.Fatalf("%s: new insert reused row %s", where, rowID)
				}
				rows[rowID] = step.ticket
			}
			receipts[id] = record{step.ticket, original}
		}
		checkRows(where)
		checkReceipt(where, id)
	}
	for request, id := range ids {
		checkReceipt(fmt.Sprintf("seed=%d step=%d final request=%d", seed, len(steps)+1, request), id)
	}
}
