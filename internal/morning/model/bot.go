package model

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// DefaultBotSoulPath returns the canonical shared Library SOUL document path for a Bot directory slug.
func DefaultBotSoulPath(slug string) string {
	return "/bots/" + slug + "/SOUL"
}

// BotSoulSectionMaxBytes bounds the Bot SOUL document embedded into agent system instructions.
const BotSoulSectionMaxBytes = 32 << 10

// BotSoulText returns the trimmed and bounded SOUL text actually embedded into system instructions.
func BotSoulText(soulContent string) string {
	trimmed := strings.TrimSpace(soulContent)
	if len(trimmed) > BotSoulSectionMaxBytes {
		trimmed = strings.ToValidUTF8(trimmed[:BotSoulSectionMaxBytes], "")
	}
	return trimmed
}

// BotInstructions formats a Bot's identity metadata and optional SOUL document for agent system instructions.
func BotInstructions(bot Bot, soulContent string) string {
	var b strings.Builder
	b.WriteString("\n\n[bound bot context]\n")
	b.WriteString("You are operating as Bot \"")
	b.WriteString(strings.TrimSpace(bot.Name))
	b.WriteString("\" (id=")
	b.WriteString(string(bot.ID))
	b.WriteString(", slug=")
	b.WriteString(strings.TrimSpace(bot.Slug))
	b.WriteString(").")
	if desc := strings.TrimSpace(bot.Description); desc != "" {
		b.WriteString("\nDescription: ")
		b.WriteString(desc)
	}
	if soulPath := strings.TrimSpace(bot.SoulPath); soulPath != "" {
		b.WriteString("\nSOUL document path: ")
		b.WriteString(soulPath)
	}
	if trimmed := BotSoulText(soulContent); trimmed != "" {
		b.WriteString("\n\n[bot SOUL]\n")
		b.WriteString(trimmed)
	}
	return b.String()
}

// BotAnswer is the single-turn read-only response returned by bot.ask.
type BotAnswer struct {
	BotID base.BotID `json:"botID"`
	Name  string     `json:"name"`
	Text  string     `json:"text"`
}

// SkillLookup resolves one Skill by canonical ID.
type SkillLookup func(context.Context, base.SkillID) (Skill, error)

// ResolveInlineSkills resolves enabled, non-empty /<skillID> skills referenced in a Bot SOUL
// document and optional additional prompt segments in SOUL-before-prompt first-seen order.
// Missing or failing lookups are skipped unless ctx is canceled.
func ResolveInlineSkills(ctx context.Context, lookup SkillLookup, soulContent string, prompts ...string) ([]Skill, error) {
	if lookup == nil {
		return nil, nil
	}
	texts := make([]string, 0, 1+len(prompts))
	texts = append(texts, BotSoulText(soulContent))
	texts = append(texts, prompts...)
	ids := mention.SkillIDs(texts...)
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]Skill, 0, len(ids))
	for _, id := range ids {
		skill, err := lookup(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		if skill.Disabled || strings.TrimSpace(skill.Content) == "" {
			continue
		}
		out = append(out, skill)
	}
	return out, nil
}

// AppendBotPromptSections appends an optional bound Bot's identity/SOUL section followed by
// resolved inline /<skillID> sections from SOUL and prompts onto baseInstructions.
func AppendBotPromptSections(ctx context.Context, baseInstructions string, bot *Bot, soulContent string, lookup SkillLookup, prompts ...string) (string, error) {
	var inst strings.Builder
	inst.WriteString(baseInstructions)
	if bot != nil {
		inst.WriteString(BotInstructions(*bot, soulContent))
	}
	skills, err := ResolveInlineSkills(ctx, lookup, soulContent, prompts...)
	if err != nil {
		return "", err
	}
	for _, skill := range skills {
		inst.WriteString(SkillSection(skill))
	}
	return inst.String(), nil
}

// IsBotSlugForbiddenRune reports whether r is disallowed in a Bot Library directory name.
func IsBotSlugForbiddenRune(r rune) bool {
	if unicode.IsSpace(r) || unicode.IsControl(r) {
		return true
	}
	switch r {
	case '/', '\\', '#', '?', '%', '(', ')', '[', ']':
		return true
	}
	return false
}

// ValidBotSlug validates a Bot directory name used in /bots/<dir>/SOUL paths.
func ValidBotSlug(slug string) bool {
	if len(slug) == 0 || len(slug) > 64 {
		return false
	}
	if _, wErr := WorkspacePath("/" + slug); wErr != nil {
		return false
	}
	for _, r := range slug {
		if IsBotSlugForbiddenRune(r) {
			return false
		}
	}
	return true
}

