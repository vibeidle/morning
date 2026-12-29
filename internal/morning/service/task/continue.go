package task

import (
	"cmp"
	"context"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ContinueTargetReader resolves a parent Run, optional RunAssignment, resumable Agent session,
// and prompt cache key without importing service/execution.
type ContinueTargetReader func(context.Context, base.RunID) (model.ContinueRunTarget, error)

// SetContinueTargetReader injects the execution-owned strict Run continuation target resolver.
func (s *Service) SetContinueTargetReader(fn ContinueTargetReader) {
	if s != nil {
		s.continueTargetReader = fn
	}
}

type agentSessionResolver interface {
	ResolveSession(context.Context, base.AgentSessionID, string, string) (base.AgentSessionID, error)
}

type agentSessionInspector interface {
	Active(base.AgentSessionID) bool
}

func isActiveRunStatus(status string) bool {
	return !model.IsTerminalRunStatus(status)
}

// ContinueRun admits a new Agent Run continuing the exact same Agent loop session of a terminal Agent Run.
// Admission serializes on Lane "agent-session:<id>" inside the DB transaction so concurrent continuations
// return ErrConflict (HTTP 409) instead of admitting a doomed Run.
func (s *Service) ContinueRun(ctx context.Context, subject string, origin model.RunOrigin, runID base.RunID, in model.ContinueRunInput) (execution.Run, error) {
	if err := s.authorize(ctx, subject); err != nil {
		return execution.Run{}, err
	}
	if err := runID.Validate(); err != nil {
		return execution.Run{}, err
	}
	if strings.TrimSpace(in.Prompt) == "" || strings.ContainsRune(in.Prompt, 0) {
		return execution.Run{}, errors.ErrInvalidArgument.New("Continuation prompt is required")
	}
	if in.MaxSteps < 0 || in.MaxSteps > 256 {
		return execution.Run{}, errors.ErrInvalidArgument.New("Agent maxSteps must be between 0 and 256")
	}
	if strings.ContainsRune(in.Model, 0) {
		return execution.Run{}, errors.ErrInvalidArgument.New("Invalid model ID")
	}
	if s.agents == nil || s.continueTargetReader == nil {
		return execution.Run{}, errors.ErrUnavailable.New("Agent runtime is unavailable")
	}

	target, err := s.continueTargetReader(ctx, runID)
	if err != nil {
		return execution.Run{}, err
	}
	parentRun := target.Run
	assignment := target.Assignment
	if parentRun.RunKind == model.RunKindTrial {
		return execution.Run{}, errors.ErrInvalidArgument.New("Trial runs cannot be continued")
	}
	if isActiveRunStatus(parentRun.Status) {
		return execution.Run{}, errors.ErrConflict.New("Run must be in a terminal state to continue")
	}

	var parentCfg model.RunConfig
	if !parentRun.Config.IsSQLNull() {
		parsedCfg, decErr := parentRun.Config.Decode[model.RunConfig]()
		if decErr != nil {
			return execution.Run{}, errors.ErrInternal.New("Stored run configuration is invalid")
		}
		parentCfg = parsedCfg
	}
	if parentCfg.Governance != nil && parentCfg.Governance.DryRun {
		return execution.Run{}, errors.ErrInvalidArgument.New("Trial runs cannot be continued")
	}
	if parentCfg.Action == nil || parentCfg.Action.Kind != "agent" {
		return execution.Run{}, errors.ErrInvalidArgument.New("Only agent Runs can be continued")
	}

	agentLoopSessionID := target.SessionID
	inheritedCacheKey := target.CacheKey
	if agentLoopSessionID == "" {
		return execution.Run{}, errors.ErrInvalidArgument.New("Run has no resumable agent session")
	}
	if err := agentLoopSessionID.Validate(); err != nil {
		return execution.Run{}, errors.ErrInvalidArgument.New("Run has an invalid agent session ID")
	}
	if resolver, ok := s.agents.(agentSessionResolver); ok {
		if _, err := resolver.ResolveSession(ctx, agentLoopSessionID, "", ""); err != nil {
			return execution.Run{}, err
		}
	}
	if inspector, ok := s.agents.(agentSessionInspector); ok && inspector.Active(agentLoopSessionID) {
		return execution.Run{}, errors.ErrConflict.New("Agent session already has an active run")
	}

	if assignment != nil && assignment.Status == "claimed" && !isActiveRunStatus(parentRun.Status) {
		_ = s.store.SettleAssignment(ctx, parentRun.ID, parentRun.Status, parentRun.Error, parentRun.FinishedAt, parentRun.ResultContentID, true)
	}

	inheritedSkills, err := s.effectiveSkills(ctx, "", parentCfg.Action.Prompt)
	if err != nil {
		return execution.Run{}, err
	}
	var prefix strings.Builder
	for i, sk := range inheritedSkills {
		if i > 0 {
			prefix.WriteByte(' ')
		}
		prefix.WriteByte('/')
		prefix.WriteString(string(sk.ID))
	}
	if prefix.Len() > 0 {
		prefix.WriteString("\n\n")
	}

	action := *parentCfg.Action
	action.Prompt = prefix.String() + in.Prompt
	if modelID := strings.TrimSpace(in.Model); modelID != "" {
		action.Model = modelID
	}
	if in.MaxSteps > 0 {
		action.MaxSteps = in.MaxSteps
	}

	nextOrigin := origin
	if nextOrigin.Kind == "" {
		nextOrigin.Kind = model.RunOriginAPI
	}
	if nextOrigin.Subject == "" {
		nextOrigin.Subject = subject
	}
	nextOrigin.ContinuesRunID = runID

	var gov *model.RunGovernance
	botID := parentCfg.BotID
	botStopEpoch := parentCfg.BotStopEpoch
	if parentCfg.Governance != nil {
		cp := *parentCfg.Governance
		gov = &cp
	}
	if botID != "" {
		botRow, botErr := s.store.Bot(ctx, botID)
		if botErr != nil {
			return execution.Run{}, botErr
		}
		if !botRow.Enabled {
			return execution.Run{}, errors.ErrConflict.New("Bot is disabled")
		}
		botStopEpoch = botRow.StopEpoch
		if gov != nil {
			gov.BotStopEpoch = botStopEpoch
		}
	} else if parentRun.AutomationID != "" && gov == nil {
		if ruleRow, rErr := s.store.Automation(ctx, base.TaskID(parentRun.AutomationID)); rErr == nil {
			if built, _, bErr := s.ruleRunIdentity(ctx, ruleRow, false); bErr == nil {
				built.PermissionMode = cmp.Or(parentCfg.PermissionMode, model.ChatPermissionStandard)
				gov = built
				botID = built.BotID
				botStopEpoch = built.BotStopEpoch
			}
		}
	}

	newRunID := base.NewRunID()
	newCfg := model.RunConfig{
		Name:               parentCfg.Name,
		Subject:            subject,
		Origin:             nextOrigin,
		RunKind:            parentRun.RunKind,
		Action:             &action,
		Sessions:           slices.Clone(parentCfg.Sessions),
		RecentMessages:     parentCfg.RecentMessages,
		MaxSteps:           cmp.Or(in.MaxSteps, parentCfg.MaxSteps, action.MaxSteps, 32),
		MaxParallel:        cmp.Or(parentCfg.MaxParallel, 8),
		EndAt:              parentCfg.EndAt,
		PermissionMode:     parentCfg.PermissionMode,
		AgentLoopSessionID: agentLoopSessionID,
		CacheKey:           inheritedCacheKey,
		BotID:              botID,
		BotStopEpoch:       botStopEpoch,
		Governance:         gov,
	}
	rawCfg, err := sqltype.EncodeJSON(newCfg)
	if err != nil {
		return execution.Run{}, err
	}

	lane := "agent-session:" + string(agentLoopSessionID)
	unlockSession := s.store.LockAgentSession(agentLoopSessionID)
	if resolver, ok := s.agents.(agentSessionResolver); ok {
		if _, err := resolver.ResolveSession(ctx, agentLoopSessionID, "", ""); err != nil {
			unlockSession()
			return execution.Run{}, err
		}
	}
	if inspector, ok := s.agents.(agentSessionInspector); ok && inspector.Active(agentLoopSessionID) {
		unlockSession()
		return execution.Run{}, errors.ErrConflict.New("Agent session already has an active run")
	}
	row, err := s.AdmitOneOffExclusive(ctx, model.RunAssignment{
		ID:           newRunID,
		AutomationID: base.TaskID(parentRun.AutomationID),
		BotID:        string(botID),
		BotStopEpoch: botStopEpoch,
		Lane:         lane,
		Subject:      subject,
		OriginKind:   nextOrigin.Kind,
		Config:       rawCfg,
	}, nil)
	unlockSession()
	if err != nil {
		return execution.Run{}, err
	}
	if recorded, recErr := s.records.Run(ctx, row.ID); recErr == nil {
		return recorded, nil
	}
	return row.Run(), nil
}
