package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// PluginAutomationResolver resolves symbolic $template/$config references and dynamic readiness
// for plugin-managed automations at admission time and during M3 Detach.
type PluginAutomationResolver interface {
	ResolvePluginAutomation(context.Context, string, base.TaskID, model.AutomationTemplateSpec) (model.ResolvedPluginAutomation, error)
	ResolvePluginAutomationReadOnly(context.Context, string, base.TaskID, model.AutomationTemplateSpec) (model.ResolvedPluginAutomation, error)
}

// PluginDetachResolver extends PluginAutomationResolver with ignore-enabled resolution and readiness checks for M3 Detach.
type PluginDetachResolver interface {
	CheckDetachReady(context.Context, string) (epoch, digest string, manifest model.PluginManifest, err error)
	ResolvePluginAutomationIgnoreEnabled(context.Context, string, base.TaskID, model.AutomationTemplateSpec) (model.ResolvedPluginAutomation, error)
}

// PluginAgentEnterer enters a plugin's execution scope for plugin-owned agent automation rules.
type PluginAgentEnterer interface {
	EnterPluginAgent(context.Context, string) (context.Context, string, func(), error)
}

// InstalledFunctions owns code acceptance and execution, while task owns queues.
type InstalledFunctions interface {
	BindAction(context.Context, string, jsontext.Value, ...*model.BoundAutomationAction) (model.PluginSnapshot, error)
	AcceptAction(context.Context, string, jsontext.Value, ...model.PluginActionBindings) (model.PluginSnapshot, error)
	BindDestinations(context.Context, *db.WorkspaceTx, *model.RunConfig) error
	Check(context.Context, model.PluginSnapshot) error
	RunAccepted(context.Context, *model.PluginSnapshot, *model.InvocationInput) (runtime.Result, error)
}

// SetInstalledFunctions connects installed actions before event consumers start.
func (s *Service) SetInstalledFunctions(functions InstalledFunctions) { s.installed = functions }
func (s *Service) installedContext(ctx context.Context, subject, executionID string) context.Context {
	return morningtool.WithAccess(ctx, morningtool.Access{Subject: subject, ExecutionID: executionID})
}

func (s *Service) resolvePluginAutomation(ctx context.Context, row model.Automation) (model.Automation, error) {
	resolved, _, err := s.resolvePluginAutomationWithMeta(ctx, row, false)
	return resolved, err
}

func (s *Service) resolvePluginAutomationWithMeta(ctx context.Context, row model.Automation, readOnly bool) (model.Automation, string, error) {
	if row.OwnerPlugin == "" {
		return row, "", nil
	}
	row.Subject = auth.LocalAdmin
	if row.TemplateSpecJSON.IsSQLNull() {
		return row, "", nil
	}
	spec, err := row.TemplateSpecJSON.Decode[model.AutomationTemplateSpec]()
	if err != nil {
		return row, "", model.ErrPluginAutomationSkipped.Wrap(err, "Invalid plugin automation template_spec_json")
	}
	resolver, ok := s.installed.(PluginAutomationResolver)
	if !ok || resolver == nil {
		return row, "", errors.ErrUnavailable.New("Plugin automation resolver is unavailable")
	}
	callCtx := s.installedContext(ctx, auth.LocalAdmin, "")
	var resolved model.ResolvedPluginAutomation
	if readOnly {
		resolved, err = resolver.ResolvePluginAutomationReadOnly(callCtx, row.OwnerPlugin, row.ID, spec)
	} else {
		resolved, err = resolver.ResolvePluginAutomation(callCtx, row.OwnerPlugin, row.ID, spec)
	}
	if err != nil {
		return row, "", err
	}
	if resolved.Automation != nil {
		row = *resolved.Automation
		row.Subject = auth.LocalAdmin
	}
	actionJSON, err := sqltype.EncodeJSON(resolved.Action)
	if err != nil {
		return row, "", err
	}
	rules := resolved.SessionRules
	if rules == nil {
		rules = []model.SessionRules{}
	}
	rulesJSON, err := sqltype.EncodeJSON(rules)
	if err != nil {
		return row, "", err
	}
	row.Action = actionJSON
	row.SessionRules = rulesJSON
	return row, resolved.Coalesce, nil
}

