package model

import (
	"encoding/json/jsontext"

	base "github.com/vibeidle/morning/internal/base/model"
)

// TableDefinition binds all dependencies to field identities, not names or value paths.
type TableDefinition struct {
	Name       string                  `json:"name"`
	Fields     []TableField            `json:"fields"`
	Indexes    []TableIndex            `json:"indexes"`
	FullText   []base.WorkspaceFieldID `json:"fullText"`
	RecordPage *RecordPageConfig       `json:"recordPage,omitzero"`
}

type RecordPageSection struct {
	ID            string                  `json:"id"`
	Title         string                  `json:"title"`
	ShowTitle     *bool                   `json:"showTitle,omitzero"`
	TitleSize     string                  `json:"titleSize,omitzero"`
	Direction     string                  `json:"direction,omitzero"`
	Align         string                  `json:"align,omitzero"`
	Columns       int                     `json:"columns"`
	LabelPosition string                  `json:"labelPosition,omitzero"`
	ShowFieldName *bool                   `json:"showFieldName,omitzero"`
	ShowFieldIcon *bool                   `json:"showFieldIcon,omitzero"`
	Tone          string                  `json:"tone,omitzero"`
	Bordered      bool                    `json:"bordered,omitzero"`
	Collapsed     bool                    `json:"collapsed,omitzero"`
	FieldIDs      []base.WorkspaceFieldID `json:"fieldIDs"`
}

type RecordPageConfig struct {
	Mode             string                `json:"mode,omitzero"`
	Preset           string                `json:"preset,omitzero"`
	TitleFieldID     base.WorkspaceFieldID `json:"titleFieldID,omitzero"`
	TitleSize        string                `json:"titleSize,omitzero"`
	FollowViewHidden bool                  `json:"followViewHidden,omitzero"`
	ShowBacklinks    *bool                 `json:"showBacklinks,omitzero"`
	ShowPlugins      *bool                 `json:"showPlugins,omitzero"`
	Sections         []RecordPageSection   `json:"sections,omitzero"`
}

type TableIndex struct {
	Name   string                  `json:"name"`
	Fields []base.WorkspaceFieldID `json:"fields"`
}

type TableField struct {
	ID          base.WorkspaceFieldID `json:"id"`
	Name        string                `json:"name"`
	Kind        string                `json:"kind"`
	Description string                `json:"description"`
	Primary     bool                  `json:"primary,omitzero"`
	Config      TableFieldConfig      `json:"config"`
}

// TableFieldConfig holds only settings admitted for the field's kind. Decimals retains its exact integer token.
type TableFieldConfig struct {
	Format   string               `json:"format,omitempty"`
	Decimals jsontext.Value       `json:"decimals,omitzero"`
	Currency string               `json:"currency,omitempty"`
	WithTime bool                 `json:"withTime,omitzero"`
	Timezone string               `json:"timezone,omitempty"`
	Options  []TableOption        `json:"options,omitzero"`
	Multiple bool                 `json:"multiple,omitzero"`
	Table    base.WorkspaceNodeID `json:"table,omitempty"`
	Display  string               `json:"display,omitempty"`
}

type TableOption struct {
	ID    base.WorkspaceOptionID `json:"id"`
	Name  string                 `json:"name"`
	Color string                 `json:"color"`
}

type TableFieldInfo struct {
	ID               base.WorkspaceFieldID `json:"id"`
	Name             string                `json:"name"`
	Kind             string                `json:"kind"`
	Description      string                `json:"description"`
	Primary          bool                  `json:"primary,omitzero"`
	Config           TableFieldConfig      `json:"config"`
	Writable         bool                  `json:"writable"`
	Operators        []string              `json:"operators"`
	Sortable         bool                  `json:"sortable"`
	Groupable        bool                  `json:"groupable"`
	OrderedIndex     bool                  `json:"orderedIndex"`
	MembershipIndex  bool                  `json:"membershipIndex"`
	FullTextEligible bool                  `json:"fullTextEligible"`
	FullTextSelected bool                  `json:"fullTextSelected"`
	OptionsPage      *TableOptionsPage     `json:"optionsPage,omitempty"`
}

type TableOptionsPage struct {
	Offset     int    `json:"offset"`
	Total      int    `json:"total"`
	Complete   bool   `json:"complete"`
	NextOffset *int   `json:"-"`
	NextCursor string `json:"nextCursor,omitempty"`
	DetailsRef string `json:"detailsRef,omitempty"`
}

type TableDiagnostic struct {
	Code           string                `json:"code"`
	Message        string                `json:"message"`
	FieldPath      jsontext.Pointer      `json:"fieldPath"`
	TableID        base.WorkspaceNodeID  `json:"tableID,omitempty"`
	FieldID        base.WorkspaceFieldID `json:"fieldID,omitempty"`
	RowID          base.WorkspaceRowID   `json:"rowID,omitempty"`
	Expected       string                `json:"expected,omitempty"`
	AllowedOps     []string              `json:"allowedOps,omitempty"`
	ValidOptions   []string              `json:"validOptions,omitzero"`
	OptionsPage    *TableOptionsPage     `json:"optionsPage,omitempty"`
	Current        jsontext.Value        `json:"current,omitzero"`
	CurrentMissing bool                  `json:"currentMissing,omitzero"`
	CurrentETag    string                `json:"currentETag,omitempty"`
	DefinitionETag string                `json:"definitionETag,omitempty"`
	Hint           string                `json:"hint,omitempty"`
	Layer          string                `json:"layer,omitempty"`
	Unit           string                `json:"unit,omitempty"`
	Actual         *int                  `json:"actual,omitempty"`
	Limit          *int                  `json:"limit,omitempty"`
}

func (d *TableDiagnostic) Error() string {
	return d.Code + " at " + string(d.FieldPath) + ": " + d.Message
}

// TableRowValue carries canonical cell values keyed by field ID or field name.
type TableRowValue struct {
	RowID           base.WorkspaceRowID       `json:"rowID,omitempty"`
	ETag            string                    `json:"etag,omitempty"`
	Values          map[string]jsontext.Value `json:"values"`
	Meta            *WorkspaceRowMeta         `json:"meta,omitempty"`
	Expanded        map[string]jsontext.Value `json:"expanded,omitempty"`
	TruncatedFields []string                  `json:"truncatedFields,omitzero"`
}

type TableOutputField struct {
	Name    string                `json:"name"`
	FieldID base.WorkspaceFieldID `json:"fieldID"`
}

type TableOutputSchema struct {
	TableID        base.WorkspaceNodeID `json:"tableID"`
	DefinitionETag string               `json:"definitionETag"`
	Fields         []TableOutputField   `json:"fields"`
	Schema         jsontext.Value       `json:"schema"`
}
