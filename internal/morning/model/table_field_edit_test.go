package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestWorkspacePublicErrorPreservesDiagnosticLayerAndUnit(t *testing.T) {
	t.Parallel()

	t.Run("preserves explicit query clauses limit=8 without magic-number misclassification", func(t *testing.T) {
		diag := &TableDiagnostic{
			Code:      "limit_exceeded",
			Message:   "Query exceeds clause limit",
			FieldPath: "/filter",
			Layer:     "query",
			Unit:      "clauses",
			Actual:    new(9),
			Limit:     new(8),
		}
		got, ok := WorkspacePublicError(diag).(*WorkspaceError)
		if !ok {
			t.Fatalf("expected *WorkspaceError, got %T", WorkspacePublicError(diag))
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if wire["code"] != "limit_exceeded" || wire["layer"] != "query" || wire["unit"] != "clauses" || wire["limit"] != float64(8) || wire["actual"] != float64(9) {
			t.Fatalf("unexpected public error JSON: %s", raw)
		}
	})

	t.Run("preserves index, definition, cell and row limits", func(t *testing.T) {
		for _, tc := range []struct {
			name, layer, unit string
			actual, limit     int
			fieldID           base.WorkspaceFieldID
		}{
			{"index fields", "index", "fields", 9, 8, ""},
			{"definition bytes", "definition", "bytes", MaxTableDefinitionBytes + 1, MaxTableDefinitionBytes, ""},
			{"definition fields", "definition", "fields", 257, 256, ""},
			{"cell elements", "cell", "elements", 4097, 4096, "field_1"},
			{"cell bytes", "cell", "bytes", 262145, 262144, "field_1"},
			{"row bytes", "row", "bytes", 262145, 262144, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				diag := &TableDiagnostic{
					Code:    "limit_exceeded",
					Message: tc.name,
					FieldID: tc.fieldID,
					Layer:   tc.layer,
					Unit:    tc.unit,
					Actual:  new(tc.actual),
					Limit:   new(tc.limit),
				}
				got, ok := WorkspacePublicError(diag).(*WorkspaceError)
				if !ok {
					t.Fatalf("expected *WorkspaceError, got %T", WorkspacePublicError(diag))
				}
				if got.Layer != tc.layer || got.Unit != tc.unit || got.Limit == nil || *got.Limit != tc.limit || got.Actual == nil || *got.Actual != tc.actual {
					t.Fatalf("got layer=%q unit=%q actual=%v limit=%v, want %q/%q/%d/%d", got.Layer, got.Unit, got.Actual, got.Limit, tc.layer, tc.unit, tc.actual, tc.limit)
				}
			})
		}
	})

	t.Run("populates optionsPage continuation without mutating source diagnostic", func(t *testing.T) {
		next := 32
		diag := &TableDiagnostic{
			Code:           "unknown_option",
			Message:        "Choose an option",
			TableID:        "node_tbl",
			FieldID:        "field_status",
			DefinitionETag: "etag-1",
			OptionsPage:    &TableOptionsPage{Offset: 0, Total: 50, Complete: false, NextOffset: &next},
		}
		got, ok := WorkspacePublicError(diag).(*WorkspaceError)
		if !ok || got.OptionsPage == nil {
			t.Fatalf("expected *WorkspaceError with OptionsPage, got %#v", got)
		}
		wantCursor := OptionPosition("node_tbl", "field_status", "etag-1", 32).Cursor()
		if got.OptionsPage.NextCursor != wantCursor || !strings.Contains(got.Hint, "options 1…32 of 50") {
			t.Fatalf("unexpected continuation: page=%+v hint=%q", got.OptionsPage, got.Hint)
		}
		if diag.OptionsPage.NextCursor != "" {
			t.Fatalf("WorkspacePublicError mutated source OptionsPage: %+v", diag.OptionsPage)
		}
	})

	t.Run("passes through non-workspace errors unchanged", func(t *testing.T) {
		sentinel := stderrors.New("storage failure")
		if got := WorkspacePublicError(sentinel); got != sentinel {
			t.Fatalf("got %v, want %v", got, sentinel)
		}
	})
}

func TestFieldEditWritesAndValidateAPIKey(t *testing.T) {
	t.Parallel()
	writeBody := jsontext.Value(`{"ifDefinitionETag":"etag-1","ops":[{"op":"add","field":{"name":"Score","kind":"number"}}]}`)
	if !FieldEditWrites(writeBody) {
		t.Fatal("expected valid non-preview field edit to report write=true")
	}
	previewBody := jsontext.Value(`{"ifDefinitionETag":"etag-1","preview":true,"ops":[{"op":"add","field":{"name":"Score","kind":"number"}}]}`)
	if FieldEditWrites(previewBody) {
		t.Fatal("expected preview field edit to report write=false")
	}
	if err := ValidateAPIKey("secret-key"); err != nil {
		t.Fatalf("valid key rejected: %v", err)
	}
	for _, bad := range []string{"", "has:colon", " leading", "trailing ", "ctrl\x00key", strings.Repeat("a", 101)} {
		if err := ValidateAPIKey(bad); err == nil {
			t.Errorf("invalid key %q was accepted", bad)
		}
	}
}
