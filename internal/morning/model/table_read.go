package model

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"

	base "github.com/vibeidle/morning/internal/base/model"
)

type TableSort struct {
	Field string `json:"field"`
	Desc  bool   `json:"desc,omitzero"`
}

type TableView struct {
	ID             base.WorkspaceViewID          `json:"id"`
	Name           string                        `json:"name"`
	Layout         string                        `json:"layout"`
	GroupByFieldID base.WorkspaceFieldID         `json:"groupByFieldID,omitzero"`
	DateFieldID    base.WorkspaceFieldID         `json:"dateFieldID,omitzero"`
	EndDateFieldID base.WorkspaceFieldID         `json:"endDateFieldID,omitzero"`
	CoverFieldID   base.WorkspaceFieldID         `json:"coverFieldID,omitzero"`
	CalendarMode   string                        `json:"calendarMode,omitzero"`
	GanttScale     string                        `json:"ganttScale,omitzero"`
	GanttRowMode   string                        `json:"ganttRowMode,omitzero"`
	PluginPackage  string                        `json:"pluginPackage,omitempty"`
	PluginPanelID  string                        `json:"pluginPanelID,omitempty"`
	FieldOrder     []base.WorkspaceFieldID       `json:"fieldOrder"`
	Hidden         []base.WorkspaceFieldID       `json:"hidden"`
	Widths         map[base.WorkspaceFieldID]int `json:"widths"`
	RowHeight      string                        `json:"rowHeight,omitzero"`
	FrozenFieldID  base.WorkspaceFieldID         `json:"frozenFieldID,omitzero"`
	Filter         jsontext.Value                `json:"filter,omitzero"`
	Sort           []TableSort                   `json:"sort"`
}

// LayoutState returns the persisted layout fields of this table view.
func (v TableView) LayoutState() TableViewLayout {
	return TableViewLayout{
		Layout:         v.Layout,
		GroupByFieldID: v.GroupByFieldID,
		DateFieldID:    v.DateFieldID,
		EndDateFieldID: v.EndDateFieldID,
		CoverFieldID:   v.CoverFieldID,
		CalendarMode:   v.CalendarMode,
		GanttScale:     v.GanttScale,
		GanttRowMode:   v.GanttRowMode,
		PluginPackage:  v.PluginPackage,
		PluginPanelID:  v.PluginPanelID,
		FieldOrder:     v.FieldOrder,
		Hidden:         v.Hidden,
		Widths:         v.Widths,
		RowHeight:      v.RowHeight,
		FrozenFieldID:  v.FrozenFieldID,
		Filter:         v.Filter,
		Sort:           v.Sort,
	}
}

// SetLayout applies layout fields onto this table view.
func (v *TableView) SetLayout(layout TableViewLayout) {
	v.Layout = layout.Layout
	v.GroupByFieldID = layout.GroupByFieldID
	v.DateFieldID = layout.DateFieldID
	v.EndDateFieldID = layout.EndDateFieldID
	v.CoverFieldID = layout.CoverFieldID
	v.CalendarMode = layout.CalendarMode
	v.GanttScale = layout.GanttScale
	v.GanttRowMode = layout.GanttRowMode
	v.PluginPackage = layout.PluginPackage
	v.PluginPanelID = layout.PluginPanelID
	v.FieldOrder = layout.FieldOrder
	v.Hidden = layout.Hidden
	v.Widths = layout.Widths
	v.RowHeight = layout.RowHeight
	v.FrozenFieldID = layout.FrozenFieldID
	v.Filter = layout.Filter
	v.Sort = layout.Sort
}

type TableViewLayout struct {
	Layout         string                        `json:"layout"`
	GroupByFieldID base.WorkspaceFieldID         `json:"groupByFieldID,omitzero"`
	DateFieldID    base.WorkspaceFieldID         `json:"dateFieldID,omitzero"`
	EndDateFieldID base.WorkspaceFieldID         `json:"endDateFieldID,omitzero"`
	CoverFieldID   base.WorkspaceFieldID         `json:"coverFieldID,omitzero"`
	CalendarMode   string                        `json:"calendarMode,omitzero"`
	GanttScale     string                        `json:"ganttScale,omitzero"`
	GanttRowMode   string                        `json:"ganttRowMode,omitzero"`
	PluginPackage  string                        `json:"pluginPackage,omitempty"`
	PluginPanelID  string                        `json:"pluginPanelID,omitempty"`
	FieldOrder     []base.WorkspaceFieldID       `json:"fieldOrder"`
	Hidden         []base.WorkspaceFieldID       `json:"hidden"`
	Widths         map[base.WorkspaceFieldID]int `json:"widths"`
	RowHeight      string                        `json:"rowHeight,omitzero"`
	FrozenFieldID  base.WorkspaceFieldID         `json:"frozenFieldID,omitzero"`
	Filter         jsontext.Value                `json:"filter,omitzero"`
	Sort           []TableSort                   `json:"sort"`
}

