// Package script runs bounded trusted-author JS/TS with JSON-only host capabilities.
package script

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"log/slog"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/MoeForge/moejs"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const MaxSource = 64 << 10

var ErrContinuationInputLimit = stderrors.New("continued model request exceeds the script input limit")

// Limits apply once to the complete invocation tree.
type Limits struct {
	ReadBytes       int `json:"readBytes"`
	WriteBytes      int `json:"writeBytes"`
	OutputBytes     int `json:"outputBytes"`
	DeadlineSeconds int `json:"deadlineSeconds"`
}

func DefaultLimits() Limits {
	return Limits{ReadBytes: 4 << 20, WriteBytes: 1 << 20, OutputBytes: 1 << 20, DeadlineSeconds: 240}
}

// Request contains code and data only, never identity or Go objects.
type Request struct {
	// Installed is host-only: public execute requests retain MaxSource.
	Installed        bool           `json:"-"`
	RunOwned         bool           `json:"-"`
	RedactInput      bool           `json:"-"`
	ReceiptID        string         `json:"-"`
	Export           string         `json:"-"`
	Environment      jsontext.Value `json:"environment,omitempty"`
	AuditEnvironment jsontext.Value `json:"-"`
	SecretValues     []string       `json:"-"`
	Targets          jsontext.Value `json:"-"`
	Filename         string         `json:"filename"`
	Code             string         `json:"code"`
	Input            jsontext.Value `json:"input"`
	EffectiveDigest  string         `json:"effectiveDigest,omitempty"`
}

// Result exposes the original receipt and sticky write accounting, even on error.
type Result struct {
	ReceiptID      string         `json:"receiptID"`
	Output         jsontext.Value `json:"output"`
	WriteAttempted bool           `json:"writeAttempted"`
	Limitations    []string       `json:"limitations,omitempty"`
}

func invocationDefinition(limits *Limits, targets jsontext.Value) (string, error) {
	raw, err := json.Marshal(struct {
		*Limits
		Targets jsontext.Value `json:"targets,omitzero"`
	}{limits, targets})
	return string(raw), err
}

// Operation is resolved by the host on every call; Definition is frozen before invocation.
type Operation struct {
	CanonicalName       string
	ReadOnly            bool
	Script              bool
	ModelContinuation   bool
	AgentTool           bool
	Definition          jsontext.Value
	AuditInput          jsontext.Value
	FormatAuditOutput   func(jsontext.Value) string
	ClearWriteAttempted func() bool
	WriteCharge         *int
	Invoke              func(context.Context, *State, string) (jsontext.Value, error)
	InvokeWithReceipt   func(context.Context, *State, string) (jsontext.Value, int, error)
}

const redactedAuditValue = "[REDACTED]"

func redactHeaderMap(rawHeaders jsontext.Value) (jsontext.Value, bool) {
	var headerMap map[string]jsontext.Value
	if json.Unmarshal(rawHeaders, &headerMap) == nil && headerMap != nil {
		for key := range headerMap {
			headerMap[key] = jsontext.Value(`"` + redactedAuditValue + `"`)
		}
		encoded, err := json.Marshal(headerMap, json.Deterministic(true))
		if err != nil {
			return jsontext.Value(`"` + redactedAuditValue + `"`), true
		}
		return encoded, true
	}
	return jsontext.Value(`"` + redactedAuditValue + `"`), true
}

func redactAuditInput(name string, raw, override jsontext.Value, hostRedactor func(string, jsontext.Value) jsontext.Value) string {
	if len(override) > 0 {
		return string(override)
	}
	switch name {
	case "exec.start":
		var fields map[string]jsontext.Value
		if json.Unmarshal(raw, &fields) == nil {
			modified := false
			if rawFlag, ok := fields["redactStdin"]; ok {
				var redact bool
				if json.Unmarshal(rawFlag, &redact) == nil && redact {
					if _, hasStdin := fields["stdin"]; hasStdin {
						fields["stdin"] = jsontext.Value(`"` + redactedAuditValue + `"`)
						modified = true
					}
				}
			}
			if rawFlag, ok := fields["redactEnv"]; ok {
				var redact bool
				if json.Unmarshal(rawFlag, &redact) == nil && redact {
					if rawEnv, hasEnv := fields["env"]; hasEnv {
						var envMap map[string]jsontext.Value
						if json.Unmarshal(rawEnv, &envMap) == nil && envMap != nil {
							for key := range envMap {
								envMap[key] = jsontext.Value(`"` + redactedAuditValue + `"`)
							}
							encodedEnv, err := json.Marshal(envMap, json.Deterministic(true))
							if err != nil {
								return redactedAuditValue
							}
							fields["env"] = encodedEnv
						} else {
							fields["env"] = jsontext.Value(`"` + redactedAuditValue + `"`)
						}
						modified = true
					}
				}
			}
			if modified {
				if encoded, err := json.Marshal(fields, json.Deterministic(true)); err == nil {
					return string(encoded)
				}
				return redactedAuditValue
			}
		} else if strings.Contains(string(raw), "redactStdin") || strings.Contains(string(raw), "redactEnv") {
			return redactedAuditValue
		}
		return string(raw)
	case "http.fetch":
		var fields map[string]jsontext.Value
		if json.Unmarshal(raw, &fields) == nil {
			modified := false
			if rawHeaders, ok := fields["headers"]; ok {
				redacted, changed := redactHeaderMap(rawHeaders)
				if changed {
					fields["headers"] = redacted
					modified = true
				}
			}
			if redactFetchBodyField(fields) {
				modified = true
			}
			if rawOpts, ok := fields["options"]; ok {
				var opts map[string]jsontext.Value
				if json.Unmarshal(rawOpts, &opts) == nil && opts != nil {
					optsModified := false
					if rawHeaders, hasH := opts["headers"]; hasH {
						redacted, changed := redactHeaderMap(rawHeaders)
						if changed {
							opts["headers"] = redacted
							optsModified = true
						}
					}
					if redactFetchBodyField(opts) {
						optsModified = true
					}
					if optsModified {
						if encOpts, err := json.Marshal(opts, json.Deterministic(true)); err == nil {
							fields["options"] = encOpts
						} else {
							return redactedAuditValue
						}
						modified = true
					}
				}
			}
			if modified {
				if encoded, err := json.Marshal(fields, json.Deterministic(true)); err == nil {
					return string(encoded)
				}
				return redactedAuditValue
			}
		} else {
			lower := strings.ToLower(string(raw))
			if strings.Contains(lower, "headers") || strings.Contains(lower, "authorization") || strings.Contains(lower, "cookie") || strings.Contains(lower, "body") {
				return redactedAuditValue
			}
		}
		return string(raw)
	}
	if hostRedactor != nil {
		if redacted := hostRedactor(name, raw); len(redacted) > 0 {
			return string(redacted)
		}
	}
	return string(raw)
}

