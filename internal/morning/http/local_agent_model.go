package http

import "github.com/vibeidle/morning/internal/morning/model"

// LocalAgentURI identifies one supported local coding agent in management routes.
type LocalAgentURI struct {
	// Agent is the compact local coding agent key: claude, codex, pi, or agy.
	Agent string `uri:"agent" binding:"required"`
}

// LocalAgentReq sets collection consent for one local coding agent.
type LocalAgentReq struct {
	// Enabled is required; false stops that agent's supervised process and retains its index data.
	Enabled *bool `json:"enabled" binding:"required"`
}

// LocalAgentResp reports source detection, persisted consent, and live supervision status for one local coding agent.
type LocalAgentResp struct {
	// Agent is the compact agent key: claude, codex, pi, or agy.
	Agent string `json:"agent" binding:"required" enums:"claude,codex,pi,agy"`
	// ChannelType is the canonical Channel.type registered for this agent.
	ChannelType string `json:"channelType" binding:"required" enums:"claude-code,codex,pi,antigravity"`
	// ChannelID is absent until first enable and retained afterwards.
	ChannelID string `json:"channelID,omitempty"`
	// Title is the default display title for this local coding agent.
	Title string `json:"title" binding:"required"`
	// Supported reports whether local background collection is supported on the host OS.
	Supported bool `json:"supported" binding:"required"`
	// Available reports whether the agent's default or configured source path currently exists on disk.
	Available bool `json:"available" binding:"required"`
	// SourcePath is the resolved read-only source directory or database path probed on this host.
	SourcePath string `json:"sourcePath,omitempty"`
	// Enabled is the persisted collection switch, false on a fresh instance.
	Enabled bool `json:"enabled" binding:"required"`
	// Online means the supervised source is connected and ready to answer queries.
	Online bool `json:"online" binding:"required"`
	// ProcessState is stopped, starting, online, restarting, or failed.
	ProcessState string `json:"processState" binding:"required" enums:"stopped,starting,online,restarting,failed"`
	// ProcessError is a safe startup or runtime diagnostic, absent when there is no failure.
	ProcessError string `json:"processError,omitempty"`
}

// LocalAgentsResp lists all supported local coding agents in fixed display order.
type LocalAgentsResp struct {
	// Items always lists claude, codex, pi, and agy in fixed order.
	Items []LocalAgentResp `json:"items" binding:"required"`
}

func newLocalAgentResp(item model.LocalAgentStatus) LocalAgentResp {
	return LocalAgentResp{
		Agent:        item.Agent,
		ChannelType:  item.ChannelType,
		ChannelID:    string(item.ChannelID),
		Title:        item.Title,
		Supported:    item.Supported,
		Available:    item.Available,
		SourcePath:   item.SourcePath,
		Enabled:      item.Enabled,
		Online:       item.Online,
		ProcessState: item.ProcessState,
		ProcessError: item.ProcessError,
	}
}
