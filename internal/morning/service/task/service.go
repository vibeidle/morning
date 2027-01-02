// Package task manages background-work configuration and execution admission; execution consumes only Run snapshots.
package task

import (
	"bytes"
	"cmp"
	"context"
	stderrors "errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Accounts reads current authorization; configuration snapshots cannot retain old permissions.
type Accounts interface {
	Get(context.Context, string) (*auth.Principal, error)
}

// Channels supplies current source history without implicitly enabling message archiving.
type Channels interface {
	GetMessage(context.Context, base.ChannelID, string, string) (model.Message, error)
	GetSessionReadOnly(context.Context, base.ChannelID, string) (model.Session, bool, error)
	ListSessions(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error)
	ListMessages(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error)
	Tools(context.Context, base.ChannelID) ([]model.ChannelTool, bool, string, error)
}

// Service admits manual executions and message executions serialized by Automation and session; installed functions own their business behavior.
type Service struct {
	installed InstalledFunctions
	store     *db.Store

	accounts Accounts
	channels Channels
	engine   *workflow.Engine
	records  *workflowdb.Store

	// runTimeoutSeconds is the deployment's total execution limit in seconds; 0 means none,.
	runTimeoutSeconds int64
	mu                sync.Mutex
	scanMu            sync.Mutex
	// active coordinates task starts and configuration changes without holding locks during model or tool execution.
	active        map[base.TaskID]activeRun
	collectorsMu  sync.RWMutex
	collectors    map[base.RunID]*model.RunCollector
	messages      map[messageKey]*messageSlot
	closed        bool
	messageCancel context.CancelFunc
	messageWG     sync.WaitGroup
	publisher     Publisher

	// Open automation runtimes for script and agent actions.
	scripts              ScriptRunner
	catalog              AgentCatalog
	models               ModelSelector
	skills               SkillResolver
	modelClient          AgentModel
	agents               AgentExecutor
	agentHooks           func(bool) AgentHooks
	continueTargetReader ContinueTargetReader
	botStopCascade       func(context.Context, db.BotDisableTxResult) model.BotDisableSummary

	// starting bounds concurrent scheduled/event preparation, at most one per Automation, protected by mu.
	starting map[base.TaskID]bool
	// activeTrials tracks in-flight trial Runs by frozen launch Bot ID so DisableBot cancels by launch identity even after rebinding, protected by mu.
	activeTrials map[base.RunID]base.BotID
	// background owns trigger-preparation work; Close cancels and waits for it.
	backgroundOnce   sync.Once
	backgroundCtx    context.Context
	backgroundCancel context.CancelFunc
	backgroundWG     sync.WaitGroup

	// labelSnapshot caches identity_uri -> label-set in memory for standalone test fallback when labelLookupFn is unset.
	labelSnapshot  atomic.Pointer[map[string]map[string]struct{}]
	labelLookupFn  model.SessionLabelLookup
	sessionTargets *model.SessionTargets

	// skippedEmptyPolls tracks scheduled polling cycles skipped with zero Run creation when all sources confirmed no new messages.
	skippedEmptyPolls    atomic.Int64
	skippedEmptyByRuleMu sync.Mutex
	skippedEmptyByRule   map[base.TaskID]int64

	// beforeStartMessage is an optional test hook invoked after draining pending and before startMessage claims a Run.
	beforeStartMessage func(context.Context, messageKey)
}

// SkippedEmptyPolls returns the total number of scheduled polling cycles skipped because all sources had no new messages.
func (s *Service) SkippedEmptyPolls() int64 {
	if s == nil {
		return 0
	}
	return s.skippedEmptyPolls.Load()
}

// SkippedEmptyPollsFor returns the number of skipped empty scheduled polling cycles for a specific Automation.
func (s *Service) SkippedEmptyPollsFor(id base.TaskID) int64 {
	if s == nil || id == "" {
		return 0
	}
	s.skippedEmptyByRuleMu.Lock()
	defer s.skippedEmptyByRuleMu.Unlock()
	return s.skippedEmptyByRule[id]
}

func (s *Service) recordSkippedEmptyPoll(id base.TaskID) {
	if s == nil {
		return
	}
	s.skippedEmptyPolls.Add(1)
	if id == "" {
		return
	}
	s.skippedEmptyByRuleMu.Lock()
	if s.skippedEmptyByRule == nil {
		s.skippedEmptyByRule = make(map[base.TaskID]int64)
	}
	s.skippedEmptyByRule[id]++
	s.skippedEmptyByRuleMu.Unlock()
}

// SetBotStopCascade wires the bot service's post-commit cancellation cascade for M3 Bot group Detach.
func (s *Service) SetBotStopCascade(fn func(context.Context, db.BotDisableTxResult) model.BotDisableSummary) {
	if s != nil {
		s.botStopCascade = fn
	}
}

// SetLabelLookup injects the shared zero-window unified Labels lookup (owned by entity.Service).
func (s *Service) SetLabelLookup(fn model.SessionLabelLookup) {
	if s != nil {
		s.labelLookupFn = fn
	}
}

// SetSessionTargets injects the shared live-connection SessionTargets arbitrator.
func (s *Service) SetSessionTargets(st *model.SessionTargets) {
	if s != nil {
		s.sessionTargets = st
	}
}

// ReloadLabels refreshes the fallback in-memory identity label snapshot used when no shared Labels lookup is injected.
func (s *Service) ReloadLabels(ctx context.Context) error {
	if s == nil || s.store == nil || s.labelLookupFn != nil {
		return nil
	}
	mappings, err := s.store.LoadAllLabelMappings(ctx)
	if err != nil {
		return err
	}
	s.labelSnapshot.Store(&mappings)
	return nil
}

// InvalidateLabels immediately refreshes the fallback in-memory identity label snapshot after a label mutation.
func (s *Service) InvalidateLabels() {
	if s == nil || s.store == nil || s.labelLookupFn != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.ReloadLabels(ctx); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Failed to refresh task identity label snapshot")
	}
}

// labelLookup returns a pure in-memory SessionLabelLookup without touching storage.
func (s *Service) labelLookup() model.SessionLabelLookup {
	if s == nil {
		return model.MatchLabelSnapshot(nil)
	}
	if s.labelLookupFn != nil {
		return s.labelLookupFn
	}
	snap := s.labelSnapshot.Load()
	if snap == nil {
		return model.MatchLabelSnapshot(nil)
	}
	return model.MatchLabelSnapshot(*snap)
}

type activeRun struct {
	runID base.RunID
}

func (s *Service) registerCollector(runID base.RunID, collector *model.RunCollector) {
	if runID == "" || collector == nil {
		return
	}
	s.collectorsMu.Lock()
	if s.collectors == nil {
		s.collectors = make(map[base.RunID]*model.RunCollector)
	}
	s.collectors[runID] = collector
	s.collectorsMu.Unlock()
}

func (s *Service) unregisterCollector(runID base.RunID) {
	if runID == "" {
		return
	}
	s.collectorsMu.Lock()
	delete(s.collectors, runID)
	s.collectorsMu.Unlock()
}

// ActiveRunOutputs returns a snapshot of committed library outputs for an active (non-terminal) Run.
func (s *Service) ActiveRunOutputs(runID base.RunID) []model.RunOutput {
	if s == nil || runID == "" {
		return nil
	}
	s.collectorsMu.RLock()
	collector := s.collectors[runID]
	s.collectorsMu.RUnlock()
	if collector == nil {
		return nil
	}
	return collector.Outputs()
}

// authorize rechecks the execution principal; incoming source identities never grant management rights.
func (s *Service) authorize(ctx context.Context, subject string) error {
	if subject == "" {
		return errors.ErrUnauthenticated
	}

	principal, err := s.accounts.Get(ctx, subject)
	if err != nil {
		return err
	}

	if !principal.IsAdmin() {
		return errors.ErrPermissionDenied
	}
	return nil
}

type atomicLockHeldKey struct{}

// WithAtomicApprovalLock acquires s.mu before an outer morning.db write transaction begins so atomic
// pending-action approval follows the global lock order (Service.mu -> morning.db WriteTx).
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

func checkReservedPluginDedupKey(dedupKey *string) error {
	if dedupKey == nil {
		return nil
	}
	if strings.HasPrefix(strings.TrimSpace(*dedupKey), model.PluginAutomationDedupPrefix) {
		return errors.ErrPermissionDenied.New(`Automation dedupKey prefix "plugin:" is reserved for plugin-managed automations`)
	}
	return nil
}

func isEnabledOnlyChange(c model.AutomationChanges) bool {
	return c.Enabled != nil &&
		c.BotID == nil &&
		c.PermissionMode == nil &&
		c.RecentMessages == nil &&
		c.DedupKey == nil &&
		c.DebounceSeconds == nil &&
		c.Senders == nil &&
		c.Action == nil &&
		c.Name == nil &&
		c.Trigger == nil &&
		c.Events == nil &&
		c.At == nil &&
		c.EverySeconds == nil &&
		c.Cron == nil &&
		c.SessionRules == nil &&
		c.MessageFilters == nil &&
		c.MCPBindings == nil
}