func redactFetchBodyField(fields map[string]jsontext.Value) bool {
	rawBody, ok := fields["body"]
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(string(rawBody))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var bodyStr string
	if json.Unmarshal(rawBody, &bodyStr) != nil {
		fields["body"] = jsontext.Value(`"` + redactedAuditValue + `"`)
		return true
	}
	delete(fields, "body")
	if encLen, err := json.Marshal(len(bodyStr)); err == nil {
		fields["bodyBytes"] = encLen
	}
	sum := sha256.Sum256([]byte(bodyStr))
	if encSHA, err := json.Marshal(hex.EncodeToString(sum[:])); err == nil {
		fields["bodySha256"] = encSHA
	}
	return true
}

func auditRequestInput(req Request, host Host) (string, error) {
	if req.RedactInput {
		return redactedAuditValue, nil
	}
	if len(req.AuditEnvironment) > 0 {
		req.Environment = req.AuditEnvironment
	}
	if ir, ok := host.(InputRedactor); ok && ir != nil && len(req.Input) > 0 {
		if redacted := ir.RedactInput("execute", req.Input); len(redacted) > 0 {
			req.Input = redacted
		}
	}
	raw, err := json.Marshal(req)
	return string(raw), err
}

func (op Operation) invoke(ctx context.Context, state *State, id string) (jsontext.Value, int, error) {
	if op.InvokeWithReceipt != nil {
		return op.InvokeWithReceipt(ctx, state, id)
	}
	output, err := op.Invoke(ctx, state, id)
	return output, 0, err
}

type Host interface {
	Resolve(context.Context, string, jsontext.Value) (Operation, error)
}

// InputRedactor is optionally implemented by Host to redact nested call arguments before saving script receipts.
type InputRedactor interface {
	RedactInput(name string, raw jsontext.Value) jsontext.Value
}

// CallNameNormalizer is optionally implemented by Host to canonicalize tool aliases
// before admission checks, secret redaction, and script receipt recording.
type CallNameNormalizer interface {
	NormalizeCallName(ctx context.Context, name string) string
}

type Records interface {
	Save(context.Context, model.Record) error
}

type Engine struct {
	mu     sync.Mutex
	cache  map[[32]byte]*moejs.Module
	active map[string]context.CancelCauseFunc
	closed bool
	wg     sync.WaitGroup
	locks  map[string]*methodLock
}

func New() *Engine {
	return &Engine{cache: make(map[[32]byte]*moejs.Module), active: make(map[string]context.CancelCauseFunc), locks: make(map[string]*methodLock)}
}

// State is shared by nested scripts and Agent calls; only the host holds it.
type State struct {
	host                  Host
	records               Records
	owner                 string
	root                  string
	limits                Limits
	readBytes, writeBytes int
	outputBytes           atomic.Int64
	writes                atomic.Int64
	writeSequence         atomic.Int64
	worker                *modelQueue
	mu                    sync.Mutex
	hook                  bool
	hookModel             bool
	fatal                 error
	rootCtx               context.Context
	cancel                context.CancelCauseFunc
	held                  map[string]bool
	releases              []func()
	secretsMu             sync.RWMutex
	secrets               []string
	redactInput           func(string, jsontext.Value) jsontext.Value
}

func (s *State) formatAuditInput(name string, raw, override jsontext.Value) string {
	return redactAuditInput(name, raw, override, s.redactInput)
}

func (s *State) registerSecrets(values []string) {
	if len(values) == 0 {
		return
	}
	additions := make([]string, 0, len(values)*2)
	for _, secret := range values {
		if secret == "" {
			continue
		}
		additions = append(additions, secret)
		if encoded, err := json.Marshal(secret); err == nil && len(encoded) >= 2 && encoded[0] == '"' && encoded[len(encoded)-1] == '"' {
			escaped := string(encoded[1 : len(encoded)-1])
			if escaped != "" && escaped != secret {
				additions = append(additions, escaped)
			}
		}
	}
	if len(additions) == 0 {
		return
	}
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	seen := make(map[string]struct{}, len(s.secrets)+len(additions))
	merged := make([]string, 0, len(s.secrets)+len(additions))
	for _, item := range s.secrets {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			merged = append(merged, item)
		}
	}
	for _, item := range additions {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			merged = append(merged, item)
		}
	}
	slices.SortFunc(merged, func(a, b string) int {
		if len(a) != len(b) {
			return cmp.Compare(len(b), len(a))
		}
		return cmp.Compare(a, b)
	})
	s.secrets = merged
}