// acceptInstalled freezes an installed-function invocation. An admitted message or Channel event supplies its own
// exact source; only manual and scheduled starts enumerate SessionRules. Admitted triggers were already checked by
// sourceGrant before any source read, so only enumerated sources are checked here.
func (s *Service) acceptInstalled(ctx context.Context, row model.Automation, trigger *model.MessageInput, ev *model.EventInput) (model.PluginInvocation, error) {
	if s.installed == nil {
		return model.PluginInvocation{}, errors.ErrUnavailable.New("Installed functions are unavailable")
	}
	if trigger != nil && trigger.Installed != nil {
		return *trigger.Installed, nil
	}
	action, err := actionValue(row)
	if err != nil {
		return model.PluginInvocation{}, err
	}
	input, err := s.actionInput(ctx, row)
	if err != nil {
		return model.PluginInvocation{}, err
	}
	if err := s.populateInvocationSources(ctx, row, input, trigger, ev); err != nil {
		return model.PluginInvocation{}, err
	}
	snapshot, err := s.installed.AcceptAction(s.installedContext(ctx, row.Subject, string(input.InvocationID)), action.Tool, action.Input, action.ActionBindings())
	if err != nil {
		return model.PluginInvocation{}, err
	}
	return model.PluginInvocation{Snapshot: snapshot, Input: *input, Subject: row.Subject}, nil
}

// sourceGrant is the single source-read authorization for Automation admission and execution: the Automation's
// current principal must read the source Channel. Source identities and event data never grant authority.
func (s *Service) sourceGrant(ctx context.Context, subject string, id base.ChannelID) error {
	p, err := s.accounts.Get(ctx, subject)
	if err != nil {
		return err
	}
	if p == nil || !p.CanReadChannel(string(id)) {
		return errors.ErrPermissionDenied
	}
	return nil
}

func installedConfig(row model.Automation, accepted model.PluginInvocation, trigger *model.MessageInput, at time.Time) model.RunConfig {
	return model.RunConfig{Plugin: &accepted.Snapshot, Invocation: &accepted.Input, Subject: accepted.Subject, Name: row.Name, TriggerMessage: trigger, Sessions: model.InvocationSourceRefs(accepted.Input.Sources), MaxParallel: 1, EndAt: at}
}

func (s *Service) executeInstalled(ctx context.Context, run execution.Run, flow *workflow.Flow, cfg model.RunConfig) (workflow.Outcome, error) {
	if s.installed == nil || cfg.Plugin == nil || cfg.Invocation == nil {
		return workflow.Outcome{}, errors.ErrUnavailable.New("Installed action snapshot is unavailable")
	}
	if err := s.authorize(ctx, cfg.Subject); err != nil {
		return workflow.Outcome{}, err
	}
	paths, err := s.actionTargets(ctx, &cfg.Invocation.Arguments, false, nil)
	if err != nil {
		return workflow.Outcome{}, err
	}
	cfg.Invocation.Paths = paths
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
		Sessions:        cfg.Sessions,
		ParentRunID:     run.ID,
		ParentOneOff:    cfg.OneOff,
	})
	ctx = installRunPermissions(ctx, run, cfg, automationID, trig)
	var result runtime.Result
	err = flow.Do(ctx, workflow.StepSpec{Name: "installed_function", Input: new(workflowdb.NewContent(run.ID, "json", string(cfg.Plugin.Arguments)))}, func(ctx context.Context, step *workflow.Step) error {
		var err error
		result, err = s.installed.RunAccepted(ctx, cfg.Plugin, cfg.Invocation)
		if err != nil && result.ReceiptID != "" && errors.Describe(err).Kind == errors.Internal {
			event := zerolog.Ctx(ctx).Error().Str("runID", string(run.ID)).Str("receiptID", result.ReceiptID).Str("requestID", cfg.Plugin.RequestID)
			runtime.WithDiagnostic(event, err).Interface("error", errors.Describe(errors.ErrInternal)).Msg("Run-owned script failed")
			err = errors.ErrInternal.Wrap(err, "")
		}
		raw, encodeErr := json.Marshal(result)
		if encodeErr != nil {
			return encodeErr
		}
		return step.Result(err, new(workflowdb.NewContent(run.ID, "json", string(raw))))
	})
	status := "succeeded"
	if err == nil && cfg.Plugin.Tool.PartialStatus {
		var method struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(result.Output, &method) == nil && method.Status == "partial" {
			status = method.Status
		}
	}
	collector := model.RunCollectorFrom(ctx)
	return workflow.Outcome{
		Status:       status,
		Result:       result.Output,
		InsertedRows: collector.InsertedRows(),
		Usage:        collector.Usage(),
		Facts:        marshalRunFacts(collector),
	}, err
}

