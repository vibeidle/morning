package task

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/internal/workflow"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ScriptRunner executes Run-owned user scripts.
type ScriptRunner interface {
	Run(context.Context, runtime.Request) (runtime.Result, error)
}

// AgentCatalog resolves and executes catalog tools for agent automations.
type AgentCatalog interface {
	Resolve(context.Context, string) (agenttool.ResolvedTool, error)
	ResolveDeclaration(context.Context, string) (agenttool.ResolvedTool, error)
	ResolveTarget(context.Context, string, string) (agenttool.ResolvedTool, error)
	ResolveCall(context.Context, agenttool.ResolvedTool, jsontext.Value) (agenttool.ResolvedTool, jsontext.Value, error)
	Execute(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error)
}

// ModelSelector resolves a model by logical ID or default requirements.
type ModelSelector interface {
	SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error)
}

// AgentModel aliases agent.Model for task assembly.
type AgentModel = agent.Model

// AgentHooks aliases agent.Hooks for task assembly.
type AgentHooks = agent.Hooks

// AgentExecutor runs a multi-step agent turn recorded under RunID.
type AgentExecutor interface {
	Run(context.Context, agent.Call) (agent.Result, error)
}

// SkillResolver reads Skills including registered built-in defaults, external sources, and DB overlays.
type SkillResolver interface {
	Skill(context.Context, base.SkillID) (model.Skill, error)
}

// SetScriptRunner connects the script service for kind="script" automations.
func (s *Service) SetScriptRunner(runner ScriptRunner) { s.scripts = runner }

// SetSkills connects the shared Skill catalog resolver for agent automations.
func (s *Service) SetSkills(skills SkillResolver) { s.skills = skills }

// SetAgentRuntime connects the catalog, model selector, LLM client, agent service, and optional plugin hooks for kind="agent" automations.
func (s *Service) SetAgentRuntime(catalog AgentCatalog, models ModelSelector, modelClient AgentModel, agents AgentExecutor, hooks func(bool) AgentHooks) {
	s.catalog = catalog
	s.models = models
	if s.skills == nil {
		if resolver, ok := models.(SkillResolver); ok {
			s.skills = resolver
		}
	}
	s.modelClient = modelClient
	s.agents = agents
	s.agentHooks = hooks
}

func (s *Service) lookupSkill(ctx context.Context, id base.SkillID) (model.Skill, error) {
	if s.skills != nil {
		return s.skills.Skill(ctx, id)
	}
	return s.store.Skill(ctx, id)
}

func (s *Service) effectiveSkills(ctx context.Context, soul, prompt string) ([]model.Skill, error) {
	return model.ResolveInlineSkills(ctx, s.lookupSkill, soul, prompt)
}

func outboxTriggerFromConfig(cfg model.RunConfig) (model.OutboxTrigger, *model.OutboxTriggerSnapshot) {
	var trig model.OutboxTrigger
	if cfg.TriggerMessage != nil {
		trig = model.OutboxTrigger{
			ChannelID: string(cfg.TriggerMessage.ChannelID),
			SessionID: cfg.TriggerMessage.SessionID,
			MessageID: cfg.TriggerMessage.ID,
		}
		previewRunes := []rune(cfg.TriggerMessage.Content)
		if len(previewRunes) > 500 {
			previewRunes = previewRunes[:500]
		}
		snap := &model.OutboxTriggerSnapshot{
			SenderName: cfg.TriggerMessage.SenderName,
			Time:       cfg.TriggerMessage.Time,
			Preview:    string(previewRunes),
		}
		return trig, snap
	}
	if cfg.Invocation != nil && cfg.Invocation.MessageRef != nil {
		trig = model.OutboxTrigger{
			ChannelID: string(cfg.Invocation.MessageRef.ChannelID),
			SessionID: cfg.Invocation.MessageRef.SessionID,
			MessageID: cfg.Invocation.MessageRef.MessageID,
		}
	} else if cfg.Origin.ChannelID != "" && cfg.Origin.SessionID != "" {
		trig = model.OutboxTrigger{
			ChannelID: string(cfg.Origin.ChannelID),
			SessionID: cfg.Origin.SessionID,
			MessageID: cfg.Origin.MessageID,
		}
	} else if cfg.Governance != nil && cfg.Governance.TriggerChannelID != "" && cfg.Governance.TriggerSessionID != "" {
		trig = model.OutboxTrigger{
			ChannelID: string(cfg.Governance.TriggerChannelID),
			SessionID: cfg.Governance.TriggerSessionID,
			MessageID: cfg.Governance.TriggerMessageID,
		}
	}
	return trig, nil
}

