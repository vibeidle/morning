package agent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"sync"
	"time"

	"github.com/rs/zerolog"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Reference is the host's reference mapping for this call, used only for execution auditing and not sent to the model.
type Reference struct {
	// Ref is the model-visible local reference.
	Ref string `json:"ref"`
	// ID is the host's actual resource identity.
	ID string `json:"id"`
	// Label is the display name used to expand content references; when empty, the host retains the actual identity.
	Label string `json:"label,omitempty"`
}

// Call is one host-provided execution whose configuration comes from the current request, not Session.
type Call struct {
	HostMessageID string
	ProjectInput  func(Handle) error
	// CheckpointHost is the private Chat launch binding. Other entry points do not set it.
	CheckpointHost jsontext.Value
	// RestartEntryID continues the existing input, unlike a reserved deferred answer.
	RestartEntryID base.AgentEntryID
	// Ready waits until the host has restored its projection before any loop boundary runs.
	Ready <-chan error
	// ResumeEntryID is the durable input reserved when a deferred tool was answered.
	ResumeEntryID base.AgentEntryID
	// SessionID explicitly reuses an Agent session and is mutually exclusive with Scope/Key.
	SessionID base.AgentSessionID
	// Scope is the host-defined reuse scope.
	Scope string
	// Key is an optional reuse key; empty creates a new Agent session.
	Key string
	// RunID is an optional task origin.
	RunID base.RunID
	// StepRunID is an optional step origin.
	StepRunID base.StepRunID
	// Request contains the effective model, tools, instructions, and input for this call.
	Request Request
	// Model is the model entry point with current authorization for this call.
	Model Model
	// Tools is the tool entry point with current authorization for this call.
	Tools Tools
	// References snapshots host reference mappings without participating in model input or authorization.
	References []Reference
	// Emit emits public model deltas.
	Emit func(llm.Event) error
	// OnSteerConsumed associates each host input with the model request consuming the batch.
	// When unset, no callback runs; external Chat and direct calls are unaffected.
	OnSteerConsumed func(context.Context, []agentmodel.Entry) error
}

// Handle identifies accepted input without introducing a separate execution resource.
type Handle struct {
	// SessionID identifies the Agent session providing context.
	SessionID base.AgentSessionID
	// InputEntryID identifies the initial input message for this call.
	InputEntryID base.AgentEntryID
}

// pendingSteer is accepted supplementary input that has not yet entered a model request.
type pendingSteer struct {
	// message is the model-visible user message.
	message      llm.Message
	notification bool
	entry        agentmodel.Entry
}

type activeCall struct {
	handle    Handle
	cancel    context.CancelCauseFunc
	done      chan struct{}
	pending   []pendingSteer
	accepting bool
	recording *recording
}

var errStopping = stderrors.New("agent service is stopping")

const defaultCancelWriteTimeout = 5 * time.Second

// Service owns mutual exclusion within a Session and active calls; it rejects requests when busy instead of queuing them.
type Service struct {
	store              *agentdb.Store
	mu                 sync.Mutex
	active             map[base.AgentSessionID]*activeCall
	closed             bool
	wg                 sync.WaitGroup
	cancelWriteTimeout time.Duration
	// PrepareMedia converts stable media references to model-usable content; when unset, input is preserved.
	PrepareMedia func(context.Context, llm.Request) (llm.Request, llm.Request, error)
}

// NewService assembles independent Agent session storage without starting background threads.
func NewService(store *agentdb.Store) *Service {
	return &Service{store: store, active: make(map[base.AgentSessionID]*activeCall)}
}

// Store provides persistent storage for host read-only projections and explicit cleanup.
func (s *Service) Store() *agentdb.Store { return s.store }

