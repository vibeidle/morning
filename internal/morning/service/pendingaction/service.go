// Package pendingaction manages background Run write-tool approvals, two-phase CAS dispatch,
// built-in morning.db atomic commits, startup recovery, and uncertain resolution.
package pendingaction

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Accounts revalidates current administrator credentials on every decision or resolution.
type Accounts interface {
	Get(context.Context, string) (*auth.Principal, error)
}

// Publisher emits administrator-only real-time notifications when pending actions change state.
type Publisher interface {
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// Service owns background Run pending_actions queueing, approval dispatch, recovery, and resolution.
type Service struct {
	store    *db.Store
	accounts Accounts
	catalog  *morningtool.Catalog
	events   Publisher
	now      func() time.Time
}

// New creates a pending action service backed by morning.db and the shared tool catalog.
func New(store *db.Store, accounts Accounts, catalog *morningtool.Catalog, events Publisher) *Service {
	return &Service{
		store:    store,
		accounts: accounts,
		catalog:  catalog,
		events:   events,
		now:      time.Now,
	}
}

// SetCatalog injects the shared tool catalog when assembled after Service construction.
func (s *Service) SetCatalog(catalog *morningtool.Catalog) {
	s.catalog = catalog
}

func (s *Service) currentTime() time.Time {
	if s.now != nil {
		return sqltype.NormalizeTime(s.now())
	}
	return sqltype.NormalizeTime(time.Now())
}

func (s *Service) authorizeAdmin(ctx context.Context, subject string) (*auth.Principal, error) {
	if strings.TrimSpace(subject) == "" {
		return nil, errors.ErrUnauthenticated
	}
	if s.accounts == nil {
		return nil, errors.ErrUnavailable.New("Account service is unavailable")
	}
	p, err := s.accounts.Get(ctx, subject)
	if err != nil {
		return nil, err
	}
	if p == nil || !p.IsAdmin() {
		return nil, errors.ErrPermissionDenied
	}
	return p, nil
}

// EnqueuePendingAction persists a deduplicated background Run write-tool approval request,
// isolating sensitive argument fields away from pending_actions.args_json into approval_secrets.
func (s *Service) EnqueuePendingAction(ctx context.Context, in morningtool.PendingActionEnqueueInput) (model.PendingAction, bool, error) {
	now := s.currentTime()
	argsBytes := in.Args
	if len(argsBytes) == 0 {
		argsBytes = jsontext.Value(`{}`)
	}
	sanitizedArgs, secretsJSON, hasSecrets, err := morningtool.IsolateSensitiveArgs(argsBytes)
	if err != nil {
		return model.PendingAction{}, false, errors.ErrInvalidArgument.Wrap(err, "Invalid action arguments JSON")
	}
	parsedArgs, err := sqltype.ParseJSON(sanitizedArgs)
	if err != nil {
		return model.PendingAction{}, false, errors.ErrInvalidArgument.Wrap(err, "Invalid action arguments JSON")
	}
	secretRef := ""
	secretPayload := ""
	if hasSecrets {
		secretRef = morningtool.NewApprovalSecretID()
		secretPayload = string(secretsJSON)
	}
	var govJSON sqltype.JSON
	if in.Governance != nil {
		if encoded, gErr := sqltype.EncodeJSON(in.Governance); gErr == nil {
			govJSON = encoded
		}
	}
	exp := sqltype.NormalizeTime(now.Add(model.DefaultPendingActionTTL))
	row := model.PendingAction{
		ID:               base.NewPendingActionID(),
		RunID:            in.RunID,
		AutomationID:     in.AutomationID,
		BotID:            in.BotID,
		BotStopEpoch:     in.BotStopEpoch,
		ToolID:           in.ToolID,
		ToolTitle:        cmp.Or(in.ToolTitle, in.ToolID),
		DescriptorDigest: in.DescriptorDigest,
		GovernanceJSON:   govJSON,
		ArgsJSON:         parsedArgs,
		SecretRef:        secretRef,
		ArgsDigest:       in.ArgsDigest,
		State:            model.PendingActionStatePending,
		ExpiresAt:        &exp,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	saved, created, err := s.store.EnqueuePendingActionWithSecret(ctx, &row, secretPayload)
	if err != nil {
		return model.PendingAction{}, false, err
	}
	if created {
		s.publish(ctx, saved, "background_run")
	}
	return saved, created, nil
}

// Get returns a single pending action after verifying administrator access, with sensitive fields redacted.
func (s *Service) Get(ctx context.Context, subject string, id base.PendingActionID) (model.PendingAction, error) {
	if _, err := s.authorizeAdmin(ctx, subject); err != nil {
		return model.PendingAction{}, err
	}
	if err := id.Validate(); err != nil {
		return model.PendingAction{}, err
	}
	row, err := s.store.PendingAction(ctx, id)
	if err != nil {
		return model.PendingAction{}, err
	}
	return morningtool.RedactPendingAction(row), nil
}

// List returns pending actions matching optional states and botID, with sensitive fields redacted.
func (s *Service) List(ctx context.Context, subject string, states []string, botID string, limit int) ([]model.PendingAction, error) {
	if _, err := s.authorizeAdmin(ctx, subject); err != nil {
		return nil, err
	}
	rows, err := s.store.ListPendingActions(ctx, states, botID, limit)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i] = morningtool.RedactPendingAction(rows[i])
	}
	return rows, nil
}

