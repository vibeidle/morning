package http

import (
	"encoding/json/jsontext"

	"github.com/vibeidle/morning/internal/morning/model"
)

type ImpactCountsResp struct {
	Rows          int `json:"rows" binding:"required"`
	Missing       int `json:"missing" binding:"required"`
	Null          int `json:"null" binding:"required"`
	Stored        int `json:"stored" binding:"required"`
	NonEmpty      int `json:"nonEmpty" binding:"required"`
	Convertible   int `json:"convertible" binding:"required"`
	Unconvertible int `json:"unconvertible" binding:"required"`
	ClearCount    int `json:"clearCount" binding:"required"`
	TakeoverCount int `json:"takeoverCount" binding:"required"`
	AffectedRows  int `json:"affectedRows" binding:"required"`
}

func impactCountsResponse(value model.ImpactCounts) ImpactCountsResp {
	return ImpactCountsResp{
		Rows:          value.Rows,
		Missing:       value.Missing,
		Null:          value.Null,
		Stored:        value.Stored,
		NonEmpty:      value.NonEmpty,
		Convertible:   value.Convertible,
		Unconvertible: value.Unconvertible,
		ClearCount:    value.ClearCount,
		TakeoverCount: value.TakeoverCount,
		AffectedRows:  value.AffectedRows,
	}
}

type ImpactSampleResp struct {
	RowID         string         `json:"rowID" binding:"required"`
	Before        jsontext.Value `json:"before,omitzero" swaggertype:"object" extensions:"x-json-value"`
	BeforeMissing bool           `json:"beforeMissing,omitzero"`
	After         jsontext.Value `json:"after,omitzero" swaggertype:"object" extensions:"x-json-value"`
	AfterMissing  bool           `json:"afterMissing,omitzero"`
	Reason        string         `json:"reason,omitempty"`
	Truncated     bool           `json:"truncated,omitzero"`
}

func impactSampleResponse(value model.ImpactSample) ImpactSampleResp {
	return ImpactSampleResp{
		RowID:         string(value.RowID),
		Before:        value.Before,
		BeforeMissing: value.BeforeMissing,
		After:         value.After,
		AfterMissing:  value.AfterMissing,
		Reason:        value.Reason,
		Truncated:     value.Truncated,
	}
}

type ViewEffectResp struct {
	ID      string `json:"id" binding:"required"`
	Name    string `json:"name" binding:"required"`
	Part    string `json:"part" binding:"required"`
	FieldID string `json:"fieldID,omitempty"`
	Effect  string `json:"effect" binding:"required"`
}

func viewEffectResponse(value model.ViewEffect) ViewEffectResp {
	return ViewEffectResp{
		ID:      string(value.ID),
		Name:    value.Name,
		Part:    value.Part,
		FieldID: string(value.FieldID),
		Effect:  value.Effect,
	}
}

type IndexEffectResp struct {
	Name   string `json:"name" binding:"required"`
	Effect string `json:"effect" binding:"required"`
}

func indexEffectResponse(value model.IndexEffect) IndexEffectResp {
	return IndexEffectResp{
		Name:   value.Name,
		Effect: value.Effect,
	}
}

type FullTextEffectResp struct {
	FieldID string `json:"fieldID" binding:"required"`
	Effect  string `json:"effect" binding:"required"`
}

func fullTextEffectResponse(value model.FullTextEffect) FullTextEffectResp {
	return FullTextEffectResp{
		FieldID: string(value.FieldID),
		Effect:  value.Effect,
	}
}

type RecordPageEffectResp struct {
	Part      string `json:"part" binding:"required"`
	SectionID string `json:"sectionID,omitempty"`
	FieldID   string `json:"fieldID" binding:"required"`
	Effect    string `json:"effect" binding:"required"`
}

func recordPageEffectResponse(value model.RecordPageEffect) RecordPageEffectResp {
	return RecordPageEffectResp{
		Part:      value.Part,
		SectionID: value.SectionID,
		FieldID:   string(value.FieldID),
		Effect:    value.Effect,
	}
}