func (s *State) scrub(text string) string {
	if text == "" {
		return ""
	}
	s.secretsMu.RLock()
	secrets := s.secrets
	s.secretsMu.RUnlock()
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, redactedAuditValue)
	}
	return text
}

func (s *State) WriteAttempted() bool { return s.writes.Load() > 0 }

// NextWriteSequence returns k for the next host write of this invocation tree: 0, 1, 2… in issue order.
// Host calls are issued synchronously by the script, so replaying the same code yields the same sequence.
func (s *State) NextWriteSequence() int64 { return s.writeSequence.Add(1) - 1 }

func (s *State) RunOwned() bool { return s.worker != nil }

func (s *State) AdmitModel() error {
	if !s.hook {
		return nil
	}
	if s.hookModel {
		return errors.ErrPermissionDenied.New("A hook can make only one model call")
	}
	s.hookModel = true
	return nil
}
func (s *State) fatalErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fatal
}
func (s *State) stop(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal == nil {
		s.fatal = err
		s.cancel(err)
	}
	return s.fatal
}
func (s *State) check(ctx context.Context) error {
	s.mu.Lock()
	fatal := s.fatal
	s.mu.Unlock()
	if fatal != nil {
		return fatal
	}
	if err := context.Cause(ctx); err != nil {
		return s.stop(err)
	}
	return nil
}
func (s *State) budget(message string) error {
	return s.stop(errors.ErrResourceExhausted.New("Script budget exhausted: " + message))
}
func (s *State) save(ctx context.Context, r model.Record) error {
	if s.hook && !r.WriteAttempted {
		return nil
	}
	r.Input = s.scrub(r.Input)
	r.Output = s.scrub(r.Output)
	r.Error = s.scrub(r.Error)
	if err := s.records.Save(ctx, r); err != nil {
		if s.rootCtx != nil && s.rootCtx.Err() != nil {
			return s.stop(context.Cause(s.rootCtx))
		}
		if s.rootCtx == nil && ctx.Err() != nil && errors.Is(context.Cause(ctx), context.Canceled) {
			return context.Cause(ctx)
		}
		auditErr := internalFailure("Script audit could not be saved", err)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.fatal = errors.Join(s.fatal, auditErr)
		s.cancel(s.fatal)
		return s.fatal
	}
	return nil
}

// Call records every host call, including failures, before returning selected data to JavaScript.
func (s *State) Call(ctx context.Context, parent, name string, args jsontext.Value) (jsontext.Value, error) {
	if s.RunOwned() {
		s.worker.progress(1)
		defer s.worker.progress(-1)
	}
	return s.perform(ctx, parent, name, args, false, func(raw jsontext.Value) (Operation, error) { return s.host.Resolve(ctx, name, raw) })
}

// Perform admits a host-owned operation such as an Agent model request to the same budget and receipt tree.
func (s *State) Perform(ctx context.Context, parent, name string, args jsontext.Value, op Operation) (jsontext.Value, error) {
	return s.perform(ctx, parent, name, args, op.ModelContinuation, func(jsontext.Value) (Operation, error) { return op, nil })
}

