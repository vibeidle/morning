package mcp

import _ "embed"

//go:embed SKILL.md
var skillMarkdown string

// SkillMarkdown returns Morning's embedded official SKILL.md guide.
func SkillMarkdown() string {
	return skillMarkdown
}