type TableDependentResp struct {
	TableID string `json:"tableID" binding:"required"`
	FieldID string `json:"fieldID" binding:"required"`
	Reason  string `json:"reason" binding:"required"`
}

func tableDependentResponse(value model.TableDependent) TableDependentResp {
	return TableDependentResp{
		TableID: string(value.TableID),
		FieldID: string(value.FieldID),
		Reason:  value.Reason,
	}
}

type ImpactActionResp struct {
	OpIndex *int             `json:"opIndex,omitempty"`
	Action  string           `json:"action" binding:"required"`
	FieldID string           `json:"fieldID,omitempty"`
	Counts  ImpactCountsResp `json:"counts" binding:"required"`
}

func impactActionResponse(value model.ImpactAction) ImpactActionResp {
	return ImpactActionResp{
		OpIndex: value.OpIndex,
		Action:  value.Action,
		FieldID: string(value.FieldID),
		Counts:  impactCountsResponse(value.Counts),
	}
}

type TableImpactResp struct {
	OpIndex        *int                   `json:"opIndex,omitempty"`
	Action         string                 `json:"action" binding:"required"`
	FieldID        string                 `json:"fieldID,omitempty"`
	Counts         ImpactCountsResp       `json:"counts" binding:"required"`
	Samples        []ImpactSampleResp     `json:"samples" binding:"required"`
	Kind           string                 `json:"kind" binding:"required" enums:"preview"`
	TableID        string                 `json:"tableID" binding:"required"`
	Path           string                 `json:"path" binding:"required"`
	DefinitionETag string                 `json:"definitionETag" binding:"required"`
	TableETag      string                 `json:"tableETag" binding:"required"`
	Views          []ViewEffectResp       `json:"views" binding:"required"`
	Indexes        []IndexEffectResp      `json:"indexes" binding:"required"`
	FullText       []FullTextEffectResp   `json:"fullText" binding:"required"`
	RecordPage     []RecordPageEffectResp `json:"recordPage,omitempty"`
	Dependents     []TableDependentResp   `json:"dependents" binding:"required"`
	NewOptions     []string               `json:"newOptions" binding:"required"`
	Blockers       []WorkspaceErrorResp   `json:"blockers" binding:"required"`
	RequiresClear  bool                   `json:"requiresClear" binding:"required"`
	Actions        []ImpactActionResp     `json:"actions,omitempty"`
}

func tableImpactResponse(value model.TableImpact) TableImpactResp {
	return TableImpactResp{
		OpIndex:        value.OpIndex,
		Action:         value.Action,
		FieldID:        string(value.FieldID),
		Counts:         impactCountsResponse(value.Counts),
		Samples:        tableList(value.Samples, impactSampleResponse),
		Kind:           value.Kind,
		TableID:        string(value.TableID),
		Path:           value.Path,
		DefinitionETag: value.DefinitionETag,
		TableETag:      value.TableETag,
		Views:          tableList(value.Views, viewEffectResponse),
		Indexes:        tableList(value.Indexes, indexEffectResponse),
		FullText:       tableList(value.FullText, fullTextEffectResponse),
		RecordPage:     tableList(value.RecordPage, recordPageEffectResponse),
		Dependents:     tableList(value.Dependents, tableDependentResponse),
		NewOptions:     value.NewOptions,
		Blockers:       tableList(value.Blockers, workspaceoutWorkspaceError),
		RequiresClear:  value.RequiresClear,
		Actions:        tableList(value.Actions, impactActionResponse),
	}
}

type WorkspaceCreatedOptionResp struct {
	FieldID string `json:"fieldID" binding:"required"`
	ID      string `json:"id" binding:"required"`
	Name    string `json:"name" binding:"required"`
	Color   string `json:"color" binding:"required"`
}

func workspaceCreatedOptionResponse(value model.WorkspaceCreatedOption) WorkspaceCreatedOptionResp {
	return WorkspaceCreatedOptionResp{
		FieldID: string(value.FieldID),
		ID:      string(value.ID),
		Name:    value.Name,
		Color:   value.Color,
	}
}