// perform records a possible write before invoking its executor. Recovery requires an explicitly correctable, no-effect failure.
func (s *State) perform(ctx context.Context, parent, name string, args jsontext.Value, continued bool, resolve func(jsontext.Value) (Operation, error)) (jsontext.Value, error) {
	if err := s.check(ctx); err != nil {
		if s.RunOwned() && modelOperation(name) {
			return nil, s.rejected(ctx, parent, name, args, err)
		}
		return nil, err
	}
	if name == "http.fetch" {
		maxFetchRawArgs := max(4*s.limits.WriteBytes, 4<<20)
		if len(args) > maxFetchRawArgs {
			return nil, s.rejected(ctx, parent, name, args, agenttool.Correctable(errors.ErrInvalidArgument.New("http.fetch request body exceeds 512 KiB limit")))
		}
	} else if len(args) > s.limits.WriteBytes {
		if continued {
			return nil, s.rejected(ctx, parent, name, args, agenttool.Correctable(errors.ErrResourceExhausted.Wrap(ErrContinuationInputLimit, "Continued model request exceeds the script input limit")))
		}
		return nil, s.rejected(ctx, parent, name, args, s.budget("input bytes"))
	}
	safe, err := JSON(args, false)
	if err != nil {
		return nil, s.rejected(ctx, parent, name, args, agenttool.Correctable(err))
	}
	op, resolveErr := resolve(safe)
	if op.CanonicalName != "" {
		name = op.CanonicalName
	}
	r := model.Record{ID: string(base.NewToolCallID()), RootID: s.root, ParentID: parent, Owner: s.owner, Name: name, Input: s.formatAuditInput(name, safe, op.AuditInput), Definition: string(op.Definition), Status: "running", StartedAt: sqltype.NormalizeTime(time.Now())}
	if err := s.save(ctx, r); err != nil {
		return nil, err
	}
	var output jsontext.Value
	var receiptBytes int
	call := stateCall{state: s, parent: r.ID}
	err = resolveErr
	if err == nil {
		if !op.ReadOnly && !s.RunOwned() {
			charge := len(safe)
			if op.WriteCharge != nil {
				charge = *op.WriteCharge
			}
			s.writeBytes += charge
			if s.writeBytes > s.limits.WriteBytes {
				err = s.budget("write bytes")
			}
		}
		if err == nil {
			err = s.check(ctx)
		}
		if err == nil {
			r.WriteAttempted = !op.ReadOnly
			if err = s.save(ctx, r); err == nil {
				if r.WriteAttempted {
					s.writes.Add(1)
				}
				if err = s.check(ctx); err == nil {
					invokeCtx := context.WithValue(ctx, stateKey{}, &call)
					func() {
						if op.AgentTool {
							defer func() {
								if rec := recover(); rec != nil {
									slog.Error("script operation panicked", "operation", name, "recordID", r.ID, "panic", rec, "stack", string(debug.Stack()))
									output = nil
									err = agenttool.PanicError()
								}
							}()
						}
						if s.RunOwned() && !op.Script && !modelOperation(name) && name != "llm.request" {
							select {
							case s.worker.serial <- struct{}{}:
								defer func() { <-s.worker.serial }()
								output, receiptBytes, err = op.invoke(invokeCtx, s, r.ID)
							case <-ctx.Done():
								err = context.Cause(ctx)
							}
						} else {
							output, receiptBytes, err = op.invoke(invokeCtx, s, r.ID)
						}
					}()
				}
				if !s.hook && r.WriteAttempted && ctx.Err() == nil && (agenttool.IsCorrectable(err) || agenttool.IsPreDispatchError(err) || (err == nil && op.ClearWriteAttempted != nil && op.ClearWriteAttempted())) {
					s.writes.Add(-1)
					r.WriteAttempted = false
				}
				r.WriteAttempted = r.WriteAttempted || call.nestedWrite.Load()
				if outer, _ := ctx.Value(stateKey{}).(*stateCall); outer != nil && r.WriteAttempted {
					outer.nestedWrite.Store(true)
				}
			}
		}
	}
	if op.FormatAuditOutput != nil {
		r.Output = op.FormatAuditOutput(output)
	} else {
		r.Output = string(output)
	}
	if cause := context.Cause(ctx); cause != nil {
		kind := errors.Describe(cause).Kind
		if kind == errors.Canceled {
			err = cause
		} else if kind != errors.DeadlineExceeded || !errors.Is(err, cause) || errors.Describe(err).Kind != kind {
			err = errors.Join(cause, err)
		}
	}
	if len(output) > 0 && !s.RunOwned() {
		read := len(output)
		if !op.ReadOnly && !op.Script && receiptBytes > 0 && receiptBytes <= read {
			read -= receiptBytes
		}
		s.readBytes += read
		if s.readBytes > s.limits.ReadBytes {
			err = errors.Join(err, s.budget("read bytes"))
		}
	}
	r.Status, r.FinishedAt = "succeeded", sqltype.NormalizeTime(time.Now())
	if err != nil {
		r.Status, r.Error = "failed", errors.Describe(err).Message
		if errors.Describe(err).Kind == errors.Canceled || errors.Is(err, context.Canceled) {
			r.Status = "canceled"
		}
	}
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	recordErr := s.save(finalCtx, r)
	cancel()
	if recordErr != nil {
		return output, errors.Join(err, recordErr)
	}
	if err != nil {
		if op.AgentTool {
			if s.rootCtx != nil && s.rootCtx.Err() != nil {
				return output, s.stop(context.Cause(s.rootCtx))
			}
			if fatal := s.fatalErr(); fatal != nil {
				return output, fatal
			}
			return output, err
		}
		if !agenttool.IsCorrectable(err) {
			return output, s.stop(err)
		}
		return output, err
	}
	if len(output) == 0 {
		return jsontext.Value("null"), nil
	}
	safe, err = JSON(output, true)
	if err != nil {
		return nil, s.stop(err)
	}
	return safe, nil
}

