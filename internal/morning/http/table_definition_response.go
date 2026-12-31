package http

import (
	"encoding/json/jsontext"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

func tableList[A, B any](input []A, project func(A) B) []B {
	if input == nil {
		return nil
	}
	out := make([]B, len(input))
	for i, item := range input {
		out[i] = project(item)
	}
	return out
}

func tablePointer[A, B any](input *A, project func(A) B) *B {
	if input == nil {
		return nil
	}
	return new(project(*input))
}

func tableStrings[S ~string](input []S) []string {
	return tableList(input, func(s S) string { return string(s) })
}

func tableStringPointer[S ~string](input *S) *string {
	if input == nil {
		return nil
	}
	return new(string(*input))
}

func tableKeys[S ~string, V any](input map[S]V) map[string]V {
	if input == nil {
		return nil
	}
	out := make(map[string]V, len(input))
	for key, v := range input {
		out[string(key)] = v
	}
	return out
}

func tableCells[S ~string](input map[S]jsontext.Value) map[string]any {
	if input == nil {
		return nil
	}
	out := make(map[string]any, len(input))
	for key, v := range input {
		out[string(key)] = v
	}
	return out
}

type TableOptionResp struct {
	ID    string `json:"id" binding:"required"`
	Name  string `json:"name" binding:"required"`
	Color string `json:"color" binding:"required"`
}

func tableOptionResponse(value model.TableOption) TableOptionResp {
	return TableOptionResp{
		ID:    string(value.ID),
		Name:  value.Name,
		Color: value.Color,
	}
}

type TableFieldConfigResp struct {
	Format   string            `json:"format,omitempty"`
	Decimals jsontext.Value    `json:"decimals,omitzero" swaggertype:"integer"`
	Currency string            `json:"currency,omitempty"`
	WithTime bool              `json:"withTime,omitzero"`
	Timezone string            `json:"timezone,omitempty"`
	Options  []TableOptionResp `json:"options,omitzero"`
	Multiple bool              `json:"multiple,omitzero"`
	Table    string            `json:"table,omitempty"`
	Display  string            `json:"display,omitempty" enums:"auto,long,short"`
}

func tableFieldConfigResponse(value model.TableFieldConfig) TableFieldConfigResp {
	return TableFieldConfigResp{
		Format:   value.Format,
		Decimals: value.Decimals,
		Currency: value.Currency,
		WithTime: value.WithTime,
		Timezone: value.Timezone,
		Options:  tableList(value.Options, tableOptionResponse),
		Multiple: value.Multiple,
		Table:    string(value.Table),
		Display:  value.Display,
	}
}

type TableOptionsPageResp struct {
	Offset     int    `json:"offset" binding:"required"`
	Total      int    `json:"total" binding:"required"`
	Complete   bool   `json:"complete" binding:"required"`
	NextCursor string `json:"nextCursor,omitempty"`
	DetailsRef string `json:"detailsRef,omitempty"`
}

func tableOptionsPageResponse(value model.TableOptionsPage) TableOptionsPageResp {
	return TableOptionsPageResp{
		Offset:     value.Offset,
		Total:      value.Total,
		Complete:   value.Complete,
		NextCursor: value.NextCursor,
		DetailsRef: value.DetailsRef,
	}
}

type TableFieldInfoResp struct {
	ID               string                `json:"id" binding:"required"`
	Name             string                `json:"name" binding:"required"`
	Kind             string                `json:"kind" binding:"required"`
	Description      string                `json:"description" binding:"required"`
	Primary          bool                  `json:"primary,omitzero"`
	Config           TableFieldConfigResp  `json:"config" binding:"required"`
	Writable         bool                  `json:"writable" binding:"required"`
	Operators        []string              `json:"operators" binding:"required"`
	Sortable         bool                  `json:"sortable" binding:"required"`
	Groupable        bool                  `json:"groupable" binding:"required"`
	OrderedIndex     bool                  `json:"orderedIndex" binding:"required"`
	MembershipIndex  bool                  `json:"membershipIndex" binding:"required"`
	FullTextEligible bool                  `json:"fullTextEligible" binding:"required"`
	FullTextSelected bool                  `json:"fullTextSelected" binding:"required"`
	OptionsPage      *TableOptionsPageResp `json:"optionsPage,omitempty"`
}

func tableFieldInfoResponse(value model.TableFieldInfo) TableFieldInfoResp {
	return TableFieldInfoResp{
		ID:               string(value.ID),
		Name:             value.Name,
		Kind:             value.Kind,
		Description:      value.Description,
		Primary:          value.Primary,
		Config:           tableFieldConfigResponse(value.Config),
		Writable:         value.Writable,
		Operators:        value.Operators,
		Sortable:         value.Sortable,
		Groupable:        value.Groupable,
		OrderedIndex:     value.OrderedIndex,
		MembershipIndex:  value.MembershipIndex,
		FullTextEligible: value.FullTextEligible,
		FullTextSelected: value.FullTextSelected,
		OptionsPage:      tablePointer(value.OptionsPage, tableOptionsPageResponse),
	}
}

type TableIndexResp struct {
	Name   string   `json:"name" binding:"required"`
	Fields []string `json:"fields" binding:"required" extensions:"x-closed-parent"`
}

func tableIndexResponse(value model.TableIndex) TableIndexResp {
	return TableIndexResp{
		Name:   value.Name,
		Fields: tableStrings(value.Fields),
	}
}

type TableSortResp struct {
	Field string `json:"field" binding:"required" extensions:"x-closed-parent"`
	Desc  bool   `json:"desc,omitzero"`
}

func tableSortResponse(value model.TableSort) TableSortResp {
	return TableSortResp{
		Field: value.Field,
		Desc:  value.Desc,
	}
}

type TableViewResp struct {
	ID             string          `json:"id" binding:"required"`
	Name           string          `json:"name" binding:"required"`
	Layout         string          `json:"layout" binding:"required" enums:"table,board,timeline,calendar,gantt,plugin"`
	GroupByFieldID string          `json:"groupByFieldID,omitempty"`
	DateFieldID    string          `json:"dateFieldID,omitempty"`
	EndDateFieldID string          `json:"endDateFieldID,omitempty"`
	CoverFieldID   string          `json:"coverFieldID,omitempty"`
	CalendarMode   string          `json:"calendarMode,omitempty" enums:"month,week,day"`
	GanttScale     string          `json:"ganttScale,omitempty" enums:"day,week,month,quarter,year"`
	GanttRowMode   string          `json:"ganttRowMode,omitempty" enums:"all_rows,visible_horizon"`
	PluginPackage  string          `json:"pluginPackage,omitempty"`
	PluginPanelID  string          `json:"pluginPanelID,omitempty"`
	FieldOrder     []string        `json:"fieldOrder" binding:"required"`
	Hidden         []string        `json:"hidden" binding:"required"`
	Widths         map[string]int  `json:"widths" binding:"required"`
	RowHeight      string          `json:"rowHeight,omitempty" enums:"short,medium,tall,extraTall"`
	FrozenFieldID  string          `json:"frozenFieldID,omitempty"`
	Filter         jsontext.Value  `json:"filter,omitzero" swaggertype:"object" extensions:"x-schema-ref=#/components/schemas/http.TableFilterInput"`
	Sort           []TableSortResp `json:"sort" binding:"required"`
}

func tableViewResponse(value model.TableView) TableViewResp {
	return TableViewResp{
		ID:             string(value.ID),
		Name:           value.Name,
		Layout:         value.Layout,
		GroupByFieldID: string(value.GroupByFieldID),
		DateFieldID:    string(value.DateFieldID),
		EndDateFieldID: string(value.EndDateFieldID),
		CoverFieldID:   string(value.CoverFieldID),
		CalendarMode:   value.CalendarMode,
		GanttScale:     value.GanttScale,
		GanttRowMode:   value.GanttRowMode,
		PluginPackage:  value.PluginPackage,
		PluginPanelID:  value.PluginPanelID,
		FieldOrder:     tableStrings(value.FieldOrder),
		Hidden:         tableStrings(value.Hidden),
		Widths:         tableKeys(value.Widths),
		RowHeight:      value.RowHeight,
		FrozenFieldID:  string(value.FrozenFieldID),
		Filter:         value.Filter,
		Sort:           tableList(value.Sort, tableSortResponse),
	}
}

type ViewIssueResp struct {
	Code      string `json:"code" binding:"required"`
	Message   string `json:"message" binding:"required"`
	FieldPath string `json:"fieldPath" binding:"required"`
	FieldID   string `json:"fieldID" binding:"required"`
	LastName  string `json:"lastName" binding:"required"`
	Reason    string `json:"reason" binding:"required"`
}

func viewIssueResponse(value model.ViewIssue) ViewIssueResp {
	return ViewIssueResp{
		Code:      value.Code,
		Message:   value.Message,
		FieldPath: string(value.FieldPath),
		FieldID:   string(value.FieldID),
		LastName:  value.LastName,
		Reason:    value.Reason,
	}
}

type ViewReadResp struct {
	View      TableViewResp   `json:"view" binding:"required"`
	ViewETag  string          `json:"viewETag" binding:"required"`
	QueryRev  string          `json:"queryRev" binding:"required"`
	IsDefault bool            `json:"isDefault" binding:"required"`
	Status    string          `json:"status" binding:"required"`
	Issues    []ViewIssueResp `json:"issues" binding:"required"`
}

func viewReadResponse(value model.ViewRead) ViewReadResp {
	return ViewReadResp{
		View:      tableViewResponse(value.View),
		ViewETag:  value.ViewETag,
		QueryRev:  value.QueryRev,
		IsDefault: value.IsDefault,
		Status:    value.Status,
		Issues:    tableList(value.Issues, viewIssueResponse),
	}
}

type QViewResp struct {
	ID        string `json:"id" binding:"required"`
	Name      string `json:"name" binding:"required"`
	IsDefault bool   `json:"isDefault" binding:"required"`
	ViewETag  string `json:"viewETag" binding:"required"`
	QueryRev  string `json:"queryRev" binding:"required"`
	Status    string `json:"status" binding:"required"`
}

func qViewResponse(value model.QView) QViewResp {
	return QViewResp{
		ID:        string(value.ID),
		Name:      value.Name,
		IsDefault: value.IsDefault,
		ViewETag:  value.ViewETag,
		QueryRev:  value.QueryRev,
		Status:    value.Status,
	}
}

type RecordPageSectionResp struct {
	ID            string   `json:"id" binding:"required"`
	Title         string   `json:"title" binding:"required"`
	ShowTitle     *bool    `json:"showTitle,omitempty"`
	TitleSize     string   `json:"titleSize,omitempty" enums:"sm,md,lg"`
	Direction     string   `json:"direction,omitempty" enums:"vertical,horizontal"`
	Align         string   `json:"align,omitempty" enums:"left,stretch"`
	Columns       int      `json:"columns" binding:"required"`
	LabelPosition string   `json:"labelPosition,omitempty" enums:"side,top"`
	ShowFieldName *bool    `json:"showFieldName,omitempty"`
	ShowFieldIcon *bool    `json:"showFieldIcon,omitempty"`
	Tone          string   `json:"tone,omitempty" enums:"none,muted,blue,warm"`
	Bordered      bool     `json:"bordered,omitzero"`
	Collapsed     bool     `json:"collapsed,omitzero"`
	FieldIDs      []string `json:"fieldIDs" binding:"required"`
}

func recordPageSectionResponse(value model.RecordPageSection) RecordPageSectionResp {
	fieldIDs := tableStrings(value.FieldIDs)
	if fieldIDs == nil {
		fieldIDs = []string{}
	}
	return RecordPageSectionResp{
		ID:            value.ID,
		Title:         value.Title,
		ShowTitle:     value.ShowTitle,
		TitleSize:     value.TitleSize,
		Direction:     value.Direction,
		Align:         value.Align,
		Columns:       value.Columns,
		LabelPosition: value.LabelPosition,
		ShowFieldName: value.ShowFieldName,
		ShowFieldIcon: value.ShowFieldIcon,
		Tone:          value.Tone,
		Bordered:      value.Bordered,
		Collapsed:     value.Collapsed,
		FieldIDs:      fieldIDs,
	}
}

type RecordPageConfigResp struct {
	Mode             string                  `json:"mode,omitempty" enums:"side_peek,center_modal,full_page"`
	Preset           string                  `json:"preset,omitempty" enums:"single_column,two_column,doc_first,grouped"`
	TitleFieldID     string                  `json:"titleFieldID,omitempty"`
	TitleSize        string                  `json:"titleSize,omitempty" enums:"default,large"`
	FollowViewHidden bool                    `json:"followViewHidden,omitzero"`
	ShowBacklinks    *bool                   `json:"showBacklinks,omitempty"`
	ShowPlugins      *bool                   `json:"showPlugins,omitempty"`
	Sections         []RecordPageSectionResp `json:"sections,omitempty"`
}

func recordPageConfigResponse(value model.RecordPageConfig) RecordPageConfigResp {
	return RecordPageConfigResp{
		Mode:             value.Mode,
		Preset:           value.Preset,
		TitleFieldID:     string(value.TitleFieldID),
		TitleSize:        value.TitleSize,
		FollowViewHidden: value.FollowViewHidden,
		ShowBacklinks:    value.ShowBacklinks,
		ShowPlugins:      value.ShowPlugins,
		Sections:         tableList(value.Sections, recordPageSectionResponse),
	}
}

type TableAutoIndexResp struct {
	Name       string    `json:"name" binding:"required"`
	FieldID    string    `json:"fieldID" binding:"required"`
	Priority   int       `json:"priority" binding:"required"`
	LastUsedAt time.Time `json:"lastUsedAt" binding:"required"`
}

func tableAutoIndexResponse(value model.TableAutoIndex) TableAutoIndexResp {
	return TableAutoIndexResp{
		Name:       value.Name,
		FieldID:    string(value.FieldID),
		Priority:   value.Priority,
		LastUsedAt: value.LastUsedAt,
	}
}

type TableReadResp struct {
	ID             string                `json:"id" binding:"required"`
	Path           string                `json:"path" binding:"required"`
	Name           string                `json:"name" binding:"required"`
	Description    string                `json:"description,omitempty"`
	Fields         []TableFieldInfoResp  `json:"fields" binding:"required"`
	Primary        *string               `json:"primary" binding:"required" extensions:"x-nullable"`
	Indexes        []TableIndexResp      `json:"indexes" binding:"required"`
	FullText       []string              `json:"fullText" binding:"required"`
	RecordPage     *RecordPageConfigResp `json:"recordPage,omitempty"`
	AutoIndexes    []TableAutoIndexResp  `json:"autoIndexes,omitempty"`
	DefinitionETag string                `json:"definitionETag" binding:"required"`
	OptionsRev     int64                 `json:"optionsRev"`
	TableETag      string                `json:"tableETag" binding:"required"`
	Views          []QViewResp           `json:"views" binding:"required"`
	DefaultView    ViewReadResp          `json:"defaultView" binding:"required"`
}

func tableReadResponse(value model.TableRead) TableReadResp {
	return TableReadResp{
		ID:             string(value.ID),
		Path:           value.Path,
		Name:           value.Name,
		Description:    value.Description,
		Fields:         tableList(value.Fields, tableFieldInfoResponse),
		Primary:        tableStringPointer(value.Primary),
		Indexes:        tableList(value.Indexes, tableIndexResponse),
		FullText:       tableStrings(value.FullText),
		RecordPage:     tablePointer(value.RecordPage, recordPageConfigResponse),
		AutoIndexes:    tableList(value.AutoIndexes, tableAutoIndexResponse),
		DefinitionETag: value.DefinitionETag,
		OptionsRev:     value.OptionsRev,
		TableETag:      value.TableETag,
		Views:          tableList(value.Views, qViewResponse),
		DefaultView:    viewReadResponse(value.DefaultView),
	}
}