// Create saves an Automation with a script, agent, or installed function action.
func (s *Service) Create(ctx context.Context, subject string, changes model.AutomationChanges) (model.Automation, error) {
	if err := s.authorize(ctx, subject); err != nil {
		return model.Automation{}, err
	}
	if err := checkReservedPluginDedupKey(changes.DedupKey); err != nil {
		return model.Automation{}, err
	}
	unlock := s.lockForMutation(ctx)
	defer unlock()
	return s.createLocked(ctx, subject, changes)
}

func (s *Service) createLocked(ctx context.Context, subject string, changes model.AutomationChanges) (model.Automation, error) {
	filters, err := sqltype.EncodeJSON([]model.MessageFilter{})
	if err != nil {
		return model.Automation{}, err
	}
	rules, err := sqltype.EncodeJSON([]model.SessionRules{})
	if err != nil {
		return model.Automation{}, err
	}
	mcpBindings, err := sqltype.EncodeJSON([]model.MCPBinding{})
	if err != nil {
		return model.Automation{}, err
	}
	row := model.Automation{
		Events:         sqltype.StringList{},
		Enabled:        true,
		MessageFilters: filters,
		MCPBindings:    mcpBindings,
		ID:             base.NewTaskID(),
		Subject:        subject,
		Trigger:        "manual",
		SessionRules:   rules,
		PermissionMode: model.ChatPermissionStandard,
		RecentMessages: 0,
	}
	if _, err := apply(&row, changes); err != nil {
		return row, err
	}
	if err := s.validate(ctx, &row, nil); err != nil {
		return row, err
	}
	if err := resetSchedule(&row, time.Now()); err != nil {
		return row, err
	}
	err = s.store.CreateAutomation(ctx, &row)
	return row, err
}

// Upsert finds an Automation by non-empty dedupKey (regardless of enabled state), updating it in place,
// defaulting enabled to true unless explicitly set to false, and recomputing NextRunAt; creates a new row if absent.
func (s *Service) Upsert(ctx context.Context, subject string, changes model.AutomationChanges) (model.Automation, error) {
	if err := s.authorize(ctx, subject); err != nil {
		return model.Automation{}, err
	}
	if changes.DedupKey == nil || strings.TrimSpace(*changes.DedupKey) == "" {
		return model.Automation{}, errors.ErrInvalidArgument.New("Upsert requires a non-empty dedupKey")
	}
	dedupKey := strings.TrimSpace(*changes.DedupKey)
	if strings.ContainsRune(dedupKey, 0) {
		return model.Automation{}, errors.ErrInvalidArgument.New("Automation dedupKey cannot contain NUL")
	}
	changes.DedupKey = &dedupKey
	if err := checkReservedPluginDedupKey(changes.DedupKey); err != nil {
		return model.Automation{}, err
	}

	unlock := s.lockForMutation(ctx)
	defer unlock()
	existing, err := s.store.AutomationByDedupKey(ctx, dedupKey)
	if errors.Is(err, errors.ErrNotFound) {
		return s.createLocked(ctx, subject, changes)
	}
	if err != nil {
		return model.Automation{}, err
	}
	if existing.OwnerPlugin != "" {
		return model.Automation{}, errors.ErrPermissionDenied.New("Plugin-managed automations cannot be modified via upsert")
	}
	if changes.Enabled == nil {
		enabled := true
		changes.Enabled = &enabled
	}
	row := existing
	fields, err := apply(&row, changes)
	if err != nil {
		return row, err
	}
	if changes.Trigger != nil && *changes.Trigger != existing.Trigger {
		if row.Trigger != "once" && changes.At == nil && !row.At.IsZero() {
			row.At = time.Time{}
			fields["at"] = row.At
		}
		if row.Trigger != "interval" && changes.EverySeconds == nil && row.EverySeconds != 0 {
			row.EverySeconds = 0
			fields["every_seconds"] = row.EverySeconds
		}
		if row.Trigger != "cron" && changes.Cron == nil && row.Cron != "" {
			row.Cron = ""
			fields["cron"] = row.Cron
		}
		if row.Trigger != "event" && changes.Events == nil && len(row.Events) > 0 {
			row.Events = sqltype.StringList{}
			fields["events"] = row.Events
		}
		if row.Trigger != "message" && changes.DebounceSeconds == nil && row.DebounceSeconds != 0 {
			row.DebounceSeconds = 0
			fields["debounce_seconds"] = row.DebounceSeconds
		}
	}
	if err := s.validate(ctx, &row, &existing); err != nil {
		return row, err
	}
	if _, ok := fields["session_rules"]; ok {
		fields["session_rules"] = row.SessionRules
	}
	if _, ok := fields["senders"]; ok {
		fields["senders"] = row.Senders
	}
	if _, ok := fields["action"]; ok {
		fields["action"] = row.Action
	}
	if _, ok := fields["message_filters"]; ok || !bytes.Equal(bytes.TrimSpace(existing.MessageFilters.Bytes()), bytes.TrimSpace(row.MessageFilters.Bytes())) {
		fields["message_filters"] = row.MessageFilters
	}
	if _, ok := fields["permission_mode"]; ok {
		fields["permission_mode"] = row.PermissionMode
	}
	if _, ok := fields["mcp_bindings"]; ok {
		fields["mcp_bindings"] = row.MCPBindings
	}
	if !row.At.Equal(existing.At) {
		row.OnceConsumedAt = nil
	}
	if err := resetSchedule(&row, time.Now()); err != nil {
		return row, err
	}
	fields["next_run_at"], fields["schedule_error"], fields["once_consumed_at"] = row.NextRunAt, row.ScheduleError, row.OnceConsumedAt
	if err := s.store.UpdateAutomation(ctx, row.ID, fields); err != nil {
		return row, err
	}
	return s.Get(ctx, subject, row.ID)
}

// Get reads current task configuration.
func (s *Service) Get(ctx context.Context, subject string, id base.TaskID) (model.Automation, error) {
	if err := id.Validate(); err != nil {
		return model.Automation{}, err
	}
	row, err := s.store.Automation(ctx, id)
	if err != nil {
		return row, err
	}
	if err := s.authorize(ctx, subject); err != nil {
		return row, err
	}
	err = s.presentTargets(ctx, &row)
	return row, err
}

