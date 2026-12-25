package bot

import (
	"context"
	"strings"

	"github.com/vibeidle/morning/internal/agent"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// SkillResolver reads Skills including registered built-in defaults, external sources, and DB overlays.
type SkillResolver interface {
	Skill(context.Context, base.SkillID) (model.Skill, error)
}

// ModelSelector resolves a model by logical ID or default requirements.
type ModelSelector interface {
	SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error)
}

// AgentExecutor runs a single-turn consultation call.
type AgentExecutor interface {
	Run(context.Context, agent.Call) (agent.Result, error)
}

// SetAskRuntime connects the skill resolver, model selector, LLM client, and agent executor used by Ask.
func (s *Service) SetAskRuntime(skills SkillResolver, models ModelSelector, modelClient agent.Model, agents AgentExecutor) {
	s.skills = skills
	s.models = models
	if s.skills == nil {
		if resolver, ok := models.(SkillResolver); ok {
			s.skills = resolver
		}
	}
	s.modelClient = modelClient
	s.agents = agents
}

func (s *Service) lookupSkill(ctx context.Context, id base.SkillID) (model.Skill, error) {
	if s.skills != nil {
		return s.skills.Skill(ctx, id)
	}
	return s.store.Skill(ctx, id)
}

// Ask runs a single read-only, tool-free model call using the target Bot's identity, SOUL, SOUL skills, and default model.
func (s *Service) Ask(ctx context.Context, botID base.BotID, prompt string) (model.BotAnswer, error) {
	if s.agents == nil || s.models == nil || s.modelClient == nil || s.store == nil {
		return model.BotAnswer{}, errors.ErrUnavailable.New("Agent runtime is unavailable")
	}
	if err := botID.Validate(); err != nil {
		return model.BotAnswer{}, errors.ErrInvalidArgument.New("Invalid botID")
	}
	if strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, 0) {
		return model.BotAnswer{}, errors.ErrInvalidArgument.New("Prompt is required")
	}
	botRow, err := s.store.Bot(ctx, botID)
	if err != nil {
		return model.BotAnswer{}, err
	}
	if !botRow.Enabled {
		return model.BotAnswer{}, errors.ErrConflict.New("Bot is disabled")
	}
	soul := s.store.BotSoul(ctx, botRow)
	instructions, err := model.AppendBotPromptSections(
		ctx,
		"You are being consulted by another Morning agent; answer the request directly.",
		&botRow,
		soul,
		s.lookupSkill,
		prompt,
	)
	if err != nil {
		return model.BotAnswer{}, err
	}
	resolved, err := s.models.SelectModel(ctx, strings.TrimSpace(botRow.Model), llm.Requirements{Kind: llm.KindLLM, Tools: false})
	if err != nil {
		return model.BotAnswer{}, err
	}
	result, err := s.agents.Run(ctx, agent.Call{
		Request: agent.Request{
			MaxSteps:   1,
			Management: false,
			ReadOnly:   true,
			Model: llm.Request{
				Model:        resolved,
				Instructions: instructions,
				Messages:     []llm.Message{llm.UserMessage(prompt, nil)},
				DisableTools: true,
			},
		},
		Model: s.modelClient,
	})
	if collector := model.RunCollectorFrom(ctx); collector != nil {
		usage := result.Usage
		if usage == nil {
			usage = result.Response.Usage
		}
		collector.AddUsage(usage)
	}
	if err != nil {
		return model.BotAnswer{}, err
	}
	return model.BotAnswer{
		BotID: botRow.ID,
		Name:  botRow.Name,
		Text:  result.Response.Text,
	}, nil
}