// RecoverDispatching reconciles actions left in dispatching after restart using tool_calls.
func (s *Service) RecoverDispatching(ctx context.Context) (int, error) {
	return s.store.RecoverDispatchingPendingActions(ctx, s.currentTime())
}

// Decide approves or rejects a pending action with lock-internal idempotency and two-phase CAS dispatch.
func (s *Service) Decide(ctx context.Context, subject string, id base.PendingActionID, in model.PendingActionDecisionInput) (model.PendingAction, error) {
	if _, err := s.authorizeAdmin(ctx, subject); err != nil {
		return model.PendingAction{}, err
	}
	if err := id.Validate(); err != nil {
		return model.PendingAction{}, err
	}
	in.Decision = strings.TrimSpace(in.Decision)
	in.RequestID = strings.TrimSpace(in.RequestID)
	in.RejectReason = strings.TrimSpace(in.RejectReason)
	if in.RequestID == "" || len(in.RequestID) > 128 {
		return model.PendingAction{}, errors.ErrInvalidArgument.New("requestID is required and must be at most 128 characters")
	}
	if in.Decision != model.PendingActionDecisionApprove && in.Decision != model.PendingActionDecisionReject {
		return model.PendingAction{}, errors.ErrInvalidArgument.New("decision must be approve or reject")
	}
	payloadDigest, err := decisionPayloadDigest(in)
	if err != nil {
		return model.PendingAction{}, errors.ErrInvalidArgument.Wrap(err, "Invalid decision payload")
	}
	now := s.currentTime()

	if in.Decision == model.PendingActionDecisionReject {
		if len(in.EditedArgs) > 0 {
			return model.PendingAction{}, errors.ErrInvalidArgument.New("editedArgs cannot be supplied when rejecting an action")
		}
		updated, won, err := s.store.RejectPendingAction(ctx, db.PendingActionDecisionTxInput{
			ID:            id,
			DecidedBy:     subject,
			RequestID:     in.RequestID,
			PayloadDigest: payloadDigest,
			RejectReason:  in.RejectReason,
			Now:           now,
		})
		if err != nil {
			return model.PendingAction{}, err
		}
		if won {
			s.publish(ctx, updated, "pending_action_decision")
		}
		return morningtool.RedactPendingAction(updated), nil
	}

	if s.catalog == nil {
		return model.PendingAction{}, errors.ErrUnavailable.New("Tool catalog is unavailable")
	}
	current, err := s.store.PendingAction(ctx, id)
	if err != nil {
		return model.PendingAction{}, err
	}
	if current.DecidedBy == subject && current.DecisionRequestID == in.RequestID {
		if current.DecisionPayloadDigest == payloadDigest {
			return morningtool.RedactPendingAction(current), nil
		}
		return model.PendingAction{}, errors.ErrConflict.New("Decision requestID was already used with a different payload")
	}
	if current.State != model.PendingActionStatePending {
		return model.PendingAction{}, errors.ErrConflict.New("Pending action is already " + current.State)
	}

	execCtx, err := s.approvalExecContext(ctx, subject, current)
	if err != nil {
		return model.PendingAction{}, err
	}
	selected, err := s.catalog.Resolve(execCtx, current.ToolID)
	if err != nil {
		return model.PendingAction{}, err
	}
	hydratedOrigArgs, _, err := s.catalog.HydrateApprovalArgs(ctx, current.EffectiveArgs(), current.SecretRef)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			if latest, lErr := s.store.PendingAction(ctx, id); lErr == nil {
				if latest.DecidedBy == subject && latest.DecisionRequestID == in.RequestID {
					if latest.DecisionPayloadDigest == payloadDigest {
						return morningtool.RedactPendingAction(latest), nil
					}
					return model.PendingAction{}, errors.ErrConflict.New("Decision requestID was already used with a different payload")
				}
				if latest.State != model.PendingActionStatePending {
					return model.PendingAction{}, errors.ErrConflict.New("Pending action is already " + latest.State)
				}
			}
		}
		return model.PendingAction{}, err
	}
	liveDescDigest, _ := s.catalog.DescriptorDigestForArgs(execCtx, selected, hydratedOrigArgs)

	var editedJSON sqltype.JSON
	effectiveArgs := hydratedOrigArgs
	if len(in.EditedArgs) > 0 {
		merged, mErr := morningtool.MergeAndValidateEditedArgs(selected, hydratedOrigArgs, in.EditedArgs)
		if mErr != nil {
			return model.PendingAction{}, mErr
		}
		sanitizedMerged, _, _, sErr := morningtool.IsolateSensitiveArgs(merged)
		if sErr != nil {
			return model.PendingAction{}, errors.ErrInvalidArgument.Wrap(sErr, "Invalid editedArgs")
		}
		parsed, pErr := sqltype.ParseJSON(sanitizedMerged)
		if pErr != nil {
			return model.PendingAction{}, errors.ErrInvalidArgument.Wrap(pErr, "Invalid editedArgs")
		}
		editedJSON = parsed
		effectiveArgs = merged
	}

	claimIn := db.PendingActionDecisionTxInput{
		ID:                   id,
		DecidedBy:            subject,
		RequestID:            in.RequestID,
		PayloadDigest:        payloadDigest,
		EditedArgs:           editedJSON,
		LiveDescriptorDigest: liveDescDigest,
		Now:                  now,
	}

	if s.catalog.IsMorningDBAtomic(current.ToolID, effectiveArgs) {
		var (
			res        db.PendingActionClaimResult
			postUnlock []func()
		)
		lockCtx := db.WithPostUnlock(ctx, &postUnlock)
		err := s.catalog.WithAtomicToolLock(lockCtx, current.ToolID, func(lockedCtx context.Context) error {
			var aErr error
			res, aErr = s.store.ApprovePendingActionAtomic(lockedCtx, claimIn, func(txCtx context.Context, row model.PendingAction, args jsontext.Value) (sqltype.JSON, error) {
				execArgs, knownSecrets, hErr := s.catalog.HydrateApprovalArgs(txCtx, args, row.SecretRef)
				if hErr != nil {
					return sqltype.JSON{}, hErr
				}
				digest, dErr := morningtool.CanonicalArgsDigest(execArgs)
				if dErr != nil {
					return sqltype.JSON{}, dErr
				}
				callID := base.NewToolCallID()
				runCtx, rErr := s.approvalExecContext(txCtx, subject, row)
				if rErr != nil {
					return sqltype.JSON{}, rErr
				}
				execRes := s.catalog.ExecuteApproved(runCtx, morningtool.ApprovedRequest{
					Selected:                 selected,
					Args:                     execArgs,
					CallID:                   callID,
					ArgsDigest:               digest,
					ExpectedDescriptorDigest: cmp.Or(row.DescriptorDigest, liveDescDigest),
					KnownSecrets:             knownSecrets,
					IncludeStatus:            false,
				})
				if execRes.Outcome != morningtool.ApprovedOutcomeSucceeded {
					return sqltype.JSON{}, execRes.Err
				}
				return execRes.ResultJSON, nil
			})
			return aErr
		})
		if err != nil {
			return model.PendingAction{}, err
		}
		for _, fn := range postUnlock {
			fn()
		}
		if res.Expired {
			s.publish(ctx, res.Action, "pending_action_expired")
			return model.PendingAction{}, errors.ErrConflict.New("Pending action has expired")
		}
		if res.Won {
			s.publish(ctx, res.Action, "pending_action_decision")
		}
		return morningtool.RedactPendingAction(res.Action), nil
	}

	claimIn.CallID = base.NewToolCallID()
	claimRes, err := s.store.ApprovePendingActionClaim(ctx, claimIn)
	if err != nil {
		return model.PendingAction{}, err
	}
	if claimRes.Expired {
		s.publish(ctx, claimRes.Action, "pending_action_expired")
		return model.PendingAction{}, errors.ErrConflict.New("Pending action has expired")
	}
	if !claimRes.Won {
		return morningtool.RedactPendingAction(claimRes.Action), nil
	}
	s.publish(ctx, claimRes.Action, "pending_action_dispatching")

	frozenArgs, knownSecrets, err := s.catalog.HydrateApprovalArgs(ctx, claimRes.Action.EffectiveArgs(), claimRes.Action.SecretRef)
	if err != nil {
		updated, _, cErr := s.store.CompleteDispatchedPendingAction(
			context.WithoutCancel(ctx),
			id,
			claimRes.Action.CallID,
			model.PendingActionStateFailedNoEffect,
			sqltype.JSON{},
			errors.Describe(err).Message,
			s.currentTime(),
		)
		if cErr != nil {
			return model.PendingAction{}, cErr
		}
		s.publish(context.WithoutCancel(ctx), updated, "pending_action_decision")
		return morningtool.RedactPendingAction(updated), nil
	}
	argsDigest, err := morningtool.CanonicalArgsDigest(frozenArgs)
	if err != nil {
		updated, _, cErr := s.store.CompleteDispatchedPendingAction(
			context.WithoutCancel(ctx),
			id,
			claimRes.Action.CallID,
			model.PendingActionStateFailedNoEffect,
			sqltype.JSON{},
			errors.Describe(err).Message,
			s.currentTime(),
		)
		if cErr != nil {
			return model.PendingAction{}, cErr
		}
		s.publish(context.WithoutCancel(ctx), updated, "pending_action_decision")
		return morningtool.RedactPendingAction(updated), nil
	}

	execRes := s.catalog.ExecuteApproved(execCtx, morningtool.ApprovedRequest{
		Selected:                 selected,
		Args:                     frozenArgs,
		CallID:                   claimRes.Action.CallID,
		ArgsDigest:               argsDigest,
		ExpectedDescriptorDigest: cmp.Or(claimRes.Action.DescriptorDigest, liveDescDigest),
		KnownSecrets:             knownSecrets,
		IncludeStatus:            false,
	})

	finalState := model.PendingActionStateSucceeded
	var resultJSON sqltype.JSON
	errMsg := ""
	switch execRes.Outcome {
	case morningtool.ApprovedOutcomeSucceeded:
		resultJSON = execRes.ResultJSON
	case morningtool.ApprovedOutcomeFailedNoEffect:
		finalState = model.PendingActionStateFailedNoEffect
		errMsg = execRes.ErrorMessage
	default:
		finalState = model.PendingActionStateUncertain
		errMsg = execRes.ErrorMessage
	}

	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	updated, _, err := s.store.CompleteDispatchedPendingAction(finishCtx, id, claimRes.Action.CallID, finalState, resultJSON, errMsg, s.currentTime())
	if err != nil {
		return model.PendingAction{}, err
	}
	s.publish(finishCtx, updated, "pending_action_decision")
	return morningtool.RedactPendingAction(updated), nil
}

