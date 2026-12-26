package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync/atomic"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ApprovedOutcome classifies the result of an approved tool execution for caller settlement.
type ApprovedOutcome string

const (
	ApprovedOutcomeSucceeded      ApprovedOutcome = "succeeded"
	ApprovedOutcomeFailedNoEffect ApprovedOutcome = "failed_no_effect"
	ApprovedOutcomeUncertain      ApprovedOutcome = "uncertain"
)

// ApprovedRequest carries the validated inputs for executing a human-approved tool call
// through Catalog's unified tracking, panic recovery, redaction, and outcome classification pipeline.
type ApprovedRequest struct {
	Selected                 agenttool.ResolvedTool
	Args                     jsontext.Value
	CallID                   base.ToolCallID
	ArgsDigest               string
	ExpectedDescriptorDigest string
	KnownSecrets             []string
	IncludeStatus            bool
}

// ApprovedResult carries the classified, redacted outcome of an approved tool execution.
type ApprovedResult struct {
	Outcome      ApprovedOutcome
	ResultJSON   sqltype.JSON
	ErrorMessage string
	ErrorDetail  string
	ErrorReason  string
	ErrorHint    string
	Err          error
	Panicked     bool
}

// ChatReceiptJSON formats the settled Chat 4A approval receipt JSON, preserving redacted
// tool output on success and structured error/uncertain envelopes on failure.
func (r ApprovedResult) ChatReceiptJSON() jsontext.Value {
	if r.Outcome == ApprovedOutcomeSucceeded {
		return jsontext.Value(r.ResultJSON.Bytes())
	}
	errText := cmp.Or(r.ErrorDetail, r.ErrorMessage)
	var payload map[string]any
	if r.Outcome == ApprovedOutcomeFailedNoEffect {
		payload = map[string]any{"status": "error", "error": errText}
	} else {
		payload = map[string]any{"status": "uncertain", "message": errText}
	}
	if r.ErrorReason != "" {
		payload["reason"] = r.ErrorReason
	}
	if r.ErrorHint != "" {
		payload["hint"] = r.ErrorHint
	}
	raw, _ := json.Marshal(payload)
	return RedactSensitiveJSON(jsontext.Value(raw))
}

// HydrateApprovalArgs restores isolated sensitive argument fields from the configured
// ApprovalSecretStore and returns both the hydrated JSON arguments and the list of
// known secret strings for subsequent result/error redaction.
func (c *Catalog) HydrateApprovalArgs(ctx context.Context, sanitized jsontext.Value, secretRef string) (jsontext.Value, []string, error) {
	if len(sanitized) == 0 {
		sanitized = jsontext.Value(`{}`)
	}
	if secretRef == "" {
		return sanitized, nil, nil
	}
	if c == nil || c.secrets == nil {
		return nil, nil, errors.ErrUnavailable.New("Approval secret store is not configured")
	}
	payloadJSON, err := c.secrets.GetApprovalSecret(ctx, secretRef)
	if err != nil {
		return nil, nil, err
	}
	restored, err := RestoreSensitiveArgs(sanitized, jsontext.Value(payloadJSON))
	if err != nil {
		return nil, nil, err
	}
	return restored, ExtractSecretStrings(jsontext.Value(payloadJSON)), nil
}