// rejected retains admission failures without invoking a target or inventing a write attempt.
func (s *State) rejected(ctx context.Context, parent, name string, args jsontext.Value, err error) error {
	if normalizer, ok := s.host.(CallNameNormalizer); ok && normalizer != nil {
		name = normalizer.NormalizeCallName(ctx, name)
	}
	now := sqltype.NormalizeTime(time.Now())
	row := model.Record{ID: string(base.NewToolCallID()), RootID: s.root, ParentID: parent, Owner: s.owner, Name: name, Input: s.formatAuditInput(name, args, nil), Status: "failed", Error: errors.Describe(err).Message, StartedAt: now, FinishedAt: now}
	if errors.Describe(err).Kind == errors.Canceled {
		row.Status = "canceled"
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if recordErr := s.save(finish, row); recordErr != nil {
		return errors.Join(err, recordErr)
	}
	return err
}

type stateKey struct{}
type hookKey struct{}
type stallThresholdKey struct{}

func WithStallThreshold(ctx context.Context, threshold time.Duration) context.Context {
	return context.WithValue(ctx, stallThresholdKey{}, threshold)
}

func InHook(ctx context.Context) bool { return ctx.Value(hookKey{}) == true }

type callChannelKey struct{}

// CallChannel returns the Channel a script selected with morning.call(name, args, {channel}); empty for builtin and plugin tools.
func CallChannel(ctx context.Context) string {
	value, _ := ctx.Value(callChannelKey{}).(string)
	return value
}

func InWorker(ctx context.Context) bool {
	call, _ := ctx.Value(stateKey{}).(*stateCall)
	return call != nil && call.state.RunOwned()
}

type stateCall struct {
	state       *State
	parent      string
	nestedWrite atomic.Bool
}

func (e *Engine) Run(ctx context.Context, req Request, owner string, host Host, records Records, limits Limits) (Result, error) {
	if nested, ok := ctx.Value(stateKey{}).(*stateCall); ok {
		nested.state.registerSecrets(req.SecretValues)
		if req.Installed {
			return e.runInstalled(ctx, nested, req)
		}
		output, err := e.Evaluate(ctx, nested.state, nested.parent, req)
		return Result{ReceiptID: nested.state.root, Output: output, WriteAttempted: nested.state.WriteAttempted()}, err
	}
	return e.run(ctx, req, owner, host, records, limits, false)
}

func (e *Engine) RunHook(ctx context.Context, req Request, host Host, writes Records) (Result, error) {
	parent, _ := ctx.Value(stateKey{}).(*stateCall)
	result, err := e.run(context.WithValue(ctx, hookKey{}, true), req, "", host, writes, DefaultLimits(), true)
	if parent != nil && result.WriteAttempted {
		parent.state.writes.Add(1)
		parent.nestedWrite.Store(true)
	}
	return result, err
}

func (e *Engine) run(ctx context.Context, req Request, owner string, host Host, records Records, limits Limits, hook bool) (Result, error) {
	if limits.ReadBytes <= 0 || limits.WriteBytes <= 0 || limits.OutputBytes <= 0 || limits.DeadlineSeconds <= 0 {
		return Result{}, errors.ErrInvalidArgument
	}
	if _, hasDeadline := ctx.Deadline(); (req.RunOwned && !hook) || (req.Installed && hasDeadline) {
		limits.DeadlineSeconds = 0
	} else {
		var cancelTime context.CancelFunc
		ctx, cancelTime = context.WithTimeout(ctx, time.Duration(limits.DeadlineSeconds)*time.Second)
		defer cancelTime()
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	rootID := req.ReceiptID
	if rootID == "" {
		rootID = string(base.NewToolCallID())
	}
	var redactor func(string, jsontext.Value) jsontext.Value
	if ir, ok := host.(InputRedactor); ok && ir != nil {
		redactor = ir.RedactInput
	}
	s := &State{host: host, records: records, owner: owner, limits: limits, rootCtx: ctx, cancel: cancel, root: rootID, hook: hook, redactInput: redactor}
	s.registerSecrets(req.SecretValues)
	if req.RunOwned && !hook {
		s.worker = &modelQueue{serial: make(chan struct{}, 1)}
	}
	ctx = context.WithValue(ctx, stateKey{}, &stateCall{state: s, parent: s.root})
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return Result{}, errors.ErrUnavailable
	}
	e.active[s.root] = cancel
	e.wg.Add(1)
	e.mu.Unlock()
	defer func() { e.mu.Lock(); delete(e.active, s.root); e.mu.Unlock(); e.wg.Done() }()
	defer func() {
		for _, release := range slices.Backward(s.releases) {
			release()
		}
	}()
	if hook {
		output, err := e.Evaluate(ctx, s, s.root, req)
		return Result{Output: output, WriteAttempted: s.WriteAttempted()}, err
	}
	rawInput, err := auditRequestInput(req, host)
	if err != nil {
		return Result{}, err
	}
	r := model.Record{ID: s.root, RootID: s.root, Owner: owner, Name: "execute", Input: rawInput, WriteAttempted: true, Status: "running", StartedAt: sqltype.NormalizeTime(time.Now())}
	if s.RunOwned() {
		limits.ReadBytes, limits.WriteBytes = 0, 0
	}
	r.Definition, err = invocationDefinition(&limits, req.Targets)
	if err != nil {
		return Result{}, err
	}
	result := Result{ReceiptID: s.root, Output: jsontext.Value("null")}
	if err := s.save(ctx, r); err != nil {
		return result, err
	}
	result.Output, err = e.Evaluate(ctx, s, s.root, req)
	result.WriteAttempted = s.WriteAttempted()
	r.Output, r.WriteAttempted, r.FinishedAt = string(result.Output), s.WriteAttempted(), sqltype.NormalizeTime(time.Now())
	r.Status = "succeeded"
	if cause := s.check(ctx); cause != nil {
		err = cause
	}
	if err != nil {
		r.Status, r.Error = "failed", errors.Describe(err).Message
		if errors.Describe(err).Kind == errors.Canceled || errors.Is(err, context.Canceled) {
			r.Status = "canceled"
		}
		if s.WriteAttempted() {
			result.Limitations = []string{"A write may have taken effect; inspect the original receiptID before any retry"}
		}
	}
	finish, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelFinish()
	if recordErr := s.save(finish, r); recordErr != nil {
		return result, errors.Join(err, recordErr)
	}
	return result, err
}

// Evaluate gives nested executions a new VM while retaining the outer State and deadline.
// A nested script cannot certify a failure as correctable once the tree has attempted a write.
// The VM dispatches business calls through the host. Its requestID function only allocates an identity.
func (e *Engine) Evaluate(ctx context.Context, s *State, parent string, req Request) (output jsontext.Value, err error) {
	ctx = context.WithValue(ctx, callChannelKey{}, "")
	if s.RunOwned() {
		if parent == s.root {
			threshold, _ := ctx.Value(stallThresholdKey{}).(time.Duration)
			if threshold <= 0 {
				threshold = 120 * time.Second
			}
			stop := s.worker.watch(s, threshold)
			defer stop()
		} else {
			s.worker.progress(-1)
			defer s.worker.progress(1)
		}
	}
	defer func() {
		wrote := s.WriteAttempted()
		if current, ok := ctx.Value(stateKey{}).(*stateCall); req.Installed && parent != s.root && ok {
			wrote = current.nestedWrite.Load()
		}
		if cause := s.check(ctx); cause != nil {
			err = cause
		} else if err != nil && !wrote && errors.Describe(err).Kind == errors.InvalidArgument {
			err = agenttool.Correctable(err)
		} else if wrote && agenttool.IsCorrectable(err) {
			err = errors.Join(err)
		}
	}()
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	if len(req.Code) == 0 || !req.Installed && !req.RunOwned && !s.RunOwned() && (len(req.Code) > MaxSource || len(req.Filename) > 256) {
		return nil, errors.ErrInvalidArgument.New("Script requires code up to 64 KiB and a filename up to 256 bytes")
	}
	name := req.Filename
	if name == "" {
		name = "script.js"
	}
	key := sha256.Sum256([]byte(name + "\x00" + req.Code))
	e.mu.Lock()
	mod := e.cache[key]
	e.mu.Unlock()
	if mod == nil {
		var err error
		mod, err = compileModule(ctx, name, req.Code)
		if err != nil {
			return nil, err
		}
		e.mu.Lock()
		if len(e.cache) >= 32 {
			clear(e.cache)
		}
		e.cache[key] = mod
		e.mu.Unlock()
	}
	exportName := req.Export
	if exportName == "" {
		if err := validateCompiledModule(name, mod); err != nil {
			return nil, err
		}
		exportName = "default"
	} else {
		if err := validateCompiledServerModule(name, mod); err != nil {
			return nil, err
		}
	}
	hook, err := mod.Hook(exportName)
	if err != nil {
		if req.Export != "" {
			return nil, errors.ErrInvalidArgument.New(name + ": Server handler " + req.Export + " is not exported")
		}
		return nil, scriptArgument(name, "Script must export a default function")
	}
	rt := moejs.NewRuntime(moejs.Options{DisableDynamicCode: true})
	jobs := modelJobs{ctx: ctx, state: s, parent: parent, rt: rt}
	if s.RunOwned() {
		jobs.ready = make(chan struct{}, 1)
	}
	err = rt.RunContext(ctx, func(rt *moejs.Runtime) error {
		call := func(_ *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
			var name string
			if err := rt.Unmarshal(moejs.Arg(args, 0), &name); err != nil {
				return moejs.Undefined(), errors.ErrInvalidArgument.New("Function name must be a string")
			}
			raw, err := rt.AppendJSONWith(nil, moejs.Arg(args, 1), moejs.JSONOptions{Strict: true})
			if err != nil {
				return moejs.Undefined(), err
			}
			callCtx := ctx
			if options := moejs.Arg(args, 2); !options.IsUndefined() {
				encoded, err := rt.AppendJSONWith(nil, options, moejs.JSONOptions{Strict: true})
				if err != nil {
					return moejs.Undefined(), err
				}
				var selected struct {
					Channel string `json:"channel"`
				}
				if err := json.Unmarshal(encoded, &selected, json.RejectUnknownMembers(true)); err != nil {
					return moejs.Undefined(), agenttool.Correctable(errors.ErrInvalidArgument.New("morning.call options accept only {channel}"))
				}
				if selected.Channel != "" {
					callCtx = context.WithValue(ctx, callChannelKey{}, selected.Channel)
				}
			}
			if modelOperation(name) {
				var mode struct {
					Parallel bool `json:"parallel"`
				}
				if json.Unmarshal(raw, &mode) == nil && mode.Parallel && s.RunOwned() {
					return jobs.start(name, raw), nil
				}
			}
			var value jsontext.Value
			if s.RunOwned() && modelOperation(name) {
				value, err = jobs.sync(name, raw)
			} else {
				value, err = s.Call(callCtx, parent, name, raw)
			}
			if err != nil {
				if fatal := s.check(ctx); fatal != nil {
					rt.Interrupt(fatal)
				}
				return moejs.Undefined(), err
			}
			return rt.ParseJSON(value)
		}
		environment := req.Environment
		if len(environment) == 0 {
			environment = jsontext.Value(`{}`)
		}
		env, err := rt.ParseJSON(environment)
		if err != nil {
			return err
		}
		if err := rt.SetGlobal("__morningEnvironment", env); err != nil {
			return err
		}
		executionID, err := rt.ParseJSON([]byte(`"` + s.root + `"`))
		if err != nil {
			return err
		}
		if err := rt.SetGlobal("__morningExecutionID", executionID); err != nil {
			return err
		}
		if err := rt.SetGlobal("__morningCall", moejs.NativeFunc(call)); err != nil {
			return err
		}
		if err := rt.SetGlobal("__morningRequestID", moejs.NativeFunc(func(_ *moejs.Realm, _ moejs.Value, _ []moejs.Value) (moejs.Value, error) {
			raw, err := json.Marshal(uuid.NewV7().String())
			if err != nil {
				return moejs.Undefined(), err
			}
			return rt.ParseJSON(raw)
		})); err != nil {
			return err
		}
		logFn := func(_ *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
			if err := s.check(ctx); err != nil {
				return moejs.Undefined(), err
			}
			msgVal := moejs.Arg(args, 0)
			var msgRaw jsontext.Value
			if !msgVal.IsUndefined() {
				var err error
				msgRaw, err = rt.AppendJSONWith(nil, msgVal, moejs.JSONOptions{Strict: true})
				if err != nil {
					return moejs.Undefined(), err
				}
			} else {
				msgRaw = jsontext.Value(`""`)
			}
			payload := struct {
				Message jsontext.Value `json:"message"`
				Data    jsontext.Value `json:"data,omitzero"`
			}{Message: msgRaw}
			if dataVal := moejs.Arg(args, 1); !dataVal.IsUndefined() {
				dataRaw, err := rt.AppendJSONWith(nil, dataVal, moejs.JSONOptions{Strict: true})
				if err != nil {
					return moejs.Undefined(), err
				}
				payload.Data = dataRaw
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				return moejs.Undefined(), err
			}
			now := sqltype.NormalizeTime(time.Now())
			rec := model.Record{
				ID:             string(base.NewToolCallID()),
				RootID:         s.root,
				ParentID:       parent,
				Owner:          s.owner,
				Name:           "log",
				Input:          string(encoded),
				Output:         "null",
				Status:         "succeeded",
				WriteAttempted: false,
				StartedAt:      now,
				FinishedAt:     now,
			}
			if err := s.save(ctx, rec); err != nil {
				return moejs.Undefined(), err
			}
			return moejs.Undefined(), nil
		}
		if err := rt.SetGlobal("__morningLog", moejs.NativeFunc(logFn)); err != nil {
			return err
		}
		bootstrap, err := moejs.CompileScript("morning-host.js", `const __wrapParallel=(name,a)=>{const r=__morningCall(name,a);return a&&a.parallel&&!(r&&typeof r.then==="function")?Promise.resolve(r):r};const __obj=v=>v&&typeof v==="object"&&!Array.isArray(v);globalThis.morning = Object.freeze({context:Object.freeze({...__morningEnvironment,runID:__morningEnvironment.runID || __morningExecutionID}),requestID:__morningRequestID,log:(message,data)=>__morningLog(message,data),call:(name,args={},options)=>__morningCall(name,args,options),llm:Object.freeze({generate: a => __wrapParallel("llm.generate",a)}),agent:Object.freeze({run:a=>__wrapParallel("agent.run",a)}),exec:Object.freeze({start:a=>__morningCall("exec.start",a),wait:a=>__morningCall("exec.wait",a),kill:a=>__morningCall("exec.kill",a),list:()=>__morningCall("exec.list",{}),startService:a=>__morningCall("exec.startService",a),stopService:a=>__morningCall("exec.stopService",a),listServices:()=>__morningCall("exec.listServices",{})}),views:Object.freeze({post:(event,payload)=>__morningCall("views.post",{event,payload})}),http:Object.freeze({fetch:(url,options)=>__morningCall("http.fetch",options===undefined?{url}:(__obj(options)?{...options,url}:{url,__invalidOptions:true}))}),kv:Object.freeze({get:(key,options)=>__morningCall("kv.get",options===undefined?{key}:(__obj(options)?{...options,key}:{key,__invalidOptions:true})),list:(options)=>__morningCall("kv.list",options===undefined?{}:options),set:(key,value,options)=>__morningCall("kv.set",options===undefined?{key,value}:(typeof options==="number"?{key,value,expectedRevision:options}:(__obj(options)?{...options,key,value}:{key,value,__invalidOptions:true}))),patch:(ops,options)=>__morningCall("kv.patch",options===undefined?{ops}:(__obj(options)?{...options,ops}:{ops,__invalidOptions:true})),delete:(key,options)=>__morningCall("kv.delete",options===undefined?{key}:(typeof options==="number"?{key,expectedRevision:options}:(__obj(options)?{...options,key}:{key,__invalidOptions:true})))}),events:Object.freeze({emit:(name,data)=>__morningCall("events.emit",{name,data}),list:(query)=>__morningCall("events.list",query===undefined?{}:query)}),notify:Object.freeze({send:a=>__morningCall("system.notify",a===undefined?{}:a)})});`)
		if err != nil {
			return err
		}
		if _, err := rt.RunScript(bootstrap); err != nil {
			return err
		}
		input := req.Input
		if len(input) == 0 {
			input = jsontext.Value("null")
		}
		safe, err := JSON(input, false)
		if err != nil {
			return err
		}
		in, err := rt.ParseJSON(safe)
		if err != nil {
			return err
		}
		if err := rt.Load(mod); err != nil {
			return err
		}
		v, err := rt.Call(hook, in)
		if err != nil {
			return err
		}
		if err := jobs.drain(); err != nil {
			return err
		}
		if state, value, ok := moejs.PromiseResult(v); ok {
			switch state {
			case moejs.PromiseFulfilled:
				v = value
			case moejs.PromiseRejected:
				return &moejs.Exception{Value: value}
			default:
				if s.RunOwned() {
					<-ctx.Done()
					return context.Cause(ctx)
				}
				return scriptArgument(name, "Script left an unresolved promise")
			}
		}
		if s.hook && parent == s.root && v.IsUndefined() {
			output = jsontext.Value("null")
			return nil
		}
		output, err = rt.AppendJSONWith(nil, v, moejs.JSONOptions{Strict: true})
		if s.outputBytes.Add(int64(len(output))) > int64(s.limits.OutputBytes) {
			return s.budget("output bytes")
		}
		if err != nil {
			return err
		}
		output, err = JSON(output, false)
		return err
	})
	jobs.finish(err)
	if cause := s.check(ctx); cause != nil {
		return nil, cause
	}
	if _, internal := stderrors.AsType[*moejs.InternalError](err); internal {
		return output, internalFailure("Script runtime failed", err)
	}
	if exception, ok := stderrors.AsType[*moejs.Exception](err); ok {
		if cause := exception.Unwrap(); cause != nil {
			err = cause
			if agenttool.IsCorrectable(err) && errors.Describe(err).Kind == errors.PermissionDenied && !agenttool.IsPolicyDenial(err) {
				err = errors.Join(err)
			}
		} else {
			detail := rt.StackTrace(exception)
			if detail == "" {
				detail = exception.Error()
			}
			err = scriptArgument(name, detail)
		}
	}
	if loss, ok := stderrors.AsType[*moejs.LossyJSONError](err); ok {
		err = scriptArgument(name, loss.Error())
	}
	if errors.Is(err, moejs.ErrNotCallable) || errors.Is(err, moejs.ErrHookNotFound) {
		if req.Export != "" {
			err = errors.ErrInvalidArgument.New(name + ": Server handler " + req.Export + " must be a callable function")
		} else {
			err = scriptArgument(name, "Script must export a default function")
		}
	}
	if errors.Is(err, moejs.ErrModulePending) {
		err = scriptArgument(name, "Module left an unresolved promise")
	}
	return output, err
}

func scriptArgument(filename, detail string) error {
	return errors.ErrInvalidArgument.New(filename + ": " + detail + "; export a default function returning JSON")
}

// Close stops admission, cancels in-flight scripts, and joins host calls before storage closes.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	for _, cancel := range e.active {
		cancel(context.Canceled)
	}
	e.mu.Unlock()
	e.wg.Wait()
}

