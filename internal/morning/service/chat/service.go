// Package chat manages built-in management sessions, using tools to start one-off Runs or configure long-lived Automations.
package chat

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Settings provides the single current Chat configuration.
type Settings interface {
	Get(context.Context, string) (string, error)
	Set(context.Context, string, string, string) error
}

// Accounts checks current principal validity on every execution.
type Accounts interface {
	Get(context.Context, string) (*auth.Principal, error)
}

// DefaultChatTimeoutSeconds is the built-in whole-turn timeout when ChatConfig.TimeoutSeconds is zero.
const DefaultChatTimeoutSeconds int64 = 1800

// Resources resolves shared models, Skills, and tools.
type Resources interface {
	ResolveModel(context.Context, model.ModelSelectOptions) (llm.ResolvedModel, error)
	ValidateModelRef(context.Context, string, string, llm.Requirements) error
	IsResolvedAvailable(context.Context, llm.ResolvedModel, llm.Requirements) (bool, error)
	Skill(context.Context, base.SkillID) (model.Skill, error)
	ResolveTool(context.Context, base.ToolID) (tool.ResolvedTool, error)
}

// Channels provides in-process Channel message normalization without creating network connections to itself.
type Channels interface {
	NormalizeMessage(*model.Message, string) error
}

// Service owns only configuration updates and session acceptance locking; the independent Agent service owns execution lifecycles.
type Service struct {
	store           *db.Store
	settings        Settings
	accounts        Accounts
	resources       Resources
	channels        Channels
	agents          *agent.Service
	model           agent.Model
	tools           *tool.Registry
	catalog         *morningtool.Catalog
	hooks           func(bool) agent.Hooks
	chatDeclaration func(tool.ResolvedTool) (tool.ResolvedTool, error)
	pluginMention   func(context.Context, string) (model.PluginMentionContext, bool, error)
	credentials     Credentials
	events          Events
	// runs rereads persisted executions; wake-up messages do not trust event payload state.
	runs      Runs
	mu        sync.Mutex
	lifecycle chatLifecycle
	// turnsMu protects turns, turnSidecar, and autoTitles.
	turnsMu     sync.Mutex
	turns       map[base.AgentSessionID]*access
	turnSidecar TurnSidecar
	autoTitles  map[string]string
}

// StartOption configures optional per-turn overrides on Start.
type StartOption = model.ChatStartOption

// WithPermissionMode overrides the permission tier for the started Chat turn.
var WithPermissionMode = model.WithChatPermissionMode

// New assembles built-in Chat without creating hidden Automations or dependencies on a default project.
func New(store *db.Store, settings Settings, accounts Accounts, resources Resources, channels Channels, generator agent.Model, tools *tool.Registry, agents *agent.Service, events Events) *Service {
	return &Service{store: store, settings: settings, accounts: accounts, resources: resources, channels: channels, model: generator, tools: tools, agents: agents, events: events}
}

func (s *Service) user(ctx context.Context, subject string) (*auth.Principal, error) {
	u, err := s.accounts.Get(ctx, subject)
	if err != nil {
		return nil, err
	}

	if !u.IsAdmin() {
		return nil, errors.ErrPermissionDenied
	}
	return u, nil
}

// SetCatalog injects the shared discovery and execution boundary before serving calls.
func (s *Service) SetCatalog(c *morningtool.Catalog) { s.catalog = c }

func (s *Service) SetAgentHooks(hooks func(bool) agent.Hooks) { s.hooks = hooks }

// SetPluginChatDeclaration injects the plugin declaration projector before serving Chat.
func (s *Service) SetPluginChatDeclaration(fn func(tool.ResolvedTool) (tool.ResolvedTool, error)) {
	s.chatDeclaration = fn
}

// SetPluginMentionResolver injects the read-only resolver used to expand @[name](morning://plugins/<name>) mentions into turn context.
func (s *Service) SetPluginMentionResolver(fn func(context.Context, string) (model.PluginMentionContext, bool, error)) {
	s.pluginMention = fn
}

// SetCredentials injects the storage that secret question answers are written to before serving Chat.
func (s *Service) SetCredentials(c Credentials) { s.credentials = c }