type WorkspaceErrorResp struct {
	// Code identifies the failure without parsing prose.
	Code string `json:"code" binding:"required"`
	// Message describes the required correction.
	Message string `json:"message" binding:"required"`
	// PatchLine is the one-based input line, zero outside patches.
	PatchLine int `json:"patchLine,omitzero"`
	// Column is the one-based Unicode column.
	Column int `json:"column,omitzero"`
	// ChunkIndex identifies the failing chunk within its section.
	ChunkIndex *int `json:"chunkIndex,omitempty"`
	// OperationIndex identifies a table operation.
	OperationIndex *int `json:"operationIndex,omitempty"`
	// FieldPath is a JSON pointer within the input or values.
	FieldPath string `json:"fieldPath,omitempty"`
	Expected  string `json:"expected,omitempty"`
	// CurrentETag allows callers to refresh after conflicts.
	CurrentETag string `json:"currentETag,omitempty"`
	// Candidates locates at most three permitted current-document snippets.
	Candidates     []WorkspacePatchCandidateResp `json:"candidates,omitempty"`
	RowID          string                        `json:"rowID,omitempty"`
	TableID        string                        `json:"tableID,omitempty"`
	Hint           string                        `json:"hint,omitempty"`
	FieldID        string                        `json:"fieldID,omitempty"`
	DefinitionETag string                        `json:"definitionETag,omitempty"`
	Current        jsontext.Value                `json:"current,omitzero" swaggertype:"object"`
	CurrentMissing []string                      `json:"currentMissing,omitempty"`
	AllowedOps     []string                      `json:"allowedOps,omitempty"`
	ValidOptions   []string                      `json:"validOptions,omitzero"`
	OptionsPage    *TableOptionsPageResp         `json:"optionsPage,omitempty"`
	Impact         *TableImpactResp              `json:"impact,omitempty"`
	Layer          string                        `json:"layer,omitempty"`
	Unit           string                        `json:"unit,omitempty"`
	Actual         *int                          `json:"actual,omitempty"`
	Limit          *int                          `json:"limit,omitempty"`

	SubtreeReference *WorkspaceSubtreeReferenceResp `json:"subtreeReference,omitempty"`
}

func workspaceoutWorkspaceError(value model.WorkspaceError) WorkspaceErrorResp {
	return WorkspaceErrorResp{
		Code:           value.Code,
		Message:        value.Message,
		PatchLine:      value.PatchLine,
		Column:         value.Column,
		ChunkIndex:     value.ChunkIndex,
		OperationIndex: value.OperationIndex,
		FieldPath:      value.FieldPath,
		Expected:       value.Expected,
		CurrentETag:    value.CurrentETag,
		Candidates:     tableList(value.Candidates, workspaceoutWorkspacePatchCandidate),
		RowID:          string(value.RowID),
		TableID:        string(value.TableID),
		Hint:           value.Hint,
		FieldID:        string(value.FieldID),
		DefinitionETag: value.DefinitionETag,
		Current:        value.Current,
		CurrentMissing: tableStrings(value.CurrentMissing),
		AllowedOps:     value.AllowedOps,
		ValidOptions:   value.ValidOptions,
		OptionsPage:    tablePointer(value.OptionsPage, tableOptionsPageResponse),
		Impact:         tablePointer(value.Impact, tableImpactResponse),
		Layer:          value.Layer,
		Unit:           value.Unit,
		Actual:         value.Actual,
		Limit:          value.Limit,

		SubtreeReference: tablePointer(value.SubtreeReference, subtreeReferenceResponse),
	}
}

type WorkspacePatchCandidateResp struct {
	// Line is the one-based current document line.
	Line int `json:"line" binding:"required"`
	// Kind is ambiguous_anchor or ambiguous_context.
	Kind string `json:"kind" binding:"required"`
	// Snippet contains at most 20 lines and 2 KiB of UTF-8.
	Snippet string `json:"snippet" binding:"required"`
}

func workspaceoutWorkspacePatchCandidate(value model.WorkspacePatchCandidate) WorkspacePatchCandidateResp {
	return WorkspacePatchCandidateResp{
		Line:    value.Line,
		Kind:    value.Kind,
		Snippet: value.Snippet,
	}
}

