// Package ipc defines the HTTP-over-Unix-socket protocol between morning-cli and its local daemon.
// The server and CLI depend only on this package's types and do not share in-process state.
package ipc

import (
	"encoding/json/jsontext"
	"time"
)

const (
	// Header is the protocol-version header required on every IPC request; missing or mismatched versions prompt a restart.
	Header = "X-Morning-CLI-Protocol"
	// Version is the current protocol version shared by the CLI and daemon.
	Version = "1"
)

// Business codes follow HTTP semantics: 0 means success and all others mean failure; non-2xx responses use the HTTP status as code.
const (
	CodeOK             = 0
	CodeBadRequest     = 400
	CodeFailure        = 1
	CodeNotImplemented = 501
)

// Envelope is the shared IPC response envelope; failures omit data and successes should not also include message.
type Envelope struct {
	Code    int            `json:"code"`
	Data    jsontext.Value `json:"data,omitempty"`
	Message string         `json:"message,omitempty"`
	// ErrorCode and Detail preserve the safe description separately from the complete Message.
	ErrorCode string `json:"errorCode,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// Health is the local-ready probe result; nonce only lets start confirm it is waiting for the instance it launched.
type Health struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
	Nonce   string `json:"nonce,omitempty"`
}

// Status values express only what this process actually knows, never fabricating online status or completed indexing.
const (
	DaemonRunning = "running"

	IndexUnknown = "unknown"
	IndexReady   = "ready"
	IndexFailed  = "failed"

	AgentsReady = "ready"

	ChannelConnecting = "connecting"
	ChannelOnline     = "online"
	ChannelConflict   = "conflict"
	ChannelAuthFailed = "auth_failed"
	ChannelOffline    = "offline"

	PlatformAbsent   = "absent"
	PlatformVerified = "verified"
	PlatformInvalid  = "invalid"
	PlatformUnknown  = "unknown"
)

// Status is the complete status command result; independent component states expose degradation instead of hiding it behind a single ok.
type Status struct {
	Daemon      DaemonStatus    `json:"daemon"`
	Index       ComponentStatus `json:"index"`
	Agents      AgentsStatus    `json:"agents"`
	Channel     ComponentStatus `json:"channel"`
	Platform    ComponentStatus `json:"platform"`
	Diagnostics Diagnostics     `json:"diagnostics"`
}

// DaemonStatus describes the local daemon process; ready means only local service availability, not connection to morning.
type DaemonStatus struct {
	State     string `json:"state"`
	PID       int    `json:"pid"`
	Home      string `json:"home"`
	StartedAt string `json:"startedAt"`
	Version   string `json:"version"`
}

// ComponentStatus is a single status value with optional detail explaining only placeholder or degraded states.
type ComponentStatus struct {
	Progress *IndexProgress `json:"progress,omitempty"`
	State    string         `json:"state"`
	Detail   string         `json:"detail,omitempty"`
}

// AgentsStatus lists detected agent providers; providers is omitted when no source directory is found.
type AgentsStatus struct {
	State     string   `json:"state"`
	Detail    string   `json:"detail,omitempty"`
	Providers []string `json:"providers,omitempty"`
}

// Diagnostics holds index diagnostic counts; unknown fields are nil and omitted from output, never represented by a misleading 0.
type Diagnostics struct {
	// SkippedRecords counts undecodable records skipped across committed source files.
	SkippedRecords *int `json:"skippedRecords,omitempty"`
	Orphans        *int `json:"orphans,omitempty"`
	ParseFailures  *int `json:"parseFailures,omitempty"`
	StaleSources   *int `json:"staleSources,omitempty"`
	// RecordTooLarge counts items rejected by this process for exceeding the protocol limit; it contains no body content.
	RecordTooLarge *int `json:"recordTooLarge,omitempty"`
	// OrphanReasons counts reasons for failed subagent association; index orphans use reason names,
	// while in-memory source diagnostics use provider:<agent>:<reason> so the two sources do not overwrite each other.
	OrphanReasons map[string]int `json:"orphanReasons,omitempty"`
}

// IndexProgress reports committed coverage, not source-read attempts.
type IndexProgress struct {
	Indexed         int       `json:"indexed"`
	Discovered      int       `json:"discovered"`
	OldestIndexedAt time.Time `json:"oldestIndexedAt,omitzero"`
}

// BrowserAddress is the loopback address of the Web console, served over the control socket only.
// It carries no credential: the browser signs in with an API key.
type BrowserAddress struct {
	URL string `json:"url"`
}
