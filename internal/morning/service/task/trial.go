package task

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/workflow"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const trialRunRetention = 24 * time.Hour

// Trial simulates an Automation without producing any business side effects (zero Outbox, pending_actions,
// channel network calls, or session watermarks).
// Function and script actions return only the step-by-step evaluation chain without executing external code;
// agent actions run in an isolated run_kind="trial" workflow Run with DryRun=true.
func (s *Service) Trial(ctx context.Context, subject string, id base.TaskID, in model.TrialInput) (model.TrialResult, error) {
	if err := id.Validate(); err != nil {
		return model.TrialResult{}, err
	}
	if err := s.authorize(ctx, subject); err != nil {
		return model.TrialResult{}, err
	}
	row, err := s.store.Automation(ctx, id)
	if err != nil {
		return model.TrialResult{}, err
	}
	if row.OwnerPlugin != "" {
		resolved, rErr := s.resolvePluginAutomation(ctx, row)
		if rErr != nil {
			return model.TrialResult{}, rErr
		}
		row = resolved
	}
	action, err := actionValue(row)
	if err != nil {
		return model.TrialResult{}, err
	}

	result := model.TrialResult{
		AutomationID:    row.ID,
		ActionKind:      action.Kind,
		Steps:           make([]model.TrialDecisionStep, 0, 4),
		ProposedReplies: []model.TrialProposedReply{},
		ProposedActions: []model.TrialProposedAction{},
	}

	effective, stopEpoch, effErr := s.store.AutomationEffectiveState(ctx, row)
	if effErr != nil {
		return result, effErr
	}
	matched := true
	var trigMsg *model.MessageInput
	var trigEvent *model.EventInput
	var sampleSession *model.SessionRef

	switch row.Trigger {
	case "message":
		if in.Message != nil {
			if err := in.Message.ChannelID.Validate(); err != nil {
				return result, err
			}
			if !base.ValidKey(in.Message.SessionID) {
				return result, errors.ErrInvalidArgument.New("Trial message requires a valid sessionID")
			}
			msg := model.MessageInput{
				ID:            cmp.Or(in.Message.MessageID, "trial-msg"),
				ChannelID:     in.Message.ChannelID,
				SessionID:     in.Message.SessionID,
				SenderID:      cmp.Or(in.Message.SenderID, "trial-sender"),
				SenderName:    cmp.Or(in.Message.SenderName, "Trial User"),
				Content:       in.Message.Content,
				IsSelf:        in.Message.IsSelf,
				IsMentionSelf: in.Message.IsMentionSelf,
				Time:          sqltype.NormalizeTime(time.Now()),
				Type:          base.MessageTypeText,
			}
			_ = s.identifySender(ctx, &msg)
			evalRow := row
			evalRow.Enabled = true
			ok, missReason, mErr := matchesWithTargets(evalRow, &msg, s.labelLookup(), s.sessionTargets)
			if mErr != nil {
				return result, mErr
			}
			matched = ok
			trigMsg = &msg
			sampleSession = &model.SessionRef{ChannelID: msg.ChannelID, SessionID: msg.SessionID}
			detail := fmt.Sprintf("Synthetic message on %s/%s matched=%v (effectiveEnabled=%v)", msg.ChannelID, msg.SessionID, matched, effective)
			if !matched && missReason != "" {
				detail += "; reason: " + missReason
			} else if matched && msg.MatchedPrefix != "" {
				detail += fmt.Sprintf("; matchedPrefix=%q", msg.MatchedPrefix)
			}
			result.Steps = append(result.Steps, model.TrialDecisionStep{Step: "rule_match", Passed: matched, Detail: detail})
		} else {
			result.Steps = append(result.Steps, model.TrialDecisionStep{
				Step:   "rule_match",
				Passed: true,
				Detail: fmt.Sprintf("No synthetic message supplied; trigger=message effectiveEnabled=%v", effective),
			})
		}
	case "event":
		if in.Event != nil {
			if in.Event.ChannelID != "" {
				if err := in.Event.ChannelID.Validate(); err != nil {
					return result, err
				}
			} else if !strings.HasPrefix(in.Event.Type, "plugin.") {
				return result, errors.ErrInvalidArgument.New("Trial non-plugin event requires a valid channelID")
			}
			evData := in.Event.Data
			if len(evData) == 0 {
				evData = jsontext.Value(`{}`)
			}
			if in.Event.SessionID != "" {
				var fields map[string]jsontext.Value
				if err := json.Unmarshal(evData, &fields); err != nil || fields == nil {
					return result, errors.ErrInvalidArgument.New("Invalid trial event data JSON")
				}
				rawSessionID, err := json.Marshal(in.Event.SessionID)
				if err != nil {
					return result, errors.ErrInvalidArgument.Wrap(err, "Invalid trial event sessionID")
				}
				fields["sessionID"] = rawSessionID
				merged, err := json.Marshal(fields, json.Deterministic(true))
				if err != nil {
					return result, errors.ErrInvalidArgument.Wrap(err, "Invalid trial event data JSON")
				}
				evData = merged
			}
			evIn := &model.EventInput{
				ChannelID: in.Event.ChannelID,
				Type:      in.Event.Type,
				Time:      sqltype.NormalizeTime(time.Now()),
				Data:      evData,
			}
			evalRow := row
			evalRow.Enabled = true
			eventTypeOK := !event.AutomationExcluded(in.Event.Type) && matchesAnyEventPattern(row.Events, in.Event.Type)
			parsedEvData, parseErr := sqltype.ParseJSON(evData)
			if parseErr != nil {
				return result, errors.ErrInvalidArgument.Wrap(parseErr, "Invalid trial event data JSON")
			}
			evLog := model.EventLog{ChannelID: in.Event.ChannelID, SessionID: in.Event.SessionID, Type: in.Event.Type, Data: parsedEvData}
			scopeOK, mErr := matchesEvent(evalRow, evLog.Event(), s.labelLookup(), s.sessionTargets)
			if mErr != nil {
				return result, mErr
			}
			matched = eventTypeOK && scopeOK
			trigEvent = evIn
			sessID := cmp.Or(in.Event.SessionID, model.EventSessionID(evData))
			if in.Event.ChannelID != "" && sessID != "" {
				sampleSession = &model.SessionRef{ChannelID: in.Event.ChannelID, SessionID: sessID}
			}
			detail := fmt.Sprintf("Synthetic event %q on %s matched=%v (effectiveEnabled=%v)", in.Event.Type, in.Event.ChannelID, matched, effective)
			result.Steps = append(result.Steps, model.TrialDecisionStep{Step: "rule_match", Passed: matched, Detail: detail})
		} else {
			result.Steps = append(result.Steps, model.TrialDecisionStep{
				Step:   "rule_match",
				Passed: true,
				Detail: fmt.Sprintf("No synthetic event supplied; trigger=event events=%v effectiveEnabled=%v", []string(row.Events), effective),
			})
		}
	default:
		result.Steps = append(result.Steps, model.TrialDecisionStep{
			Step:   "rule_match",
			Passed: true,
			Detail: fmt.Sprintf("Trigger=%s effectiveEnabled=%v", row.Trigger, effective),
		})
	}
	result.Matched = matched

	gov, mode, err := s.ruleRunIdentity(ctx, row, action.Kind != "agent")
	if err != nil {
		return result, err
	}
	gov.BotStopEpoch = stopEpoch
	gov.DryRun = true
	permPassed := true
	var permNotes []string
	if sampleSession != nil {
		if err := s.sourceGrant(ctx, row.Subject, sampleSession.ChannelID); err != nil {
			permPassed = false
			permNotes = append(permNotes, fmt.Sprintf("source read denied for %s", sampleSession.ChannelID))
		}
	}
	permNotes = append(permNotes, fmt.Sprintf("permissionMode=%s", mode))
	if row.DebounceSeconds > 0 {
		permNotes = append(permNotes, fmt.Sprintf("debounce=%ds", row.DebounceSeconds))
	}
	result.Steps = append(result.Steps, model.TrialDecisionStep{
		Step:   "permissions",
		Passed: permPassed,
		Detail: strings.Join(permNotes, "; "),
	})

	if action.Kind != "agent" {
		result.Steps = append(result.Steps, model.TrialDecisionStep{
			Step:   "execution",
			Passed: true,
			Detail: fmt.Sprintf("Dry-run chain only: %s actions are never executed during trial.", action.Kind),
		})
		return result, nil
	}
	if !matched || !permPassed {
		result.Steps = append(result.Steps, model.TrialDecisionStep{
			Step:   "execution",
			Passed: false,
			Detail: "Skipped dry-run agent execution because rule match or permissions check did not pass.",
		})
		return result, nil
	}
	if s.agents == nil || s.catalog == nil || s.models == nil || s.modelClient == nil {
		return result, errors.ErrUnavailable.New("Agent runtime is unavailable")
	}

	cutoff := sqltype.NormalizeTime(time.Now())
	cfg, err := s.actionSnapshot(ctx, row, action, cutoff, trigMsg, trigEvent)
	if err != nil {
		return result, err
	}
	cfg.BotID = gov.BotID
	cfg.BotStopEpoch = gov.BotStopEpoch
	cfg.Governance = gov
	cfg.PermissionMode = mode
	cfg.Origin = model.RunOrigin{Kind: model.RunOriginAPI, Subject: subject}
	if trigMsg != nil {
		cfg.Origin = model.RunOrigin{Kind: model.RunOriginMessage, ChannelID: trigMsg.ChannelID, SessionID: trigMsg.SessionID, MessageID: trigMsg.ID}
	} else if trigEvent != nil {
		sessID := ""
		if sampleSession != nil {
			sessID = sampleSession.SessionID
		}
		cfg.Origin = model.RunOrigin{Kind: model.RunOriginEvent, ChannelID: trigEvent.ChannelID, SessionID: sessID}
	}
	rawCfg, err := sqltype.EncodeJSON(cfg)
	if err != nil {
		return result, err
	}

	recorder := &morningtool.TrialRecorder{}
	var deadline time.Time
	if s.runTimeoutSeconds > 0 {
		deadline = cutoff.Add(time.Duration(s.runTimeoutSeconds) * time.Second)
	}
	runSpec := execution.Run{
		AutomationID: string(row.ID),
		OriginKind:   cfg.Origin.Kind,
		BotID:        string(cfg.BotID),
		RunKind:      model.RunKindTrial,
		Title:        row.Name + " (trial)",
		Config:       rawCfg,
		MaxParallel:  int(cfg.MaxParallel),
		DeadlineAt:   deadline,
	}
	if sampleSession != nil {
		runSpec.ChannelID = string(sampleSession.ChannelID)
		runSpec.SessionID = sampleSession.SessionID
	}

	var (
		resMu          sync.Mutex
		outcomeSummary string
		outcomeUsage   *llm.Usage
		settled        = make(chan struct{})
	)
	singlePerRule := row.Trigger != "message" && row.Trigger != "event"
	opts := workflow.StartOptions{
		Background:  true,
		GroupLimits: s.groupLimitsFor(ctx, row.ID, singlePerRule),
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return result, errors.ErrUnavailable.New("Automation service is closed")
	}
	started, err := s.engine.StartWithOptions(ctx, runSpec, opts, func(workCtx context.Context, run execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
		collector := model.NewRunCollector()
		workCtx = model.WithRunCollector(workCtx, collector)
		workCtx = withTrialRecorder(workCtx, recorder)
		outcome, runErr := s.executeAgent(workCtx, run, flow, cfg)
		resMu.Lock()
		outcomeUsage = outcome.Usage
		if len(outcome.Result) > 0 {
			var parsed struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(outcome.Result, &parsed) == nil {
				outcomeSummary = parsed.Text
			}
		}
		resMu.Unlock()
		return outcome, runErr
	}, func(_ context.Context, finishedRun execution.Run) error {
		defer close(settled)
		s.mu.Lock()
		delete(s.activeTrials, finishedRun.ID)
		s.mu.Unlock()
		return nil
	})
	if err == nil && gov.BotID != "" {
		if s.activeTrials == nil {
			s.activeTrials = make(map[base.RunID]base.BotID)
		}
		s.activeTrials[started.ID] = gov.BotID
	}
	s.mu.Unlock()
	if err != nil {
		return result, err
	}
	if gov.BotID != "" {
		botNow, bErr := s.store.Bot(ctx, gov.BotID)
		if bErr != nil || !botNow.Enabled || botNow.StopEpoch != gov.BotStopEpoch {
			_ = s.engine.Cancel(started.ID)
			return result, errors.ErrConflict.New("Bot is disabled or stopped")
		}
	}
	if err := s.engine.Wait(ctx, started.ID); err != nil {
		return result, err
	}
	select {
	case <-settled:
	case <-ctx.Done():
		return result, ctx.Err()
	}
	finished, err := s.records.Run(ctx, started.ID)
	if err != nil {
		return result, err
	}
	resMu.Lock()
	finalSummary := outcomeSummary
	finalUsage := outcomeUsage
	resMu.Unlock()

	result.Executed = true
	result.RunID = started.ID
	result.Summary = cmp.Or(finalSummary, finished.Summary)
	result.Usage = finalUsage
	for _, r := range recorder.Replies() {
		result.ProposedReplies = append(result.ProposedReplies, model.TrialProposedReply{
			Tool:       r.Tool,
			Mode:       r.Mode,
			HoldReason: r.HoldReason,
			Targets:    r.Targets,
			Contents:   r.Contents,
			Reason:     r.Reason,
		})
	}
	for _, a := range recorder.Actions() {
		result.ProposedActions = append(result.ProposedActions, model.TrialProposedAction{
			Tool:       a.Tool,
			Args:       a.Args,
			ArgsDigest: a.ArgsDigest,
		})
	}
	result.Steps = append(result.Steps, model.TrialDecisionStep{
		Step:   "execution",
		Passed: finished.Status == "succeeded",
		Detail: fmt.Sprintf("Isolated dry-run %s finished with status=%s (%d proposed replies, %d proposed actions)", started.ID, finished.Status, len(result.ProposedReplies), len(result.ProposedActions)),
	})
	return result, nil
}

// PruneTrialRuns deletes expired terminal run_kind="trial" runs from workflow.db without touching normal runs.
func (s *Service) PruneTrialRuns(ctx context.Context, now time.Time) (int64, error) {
	if s.records == nil {
		return 0, nil
	}
	return s.records.PruneRunsByKind(ctx, model.RunKindTrial, now.Add(-trialRunRetention))
}
