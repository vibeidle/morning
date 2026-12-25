package model

import "time"

// FileResolveRequest asks for current read addresses of media references (at most 100).
// morning's public POST /files and a Channel's file.resolve share this shape; a Channel
// answers unknown file IDs with not_found; pending also identifies ownership.
type FileResolveRequest struct {
	Refs []string `json:"refs"`
}

// FileResolveResponse lists one item per request reference, in request order.
type FileResolveResponse struct {
	Items []FileResolveItem `json:"items"`
}

// FileResolveItem carries either URL (with optional ExpiresAt) or Error for one reference.
// A URL starting with / is relative to the morning URL. Fetch it right before use and never
// persist it as a reference. Error is not_found, pending, offline or invalid.
// A Channel returns an empty URL to let morning proxy GET /files instead.
type FileResolveItem struct {
	Ref       string    `json:"ref"`
	URL       string    `json:"url,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	Error     string    `json:"error,omitempty"`
}

// File resolution errors shared by morning POST /files and Channel file.resolve.
const (
	FileErrorNotFound = "not_found"
	FileErrorPending  = "pending"
	FileErrorOffline  = "offline"
	FileErrorInvalid  = "invalid"
)