// Resolve marks an uncertain pending action as resolved or atomically resolves and recreates a fresh pending row.
func (s *Service) Resolve(ctx context.Context, subject string, id base.PendingActionID, in model.PendingActionResolveInput) (model.PendingActionResolveResult, error) {
	if _, err := s.authorizeAdmin(ctx, subject); err != nil {
		return model.PendingActionResolveResult{}, err
	}
	if err := id.Validate(); err != nil {
		return model.PendingActionResolveResult{}, err
	}
	in.Action = strings.TrimSpace(in.Action)
	in.RequestID = strings.TrimSpace(in.RequestID)
	in.Note = strings.TrimSpace(in.Note)
	if in.RequestID == "" || len(in.RequestID) > 128 {
		return model.PendingActionResolveResult{}, errors.ErrInvalidArgument.New("requestID is required and must be at most 128 characters")
	}
	if in.Action != model.PendingActionResolveMark && in.Action != model.PendingActionResolveAndRecreate {
		return model.PendingActionResolveResult{}, errors.ErrInvalidArgument.New("action must be mark_resolved or resolve_and_recreate")
	}
	payloadDigest := resolvePayloadDigest(in)
	res, won, err := s.store.ResolvePendingAction(ctx, db.PendingActionResolveTxInput{
		ID:            id,
		Action:        in.Action,
		DecidedBy:     subject,
		RequestID:     in.RequestID,
		PayloadDigest: payloadDigest,
		Note:          in.Note,
		Now:           s.currentTime(),
	})
	if err != nil {
		return model.PendingActionResolveResult{}, err
	}
	if won {
		s.publish(ctx, res.Action, "pending_action_resolve")
		if res.NewAction != nil {
			s.publish(ctx, *res.NewAction, "pending_action_resolve")
		}
	}
	res.Action = morningtool.RedactPendingAction(res.Action)
	if res.NewAction != nil {
		redactedNew := morningtool.RedactPendingAction(*res.NewAction)
		res.NewAction = &redactedNew
	}
	return res, nil
}