// Start accepts input and executes asynchronously; finish belongs to the active call, and Session remains exclusive until finalization completes.
func (s *Service) Start(ctx context.Context, call Call, finish func(context.Context, Handle, Result, error) error) (Handle, error) {
	active, rec, owned, err := s.admit(ctx, call)
	if err != nil {
		return Handle{}, err
	}
	go func() {
		defer s.release(active)
		if call.Ready != nil {
			if err := <-call.Ready; err != nil {
				return
			}
		}
		result, err := rec.run(owned, call)
		if rec.receipt.Checkpoint != nil && errors.Is(context.Cause(owned), errStopping) {
			return
		}
		if rec.receipt.Checkpoint != nil {
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(owned), 5*time.Second)
			next := *rec.receipt.Checkpoint
			next.Phase = agentmodel.PhaseFinished
			next.Outcome, next.Failure = terminal(err)
			if result.AwaitingInput && err == nil {
				next.Outcome = "awaiting_input"
			}
			err = errors.Join(err, rec.advance(writeCtx, next))
			cancel()
		}
		if finish != nil {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(owned), 5*time.Second)
			defer cancel()
			if e := finish(closeCtx, active.handle, result, err); e != nil {
				err = errors.Join(err, e)
			}
		}
		if err := rec.finish(result, err); err != nil {
			xlog.WithError(zerolog.Ctx(owned).Error().Str("sessionID", string(active.handle.SessionID)), err).Msg("Failed to save agent execution receipt")
		}
	}()
	return active.handle, nil
}

// ResolveSession resolves an existing Agent session by ID or creates/looks up one by (scope, key).
func (s *Service) ResolveSession(ctx context.Context, id base.AgentSessionID, scope, key string) (base.AgentSessionID, error) {
	sess, err := s.store.Resolve(ctx, id, scope, key)
	if err != nil {
		return "", err
	}
	return sess.ID, nil
}

// RunEntries returns all persisted Agent entries linked to a Run ordered chronologically.
func (s *Service) RunEntries(ctx context.Context, id base.RunID) ([]agentmodel.Entry, error) {
	return s.store.RunEntries(ctx, id)
}

// Run executes one loop synchronously; rejected input is not written to the Agent session.
func (s *Service) Run(ctx context.Context, call Call) (Result, error) {
	active, rec, owned, err := s.admit(ctx, call)
	if err != nil {
		return Result{}, err
	}
	defer s.release(active)
	result, err := rec.run(owned, call)
	result.SessionID = active.handle.SessionID
	return result, errors.Join(err, rec.finish(result, err))
}