// List queries instance Automations by stable ID.
func (s *Service) List(ctx context.Context, subject string, page model.Page) ([]model.Automation, error) {
	if err := s.authorize(ctx, subject); err != nil {
		return nil, err
	}
	if page.After != "" {
		if err := base.TaskID(page.After).Validate(); err != nil {
			return nil, err
		}
	}
	rows, err := s.store.Automations(ctx, page)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if err := s.presentTargets(ctx, &rows[i]); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// Update changes supplied fields in place without affecting launched Runs.
func (s *Service) Update(ctx context.Context, subject string, id base.TaskID, changes model.AutomationChanges) (model.Automation, error) {
	if err := id.Validate(); err != nil {
		return model.Automation{}, err
	}
	if err := checkReservedPluginDedupKey(changes.DedupKey); err != nil {
		return model.Automation{}, err
	}
	unlock := s.lockForMutation(ctx)
	defer unlock()
	row, err := s.store.Automation(ctx, id)
	if err != nil {
		return row, err
	}
	if err := s.authorize(ctx, subject); err != nil {
		return row, err
	}
	if row.OwnerPlugin != "" {
		if changes.MCPBindings != nil {
			return row, errors.ErrInvalidArgument.New("Plugin-managed automations cannot bind MCP servers")
		}
		if !isEnabledOnlyChange(changes) {
			return row, errors.ErrPermissionDenied.New("Plugin-managed automations only allow toggling enabled")
		}
		if row.Enabled == *changes.Enabled {
			err = s.presentTargets(ctx, &row)
			return row, err
		}
		row.Enabled = *changes.Enabled
		if err := resetSchedule(&row, time.Now()); err != nil {
			return row, err
		}
		fields := map[string]any{
			"enabled":          row.Enabled,
			"next_run_at":      row.NextRunAt,
			"schedule_error":   row.ScheduleError,
			"once_consumed_at": row.OnceConsumedAt,
		}
		if err := s.store.UpdateAutomation(ctx, id, fields); err != nil {
			return row, err
		}
		return s.Get(ctx, subject, id)
	}
	original := row
	fields, err := apply(&row, changes)
	if err != nil {
		return row, err
	}
	if len(fields) == 0 {
		return row, errors.ErrInvalidArgument.New("No task fields to update")
	}
	if err := s.validate(ctx, &row, &original); err != nil {
		return row, err
	}
	if _, ok := fields["session_rules"]; ok {
		fields["session_rules"] = row.SessionRules
	}
	if _, ok := fields["senders"]; ok {
		fields["senders"] = row.Senders
	}
	if _, ok := fields["action"]; ok {
		fields["action"] = row.Action
	}
	if _, ok := fields["message_filters"]; ok || !bytes.Equal(bytes.TrimSpace(original.MessageFilters.Bytes()), bytes.TrimSpace(row.MessageFilters.Bytes())) {
		fields["message_filters"] = row.MessageFilters
	}
	if _, ok := fields["permission_mode"]; ok {
		fields["permission_mode"] = row.PermissionMode
	}
	if _, ok := fields["mcp_bindings"]; ok {
		fields["mcp_bindings"] = row.MCPBindings
	}
	if scheduleChanged(changes) {
		if changes.At != nil && !row.At.Equal(original.At) {
			row.OnceConsumedAt = nil
		}
		if err := resetSchedule(&row, time.Now()); err != nil {
			return row, err
		}
		fields["next_run_at"], fields["schedule_error"], fields["once_consumed_at"] = row.NextRunAt, row.ScheduleError, row.OnceConsumedAt
	}
	if err := s.store.UpdateAutomation(ctx, id, fields); err != nil {
		return row, err
	}
	return s.Get(ctx, subject, id)
}

// Sessions returns recorded pending messages, budgets, and skip counts for this Automation, excluding sessions never triggered.
func (s *Service) Sessions(ctx context.Context, subject string, id base.TaskID) ([]model.AutomationSessionState, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	_, err := s.store.Automation(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.authorize(ctx, subject); err != nil {
		return nil, err
	}
	return s.store.AutomationSessionStates(ctx, id)
}

// SessionStates returns all matching Automation session states: pending, budget, and skips.
// Read-only; the HTTP entry checks session-read permission by source Channel, and this method also validates identifier form.
func (s *Service) SessionStates(ctx context.Context, channelID base.ChannelID, sessionID string) ([]model.AutomationSessionState, error) {
	if err := channelID.Validate(); err != nil {
		return nil, err
	}
	if !base.ValidKey(sessionID) {
		return nil, errors.ErrInvalidArgument.New("Session ID is required")
	}
	return s.store.AutomationSessionStatesBySession(ctx, channelID, sessionID)
}

// Delete removes task configuration; in-flight executions keep using their snapshots.
func (s *Service) Delete(ctx context.Context, subject string, id base.TaskID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	unlock := s.lockForMutation(ctx)
	defer unlock()
	row, err := s.store.Automation(ctx, id)
	if err != nil {
		return err
	}
	if err := s.authorize(ctx, subject); err != nil {
		return err
	}
	if row.OwnerPlugin != "" {
		return errors.ErrPermissionDenied.New("Plugin-managed automations cannot be deleted directly")
	}
	return s.store.DeleteAutomation(ctx, id)
}

func apply(row *model.Automation, c model.AutomationChanges) (map[string]any, error) {
	fields := map[string]any{}
	if c.BotID != nil {
		row.BotID = base.BotID(strings.TrimSpace(string(*c.BotID)))
		fields["bot_id"] = row.BotID
	}
	if c.PermissionMode != nil {
		row.PermissionMode = strings.TrimSpace(*c.PermissionMode)
		fields["permission_mode"] = row.PermissionMode
	}
	if c.RecentMessages != nil {
		row.RecentMessages = *c.RecentMessages
		fields["recent_messages"] = row.RecentMessages
	}
	if c.DedupKey != nil {
		row.DedupKey = strings.TrimSpace(*c.DedupKey)
		fields["dedup_key"] = row.DedupKey
	}
	if c.DebounceSeconds != nil {
		row.DebounceSeconds = *c.DebounceSeconds
		fields["debounce_seconds"] = row.DebounceSeconds
	}
	if c.Senders != nil {
		value, err := sqltype.EncodeJSON(*c.Senders)
		if err != nil {
			return nil, err
		}
		row.Senders = value
		fields["senders"] = value
	}
	if c.Action != nil {
		value, err := sqltype.EncodeJSON(*c.Action)
		if err != nil {
			return nil, err
		}
		row.Action = value
		fields["action"] = value
	}
	if c.Enabled != nil {
		row.Enabled = *c.Enabled
		fields["enabled"] = row.Enabled
	}
	if c.MessageFilters != nil {
		v, err := sqltype.EncodeJSON(*c.MessageFilters)
		if err != nil {
			return nil, err
		}
		row.MessageFilters = v
		fields["message_filters"] = v
	}
	if c.Name != nil {
		row.Name = *c.Name
		fields["name"] = row.Name
	}
	if c.Trigger != nil {
		row.Trigger = *c.Trigger
		fields["trigger"] = row.Trigger
	}
	if c.Events != nil {
		row.Events = sqltype.StringList(slices.Clone(*c.Events))
		fields["events"] = row.Events
	}
	if c.At != nil {
		row.At = sqltype.NormalizeTime(*c.At)
		fields["at"] = row.At
	}
	if c.EverySeconds != nil {
		row.EverySeconds = *c.EverySeconds
		fields["every_seconds"] = row.EverySeconds
	}
	if c.Cron != nil {
		row.Cron = *c.Cron
		fields["cron"] = row.Cron
	}
	if c.SessionRules != nil {
		value, err := sqltype.EncodeJSON(*c.SessionRules)
		if err != nil {
			return nil, err
		}
		row.SessionRules = value
		fields["session_rules"] = value
	}
	if c.MCPBindings != nil {
		normalized, err := model.NormalizeMCPBindings(*c.MCPBindings)
		if err != nil {
			return nil, err
		}
		value, err := sqltype.EncodeJSON(normalized)
		if err != nil {
			return nil, err
		}
		row.MCPBindings = value
		fields["mcp_bindings"] = value
	}
	return fields, nil
}

func (s *Service) validate(ctx context.Context, row *model.Automation, original *model.Automation) error {
	if err := s.bindAction(ctx, row, original); err != nil {
		return err
	}
	if strings.TrimSpace(row.Name) == "" {
		return errors.ErrInvalidArgument.New("Automation name is required")
	}
	for _, v := range []string{row.Name, row.DedupKey} {
		if strings.ContainsRune(v, 0) {
			return errors.ErrInvalidArgument.New("Automation text cannot contain NUL")
		}
	}
	if row.DebounceSeconds < 0 {
		return errors.ErrInvalidArgument.New("Automation debounceSeconds cannot be negative")
	}
	if row.Trigger != "message" && row.DebounceSeconds > 0 {
		return errors.ErrInvalidArgument.New("Automation debounceSeconds requires a message trigger")
	}
	if err := validateSchedule(*row); err != nil {
		return err
	}
	if err := s.validateMessageOptions(ctx, row); err != nil {
		return err
	}
	if err := s.validateGovernanceOptions(ctx, row); err != nil {
		return err
	}
	rules, err := row.SessionRules.Decode[[]model.SessionRules]()
	if err != nil || rules == nil {
		return errors.ErrInvalidArgument.New("Automation session rules must be an array")
	}
	if row.Trigger == "message" && len(rules) == 0 {
		return errors.ErrInvalidArgument.New("Message tasks require session rules")
	}
	for i, rule := range rules {
		if !slices.Contains([]string{"", "exclude", "include", "only"}, rule.Self) {
			return errors.ErrInvalidArgument.New("Source self selection must be exclude, include or only")
		}
		if (rule.Self == "include" || rule.Self == "only") && len(rule.SessionIDs) == 0 {
			return errors.ErrInvalidArgument.New("Including self requires an explicit session binding")
		}
		if err := rule.ChannelID.Validate(); err != nil {
			return err
		}
		_, err := s.store.Channel(ctx, string(rule.ChannelID))
		if err != nil {
			return err
		}

		if rule.SessionIDs == nil {
			rules[i].SessionIDs = []string{}
		}
		for _, id := range rule.SessionIDs {
			if !base.ValidKey(id) {
				return errors.ErrInvalidArgument.New("Session IDs must be nonempty source identifiers")
			}
		}
		if len(rule.Labels) > 0 {
			normLabels, err := model.NormalizeIdentityLabels(rule.Labels)
			if err != nil {
				return err
			}
			rules[i].Labels = normLabels
		}
	}
	row.SessionRules, err = sqltype.EncodeJSON(rules)
	if err != nil {
		return err
	}
	return nil
}

// Start freezes current configuration and returns a Run immediately without waiting for the model.
func (s *Service) Start(ctx context.Context, subject string, id base.TaskID) (execution.Run, error) {
	if err := id.Validate(); err != nil {
		return execution.Run{}, err
	}
	row, err := s.store.Automation(ctx, id)
	if err != nil {
		return execution.Run{}, err
	}
	if err := s.authorize(ctx, subject); err != nil {
		return execution.Run{}, err
	}
	if row.Trigger == "message" || row.Trigger == "event" {
		return execution.Run{}, errors.ErrInvalidArgument.New("Message and event automations cannot be started manually without a trigger; use trial instead")
	}
	if row.BotID != "" {
		bot, botErr := s.store.Bot(ctx, row.BotID)
		if botErr != nil {
			if errors.Is(botErr, errors.ErrNotFound) {
				return execution.Run{}, errors.ErrConflict.New("Bot is unavailable")
			}
			return execution.Run{}, botErr
		}
		if !bot.Enabled {
			return execution.Run{}, errors.ErrConflict.New("Bot is disabled")
		}
	}
	return s.admitManual(ctx, row)
}

// startTriggered registers only bounded preparation so source enumeration cannot block the scheduling loop; actual admission reuses startAt occupancy and engine capacity.
func (s *Service) startTriggered(ctx context.Context, id base.TaskID, scheduled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.ErrUnavailable.New("Automation service is closed")
	}
	if s.starting[id] {
		return errors.ErrConflict.New("Automation is already preparing")
	}
	if len(s.starting) >= maxConcurrentPreparations {
		return errors.ErrUnavailable.New("Automation preparation capacity is full")
	}
	if s.starting == nil {
		s.starting = make(map[base.TaskID]bool)
	}
	s.starting[id] = true
	s.backgroundOnce.Do(func() {
		s.backgroundCtx, s.backgroundCancel = context.WithCancel(context.Background())
	})
	prepare, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.backgroundCtx, cancel)
	cutoff := sqltype.NormalizeTime(time.Now())
	s.backgroundWG.Go(func() {
		defer func() {
			stop()
			cancel()
			s.mu.Lock()
			delete(s.starting, id)
			s.mu.Unlock()
		}()
		if _, err := s.startAt(prepare, id, scheduled, cutoff); err != nil && prepare.Err() == nil {
			xlog.WithError(zerolog.Ctx(prepare).Warn().Str("automationID", string(id)), err).Msg("Triggered automation could not start")
		}
	})
	return nil
}