func (s *Service) approvalExecContext(ctx context.Context, subject string, row model.PendingAction) (context.Context, error) {
	var gov *model.RunGovernance
	if !row.GovernanceJSON.IsSQLNull() && len(row.GovernanceJSON.Bytes()) > 0 {
		var parsed model.RunGovernance
		if err := json.Unmarshal(row.GovernanceJSON.Bytes(), &parsed); err != nil {
			return nil, errors.ErrInternal.Wrap(err, "Stored pending action governance snapshot is invalid")
		}
		if parsed.PermissionMode == "" {
			parsed.PermissionMode = model.ChatPermissionStandard
		} else if normalized, nErr := model.NormalizeChatPermissionMode(parsed.PermissionMode); nErr == nil {
			parsed.PermissionMode = normalized
		} else {
			parsed.PermissionMode = model.ChatPermissionReadOnly
		}
		parsed.IsBackground = true
		gov = &parsed
	} else if s.store != nil && (row.AutomationID != "" || row.BotID != "") {
		synthesized := model.RunGovernance{
			AutomationID:   row.AutomationID,
			BotID:          row.BotID,
			BotStopEpoch:   row.BotStopEpoch,
			HasBot:         row.BotID != "",
			PermissionMode: model.ChatPermissionStandard,
			IsBackground:   true,
		}
		hasPolicy := false
		if row.AutomationID != "" {
			if auto, err := s.store.Automation(ctx, row.AutomationID); err == nil {
				hasPolicy = true
				if normalized, nErr := model.NormalizeChatPermissionMode(auto.PermissionMode); nErr == nil && normalized == model.ChatPermissionReadOnly {
					synthesized.PermissionMode = model.ChatPermissionReadOnly
				}
			} else if !stderrors.Is(err, errors.ErrNotFound) {
				return nil, err
			}
		}
		if row.BotID != "" {
			if _, err := s.store.Bot(ctx, row.BotID); err == nil {
				hasPolicy = true
				synthesized.HasBot = true
			} else if !stderrors.Is(err, errors.ErrNotFound) {
				return nil, err
			}
		}
		if hasPolicy {
			gov = &synthesized
		}
	}
	var policy *morningtool.RunPolicy
	if gov != nil {
		p := morningtool.RunPolicyFromGovernance(*gov, row.RunID, row.AutomationID, nil)
		policy = &p
	}
	execCtx := morningtool.WithApprovedBackgroundGovernance(ctx, policy)
	execCtx = morningtool.WithAccess(execCtx, morningtool.Access{
		Subject:      subject,
		Management:   true,
		ExecutionID:  string(row.RunID),
		RunID:        row.RunID,
		AutomationID: row.AutomationID,
		BotID:        row.BotID,
	})
	return model.WithWorkspaceExecution(execCtx, model.WorkspaceExecution{RunID: row.RunID}), nil
}