// ExecuteApproved runs a human-approved tool call through the unified execution, tracking,
// panic recovery, binary/secret redaction, and 7-branch outcome classification pipeline.
func (c *Catalog) ExecuteApproved(ctx context.Context, req ApprovedRequest) ApprovedResult {
	var invalidEncoding atomic.Bool
	dispatchCtx, writeCursor := agenttool.TrackWrite(ctx)
	dispatchCtx, effects := agenttool.TrackEffects(dispatchCtx)
	dispatchCtx = agenttool.WithInvalidEncodingHook(dispatchCtx, func() {
		invalidEncoding.Store(true)
	})
	if req.ExpectedDescriptorDigest != "" {
		dispatchCtx = WithExpectedDescriptorDigest(dispatchCtx, req.ExpectedDescriptorDigest)
	}

	panicked := false
	rawOut, execErr := func() (out string, err error) {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
				slog.Error(
					"approved tool execution panicked",
					"toolID", req.Selected.ID,
					"callID", string(req.CallID),
					"panic", RedactKnownSecretsInText(fmt.Sprint(r), req.KnownSecrets...),
					"stack", string(debug.Stack()),
				)
				out = ""
				err = errors.ErrInternal.New("Tool panicked during execution")
			}
		}()
		return c.ExecuteWithCallID(dispatchCtx, req.Selected, req.Args, req.CallID, req.ArgsDigest)
	}()

	if execErr == nil {
		var resultJSON sqltype.JSON
		if invalidEncoding.Load() {
			resultJSON = SafeBinaryReceiptJSON()
		} else {
			resultJSON = RedactToolResultJSON(rawOut, req.IncludeStatus, req.KnownSecrets...)
		}
		return ApprovedResult{
			Outcome:    ApprovedOutcomeSucceeded,
			ResultJSON: resultJSON,
		}
	}

	desc := errors.Describe(execErr)
	errMsg := RedactKnownSecretsInText(desc.Message, req.KnownSecrets...)
	retErr := execErr
	if errMsg != desc.Message && strings.TrimSpace(errMsg) != "" {
		retErr = errors.Define(desc.Code, desc.Kind, errMsg, desc.Hint).New(
			RedactKnownSecretsInText(desc.Detail, req.KnownSecrets...),
		)
	}
	rawDetail := cmp.Or(strings.TrimSpace(desc.Detail), desc.Message)
	errDetail := RedactSensitiveText(rawDetail, req.KnownSecrets...)
	var errReason, errHint string
	if hinted, ok := stderrors.AsType[interface {
		error
		Data() map[string]any
	}](execErr); ok && hinted != nil {
		data := hinted.Data()
		if s, ok := data["reason"].(string); ok && strings.TrimSpace(s) != "" {
			errReason = RedactSensitiveText(strings.TrimSpace(s), req.KnownSecrets...)
		}
		if s, ok := data["hint"].(string); ok && strings.TrimSpace(s) != "" {
			errHint = RedactSensitiveText(strings.TrimSpace(s), req.KnownSecrets...)
		}
	}
	if errHint == "" && strings.TrimSpace(desc.Hint) != "" {
		errHint = RedactSensitiveText(strings.TrimSpace(desc.Hint), req.KnownSecrets...)
	}

	outcome := ApprovedOutcomeUncertain
	if !panicked && isApprovalNoEffectFailure(execErr, writeCursor, effects) {
		outcome = ApprovedOutcomeFailedNoEffect
	}
	return ApprovedResult{
		Outcome:      outcome,
		ErrorMessage: errMsg,
		ErrorDetail:  errDetail,
		ErrorReason:  errReason,
		ErrorHint:    errHint,
		Err:          retErr,
		Panicked:     panicked,
	}
}

func isApprovalNoEffectFailure(err error, cursor *agenttool.WriteCursor, effects *agenttool.EffectReport) bool {
	if err == nil {
		return false
	}
	if agenttool.IsPreDispatchError(err) {
		return true
	}
	if _, remote := stderrors.AsType[*channelclient.RemoteError](err); remote {
		return false
	}
	if cursor != nil && cursor.BeforeWrite() {
		return true
	}
	if effects != nil && effects.Complete && !effects.WriteAttempted {
		return true
	}
	if agenttool.IsCorrectable(err) {
		return true
	}
	return errors.Is(err, errors.ErrInvalidArgument) ||
		errors.Is(err, errors.ErrPermissionDenied) ||
		errors.Is(err, errors.ErrUnauthenticated) ||
		errors.Is(err, errors.ErrNotFound)
}