// startAt rechecks the Automation before admission so deletion during preparation cannot start a Run; it does not refresh the prepared snapshot.
func (s *Service) startAt(ctx context.Context, id base.TaskID, scheduled bool, cutoff time.Time) (result execution.Run, workErr error) {
	if err := id.Validate(); err != nil {
		return result, err
	}
	if scheduled {
		defer func() {
			if workErr != nil && ctx.Err() == nil {
				s.mu.Lock()
				defer s.mu.Unlock()
				_, err := s.store.Automation(ctx, id)
				if errors.Is(err, errors.ErrNotFound) {
					return
				}
				if err != nil {
					workErr = stderrors.Join(workErr, err)
					return
				}
				reason := cmp.Or(errors.Describe(workErr).Detail, errors.Describe(workErr).Message)
				if err := s.store.UpdateAutomation(ctx, id, map[string]any{"schedule_error": reason}); err != nil && !errors.Is(err, errors.ErrNotFound) {
					workErr = stderrors.Join(workErr, err)
				}
			}
		}()
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return result, errors.ErrUnavailable.New("Automation service is closed")
	}
	row, err := s.store.Automation(ctx, id)
	if err != nil {
		s.mu.Unlock()
		return result, err
	}
	scheduledAt := row.NextRunAt
	deferOnceConsume := scheduled && row.Trigger == "once"
	effective, stopEpoch, effErr := s.store.AutomationEffectiveState(ctx, row)
	if effErr != nil {
		s.mu.Unlock()
		return result, effErr
	}
	if scheduled {
		if !effective || row.NextRunAt.IsZero() || row.NextRunAt.After(cutoff) {
			s.mu.Unlock()
			return result, nil
		}
		if !deferOnceConsume {
			s.mu.Unlock()
			return s.enqueueScheduledCycle(ctx, row, scheduledAt, cutoff, stopEpoch)
		}
	}
	if active, busy := s.active[id]; busy {
		if active.runID != "" && !s.engine.Active(active.runID) {
			delete(s.active, id)
		} else {
			s.mu.Unlock()
			return execution.Run{}, errors.ErrConflict.New("Automation is already running")
		}
	}
	if s.messageBusy(id) {
		s.mu.Unlock()
		return execution.Run{}, errors.ErrConflict.New("Automation is already running")
	}
	running, err := s.records.HasRunningRun(ctx, string(id))
	if err != nil {
		s.mu.Unlock()
		return execution.Run{}, err
	}
	if running {
		s.mu.Unlock()
		return execution.Run{}, errors.ErrConflict.New("Automation is already running")
	}
	s.active[id] = activeRun{}
	s.mu.Unlock()
	accepted := false
	defer func() {
		if !accepted {
			s.mu.Lock()
			delete(s.active, id)
			s.mu.Unlock()
		}
	}()
	// Preparation resolves installed snapshots and source rules; its time still counts toward the total budget.
	// Automations no longer store execution deadlines; all use deployment defaults, with 0 meaning none.
	var deadline time.Time
	if s.runTimeoutSeconds > 0 {
		deadline = cutoff.Add(time.Duration(s.runTimeoutSeconds) * time.Second)
	}
	prepare, stop := context.WithCancel(ctx)
	if !deadline.IsZero() {
		prepare, stop = context.WithDeadline(ctx, deadline)
	}
	defer stop()
	cfg, err := s.snapshot(prepare, row, cutoff, nil)
	if err != nil {
		return execution.Run{}, err
	}
	cfg.BotID = row.BotID
	cfg.BotStopEpoch = stopEpoch
	cfg.Origin = startOrigin(ctx, row, scheduled)
	if scheduled {
		cfg.Invocation.ScheduledAt = scheduledAt
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.store.Automation(ctx, id)
	if err != nil {
		return execution.Run{}, err
	}
	currentEffective, currentEpoch, effErr := s.store.AutomationEffectiveState(ctx, current)
	if effErr != nil {
		return execution.Run{}, effErr
	}
	if scheduled && (!currentEffective || (current.BotID != "" && currentEpoch != stopEpoch)) {
		return execution.Run{}, nil
	}
	if deferOnceConsume && (current.Trigger != "once" || !currentEffective || current.NextRunAt.IsZero() || current.NextRunAt.After(cutoff)) {
		return execution.Run{}, nil
	}
	var hooks []db.ImmediateHook
	if deferOnceConsume {
		hooks = append(hooks, func(_ context.Context, tx *db.ImmediateTx) error {
			return tx.ConsumeOnceSchedule(id, cutoff)
		})
	}
	onFinished := func(finishCtx context.Context, finished execution.Run) error {
		defer func() { s.mu.Lock(); delete(s.active, id); s.mu.Unlock() }()
		if scheduled && finished.Status == "succeeded" {
			writeCtx, cancel := context.WithTimeout(finishCtx, messageFinishTimeout)
			defer cancel()
			if wmErr := s.commitRunWatermarks(writeCtx, finished); wmErr != nil {
				xlog.WithError(zerolog.Ctx(finishCtx).Warn().Str("runID", string(finished.ID)), wmErr).Msg("Scheduled automation watermark could not be advanced")
			}
		}
		return nil
	}
	run, _, err := s.startImmediate(ctx, row, cfg, execution.Run{MaxParallel: int(cfg.MaxParallel), DeadlineAt: deadline}, s.execute, onFinished, true, hooks...)
	if err != nil {
		return run, err
	}
	s.active[id] = activeRun{runID: run.ID}
	accepted = true
	return run, nil
}

// hasActiveOrQueuedRuleRun reports whether the given Automation already has an in-flight, claimed, or queued Run.
func (s *Service) hasActiveOrQueuedRuleRun(ctx context.Context, id base.TaskID) (bool, error) {
	s.mu.Lock()
	if active, busy := s.active[id]; busy {
		if active.runID != "" && !s.engine.Active(active.runID) {
			delete(s.active, id)
		} else {
			s.mu.Unlock()
			return true, nil
		}
	}
	if s.messageBusy(id) {
		s.mu.Unlock()
		return true, nil
	}
	s.mu.Unlock()
	if running, err := s.records.HasRunningRun(ctx, string(id)); err != nil || running {
		return running, err
	}
	return s.store.HasActiveLaneAssignment(ctx, string(id))
}

func (s *Service) clearPendingWindowStarts(ctx context.Context, automationID base.TaskID, refs []model.SessionRef) {
	if s.store == nil || automationID == "" {
		return
	}
	for _, ref := range refs {
		if err := s.store.ClearAutomationSessionPendingWindowStart(ctx, automationID, ref.ChannelID, ref.SessionID); err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(automationID)).Str("sessionID", ref.SessionID), err).Msg("Failed to clear pending polling window start")
		}
	}
}

type scheduleProbeOutcome int

var errScheduleStaleReload = stderrors.New("plugin automation changed or removed during reload")

const (
	scheduleProbeReady scheduleProbeOutcome = iota
	scheduleProbeSkipEmpty
	scheduleProbeSkipConfig
	scheduleProbeStop
	scheduleProbeRetryError
)

type scheduleProbeDecision struct {
	outcome             scheduleProbeOutcome
	err                 error
	skipReason          string
	cfg                 model.RunConfig
	rawCfg              sqltype.JSON
	scanWindowRaw       sqltype.JSON
	clearedPending      []model.SessionRef
	pendingWindowStarts []db.PendingWindowStartEntry
}

