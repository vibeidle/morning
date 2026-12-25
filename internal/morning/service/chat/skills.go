package chat

import (
	"context"
	"encoding/json/v2"
	"strings"

	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/internal/morning/model"
)

const (
	invokedSkillsHeading    = "[invoked skills for this turn]"
	mentionedPluginsHeading = "[mentioned plugins for this turn]"
)

// hasFrozenSkillSection reports whether frozenInstructions contains section as a complete Skill section
// (immediately followed by the next Skill section heading or the end of frozenInstructions).
func hasFrozenSkillSection(frozenInstructions, section string) bool {
	if frozenInstructions == "" || section == "" {
		return false
	}
	for off := 0; off < len(frozenInstructions); {
		idx := strings.Index(frozenInstructions[off:], section)
		if idx < 0 {
			return false
		}
		end := off + idx + len(section)
		if end == len(frozenInstructions) || strings.HasPrefix(frozenInstructions[end:], model.SkillSectionHeadingPrefix) {
			return true
		}
		off += idx + 1
	}
	return false
}

// appendBotSoulSkills appends model.SkillSection for each enabled, non-empty /<skillID> referenced in soulContent.
func (s *Service) appendBotSoulSkills(ctx context.Context, instructions, soulContent string) (string, error) {
	candidates := mention.SkillIDs(model.BotSoulText(soulContent))
	if len(candidates) == 0 || s.resources == nil {
		return instructions, nil
	}
	var out strings.Builder
	out.WriteString(instructions)
	for _, id := range candidates {
		skill, err := s.resources.Skill(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			continue
		}
		if skill.Disabled || strings.TrimSpace(skill.Content) == "" {
			continue
		}
		out.WriteString(model.SkillSection(skill))
	}
	return out.String(), nil
}

// expandSkillMentions resolves any enabled /<skillID> tokens referenced in user text,
// skipping skills whose current SkillSection is already frozen intact in frozenInstructions.
// Unknown, disabled, or unreachable skill tokens are silently ignored so normal user text never fails a turn.
func (s *Service) expandSkillMentions(ctx context.Context, text, frozenInstructions string) (string, error) {
	candidates := mention.SkillIDs(text)
	if len(candidates) == 0 || s.resources == nil {
		return "", nil
	}
	var out strings.Builder
	for _, id := range candidates {
		skill, err := s.resources.Skill(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			continue
		}
		if skill.Disabled || strings.TrimSpace(skill.Content) == "" {
			continue
		}
		if hasFrozenSkillSection(frozenInstructions, model.SkillSection(skill)) {
			continue
		}
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString(skill.Content)
	}
	return out.String(), nil
}

// expandPluginMentions resolves @[name](morning://plugins/<name>) tokens into compact JSON metadata
// (name, origin, digest, description, pages, viewError, recentErrors) for the current turn.
func (s *Service) expandPluginMentions(ctx context.Context, text string) (string, error) {
	names := mention.PluginNames(text)
	if len(names) == 0 || s.pluginMention == nil {
		return "", nil
	}
	items := make([]model.PluginMentionContext, 0, len(names))
	for _, name := range names {
		info, ok, err := s.pluginMention(ctx, name)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			continue
		}
		if !ok {
			continue
		}
		items = append(items, info)
	}
	if len(items) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(items, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
