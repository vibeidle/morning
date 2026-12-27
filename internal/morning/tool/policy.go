package tool

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// OutboxReader loads an existing Outbox task and its targets for policy ownership and target validation.
type OutboxReader interface {
	GetTaskWithTargets(context.Context, string) (model.OutboxDetail, error)
}

// BotChecker loads the live Bot record to verify enabled status and stop_epoch.
type BotChecker interface {
	Bot(context.Context, base.BotID) (model.Bot, error)
}

// PendingActionEnqueueInput carries frozen background Run action details for approval queueing.
type PendingActionEnqueueInput struct {
	RunID            base.RunID
	AutomationID     base.TaskID
	BotID            base.BotID
	BotStopEpoch     int64
	ToolID           string
	ToolTitle        string
	DescriptorDigest string
	Governance       *model.RunGovernance
	Args             jsontext.Value
	ArgsDigest       string
}

// PendingActionEnqueuer persists deduplicated background Run write actions awaiting approval.
type PendingActionEnqueuer interface {
	EnqueuePendingAction(context.Context, PendingActionEnqueueInput) (model.PendingAction, bool, error)
}

// ProposedReply captures a simulated outbound message intercepted during /trial dry runs.
type ProposedReply struct {
	Tool       string                    `json:"tool"`
	Mode       string                    `json:"mode"`
	HoldReason string                    `json:"holdReason,omitempty"`
	Targets    []model.SessionRef        `json:"targets"`
	Contents   []model.OutboxContentItem `json:"contents"`
	Reason     string                    `json:"reason,omitempty"`
}

// ProposedAction captures a simulated non-outbound write action intercepted during /trial dry runs.
type ProposedAction struct {
	Tool       string         `json:"tool"`
	Args       jsontext.Value `json:"args"`
	ArgsDigest string         `json:"argsDigest"`
}

// TrialRecorder accumulates proposed replies and actions during dry-run executions without side effects.
type TrialRecorder struct {
	mu      sync.Mutex
	replies []ProposedReply
	actions []ProposedAction
}

// AddReply records a simulated outbound reply.
func (r *TrialRecorder) AddReply(item ProposedReply) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.replies = append(r.replies, item)
	r.mu.Unlock()
}

// AddAction records a simulated non-outbound write action.
func (r *TrialRecorder) AddAction(item ProposedAction) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.actions = append(r.actions, item)
	r.mu.Unlock()
}

// Replies returns a snapshot of recorded simulated replies.
func (r *TrialRecorder) Replies() []ProposedReply {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.replies)
}

// Actions returns a snapshot of recorded simulated actions.
func (r *TrialRecorder) Actions() []ProposedAction {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.actions)
}

// RunPolicy carries frozen identity and permission tier for a background Run, Bot Chat session, or dry-run trial.
// Nested policies chain onto parent so children can only narrow, never widen, parent restrictions.
type RunPolicy struct {
	parent *RunPolicy

	BotID        base.BotID
	BotStopEpoch int64
	HasBot       bool

	AutomationID base.TaskID
	RunID        base.RunID
	OwnerPlugin  string
	EventDepth   int

	PermissionMode   string
	TriggerSession   *model.SessionRef
	TriggerMessageID string
	IsBackground     bool
	DryRun           bool
	DryRunRecorder   *TrialRecorder
}

func permissionModeRank(mode string) int {
	switch mode {
	case model.ChatPermissionReadOnly:
		return 0
	case model.ChatPermissionStandard, "":
		return 1
	case model.ChatPermissionFullAccess:
		return 2
	default:
		return 0
	}
}

func (p *RunPolicy) effectivePermissionMode() string {
	normalized, err := model.NormalizeChatPermissionMode(p.PermissionMode)
	if err != nil {
		return model.ChatPermissionReadOnly
	}
	return normalized
}