// evaluateScheduleProbe runs the shared scheduled incremental probe pipeline outside s.mu:
// bounded preparation deadline (optionally skipping already-expired deadlines on deferred scans),
// snapshotWithScheduleProbe, skipEmpty / retryError classification (persisting pending_window_start
// on all-error probes), and freezing RunConfig + scanWindow JSON for ready runs.
func (s *Service) evaluateScheduleProbe(
	ctx context.Context,
	row model.Automation,
	scheduledAt, cutoff time.Time,
	stopEpoch int64,
	skipExpiredDeadline bool,
) (scheduleProbeDecision, error) {
	var deadline time.Time
	if s.runTimeoutSeconds > 0 {
		deadline = cutoff.Add(time.Duration(s.runTimeoutSeconds) * time.Second)
	}
	prepare, stop := context.WithCancel(ctx)
	if !deadline.IsZero() && (!skipExpiredDeadline || deadline.After(time.Now())) {
		prepare, stop = context.WithDeadline(ctx, deadline)
	}
	defer stop()

	cfg, probe, err := s.snapshotWithScheduleProbe(prepare, row, cutoff, nil, true)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) || stderrors.Is(err, errScheduleStaleReload) {
			return scheduleProbeDecision{
				outcome: scheduleProbeStop,
			}, nil
		}
		if errors.Is(err, model.ErrPluginAutomationSkipped) {
			reason := cmp.Or(errors.Describe(err).Detail, errors.Describe(err).Message)
			return scheduleProbeDecision{
				outcome:    scheduleProbeSkipConfig,
				skipReason: reason,
			}, nil
		}
		if ctx.Err() == nil && (errors.Is(err, errors.ErrUpstream) || errors.Is(err, errors.ErrUpstreamTimeout) || errors.Is(err, errors.ErrUnavailable)) {
			return scheduleProbeDecision{
				outcome: scheduleProbeRetryError,
				err:     err,
			}, nil
		}
		return scheduleProbeDecision{}, err
	}
	if probe.probedCount > 0 && probe.newCount == 0 {
		if probe.errCount == 0 {
			return scheduleProbeDecision{
				outcome:        scheduleProbeSkipEmpty,
				clearedPending: probe.clearedPending,
			}, nil
		}
		if len(probe.pendingWindowStarts) > 0 && s.store != nil {
			if recErr := s.store.RecordAutomationSessionPendingWindowStarts(ctx, row.ID, probe.pendingWindowStarts); recErr != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(row.ID)), recErr).Msg("Failed to persist pending polling window starts after schedule probe error")
			}
		}
		return scheduleProbeDecision{
			outcome: scheduleProbeRetryError,
			err:     probe.firstErr,
		}, nil
	}

	cfg.BotID = row.BotID
	cfg.BotStopEpoch = stopEpoch
	cfg.Origin = startOrigin(ctx, row, true)
	if cfg.Invocation != nil {
		cfg.Invocation.ScheduledAt = scheduledAt
	}
	rawCfg, err := sqltype.EncodeJSON(cfg)
	if err != nil {
		return scheduleProbeDecision{}, err
	}
	var scanWindowRaw sqltype.JSON
	if len(probe.scanWindow) > 0 {
		scanWindowRaw, err = sqltype.EncodeJSON(probe.scanWindow)
		if err != nil {
			return scheduleProbeDecision{}, err
		}
	}
	return scheduleProbeDecision{
		outcome:             scheduleProbeReady,
		cfg:                 cfg,
		rawCfg:              rawCfg,
		scanWindowRaw:       scanWindowRaw,
		clearedPending:      probe.clearedPending,
		pendingWindowStarts: probe.pendingWindowStarts,
	}, nil
}

// enqueueScheduledCycle prepares a due cron/interval snapshot outside locks, then atomically advances next_run_at
// and inserts a unique durable run_assignment in one morning.db transaction before attempting background lane dispatch.
// When all probed sources confirm zero new messages with zero errors, it atomically advances next_run_at and skips creating a Run.
// When the same rule already has an in-flight or queued Run, it defers incremental probing (deferred_scan=true, scan_window_json=NULL)
// until the prior Run finishes and commits its watermarks.
func (s *Service) enqueueScheduledCycle(ctx context.Context, row model.Automation, scheduledAt, cutoff time.Time, stopEpoch int64) (execution.Run, error) {
	nextRow := row
	if err := advanceSchedule(&nextRow, cutoff); err != nil {
		return execution.Run{}, err
	}
	busy, err := s.hasActiveOrQueuedRuleRun(ctx, row.ID)
	if err != nil {
		return execution.Run{}, err
	}
	if busy {
		if row.OwnerPlugin != "" {
			resolvedRow, rErr := s.resolvePluginAutomation(ctx, row)
			if rErr != nil {
				if errors.Is(rErr, errors.ErrNotFound) {
					return execution.Run{}, nil
				}
				if errors.Is(rErr, model.ErrPluginAutomationSkipped) {
					reason := cmp.Or(errors.Describe(rErr).Detail, errors.Describe(rErr).Message)
					_, skipErr := s.store.SkipScheduledCycle(ctx, row.ID, row.BotID, scheduledAt, nextRow.NextRunAt, stopEpoch, reason)
					return execution.Run{}, skipErr
				}
				return execution.Run{}, rErr
			}
			if !resolvedRow.Enabled || (resolvedRow.Trigger != "cron" && resolvedRow.Trigger != "interval") || resolvedRow.Trigger != row.Trigger || !resolvedRow.NextRunAt.Equal(scheduledAt) {
				return execution.Run{}, nil
			}
			row = resolvedRow
		}
		deferredCfg := model.RunConfig{
			Name:         row.Name,
			Subject:      row.Subject,
			BotID:        row.BotID,
			BotStopEpoch: stopEpoch,
			EndAt:        cutoff,
			Origin:       startOrigin(ctx, row, true),
			Invocation: &model.InvocationInput{
				AutomationID: row.ID,
				ScheduledAt:  scheduledAt,
			},
		}
		rawDeferredCfg, encErr := sqltype.EncodeJSON(deferredCfg)
		if encErr != nil {
			return execution.Run{}, encErr
		}
		assignment, enqueued, enqErr := s.store.EnqueueScheduledRun(
			ctx,
			row.ID,
			scheduledAt,
			nextRow.NextRunAt,
			stopEpoch,
			model.RunAssignment{
				ID:            base.NewRunID(),
				AutomationID:  row.ID,
				BotID:         string(row.BotID),
				BotStopEpoch:  stopEpoch,
				PriorityClass: model.PriorityBackground,
				Lane:          string(row.ID),
				Subject:       row.Subject,
				OriginKind:    deferredCfg.Origin.Kind,
				Config:        rawDeferredCfg,
				DeferredScan:  true,
			},
			nil,
		)
		if enqErr != nil || !enqueued {
			return execution.Run{}, enqErr
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed {
			return assignment.Run(), nil
		}
		run, dispatchErr := s.dispatchLane(ctx, string(row.ID))
		if dispatchErr != nil {
			xlog.WithError(zerolog.Ctx(ctx).Error(), dispatchErr).Str("runID", string(assignment.ID)).Msg("Dispatch of deferred scheduled Run failed")
		}
		if run.ID == assignment.ID {
			return run, nil
		}
		return assignment.Run(), nil
	}

	if err := s.reconcileAutomationWatermarks(ctx, row.ID); err != nil {
		return execution.Run{}, err
	}
	decision, err := s.evaluateScheduleProbe(ctx, row, scheduledAt, cutoff, stopEpoch, false)
	if err != nil {
		return execution.Run{}, err
	}
	switch decision.outcome {
	case scheduleProbeSkipEmpty:
		advanced, skipErr := s.store.SkipEmptyScheduledCycle(ctx, row.ID, row.BotID, scheduledAt, nextRow.NextRunAt, stopEpoch)
		if skipErr != nil {
			return execution.Run{}, skipErr
		}
		if advanced {
			s.clearPendingWindowStarts(ctx, row.ID, decision.clearedPending)
			s.recordSkippedEmptyPoll(row.ID)
		}
		return execution.Run{}, nil
	case scheduleProbeSkipConfig:
		_, skipErr := s.store.SkipScheduledCycle(ctx, row.ID, row.BotID, scheduledAt, nextRow.NextRunAt, stopEpoch, decision.skipReason)
		if skipErr != nil {
			return execution.Run{}, skipErr
		}
		return execution.Run{}, nil
	case scheduleProbeStop:
		return execution.Run{}, nil
	case scheduleProbeRetryError:
		return execution.Run{}, decision.err
	}
	assignment, enqueued, err := s.store.EnqueueScheduledRun(
		ctx,
		row.ID,
		scheduledAt,
		nextRow.NextRunAt,
		stopEpoch,
		model.RunAssignment{
			ID:             base.NewRunID(),
			AutomationID:   row.ID,
			BotID:          string(decision.cfg.BotID),
			BotStopEpoch:   stopEpoch,
			PriorityClass:  model.PriorityBackground,
			Lane:           string(row.ID),
			Subject:        decision.cfg.Subject,
			OriginKind:     decision.cfg.Origin.Kind,
			Config:         decision.rawCfg,
			ScanWindowJSON: decision.scanWindowRaw,
		},
		s.bindDestinations,
		decision.pendingWindowStarts...,
	)
	if err != nil || !enqueued {
		return execution.Run{}, err
	}
	s.clearPendingWindowStarts(ctx, row.ID, decision.clearedPending)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return assignment.Run(), nil
	}
	run, dispatchErr := s.dispatchLane(ctx, string(row.ID))
	if dispatchErr != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), dispatchErr).Str("runID", string(assignment.ID)).Msg("Dispatch of scheduled Run failed")
	}
	if run.ID == assignment.ID {
		return run, nil
	}
	return assignment.Run(), nil
}

