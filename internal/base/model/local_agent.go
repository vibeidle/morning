package model

import "slices"

// Local coding agent identifiers shared across CLI, collector daemon, server, and desktop controls.
const (
	LocalAgentClaude      = "claude"
	LocalAgentCodex       = "codex"
	LocalAgentPi          = "pi"
	LocalAgentAntigravity = "agy"

	ChannelTypeClaudeCode = "claude-code"
	ChannelTypeCodex      = "codex"
	// ChannelTypeOpenCode is a retired local coding agent Channel type kept in LocalAgentChannelTypes
	// so historical OpenCode Channels stay isolated from ordinary chat Channels.
	ChannelTypeOpenCode    = "opencode"
	ChannelTypePi          = "pi"
	ChannelTypeAntigravity = "antigravity"
)

// LocalAgentSpec defines one manageable local coding agent Channel identity and display title.
type LocalAgentSpec struct {
	// Agent is the compact key used in CLI flags, REST paths, and <MORNING_HOME>/agents/<agent>/.
	Agent string
	// ChannelType is the canonical Channel.ChannelType registered with morning.
	ChannelType string
	// Title is the default brand display name for the Channel and management responses.
	Title string
}

var localAgentSpecs = []LocalAgentSpec{
	{Agent: LocalAgentClaude, ChannelType: ChannelTypeClaudeCode, Title: "Claude Code"},
	{Agent: LocalAgentCodex, ChannelType: ChannelTypeCodex, Title: "Codex"},
	{Agent: LocalAgentPi, ChannelType: ChannelTypePi, Title: "Pi"},
	{Agent: LocalAgentAntigravity, ChannelType: ChannelTypeAntigravity, Title: "Antigravity"},
}

var localAgentChannelTypes = []string{
	ChannelTypeClaudeCode,
	ChannelTypeCodex,
	ChannelTypeOpenCode,
	ChannelTypePi,
	ChannelTypeAntigravity,
}

// LocalAgentSpecs returns all manageable local coding agents in fixed display order.
func LocalAgentSpecs() []LocalAgentSpec {
	return slices.Clone(localAgentSpecs)
}

// LocalAgentChannelTypes returns all Channel.ChannelType values treated as local coding agents,
// including retired types (opencode) so historical Channels never degrade into ordinary chat Channels.
func LocalAgentChannelTypes() []string {
	return slices.Clone(localAgentChannelTypes)
}

// LookupLocalAgent resolves a manageable local agent key to its canonical metadata.
func LookupLocalAgent(agent string) (LocalAgentSpec, bool) {
	for _, spec := range localAgentSpecs {
		if spec.Agent == agent {
			return spec, true
		}
	}
	return LocalAgentSpec{}, false
}

// LookupLocalAgentByChannelType resolves a manageable Channel.ChannelType to its local agent metadata.
func LookupLocalAgentByChannelType(channelType string) (LocalAgentSpec, bool) {
	for _, spec := range localAgentSpecs {
		if spec.ChannelType == channelType {
			return spec, true
		}
	}
	return LocalAgentSpec{}, false
}

// IsLocalAgentChannelType reports whether channelType is a local coding agent Channel type,
// including retired types (opencode) retained for historical Channel isolation.
func IsLocalAgentChannelType(channelType string) bool {
	return slices.Contains(localAgentChannelTypes, channelType)
}