type trialRecorderKey struct{}

func withTrialRecorder(ctx context.Context, recorder *morningtool.TrialRecorder) context.Context {
	return context.WithValue(ctx, trialRecorderKey{}, recorder)
}

func trialRecorderFrom(ctx context.Context) *morningtool.TrialRecorder {
	r, _ := ctx.Value(trialRecorderKey{}).(*morningtool.TrialRecorder)
	return r
}

func actionExecutionContext(ctx context.Context, run execution.Run, cfg model.RunConfig) context.Context {
	trig, snap := outboxTriggerFromConfig(cfg)
	automationID := base.TaskID(run.AutomationID)
	if automationID == "" && cfg.Governance != nil {
		automationID = cfg.Governance.AutomationID
	}
	ctx = morningtool.WithAccess(ctx, morningtool.Access{
		Subject:         cfg.Subject,
		ExecutionID:     string(run.ID),
		RunID:           run.ID,
		AutomationID:    automationID,
		BotID:           cfg.BotID,
		Trigger:         trig,
		TriggerSnapshot: snap,
		ParentRunID:     run.ID,
		ParentOneOff:    cfg.OneOff,
		Sessions:        cfg.Sessions,
		Management:      true,
	})
	ctx = installRunPermissions(ctx, run, cfg, automationID, trig)
	return model.WithWorkspaceExecution(ctx, model.WorkspaceExecution{RunID: run.ID})
}

func installRunPermissions(ctx context.Context, run execution.Run, cfg model.RunConfig, automationID base.TaskID, trig model.OutboxTrigger) context.Context {
	fromRule := run.AutomationID != "" || cfg.Governance != nil
	if fromRule {
		normalized, err := model.NormalizeChatPermissionMode(cfg.PermissionMode)
		if err != nil {
			normalized = model.ChatPermissionReadOnly
		}
		var trigRef *model.SessionRef
		if trig.ChannelID != "" && trig.SessionID != "" {
			trigRef = &model.SessionRef{ChannelID: base.ChannelID(trig.ChannelID), SessionID: trig.SessionID}
		}
		var policy morningtool.RunPolicy
		if cfg.Governance != nil {
			policy = morningtool.RunPolicyFromGovernance(*cfg.Governance, run.ID, automationID, trigRef)
		} else {
			policy = morningtool.RunPolicy{
				AutomationID:   automationID,
				RunID:          run.ID,
				BotID:          cfg.BotID,
				BotStopEpoch:   cfg.BotStopEpoch,
				HasBot:         cfg.BotID != "",
				TriggerSession: trigRef,
				IsBackground:   true,
			}
		}
		policy.PermissionMode = normalized
		policy.IsBackground = true
		if trig.MessageID != "" {
			policy.TriggerMessageID = trig.MessageID
		}
		if recorder := trialRecorderFrom(ctx); recorder != nil {
			policy.DryRun = true
			policy.DryRunRecorder = recorder
		}
		return morningtool.WithBackgroundGovernance(ctx, policy)
	}
	if cfg.PermissionMode != "" {
		mode := cfg.PermissionMode
		ctx = morningtool.WithChatGovernance(ctx, func(context.Context) string {
			return mode
		}, nil)
	}
	return ctx
}