// startOrigin freezes manual and scheduled admission origin: management entries may declare Chat/API origin through context,
// schedules use schedule, and the rest use api. Message and event triggers set their origin at log admission.
func startOrigin(ctx context.Context, row model.Automation, scheduled bool) model.RunOrigin {
	if origin := model.RunOriginFrom(ctx); origin.Kind != "" {
		return origin
	}
	if scheduled {
		return model.RunOrigin{Kind: model.RunOriginSchedule, Subject: row.Subject}
	}
	return model.RunOrigin{Kind: model.RunOriginAPI, Subject: row.Subject}
}

func (s *Service) validateGovernanceOptions(ctx context.Context, row *model.Automation) error {
	if row.BotID != "" {
		if err := row.BotID.Validate(); err != nil {
			return err
		}
		if _, err := s.store.Bot(ctx, row.BotID); err != nil {
			return err
		}
	}
	mode, err := model.NormalizeChatPermissionMode(row.PermissionMode)
	if err != nil {
		return err
	}
	row.PermissionMode = mode
	if row.RecentMessages < 0 || row.RecentMessages > 10000 {
		return errors.ErrInvalidArgument.New("Automation recentMessages must be between 0 and 10000")
	}
	if !row.MCPBindings.IsSQLNull() {
		rawBindings, err := row.MCPBindings.Decode[[]model.MCPBinding]()
		if err != nil {
			return errors.ErrInvalidArgument.New("Automation mcpBindings must be an array")
		}
		normalized, err := model.NormalizeMCPBindings(rawBindings)
		if err != nil {
			return err
		}
		if len(normalized) > 0 && row.OwnerPlugin != "" {
			return errors.ErrInvalidArgument.New("Plugin-managed automations cannot bind MCP servers")
		}
		encoded, err := sqltype.EncodeJSON(normalized)
		if err != nil {
			return err
		}
		row.MCPBindings = encoded
	}
	return nil
}

func (s *Service) validateMessageOptions(ctx context.Context, row *model.Automation) error {
	senders := model.SenderSelection{Allow: []string{}, Deny: []string{}}
	if !row.Senders.IsSQLNull() {
		value, err := row.Senders.Decode[model.SenderSelection]()
		if err != nil {
			return errors.ErrInvalidArgument.New("Invalid sender selection")
		}
		senders = value
		if senders.Allow == nil {
			senders.Allow = []string{}
		}
		if senders.Deny == nil {
			senders.Deny = []string{}
		}
	}
	normalizeList := func(rawList []string) ([]string, error) {
		out := make([]string, 0, len(rawList))
		seen := make(map[string]bool, len(rawList))
		for _, raw := range rawList {
			canonical, ref, err := uri.NormalizeIdentityURI(raw)
			if err != nil {
				return nil, errors.ErrInvalidArgument.Newf("Invalid sender identity URI %q: use morning://channels/{channelID}/contacts/{sourceID} or morning://channels/{channelID}/groups/{sourceID}", raw)
			}
			chID := base.ChannelID(ref.ChannelID)
			if err := chID.Validate(); err != nil {
				return nil, err
			}
			if _, err := s.store.Channel(ctx, string(chID)); err != nil {
				return nil, err
			}
			if !seen[canonical] {
				seen[canonical] = true
				out = append(out, canonical)
			}
		}
		return out, nil
	}
	var err error
	if senders.Allow, err = normalizeList(senders.Allow); err != nil {
		return err
	}
	if senders.Deny, err = normalizeList(senders.Deny); err != nil {
		return err
	}
	var encodeErr error
	row.Senders, encodeErr = sqltype.EncodeJSON(senders)
	if encodeErr != nil {
		return encodeErr
	}
	filters, err := row.MessageFilters.Decode[[]model.MessageFilter]()
	if err != nil || filters == nil {
		return errors.ErrInvalidArgument.New("Message filters must be an array")
	}
	if row.Trigger != "message" && len(filters) > 0 {
		return errors.ErrInvalidArgument.New("Message filters require a message trigger")
	}
	normalized, err := model.NormalizeMessageFilters(filters)
	if err != nil {
		return err
	}
	row.MessageFilters, err = sqltype.EncodeJSON(normalized)
	return err
}

// New assembles installed-function admission without starting background work.
func New(store *db.Store, accounts Accounts, channels Channels, engine *workflow.Engine, records *workflowdb.Store, publisher Publisher, runTimeoutSeconds int64) *Service {
	return &Service{store: store, accounts: accounts, channels: channels, engine: engine, records: records, publisher: publisher, runTimeoutSeconds: runTimeoutSeconds, active: make(map[base.TaskID]activeRun), messages: make(map[messageKey]*messageSlot)}
}
func (s *Service) snapshot(ctx context.Context, row model.Automation, cutoff time.Time, trigger *model.MessageInput) (model.RunConfig, error) {
	cfg, _, err := s.snapshotWithScheduleProbe(ctx, row, cutoff, trigger, false)
	return cfg, err
}

func (s *Service) snapshotWithScheduleProbe(ctx context.Context, row model.Automation, cutoff time.Time, trigger *model.MessageInput, filterIncremental bool) (model.RunConfig, scheduleProbeSummary, error) {
	if trigger != nil {
		value := *trigger
		value.Time = sqltype.NormalizeTime(value.Time)
		trigger = &value
	}
	if row.OwnerPlugin != "" {
		origTrigger := row.Trigger
		origNextRunAt := row.NextRunAt
		resolvedRow, err := s.resolvePluginAutomation(ctx, row)
		if err != nil {
			return model.RunConfig{}, scheduleProbeSummary{}, err
		}
		if filterIncremental {
			if !resolvedRow.Enabled || (resolvedRow.Trigger != "cron" && resolvedRow.Trigger != "interval") || resolvedRow.Trigger != origTrigger || !resolvedRow.NextRunAt.Equal(origNextRunAt) {
				return model.RunConfig{}, scheduleProbeSummary{}, errScheduleStaleReload
			}
		} else if trigger == nil && (resolvedRow.Trigger == "message" || resolvedRow.Trigger == "event") {
			return model.RunConfig{}, scheduleProbeSummary{}, errors.ErrInvalidArgument.New("Message and event automations cannot be started manually without a trigger; use trial instead")
		}
		row = resolvedRow
	}
	if err := s.authorize(ctx, row.Subject); err != nil {
		return model.RunConfig{}, scheduleProbeSummary{}, err
	}
	action, err := actionValue(row)
	if err != nil {
		return model.RunConfig{}, scheduleProbeSummary{}, err
	}
	if action.Kind == "script" || action.Kind == "agent" {
		return s.actionSnapshotWithProbe(ctx, row, action, cutoff, trigger, nil, filterIncremental)
	}
	accepted, err := s.acceptInstalled(ctx, row, trigger, nil)
	if err != nil {
		return model.RunConfig{}, scheduleProbeSummary{}, err
	}
	var summary scheduleProbeSummary
	if trigger == nil && (row.Trigger == "cron" || row.Trigger == "interval") {
		summary, err = s.populateScheduleWindows(ctx, row, cutoff, &accepted.Input, filterIncremental)
		if err != nil {
			return model.RunConfig{}, scheduleProbeSummary{}, err
		}
	}
	cfg := installedConfig(row, accepted, trigger, cutoff)
	gov, mode, err := s.ruleRunIdentity(ctx, row, false)
	if err != nil {
		return model.RunConfig{}, scheduleProbeSummary{}, err
	}
	cfg.Governance = gov
	cfg.PermissionMode = mode
	cfg.RecentMessages = row.RecentMessages
	if gov.BotID != "" {
		cfg.BotID = gov.BotID
		cfg.BotStopEpoch = gov.BotStopEpoch
	}
	return cfg, summary, nil
}

func (s *Service) ruleRunIdentity(ctx context.Context, row model.Automation, allowDisabledBot bool) (*model.RunGovernance, string, error) {
	mode, err := model.NormalizeChatPermissionMode(row.PermissionMode)
	if err != nil {
		return nil, "", err
	}
	gov := &model.RunGovernance{
		AutomationID:   row.ID,
		BotID:          row.BotID,
		HasBot:         row.BotID != "",
		OwnerPlugin:    row.OwnerPlugin,
		PermissionMode: mode,
		RecentMessages: row.RecentMessages,
		IsBackground:   true,
	}
	if row.BotID != "" {
		bot, err := s.store.Bot(ctx, row.BotID)
		if err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				return nil, "", errors.ErrConflict.New("Bot is unavailable")
			}
			return nil, "", err
		}
		if !allowDisabledBot && !bot.Enabled {
			return nil, "", errors.ErrConflict.New("Bot is disabled")
		}
		gov.BotStopEpoch = bot.StopEpoch
	}
	return gov, mode, nil
}

