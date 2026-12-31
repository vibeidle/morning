package model

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const (
	MaxLibraryReceiptBytes        = 64 << 10
	MaxLibraryReceiptSummaryBytes = 4 << 10
)

// LibraryReceipt persists each request's bounded idempotency summary in the business transaction.
type LibraryReceipt struct {
	// Principal is the real non-secret audit subject.
	Principal string `json:"principal" gorm:"column:principal;type:text;primaryKey;not null"`
	// RequestID is a canonical UUIDv7 shared by all atomic units.
	RequestID string `json:"requestID" gorm:"column:request_id;type:text;primaryKey;not null"`
	// Operation distinguishes requests with the same identifier.
	Operation string `json:"operation" gorm:"column:operation;type:text;not null"`
	// Digest covers canonical semantic parameters.
	Digest string `json:"digest" gorm:"column:digest;type:text;not null"`
	// ExpiresAt is request UUID time plus seven days.
	ExpiresAt time.Time `json:"expiresAt" gorm:"column:expires_at;type:time;not null;index:idx_library_receipts_expiry"`
	// Result stores ordered statuses or a fixed-size (<4 KiB) idempotency summary.
	Result sqltype.JSON `json:"result" gorm:"column:result;type:json;not null"`
	// Bytes accounts for retained summary bytes.
	Bytes int64 `json:"bytes" gorm:"column:bytes;type:bigint;not null"`
}

// LibraryWriteSummary records a bounded idempotency summary when full per-item receipts exceed 4 KiB.
type LibraryWriteSummary struct {
	Operation   string              `json:"operation,omitempty"`
	Total       int                 `json:"total"`
	Applied     int                 `json:"applied"`
	Unchanged   int                 `json:"unchanged"`
	Failed      int                 `json:"failed"`
	FirstRowIDs []base.LibraryRowID `json:"firstRowIDs,omitempty"`
}

// TableName fixes the receipt table.
func (LibraryReceipt) TableName() string { return "library_receipts" }

func (r LibraryReceipt) CheckReplay(operation, digest string) error {
	if r.Operation != operation || r.Digest != digest {
		return &LibraryError{Code: "idempotency_conflict", Message: "Request ID already identifies different parameters", RejectedBeforeExecution: true}
	}
	return nil
}

// LibraryWriteResult is the durable business outcome; partial is never reported as committed=false.
type LibraryWriteResult struct {
	// RequestID identifies the receipt lookup and replay key.
	RequestID string `json:"requestID"`
	// Status is committed, partial, failed, in_progress, or outcome_unknown.
	Status string `json:"status"`
	// Atomicity is file, patch, or batch.
	Atomicity string `json:"atomicity"`
	// Committed is omitted for partial or unknown outcomes.
	Committed *bool `json:"committed,omitempty"`
	// Items preserves every ordered atomic unit status.
	Items []LibraryWriteItem `json:"items"`
	// Error describes request-level failure.
	Error *LibraryError `json:"error,omitempty"`
	// Summary records bounded counts and first row IDs when persisted receipt lookup summarizes a large batch.
	Summary *LibraryWriteSummary `json:"summary,omitempty"`
	// CurrentResourceMissing reports a deleted committed target without rewriting its original guard.
	CurrentResourceMissing bool `json:"currentResourceMissing,omitzero"`
	Persisted              bool `json:"-"`
}

// LibraryWriteItem records a section, table operation, or batch item.
type LibraryWriteItem struct {
	// ItemIndex identifies the outer item in a library batch.
	ItemIndex *int `json:"itemIndex,omitempty"`
	// SectionIndex identifies a patch section.
	SectionIndex *int `json:"sectionIndex,omitempty"`
	// OperationIndex identifies the row or definition operation within its request or batch item.
	OperationIndex *int `json:"operationIndex,omitempty"`
	// Path is the admission path.
	Path string `json:"path,omitempty"`
	// NodeID is the stable affected node.
	NodeID base.LibraryNodeID `json:"nodeID,omitempty"`
	// RowID is the stable affected row when applicable.
	RowID           base.LibraryRowID      `json:"rowID,omitempty"`
	FieldID         base.LibraryFieldID    `json:"fieldID,omitempty"`
	OptionIDs       []base.LibraryOptionID `json:"optionIDs,omitempty"`
	ViewID          base.LibraryViewID     `json:"viewID,omitempty"`
	DefaultViewID   base.LibraryViewID     `json:"defaultViewID,omitempty"`
	DefaultViewETag string                 `json:"defaultViewETag,omitempty"`
	DefinitionETag  string                 `json:"definitionETag,omitempty"`
	ViewETag        string                 `json:"viewETag,omitempty"`
	Count           *int                   `json:"count,omitempty"`
	RowIDs          []base.LibraryRowID    `json:"rowIDs,omitempty"`
	Old             jsontext.Value         `json:"old,omitzero"`
	OldMissing      []base.LibraryFieldID  `json:"oldMissing,omitempty"`
	CreatedOptions  []LibraryCreatedOption `json:"createdOptions,omitempty"`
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
	Ranges []LibraryChangedRange `json:"ranges,omitempty"`
	// NormalizedLinks reports canonicalized links and unresolved paths.
	NormalizedLinks []LibraryLink `json:"normalizedLinks,omitempty"`
	// Values contains returning fields; updates also include the touched fields that have values after the edit.
	Values jsontext.Value `json:"values,omitzero"`
	// Error locates the first failure in this atomic unit.
	Error *LibraryError `json:"error,omitempty"`
}

type LibraryCreatedOption struct {
	FieldID base.LibraryFieldID  `json:"fieldID"`
	ID      base.LibraryOptionID `json:"id"`
	Name    string               `json:"name"`
	Color   string               `json:"color"`
}

// LibraryActor is injected by a trusted host after current authority checks.
type LibraryActor struct {
	// Principal is the real current subject.
	Principal string
}
