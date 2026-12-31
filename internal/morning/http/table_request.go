package http

// TableFieldInput is a new column; field and option identities are assigned on commit.
type TableFieldInput struct {
	Name        string            `json:"name" binding:"required" extensions:"x-closed-parent"`
	Kind        string            `json:"kind" binding:"required" enums:"text,number,checkbox,date,select,multiSelect,url,file,attachment,relation,identity,message,session,createdAt,updatedAt,createdBy,updatedBy"`
	Description string            `json:"description,omitempty"`
	Primary     bool              `json:"primary,omitzero"`
	Config      *TableConfigInput `json:"config,omitempty"`
}

type TableNewOption struct {
	Name  string `json:"name" binding:"required" extensions:"x-closed-parent"`
	Color string `json:"color,omitempty"`
}

type TableConfigInput struct {
	Format   string           `json:"format,omitempty" extensions:"x-closed-parent"`
	Decimals int              `json:"decimals,omitzero"`
	Currency string           `json:"currency,omitempty"`
	WithTime bool             `json:"withTime,omitzero"`
	Timezone string           `json:"timezone,omitempty"`
	Options  []TableNewOption `json:"options,omitempty"`
	Multiple bool             `json:"multiple,omitzero"`
	// Table is a table path, node ID, or frozen nodeID/admissionPath binding for relation fields.
	Table *TableRefInput `json:"table,omitempty"`
	// Display selects text field record-detail layout: auto (default), long, or short.
	Display string `json:"display,omitempty" enums:"auto,long,short"`
}

type TableBindingInput struct {
	NodeID        string `json:"nodeID" binding:"required" extensions:"x-closed-parent"`
	AdmissionPath string `json:"admissionPath" binding:"required"`
}

type TableRefInput struct {
	Locator string            `json:"locator" extensions:"x-one-of"`
	Binding TableBindingInput `json:"binding" extensions:"x-one-of"`
}

type RecordPageSectionInput struct {
	ID            string   `json:"id,omitempty" extensions:"x-closed-parent"`
	Title         string   `json:"title"`
	ShowTitle     *bool    `json:"showTitle,omitempty"`
	TitleSize     string   `json:"titleSize,omitempty" enums:"sm,md,lg"`
	Direction     string   `json:"direction,omitempty" enums:"vertical,horizontal"`
	Align         string   `json:"align,omitempty" enums:"left,stretch"`
	Columns       int      `json:"columns,omitempty" minimum:"1" maximum:"2"`
	LabelPosition string   `json:"labelPosition,omitempty" enums:"side,top"`
	ShowFieldName *bool    `json:"showFieldName,omitempty"`
	ShowFieldIcon *bool    `json:"showFieldIcon,omitempty"`
	Tone          string   `json:"tone,omitempty" enums:"none,muted,blue,warm"`
	Bordered      bool     `json:"bordered,omitempty"`
	Collapsed     bool     `json:"collapsed,omitzero"`
	FieldIDs      []string `json:"fieldIDs,omitempty"`
}

type RecordPageConfigInput struct {
	Mode             string                   `json:"mode,omitempty" enums:"side_peek,center_modal,full_page" extensions:"x-closed-parent"`
	Preset           string                   `json:"preset,omitempty" enums:"single_column,two_column,doc_first,grouped"`
	TitleFieldID     string                   `json:"titleFieldID,omitempty"`
	TitleSize        string                   `json:"titleSize,omitempty" enums:"default,large"`
	FollowViewHidden bool                     `json:"followViewHidden,omitempty"`
	ShowBacklinks    *bool                    `json:"showBacklinks,omitempty"`
	ShowPlugins      *bool                    `json:"showPlugins,omitempty"`
	Sections         []RecordPageSectionInput `json:"sections,omitempty"`
}

