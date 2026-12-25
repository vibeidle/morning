package model

import base "github.com/vibeidle/morning/internal/base/model"

// LocalAgentsSetting persists per-agent collection consent and locked local account identity under the "localAgents" setting.
type LocalAgentsSetting struct {
	// AccountID is resolved once on first local agent enable and shared across all local agent Channels.
	AccountID string `json:"accountID,omitempty"`
	// Agents maps each local agent key (claude, codex, pi, agy) to its persisted switch and Channel ID.
	// Retired keys such as opencode may remain in legacy settings and are ignored safely.
	Agents map[string]LocalAgentEntry `json:"agents,omitempty"`
}

// LocalAgentEntry holds the persisted enablement switch and allocated Channel ID for one local coding agent.
type LocalAgentEntry struct {
	// Enabled defaults to false and survives morning restarts.
	Enabled bool `json:"enabled"`
	// ChannelID is allocated on first enable and retained while disabled.
	ChannelID base.ChannelID `json:"channelID,omitempty"`
	// WSLChannels maps WSL distribution names to their allocated Channel IDs, retained while stopped or disabled.
	WSLChannels map[string]base.ChannelID `json:"wslChannels,omitempty"`
}

// LocalAgentStatus combines persisted consent, source path detection, and live supervision status for one local agent.
type LocalAgentStatus struct {
	Agent        string
	ChannelType  string
	Title        string
	Supported    bool
	Available    bool
	SourcePath   string
	Enabled      bool
	ChannelID    base.ChannelID
	Online       bool
	ProcessState string
	ProcessError string
}