type WorkspaceChangedRangeResp struct {
	// OldStart is the first old line, one-based.
	OldStart int `json:"oldStart" binding:"required"`
	// OldCount counts consumed old lines.
	OldCount int `json:"oldCount" binding:"required"`
	// NewStart is the first resulting line, one-based.
	NewStart int `json:"newStart" binding:"required"`
	// NewCount counts resulting lines.
	NewCount int `json:"newCount" binding:"required"`
}

func workspaceoutWorkspaceChangedRange(value model.WorkspaceChangedRange) WorkspaceChangedRangeResp {
	return WorkspaceChangedRangeResp{
		OldStart: value.OldStart,
		OldCount: value.OldCount,
		NewStart: value.NewStart,
		NewCount: value.NewCount,
	}
}

type WorkspaceLinkResp struct {
	// Input is the href seen at this boundary.
	Input string `json:"input" binding:"required"`
	// Reference is the stable canonical URI, absent for unresolved paths.
	Reference string `json:"reference,omitempty"`
	// Path is the current target path, absent when broken.
	Path string `json:"path,omitempty"`
	// State is resolved, unresolved or broken.
	State string `json:"state" binding:"required"`
}

func workspaceoutWorkspaceLink(value model.WorkspaceLink) WorkspaceLinkResp {
	return WorkspaceLinkResp{
		Input:     value.Input,
		Reference: value.Reference,
		Path:      value.Path,
		State:     value.State,
	}
}

type WorkspaceWriteItemResp struct {
	// ItemIndex identifies the outer item in a workspace batch.
	ItemIndex *int `json:"itemIndex,omitempty"`
	// SectionIndex identifies a patch section.
	SectionIndex *int `json:"sectionIndex,omitempty"`
	// OperationIndex identifies the row or definition operation within its request or batch item.
	OperationIndex *int `json:"operationIndex,omitempty"`
	// Path is the admission path.
	Path string `json:"path,omitempty"`
	// NodeID is the stable affected node.
	NodeID string `json:"nodeID,omitempty"`
	// RowID is the stable affected row when applicable.
	RowID           string                       `json:"rowID,omitempty"`
	FieldID         string                       `json:"fieldID,omitempty"`
	OptionIDs       []string                     `json:"optionIDs,omitempty"`
	ViewID          string                       `json:"viewID,omitempty"`
	DefaultViewID   string                       `json:"defaultViewID,omitempty"`
	DefaultViewETag string                       `json:"defaultViewETag,omitempty"`
	DefinitionETag  string                       `json:"definitionETag,omitempty"`
	ViewETag        string                       `json:"viewETag,omitempty"`
	Count           *int                         `json:"count,omitempty"`
	RowIDs          []string                     `json:"rowIDs,omitempty"`
	Old             jsontext.Value               `json:"old,omitzero" swaggertype:"object"`
	OldMissing      []string                     `json:"oldMissing,omitempty"`
	CreatedOptions  []WorkspaceCreatedOptionResp `json:"createdOptions,omitempty"`
	// Action identifies the requested operation.
	Action string `json:"action" binding:"required"`
	// Status is applied, unchanged, failed, rolled_back, or not_executed.
	Status string `json:"status" binding:"required"`
	// ETag is the guard at commit, not a statement about current state.
	ETag string `json:"etag,omitempty"`
	// MatchLevel identifies contextual matching used.
	MatchLevel string `json:"matchLevel,omitempty"`
	// Added counts inserted lines.
	Added int `json:"added,omitzero"`
	// Deleted counts deleted lines.
	Deleted int `json:"deleted,omitzero"`
	// Ranges locates changed lines.
	Ranges []WorkspaceChangedRangeResp `json:"ranges,omitempty"`
	// NormalizedLinks reports canonicalized links and unresolved paths.
	NormalizedLinks []WorkspaceLinkResp `json:"normalizedLinks,omitempty"`
	// Values contains returning fields; updates also include the touched fields that have values after the edit.
	Values jsontext.Value `json:"values,omitzero" swaggertype:"object"`
	// Error locates the first failure in this atomic unit.
	Error *WorkspaceErrorResp `json:"error,omitempty"`
}

