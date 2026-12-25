package workspace_test

import (
	"encoding/json/jsontext"
	"errors"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestTableRejectsBusinessConstraints(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service := workspace.New(store, nil)
		ctx := admin(t)
		const path = "/data/plain.data"
		target := requestJSON(t, path)
		assertProblem := func(t *testing.T, want string, result model.WorkspaceWriteResult, err error) {
			t.Helper()
			problem := result.Error
			if direct, ok := errors.AsType[*model.WorkspaceError](model.WorkspacePublicError(err)); ok {
				problem = direct
			}
			if problem == nil || problem.Code != want {
				t.Fatalf("want %s, got status=%q problem=%+v error=%v", want, result.Status, problem, err)
			}
		}
		for _, invalid := range []struct{ name, input string }{
			{"rowKey", `{"path":"/data/obsolete-key.data","rowKey":[]}`},
			{"required", `{"path":"/data/obsolete-required.data","fields":[{"name":"Name","kind":"text","required":false}]}`},
		} {
			t.Run(invalid.name, func(t *testing.T) {
				result, err := service.CreateTable(ctx, jsontext.Value(invalid.input), rid())
				assertProblem(t, "invalid_config", result, err)
			})
		}
		definition, err := service.CreateTable(ctx, jsontext.Value(`{"path":"/data/plain.data","fields":[{"name":"Name","kind":"text"},{"name":"Link","kind":"relation","config":{"table":"/data/plain.data"}}]}`), rid())
		if err != nil || definition.Status != "committed" {
			t.Fatalf("create plain table: %+v %v", definition, err)
		}
		inserted := write(t, service, path, definition.Items[0].DefinitionETag, jsontext.Value(`{"Name":"same"}`))
		t.Run("exact", func(t *testing.T) {
			_, err := service.Exact(ctx, target, jsontext.Value(`{"rows":[{"key":{"Name":"same"}}]}`))
			if problem, ok := errors.AsType[*model.TableDiagnostic](err); !ok || problem.Code != "invalid_reference" {
				t.Fatalf("want invalid_reference, got %v", err)
			}
		})
		t.Run("update", func(t *testing.T) {
			result, err := service.Update(ctx, target, jsontext.Value(`{"updates":[{"row":{"key":{"Name":"same"}},"set":{"Name":"different"}}]}`), rid())
			assertProblem(t, "invalid_reference", result, err)
		})
		t.Run("checkRow", func(t *testing.T) {
			result, err := service.ApplyBatch(ctx, jsontext.Value(`{"items":[{"kind":"checkRow","table":"/data/plain.data","row":{"key":{"Name":"same"}}}]}`), rid())
			assertProblem(t, "invalid_reference", result, err)
		})
		t.Run("relation", func(t *testing.T) {
			result, err := service.Insert(ctx, target, jsontext.Value(`{"rows":[{"Link":{"key":{"Name":"same"}}}]}`), rid())
			assertProblem(t, "invalid_reference", result, err)
		})
		t.Run("onKeyConflict", func(t *testing.T) {
			result, err := service.Insert(ctx, target, jsontext.Value(`{"rows":[{"Name":"same"}],"onKeyConflict":"keep"}`), rid())
			assertProblem(t, "invalid_field", result, err)
		})
		read := exactItem(t, service, path, inserted.Items[0].RowID)
		if read.Row == nil || read.Row.ETag != inserted.Items[0].ETag {
			t.Fatalf("rejected input changed original row: %+v", read)
		}
	})
}

func TestTableStoresIdenticalRowsUnderDistinctIDs(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service := workspace.New(store, nil)
		const path = "/data/duplicates.data"
		definition, err := service.CreateTable(admin(t), jsontext.Value(`{"path":"/data/duplicates.data","fields":[{"name":"Label","kind":"text"},{"name":"Count","kind":"number"}]}`), rid())
		if err != nil || definition.Status != "committed" {
			t.Fatalf("define: %+v %v", definition, err)
		}
		value := jsontext.Value(`{"Label":"Same","Count":0}`)
		result := write(t, service, path, definition.Items[0].DefinitionETag, value, value)
		if len(result.Items) != 2 || result.Items[0].RowID == result.Items[1].RowID {
			t.Fatalf("want two distinct row IDs, got %+v", result.Items)
		}
		current, err := service.ReadTable(admin(t), requestJSON(t, path))
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range result.Items {
			read := exactItem(t, service, path, item.RowID)
			if read.Row == nil || read.Row.RowID != item.RowID || string(read.Row.Values[string(current.Fields[0].ID)]) != `"Same"` || string(read.Row.Values[string(current.Fields[1].ID)]) != `0` {
				t.Fatalf("row %s did not persist both identical values: %+v", item.RowID, read.Row)
			}
		}
	})
}
