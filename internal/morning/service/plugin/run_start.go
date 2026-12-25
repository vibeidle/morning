package plugin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"uuid"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type RunAdmissions interface {
	AdmitOneOff(context.Context, model.RunAssignment, db.BindDestinations) (model.RunAssignment, error)
}

func (s *Service) SetRunAdmissions(admissions RunAdmissions) { s.admissions = admissions }

type requestIdentity struct {
	key, digest string
	admitted    bool
}
type requestIdentityKey struct{}

func (s *Service) requestContext(ctx context.Context, access morningtool.Access, name string, args jsontext.Value) (context.Context, jsontext.Value, error) {
	if ctx.Value(requestIdentityKey{}) != nil || s.admissions == nil {
		return ctx, nil, nil
	}
	digest, err := runInputDigest(name, args)
	if err != nil {
		return ctx, nil, err
	}
	id := requestIdentity{key: cmp.Or(access.RequestKey, string(agent.EntryIDFrom(ctx))), digest: digest}
	if id.key != "" {
		row, err := s.store.AssignmentByRequest(ctx, access.Subject, id.key, id.digest)
		if err == nil {
			raw, err := assignmentReceipt(row)
			return ctx, raw, err
		}
		if !errors.Is(err, errors.ErrNotFound) {
			return ctx, nil, err
		}
	} else {
		id.key = uuid.NewV7().String()
	}
	return context.WithValue(ctx, requestIdentityKey{}, &id), nil, nil
}

func runInputDigest(name string, args jsontext.Value) (string, error) {
	if len(args) == 0 {
		args = jsontext.Value(`{}`)
	}
	input, err := sqltype.ParseJSON(args)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(name+"\x00"), input.Bytes()...))
	return hex.EncodeToString(sum[:]), nil
}

func assignmentReceipt(row model.RunAssignment) (jsontext.Value, error) {
	cfg, err := row.Config.Decode[model.RunConfig]()
	if err != nil {
		return nil, err
	}
	if cfg.OneOff == nil {
		return nil, errors.ErrInternal.New("Missing Run receipt")
	}
	return json.Marshal(cfg.OneOff.Receipt)
}