func compileModule(ctx context.Context, filename, code string) (*moejs.Module, error) {
	mod, err := moejs.CompileWith(filename, code, moejs.CompileOptions{Context: ctx, TypeScript: strings.EqualFold(filepath.Ext(filename), ".ts")})
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, scriptArgument(filename, err.Error())
	}
	return mod, nil
}

func validateCompiledModule(filename string, mod *moejs.Module) error {
	if _, err := mod.Hook("default"); err != nil {
		return scriptArgument(filename, "Script must export a default function")
	}
	if len(mod.Requests()) > 0 {
		return scriptArgument(filename, "Module imports are unavailable; use morning.call for host capabilities")
	}
	return nil
}

func validateCompiledServerModule(filename string, mod *moejs.Module) error {
	if len(mod.Requests()) > 0 {
		return errors.ErrInvalidArgument.New(filename + ": Module imports are unavailable; use morning.call for host capabilities")
	}
	named := namedExports(mod)
	if len(named) == 0 {
		return errors.ErrInvalidArgument.New(filename + ": ui.server module must export at least one named handler function")
	}
	return nil
}

func namedExports(mod *moejs.Module) []string {
	raw := mod.Exports()
	out := make([]string, 0, len(raw))
	for _, exp := range raw {
		if exp == "default" || exp == "" {
			continue
		}
		out = append(out, exp)
	}
	slices.Sort(out)
	return out
}

