package model

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const (
	MaxWorkspaceReceiptBytes        = 64 << 10
	MaxWorkspaceReceiptSummaryBytes = 4 << 10
)

// WorkspaceReceipt persists each request's bounded idempotency summary in the business transaction.
type WorkspaceReceipt struct {
	// Principal is the real non-secret audit subject.
	Principal string `json:"principal" gorm:"column:principal;type:text;primaryKey;not null"`
	// RequestID is a canonical UUIDv7 shared by all atomic units.
	RequestID string `json:"requestID" gorm:"column:request_id;type:text;primaryKey;not null"`
	// Operation distinguishes requests with the same identifier.
	Operation string `json:"operation" gorm:"column:operation;type:text;not null"`
	// Digest covers canonical semantic parameters.
	Digest string `json:"digest" gorm:"column:digest;type:text;not null"`
	// ExpiresAt is request UUID time plus seven days.
	ExpiresAt time.Time `json:"expiresAt" gorm:"column:expires_at;type:time;not null;index:idx_workspace_receipts_expiry"`
	// Result stores ordered statuses or a fixed-size (<4 KiB) idempotency summary.
	Result sqltype.JSON `json:"result" gorm:"column:result;type:json;not null"`
	// Bytes accounts for retained summary bytes.
	Bytes int64 `json:"bytes" gorm:"column:bytes;type:bigint;not null"`
}

// WorkspaceWriteSummary records a bounded idempotency summary when full per-item receipts exceed 4 KiB.
type WorkspaceWriteSummary struct {
	Operation   string                `json:"operation,omitempty"`
	Total       int                   `json:"total"`
	Applied     int                   `json:"applied"`
	Unchanged   int                   `json:"unchanged"`
	Failed      int                   `json:"failed"`
	FirstRowIDs []base.WorkspaceRowID `json:"firstRowIDs,omitempty"`
}

// TableName fixes the receipt table.
func (WorkspaceReceipt) TableName() string { return "workspace_receipts" }

func (r WorkspaceReceipt) CheckReplay(operation, digest string) error {
	if r.Operation != operation || r.Digest != digest {
		return &WorkspaceError{Code: "idempotency_conflict", Message: "Request ID already identifies different parameters", RejectedBeforeExecution: true}
	}
	return nil
}

// WorkspaceWriteResult is the durable business outcome; partial is never reported as committed=false.
type WorkspaceWriteResult struct {
	// RequestID identifies the receipt lookup and replay key.
	RequestID string `json:"requestID"`
	// Status is committed, partial, failed, in_progress, or outcome_unknown.
	Status string `json:"status"`
	// Atomicity is file, patch, or batch.
	Atomicity string `json:"atomicity"`
	// Committed is omitted for partial or unknown outcomes.
	Committed *bool `json:"committed,omitempty"`
	// Items preserves every ordered atomic unit status.
	Items []WorkspaceWriteItem `json:"items"`
	// Error describes request-level failure.
	Error *WorkspaceError `json:"error,omitempty"`
	// Summary records bounded counts and first row IDs when persisted receipt lookup summarizes a large batch.
	Summary *WorkspaceWriteSummary `json:"summary,omitempty"`
	// CurrentResourceMissing reports a deleted committed target without rewriting its original guard.
	CurrentResourceMissing bool `json:"currentResourceMissing,omitzero"`
	Persisted              bool `json:"-"`
}

// WorkspaceWriteItem records a section, table operation, or batch item.
type WorkspaceWriteItem struct {
	// ItemIndex identifies the outer item in a workspace batch.
	ItemIndex *int `json:"itemIndex,omitempty"`
	// SectionIndex identifies a patch section.
	SectionIndex *int `json:"sectionIndex,omitempty"`
	// OperationIndex identifies the row or definition operation within its request or batch item.
	OperationIndex *int `json:"operationIndex,omitempty"`
	// Path is the admission path.
	Path string `json:"path,omitempty"`
	// NodeID is the stable affected node.
	NodeID base.WorkspaceNodeID `json:"nodeID,omitempty"`
	// RowID is the stable affected row when applicable.
	RowID           base.WorkspaceRowID      `json:"rowID,omitempty"`
	FieldID         base.WorkspaceFieldID    `json:"fieldID,omitempty"`
	OptionIDs       []base.WorkspaceOptionID `json:"optionIDs,omitempty"`
	ViewID          base.WorkspaceViewID     `json:"viewID,omitempty"`
	DefaultViewID   base.WorkspaceViewID     `json:"defaultViewID,omitempty"`
	DefaultViewETag string                   `json:"defaultViewETag,omitempty"`
	DefinitionETag  string                   `json:"definitionETag,omitempty"`
	ViewETag        string                   `json:"viewETag,omitempty"`
	Count           *int                     `json:"count,omitempty"`
	RowIDs          []base.WorkspaceRowID    `json:"rowIDs,omitempty"`
	Old             jsontext.Value           `json:"old,omitzero"`
	OldMissing      []base.WorkspaceFieldID  `json:"oldMissing,omitempty"`
	CreatedOptions  []WorkspaceCreatedOption `json:"createdOptions,omitempty"`
	// Action identifies the requested operation.
	Action string `json:"action"`
	// Status is applied, unchanged, failed, rolled_back, or not_executed.
	Status string `json:"status"`
	// ETag is the guard at commit, not a statement about current state.
	ETag string `json:"etag,omitempty"`
	// MatchLevel identifies contextual matching used.
	MatchLevel string `json:"matchLevel,omitempty"`
	// Added counts inserted lines.
	Added int `json:"added,omitzero"`
	// Deleted counts deleted lines.
	Deleted int `json:"deleted,omitzero"`
	// Ranges locates changed lines.
	Ranges []WorkspaceChangedRange `json:"ranges,omitempty"`
	// NormalizedLinks reports canonicalized links and unresolved paths.
	NormalizedLinks []WorkspaceLink `json:"normalizedLinks,omitempty"`
	// Values contains returning fields; updates also include the touched fields that have values after the edit.
	Values jsontext.Value `json:"values,omitzero"`
	// Error locates the first failure in this atomic unit.
	Error *WorkspaceError `json:"error,omitempty"`
}

type WorkspaceCreatedOption struct {
	FieldID base.WorkspaceFieldID  `json:"fieldID"`
	ID      base.WorkspaceOptionID `json:"id"`
	Name    string                 `json:"name"`
	Color   string                 `json:"color"`
}

// WorkspaceActor is injected by a trusted host after current authority checks.
type WorkspaceActor struct {
	// Principal is the real current subject.
	Principal string
}