func (s *Service) publish(ctx context.Context, row model.PendingAction, origin string) {
	if s.events == nil {
		return
	}
	data, err := json.Marshal(map[string]any{
		"actionID":     string(row.ID),
		"state":        row.State,
		"runID":        string(row.RunID),
		"automationID": string(row.AutomationID),
		"botID":        string(row.BotID),
		"origin":       origin,
	})
	if err != nil {
		return
	}
	_, _ = s.events.Publish(ctx, event.Event{
		Type: event.PendingActionUpdated,
		Time: s.currentTime(),
		Data: jsontext.Value(data),
	})
}

func decisionPayloadDigest(in model.PendingActionDecisionInput) (string, error) {
	var normEdited jsontext.Value
	if len(in.EditedArgs) > 0 {
		parsed, err := sqltype.ParseJSON(in.EditedArgs)
		if err != nil {
			return "", err
		}
		normEdited = jsontext.Value(parsed.Bytes())
	}
	raw, err := json.Marshal(struct {
		Decision     string         `json:"decision"`
		EditedArgs   jsontext.Value `json:"editedArgs,omitempty"`
		RejectReason string         `json:"rejectReason,omitempty"`
	}{
		Decision:     in.Decision,
		EditedArgs:   normEdited,
		RejectReason: in.RejectReason,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func resolvePayloadDigest(in model.PendingActionResolveInput) string {
	raw, _ := json.Marshal(struct {
		Action string `json:"action"`
		Note   string `json:"note,omitempty"`
	}{
		Action: in.Action,
		Note:   in.Note,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