type ViewIssue struct {
	Code      string                `json:"code"`
	Message   string                `json:"message"`
	FieldPath jsontext.Pointer      `json:"fieldPath"`
	FieldID   base.WorkspaceFieldID `json:"fieldID"`
	LastName  string                `json:"lastName"`
	Reason    string                `json:"reason"`
}

type ViewRead struct {
	View      TableView   `json:"view"`
	ViewETag  string      `json:"viewETag"`
	QueryRev  string      `json:"queryRev"`
	IsDefault bool        `json:"isDefault"`
	Status    string      `json:"status"`
	Issues    []ViewIssue `json:"issues"`
}

type QView struct {
	ID        base.WorkspaceViewID `json:"id"`
	Name      string               `json:"name"`
	IsDefault bool                 `json:"isDefault"`
	ViewETag  string               `json:"viewETag"`
	QueryRev  string               `json:"queryRev"`
	Status    string               `json:"status"`
}

type RowsPage struct {
	Kind           string               `json:"kind"`
	TableID        base.WorkspaceNodeID `json:"tableID"`
	DefinitionETag string               `json:"definitionETag"`
	OptionsRev     int64                `json:"optionsRev"`
	ViewID         base.WorkspaceViewID `json:"viewID,omitempty"`
	ViewETag       string               `json:"viewETag,omitempty"`
	QueryRev       string               `json:"queryRev,omitempty"`
	Fields         []TableFieldHeader   `json:"fields"`
	Items          []TableRowValue      `json:"items"`
	Refs           *WorkspaceRefs       `json:"refs,omitempty"`
	Pagination     base.Pagination      `json:"pagination"`
	Total          *int64               `json:"total,omitzero"`
}

type RowsWindow struct {
	TableID        base.WorkspaceNodeID `json:"tableID"`
	ViewID         base.WorkspaceViewID `json:"viewID,omitempty"`
	ViewETag       string               `json:"viewETag,omitempty"`
	QueryRev       string               `json:"queryRev,omitempty"`
	DefinitionETag string               `json:"definitionETag"`
	OptionsRev     int64                `json:"optionsRev"`
	Fields         []TableFieldHeader   `json:"fields"`
	Items          []TableRowValue      `json:"items"`
	Refs           *WorkspaceRefs       `json:"refs,omitempty"`
	RefsOmitted    bool                 `json:"refsOmitted,omitempty"`
	Total          *int64               `json:"total,omitzero"`
	Offset         int                  `json:"offset"`
	NextOffset     *int                 `json:"nextOffset,omitzero"`
	HasMore        bool                 `json:"hasMore"`
}

type ExactItem struct {
	Row   *TableRowValue  `json:"row,omitzero"`
	Error *WorkspaceError `json:"error,omitzero"`
}

type ExactResult struct {
	Kind           string               `json:"kind"`
	TableID        base.WorkspaceNodeID `json:"tableID"`
	DefinitionETag string               `json:"definitionETag"`
	Fields         []TableFieldHeader   `json:"fields"`
	Items          []ExactItem          `json:"items"`
	Refs           *WorkspaceRefs       `json:"refs,omitempty"`
}

type StatsPage struct {
	Kind       string           `json:"kind"`
	Items      []map[string]any `json:"items"`
	Pagination base.Pagination  `json:"pagination"`
}

type SchemaTable struct {
	ID             base.WorkspaceNodeID   `json:"id"`
	Path           string                 `json:"path"`
	Name           string                 `json:"name"`
	Description    string                 `json:"description,omitempty"`
	RowCount       int64                  `json:"rowCount"`
	Primary        *base.WorkspaceFieldID `json:"primary"`
	DefinitionETag string                 `json:"definitionETag"`
	TableETag      string                 `json:"tableETag"`
}

type SchemaPage struct {
	Text       string           `json:"text,omitempty"`
	Table      SchemaTable      `json:"table"`
	Fields     []TableFieldInfo `json:"fields"`
	Views      *[]QView         `json:"views,omitzero"`
	View       *ViewRead        `json:"view,omitempty"`
	SampleRows []TableRowValue  `json:"sampleRows,omitempty"`
	Complete   bool             `json:"complete"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

type SchemaPosition struct {
	Meaning             string
	Field, Option, View int
}

func OptionPosition(table base.WorkspaceNodeID, field base.WorkspaceFieldID, tag string, offset int) SchemaPosition {
	return SchemaPosition{Meaning: string(table) + "/" + string(field) + "/" + tag, Option: offset}
}

func (pos SchemaPosition) Cursor() string {
	raw, _ := json.Marshal(pos)
	return base64.RawURLEncoding.EncodeToString(raw)
}
