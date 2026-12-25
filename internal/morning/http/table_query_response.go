package http

import (
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

type WorkspaceRowMetaResp struct {
	// CreatedAt is host-recorded creation time.
	CreatedAt time.Time `json:"createdAt" binding:"required"`
	// UpdatedAt is the latest value-write time.
	UpdatedAt time.Time `json:"updatedAt" binding:"required"`
	// CreatedBy is the original principal.
	CreatedBy string `json:"createdBy" binding:"required"`
	// UpdatedBy is the latest principal.
	UpdatedBy string `json:"updatedBy" binding:"required"`
}

func workspaceRowMetaResponse(value model.WorkspaceRowMeta) WorkspaceRowMetaResp {
	return WorkspaceRowMetaResp{
		CreatedAt: value.CreatedAt,
		UpdatedAt: value.UpdatedAt,
		CreatedBy: value.CreatedBy,
		UpdatedBy: value.UpdatedBy,
	}
}

type TableRowValueResp struct {
	RowID           string                `json:"rowID" binding:"required"`
	ETag            string                `json:"etag" binding:"required"`
	Values          map[string]any        `json:"values" binding:"required"`
	Meta            *WorkspaceRowMetaResp `json:"meta,omitempty"`
	Expanded        map[string]any        `json:"expanded,omitempty"`
	TruncatedFields []string              `json:"truncatedFields,omitzero"`
}

func tableRowValueResponse(value model.TableRowValue) TableRowValueResp {
	return TableRowValueResp{
		RowID:           string(value.RowID),
		ETag:            value.ETag,
		Values:          tableCells(value.Values),
		Meta:            tablePointer(value.Meta, workspaceRowMetaResponse),
		Expanded:        tableCells(value.Expanded),
		TruncatedFields: value.TruncatedFields,
	}
}

type ExactItemResp struct {
	Row   *TableRowValueResp  `json:"row,omitzero" extensions:"x-exclusive,x-closed-parent"`
	Error *WorkspaceErrorResp `json:"error,omitzero" extensions:"x-exclusive"`
}

func exactItemResponse(value model.ExactItem) ExactItemResp {
	return ExactItemResp{
		Row:   tablePointer(value.Row, tableRowValueResponse),
		Error: tablePointer(value.Error, workspaceoutWorkspaceError),
	}
}

type ExactResultResp struct {
	Kind           string                 `json:"kind" binding:"required" enums:"exact"`
	TableID        string                 `json:"tableID" binding:"required"`
	DefinitionETag string                 `json:"definitionETag" binding:"required"`
	Fields         []TableFieldHeaderResp `json:"fields" binding:"required"`
	Items          []ExactItemResp        `json:"items" binding:"required"`
	Refs           *WorkspaceRefsResp     `json:"refs,omitempty"`
}

func exactResultResponse(value model.ExactResult) ExactResultResp {
	return ExactResultResp{
		Kind:           value.Kind,
		TableID:        string(value.TableID),
		DefinitionETag: value.DefinitionETag,
		Fields:         tableList(value.Fields, tableFieldHeaderResponse),
		Items:          tableList(value.Items, exactItemResponse),
		Refs:           workspaceRefsResponse(value.Refs),
	}
}

type RowsPageResp struct {
	Kind           string                 `json:"kind" binding:"required" enums:"rows"`
	TableID        string                 `json:"tableID" binding:"required"`
	DefinitionETag string                 `json:"definitionETag" binding:"required"`
	OptionsRev     int64                  `json:"optionsRev"`
	ViewID         string                 `json:"viewID,omitempty"`
	ViewETag       string                 `json:"viewETag,omitempty"`
	QueryRev       string                 `json:"queryRev,omitempty"`
	Fields         []TableFieldHeaderResp `json:"fields" binding:"required"`
	Items          []TableRowValueResp    `json:"items" binding:"required"`
	Refs           *WorkspaceRefsResp     `json:"refs,omitempty"`
	Pagination     PaginationResp         `json:"pagination" binding:"required"`
	Total          *int64                 `json:"total,omitzero"`
}

func rowsPageResponse(value model.RowsPage) RowsPageResp {
	return RowsPageResp{
		Kind:           value.Kind,
		TableID:        string(value.TableID),
		DefinitionETag: value.DefinitionETag,
		OptionsRev:     value.OptionsRev,
		ViewID:         string(value.ViewID),
		ViewETag:       value.ViewETag,
		QueryRev:       value.QueryRev,
		Fields:         tableList(value.Fields, tableFieldHeaderResponse),
		Items:          tableList(value.Items, tableRowValueResponse),
		Refs:           workspaceRefsResponse(value.Refs),
		Pagination:     paginationResp(value.Pagination),
		Total:          value.Total,
	}
}

type RowsWindowResp struct {
	TableID        string                 `json:"tableID" binding:"required"`
	ViewID         string                 `json:"viewID,omitempty"`
	ViewETag       string                 `json:"viewETag,omitempty"`
	QueryRev       string                 `json:"queryRev,omitempty"`
	DefinitionETag string                 `json:"definitionETag" binding:"required"`
	OptionsRev     int64                  `json:"optionsRev"`
	Fields         []TableFieldHeaderResp `json:"fields" binding:"required"`
	Items          []TableRowValueResp    `json:"items" binding:"required"`
	Refs           *WorkspaceRefsResp     `json:"refs,omitempty"`
	RefsOmitted    bool                   `json:"refsOmitted,omitempty"`
	Total          *int64                 `json:"total,omitzero"`
	Offset         int                    `json:"offset"`
	NextOffset     *int                   `json:"nextOffset,omitzero"`
	HasMore        bool                   `json:"hasMore"`
}

func rowsWindowResponse(value model.RowsWindow) RowsWindowResp {
	return RowsWindowResp{
		TableID:        string(value.TableID),
		ViewID:         string(value.ViewID),
		ViewETag:       value.ViewETag,
		QueryRev:       value.QueryRev,
		DefinitionETag: value.DefinitionETag,
		OptionsRev:     value.OptionsRev,
		Fields:         tableList(value.Fields, tableFieldHeaderResponse),
		Items:          tableList(value.Items, tableRowValueResponse),
		Refs:           workspaceRefsResponse(value.Refs),
		RefsOmitted:    value.RefsOmitted,
		Total:          value.Total,
		Offset:         value.Offset,
		NextOffset:     value.NextOffset,
		HasMore:        value.HasMore,
	}
}

type StatsPageResp struct {
	Kind       string           `json:"kind" binding:"required" enums:"aggregate"`
	Items      []map[string]any `json:"items" binding:"required"`
	Pagination PaginationResp   `json:"pagination" binding:"required"`
}

func statsPageResponse(value model.StatsPage) StatsPageResp {
	return StatsPageResp{
		Kind:       value.Kind,
		Items:      value.Items,
		Pagination: paginationResp(value.Pagination),
	}
}
