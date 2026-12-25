package tool

import (
	"context"
	"slices"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// Skills reuses shared Skill domain operations; Automations and Bots use Skills referenced as /<skillID> in an Automation prompt or a Bot SOUL.
type Skills interface {
	Skills(context.Context, model.Page) ([]model.Skill, error)
	Skill(context.Context, base.SkillID) (model.Skill, error)
	CreateSkill(context.Context, *model.Skill) error
	UpdateSkill(context.Context, base.SkillID, *string, *string, *string, *bool) (model.Skill, error)
	DeleteSkill(context.Context, base.SkillID) error
}

// SkillEntries lets trusted admin Chat save reviewed experience as Skills without automatically publishing reports.
func SkillEntries(accounts Accounts, skills Skills) []agenttool.Entry {
	existingSkill := func(ctx context.Context, _ Access, in skillInput) error {
		if in.Op == "create" {
			return nil
		}
		_, err := skills.Skill(ctx, in.SkillID)
		return err
	}
	return []agenttool.Entry{
		entry(accounts, builtin("skill.list", "List shared Skills", "Without skillID, page the shared Skill catalog in ascending semantic ID order without bodies; with skillID, read one complete Skill. Display names may repeat, so reference Skills by id. Skills are reusable guidance, not factual evidence.", true, true, 15, object(`"skillID":{"type":"string"},`+page), "guidance", "playbook", "instructions", "experience", "prompt"), func(ctx context.Context, _ Access, in skillInput) (any, error) {
			if in.SkillID != "" {
				if in.Cursor != "" {
					return nil, agenttool.ArgumentFailure("skillID reads one Skill")
				}
				row, err := skills.Skill(ctx, in.SkillID)
				return skillDetailOutput(row), err
			}
			rows, pagination, err := discoveryList("skills", in.Cursor, "", in.Limit, func(page model.Page) ([]model.Skill, error) {
				return fetchEnabledSkills(ctx, skills, page)
			}, func(v model.Skill) string { return string(v.ID) })
			if err != nil {
				return nil, err
			}
			out := []skillView{}
			for _, row := range rows {
				out = append(out, skillCatalogOutput(row))
			}
			return map[string]any{"items": out, "pagination": pagination}, nil
		}),
		withSkillAtomicLock(checkedEntry(accounts, builtin("skill.save", "Save shared Skill", "Only when the user asks to save experience as a Skill. op create needs a globally unique semantic skillID, name and content: extract applicability, steps, examples and exclusions, without turning case facts into rules; it changes no Automation. op update replaces only supplied fields (empty description clears it) and affects later Runs that reference it. op delete removes it; referencing Automations then fail to start, started Runs keep the frozen body.", false, true, 15, object(`"op":`+enum("create", "update", "delete")+`,"skillID":{"type":"string"},"name":{"type":"string","minLength":1},"description":{"type":"string"},"content":{"type":"string","minLength":1}`, "op", "skillID"), "create", "remember", "playbook", "guidance", "save"), existingSkill, func(ctx context.Context, _ Access, in skillInput) (any, error) {
			fields := in.Name != nil || in.Description != nil || in.Content != nil
			switch in.Op {
			case "create":
				if in.Name == nil || in.Content == nil {
					return nil, agenttool.ArgumentFailure("create needs name and content")
				}
				row := model.Skill{ID: in.SkillID, Name: *in.Name, Content: *in.Content, Source: model.SkillSourceAgent}
				if in.Description != nil {
					row.Description = *in.Description
				}
				err := skills.CreateSkill(ctx, &row)
				return skillDetailOutput(row), err
			case "update":
				if !fields {
					return nil, agenttool.ArgumentFailure("update needs name, description or content")
				}
				row, err := skills.UpdateSkill(ctx, in.SkillID, in.Name, in.Description, in.Content, nil)
				return skillDetailOutput(row), err
			case "delete":
				if fields {
					return nil, agenttool.ArgumentFailure("delete takes skillID only")
				}
				return map[string]any{"skillID": in.SkillID, "deleted": true}, skills.DeleteSkill(ctx, in.SkillID)
			}
			return nil, invalidOp(in.Op)
		}), skills, "create", "update", "delete"),
	}
}

type skillInput struct {
	// SkillID is the global semantic identity, never matched by display name.
	SkillID base.SkillID `json:"skillID"`
	// Name is the display name, preserved when omitted.
	Name *string `json:"name"`
	// Description describes the purpose; explicit empty clears it.
	Description *string `json:"description"`
	// Content is the full Skill body, replaced as a whole on update.
	Content *string `json:"content"`
	// Op selects the skill.save action.
	Op string `json:"op"`
	// Cursor continues a catalog page.
	Cursor string `json:"cursor"`
	// Limit is the page-size limit; zero uses the default.
	Limit int `json:"limit"`
}

type skillView struct {
	// ID is the semantic identity referenced as /<skillID> in an Automation prompt or a Bot SOUL.
	ID base.SkillID `json:"id"`
	// Name is the display name and need not be unique.
	Name string `json:"name"`
	// Description describes the purpose.
	Description string `json:"description"`
	// Source identifies where the Skill comes from: builtin, user, agent, plugin, or channel.
	Source string `json:"source"`
	// Origin is the human-readable external source name (plugin package or Channel display name).
	Origin string `json:"origin,omitempty"`
	// ReadOnly indicates whether the Skill content is owned by an external source.
	ReadOnly bool `json:"readOnly,omitempty"`
	// Disabled indicates whether the Skill is disabled, included on single-skill reads.
	Disabled *bool `json:"disabled,omitempty"`
	// Overridden indicates whether a built-in Skill has local overrides, included on single-skill reads.
	Overridden *bool `json:"overridden,omitempty"`
	// Content is the full Skill body, omitted from catalog queries to save model context.
	Content string `json:"content,omitempty"`
	// UpdatedAt is the current Skill's last modification time in the service TZ, omitted for unmodified built-ins.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
}

func skillCatalogOutput(row model.Skill) skillView {
	var updatedAt time.Time
	if !row.UpdatedAt.IsZero() {
		updatedAt = row.UpdatedAt.Local()
	}
	return skillView{
		ID:          row.ID,
		Name:        row.Name,
		Description: row.Description,
		Source:      row.Source,
		Origin:      row.Origin,
		ReadOnly:    row.ReadOnly,
		UpdatedAt:   updatedAt,
	}
}

func skillDetailOutput(row model.Skill) skillView {
	v := skillCatalogOutput(row)
	v.Content = row.Content
	v.Disabled = new(row.Disabled)
	v.Overridden = new(row.Overridden)
	return v
}

func fetchEnabledSkills(ctx context.Context, skills Skills, page model.Page) ([]model.Skill, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	batchSize := min(max(limit, 50), 500)
	if page.Before != "" {
		before := page.Before
		rev := make([]model.Skill, 0, limit)
		for len(rev) < limit {
			batch, err := skills.Skills(ctx, model.Page{Before: before, Limit: batchSize})
			if err != nil {
				return nil, err
			}
			for i := len(batch) - 1; i >= 0 && len(rev) < limit; i-- {
				if !batch[i].Disabled {
					rev = append(rev, batch[i])
				}
			}
			if len(batch) < batchSize {
				break
			}
			before = string(batch[0].ID)
		}
		slices.Reverse(rev)
		return rev, nil
	}
	after := page.After
	out := make([]model.Skill, 0, limit)
	for len(out) < limit {
		batch, err := skills.Skills(ctx, model.Page{After: after, Limit: batchSize})
		if err != nil {
			return nil, err
		}
		for _, row := range batch {
			if !row.Disabled {
				out = append(out, row)
				if len(out) == limit {
					break
				}
			}
		}
		if len(batch) < batchSize {
			break
		}
		after = string(batch[len(batch)-1].ID)
	}
	return out, nil
}