// RunPolicyFromGovernance converts persisted RunGovernance into a runtime RunPolicy.
func RunPolicyFromGovernance(gov model.RunGovernance, runID base.RunID, automationID base.TaskID, trigger *model.SessionRef) RunPolicy {
	var trigCopy *model.SessionRef
	if trigger != nil {
		cp := *trigger
		trigCopy = &cp
	} else if gov.TriggerChannelID != "" && gov.TriggerSessionID != "" {
		trigCopy = &model.SessionRef{ChannelID: gov.TriggerChannelID, SessionID: gov.TriggerSessionID}
	}
	if automationID == "" {
		automationID = gov.AutomationID
	}
	return RunPolicy{
		BotID:            gov.BotID,
		BotStopEpoch:     gov.BotStopEpoch,
		HasBot:           gov.HasBot || gov.BotID != "",
		AutomationID:     automationID,
		RunID:            runID,
		OwnerPlugin:      gov.OwnerPlugin,
		EventDepth:       gov.EventDepth,
		PermissionMode:   gov.PermissionMode,
		TriggerSession:   trigCopy,
		TriggerMessageID: gov.TriggerMessageID,
		IsBackground:     gov.IsBackground,
		DryRun:           gov.DryRun,
	}
}

// ToGovernance projects the effective RunPolicy chain into a serializable model.RunGovernance for child Runs
// and pending-action snapshots, taking the strictest permission mode and dry-run flag across ancestors.
func (p *RunPolicy) ToGovernance() *model.RunGovernance {
	if p == nil {
		return nil
	}
	chain := p.chain()
	out := &model.RunGovernance{}
	for _, cur := range chain {
		if cur.AutomationID != "" {
			out.AutomationID = cur.AutomationID
		}
		if cur.TriggerSession != nil && cur.TriggerSession.ChannelID != "" && cur.TriggerSession.SessionID != "" {
			out.TriggerChannelID = cur.TriggerSession.ChannelID
			out.TriggerSessionID = cur.TriggerSession.SessionID
		}
		if cur.TriggerMessageID != "" {
			out.TriggerMessageID = cur.TriggerMessageID
		}
		if cur.BotID != "" {
			out.BotID = cur.BotID
			out.BotStopEpoch = cur.BotStopEpoch
		}
		if cur.HasBot {
			out.HasBot = true
		}
		if cur.OwnerPlugin != "" {
			out.OwnerPlugin = cur.OwnerPlugin
		}
		if cur.EventDepth > out.EventDepth {
			out.EventDepth = cur.EventDepth
		}
		if cur.IsBackground {
			out.IsBackground = true
			mode := cur.effectivePermissionMode()
			if out.PermissionMode == "" || permissionModeRank(mode) < permissionModeRank(out.PermissionMode) {
				out.PermissionMode = mode
			}
		} else if cur.PermissionMode != "" {
			mode := cur.effectivePermissionMode()
			if out.PermissionMode == "" || permissionModeRank(mode) < permissionModeRank(out.PermissionMode) {
				out.PermissionMode = mode
			}
		}
		if cur.DryRun {
			out.DryRun = true
		}
	}
	return out
}

func (p *RunPolicy) chain() []*RunPolicy {
	var list []*RunPolicy
	for cur := p; cur != nil; cur = cur.parent {
		list = append(list, cur)
	}
	slices.Reverse(list)
	return list
}

type runPolicyKey struct{}

// WithRunPolicy attaches a RunPolicy to ctx, chaining onto any parent RunPolicy so nested executions cannot widen scope.
func WithRunPolicy(ctx context.Context, policy RunPolicy) context.Context {
	parent, _ := ctx.Value(runPolicyKey{}).(*RunPolicy)
	cp := policy
	cp.parent = parent
	if policy.TriggerSession != nil {
		t := *policy.TriggerSession
		cp.TriggerSession = &t
	}
	if cp.DryRunRecorder == nil && parent != nil {
		cp.DryRunRecorder = parent.DryRunRecorder
	}
	return context.WithValue(ctx, runPolicyKey{}, &cp)
}

// RunPolicyFrom extracts the active RunPolicy chain from ctx, or nil when unconstrained.
func RunPolicyFrom(ctx context.Context) *RunPolicy {
	p, _ := ctx.Value(runPolicyKey{}).(*RunPolicy)
	return p
}