func (s *Service) loadRecentTriggerMessages(ctx context.Context, cfg model.RunConfig) []model.Message {
	if cfg.RecentMessages <= 0 || s.channels == nil {
		return nil
	}
	trig, _ := outboxTriggerFromConfig(cfg)
	if trig.ChannelID == "" || trig.SessionID == "" {
		return nil
	}
	limit := int(min(cfg.RecentMessages, 200))
	fetchLimit := limit
	if trig.MessageID != "" {
		fetchLimit++
	}
	endAt := cfg.EndAt
	if endAt.IsZero() {
		endAt = time.Now().UTC()
	}
	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	page, err := s.channels.ListMessages(readCtx, base.ChannelID(trig.ChannelID), model.MessageQuery{
		SessionID: trig.SessionID,
		End:       endAt.UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
		Before:    "END",
		Limit:     fetchLimit,
	})
	if err != nil || len(page.Items) == 0 {
		return nil
	}
	out := make([]model.Message, 0, limit)
	for _, m := range page.Items {
		if trig.MessageID != "" && m.ID == trig.MessageID {
			continue
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b model.Message) int {
		if !a.Time.Equal(b.Time) {
			if a.Time.Before(b.Time) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func triggerPayload(cfg model.RunConfig) map[string]any {
	payload := map[string]any{
		"kind": cfg.Origin.Kind,
	}
	if cfg.TriggerMessage != nil {
		payload["message"] = cfg.TriggerMessage
	}
	if cfg.Invocation != nil {
		if cfg.Invocation.Source != nil {
			payload["source"] = cfg.Invocation.Source
		}
		if len(cfg.Invocation.Sources) > 0 {
			payload["sources"] = cfg.Invocation.Sources
		}
		if cfg.Invocation.Sender != nil {
			payload["sender"] = cfg.Invocation.Sender
		}
		if cfg.Invocation.MessageRef != nil {
			payload["messageRef"] = cfg.Invocation.MessageRef
		}
		if cfg.Invocation.Event != nil {
			payload["event"] = cfg.Invocation.Event
		}
		if !cfg.Invocation.ScheduledAt.IsZero() {
			payload["scheduledAt"] = cfg.Invocation.ScheduledAt
		}
		if cfg.Invocation.MaterialWindow != nil {
			payload["materialWindow"] = cfg.Invocation.MaterialWindow
		}
		if len(cfg.Invocation.MatchedTriggers) > 0 {
			payload["matchedTriggers"] = cfg.Invocation.MatchedTriggers
		}
	}
	return payload
}

// executeScript runs a kind="script" automation directly at workflow.Work top level (0 flow slots occupied).
func (s *Service) executeScript(ctx context.Context, run execution.Run, flow *workflow.Flow, cfg model.RunConfig) (workflow.Outcome, error) {
	if s.scripts == nil {
		return workflow.Outcome{}, errors.ErrUnavailable.New("Script runtime is unavailable")
	}
	if err := s.authorize(ctx, cfg.Subject); err != nil {
		return workflow.Outcome{}, err
	}
	ctx = workflow.WithFlow(ctx, flow)
	ctx = actionExecutionContext(ctx, run, cfg)

	snap := cfg.ScriptSnapshot
	if snap == nil || snap.Code == "" {
		resolved, err := s.resolveScriptSource(ctx, *cfg.Action)
		if err != nil {
			return workflow.Outcome{}, err
		}
		snap = &resolved
	}

	env := map[string]any{
		"runID":      string(run.ID),
		"requestID":  string(run.ID),
		"automation": map[string]any{"id": run.AutomationID, "name": cfg.Name},
	}
	if cfg.Invocation != nil {
		env["invocation"] = cfg.Invocation
	}
	if cfg.TriggerMessage != nil {
		env["triggerMessage"] = cfg.TriggerMessage
	}
	envRaw, err := json.Marshal(env)
	if err != nil {
		return workflow.Outcome{}, err
	}

	trig := triggerPayload(cfg)
	if recent := s.loadRecentTriggerMessages(ctx, cfg); len(recent) > 0 {
		trig["recentMessages"] = recent
	}
	var inputRaw jsontext.Value
	if len(cfg.Action.Input) == 0 {
		inputRaw, err = json.Marshal(map[string]any{"trigger": trig})
	} else {
		var obj map[string]jsontext.Value
		if json.Unmarshal(cfg.Action.Input, &obj) == nil && obj != nil {
			if _, exists := obj["trigger"]; !exists {
				trigRaw, tErr := json.Marshal(trig)
				if tErr != nil {
					return workflow.Outcome{}, tErr
				}
				obj["trigger"] = trigRaw
			}
			inputRaw, err = json.Marshal(obj)
		} else {
			inputRaw = cfg.Action.Input
		}
	}
	if err != nil {
		return workflow.Outcome{}, err
	}

	result, err := s.scripts.Run(ctx, runtime.Request{
		RunOwned:        true,
		ReceiptID:       cfg.ScriptReceiptID,
		Filename:        cmp.Or(snap.Filename, "script.ts"),
		Code:            snap.Code,
		Input:           inputRaw,
		EffectiveDigest: snap.Digest,
		Environment:     envRaw,
	})
	collector := model.RunCollectorFrom(ctx)
	return workflow.Outcome{
		Status:       "succeeded",
		Result:       result.Output,
		InsertedRows: collector.InsertedRows(),
		Usage:        collector.Usage(),
		Facts:        marshalRunFacts(collector),
	}, err
}

// executeAgent runs a kind="agent" automation directly at workflow.Work top level (0 flow slots occupied).
func (s *Service) executeAgent(ctx context.Context, run execution.Run, flow *workflow.Flow, cfg model.RunConfig) (workflow.Outcome, error) {
	if s.agents == nil || s.catalog == nil || s.models == nil || s.modelClient == nil {
		return workflow.Outcome{}, errors.ErrUnavailable.New("Agent runtime is unavailable")
	}
	if err := s.authorize(ctx, cfg.Subject); err != nil {
		return workflow.Outcome{}, err
	}
	ctx = workflow.WithFlow(ctx, flow)
	ctx = actionExecutionContext(ctx, run, cfg)

	pluginCfgJSON := ""
	if cfg.Governance != nil && cfg.Governance.OwnerPlugin != "" {
		enterer, ok := s.installed.(PluginAgentEnterer)
		if !ok || enterer == nil {
			return workflow.Outcome{}, errors.ErrUnavailable.New("Plugin execution runtime is unavailable")
		}
		pCtx, cfgText, release, pErr := enterer.EnterPluginAgent(ctx, cfg.Governance.OwnerPlugin)
		if pErr != nil {
			return workflow.Outcome{}, pErr
		}
		defer release()
		ctx = pCtx
		pluginCfgJSON = cfgText
	}

	baseInst := "You are executing a morning background automation. " +
		"Use authorized tools to read messages, query or update Library documents and tables, or draft/send messages as instructed. " +
		"To send or draft replies to chat sessions, invoke outbox.send or outbox.draft; plain assistant text is only stored as the run summary. " +
		"No human user is present to answer questions; ask_user is unavailable. Complete the task and return a concise final summary. " +
		"Mentions in the task text and the Bot SOUL: @[name](workspace://path) is the Library node at /path; @[name](morning://channels/{channelID}/contacts|groups/{sourceID}) is a channel contact or group (use identity.get); @[name](morning://bots/{botID}) is another Bot you can consult with bot.ask. Skills referenced as /<skillID> in the SOUL or the task text are included below."
	var boundBot *model.Bot
	var soulContent string
	if cfg.BotID != "" && s.store != nil {
		if botRow, bErr := s.store.Bot(ctx, cfg.BotID); bErr == nil {
			boundBot = &botRow
			soulContent = s.store.BotSoul(ctx, botRow)
		}
	}
	instructions, err := model.AppendBotPromptSections(ctx, baseInst, boundBot, soulContent, s.lookupSkill, cfg.Action.Prompt)
	if err != nil {
		return workflow.Outcome{}, err
	}
	if capReader, ok := s.catalog.(interface {
		CapabilityMap(context.Context) (model.CapabilityMap, error)
	}); ok {
		if caps, capErr := capReader.CapabilityMap(ctx); capErr == nil && len(caps.MCP) > 0 {
			instructions += formatAgentMCPSection(caps.MCP)
		}
	}

	// Expose the standard discovery/call/execute tool surface; 3-tier background permission guards govern every target.
	var selected []agenttool.ResolvedTool
	var executor agent.Tools = s.catalog
	for _, id := range []string{"search", "call", "execute"} {
		t, err := s.catalog.ResolveDeclaration(ctx, id)
		if err != nil {
			if agenttool.IsPolicyDenial(err) || errors.Is(err, errors.ErrNotFound) {
				continue
			}
			return workflow.Outcome{}, err
		}
		selected = append(selected, t)
	}

	modelRef := strings.TrimSpace(cfg.Action.Model)
	if modelRef == "" && boundBot != nil {
		modelRef = strings.TrimSpace(boundBot.Model)
	}
	resolved, err := s.models.SelectModel(ctx, modelRef, llm.Requirements{Kind: llm.KindLLM, Tools: len(selected) > 0})
	if err != nil {
		return workflow.Outcome{}, err
	}
	resolved = llm.ApplyExecutionPreferences(resolved, llm.ExecutionPreferences{Reasoning: cfg.Action.Reasoning})

	userPrompt := cfg.Action.Prompt
	if pluginCfgJSON != "" {
		userPrompt += "\n\n[plugin config]\n" + pluginCfgJSON
	}
	runCtx := map[string]any{
		"runID": string(run.ID),
	}
	if run.AutomationID != "" {
		runCtx["automationID"] = run.AutomationID
	}
	if strings.TrimSpace(cfg.Name) != "" {
		runCtx["automationName"] = cfg.Name
	}
	if rawRunCtx, mErr := json.Marshal(runCtx); mErr == nil {
		userPrompt += "\n\n[run]\n" + string(rawRunCtx)
	}
	trig := triggerPayload(cfg)
	recent := s.loadRecentTriggerMessages(ctx, cfg)
	if len(trig) > 1 {
		if rawTrig, mErr := json.Marshal(trig); mErr == nil {
			userPrompt += "\n\n[trigger]\n" + string(rawTrig)
		}
	}
	if len(recent) > 0 {
		if rawRecent, mErr := json.Marshal(recent); mErr == nil {
			userPrompt += "\n\n[recent_messages]\n" + string(rawRecent)
		}
	}

	agentLoopSessionID := cfg.AgentLoopSessionID
	if agentLoopSessionID == "" {
		if resolver, ok := s.agents.(agentSessionResolver); ok {
			sid, resolveErr := resolver.ResolveSession(ctx, "", "run", string(run.ID))
			if resolveErr != nil {
				return workflow.Outcome{}, resolveErr
			}
			agentLoopSessionID = sid
		}
	}
	collector := model.RunCollectorFrom(ctx)
	if agentLoopSessionID != "" {
		collector.SetAgentLoopSessionID(agentLoopSessionID)
	}

	cacheKey := cfg.CacheKey
	if cacheKey == "" {
		switch {
		case run.AutomationID != "":
			cacheKey = "automation:" + run.AutomationID
		case agentLoopSessionID != "":
			cacheKey = "agent-session:" + string(agentLoopSessionID)
		default:
			cacheKey = "run:" + string(run.ID)
		}
	}

	req := agent.Request{
		MaxSteps:   cmp.Or(cfg.MaxSteps, cfg.Action.MaxSteps, 32),
		Management: true,
		Tools:      selected,
		Model: llm.Request{
			Model:        resolved,
			Instructions: instructions,
			Messages:     []llm.Message{llm.UserMessage(userPrompt, nil)},
			CacheKey:     cacheKey,
		},
	}
	if s.agentHooks != nil {
		req.Hooks = s.agentHooks(false)
	}
	result, err := s.agents.Run(ctx, agent.Call{
		SessionID: agentLoopSessionID,
		Request:   req,
		Model:     s.modelClient,
		Tools:     executor,
		RunID:     run.ID,
	})
	if agentLoopSessionID == "" && result.SessionID != "" {
		collector.SetAgentLoopSessionID(result.SessionID)
	}
	agentUsage := result.Usage
	if agentUsage == nil {
		agentUsage = result.Response.Usage
	}
	collector.AddUsage(agentUsage)
	totalUsage := collector.Usage()
	if totalUsage == nil {
		totalUsage = agentUsage
	}
	outputs := collector.Outputs()
	insertedRows := collector.InsertedRows()
	raw, encodeErr := json.Marshal(struct {
		Text         string            `json:"text"`
		Steps        int64             `json:"steps"`
		Usage        *llm.Usage        `json:"usage,omitempty"`
		Limitations  []string          `json:"limitations,omitempty"`
		Outputs      []model.RunOutput `json:"outputs,omitempty"`
		InsertedRows int64             `json:"insertedRows,omitzero"`
	}{
		Text:         result.Response.Text,
		Steps:        result.Steps,
		Usage:        totalUsage,
		Limitations:  result.Limitations,
		Outputs:      outputs,
		InsertedRows: insertedRows,
	})
	facts := marshalRunFacts(collector)
	if err != nil {
		return workflow.Outcome{Result: raw, InsertedRows: insertedRows, Usage: totalUsage, Facts: facts}, err
	}
	if encodeErr != nil {
		return workflow.Outcome{}, encodeErr
	}
	status := "succeeded"
	if result.Partial {
		status = "partial"
	}
	return workflow.Outcome{Status: status, Result: raw, InsertedRows: insertedRows, Usage: totalUsage, Facts: facts}, nil
}

func formatAgentMCPSection(servers []model.CapabilityMCP) string {
	if len(servers) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n[available MCP servers]\n")
	b.WriteString("Discover tools with search({domain:\"mcp\"}) or mcp.list, invoke with call or execute (mcp.<slug>.<tool>), and read resources with mcp.resource_list, mcp.resource_templates, or mcp.resource_read when supported.\n")
	for _, srv := range servers {
		label := cmp.Or(srv.Name, srv.Slug)
		fmt.Fprintf(&b, "- MCP %s (mcp.%s.*, %d tools", label, srv.Slug, srv.ToolCount)
		if srv.HasResources {
			b.WriteString(", resources")
		}
		b.WriteByte(')')
		if srv.Summary != "" {
			b.WriteString(": ")
			b.WriteString(srv.Summary)
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}