// Config returns the saved Chat defaults; the first-turn tool declarations are frozen as model.ChatTools.
func (s *Service) Config(ctx context.Context) (model.ChatConfig, error) {
	if s.settings == nil {
		return model.ChatConfig{PermissionMode: model.ChatPermissionStandard}, nil
	}
	raw, err := s.settings.Get(ctx, "chat")
	if errors.Is(err, errors.ErrNotFound) {
		return model.ChatConfig{PermissionMode: model.ChatPermissionStandard}, nil
	}
	if err != nil {
		return model.ChatConfig{}, err
	}
	var cfg model.ChatConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return cfg, errors.ErrInternal.New("Stored chat configuration is invalid")
	}
	mode, err := model.NormalizeChatPermissionMode(cfg.PermissionMode)
	if err != nil {
		return cfg, errors.ErrInternal.New("Stored chat configuration is invalid")
	}
	cfg.PermissionMode = mode
	return cfg, nil
}

type atomicLockHeldKey struct{}

// WithAtomicApprovalLock acquires s.mu before an outer morning.db write transaction begins so atomic
// pending-action approval for chat.session and chat.config follows the global lock order (Service.mu -> morning.db WriteTx).
func (s *Service) WithAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || ctx.Value(atomicLockHeldKey{}) == s {
		return fn(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return fn(context.WithValue(ctx, atomicLockHeldKey{}, s))
}

func (s *Service) lockForMutation(ctx context.Context) func() {
	if ctx.Value(atomicLockHeldKey{}) == s {
		return func() {}
	}
	s.mu.Lock()
	return s.mu.Unlock
}

// UpdateConfig replaces only present top-level fields.
func (s *Service) UpdateConfig(ctx context.Context, subject string, in model.ChatChanges) (model.ChatConfig, error) {
	if _, err := s.user(ctx, subject); err != nil {
		return model.ChatConfig{}, err
	}
	unlock := s.lockForMutation(ctx)
	defer unlock()
	c, err := s.Config(ctx)
	if err != nil {
		return c, err
	}
	if in.ModelID != nil {
		c.ModelID = *in.ModelID
	}
	if in.Reasoning != nil {
		c.Reasoning = *in.Reasoning
	}
	if in.FastMode != nil {
		c.FastMode = *in.FastMode
	}
	if in.PermissionMode != nil {
		mode, err := model.NormalizeChatPermissionMode(*in.PermissionMode)
		if err != nil {
			return c, err
		}
		c.PermissionMode = mode
	}
	if in.RecentMessages != nil {
		c.RecentMessages = *in.RecentMessages
	}
	if in.MaxSteps != nil {
		c.MaxSteps = *in.MaxSteps
	}
	if in.TimeoutSeconds != nil {
		c.TimeoutSeconds = *in.TimeoutSeconds
	}
	if c.RecentMessages < 0 || c.RecentMessages > 10000 || c.MaxSteps < 0 || c.MaxSteps > 100 || c.TimeoutSeconds < 0 || c.TimeoutSeconds > 86400 {
		return c, errors.ErrInvalidArgument
	}
	if err := s.validateModelRef(ctx, c.ModelID, c.Reasoning); err != nil {
		return c, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	return c, s.settings.Set(ctx, "chat", string(raw), "Morning chat defaults")
}

func (s *Service) validateModelRef(ctx context.Context, modelID, reasoning string) error {
	if s.resources == nil {
		if !llm.ValidReasoning(reasoning) {
			return errors.ErrInvalidArgument.New("Reasoning must be empty, off, minimal, low, medium, high, xhigh or max")
		}
		if modelID != "" {
			return errors.ErrUnavailable.New("Model resources are unavailable")
		}
		return nil
	}
	return s.resources.ValidateModelRef(ctx, modelID, reasoning, llm.Requirements{Kind: llm.KindLLM, Tools: true})
}

// CreateSession creates an administrator conversation without a Channel or project.
func (s *Service) CreateSession(ctx context.Context, subject, name string, opts ...model.ChatSessionUpdate) (model.ChatSession, error) {
	var botID, modelID, reasoning string
	var fastMode bool
	for _, opt := range opts {
		if opt.BotID != nil {
			botID = strings.TrimSpace(*opt.BotID)
		}
		if opt.ModelID != nil {
			modelID = *opt.ModelID
		}
		if opt.Reasoning != nil {
			reasoning = *opt.Reasoning
		}
		if opt.FastMode != nil {
			fastMode = *opt.FastMode
		}
	}
	if botID != "" {
		id := base.BotID(botID)
		if err := id.Validate(); err != nil {
			return model.ChatSession{}, err
		}
		if _, err := s.store.Bot(ctx, id); err != nil {
			return model.ChatSession{}, err
		}
	}
	if err := s.validateModelRef(ctx, modelID, reasoning); err != nil {
		return model.ChatSession{}, err
	}
	return s.createSession(ctx, subject, name, botID, "", modelID, reasoning, fastMode)
}

func (s *Service) createSession(ctx context.Context, subject, name, botID, providerID, modelID, reasoning string, fastMode bool) (model.ChatSession, error) {
	if _, err := s.user(ctx, subject); err != nil {
		return model.ChatSession{}, err
	}
	if len([]rune(name)) > 200 {
		return model.ChatSession{}, errors.ErrInvalidArgument
	}
	row := model.ChatSession{
		ID:         string(base.NewBuiltinSessionID()),
		BotID:      botID,
		Name:       strings.TrimSpace(name),
		ProviderID: providerID,
		ModelID:    modelID,
		Reasoning:  reasoning,
		FastMode:   fastMode,
	}
	if err := row.Session().Validate(); err != nil {
		return row, errors.ErrInvalidArgument.New("Invalid chat session")
	}
	return row, s.store.CreateChatSession(ctx, row)
}

func (s *Service) chatSession(ctx context.Context, subject string, ref model.SessionRef) (model.ChatSession, error) {
	if _, err := s.user(ctx, subject); err != nil {
		return model.ChatSession{}, err
	}
	if ref.ChannelID != "" || !base.ValidKey(ref.SessionID) {
		return model.ChatSession{}, errors.ErrInvalidArgument
	}
	return s.store.ChatSession(ctx, ref.SessionID)
}

// Start supplements input from the same principal while active; another principal or a finishing turn returns Conflict without queueing.
// Unavailable models or tools leave no empty session: configuration must resolve before a new session is created.
func (s *Service) Start(ctx context.Context, subject string, ref model.SessionRef, content model.OutboxContentItem, emit func(model.ChatEvent), opts ...StartOption) (model.ChatExecution, error) {
	_, err := s.user(ctx, subject)
	if err != nil {
		return model.ChatExecution{}, err
	}
	if ref.ChannelID != "" {
		return model.ChatExecution{}, errors.ErrInvalidArgument
	}
	var startOpts model.ChatStartOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&startOpts)
		}
	}
	permissionMode := ""
	if startOpts.PermissionMode != "" {
		mode, err := model.NormalizeChatPermissionMode(startOpts.PermissionMode)
		if err != nil {
			return model.ChatExecution{}, err
		}
		permissionMode = mode
	}
	content.Media = normalizeChatMedia(content.Media)
	if err := base.ValidateContent(content.Type, content.Content, content.Media, nil); err != nil || len(content.Content) > 128<<10 {
		return model.ChatExecution{}, errors.ErrInvalidArgument.New("Invalid chat message")
	}
	media, err := json.Marshal(content.Media)
	if err != nil {
		return model.ChatExecution{}, err
	}

	name := ""
	if ref.SessionID != "" {
		session, err := s.chatSession(ctx, subject, ref)
		if err != nil {
			return model.ChatExecution{}, err
		}
		if session.BotID != "" {
			bot, botErr := s.store.Bot(ctx, base.BotID(session.BotID))
			if botErr != nil || !bot.Enabled {
				return model.ChatExecution{}, errors.ErrConflict.New("Bot is disabled.")
			}
		}
		name = session.Name
	}

	m := model.MessageInput{ID: string(base.NewBuiltinMessageID()), ChannelID: ref.ChannelID, SessionID: ref.SessionID, SenderID: string(subject), Type: content.Type, Content: content.Content, Media: media, Time: sqltype.NormalizeTime(time.Now())}
	s.mu.Lock()
	defer s.mu.Unlock()
	if active := s.activeTurn(ref); active != nil {
		from, err := s.userSender(ctx, subject)
		if err != nil {
			return model.ChatExecution{}, err
		}
		if active.cfg.Subject != subject {
			return model.ChatExecution{}, errors.ErrConflict.New("Session is busy with another principal's turn")
		}
		saved, accepted, err := s.steerTurn(ctx, active, from, content, m.ID)
		if err != nil {
			return model.ChatExecution{}, err
		}
		if accepted {
			s.turnsMu.Lock()
			messageID := active.turnID
			s.turnsMu.Unlock()
			return model.ChatExecution{AgentSessionID: active.handle.SessionID, InputEntryID: active.handle.InputEntryID, ChannelID: ref.ChannelID, SessionID: chatSessionRef(active.cfg).SessionID, InputMessageID: saved.ID, InputTime: saved.Time, InputMedia: content.Media, MessageID: messageID}, nil
		}
		return model.ChatExecution{}, errors.ErrConflict.New("No active agent call accepts steering")
	}

	return s.start(ctx, subject, ref, name, &m, emit, "", permissionMode)
}

