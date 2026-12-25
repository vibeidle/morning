package workspace

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"
	"uuid"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

type beforeWriteBegin struct {
	gorm.ConnPool
	pool *sql.DB
	run  func()
}

func (pool beforeWriteBegin) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	if opts == nil || !opts.ReadOnly {
		pool.run()
	}
	return pool.pool.BeginTx(ctx, opts)
}

func TestForcedFieldTableGuard(t *testing.T) {
	t.Parallel()
	independentHandles(t, func(t *testing.T, store *db.Store, handle, peer *database.Handle) {
		for _, scenario := range []string{"concurrent_row_write", "concurrent_move", "matching_version", "omitted_version", "expected_path"} {
			t.Run(scenario, func(t *testing.T) {
				f := fixture(t, store, handle)
				location := "/data/" + scenario + ".data"
				id, def := f.table(location, `{"name":"Tasks","fields":[{"name":"Notes","kind":"text"},{"name":"Title","kind":"text"}]}`)
				var input []record
				for index := range 50 {
					notes := strconv.Itoa(index + 1)
					if index < 11 {
						notes = "about " + notes
					}
					input = append(input, record{"Notes": notes, "Title": "Task " + strconv.Itoa(index+1)})
				}
				inserted := f.batch("", insert(id, input...))
				mustStatus(t, inserted, "")
				req := f.edits(id, record{"op": "convert", "field": "Notes", "to": record{"kind": "number"}})
				impact := f.fieldPreview(id, req)
				if impact.TableETag == "" || impact.Counts.Rows != 50 || impact.Counts.ClearCount != 11 || impact.Counts.Convertible != 39 {
					t.Fatalf("expected a versioned preview of 11 of 50 losses, got %+v", impact)
				}
				req["force"] = true
				if scenario != "omitted_version" {
					req["ifTableMatch"] = impact.TableETag
				}
				wantKind := "text"
				switch scenario {
				case "omitted_version":
					_, receipt, err := f.s.EditFields(f.ctx, wire(t, id), wire(t, req), "")
					problem, ok := errors.AsType[*model.WorkspaceError](err)
					if !ok || problem.Code != "invalid_field" || problem.FieldPath != "/ifTableMatch" || receipt != nil {
						t.Fatalf("forced edit without ifTableMatch must fail admission: receipt=%+v err=%v", receipt, err)
					}
				case "expected_path":
					req["expectedPath"] = location
					_, receipt, err := f.s.EditFields(f.ctx, wire(t, id), wire(t, req), "")
					problem, ok := errors.AsType[*model.WorkspaceError](err)
					if !ok || problem.Code != "invalid_field" || receipt != nil {
						t.Fatalf("non-drop expectedPath must fail admission: receipt=%+v err=%v", receipt, err)
					}
				case "concurrent_row_write":
					writer := handle.Write().Statement
					original := writer.ConnPool
					pool, err := handle.Write().DB()
					if err != nil {
						t.Fatal(err)
					}
					other := fixture(t, db.New(peer), peer)
					writer.ConnPool = beforeWriteBegin{ConnPool: original, pool: pool, run: func() {
						mustStatus(t, other.batch("", update(id, inserted.Items[11].RowID, record{"Notes": "abc"})), "")
					}}
					defer func() { writer.ConnPool = original }()
					f.fieldCommit(id, req, "")
					wantKind = "number"
					input[11]["Notes"] = "abc"
				case "concurrent_move":
					writer := handle.Write().Statement
					original := writer.ConnPool
					pool, err := handle.Write().DB()
					if err != nil {
						t.Fatal(err)
					}
					other := fixture(t, db.New(peer), peer)
					var current string
					writer.ConnPool = beforeWriteBegin{ConnPool: original, pool: pool, run: func() {
						moved, mErr := other.s.Move(other.ctx, model.WorkspaceMove{
							RequestID:   uuid.NewV7().String(),
							Path:        location,
							IfMatch:     impact.TableETag,
							Destination: location + ".moved",
						})
						if mErr != nil || moved.Status != "committed" {
							t.Fatalf("concurrent move: %+v %v", moved, mErr)
						}
						current = other.definition(id).TableETag
					}}
					defer func() { writer.ConnPool = original }()
					refused := f.fieldCommit(id, req, "etag_conflict")
					if current == "" || current == impact.TableETag || refused.Error.CurrentETag != current {
						t.Fatalf("conflict version = %q, want newly committed %q (preview %q)", refused.Error.CurrentETag, current, impact.TableETag)
					}
				default:
					f.fieldCommit(id, req, "")
					wantKind = "number"
				}
				if got := f.definition(id).Fields[0].Kind; got != wantKind {
					t.Fatalf("Notes kind = %q, want %q", got, wantKind)
				}
				for index, item := range inserted.Items {
					want := string(wire(t, input[index]["Notes"]))
					if wantKind == "number" {
						want = ""
						if index >= 11 && input[index]["Notes"] != "abc" {
							want = strconv.Itoa(index + 1)
						}
					}
					values := f.values(item.RowID)
					wantTitle := string(wire(t, input[index]["Title"]))
					if string(values[def.Fields[0].ID]) != want || string(values[def.Fields[1].ID]) != wantTitle {
						t.Fatalf("row %s: got Notes=%s and Title=%s, want Notes=%s and Title=%s", item.RowID, values[def.Fields[0].ID], values[def.Fields[1].ID], want, wantTitle)
					}
				}
			})
		}
	})
}