// Bot stores reusable identity settings shared by Automations and Chat sessions.
type Bot struct {
	ID          base.BotID `json:"id" gorm:"column:id;type:text;primaryKey"`
	Slug        string     `json:"slug" gorm:"column:slug;type:text;not null;uniqueIndex:idx_bots_slug"`
	Name        string     `json:"name" gorm:"column:name;type:text;not null"`
	Description string     `json:"description" gorm:"column:description;type:text;not null;default:''"`
	Avatar      string     `json:"avatar" gorm:"column:avatar;type:text;not null;default:''"`
	Enabled     bool       `json:"enabled" gorm:"column:enabled;type:boolean;not null;default:true"`
	// UserEnabled preserves the raw user-controlled enabled bit before applying !Suspended;
	// Enabled holds the effective state (UserEnabled && !Suspended) after Store reads so all Go callers see effective state.
	UserEnabled bool         `json:"-" gorm:"-"`
	Suspended   bool         `json:"suspended,omitempty" gorm:"column:suspended;type:boolean;not null;default:false"`
	OwnerPlugin string       `json:"ownerPlugin,omitempty" gorm:"column:owner_plugin;type:text;not null;default:'';uniqueIndex:idx_bots_owner_plugin_key,where:owner_plugin <> ''"`
	OwnerKey    string       `json:"ownerKey,omitempty" gorm:"column:owner_key;type:text;not null;default:'';uniqueIndex:idx_bots_owner_plugin_key,where:owner_plugin <> ''"`
	Soul        string       `json:"soul,omitempty" gorm:"column:soul;type:text;not null;default:''"`
	StopEpoch   int64        `json:"-" gorm:"column:stop_epoch;type:bigint;not null;default:0"`
	Model       string       `json:"model" gorm:"column:model;type:text;not null;default:''"`
	SoulPath    string       `json:"soulPath" gorm:"column:soul_path;type:text;not null;default:''"`
	MCPBindings sqltype.JSON `json:"mcpBindings" gorm:"column:mcp_bindings;type:json;not null;default:'[]'"`
	CreatedAt   time.Time    `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	UpdatedAt   time.Time    `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// DecodeMCPBindings returns the Bot's parsed MCP bindings, defaulting to an empty slice on NULL or invalid JSON.
func (b Bot) DecodeMCPBindings() []MCPBinding {
	return DecodeMCPBindings(b.MCPBindings)
}

// ApplyEffectiveState preserves the raw user-controlled enabled flag in UserEnabled
// and sets Enabled = rawEnabled && !Suspended so all Go consumers see effective availability.
func (b *Bot) ApplyEffectiveState() {
	if b == nil {
		return
	}
	b.UserEnabled = b.Enabled
	b.Enabled = b.Enabled && !b.Suspended
}

// RawEnabled returns the user-controlled enabled preference (ignoring Suspended).
func (b Bot) RawEnabled() bool {
	if b.Suspended {
		return b.UserEnabled
	}
	return b.Enabled
}

// TableName fixes the table name.
func (Bot) TableName() string { return "bots" }

// BotChanges carries partial Bot creation or update fields; nil fields are omitted.
type BotChanges struct {
	Name        *string
	Description *string
	Avatar      *string
	Model       *string
	Soul        *string
	SoulPath    *string
	MCPBindings *[]MCPBinding
}

// BotDisableSummary reports the concrete work canceled when a Bot is disabled.
type BotDisableSummary struct {
	Bot                    Bot   `json:"bot"`
	StopEpoch              int64 `json:"stopEpoch"`
	CanceledRuns           int64 `json:"canceledRuns"`
	CanceledQueuedRuns     int64 `json:"canceledQueuedRuns"`
	CanceledEvents         int64 `json:"canceledEvents"`
	CanceledOutboxTargets  int64 `json:"canceledOutboxTargets"`
	CanceledPendingActions int64 `json:"canceledPendingActions"`
	CanceledChatApprovals  int64 `json:"canceledChatApprovals"`
}

// BotEnableSummary reports the updated Bot and any expired once schedules disabled on re-enable.
type BotEnableSummary struct {
	Bot                  Bot   `json:"bot"`
	ExpiredOnceSchedules int64 `json:"expiredOnceSchedules"`
}

// BotReferences lists Automations and Chat sessions referencing a Bot.
type BotReferences struct {
	AutomationIDs  []string `json:"automationIDs"`
	ChatSessionIDs []string `json:"chatSessionIDs"`
}

// BotReferenceConflictError reports a 409 conflict when deleting a Bot still referenced by rules or sessions.
type BotReferenceConflictError struct {
	BotID      base.BotID
	References BotReferences
}

func (e *BotReferenceConflictError) Error() string {
	return fmt.Sprintf("Bot %s is still referenced by %d automation(s) and %d chat session(s).",
		e.BotID, len(e.References.AutomationIDs), len(e.References.ChatSessionIDs))
}

// Unwrap lets errors.Is match errors.ErrConflict.
func (e *BotReferenceConflictError) Unwrap() error {
	return errors.ErrConflict
}

// ValidateBot validates domain invariants on a Bot record before creation.
func ValidateBot(row *Bot) error {
	row.Slug = strings.TrimSpace(row.Slug)
	row.Name = strings.TrimSpace(row.Name)
	row.SoulPath = strings.TrimSpace(row.SoulPath)
	if !ValidBotSlug(row.Slug) {
		return errors.ErrInvalidArgument.New("Bot slug must be a single Library directory name of 1-64 bytes without / \\ # ? % ( ) [ ], whitespace, or control characters.")
	}
	if row.Name == "" || len([]rune(row.Name)) > 64 {
		return errors.ErrInvalidArgument.New("Bot name must be between 1 and 64 characters.")
	}
	if len([]rune(row.Description)) > 200 {
		return errors.ErrInvalidArgument.New("Bot description must be at most 200 characters.")
	}
	for _, s := range []string{row.Name, row.Description, row.Avatar, row.Model, row.SoulPath} {
		if strings.ContainsRune(s, 0) {
			return errors.ErrInvalidArgument.New("Bot text fields cannot contain NUL.")
		}
	}
	if row.OwnerPlugin == "" {
		if row.SoulPath == "" {
			row.SoulPath = DefaultBotSoulPath(row.Slug)
		}
		if !strings.HasPrefix(row.SoulPath, "/") {
			return errors.ErrInvalidArgument.New("Bot soulPath must be an absolute Library path.")
		}
	} else if row.SoulPath != "" && !strings.HasPrefix(row.SoulPath, "/") {
		return errors.ErrInvalidArgument.New("Bot soulPath must be an absolute Library path.")
	}
	if len(row.Soul) > BotSoulSectionMaxBytes {
		return errors.ErrInvalidArgument.New("Bot soul exceeds 32 KiB.")
	}
	return nil
}

// ValidateBotChanges validates only the fields explicitly supplied in a partial Bot update.
func ValidateBotChanges(c BotChanges) error {
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		if name == "" || len([]rune(name)) > 64 {
			return errors.ErrInvalidArgument.New("Bot name must be between 1 and 64 characters.")
		}
		if strings.ContainsRune(name, 0) {
			return errors.ErrInvalidArgument.New("Bot text fields cannot contain NUL.")
		}
	}
	if c.Description != nil {
		if len([]rune(*c.Description)) > 200 {
			return errors.ErrInvalidArgument.New("Bot description must be at most 200 characters.")
		}
		if strings.ContainsRune(*c.Description, 0) {
			return errors.ErrInvalidArgument.New("Bot text fields cannot contain NUL.")
		}
	}
	if c.Avatar != nil && strings.ContainsRune(*c.Avatar, 0) {
		return errors.ErrInvalidArgument.New("Bot text fields cannot contain NUL.")
	}
	if c.Model != nil && strings.ContainsRune(*c.Model, 0) {
		return errors.ErrInvalidArgument.New("Bot text fields cannot contain NUL.")
	}
	if c.Soul != nil && strings.ContainsRune(*c.Soul, 0) {
		return errors.ErrInvalidArgument.New("Bot text fields cannot contain NUL.")
	}
	if c.SoulPath != nil {
		p := strings.TrimSpace(*c.SoulPath)
		if strings.ContainsRune(p, 0) {
			return errors.ErrInvalidArgument.New("Bot text fields cannot contain NUL.")
		}
		if p != "" && !strings.HasPrefix(p, "/") {
			return errors.ErrInvalidArgument.New("Bot soulPath must be an absolute Library path.")
		}
	}
	if c.MCPBindings != nil {
		if _, err := NormalizeMCPBindings(*c.MCPBindings); err != nil {
			return err
		}
	}
	return nil
}