type TableCreateReq struct {
	Path        string            `json:"path" binding:"required" extensions:"x-closed-parent"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Fields      []TableFieldInput `json:"fields,omitempty"`
	Indexes     []TableIndexResp  `json:"indexes,omitempty"`
	// FullText selects fields for row search. Omit it to select all text fields, or send [] to select none.
	FullText    []string               `json:"fullText,omitzero"`
	RecordPage  *RecordPageConfigInput `json:"recordPage,omitempty"`
	InitialView *TableViewInput        `json:"initialView,omitempty"`
	RequestID   string                 `json:"requestID,omitempty"`
}

type TableSettingsReq struct {
	IfDefinitionETag string                 `json:"ifDefinitionETag" binding:"required" extensions:"x-closed-parent"`
	RequestID        string                 `json:"requestID,omitempty"`
	Name             string                 `json:"name,omitempty"`
	Description      *string                `json:"description,omitempty"`
	Primary          *string                `json:"primary,omitempty" extensions:"x-nullable"`
	Indexes          []TableIndexResp       `json:"indexes,omitempty"`
	FullText         []string               `json:"fullText,omitempty"`
	RecordPage       *RecordPageConfigInput `json:"recordPage,omitempty" extensions:"x-nullable"`
}

type TablePositionInput struct {
	Before string `json:"before,omitempty" extensions:"x-exclusive,x-closed-parent"`
	After  string `json:"after,omitempty" extensions:"x-exclusive"`
}

type TableAddFieldReq struct {
	IfDefinitionETag string              `json:"ifDefinitionETag" binding:"required" extensions:"x-closed-parent"`
	RequestID        string              `json:"requestID,omitempty"`
	IfTableMatch     string              `json:"ifTableMatch,omitempty"`
	Field            TableFieldInput     `json:"field" binding:"required"`
	Position         *TablePositionInput `json:"position,omitempty"`
}

type TableOptionAdd struct {
	Op     string `json:"op" binding:"required" enums:"add" extensions:"x-closed-parent"`
	Name   string `json:"name" binding:"required"`
	Color  string `json:"color,omitempty"`
	Before string `json:"before,omitempty"`
}

type TableOptionPatch struct {
	Op    string `json:"op" binding:"required" enums:"patch" extensions:"x-closed-parent"`
	ID    string `json:"id" binding:"required"`
	Name  string `json:"name,omitempty"`
	Color string `json:"color,omitempty"`
}

type TableOptionMove struct {
	Op     string  `json:"op" binding:"required" enums:"move" extensions:"x-closed-parent"`
	ID     string  `json:"id" binding:"required"`
	Before *string `json:"before" binding:"required" extensions:"x-nullable"`
}

type TableOptionRemove struct {
	Op string `json:"op" binding:"required" enums:"remove" extensions:"x-closed-parent"`
	ID string `json:"id" binding:"required"`
}

type TableOptionMerge struct {
	Op   string `json:"op" binding:"required" enums:"merge" extensions:"x-closed-parent"`
	ID   string `json:"id" binding:"required"`
	Into string `json:"into" binding:"required"`
}

type TableOptionOp struct {
	Add    TableOptionAdd    `json:"add" extensions:"x-one-of"`
	Patch  TableOptionPatch  `json:"patch" extensions:"x-one-of"`
	Move   TableOptionMove   `json:"move" extensions:"x-one-of"`
	Remove TableOptionRemove `json:"remove" extensions:"x-one-of"`
	Merge  TableOptionMerge  `json:"merge" extensions:"x-one-of"`
}

type TablePatchFieldReq struct {
	IfDefinitionETag string            `json:"ifDefinitionETag" binding:"required" extensions:"x-closed-parent"`
	RequestID        string            `json:"requestID,omitempty"`
	IfTableMatch     string            `json:"ifTableMatch,omitempty"`
	Preview          bool              `json:"preview,omitzero"`
	Force            bool              `json:"force,omitzero"`
	Name             string            `json:"name,omitempty"`
	Description      string            `json:"description,omitempty"`
	Config           *TableConfigInput `json:"config,omitempty"`
	OptionOps        []TableOptionOp   `json:"optionOps,omitempty"`
}

type TableConvertTo struct {
	Kind   string            `json:"kind" binding:"required" enums:"text,number,checkbox,date,select,multiSelect,url,file,attachment,relation,identity,message,session,createdAt,updatedAt,createdBy,updatedBy" extensions:"x-closed-parent"`
	Config *TableConfigInput `json:"config,omitempty"`
}

type TableConvertFieldReq struct {
	IfDefinitionETag   string         `json:"ifDefinitionETag" binding:"required" extensions:"x-closed-parent"`
	RequestID          string         `json:"requestID,omitempty"`
	IfTableMatch       string         `json:"ifTableMatch,omitempty"`
	Preview            bool           `json:"preview,omitzero"`
	Force              bool           `json:"force,omitzero"`
	To                 TableConvertTo `json:"to" binding:"required"`
	ReplacementPrimary string         `json:"replacementPrimary,omitempty"`
}

type TableFilterInput struct {
	All      TableFilterAll      `json:"all" extensions:"x-one-of"`
	Logic    TableFilterLogic    `json:"logic" extensions:"x-one-of"`
	Presence TableFilterPresence `json:"presence" extensions:"x-one-of"`
	Operand  TableFilterValue    `json:"operand" extensions:"x-one-of"`
	List     TableFilterList     `json:"list" extensions:"x-one-of"`
	Range    TableFilterRange    `json:"range" extensions:"x-one-of"`
}

type TableFilterAll struct {
	All bool `json:"all" binding:"required" enums:"true" extensions:"x-closed-parent"`
}

type TableFilterLogic struct {
	Op   string             `json:"op" binding:"required" enums:"and,or,not" extensions:"x-closed-parent"`
	Args []TableFilterInput `json:"args" binding:"required"`
}

type TableFilterPresence struct {
	Field string `json:"field" binding:"required" extensions:"x-closed-parent"`
	Op    string `json:"op" binding:"required" enums:"exists,isMissing,isNull,isEmpty,isNotEmpty"`
}

type TableFilterValue struct {
	Field string `json:"field" binding:"required" extensions:"x-closed-parent"`
	Op    string `json:"op" binding:"required" enums:"eq,is,isNot,lt,lte,gt,gte,prefix,contains,text.search"`
	Value any    `json:"value" binding:"required"`
}

type TableFilterList struct {
	Field  string `json:"field" binding:"required" extensions:"x-closed-parent"`
	Op     string `json:"op" binding:"required" enums:"in,hasAny,hasAll"`
	Values []any  `json:"values" binding:"required"`
}

type TableFilterRange struct {
	Field string `json:"field" binding:"required" extensions:"x-closed-parent"`
	Op    string `json:"op" binding:"required" enums:"range"`
	Start any    `json:"start" binding:"required"`
	End   any    `json:"end" binding:"required"`
}

type TableViewInput struct {
	Name           string            `json:"name" binding:"required" extensions:"x-closed-parent"`
	Layout         string            `json:"layout,omitempty" enums:"table,board,timeline,calendar,gantt,plugin"`
	GroupByFieldID string            `json:"groupByFieldID,omitempty"`
	DateFieldID    string            `json:"dateFieldID,omitempty"`
	EndDateFieldID string            `json:"endDateFieldID,omitempty"`
	CoverFieldID   string            `json:"coverFieldID,omitempty"`
	CalendarMode   string            `json:"calendarMode,omitempty" enums:"month,week,day"`
	GanttScale     string            `json:"ganttScale,omitempty" enums:"day,week,month,quarter,year"`
	GanttRowMode   string            `json:"ganttRowMode,omitempty" enums:"all_rows,visible_horizon"`
	PluginPackage  string            `json:"pluginPackage,omitempty"`
	PluginPanelID  string            `json:"pluginPanelID,omitempty"`
	FieldOrder     []string          `json:"fieldOrder,omitempty"`
	Hidden         []string          `json:"hidden,omitempty"`
	Widths         map[string]int    `json:"widths,omitempty"`
	RowHeight      string            `json:"rowHeight,omitempty" enums:"short,medium,tall,extraTall"`
	FrozenFieldID  string            `json:"frozenFieldID,omitempty"`
	Filter         *TableFilterInput `json:"filter,omitempty"`
	Sort           []TableSortResp   `json:"sort,omitempty"`
}

type TableCreateViewReq struct {
	Name           string            `json:"name" binding:"required" extensions:"x-closed-parent"`
	Layout         string            `json:"layout,omitempty" enums:"table,board,timeline,calendar,gantt,plugin"`
	GroupByFieldID string            `json:"groupByFieldID,omitempty"`
	DateFieldID    string            `json:"dateFieldID,omitempty"`
	EndDateFieldID string            `json:"endDateFieldID,omitempty"`
	CoverFieldID   string            `json:"coverFieldID,omitempty"`
	CalendarMode   string            `json:"calendarMode,omitempty" enums:"month,week,day"`
	GanttScale     string            `json:"ganttScale,omitempty" enums:"day,week,month,quarter,year"`
	GanttRowMode   string            `json:"ganttRowMode,omitempty" enums:"all_rows,visible_horizon"`
	PluginPackage  string            `json:"pluginPackage,omitempty"`
	PluginPanelID  string            `json:"pluginPanelID,omitempty"`
	FieldOrder     []string          `json:"fieldOrder,omitempty"`
	Hidden         []string          `json:"hidden,omitempty"`
	Widths         map[string]int    `json:"widths,omitempty"`
	RowHeight      string            `json:"rowHeight,omitempty" enums:"short,medium,tall,extraTall"`
	FrozenFieldID  string            `json:"frozenFieldID,omitempty"`
	Filter         *TableFilterInput `json:"filter,omitempty"`
	Sort           []TableSortResp   `json:"sort,omitempty"`
	RequestID      string            `json:"requestID,omitempty"`
}

type TablePatchViewReq struct {
	IfViewETag     string            `json:"ifViewETag" binding:"required" extensions:"x-closed-parent"`
	RequestID      string            `json:"requestID,omitempty"`
	Name           string            `json:"name,omitempty"`
	Layout         string            `json:"layout,omitempty" enums:"table,board,timeline,calendar,gantt,plugin"`
	GroupByFieldID *string           `json:"groupByFieldID,omitempty" extensions:"x-nullable"`
	DateFieldID    *string           `json:"dateFieldID,omitempty" extensions:"x-nullable"`
	EndDateFieldID *string           `json:"endDateFieldID,omitempty" extensions:"x-nullable"`
	CoverFieldID   *string           `json:"coverFieldID,omitempty" extensions:"x-nullable"`
	CalendarMode   string            `json:"calendarMode,omitempty" enums:"month,week,day"`
	GanttScale     string            `json:"ganttScale,omitempty" enums:"day,week,month,quarter,year"`
	GanttRowMode   string            `json:"ganttRowMode,omitempty" enums:"all_rows,visible_horizon"`
	PluginPackage  string            `json:"pluginPackage,omitempty"`
	PluginPanelID  string            `json:"pluginPanelID,omitempty"`
	FieldOrder     []string          `json:"fieldOrder,omitempty"`
	Hidden         []string          `json:"hidden,omitempty"`
	Widths         map[string]int    `json:"widths,omitempty"`
	RowHeight      string            `json:"rowHeight,omitempty" enums:"short,medium,tall,extraTall"`
	FrozenFieldID  *string           `json:"frozenFieldID,omitempty" extensions:"x-nullable"`
	Filter         *TableFilterInput `json:"filter,omitempty" extensions:"x-nullable"`
	Sort           []TableSortResp   `json:"sort,omitempty"`
}

type TableExpansionInput struct {
	Field      string                  `json:"field" extensions:"x-one-of"`
	Projection TableRelationProjection `json:"projection" extensions:"x-one-of"`
}

type TableRelationProjection struct {
	Field  string              `json:"field" binding:"required" extensions:"x-closed-parent"`
	Fields TableRelationFields `json:"fields" binding:"required"`
}

type TableRelationFields struct {
	All  string   `json:"all" enums:"all" extensions:"x-one-of"`
	List []string `json:"list" extensions:"x-one-of"`
}

type TableJoinInput struct {
	Alias     string         `json:"alias" binding:"required" extensions:"x-closed-parent"`
	ViaField  string         `json:"viaField" binding:"required"`
	Direction string         `json:"direction,omitempty" enums:"forward,backlink"`
	FromTable *TableRefInput `json:"fromTable,omitempty"`
	Type      string         `json:"type,omitempty" enums:"left,inner"`
}

type TableQueryReq struct {
	After       string            `json:"after,omitempty" maxLength:"8192" extensions:"x-closed-parent"`
	Before      string            `json:"before,omitempty" maxLength:"8192"`
	Limit       int               `json:"limit,omitzero" minimum:"1" maximum:"500"`
	Filter      *TableFilterInput `json:"filter,omitempty"`
	Joins       []TableJoinInput  `json:"joins,omitempty"`
	Fields      []string          `json:"fields,omitempty"`
	IncludeMeta bool              `json:"includeMeta,omitzero"`
	// Expand selects a relation by field or by {field,fields}, with a list of target fields or "all".
	Expand        []TableExpansionInput `json:"expand,omitempty"`
	View          string                `json:"view,omitempty"`
	Sort          []TableSortResp       `json:"sort,omitempty"`
	IncludeCount  bool                  `json:"includeCount,omitzero"`
	TitleContains string                `json:"titleContains,omitempty"`
	Keys          string                `json:"keys,omitempty" enums:"id,name"`
	Refs          *bool                 `json:"refs,omitempty"`
	Compact       bool                  `json:"compact,omitzero"`
	PreviewText   bool                  `json:"previewText,omitzero"`
}

type TableDateRangeInput struct {
	StartField     string `json:"startField" binding:"required" extensions:"x-closed-parent"`
	EndField       string `json:"endField,omitempty"`
	From           string `json:"from" binding:"required"`
	To             string `json:"to" binding:"required"`
	IncludeUndated bool   `json:"includeUndated,omitzero"`
}

type TableWindowReq struct {
	View             string               `json:"view,omitempty" extensions:"x-closed-parent"`
	Filter           *TableFilterInput    `json:"filter,omitempty"`
	Sort             []TableSortResp      `json:"sort,omitempty"`
	Joins            []TableJoinInput     `json:"joins,omitempty"`
	Fields           []string             `json:"fields,omitempty"`
	DateRange        *TableDateRangeInput `json:"dateRange,omitempty"`
	Offset           int                  `json:"offset,omitzero" minimum:"0"`
	Limit            int                  `json:"limit,omitzero" minimum:"1" maximum:"500"`
	CellPreviewBytes *int                 `json:"cellPreviewBytes,omitempty" minimum:"0"`
	IncludeCount     bool                 `json:"includeCount,omitzero"`
	IncludeRefs      *bool                `json:"includeRefs,omitempty"`
	IncludeMeta      bool                 `json:"includeMeta,omitzero"`
	Keys             string               `json:"keys,omitempty" enums:"id,name"`
}

type TableExactReq struct {
	Fields      []string `json:"fields,omitempty"`
	IncludeMeta bool     `json:"includeMeta,omitzero"`
	// Expand selects a relation by field or by {field,fields}, with a list of target fields or "all".
	Expand []TableExpansionInput `json:"expand,omitempty"`
	// Rows are ordered row IDs; duplicates retain their positions.
	Rows        []string `json:"rows" binding:"required,min=1,max=100" extensions:"x-closed-parent"`
	CellOnly    bool     `json:"cellOnly,omitzero"`
	Keys        string   `json:"keys,omitempty" enums:"id,name"`
	Refs        *bool    `json:"refs,omitempty"`
	Compact     bool     `json:"compact,omitzero"`
	PreviewText bool     `json:"previewText,omitzero"`
}

type TableCountInput struct {
	Name  string `json:"name" binding:"required" extensions:"x-closed-parent"`
	Op    string `json:"op" binding:"required" enums:"count"`
	Field string `json:"field,omitempty"`
}

type TableFieldMeasureInput struct {
	Name  string `json:"name" binding:"required" extensions:"x-closed-parent"`
	Op    string `json:"op" binding:"required" enums:"sum,min,max,avg,countDistinct,countEmpty,countNonEmpty,percentEmpty,percentNonEmpty"`
	Field string `json:"field" binding:"required"`
}

type TableMeasureInput struct {
	Count TableCountInput        `json:"count" extensions:"x-one-of"`
	Field TableFieldMeasureInput `json:"field" extensions:"x-one-of"`
}

type TableStatsGroupSpec struct {
	Field     string `json:"field" binding:"required" extensions:"x-closed-parent"`
	DateTrunc string `json:"dateTrunc,omitempty" enums:"day,week,month,quarter,year"`
	Timezone  string `json:"timezone,omitempty"`
}

type TableStatsGroupInput struct {
	Field string              `json:"field" extensions:"x-one-of"`
	Spec  TableStatsGroupSpec `json:"spec" extensions:"x-one-of"`
}

type TableStatsOrderInput struct {
	Field  string `json:"field" binding:"required" extensions:"x-closed-parent"`
	Source string `json:"source,omitempty" enums:"group,aggregation"`
	Desc   bool   `json:"desc,omitzero"`
}

type TableHavingLogic struct {
	Op   string             `json:"op" binding:"required" enums:"and,or,not" extensions:"x-closed-parent"`
	Args []TableHavingInput `json:"args" binding:"required"`
}

type TableHavingCompare struct {
	Field string `json:"field" binding:"required" extensions:"x-closed-parent"`
	Op    string `json:"op" binding:"required" enums:"eq,ne,gt,gte,lt,lte"`
	Value any    `json:"value" binding:"required"`
}

type TableHavingInput struct {
	Logic   TableHavingLogic   `json:"logic" extensions:"x-one-of"`
	Compare TableHavingCompare `json:"compare" extensions:"x-one-of"`
}

type TableStatsReq struct {
	After     string                 `json:"after,omitempty" maxLength:"8192" extensions:"x-closed-parent"`
	Before    string                 `json:"before,omitempty" maxLength:"8192"`
	Limit     int                    `json:"limit,omitzero" minimum:"1" maximum:"500"`
	Offset    *int                   `json:"offset,omitempty" minimum:"0"`
	Filter    *TableFilterInput      `json:"filter,omitempty"`
	Joins     []TableJoinInput       `json:"joins,omitempty"`
	Aggregate []TableMeasureInput    `json:"aggregate" binding:"required,min=1,max=16"`
	GroupBy   []TableStatsGroupInput `json:"groupBy,omitempty"`
	Having    *TableHavingInput      `json:"having,omitempty"`
	OrderBy   []TableStatsOrderInput `json:"orderBy,omitempty"`
}

type TableReturning struct {
	Fields []string `json:"fields" binding:"required" extensions:"x-closed-parent"`
}

type TableInsertReq struct {
	IfDefinitionETag string              `json:"ifDefinitionETag,omitempty"`
	CreateOptions    bool                `json:"createOptions,omitzero"`
	Returning        *TableReturning     `json:"returning,omitempty"`
	Rows             []map[string]any    `json:"rows" binding:"required,min=1,max=1000" extensions:"x-closed-parent"`
	Match            []string            `json:"match,omitempty"`
	MatchMode        string              `json:"matchMode,omitempty" enums:"upsert,update_only"`
	Position         *TablePositionInput `json:"position,omitempty"`
	RequestID        string              `json:"requestID,omitempty"`
}

type TableCellUpdate struct {
	Set           map[string]any `json:"set,omitempty"`
	Unset         []string       `json:"unset,omitempty"`
	Expect        map[string]any `json:"expect,omitempty"`
	ExpectMissing []string       `json:"expectMissing,omitempty"`
	Row           string         `json:"row" binding:"required" extensions:"x-closed-parent"`
}

type TableUpdateReq struct {
	IfDefinitionETag string            `json:"ifDefinitionETag,omitempty"`
	CreateOptions    bool              `json:"createOptions,omitzero"`
	Returning        *TableReturning   `json:"returning,omitempty"`
	Updates          []TableCellUpdate `json:"updates" binding:"required,min=1,max=1000" extensions:"x-closed-parent"`
	RequestID        string            `json:"requestID,omitempty"`
}

type TableDeleteGuard struct {
	Row  string `json:"row" binding:"required" extensions:"x-closed-parent"`
	ETag string `json:"etag" binding:"required"`
}

type TableExactDeleteReq struct {
	Rows      []TableDeleteGuard `json:"rows" binding:"required,min=1,max=100" extensions:"x-closed-parent"`
	RequestID string             `json:"requestID,omitempty"`
}

type TableFilterDeleteReq struct {
	Filter        TableFilterInput `json:"filter" binding:"required" extensions:"x-closed-parent"`
	MaxRows       int              `json:"maxRows" binding:"required" minimum:"1" maximum:"500"`
	ExpectedCount int              `json:"expectedCount,omitzero"`
	RequestID     string           `json:"requestID,omitempty"`
}

type TableBatchRef struct {
	Ref string `json:"batchRef" binding:"required" extensions:"x-closed-parent"`
}

type TableApplyRow struct {
	Locator string        `json:"locator" extensions:"x-one-of"`
	Ref     TableBatchRef `json:"ref" extensions:"x-one-of"`
}

type TableApplyCellUpdate struct {
	Set           map[string]any `json:"set,omitempty"`
	Unset         []string       `json:"unset,omitempty"`
	Expect        map[string]any `json:"expect,omitempty"`
	ExpectMissing []string       `json:"expectMissing,omitempty"`
	Row           TableApplyRow  `json:"row" binding:"required" extensions:"x-closed-parent"`
}

type TableOptionalRef struct {
	Ref string `json:"ref" extensions:"x-one-of,x-nullable"`
}

type TableApplyInsert struct {
	Table            TableRefInput       `json:"table" binding:"required" extensions:"x-closed-parent"`
	IfDefinitionETag string              `json:"ifDefinitionETag,omitempty"`
	CreateOptions    bool                `json:"createOptions,omitzero"`
	Returning        *TableReturning     `json:"returning,omitempty"`
	Rows             []map[string]any    `json:"rows" binding:"required,min=1,max=1000"`
	Match            []string            `json:"match,omitempty"`
	MatchMode        string              `json:"matchMode,omitempty" enums:"upsert,update_only"`
	Position         *TablePositionInput `json:"position,omitempty"`
	Kind             string              `json:"kind" binding:"required" enums:"table_insert"`
	Refs             []TableOptionalRef  `json:"refs,omitempty"`
}

type TableApplyUpdate struct {
	Table            TableRefInput          `json:"table" binding:"required" extensions:"x-closed-parent"`
	IfDefinitionETag string                 `json:"ifDefinitionETag,omitempty"`
	CreateOptions    bool                   `json:"createOptions,omitzero"`
	Returning        *TableReturning        `json:"returning,omitempty"`
	Kind             string                 `json:"kind" binding:"required" enums:"table_update"`
	Updates          []TableApplyCellUpdate `json:"updates" binding:"required,min=1,max=1000"`
}

type TableApplyExactDelete struct {
	Table TableRefInput           `json:"table" binding:"required" extensions:"x-closed-parent"`
	Kind  string                  `json:"kind" binding:"required" enums:"table_delete"`
	Rows  []TableApplyDeleteGuard `json:"rows" binding:"required,min=1,max=100"`
}

type TableLockedRowGuard struct {
	Row  TableBatchRef `json:"row" binding:"required" extensions:"x-closed-parent"`
	ETag string        `json:"etag,omitempty"`
}

type TableApplyDeleteGuard struct {
	Existing TableDeleteGuard    `json:"existing" extensions:"x-one-of"`
	Locked   TableLockedRowGuard `json:"locked" extensions:"x-one-of"`
}

type TableApplyFilterDelete struct {
	Table         TableRefInput    `json:"table" binding:"required" extensions:"x-closed-parent"`
	Filter        TableFilterInput `json:"filter" binding:"required"`
	MaxRows       int              `json:"maxRows" binding:"required" minimum:"1" maximum:"500"`
	ExpectedCount int              `json:"expectedCount,omitzero"`
	Kind          string           `json:"kind" binding:"required" enums:"table_delete"`
}

type TableApplyCheck struct {
	Table            TableRefInput `json:"table" binding:"required" extensions:"x-closed-parent"`
	Kind             string        `json:"kind" binding:"required" enums:"check"`
	IfDefinitionETag string        `json:"ifDefinitionETag,omitempty"`
}

type TableApplyCheckRow struct {
	Existing TableCheckExistingRow `json:"existing" extensions:"x-one-of"`
	Locked   TableCheckLockedRow   `json:"locked" extensions:"x-one-of"`
}

type TableCheckExistingRow struct {
	Row   string        `json:"row" binding:"required" extensions:"x-closed-parent"`
	ETag  string        `json:"etag" binding:"required"`
	Table TableRefInput `json:"table" binding:"required"`
	Kind  string        `json:"kind" binding:"required" enums:"checkRow"`
}

type TableCheckLockedRow struct {
	Row   TableBatchRef `json:"row" binding:"required" extensions:"x-closed-parent"`
	ETag  string        `json:"etag,omitempty"`
	Table TableRefInput `json:"table" binding:"required"`
	Kind  string        `json:"kind" binding:"required" enums:"checkRow"`
}

type TableApplyPatch struct {
	Kind  string             `json:"kind" binding:"required" enums:"patch" extensions:"x-closed-parent"`
	Patch string             `json:"patch" binding:"required"`
	Ref   *TableBindingInput `json:"ref,omitempty"`
}

type TableApplyItem struct {
	Insert       TableApplyInsert       `json:"insert" extensions:"x-one-of"`
	Update       TableApplyUpdate       `json:"update" extensions:"x-one-of"`
	ExactDelete  TableApplyExactDelete  `json:"exactDelete" extensions:"x-one-of"`
	FilterDelete TableApplyFilterDelete `json:"filterDelete" extensions:"x-one-of"`
	Check        TableApplyCheck        `json:"check" extensions:"x-one-of"`
	CheckRow     TableApplyCheckRow     `json:"checkRow" extensions:"x-one-of"`
	Patch        TableApplyPatch        `json:"patch" extensions:"x-one-of"`
}

type WorkspaceApplyReq struct {
	Items     []TableApplyItem `json:"items" binding:"required,min=1,max=100" extensions:"x-closed-parent"`
	RequestID string           `json:"requestID,omitempty"`
}
