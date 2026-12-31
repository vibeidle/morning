package model

import (
	"context"

	base "github.com/vibeidle/morning/internal/base/model"
)

// LibraryDocumentEdit replaces exact text or appends/prepends content in one existing document; its request ID replays the original receipt.
type LibraryDocumentEdit struct {
	// RequestID identifies the whole edit.
	RequestID string `json:"requestID"`
	// Path selects the Markdown document when Ref is absent.
	Path string `json:"path,omitempty"`
	// Ref binds an accepted existing document identity.
	Ref *LibraryBinding `json:"ref,omitempty"`
	// Edits apply in order, each to the result of the previous one. Mutually exclusive with Append/Prepend.
	Edits []LibraryTextEdit `json:"edits,omitempty"`
	// Append appends text to the end of the document. Mutually exclusive with Edits.
	Append string `json:"append,omitempty"`
	// Prepend prepends text to the start of the document. Mutually exclusive with Edits.
	Prepend string `json:"prepend,omitempty"`
	// IfMatch refuses the edit unless the document still has this ETag.
	IfMatch string `json:"ifMatch,omitempty"`
}

// LibraryTextEdit replaces OldText, which must occur once unless ReplaceAll is set.
type LibraryTextEdit struct {
	OldText    string `json:"oldText"`
	NewText    string `json:"newText"`
	ReplaceAll bool   `json:"replaceAll,omitempty"`
}

// LibraryFileWrite is a complete document save with explicit create/update guards.
type LibraryFileWrite struct {
	// RequestID identifies the whole save.
	RequestID string `json:"requestID"`
	// Path selects the destination when Ref is absent.
	Path string `json:"path,omitempty"`
	// Ref binds an accepted existing identity.
	Ref *LibraryBinding `json:"ref,omitempty"`
	// Content is complete UTF-8 Markdown or DashboardSpec JSON.
	Content string `json:"content"`
	// Kind optionally selects document (default) or dashboard when creating or updating a node.
	Kind string `json:"kind,omitempty"`
	// IfMatch is required for an existing document or dashboard.
	IfMatch string `json:"ifMatch,omitempty"`
	// IfNoneMatch must be * for creation.
	IfNoneMatch string `json:"ifNoneMatch,omitempty"`
}

// LibraryMove changes metadata without changing node kind or overwriting a destination.
type LibraryMove struct {
	// RequestID identifies the move.
	RequestID string `json:"requestID"`
	// Path selects the current node when Ref is absent.
	Path string `json:"path,omitempty"`
	// Ref binds an accepted identity.
	Ref *LibraryBinding `json:"ref,omitempty"`
	// IfMatch guards the current node.
	IfMatch string `json:"ifMatch"`
	// Destination must be absent beneath an existing directory.
	Destination string `json:"destination"`
	// ExpectedPath and DestinationParentID together bind a user's selected locations.
	ExpectedPath        *string             `json:"expectedPath,omitempty"`
	DestinationParentID *base.LibraryNodeID `json:"destinationParentID,omitempty"`
}

// LibraryExecution carries the trusted Run for nested model calls.
type LibraryExecution struct {
	// RunID is the actual Run when one exists.
	RunID base.RunID
}
type libraryExecutionKey struct{}

// WithLibraryExecution attaches the host-verified Run without granting authority.
func WithLibraryExecution(ctx context.Context, execution LibraryExecution) context.Context {
	return context.WithValue(ctx, libraryExecutionKey{}, execution)
}

// LibraryExecutionFrom returns the trusted Run, or zero for direct callers.
func LibraryExecutionFrom(ctx context.Context) LibraryExecution {
	v, _ := ctx.Value(libraryExecutionKey{}).(LibraryExecution)
	return v
}