func (s *Service) actionSnapshot(ctx context.Context, row model.Automation, action model.BoundAutomationAction, cutoff time.Time, trigger *model.MessageInput, ev *model.EventInput) (model.RunConfig, error) {
	cfg, _, err := s.actionSnapshotWithProbe(ctx, row, action, cutoff, trigger, ev, false)
	return cfg, err
}

// populateInvocationSources fills invocation source fields from an admitted message, a Channel event,
// or enumerated SessionRules checked against sourceGrant.
func (s *Service) populateInvocationSources(ctx context.Context, row model.Automation, input *model.InvocationInput, trigger *model.MessageInput, ev *model.EventInput) error {
	switch {
	case trigger != nil:
		input.Source = &model.SessionRef{ChannelID: trigger.ChannelID, SessionID: trigger.SessionID}
		input.Sources = []model.InvocationSource{{ChannelID: trigger.ChannelID, SessionID: trigger.SessionID}}
		input.Sender = &model.InvocationSender{IdentityURI: trigger.SenderIdentityURI, ChannelID: trigger.ChannelID, SourceID: trigger.SenderID}
		input.MessageRef = &model.MessageRef{ChannelID: trigger.ChannelID, SessionID: trigger.SessionID, MessageID: trigger.ID}
		input.MatchedTriggers = slices.Clone(trigger.MatchedTriggers)
	case ev != nil:
		if ev.ChannelID != "" {
			sessionID := model.EventSessionID(ev.Data)
			input.Source = &model.SessionRef{ChannelID: ev.ChannelID, SessionID: sessionID}
			input.Sources = []model.InvocationSource{{ChannelID: ev.ChannelID, SessionID: sessionID}}
		}
		input.Event = ev
	default:
		rules, err := row.SessionRules.Decode[[]model.SessionRules]()
		if err != nil {
			return err
		}
		if len(rules) == 0 {
			return nil
		}
		refs, err := s.sessions(ctx, rules)
		if err != nil {
			return err
		}
		input.Sources = make([]model.InvocationSource, 0, len(refs))
		for _, source := range refs {
			if err := s.sourceGrant(ctx, row.Subject, source.ChannelID); err != nil {
				return err
			}
			input.Sources = append(input.Sources, model.InvocationSource{ChannelID: source.ChannelID, SessionID: source.SessionID})
		}
	}
	return nil
}

func (s *Service) actionSnapshotWithProbe(ctx context.Context, row model.Automation, action model.BoundAutomationAction, cutoff time.Time, trigger *model.MessageInput, ev *model.EventInput, filterIncremental bool) (model.RunConfig, scheduleProbeSummary, error) {
	input := &model.InvocationInput{
		InvocationID:    base.NewRunID(),
		AutomationID:    row.ID,
		MatchedTriggers: []int{},
		Sources:         []model.InvocationSource{},
	}
	if err := s.populateInvocationSources(ctx, row, input, trigger, ev); err != nil {
		return model.RunConfig{}, scheduleProbeSummary{}, err
	}
	var summary scheduleProbeSummary
	if trigger == nil && ev == nil && (row.Trigger == "cron" || row.Trigger == "interval") {
		var err error
		summary, err = s.populateScheduleWindows(ctx, row, cutoff, input, filterIncremental)
		if err != nil {
			return model.RunConfig{}, scheduleProbeSummary{}, err
		}
	}
	act := action.Action()
	gov, mode, err := s.ruleRunIdentity(ctx, row, false)
	if err != nil {
		return model.RunConfig{}, scheduleProbeSummary{}, err
	}
	cfg := model.RunConfig{
		Action:         &act,
		Invocation:     input,
		Name:           row.Name,
		Subject:        row.Subject,
		TriggerMessage: trigger,
		Sessions:       model.InvocationSourceRefs(input.Sources),
		RecentMessages: row.RecentMessages,
		MaxParallel:    8,
		EndAt:          cutoff,
		PermissionMode: mode,
		BotID:          gov.BotID,
		BotStopEpoch:   gov.BotStopEpoch,
		Governance:     gov,
	}
	if act.Kind == "script" {
		snap, err := s.resolveScriptSource(ctx, act)
		if err != nil {
			return model.RunConfig{}, scheduleProbeSummary{}, err
		}
		cfg.ScriptReceiptID = string(base.NewToolCallID())
		cfg.ScriptSnapshot = &snap
	} else if act.Kind == "agent" {
		cfg.MaxSteps = cmp.Or(act.MaxSteps, 32)
	}
	return cfg, summary, nil
}

// maxConcurrentPreparations bounds source enumeration independently of Run execution.
const maxConcurrentPreparations = 10

// maxConcurrentScheduleProbes bounds parallel per-source ListMessages probes outside s.mu.
const maxConcurrentScheduleProbes = 16

// scheduleProbeTimeout bounds each remote ListMessages probe during scheduled polling.
var scheduleProbeTimeout = 3 * time.Second

type scheduleProbeSummary struct {
	probedCount         int
	newCount            int
	errCount            int
	firstErr            error
	scanWindow          []model.ScanWindowEntry
	clearedPending      []model.SessionRef
	pendingWindowStarts []db.PendingWindowStartEntry
}

// populateScheduleWindows computes per-source incremental windows for both cron and interval Automations
// from each (automationID, channelID, sessionID) watermark up to cutoff, falling back to the earliest
// persisted pending_window_start (when a prior initial probe errored) or the schedule's lookback tick.
// All remote ListMessages probes run completely outside s.mu with bounded concurrency and per-source timeouts.
func (s *Service) populateScheduleWindows(ctx context.Context, row model.Automation, cutoff time.Time, input *model.InvocationInput, filterIncremental bool) (scheduleProbeSummary, error) {
	var summary scheduleProbeSummary
	windowEnd := sqltype.NormalizeTime(cutoff)
	var fallbackStart time.Time
	dueAt := sqltype.NormalizeTime(row.NextRunAt)
	hasDueAnchor := !row.NextRunAt.IsZero() && !dueAt.After(windowEnd)
	switch row.Trigger {
	case "cron":
		prevStart, _, err := cronWindow(row.Cron, cutoff)
		if err != nil {
			return summary, err
		}
		fallbackStart = prevStart
		if hasDueAnchor {
			if dueStart, _, dErr := cronWindow(row.Cron, dueAt); dErr == nil && dueStart.Before(fallbackStart) {
				fallbackStart = dueStart
			}
		}
	case "interval":
		fallbackStart = sqltype.NormalizeTime(cutoff.Add(-time.Duration(row.EverySeconds) * time.Second))
		if hasDueAnchor {
			dueStart := sqltype.NormalizeTime(dueAt.Add(-time.Duration(row.EverySeconds) * time.Second))
			if dueStart.Before(fallbackStart) {
				fallbackStart = dueStart
			}
		}
	default:
		return summary, nil
	}

	type probeOutcome struct {
		win                *model.MaterialWindow
		hadWatermark       bool
		hadPendingWindowSt bool
		endMsgID           string
		endTime            time.Time
		hasNew             bool
		probed             bool
		probeErr           error
	}
	outcomes := make([]probeOutcome, len(input.Sources))

	for i := range input.Sources {
		src := &input.Sources[i]
		if src.SessionID == "" {
			continue
		}
		state, err := s.store.AutomationSessionState(ctx, row.ID, src.ChannelID, src.SessionID)
		if err != nil {
			return summary, err
		}
		start := fallbackStart
		afterMsgID := ""
		if state.LastProcessedAt != nil {
			start = sqltype.NormalizeTime(*state.LastProcessedAt)
			afterMsgID = state.LastProcessedMsgID
			outcomes[i].hadWatermark = true
		} else if state.PendingWindowStart != nil {
			pendingStart := sqltype.NormalizeTime(*state.PendingWindowStart)
			if pendingStart.Before(start) {
				start = pendingStart
			}
			outcomes[i].hadPendingWindowSt = true
		}
		end := windowEnd
		if end.Before(start) {
			end = start
		}
		outcomes[i].win = &model.MaterialWindow{
			Start:      start,
			End:        end,
			AfterMsgID: afterMsgID,
		}
	}

	if s.channels != nil && len(input.Sources) > 0 {
		sem := make(chan struct{}, maxConcurrentScheduleProbes)
		var wg sync.WaitGroup
		for i := range input.Sources {
			if outcomes[i].win == nil {
				continue
			}
			src := input.Sources[i]
			win := *outcomes[i].win
			sem <- struct{}{}
			wg.Add(1)
			go func(idx int, chID base.ChannelID, sessID string, w model.MaterialWindow) {
				defer wg.Done()
				defer func() { <-sem }()
				endMsgID, endTime, hasNew, probeErr := s.latestMessageIDInWindow(ctx, chID, sessID, w)
				outcomes[idx].probed = true
				outcomes[idx].endMsgID = endMsgID
				outcomes[idx].endTime = endTime
				outcomes[idx].hasNew = hasNew
				outcomes[idx].probeErr = probeErr
			}(i, src.ChannelID, src.SessionID, win)
		}
		wg.Wait()
	}

	if filterIncremental && s.channels != nil {
		filtered := make([]model.InvocationSource, 0, len(input.Sources))
		for i := range input.Sources {
			out := outcomes[i]
			if out.win == nil {
				filtered = append(filtered, input.Sources[i])
				continue
			}
			if !out.probed {
				src := input.Sources[i]
				src.Window = out.win
				filtered = append(filtered, src)
				continue
			}
			summary.probedCount++
			if out.probeErr != nil {
				summary.errCount++
				if summary.firstErr == nil {
					summary.firstErr = out.probeErr
				}
				if !out.hadWatermark {
					summary.pendingWindowStarts = append(summary.pendingWindowStarts, db.PendingWindowStartEntry{
						ChannelID:   input.Sources[i].ChannelID,
						SessionID:   input.Sources[i].SessionID,
						WindowStart: out.win.Start,
					})
				}
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(row.ID)).Str("channelID", string(input.Sources[i].ChannelID)).Str("sessionID", input.Sources[i].SessionID), out.probeErr).Msg("Scheduled incremental probe failed; skipping source without advancing watermark")
				continue
			}
			if !out.hasNew {
				if !out.hadWatermark && out.hadPendingWindowSt {
					summary.clearedPending = append(summary.clearedPending, model.SessionRef{ChannelID: input.Sources[i].ChannelID, SessionID: input.Sources[i].SessionID})
				}
				continue
			}
			out.win.EndMsgID = out.endMsgID
			src := input.Sources[i]
			src.Window = out.win
			filtered = append(filtered, src)
			summary.newCount++
			if !out.hadWatermark {
				summary.pendingWindowStarts = append(summary.pendingWindowStarts, db.PendingWindowStartEntry{
					ChannelID:   src.ChannelID,
					SessionID:   src.SessionID,
					WindowStart: out.win.Start,
				})
			}
			summary.scanWindow = append(summary.scanWindow, model.ScanWindowEntry{
				ChannelID: src.ChannelID,
				SessionID: src.SessionID,
				EndMsgID:  out.endMsgID,
				EndTime:   out.win.End,
			})
		}
		if summary.newCount > 0 {
			input.Sources = filtered
		}
	} else {
		for i := range input.Sources {
			if outcomes[i].win == nil {
				continue
			}
			if outcomes[i].probeErr == nil && outcomes[i].hasNew {
				outcomes[i].win.EndMsgID = outcomes[i].endMsgID
			}
			input.Sources[i].Window = outcomes[i].win
		}
	}

	if len(input.Sources) == 1 && input.Sources[0].Window != nil {
		cp := *input.Sources[0].Window
		input.MaterialWindow = &cp
	} else {
		input.MaterialWindow = &model.MaterialWindow{
			Start: fallbackStart,
			End:   windowEnd,
		}
	}
	return summary, nil
}