// CanonicalArgsDigest returns a deterministic SHA-256 hex digest of JSON tool arguments.
func CanonicalArgsDigest(args jsontext.Value) (string, error) {
	if len(args) == 0 {
		args = jsontext.Value(`{}`)
	}
	normalized, err := sqltype.ParseJSON(args)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(normalized.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

type approvedCallGrant struct {
	callID                   base.ToolCallID
	toolID                   string
	argsDigest               string
	expectedDescriptorDigest string
	claimCatalogCallID       bool
	used                     atomic.Bool
}

type approvedCallGrantKey struct{}

type expectedDescriptorDigestKey struct{}

// WithExpectedDescriptorDigest binds an approved call execution to the frozen descriptor/account digest
// verified right before invoking downstream execution (post-CAS dispatch window protection).
func WithExpectedDescriptorDigest(ctx context.Context, digest string) context.Context {
	if digest == "" {
		return ctx
	}
	return context.WithValue(ctx, expectedDescriptorDigestKey{}, digest)
}

type outboundDowngradeKey struct{}

func withOutboundDowngrade(ctx context.Context, holdReason string) context.Context {
	return context.WithValue(ctx, outboundDowngradeKey{}, holdReason)
}

func outboundDowngradeFrom(ctx context.Context) string {
	reason, _ := ctx.Value(outboundDowngradeKey{}).(string)
	return reason
}

type policyEvalDeps struct {
	outbox         OutboxReader
	bots           BotChecker
	enqueuer       PendingActionEnqueuer
	descriptorHash func(context.Context, agenttool.ResolvedTool, jsontext.Value) string
	resolveChannel func(context.Context, *auth.Principal, string) (base.ChannelID, error)
	approvedOnce   bool
}

type policyEvalDepsKey struct{}

// PolicyDecision describes the outcome of unified Catalog.execute policy evaluation.
type PolicyDecision struct {
	DowngradeToDraft    bool
	HoldReason          string
	DryRunResult        *string
	PendingActionResult *string
}

func isOutboundTool(id string) bool {
	switch id {
	case "outbox.draft", "outbox.send", "outbox.act":
		return true
	default:
		return false
	}
}

func isHostWriteOperation(name string, readOnly bool) bool {
	if readOnly {
		return false
	}
	switch name {
	case "run.start", "exec.start", "exec.kill", "exec.startService", "exec.stopService", TriggerOperation:
		return true
	default:
		return false
	}
}

// CheckPolicyOperation enforces background RunPolicy permission tiers and dry-run blocks inside CheckCall
// (covering Search/Resolve visibility, run.start, exec.*, automation.trigger, and agent.run).
func CheckPolicyOperation(ctx context.Context, name string, readOnly bool) error {
	policy := RunPolicyFrom(ctx)
	if policy == nil {
		return nil
	}
	for _, p := range policy.chain() {
		if !p.IsBackground {
			continue
		}
		if name == "ask_user" {
			return agenttool.Deny("ask_user is unavailable in background runs.")
		}
		if name == "pending_action.act" {
			return errors.ErrPermissionDenied.New("Background runs cannot act on pending actions.")
		}
		mode := p.effectivePermissionMode()
		if name == SecretQuestionOperation {
			return agenttool.Deny(fmt.Sprintf("Permission mode %q blocks %q in background runs.", mode, name))
		}
		if p.DryRun && isHostWriteOperation(name, readOnly) {
			return agenttool.Deny(fmt.Sprintf("Host write operation %q is blocked during dry-run trial.", name))
		}
		if isChatApprovedExec(ctx, name) && mode != model.ChatPermissionReadOnly {
			continue
		}
		if BackgroundPermissionDecision(mode, name, readOnly) == BackgroundDecisionDeny {
			return agenttool.Deny(fmt.Sprintf("Permission mode %q blocks %q in background runs.", mode, name))
		}
	}
	return nil
}

func resolveOutboundTargetRefs(ctx context.Context, principal *auth.Principal, deps policyEvalDeps, toolID string, raw jsontext.Value) (outboxID string, op string, targets []model.SessionRef, contents []model.OutboxContentItem, reason string, err error) {
	if len(raw) == 0 {
		return "", "", nil, nil, "", nil
	}
	var in outboxInput
	if uErr := json.Unmarshal(raw, &in); uErr != nil {
		return "", "", nil, nil, "", nil
	}
	resolveCh := func(ref string) (base.ChannelID, error) {
		if deps.resolveChannel != nil {
			return deps.resolveChannel(ctx, principal, ref)
		}
		id := base.ChannelID(ref)
		if err := id.Validate(); err != nil {
			return "", err
		}
		return id, nil
	}
	reason = in.Reason
	switch toolID {
	case "outbox.send":
		if in.ChannelID == "" || in.SessionID == "" {
			return "", "", nil, nil, reason, nil
		}
		chID, rErr := resolveCh(string(in.ChannelID))
		if rErr != nil {
			return "", "", nil, nil, reason, agenttool.Correctable(rErr)
		}
		if in.Text != nil {
			contents = []model.OutboxContentItem{{Type: base.MessageTypeText, Content: *in.Text}}
		} else {
			contents = in.Contents
		}
		return "", "send", []model.SessionRef{{ChannelID: chID, SessionID: in.SessionID}}, contents, reason, nil
	case "outbox.draft":
		if cands, cErr := in.candidates(); cErr == nil && len(cands) > 0 {
			contents = cands[0].Contents
		}
		if in.OutboxID != "" {
			return in.OutboxID, "edit", nil, contents, reason, nil
		}
		refs := make([]model.SessionRef, 0, len(in.To))
		for _, item := range in.To {
			if item.Kind() == '"' {
				var value string
				if err := json.Unmarshal(item, &value); err != nil {
					return "", "", nil, nil, reason, agenttool.Correctable(err)
				}
				chRef, sessID, ok := strings.Cut(value, "/")
				if !ok || chRef == "" || sessID == "" {
					return "", "", nil, nil, reason, agenttool.ArgumentFailure("Each target string must be channel/sessionID")
				}
				chID, rErr := resolveCh(chRef)
				if rErr != nil {
					return "", "", nil, nil, reason, agenttool.Correctable(rErr)
				}
				refs = append(refs, model.SessionRef{ChannelID: chID, SessionID: sessID})
				continue
			}
			var obj struct {
				ChannelID string `json:"channelID"`
				SessionID string `json:"sessionID"`
			}
			if err := json.Unmarshal(item, &obj); err != nil {
				return "", "", nil, nil, reason, agenttool.Correctable(err)
			}
			chID, rErr := resolveCh(obj.ChannelID)
			if rErr != nil {
				return "", "", nil, nil, reason, agenttool.Correctable(rErr)
			}
			refs = append(refs, model.SessionRef{ChannelID: chID, SessionID: obj.SessionID})
		}
		return "", "create", refs, contents, reason, nil
	case "outbox.act":
		return in.OutboxID, in.Op, nil, nil, reason, nil
	default:
		return "", "", nil, nil, "", nil
	}
}

// Evaluate enforces Bot liveness, background-forbidden tools, draft downgrading, pending-action queueing,
// outbox ownership, and dry-run interception at the single Catalog.execute entry point.
func Evaluate(ctx context.Context, policy *RunPolicy, principal *auth.Principal, descriptor agenttool.ResolvedTool, validatedArgs jsontext.Value) (PolicyDecision, error) {
	if policy == nil {
		return PolicyDecision{}, nil
	}
	deps, _ := ctx.Value(policyEvalDepsKey{}).(policyEvalDeps)
	chain := policy.chain()

	var decision PolicyDecision
	dryRun := false
	var dryRecorder *TrialRecorder
	requireApproval := false
	var (
		effectiveRunID        base.RunID
		effectiveAutomationID base.TaskID
		effectiveBotID        base.BotID
		effectiveBotStopEpoch int64
	)

	var (
		parsedOutbound bool
		outboxID       string
		outboundOp     string
		outboundRefs   []model.SessionRef
		outboundBody   []model.OutboxContentItem
		outboundReason string
		existingDetail *model.OutboxDetail
	)

	for _, p := range chain {
		if p.RunID != "" {
			effectiveRunID = p.RunID
		}
		if p.AutomationID != "" {
			effectiveAutomationID = p.AutomationID
		}
		if p.BotID != "" {
			effectiveBotID = p.BotID
			effectiveBotStopEpoch = p.BotStopEpoch
		}
		if p.BotID != "" && deps.bots != nil {
			bot, err := deps.bots.Bot(ctx, p.BotID)
			if err != nil {
				return PolicyDecision{}, errors.ErrPermissionDenied.Wrap(err, "Bot is unavailable")
			}
			if !bot.Enabled || bot.StopEpoch != p.BotStopEpoch {
				return PolicyDecision{}, errors.ErrPermissionDenied.New("Bot is disabled or stopped")
			}
		}

		if !p.IsBackground {
			continue
		}

		if descriptor.ID == "ask_user" {
			return PolicyDecision{}, agenttool.Deny("ask_user is unavailable in background runs.")
		}
		if descriptor.ID == "pending_action.act" {
			return PolicyDecision{}, errors.ErrPermissionDenied.New("Background runs cannot act on pending actions.")
		}

		mode := p.effectivePermissionMode()
		bgDecision := BackgroundPermissionDecision(mode, descriptor.ID, descriptor.ReadOnly)
		if bgDecision == BackgroundDecisionDeny {
			return PolicyDecision{}, agenttool.Deny(fmt.Sprintf("Permission mode %q blocks %q in background runs.", mode, descriptor.ID))
		}

		if isOutboundTool(descriptor.ID) {
			if !parsedOutbound {
				var pErr error
				outboxID, outboundOp, outboundRefs, outboundBody, outboundReason, pErr = resolveOutboundTargetRefs(ctx, principal, deps, descriptor.ID, validatedArgs)
				if pErr != nil {
					return PolicyDecision{}, pErr
				}
				parsedOutbound = true
			}
			if descriptor.ID == "outbox.act" && (outboundOp == "approve" || outboundOp == "retry" || outboundOp == "resolve") {
				return PolicyDecision{}, errors.ErrPermissionDenied.New("Background runs cannot approve, retry, or resolve outbox tasks.")
			}
			if outboxID != "" {
				if existingDetail == nil {
					if deps.outbox == nil {
						return PolicyDecision{}, errors.ErrPermissionDenied.New("Cannot verify outbox ownership without outbox store")
					}
					loaded, loadErr := deps.outbox.GetTaskWithTargets(ctx, outboxID)
					if loadErr != nil {
						return PolicyDecision{}, loadErr
					}
					existingDetail = &loaded
				}
				if p.AutomationID != "" && existingDetail.Task.AutomationID != string(p.AutomationID) {
					return PolicyDecision{}, errors.ErrPermissionDenied.New("Outbox task does not belong to this automation")
				}
				if p.BotID != "" && existingDetail.Task.BotID != string(p.BotID) {
					return PolicyDecision{}, errors.ErrPermissionDenied.New("Outbox task does not belong to this Bot")
				}
			}
			if bgDecision == BackgroundDecisionDraft {
				decision.DowngradeToDraft = true
				decision.HoldReason = model.OutboxHoldPolicyDraft
			} else if bgDecision == BackgroundDecisionPending && !deps.approvedOnce {
				requireApproval = true
			}
		} else if bgDecision == BackgroundDecisionPending && !deps.approvedOnce {
			requireApproval = true
		}

		if p.DryRun {
			dryRun = true
			if p.DryRunRecorder != nil {
				dryRecorder = p.DryRunRecorder
			}
		}
	}

	if dryRun && (!descriptor.ReadOnly || isOutboundTool(descriptor.ID)) {
		if isOutboundTool(descriptor.ID) {
			mode := "draft"
			holdReason := decision.HoldReason
			switch descriptor.ID {
			case "outbox.send":
				if decision.DowngradeToDraft {
					mode = "draft"
				} else {
					mode = "send"
				}
			case "outbox.draft":
				mode = "draft"
				holdReason = cmp.Or(holdReason, model.OutboxHoldApprovalRequired)
			}
			refs := outboundRefs
			if len(refs) == 0 && existingDetail != nil {
				for _, tgt := range existingDetail.Targets {
					refs = append(refs, model.SessionRef{ChannelID: base.ChannelID(tgt.ChannelID), SessionID: tgt.SessionID})
				}
			}
			dryRecorder.AddReply(ProposedReply{
				Tool:       descriptor.ID,
				Mode:       mode,
				HoldReason: holdReason,
				Targets:    refs,
				Contents:   outboundBody,
				Reason:     outboundReason,
			})
			raw, err := json.Marshal(map[string]any{
				"dryRun":     true,
				"simulated":  true,
				"tool":       descriptor.ID,
				"mode":       mode,
				"holdReason": holdReason,
				"targets":    refs,
			})
			if err != nil {
				return PolicyDecision{}, err
			}
			s := string(raw)
			decision.DryRunResult = &s
			return decision, nil
		}
		digest, _ := CanonicalArgsDigest(validatedArgs)
		argsCopy := jsontext.Value(cmp.Or(string(validatedArgs), "{}"))
		dryRecorder.AddAction(ProposedAction{
			Tool:       descriptor.ID,
			Args:       argsCopy,
			ArgsDigest: digest,
		})
		raw, err := json.Marshal(map[string]any{
			"dryRun":    true,
			"simulated": true,
			"tool":      descriptor.ID,
		})
		if err != nil {
			return PolicyDecision{}, err
		}
		s := string(raw)
		decision.DryRunResult = &s
		return decision, nil
	}

	if requireApproval {
		if deps.enqueuer == nil {
			return PolicyDecision{}, agenttool.Deny(fmt.Sprintf("Write action %q requires approval under standard permission mode, but the approval queue is unavailable.", descriptor.ID))
		}
		if effectiveRunID == "" {
			if a, ok := ctx.Value(accessKey{}).(Access); ok {
				effectiveRunID = a.RunID
			}
		}
		if effectiveAutomationID == "" {
			if a, ok := ctx.Value(accessKey{}).(Access); ok {
				effectiveAutomationID = a.AutomationID
			}
		}
		if effectiveRunID == "" {
			return PolicyDecision{}, agenttool.Deny(fmt.Sprintf("Write action %q requires approval under standard permission mode, but run provenance is missing.", descriptor.ID))
		}
		if len(descriptor.InputSchema) > 0 {
			schema, err := agenttool.CompileSchema(descriptor.InputSchema)
			if err != nil {
				return PolicyDecision{}, err
			}
			if err := agenttool.ValidateJSON(schema, validatedArgs); err != nil {
				return PolicyDecision{}, agenttool.PreWriteFailure(agenttool.PreDispatchError(err), descriptor.InputSchema)
			}
		}
		argsDigest, err := CanonicalArgsDigest(validatedArgs)
		if err != nil {
			return PolicyDecision{}, agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid tool arguments"))
		}
		descDigest := DescriptorDigest(descriptor, "")
		if deps.descriptorHash != nil {
			descDigest = deps.descriptorHash(ctx, descriptor, validatedArgs)
		}
		argsCopy := jsontext.Value(cmp.Or(string(validatedArgs), "{}"))
		row, _, err := deps.enqueuer.EnqueuePendingAction(ctx, PendingActionEnqueueInput{
			RunID:            effectiveRunID,
			AutomationID:     effectiveAutomationID,
			BotID:            effectiveBotID,
			BotStopEpoch:     effectiveBotStopEpoch,
			ToolID:           descriptor.ID,
			ToolTitle:        cmp.Or(descriptor.Name, descriptor.ID),
			DescriptorDigest: descDigest,
			Governance:       policy.ToGovernance(),
			Args:             argsCopy,
			ArgsDigest:       argsDigest,
		})
		if err != nil {
			return PolicyDecision{}, err
		}
		raw, err := json.Marshal(map[string]any{
			"status":    "pending_approval",
			"action_id": string(row.ID),
		})
		if err != nil {
			return PolicyDecision{}, err
		}
		s := string(raw)
		decision.PendingActionResult = &s
		return decision, nil
	}

	return decision, nil
}