// activeTurn returns the session's running reply, or nil if absent.
func (s *Service) activeTurn(ref model.SessionRef) *access {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	for _, a := range s.turns {
		if chatSessionRef(a.cfg).ChannelID == ref.ChannelID && chatSessionRef(a.cfg).SessionID == ref.SessionID {
			if s.agents != nil && !s.agents.Active(a.handle.SessionID) {
				delete(s.turns, a.handle.SessionID)
				return nil
			}
			return a
		}
	}
	return nil
}

func (s *Service) activeSessionIDs() map[string]bool {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if len(s.turns) == 0 {
		return nil
	}
	active := make(map[string]bool, len(s.turns))
	for id, a := range s.turns {
		if s.agents != nil && !s.agents.Active(a.handle.SessionID) {
			delete(s.turns, id)
			continue
		}
		ref := chatSessionRef(a.cfg)
		if ref.ChannelID == "" && ref.SessionID != "" {
			active[ref.SessionID] = true
		}
	}
	return active
}

func (s *Service) isSessionRunning(sessionID string) bool {
	return s.activeTurn(model.SessionRef{SessionID: sessionID}) != nil
}

// start freezes one interaction configuration; the caller holds mu, and the Agent service asynchronously owns model execution.
func (s *Service) start(ctx context.Context, subject string, ref model.SessionRef, name string, input *model.MessageInput, emit func(model.ChatEvent), resumeID base.AgentEntryID, permissionMode string) (model.ChatExecution, error) {
	c, err := s.Config(ctx)
	if err != nil {
		return model.ChatExecution{}, err
	}
	pinnedProvider, frozenRaw := "", ""
	effectiveModelRef := c.ModelID
	effectiveReasoning := c.Reasoning
	effectiveFastMode := c.FastMode
	needsSnapshot := false
	var sessionBotID base.BotID
	var sessionBot *model.Bot
	if ref.SessionID != "" {
		session, err := s.store.ChatSession(ctx, ref.SessionID)
		if err != nil {
			return model.ChatExecution{}, err
		}
		sessionBotID = base.BotID(session.BotID)
		if sessionBotID != "" {
			botRow, botErr := s.store.Bot(ctx, sessionBotID)
			if botErr != nil {
				return model.ChatExecution{}, botErr
			}
			if !botRow.Enabled {
				return model.ChatExecution{}, errors.ErrConflict.New("Bot is disabled")
			}
			sessionBot = &botRow
		}
		pinnedProvider, frozenRaw = session.ProviderID, session.FrozenContext
		if session.ModelID == "" {
			effectiveModelRef = c.ModelID
			if sessionBot != nil && strings.TrimSpace(sessionBot.Model) != "" {
				effectiveModelRef = strings.TrimSpace(sessionBot.Model)
			}
			effectiveReasoning = cmp.Or(session.Reasoning, c.Reasoning)
			effectiveFastMode = session.FastMode || c.FastMode
			needsSnapshot = true
		} else {
			effectiveModelRef = session.ModelID
			effectiveReasoning = session.Reasoning
			effectiveFastMode = session.FastMode
		}
	}
	resolved, err := s.resources.ResolveModel(ctx, model.ModelSelectOptions{
		Ref:            effectiveModelRef,
		PinnedProvider: pinnedProvider,
		Needs:          llm.Requirements{Kind: llm.KindLLM, Tools: true},
		Preferences: llm.ExecutionPreferences{
			Reasoning:         effectiveReasoning,
			OverrideReasoning: true,
			Fast:              effectiveFastMode,
		},
	})
	if err != nil {
		return model.ChatExecution{}, err
	}
	if resolved.Info.Kind != llm.KindLLM {
		return model.ChatExecution{}, errors.ErrInvalidArgument.New("Chat requires a generation model")
	}
	var frozen model.ChatFrozenContext
	needsRefresh := frozenRaw == ""
	if !needsRefresh {
		if err := json.Unmarshal([]byte(frozenRaw), &frozen); err != nil {
			return model.ChatExecution{}, errors.ErrInternal.New("Stored chat session context is invalid")
		}
		if frozen.InstructionsVersion != model.ChatInstructionsVersion {
			needsRefresh = true
		}
	}
	u, err := s.user(ctx, subject)
	if err != nil {
		return model.ChatExecution{}, err
	}
	if input.SenderName == "" {
		input.SenderName = u.Subject
	}
	selected := make([]tool.ResolvedTool, 0, len(model.ChatTools))
	for _, id := range model.ChatTools {
		t, err := s.resources.ResolveTool(ctx, id)
		if err != nil {
			return model.ChatExecution{}, err
		}
		selected = append(selected, t)
	}
	snapshotModelID := cmp.Or(effectiveModelRef, resolved.ModelID)
	if ref.SessionID == "" {
		session, err := s.createSession(ctx, subject, "", "", resolved.ProviderID, snapshotModelID, effectiveReasoning, effectiveFastMode)
		if err != nil {
			return model.ChatExecution{}, err
		}
		ref.SessionID, name, input.SessionID = session.ID, session.Name, session.ID
	} else {
		if needsSnapshot && snapshotModelID != "" {
			if err := s.store.UpdateChatSession(ctx, ref.SessionID, model.ChatSessionUpdate{
				ModelID:   &snapshotModelID,
				Reasoning: &effectiveReasoning,
				FastMode:  &effectiveFastMode,
			}); err != nil {
				return model.ChatExecution{}, err
			}
		}
		if resolved.ProviderID != "" && resolved.ProviderID != pinnedProvider {
			if err := s.store.SetChatSessionProvider(ctx, ref.SessionID, resolved.ProviderID); err != nil {
				return model.ChatExecution{}, err
			}
		}
	}
	now := sqltype.NormalizeTime(time.Now())
	effectivePermissionMode := cmp.Or(permissionMode, c.PermissionMode)
	capabilities, err := s.capabilities(ctx, subject, ref.SessionID, sessionBot, effectivePermissionMode)
	if err != nil {
		return model.ChatExecution{}, err
	}
	if needsRefresh {
		instructions := chatInstructions(ref.SessionID, s.builtinMap(), capabilities)
		if sessionBot != nil {
			soulContent := s.store.BotSoul(ctx, *sessionBot)
			instructions += model.BotInstructions(*sessionBot, soulContent)
			instructions, err = s.appendBotSoulSkills(ctx, instructions, soulContent)
			if err != nil {
				return model.ChatExecution{}, err
			}
		}
		frozen = model.ChatFrozenContext{InstructionsVersion: model.ChatInstructionsVersion, Instructions: instructions, Capabilities: capabilities}
		raw, err := json.Marshal(frozen)
		if err != nil {
			return model.ChatExecution{}, err
		}
		if err := s.store.SaveChatSessionFrozenContext(ctx, ref.SessionID, string(raw)); err != nil {
			return model.ChatExecution{}, err
		}
	}
	invokedSkills := ""
	mentionedPlugins := ""
	if resumeID == "" && !isSystemWake(*input) {
		invokedSkills, err = s.expandSkillMentions(ctx, input.Content, frozen.Instructions)
		if err != nil {
			return model.ChatExecution{}, err
		}
		mentionedPlugins, err = s.expandPluginMentions(ctx, input.Content)
		if err != nil {
			return model.ChatExecution{}, err
		}
	}
	turnCtxText := turnContext(now, frozen, capabilities, invokedSkills)
	if mentionedPlugins != "" {
		turnCtxText += "\n\n" + mentionedPluginsHeading + "\n" + mentionedPlugins
	}
	cfg := model.RunConfig{Name: name, Subject: subject, Prompt: frozen.Instructions, TurnContext: turnCtxText, Sessions: []model.SessionRef{ref}, RecentMessages: cmp.Or(c.RecentMessages, 20), EndAt: now, TriggerMessage: input, Model: resolved, Tools: selected, MaxSteps: cmp.Or(c.MaxSteps, 32), TimeoutSeconds: cmp.Or(c.TimeoutSeconds, DefaultChatTimeoutSeconds), PermissionMode: permissionMode}
	if sessionBot != nil {
		cfg.BotID = sessionBotID
		cfg.BotStopEpoch = sessionBot.StopEpoch
		cfg.Governance = &model.RunGovernance{
			BotID:        sessionBot.ID,
			BotStopEpoch: sessionBot.StopEpoch,
			HasBot:       true,
			IsBackground: false,
		}
	}
	if resumeID == "" && !isSystemWake(*input) {
		if _, _, err := s.cancelOrSupersedeBlocking(ctx, ref, blockingCancelOptions{
			policy:        blockingRejectDispatching,
			pendingState:  agentmodel.DeferredStateSuperseded,
			pendingOrigin: "chat_superseded",
		}); err != nil {
			return model.ChatExecution{}, err
		}
	}
	return s.launch(ctx, cfg, emit, resumeID, nil)
}

// Wait waits for this input to complete; HTTP disconnects do not cancel execution.
func (s *Service) Wait(ctx context.Context, sessionID base.AgentSessionID, inputID base.AgentEntryID) error {
	return s.agents.Wait(ctx, agent.Handle{SessionID: sessionID, InputEntryID: inputID})
}
