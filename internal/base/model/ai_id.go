package model

import (
	"slices"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// BuiltinDomains lists the built-in catalog domains in capability-map order; each built-in tool is <domain>.<action>.
var BuiltinDomains = []string{"doc", "table", "inbox", "channel", "local_agent", "message", "identity", "directory", "person", "outbox", "file", "plugin", "bot", "automation", "run", "attention", "pending_action", "analyze", "model", "skill", "httptool", "storage", "apikey", "remote", "webhook", "system", "chat", "mcp"}

// HostToolNamespace reports a script host namespace; plugin packages cannot use it.
func HostToolNamespace(name string) bool {
	segment, _, _ := strings.Cut(name, ".")
	switch segment {
	case "llm", "agent", "method", "schema", "text", "exec", "run", "table", "views", "http", "kv", "events":
		return true
	}
	return false
}

// ReservedPackageNamespace reports a first segment no plugin package may use, so <package>.<function> or <package>.<skill> never shadows a host, channel, or built-in name.
func ReservedPackageNamespace(name string) bool {
	segment, _, _ := strings.Cut(name, ".")
	switch segment {
	case "channel", "catalog", "jobs", "services", "settings", "plugin-settings":
		return true
	}
	return HostToolNamespace(name) || slices.Contains(BuiltinDomains, segment)
}

// SkillID is a globally unique canonical skill identifier:
//   - bare semantic ID for built-in, user, and agent skills: <local>
//   - plugin skill ID: <package>.<local>
//   - channel skill ID: channel.<channelID>.<local>
type SkillID string

// IsBare reports whether v is a bare semantic skill ID (builtin/user/agent).
func (v SkillID) IsBare() bool {
	return id.ValidSemantic(string(v))
}

// ParseExternalSkillID parses a canonical plugin or channel SkillID into its source ("plugin" or "channel"),
// origin (<package> or <channelID>), and local semantic ID. Bare and invalid IDs return ok=false.
func ParseExternalSkillID(v SkillID) (source, origin, local string, ok bool) {
	s := string(v)
	first, rest, hasDot := strings.Cut(s, ".")
	if !hasDot || first == "" || rest == "" {
		return "", "", "", false
	}
	if first == "channel" {
		chID, localID, hasSecondDot := strings.Cut(rest, ".")
		if !hasSecondDot || strings.Contains(localID, ".") {
			return "", "", "", false
		}
		if ChannelID(chID).Validate() != nil || !id.ValidSemantic(localID) {
			return "", "", "", false
		}
		return "channel", chID, localID, true
	}
	if strings.Contains(rest, ".") {
		return "", "", "", false
	}
	if !id.ValidPackageName(first) || ReservedPackageNamespace(first) || !id.ValidSemantic(rest) {
		return "", "", "", false
	}
	return "plugin", first, rest, true
}

// Validate checks a bare, plugin, or channel canonical SkillID without generating a random identity.
func (v SkillID) Validate() error {
	if v.IsBare() {
		return nil
	}
	if _, _, _, ok := ParseExternalSkillID(v); ok {
		return nil
	}
	return errors.ErrInvalidArgument.New("Invalid skill ID")
}

// ToolID is a semantic tool name unique within the instance; configured instances must not share names with built-in capabilities.
type ToolID string

// Validate checks the tool name.
func (v ToolID) Validate() error {
	if !id.ValidTool(string(v)) {
		return errors.ErrInvalidArgument.New("Invalid tool ID")
	}
	return nil
}
