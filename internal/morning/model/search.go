package model

import (
	"encoding/json/jsontext"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// SearchObject is one authorized, sanitized projection; source data remains authoritative.
type SearchObject struct {
	// Key is the stable workspace identity or namespaced external identity.
	Key string `json:"key" gorm:"column:key;type:text;primaryKey"`
	// Kind separates document, row, table, catalog and plugin projections.
	Kind string `json:"kind" gorm:"column:kind;type:text;not null"`
	// NodeID locates the workspace owner, or is empty for external projections.
	NodeID base.WorkspaceNodeID `json:"nodeID" gorm:"column:node_id;type:text;not null;index"`
	// RowID locates a logical row, or is empty for other objects.
	RowID base.WorkspaceRowID `json:"rowID" gorm:"column:row_id;type:text;not null"`
	// Title is sanitized display text.
	Title string `json:"title" gorm:"column:title;type:text;not null"`
	// Reference opens the owning workspace object, catalog function or plugin document.
	Reference string `json:"reference" gorm:"column:reference;type:text;not null"`
	// Fields contains only explicitly selected original text, keyed by field location.
	Fields sqltype.JSON `json:"fields" gorm:"column:fields;type:json;not null"`
	// Digest detects unchanged projected content without advancing the corpus.
	Digest string `json:"digest" gorm:"column:digest;type:text;not null"`
}

// TableName fixes the object projection table.
func (SearchObject) TableName() string { return "search_objects" }

// SearchFragment holds host-bounded original text and encoded tokens for native indexes.
type SearchFragment struct {
	// ID is the internal stable row identity.
	ID int64 `json:"id" gorm:"column:id;primaryKey;autoIncrement"`
	// ObjectKey joins fragments to their object identity.
	ObjectKey string `json:"objectKey" gorm:"column:object_key;type:text;not null;index:idx_search_fragment_object"`
	// Field identifies the contributing location within its object.
	Field string `json:"field" gorm:"column:field;type:text;not null"`
	// Text retains original matching-fragment text for snippets.
	Text string `json:"text" gorm:"column:text;type:text;not null"`
	// Tokens contains safe host-encoded lexical words, never backend query syntax.
	Tokens string `json:"tokens" gorm:"column:tokens;type:text;not null"`
}

// TableName fixes the external-content fragment table.
func (SearchFragment) TableName() string { return "search_fragments" }

// SearchGeneration guards complete analyzer rebuilds and relevance continuation.
type SearchGeneration struct {
	// ID is the internal stable row identity.
	ID int64 `json:"id" gorm:"column:id;type:bigint;primaryKey;autoIncrement:false"`
	// Analyzer records the complete dependency, dictionary and host rule fingerprint.
	Analyzer string `json:"analyzer" gorm:"column:analyzer;type:text;not null"`
	// Revision changes transactionally when the searchable corpus changes.
	Revision int64 `json:"revision" gorm:"column:revision;type:bigint;not null"`
}

// TableName fixes the generation table.
func (SearchGeneration) TableName() string { return "search_generation" }

// ContentSearch is an object-level lexical query with restrictions applied before ranking.
type ContentSearch struct {
	// Query is plain text, analyzed into an all-terms match.
	Query string `json:"query"`
	// Kinds optionally limits the supported object categories.
	Kinds []string `json:"kinds,omitempty"`
	// Path restricts workspace locations, including directory descendants.
	Path string `json:"path,omitempty"`
	// Table restricts results to one logical table.
	Table *WorkspaceTarget `json:"table,omitempty"`
	// Filter is the shared typed row predicate and requires Table.
	Filter jsontext.Value `json:"filter,omitzero"`
	// After continues forward with unchanged query and generation.
	After string `json:"after,omitempty"`
	// Before continues backward; END selects the final page.
	Before string `json:"before,omitempty"`
	// Limit defaults to 100 and is bounded to 500 objects.
	Limit int `json:"limit,omitzero"`
}

// SearchHit locates a contributing field and a snippet from a matching fragment.
type SearchHit struct {
	// FieldID identifies a contributing table column, independently of its current name.
	FieldID base.WorkspaceFieldID `json:"fieldID,omitempty"`
	// Field is the current column name, or the fragment name for other locations.
	Field string `json:"field"`
	// Terms lists normalized query words contributed by this fragment.
	Terms []string `json:"terms"`
	// Snippet is bounded original text from a matching fragment.
	Snippet string `json:"snippet"`
}

// ContentSearchItem is a bounded preview with a resolvable reference, never a native score.
type ContentSearchItem struct {
	// Kind separates document, row, table, catalog and plugin projections.
	Kind string `json:"kind"`
	// Title is sanitized display text.
	Title string `json:"title"`
	// Path restricts workspace locations, including directory descendants.
	Path string `json:"path,omitempty"`
	// RowID locates a logical row, or is empty for other objects.
	RowID base.WorkspaceRowID `json:"rowID,omitempty"`
	// Reference opens the owning workspace object, catalog function or plugin document.
	Reference string `json:"reference"`
	// Hits retains all contributing field locations.
	Hits []SearchHit `json:"hits"`
}

// ContentSearchResult uses the standard bidirectional object pagination protocol.
type ContentSearchResult struct {
	// Items contains complete object previews; no matches is an empty list.
	Items []ContentSearchItem `json:"items"`
	// Pagination gives actual availability on both strict sides.
	Pagination base.Pagination `json:"pagination"`
}
