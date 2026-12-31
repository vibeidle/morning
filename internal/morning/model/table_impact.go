package model

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

type TableAutoIndex struct {
	Name       string                `json:"name"`
	FieldID    base.WorkspaceFieldID `json:"fieldID"`
	Priority   int                   `json:"priority"`
	LastUsedAt time.Time             `json:"lastUsedAt"`
}

type TableRead struct {
	ID             base.WorkspaceNodeID    `json:"id"`
	Path           string                  `json:"path"`
	Name           string                  `json:"name"`
	Description    string                  `json:"description,omitempty"`
	Fields         []TableFieldInfo        `json:"fields"`
	Primary        *base.WorkspaceFieldID  `json:"primary"`
	Indexes        []TableIndex            `json:"indexes"`
	FullText       []base.WorkspaceFieldID `json:"fullText"`
	RecordPage     *RecordPageConfig       `json:"recordPage,omitzero"`
	AutoIndexes    []TableAutoIndex        `json:"autoIndexes,omitzero"`
	DefinitionETag string                  `json:"definitionETag"`
	OptionsRev     int64                   `json:"optionsRev"`
	TableETag      string                  `json:"tableETag"`
	Views          []QView                 `json:"views"`
	DefaultView    ViewRead                `json:"defaultView"`
}

type ImpactCounts struct {
	Rows          int `json:"rows"`
	Missing       int `json:"missing"`
	Null          int `json:"null"`
	Stored        int `json:"stored"`
	NonEmpty      int `json:"nonEmpty"`
	Convertible   int `json:"convertible"`
	Unconvertible int `json:"unconvertible"`
	ClearCount    int `json:"clearCount"`
	TakeoverCount int `json:"takeoverCount"`
	AffectedRows  int `json:"affectedRows"`
}

type ImpactSample struct {
	RowID         base.WorkspaceRowID `json:"rowID"`
	Before        jsontext.Value      `json:"before,omitzero"`
	BeforeMissing bool                `json:"beforeMissing,omitzero"`
	After         jsontext.Value      `json:"after,omitzero"`
	AfterMissing  bool                `json:"afterMissing,omitzero"`
	Reason        string              `json:"reason,omitempty"`
	Truncated     bool                `json:"truncated,omitzero"`
}

type ViewEffect struct {
	ID      base.WorkspaceViewID  `json:"id"`
	Name    string                `json:"name"`
	Part    string                `json:"part"`
	FieldID base.WorkspaceFieldID `json:"fieldID,omitempty"`
	Effect  string                `json:"effect"`
}

type IndexEffect struct {
	Name   string `json:"name"`
	Effect string `json:"effect"`
}

type FullTextEffect struct {
	FieldID base.WorkspaceFieldID `json:"fieldID"`
	Effect  string                `json:"effect"`
}

type RecordPageEffect struct {
	Part      string                `json:"part"`
	SectionID string                `json:"sectionID,omitempty"`
	FieldID   base.WorkspaceFieldID `json:"fieldID"`
	Effect    string                `json:"effect"`
}

type TableDependent struct {
	TableID base.WorkspaceNodeID  `json:"tableID"`
	FieldID base.WorkspaceFieldID `json:"fieldID"`
	Reason  string                `json:"reason"`
}

type ImpactAction struct {
	OpIndex *int                  `json:"opIndex,omitempty"`
	Action  string                `json:"action"`
	FieldID base.WorkspaceFieldID `json:"fieldID,omitempty"`
	Counts  ImpactCounts          `json:"counts"`
}

type TableImpact struct {
	OpIndex        *int                  `json:"opIndex,omitempty"`
	Action         string                `json:"action"`
	FieldID        base.WorkspaceFieldID `json:"fieldID,omitempty"`
	Counts         ImpactCounts          `json:"counts"`
	Samples        []ImpactSample        `json:"samples"`
	Kind           string                `json:"kind"`
	TableID        base.WorkspaceNodeID  `json:"tableID"`
	Path           string                `json:"path"`
	DefinitionETag string                `json:"definitionETag"`
	TableETag      string                `json:"tableETag"`
	Views          []ViewEffect          `json:"views"`
	Indexes        []IndexEffect         `json:"indexes"`
	FullText       []FullTextEffect      `json:"fullText"`
	RecordPage     []RecordPageEffect    `json:"recordPage,omitzero"`
	Dependents     []TableDependent      `json:"dependents"`
	NewOptions     []string              `json:"newOptions"`
	Blockers       []WorkspaceError      `json:"blockers"`
	RequiresClear  bool                  `json:"requiresClear"`
	Actions        []ImpactAction        `json:"actions,omitempty"`
}