func (s *Service) StartRun(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	creator, ok := ctx.Value(packageKey{}).(model.PluginSnapshot)
	if !ok || creator.Tool.ReadOnly || runtime.InHook(ctx) || s.admissions == nil {
		return nil, errors.ErrPermissionDenied.New("run.start requires a writable installed tool")
	}
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.catalog.CheckCall(ctx, "run.start", false); err != nil {
		return nil, err
	}
	if scope := activePluginScopeFrom(ctx); scope != nil {
		for _, perm := range scope.ownPerms.Sorted() {
			if !scope.effectivePerms.Has(perm) {
				return nil, missingPermissionError(scope, perm, "run.start")
			}
		}
	}
	var in struct {
		Function string         `json:"function"`
		Tool     string         `json:"tool"`
		Input    jsontext.Value `json:"input"`
		Summary  jsontext.Value `json:"summary"`
	}
	if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil || in.Input.Kind() != '{' {
		return nil, agenttool.Correctable(errors.ErrInvalidArgument.New("Supply function/tool and object input, with an optional object summary"))
	}
	targetName := cmp.Or(in.Tool, in.Function)
	if targetName == "" || strings.Contains(targetName, ".rule:") {
		return nil, agenttool.Correctable(errors.ErrNotFound.New("Installed tool not found: " + targetName))
	}
	selected, bundle, err := s.resolveBundle(ctx, targetName, actionSurface)
	if err != nil {
		return nil, err
	}
	target, err := functionSnapshot(selected)
	if err != nil {
		return nil, err
	}
	if target.Package != creator.Package || target.RuleKey != "" {
		return nil, errors.ErrPermissionDenied.New("run.start may only target tools in the current package")
	}
	if len(in.Summary) == 0 {
		in.Summary = jsontext.Value(`{}`)
	}
	if in.Summary.Kind() != '{' {
		return nil, agenttool.Correctable(errors.ErrInvalidArgument.New("Supply an object summary"))
	}
	requiresPool := len(bundle.Manifest.Templates) > 0 || target.Pool.NodeID != ""
	target, err = s.prepareBinding(ctx, target, in.Input, bindCallInput, nil, requiresPool)
	if err != nil {
		return nil, err
	}
	manifest, err := s.currentManifest(ctx, creator.Package, creator.Epoch)
	if err != nil {
		return nil, err
	}
	if creator.ServerHandler == "" && creator.RuleKey == "" {
		local, _ := strings.CutPrefix(creator.Name, creator.Package+".")
		if tool, ok := manifest.Tools[local]; !ok || tool.ReadOnly {
			return nil, errors.ErrPermissionDenied.New("run.start requires a current writable tool")
		}
	}
	if creator.ServerHandler == "" {
		if err := s.Check(ctx, creator); err != nil {
			return nil, err
		}
	}
	if err := s.Check(ctx, target); err != nil {
		return nil, err
	}
	id, ok := ctx.Value(requestIdentityKey{}).(*requestIdentity)
	if !ok {
		id = &requestIdentity{key: creator.RequestID, digest: creator.Digest}
	}
	runID := base.NewRunID()
	work := &model.OneOffRun{Receipt: model.RunReceipt{RunID: runID, Summary: in.Summary}, RootRunID: runID, ChatSessionID: access.ChatSessionID, ParentRunID: access.ParentRunID}
	if parent := access.ParentRunID; parent != "" {
		work.RootRunID, work.Depth = parent, 1
		if previous := access.ParentOneOff; previous != nil {
			work.RootRunID, work.Depth, work.ChatSessionID = previous.RootRunID, previous.Depth+1, previous.ChatSessionID
		}
		if work.Depth > 8 {
			return nil, agenttool.Correctable(errors.ErrInvalidArgument.New("Run chain exceeds eight child edges"))
		}
	}
	var gov *model.RunGovernance
	var botID base.BotID
	var botStopEpoch int64
	automationID := access.AutomationID
	trigChannelID := base.ChannelID(access.Trigger.ChannelID)
	trigSessionID := access.Trigger.SessionID
	trigMessageID := access.Trigger.MessageID
	if parentPolicy := morningtool.RunPolicyFrom(ctx); parentPolicy != nil {
		gov = parentPolicy.ToGovernance()
		botID = gov.BotID
		botStopEpoch = gov.BotStopEpoch
		if gov.OwnerPlugin == "" {
			gov.OwnerPlugin = creator.Package
		}
		if gov.AutomationID == "" && automationID != "" {
			gov.AutomationID = automationID
		} else if automationID == "" && gov.AutomationID != "" {
			automationID = gov.AutomationID
		}
		if gov.TriggerChannelID == "" && trigChannelID != "" && trigSessionID != "" {
			gov.TriggerChannelID = trigChannelID
			gov.TriggerSessionID = trigSessionID
			gov.TriggerMessageID = trigMessageID
		} else if trigChannelID == "" && gov.TriggerChannelID != "" && gov.TriggerSessionID != "" {
			trigChannelID = gov.TriggerChannelID
			trigSessionID = gov.TriggerSessionID
			trigMessageID = gov.TriggerMessageID
		}
	} else {
		gov = &model.RunGovernance{
			OwnerPlugin: creator.Package,
		}
	}
	origin := model.RunOrigin{Kind: model.RunOriginAPI, Subject: access.Subject, ChannelID: trigChannelID, SessionID: trigSessionID, MessageID: trigMessageID}
	if work.ChatSessionID != "" {
		origin.Kind = model.RunOriginChat
	}
	inv := &model.InvocationInput{InvocationID: runID, AutomationID: automationID}
	if trigChannelID != "" && trigSessionID != "" && trigMessageID != "" {
		inv.MessageRef = &model.MessageRef{ChannelID: trigChannelID, SessionID: trigSessionID, MessageID: trigMessageID}
	}
	config, err := sqltype.EncodeJSON(model.RunConfig{Name: target.Name, Subject: access.Subject, Plugin: &target, Invocation: inv, OneOff: work, Origin: origin, PermissionMode: morningtool.PermissionModeFrom(ctx), BotID: botID, BotStopEpoch: botStopEpoch, Governance: gov, MaxParallel: 1})
	if err != nil {
		return nil, err
	}
	row, err := s.admissions.AdmitOneOff(ctx, model.RunAssignment{ID: runID, AutomationID: automationID, BotID: string(botID), BotStopEpoch: botStopEpoch, Lane: string(runID), Subject: access.Subject, RequestKey: id.key, InputDigest: id.digest, Config: config, OriginKind: origin.Kind}, func(ctx context.Context, tx *db.WorkspaceTx, cfg *model.RunConfig) error {
		if creator.ServerHandler == "" {
			t, requiresPool, err := s.checkLifecycle(ctx, tx, creator)
			if err != nil {
				return err
			}
			if t.ReadOnly {
				return errors.ErrPermissionDenied
			}
			if err := checkBindings(tx, &creator, t, requiresPool); err != nil {
				return err
			}
		}
		return s.BindDestinations(ctx, tx, cfg)
	})
	if err != nil {
		return nil, err
	}
	id.admitted = true
	return assignmentReceipt(row)
}

// Check rechecks lifecycle, administrator authority and every stable target before admission.
func (s *Service) Check(ctx context.Context, snapshot model.PluginSnapshot) error {
	row, manifest, err := s.currentState(ctx, snapshot)
	if err != nil {
		return err
	}
	return s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		return checkBindings(tx, &snapshot, snapshot.Tool, packageRequiresPool(row, manifest))
	})
}
