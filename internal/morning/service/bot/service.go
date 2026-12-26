// Package bot manages Bot aggregates, lifecycle transitions, and deadlock-free disablement.
package bot

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// WorkspaceWriter writes a Bot's initial SOUL document into the shared Library.
type WorkspaceWriter interface {
	WriteFile(ctx context.Context, in model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error)
}

// RunCanceler cancels in-flight workflow Runs after the Bot disable transaction commits.
type RunCanceler interface {
	Cancel(base.RunID) error
}

// SlotCanceler clears in-memory debounce timers and discovers active Runs owned by Bot Automations or frozen Bot identities.
type SlotCanceler interface {
	CancelBotSlots([]base.TaskID)
	ActiveRunIDsForAutomations([]base.TaskID) []base.RunID
	ActiveRunIDsForBot(base.BotID) []base.RunID
}

// ChatApprovalCanceler cancels pending Chat 4A tool approvals (and marks dispatching ones cancel_requested)
// for Chat sessions bound to a disabled Bot after the morning.db disable transaction commits.
type ChatApprovalCanceler interface {
	CancelBotApprovals(ctx context.Context, botID base.BotID, sessionIDs []string) (int64, error)
}

// EventPublisher publishes administrator-only real-time notifications when Bot lifecycle changes cancel pending work.
type EventPublisher interface {
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// ScheduleReconciler updates one enabled scheduled Automation when its owning Bot is re-enabled.
type ScheduleReconciler func(*model.Automation, time.Time) (expiredOnce bool, err error)

// Service owns Bot configuration CRUD and lifecycle operations.
type Service struct {
	store         *db.Store
	workspace     WorkspaceWriter
	runs          RunCanceler
	slots         SlotCanceler
	chatApprovals ChatApprovalCanceler
	events        EventPublisher
	reconcile     ScheduleReconciler
	skills        SkillResolver
	models        ModelSelector
	modelClient   agent.Model
	agents        AgentExecutor
	createMu      sync.Mutex
	creating      map[string]struct{}
}

// New creates a Bot service backed by store.
func New(store *db.Store, runs RunCanceler, slots SlotCanceler, reconcile ScheduleReconciler) *Service {
	return &Service{store: store, runs: runs, slots: slots, reconcile: reconcile}
}

// SetWorkspace injects the shared Library writer used to persist SOUL during Bot creation.
func (s *Service) SetWorkspace(w WorkspaceWriter) {
	s.workspace = w
}

// SetChatApprovalCanceler injects the post-commit Chat 4A approval canceler for Bot disablement.
func (s *Service) SetChatApprovalCanceler(canceler ChatApprovalCanceler) {
	s.chatApprovals = canceler
}

// SetEventPublisher injects the administrator-only event bus publisher for Bot lifecycle notifications.
func (s *Service) SetEventPublisher(pub EventPublisher) {
	s.events = pub
}

const maxSlugCreateAttempts = 5

// Create generates a unique server-side directory slug, optionally persists SOUL via ifNoneMatch:*, and inserts a new Bot.
func (s *Service) Create(ctx context.Context, changes model.BotChanges) (model.Bot, error) {
	if changes.Name == nil || strings.TrimSpace(*changes.Name) == "" {
		return model.Bot{}, errors.ErrInvalidArgument.New("Bot name must be between 1 and 64 characters.")
	}
	if err := model.ValidateBotChanges(changes); err != nil {
		return model.Bot{}, err
	}
	name := strings.TrimSpace(*changes.Name)
	var description string
	if changes.Description != nil {
		description = *changes.Description
	}
	var soul string
	if changes.Soul != nil {
		soul = *changes.Soul
	}
	if strings.TrimSpace(description) == "" && strings.TrimSpace(soul) != "" {
		description = ExtractDescriptionFromSoul(soul)
	}
	var avatar string
	if changes.Avatar != nil {
		avatar = *changes.Avatar
	}
	var modelVal string
	if changes.Model != nil {
		modelVal = strings.TrimSpace(*changes.Model)
	}
	var customSoulPath string
	if changes.SoulPath != nil {
		customSoulPath = strings.TrimSpace(*changes.SoulPath)
	}
	mcpBindings := []model.MCPBinding{}
	if changes.MCPBindings != nil {
		var err error
		mcpBindings, err = model.NormalizeMCPBindings(*changes.MCPBindings)
		if err != nil {
			return model.Bot{}, err
		}
		for _, b := range mcpBindings {
			if _, err := s.store.MCPServer(ctx, b.ServerID); err != nil {
				if errors.Is(err, errors.ErrNotFound) {
					return model.Bot{}, errors.ErrNotFound.Newf("MCP server %s not found.", b.ServerID)
				}
				return model.Bot{}, err
			}
		}
	}
	mcpBindingsJSON, err := sqltype.EncodeJSON(mcpBindings)
	if err != nil {
		return model.Bot{}, err
	}

	baseSlug := SlugBase(name)
	tried := make(map[string]struct{}, maxSlugCreateAttempts)
	isTaken := func(cand string) (bool, error) {
		if _, seen := tried[cand]; seen {
			return true, nil
		}
		if !s.tryReserveSlug(cand) {
			return true, nil
		}
		existsInDB, err := s.store.BotSlugExists(ctx, cand)
		if err != nil {
			s.releaseSlug(cand)
			return false, err
		}
		if existsInDB {
			s.releaseSlug(cand)
			return true, nil
		}
		existsInWS, err := s.store.WorkspacePathExists(ctx, "/bots/"+cand)
		if err != nil {
			s.releaseSlug(cand)
			return false, err
		}
		if existsInWS {
			s.releaseSlug(cand)
			return true, nil
		}
		return false, nil
	}

	hasSoul := strings.TrimSpace(soul) != ""
	if hasSoul && s.workspace == nil {
		return model.Bot{}, errors.ErrUnavailable.New("Workspace service is unavailable.")
	}

	for range maxSlugCreateAttempts {
		slug, err := NextSlugCandidate(baseSlug, isTaken)
		if err != nil {
			return model.Bot{}, errors.ErrConflict.Wrap(err, "Unable to allocate a unique Bot slug.")
		}
		tried[slug] = struct{}{}

		row, retry, err := s.createWithReservedSlug(ctx, slug, name, description, avatar, modelVal, soul, customSoulPath, hasSoul, mcpBindingsJSON)
		if err != nil {
			return model.Bot{}, err
		}
		if retry {
			continue
		}
		return row, nil
	}
	return model.Bot{}, errors.ErrConflict.New("Unable to allocate a unique Bot slug after repeated conflicts.")
}

func (s *Service) tryReserveSlug(slug string) bool {
	s.createMu.Lock()
	defer s.createMu.Unlock()
	if s.creating == nil {
		s.creating = make(map[string]struct{})
	}
	if _, ok := s.creating[slug]; ok {
		return false
	}
	s.creating[slug] = struct{}{}
	return true
}

func (s *Service) releaseSlug(slug string) {
	s.createMu.Lock()
	defer s.createMu.Unlock()
	delete(s.creating, slug)
}

func (s *Service) createWithReservedSlug(
	ctx context.Context,
	slug, name, description, avatar, modelVal, soul, customSoulPath string,
	hasSoul bool,
	mcpBindings sqltype.JSON,
) (model.Bot, bool, error) {
	defer s.releaseSlug(slug)

	soulPath := model.DefaultBotSoulPath(slug)
	if customSoulPath != "" {
		soulPath = customSoulPath
	}

	now := sqltype.NormalizeTime(time.Now())
	row := model.Bot{
		ID:          base.NewBotID(),
		Slug:        slug,
		Name:        name,
		Description: description,
		Avatar:      avatar,
		Enabled:     true,
		Model:       modelVal,
		SoulPath:    soulPath,
		MCPBindings: mcpBindings,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := model.ValidateBot(&row); err != nil {
		return model.Bot{}, false, err
	}

	if hasSoul {
		res, wErr := s.workspace.WriteFile(ctx, model.WorkspaceFileWrite{
			Path:        soulPath,
			Kind:        "document",
			Content:     soul,
			IfNoneMatch: "*",
		})
		if wErr != nil {
			return model.Bot{}, false, wErr
		}
		if res.Committed == nil || !*res.Committed {
			if res.Error != nil && res.Error.Code == "key_conflict" && customSoulPath == "" {
				return model.Bot{}, true, nil
			}
			if res.Error != nil {
				return model.Bot{}, false, res.Error
			}
			return model.Bot{}, false, errors.ErrInternal.New("Workspace write did not commit Bot SOUL.")
		}
	}

	if err := s.store.CreateBot(ctx, &row); err != nil {
		if errors.Is(err, errors.ErrConflict) && !hasSoul {
			return model.Bot{}, true, nil
		}
		return model.Bot{}, false, err
	}
	return row, false, nil
}

// Get returns a single Bot by ID.
func (s *Service) Get(ctx context.Context, id base.BotID) (model.Bot, error) {
	if err := id.Validate(); err != nil {
		return model.Bot{}, err
	}
	return s.store.Bot(ctx, id)
}

// References returns Automations and Chat sessions bound to one Bot.
func (s *Service) References(ctx context.Context, id base.BotID) (model.BotReferences, error) {
	if err := id.Validate(); err != nil {
		return model.BotReferences{}, err
	}
	return s.store.BotReferences(ctx, id)
}

// List returns all Bots, optionally filtered by enabled state.
func (s *Service) List(ctx context.Context, enabled *bool) ([]model.Bot, error) {
	return s.store.Bots(ctx, enabled)
}

// AutomationCount returns the number of Automations bound to one Bot.
func (s *Service) AutomationCount(ctx context.Context, id base.BotID) (int64, error) {
	if err := id.Validate(); err != nil {
		return 0, err
	}
	return s.store.BotAutomationCount(ctx, id)
}

// AutomationCounts batch-returns Automation counts bound to the given Bots.
func (s *Service) AutomationCounts(ctx context.Context, ids []base.BotID) (map[base.BotID]int64, error) {
	return s.store.BotAutomationCounts(ctx, ids)
}

// Update partially updates an existing Bot while preserving omitted fields and validating only supplied fields.
func (s *Service) Update(ctx context.Context, id base.BotID, changes model.BotChanges) (model.Bot, error) {
	if err := id.Validate(); err != nil {
		return model.Bot{}, err
	}
	if changes.Soul != nil {
		return model.Bot{}, errors.ErrInvalidArgument.New("Bot soul can only be set on create; edit the SOUL document directly via workspace.")
	}
	if err := model.ValidateBotChanges(changes); err != nil {
		return model.Bot{}, err
	}
	row, err := s.store.Bot(ctx, id)
	if err != nil {
		return model.Bot{}, err
	}
	if row.OwnerPlugin != "" {
		if changes.MCPBindings != nil {
			return model.Bot{}, errors.ErrInvalidArgument.New("Plugin-managed bots cannot configure MCP bindings")
		}
		if changes.Name != nil || changes.Description != nil || changes.Avatar != nil || changes.SoulPath != nil || changes.Soul != nil {
			return model.Bot{}, errors.ErrPermissionDenied.New("Plugin-managed Bots only allow updating model.")
		}
	}
	fields, err := applyChanges(&row, changes)
	if err != nil {
		return model.Bot{}, err
	}
	if len(fields) == 0 {
		return model.Bot{}, errors.ErrInvalidArgument.New("No bot fields to update.")
	}
	if _, ok := fields["soul_path"]; ok && row.SoulPath == "" {
		row.SoulPath = model.DefaultBotSoulPath(row.Slug)
		fields["soul_path"] = row.SoulPath
	}
	fields["updated_at"] = sqltype.NormalizeTime(time.Now())
	return s.store.UpdateBot(ctx, id, fields)
}

// Delete removes an unreferenced Bot or returns BotReferenceConflictError with its referencing resources.
func (s *Service) Delete(ctx context.Context, id base.BotID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	row, err := s.store.Bot(ctx, id)
	if err != nil {
		return err
	}
	if row.OwnerPlugin != "" {
		return errors.ErrPermissionDenied.New("Plugin-managed Bots cannot be deleted directly; detach the Bot or uninstall the plugin.")
	}
	return s.store.DeleteBot(ctx, id)
}

// Disable atomically disables a Bot in morning.db and cancels in-memory timers and in-flight Runs after commit.
func (s *Service) Disable(ctx context.Context, id base.BotID) (model.BotDisableSummary, error) {
	if err := id.Validate(); err != nil {
		return model.BotDisableSummary{}, err
	}
	txRes, err := s.store.DisableBot(ctx, id, time.Now())
	if err != nil {
		return model.BotDisableSummary{}, err
	}
	return s.FinishDisableCascade(ctx, txRes), nil
}

// FinishDisableCascade runs the post-commit cancellation cascade for one disabled/suspended Bot.
func (s *Service) FinishDisableCascade(ctx context.Context, txRes db.BotDisableTxResult) model.BotDisableSummary {
	id := txRes.Bot.ID
	if s.slots != nil && len(txRes.AutomationIDs) > 0 {
		s.slots.CancelBotSlots(txRes.AutomationIDs)
	}

	seen := make(map[base.RunID]struct{}, len(txRes.ClaimedRunIDs))
	var canceledRuns int64
	cancelRun := func(runID base.RunID) {
		if runID == "" || s.runs == nil {
			return
		}
		if _, dup := seen[runID]; dup {
			return
		}
		seen[runID] = struct{}{}
		if err := s.runs.Cancel(runID); err == nil {
			canceledRuns++
		}
	}

	for _, runID := range txRes.ClaimedRunIDs {
		cancelRun(runID)
	}
	if rescanned, rescanErr := s.store.ActiveClaimedRunsForBot(ctx, id); rescanErr == nil {
		for _, runID := range rescanned {
			cancelRun(runID)
		}
	}
	if s.slots != nil {
		if len(txRes.AutomationIDs) > 0 {
			for _, runID := range s.slots.ActiveRunIDsForAutomations(txRes.AutomationIDs) {
				cancelRun(runID)
			}
		}
		for _, runID := range s.slots.ActiveRunIDsForBot(id) {
			cancelRun(runID)
		}
	}

	var canceledChatApprovals int64
	if s.chatApprovals != nil && len(txRes.ChatSessionIDs) > 0 {
		if n, cErr := s.chatApprovals.CancelBotApprovals(ctx, id, txRes.ChatSessionIDs); cErr == nil {
			canceledChatApprovals = n
		}
	}

	if s.events != nil {
		now := sqltype.NormalizeTime(time.Now())
		for _, pa := range txRes.CanceledPendingActionsDetail {
			payload := map[string]any{
				"actionID": string(pa.ID),
				"botID":    string(id),
				"state":    model.PendingActionStateCanceled,
				"origin":   "bot_disabled",
			}
			if pa.AutomationID != "" {
				payload["automationID"] = string(pa.AutomationID)
			}
			if pa.RunID != "" {
				payload["runID"] = string(pa.RunID)
			}
			if data, mErr := json.Marshal(payload); mErr == nil {
				_, _ = s.events.Publish(ctx, event.Event{
					Type: event.PendingActionUpdated,
					Time: now,
					Data: jsontext.Value(data),
				})
			}
		}
		if data, mErr := json.Marshal(map[string]any{
			"botID":                  string(id),
			"enabled":                false,
			"stopEpoch":              txRes.StopEpoch,
			"canceledPendingActions": txRes.CanceledPendingActions,
			"canceledChatApprovals":  canceledChatApprovals,
			"origin":                 "bot_disabled",
		}); mErr == nil {
			_, _ = s.events.Publish(ctx, event.Event{
				Type: event.BotUpdated,
				Time: now,
				Data: jsontext.Value(data),
			})
		}
	}

	return model.BotDisableSummary{
		Bot:                    txRes.Bot,
		StopEpoch:              txRes.StopEpoch,
		CanceledRuns:           canceledRuns,
		CanceledQueuedRuns:     txRes.CanceledQueuedRuns,
		CanceledEvents:         txRes.CanceledEvents,
		CanceledOutboxTargets:  txRes.CanceledOutboxTargets,
		CanceledPendingActions: txRes.CanceledPendingActions,
		CanceledChatApprovals:  canceledChatApprovals,
	}
}

// FinishDisableCascades runs post-commit cancellation cascades for a batch of plugin-suspended/removed Bots.
func (s *Service) FinishDisableCascades(ctx context.Context, results []db.BotDisableTxResult) {
	for _, res := range results {
		s.FinishDisableCascade(ctx, res)
	}
}

// Enable re-enables a Bot and reconciles expired schedules without starting catch-up runs.
func (s *Service) Enable(ctx context.Context, id base.BotID) (model.BotEnableSummary, error) {
	if err := id.Validate(); err != nil {
		return model.BotEnableSummary{}, err
	}
	res, err := s.store.EnableBot(ctx, id, time.Now(), s.reconcile)
	if err != nil {
		return model.BotEnableSummary{}, err
	}
	if s.events != nil {
		if data, mErr := json.Marshal(map[string]any{
			"botID":     string(id),
			"enabled":   true,
			"stopEpoch": res.Bot.StopEpoch,
			"origin":    "bot_enabled",
		}); mErr == nil {
			_, _ = s.events.Publish(ctx, event.Event{
				Type: event.BotUpdated,
				Time: sqltype.NormalizeTime(time.Now()),
				Data: jsontext.Value(data),
			})
		}
	}
	return model.BotEnableSummary{
		Bot:                  res.Bot,
		ExpiredOnceSchedules: res.ExpiredOnceSchedules,
	}, nil
}

func applyChanges(row *model.Bot, c model.BotChanges) (map[string]any, error) {
	fields := map[string]any{}
	if c.Name != nil {
		row.Name = strings.TrimSpace(*c.Name)
		fields["name"] = row.Name
	}
	if c.Description != nil {
		row.Description = *c.Description
		fields["description"] = row.Description
	}
	if c.Avatar != nil {
		row.Avatar = *c.Avatar
		fields["avatar"] = row.Avatar
	}
	if c.Model != nil {
		row.Model = strings.TrimSpace(*c.Model)
		fields["model"] = row.Model
	}
	if c.SoulPath != nil {
		row.SoulPath = strings.TrimSpace(*c.SoulPath)
		fields["soul_path"] = row.SoulPath
	}
	if c.MCPBindings != nil {
		normalized, err := model.NormalizeMCPBindings(*c.MCPBindings)
		if err != nil {
			return nil, err
		}
		encoded, err := sqltype.EncodeJSON(normalized)
		if err != nil {
			return nil, err
		}
		row.MCPBindings = encoded
		fields["mcp_bindings"] = encoded
	}
	return fields, nil
}