func (s *Service) admit(ctx context.Context, call Call) (*activeCall, *recording, context.Context, error) {
	if call.Model == nil || call.RestartEntryID == "" && len(call.Request.Model.Messages) == 0 {
		return nil, nil, nil, errors.ErrInvalidArgument.New("Agent model and input are required")
	}
	for _, m := range call.Request.Model.Messages {
		if err := m.Validate(); err != nil {
			return nil, nil, nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, nil, errors.ErrUnavailable
	}
	session, err := s.store.Resolve(ctx, call.SessionID, call.Scope, call.Key)
	if err != nil {
		return nil, nil, nil, err
	}
	if s.active[session.ID] != nil {
		return nil, nil, nil, errors.ErrConflict.New("Agent session is busy; use steer or cancel")
	}
	if blocking, err := s.store.Blocking(ctx, session.ID); err == nil {
		if blocking.Status == agentmodel.DeferredStateDispatching {
			return nil, nil, nil, errors.ErrConflict.New("Tool action is currently executing; please wait")
		}
		return nil, nil, nil, errors.ErrConflict.New("Session is waiting for user input")
	} else if !errors.Is(err, errors.ErrNotFound) {
		return nil, nil, nil, err
	}
	owned, cancel := context.WithCancelCause(ctx)
	a := &activeCall{handle: Handle{SessionID: session.ID, InputEntryID: base.NewAgentEntryID()}, cancel: cancel, done: make(chan struct{}), accepting: true}
	if call.ResumeEntryID != "" {
		a.handle.InputEntryID = call.ResumeEntryID
	}
	if call.RestartEntryID != "" {
		a.handle.InputEntryID = call.RestartEntryID
	}
	rec := &recording{service: s, active: a, call: call, store: s.store}
	if err := rec.start(ctx); err != nil {
		cancel(nil)
		return nil, nil, nil, err
	}
	a.recording = rec
	s.active[session.ID] = a
	s.wg.Add(1)
	return a, rec, owned, nil
}

func (s *Service) release(a *activeCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.cancel(nil)
	delete(s.active, a.handle.SessionID)
	close(a.done)
	s.wg.Done()
}

// Steer accepts supplementary input only for the current active call without queuing the next round.
// messageID is the public message ID already saved by the host, used to associate reply segments when consumed; empty means none.
func (s *Service) Steer(id base.AgentSessionID, text, messageID string) error {
	if text == "" {
		return errors.ErrInvalidArgument
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.SteerMessage(ctx, id, llm.TextMessage(llm.RoleUser, text), messageID)
}

// SteerMessage persists supplementary input before accepting it, retaining stable media references.
func (s *Service) SteerMessage(ctx context.Context, id base.AgentSessionID, message llm.Message, messageID string) error {
	return s.steerMessage(ctx, id, message, messageID, false)
}

func (s *Service) steerMessage(ctx context.Context, id base.AgentSessionID, message llm.Message, messageID string, notification bool) error {
	if message.Role != llm.RoleUser || len(message.Text()) > 128<<10 {
		return errors.ErrInvalidArgument
	}
	if err := message.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.active[id]
	if a == nil || !a.accepting {
		return errors.ErrConflict.New("No active agent call accepts steering")
	}
	row := a.recording.entry("user", "steer")
	if notification {
		row.Source = "notification"
	}
	row.HostMessageID = messageID
	row.Status = "unconsumed"
	row.Error = "Execution ended before this steering input was consumed"
	data, err := json.Marshal([]llm.Message{message})
	if err != nil {
		return err
	}
	content := a.recording.content(data)
	row.ContentID = content.ID
	if err := s.store.Append(ctx, &row, content); err != nil {
		return err
	}
	a.pending = append(a.pending, pendingSteer{message: message, entry: row, notification: notification})
	return nil
}

// Cancel stops the current active call without releasing mutual exclusion before finalization.
func (s *Service) Cancel(ctx context.Context, id base.AgentSessionID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.active[id]
	if a == nil {
		return errors.ErrConflict.New("Agent session is idle")
	}
	if a.recording.call.CheckpointHost != nil || a.recording.call.RestartEntryID != "" {
		timeout := s.cancelWriteTimeout
		if timeout <= 0 {
			timeout = defaultCancelWriteTimeout
		}
		cancelCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if err := s.store.RequestCancel(cancelCtx, a.handle.InputEntryID); err != nil {
			return err
		}
	}
	a.accepting = false
	a.cancel(context.Canceled)
	return nil
}

// Wait waits for the specified input to finish without accidentally waiting for a later call.
func (s *Service) Wait(ctx context.Context, h Handle) error {
	s.mu.Lock()
	a := s.active[h.SessionID]
	if a == nil || a.handle.InputEntryID != h.InputEntryID {
		s.mu.Unlock()
		return nil
	}
	done := a.done
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

// Active reports whether execution or finalization is in progress.
func (s *Service) Active(id base.AgentSessionID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[id] != nil
}

// SuspendChat stops durable calls at shutdown without turning process exit into user cancellation.
func (s *Service) SuspendChat() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, call := range s.active {
		if call.recording.call.CheckpointHost != nil || call.recording.call.RestartEntryID != "" {
			call.accepting = false
			call.cancel(errStopping)
		}
	}
}

// Close rejects new input, cancels active executions, and waits for them.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	for _, a := range s.active {
		a.accepting = false
		a.cancel(errStopping)
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// Delete refuses to clean up an active Agent session and does not delete shared media.
func (s *Service) Delete(ctx context.Context, id base.AgentSessionID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[id] != nil {
		return errors.ErrConflict
	}
	return s.store.Delete(ctx, id)
}

func terminal(err error) (string, string) {
	if err == nil {
		return "succeeded", ""
	}
	state := "failed"
	r := errors.Describe(err)
	if errors.Is(err, context.Canceled) {
		return "canceled", errors.Describe(context.Canceled).Message
	}
	if r.Kind == errors.Canceled {
		state = "canceled"
	}
	if errors.Is(err, ErrInterrupted) {
		state = "interrupted"
	}
	if r.Detail != "" {
		return state, r.Detail
	}
	return state, r.Message
}
func now() time.Time { return sqltype.NormalizeTime(time.Now()) }

// Execution returns the actual processing receipt for an input.
func (s *Service) Execution(ctx context.Context, h Handle) (agentmodel.Entry, agentmodel.Execution, error) {
	row, err := s.store.Entry(ctx, h.InputEntryID)
	if err != nil {
		return row, agentmodel.Execution{}, err
	}
	if row.SessionID != h.SessionID {
		return row, agentmodel.Execution{}, errors.ErrNotFound
	}
	x, err := row.Execution.Decode[agentmodel.Execution]()
	return row, x, err
}