// commitRunWatermarks is the shared post-success watermark advancement callback used by both immediate
// and queued scheduled executions. It strictly honors the frozen scan_window_json persisted on the
// run_assignment (falling back to Invocation.Sources for non-polled scheduled runs), and never advances
// watermarks on failed, canceled, or interrupted Runs.
func (s *Service) commitRunWatermarks(ctx context.Context, finished execution.Run) error {
	if finished.Status != "succeeded" {
		return nil
	}
	if finished.OriginKind != "" && finished.OriginKind != model.RunOriginSchedule {
		return nil
	}
	if s.store != nil {
		assignment, err := s.store.Assignment(ctx, finished.ID)
		if err == nil {
			_, wmErr := commitAssignmentScanWindow(ctx, s.store, assignment)
			return wmErr
		}
		if !errors.Is(err, errors.ErrNotFound) {
			return err
		}
	}
	if finished.Config.IsSQLNull() {
		return nil
	}
	cfg, err := finished.Config.Decode[model.RunConfig]()
	if err != nil {
		return err
	}
	if cfg.Origin.Kind != model.RunOriginSchedule || cfg.Origin.ContinuesRunID != "" {
		return nil
	}
	return s.advanceScheduleWatermarks(ctx, cfg)
}

// commitAssignmentScanWindow atomically advances all per-source watermarks from an assignment's frozen
// scan_window_json (or Invocation.Sources fallback for scheduled runs without scan_window_json) AND sets
// run_assignments.watermark_settled_at in one morning.db transaction.
// Safe to invoke on process restart reconciliation because SettleAssignmentWatermarks is atomic and idempotent.
func commitAssignmentScanWindow(ctx context.Context, store *db.Store, assignment model.RunAssignment) (bool, error) {
	if store == nil || assignment.ID == "" {
		return false, nil
	}
	if assignment.WatermarkSettledAt != nil {
		return false, nil
	}
	var entries []model.ScanWindowEntry
	if !assignment.ScanWindowJSON.IsSQLNull() {
		decoded, err := assignment.ScanWindowJSON.Decode[[]model.ScanWindowEntry]()
		if err != nil {
			return false, err
		}
		entries = decoded
	} else if !assignment.Config.IsSQLNull() {
		cfg, err := assignment.Config.Decode[model.RunConfig]()
		if err != nil {
			return false, err
		}
		if cfg.Origin.Kind != model.RunOriginSchedule || cfg.Origin.ContinuesRunID != "" {
			return false, nil
		}
		if cfg.Invocation != nil {
			for _, src := range cfg.Invocation.Sources {
				if src.Window == nil || src.SessionID == "" {
					continue
				}
				entries = append(entries, model.ScanWindowEntry{
					ChannelID: src.ChannelID,
					SessionID: src.SessionID,
					EndMsgID:  src.Window.EndMsgID,
					EndTime:   src.Window.End,
				})
			}
		}
	}
	return store.SettleAssignmentWatermarks(ctx, assignment.ID, assignment.AutomationID, entries)
}

// advanceScheduleWatermarks advances per-source watermarks monotonically after a scheduled cron/interval Run commits terminal succeeded status.
// It uses only the pre-frozen (End, EndMsgID) cursor captured before action execution and never re-queries messages afterwards.
// Manual runs never call this function; late-arriving historical messages older than the watermark are not replayed.
func (s *Service) advanceScheduleWatermarks(ctx context.Context, cfg model.RunConfig) error {
	if cfg.Invocation == nil || cfg.Invocation.AutomationID == "" {
		return nil
	}
	var firstErr error
	for _, src := range cfg.Invocation.Sources {
		if src.Window == nil || src.SessionID == "" {
			continue
		}
		if err := s.store.AdvanceAutomationSessionWatermark(ctx, cfg.Invocation.AutomationID, src.ChannelID, src.SessionID, src.Window.End, src.Window.EndMsgID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// latestMessageIDInWindow probes one source session within win using a per-source bounded timeout.
// Channel/network errors are returned explicitly and never disguised as empty windows.
func (s *Service) latestMessageIDInWindow(ctx context.Context, channelID base.ChannelID, sessionID string, win model.MaterialWindow) (string, time.Time, bool, error) {
	probeCtx, cancel := context.WithTimeout(ctx, scheduleProbeTimeout)
	defer cancel()
	page, err := s.channels.ListMessages(probeCtx, channelID, model.MessageQuery{
		SessionID: sessionID,
		Start:     win.Start.UTC().Format(time.RFC3339Nano),
		End:       win.End.UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
		Before:    "END",
		Limit:     50,
	})
	if err != nil {
		return "", time.Time{}, false, err
	}
	if len(page.Items) == 0 {
		return "", time.Time{}, false, nil
	}
	msgs := make([]model.Message, 0, len(page.Items))
	for _, m := range page.Items {
		if m.ID == "" {
			continue
		}
		if !m.Time.IsZero() && (m.Time.Before(win.Start) || m.Time.After(win.End)) {
			continue
		}
		msgs = append(msgs, m)
	}
	if len(msgs) == 0 {
		return "", time.Time{}, false, nil
	}
	slices.SortStableFunc(msgs, func(a, b model.Message) int {
		if !a.Time.Equal(b.Time) {
			if a.Time.Before(b.Time) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if win.AfterMsgID != "" {
		if found := slices.IndexFunc(msgs, func(m model.Message) bool { return m.ID == win.AfterMsgID }); found >= 0 {
			msgs = msgs[found+1:]
		} else {
			filtered := msgs[:0]
			for _, m := range msgs {
				if !m.Time.IsZero() && m.Time.Equal(win.Start) && m.ID <= win.AfterMsgID {
					continue
				}
				filtered = append(filtered, m)
			}
			msgs = filtered
		}
	}
	if len(msgs) == 0 {
		return "", time.Time{}, false, nil
	}
	last := msgs[len(msgs)-1]
	endTime := win.End
	if !last.Time.IsZero() {
		endTime = sqltype.NormalizeTime(last.Time)
	}
	return last.ID, endTime, true, nil
}