// startTriggerRun runs one admitted message or Channel event through the per-key latest/FIFO queue
// for installed-function, script, or agent Automations.
func (s *Service) startTriggerRun(ctx context.Context, key messageKey, slot *messageSlot, row model.Automation, action model.BoundAutomationAction, trigger *messageTrigger) (messageOutcome, error) {
	var accepted *model.PluginInvocation
	subject := row.Subject
	if action.Kind == "tool" {
		accepted = trigger.installed()
		if accepted == nil {
			return messageFailed, errors.ErrInvalidArgument.New("Execution has no installed tool")
		}
		subject = accepted.Subject
	}
	effective, stopEpoch, effErr := s.store.AutomationEffectiveState(ctx, row)
	if effErr != nil {
		return messageFailed, effErr
	}
	if !effective || trigger.botID != string(row.BotID) || trigger.botStopEpoch != stopEpoch {
		return messageFailed, errors.ErrUnavailable.New("Automation is disabled")
	}
	if key.session.ChannelID != "" {
		if err := s.sourceGrant(ctx, subject, key.session.ChannelID); err != nil {
			return messageFailed, err
		}
	}
	var state model.AutomationSessionState
	if key.session.ChannelID != "" {
		var sErr error
		state, sErr = s.store.AutomationSessionState(ctx, key.automationID, key.session.ChannelID, key.session.SessionID)
		if sErr != nil {
			return messageFailed, sErr
		}
	}
	var cfg model.RunConfig
	var isEvent bool
	var eventDepth int
	if action.Kind == "tool" {
		if trigger.invocation != nil {
			cfg = installedConfig(row, *accepted, nil, trigger.arrived)
			isEvent = true
			if accepted.Input.Event != nil {
				eventDepth = accepted.Input.Event.Depth
			}
		} else {
			cloned := *accepted
			cloned.Input.Sources = slices.Clone(accepted.Input.Sources)
			cfg = installedConfig(row, cloned, &trigger.message, trigger.arrived)
		}
	} else {
		if trigger.event != nil {
			var err error
			cfg, err = s.actionSnapshot(ctx, row, action, trigger.arrived, nil, trigger.event)
			if err != nil {
				return messageFailed, err
			}
			isEvent = true
			eventDepth = trigger.event.Depth
		} else {
			msg := trigger.message
			var err error
			cfg, err = s.actionSnapshot(ctx, row, action, trigger.arrived, &msg, nil)
			if err != nil {
				return messageFailed, err
			}
		}
	}
	if isEvent {
		cfg.Origin = model.RunOrigin{Kind: model.RunOriginEvent, ChannelID: key.session.ChannelID, SessionID: key.session.SessionID}
	} else {
		trigger.initWindowBounds()
		win := computeMessageWindow(state, trigger.firstTriggerAt, trigger.latestTriggerAt, trigger.latestTriggerMsgID)
		if cfg.Invocation != nil {
			cfg.Invocation.MaterialWindow = win
			if len(cfg.Invocation.Sources) > 0 {
				cp := *win
				cfg.Invocation.Sources[0].Window = &cp
			}
		}
		cfg.Origin = model.RunOrigin{Kind: model.RunOriginMessage, ChannelID: key.session.ChannelID, SessionID: key.session.SessionID, MessageID: trigger.message.ID}
	}
	if cfg.Governance == nil {
		gov, mode, gErr := s.ruleRunIdentity(ctx, row, false)
		if gErr != nil {
			return messageFailed, gErr
		}
		cfg.Governance = gov
		cfg.PermissionMode = mode
	}
	if row.BotID != "" && cfg.Governance.BotStopEpoch != stopEpoch {
		return messageFailed, errors.ErrUnavailable.New("Automation is disabled")
	}
	cfg.BotID = row.BotID
	cfg.BotStopEpoch = stopEpoch
	cfg.Governance.BotStopEpoch = stopEpoch
	if eventDepth > cfg.Governance.EventDepth {
		cfg.Governance.EventDepth = eventDepth
	}
	cfg.RecentMessages = row.RecentMessages
	cfg.EventSequence = trigger.sequence
	cfg.EventID = trigger.eventID
	var deadline time.Time
	if s.runTimeoutSeconds > 0 {
		deadline = time.Now().Add(time.Duration(s.runTimeoutSeconds) * time.Second)
	}
	s.mu.Lock()
	run, capacity, err := s.startImmediate(ctx, row, cfg, execution.Run{MaxParallel: int(cfg.MaxParallel), ChannelID: string(key.session.ChannelID), SessionID: key.session.SessionID, DeadlineAt: deadline}, s.executeMessage, nil, true)
	slot.runID = run.ID
	s.mu.Unlock()
	if err == nil && trigger.eventID != "" {
		s.publishOutcomeUpdated(ctx, []string{trigger.eventID})
	}
	if err != nil {
		if errors.Is(err, db.ErrAttemptUnavailable) {
			pending, err := s.store.EventExecutionPending(ctx, trigger.sequence, key.automationID)
			if err != nil {
				return messageFailed, err
			}
			if pending {
				return messageCapacity, nil
			}
			return messageSettled, nil
		}
		if capacity {
			return messageCapacity, nil
		}
		return messageFailed, err
	}
	if err := s.engine.Wait(ctx, run.ID); err != nil {
		return messageFailed, err
	}
	finished, err := s.records.Run(ctx, run.ID)
	if err != nil {
		return messageFailed, err
	}
	if finished.Status != "succeeded" {
		if finished.Status == "canceled" {
			return messageCanceled, safeRunFailureError(action.Kind, run.ID, finished.Status, finished.Error)
		}
		return messageFailed, safeRunFailureError(action.Kind, run.ID, finished.Status, finished.Error)
	}
	return messageDone, nil
}