func workspaceoutWorkspaceWriteItem(value model.WorkspaceWriteItem) WorkspaceWriteItemResp {
	return WorkspaceWriteItemResp{
		ItemIndex:       value.ItemIndex,
		SectionIndex:    value.SectionIndex,
		OperationIndex:  value.OperationIndex,
		Path:            value.Path,
		NodeID:          string(value.NodeID),
		RowID:           string(value.RowID),
		FieldID:         string(value.FieldID),
		OptionIDs:       tableStrings(value.OptionIDs),
		ViewID:          string(value.ViewID),
		DefaultViewID:   string(value.DefaultViewID),
		DefaultViewETag: value.DefaultViewETag,
		DefinitionETag:  value.DefinitionETag,
		ViewETag:        value.ViewETag,
		Count:           value.Count,
		RowIDs:          tableStrings(value.RowIDs),
		Old:             value.Old,
		OldMissing:      tableStrings(value.OldMissing),
		CreatedOptions:  tableList(value.CreatedOptions, workspaceCreatedOptionResponse),
		Action:          value.Action,
		Status:          value.Status,
		ETag:            value.ETag,
		MatchLevel:      value.MatchLevel,
		Added:           value.Added,
		Deleted:         value.Deleted,
		Ranges:          tableList(value.Ranges, workspaceoutWorkspaceChangedRange),
		NormalizedLinks: tableList(value.NormalizedLinks, workspaceoutWorkspaceLink),
		Values:          value.Values,
		Error:           tablePointer(value.Error, workspaceoutWorkspaceError),
	}
}

type WorkspaceWriteSummaryResp struct {
	Operation   string   `json:"operation,omitempty"`
	Total       int      `json:"total"`
	Applied     int      `json:"applied"`
	Unchanged   int      `json:"unchanged"`
	Failed      int      `json:"failed"`
	FirstRowIDs []string `json:"firstRowIDs,omitempty"`
}

func workspaceoutWorkspaceWriteSummary(value model.WorkspaceWriteSummary) WorkspaceWriteSummaryResp {
	return WorkspaceWriteSummaryResp{
		Operation:   value.Operation,
		Total:       value.Total,
		Applied:     value.Applied,
		Unchanged:   value.Unchanged,
		Failed:      value.Failed,
		FirstRowIDs: tableStrings(value.FirstRowIDs),
	}
}

type WorkspaceWriteResp struct {
	// RequestID identifies the receipt lookup and replay key.
	RequestID string `json:"requestID" binding:"required"`
	// Status is committed, partial, failed, in_progress, or outcome_unknown.
	Status string `json:"status" binding:"required" enums:"committed,failed,partial,in_progress,outcome_unknown"`
	// Atomicity is file, patch, or batch.
	Atomicity string `json:"atomicity" binding:"required"`
	// Committed is omitted for partial or unknown outcomes.
	Committed *bool `json:"committed,omitempty"`
	// Items preserves every ordered atomic unit status.
	Items []WorkspaceWriteItemResp `json:"items" binding:"required"`
	// Error describes request-level failure.
	Error *WorkspaceErrorResp `json:"error,omitempty"`
	// Summary records bounded counts and first row IDs when persisted receipt lookup summarizes a large batch.
	Summary *WorkspaceWriteSummaryResp `json:"summary,omitempty"`
	// CurrentResourceMissing reports a deleted committed target without rewriting its original guard.
	CurrentResourceMissing bool `json:"currentResourceMissing,omitzero"`
}

func workspaceoutWorkspaceWriteResult(value model.WorkspaceWriteResult) WorkspaceWriteResp {
	return WorkspaceWriteResp{
		RequestID:              value.RequestID,
		Status:                 value.Status,
		Atomicity:              value.Atomicity,
		Committed:              value.Committed,
		Items:                  tableList(value.Items, workspaceoutWorkspaceWriteItem),
		Error:                  tablePointer(value.Error, workspaceoutWorkspaceError),
		Summary:                tablePointer(value.Summary, workspaceoutWorkspaceWriteSummary),
		CurrentResourceMissing: value.CurrentResourceMissing,
	}
}