// ValidateSource checks module syntax, the required default function, and zero module imports without executing it.
func ValidateSource(ctx context.Context, filename, code string) error {
	if len(code) == 0 {
		return errors.ErrInvalidArgument.New("Script code must not be empty")
	}
	if filename == "" {
		filename = "script.js"
	}
	mod, err := compileModule(ctx, filename, code)
	if err != nil {
		return err
	}
	return validateCompiledModule(filename, mod)
}

// ValidateServerSource compiles a bundled ui.server module, verifies zero external imports and at least one
// non-default named export, and returns the sorted list of named exports.
func ValidateServerSource(ctx context.Context, filename, code string) ([]string, error) {
	if len(code) == 0 {
		return nil, errors.ErrInvalidArgument.New("Server script code must not be empty")
	}
	if filename == "" {
		filename = "server.js"
	}
	mod, err := compileModule(ctx, filename, code)
	if err != nil {
		return nil, err
	}
	if err := validateCompiledServerModule(filename, mod); err != nil {
		return nil, err
	}
	return namedExports(mod), nil
}

// runInstalled retains the actual bundled code when a plugin runs inside another script.
func (e *Engine) runInstalled(ctx context.Context, nested *stateCall, req Request) (Result, error) {
	rawInput, err := auditRequestInput(req, nested.state.host)
	if err != nil {
		return Result{}, err
	}
	state := nested.state
	row := model.Record{ID: string(base.NewToolCallID()), RootID: state.root, ParentID: nested.parent, Owner: state.owner, Name: "installed_function", Input: rawInput, Status: "running", StartedAt: sqltype.NormalizeTime(time.Now())}
	row.Definition, err = invocationDefinition(nil, req.Targets)
	if err != nil {
		return Result{}, err
	}
	if err := state.save(ctx, row); err != nil {
		return Result{}, err
	}
	output, err := e.Evaluate(ctx, state, row.ID, req)
	row.Output, row.WriteAttempted, row.FinishedAt = string(output), nested.nestedWrite.Load(), sqltype.NormalizeTime(time.Now())
	row.Status = "succeeded"
	if err != nil {
		row.Status, row.Error = "failed", errors.Describe(err).Message
		if errors.Describe(err).Kind == errors.Canceled || errors.Is(err, context.Canceled) {
			row.Status = "canceled"
		}
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if saveErr := state.save(finish, row); saveErr != nil {
		err = errors.Join(err, saveErr)
	}
	return Result{ReceiptID: row.ID, Output: output, WriteAttempted: nested.nestedWrite.Load()}, err
}