var (
	reSafePolicyMode          = regexp.MustCompile(`^Permission mode "(?:read_only|standard|full_access)" blocks "[a-zA-Z0-9_.*-]+" in background runs\.$`)
	reSafeScriptBudget        = regexp.MustCompile(`^Script (?:output bytes|time|steps|memory|call|runtime) budget exceeded\b`)
	reScriptFilePrefix        = regexp.MustCompile(`^[a-zA-Z0-9_./-]+\.(?:[jt]s|mjs|cjs):\s*`)
	reScriptMissingDefault    = regexp.MustCompile(`^[a-zA-Z0-9_./-]+\.(?:[jt]s|mjs|cjs): Script must export a default function; export a default function returning JSON$`)
	reScriptUnresolvedPromise = regexp.MustCompile(`^[a-zA-Z0-9_./-]+\.(?:[jt]s|mjs|cjs): (?:Module|Script) left an unresolved promise; export a default function returning JSON$`)
)

// safeRunFailureError builds a safe, bounded operational error from a finished Run so arbitrary
// script/plugin exception bodies (which may echo trigger messages or secrets) never leak into
// event_executions.reason or service logs, while trusted operational diagnostics remain intact.
func safeRunFailureError(actionKind string, runID base.RunID, status, rawErr string) error {
	raw := strings.TrimSpace(rawErr)
	isScriptFormatted := strings.Contains(raw, "; export a default function returning JSON") || reScriptFilePrefix.MatchString(strings.SplitN(raw, "\n", 2)[0])
	if status == "canceled" {
		if raw != "" && !isScriptFormatted {
			return errors.ErrCanceled.New(truncateReason(raw, 512))
		}
		return errors.ErrCanceled.New(truncateReason(fmt.Sprintf("Run canceled (see run %s)", runID), 512))
	}
	label := "Automation action"
	switch actionKind {
	case "script":
		label = "Script execution"
	case "tool":
		label = "Installed tool"
	case "agent":
		label = "Agent run"
	}
	if raw == "" {
		return errors.ErrInternal.New(truncateReason(fmt.Sprintf("%s ended with status %s (see run %s)", label, status, runID), 512))
	}
	if raw == "Execution deadline exceeded" {
		return errors.ErrDeadlineExceeded.New(raw)
	}
	if reSafePolicyMode.MatchString(raw) || strings.HasPrefix(raw, "Background runs cannot ") {
		return errors.ErrPermissionDenied.New(truncateReason(raw, 512))
	}
	switch raw {
	case "Automation is disabled",
		"Bot is disabled or stopped",
		"Bot is disabled",
		"Bot is unavailable",
		"Work returned invalid result JSON",
		"Work returned an invalid terminal state",
		"Script runtime failed":
		return errors.ErrInternal.New(raw)
	}
	if reSafeScriptBudget.MatchString(raw) {
		return errors.ErrResourceExhausted.New(truncateReason(fmt.Sprintf("Script resource budget exceeded (see run %s)", runID), 512))
	}

	if actionKind == "script" || actionKind == "tool" || isScriptFormatted {
		if reScriptMissingDefault.MatchString(raw) {
			return errors.ErrInvalidArgument.New(truncateReason(fmt.Sprintf("%s failed: missing default export (see run %s)", label, runID), 512))
		}
		if reScriptUnresolvedPromise.MatchString(raw) {
			return errors.ErrInvalidArgument.New(truncateReason(fmt.Sprintf("%s failed: unresolved promise (see run %s)", label, runID), 512))
		}
		return errors.ErrInternal.New(truncateReason(fmt.Sprintf("%s failed (see run %s)", label, runID), 512))
	}
	return errors.ErrInternal.New(truncateReason(raw, 512))
}
