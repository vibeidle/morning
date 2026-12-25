// Package workflow manages one execution's lifecycle; Flow manages steps and dependencies without exposing a user DAG DSL.
package workflow

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"sync"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Outcome is the terminal result of business processing, without triggers or configuration for a future Run.
type Outcome struct {
	// Status is succeeded or partial; Work returns errors through error.
	Status string
	// Result is optional serialized output, saved independently of debug details.
	Result jsontext.Value
	// Summary optionally overrides the single-line summary persisted on the terminal Run.
	Summary string
	// InsertedRows records unique workspace rows inserted by committed writes during this Run.
	InsertedRows int64
	// Usage records cumulative token usage across model calls during this Run.
	Usage *llm.Usage
	// Facts is optional authoritative system-authored RunFacts JSON persisted separately from Result.
	Facts jsontext.Value
	// RunKind optionally overrides the opaque caller-supplied run_kind classification on terminal persistence.
	RunKind string
	// HasPrimaryReport is an opaque caller-supplied flag persisted on terminal state.
	HasPrimaryReport bool
	// SearchText optionally updates the opaque caller-supplied search_text (UTF-8 truncated to at most 4 KiB).
	SearchText string
	// Cleanup runs after FinishRun persists terminal state (e.g., unregistering live RunCollector).
	Cleanup func()
}

// Work executes a launched Run and reads configuration only from the supplied snapshot.
type Work func(context.Context, model.Run, *Flow) (Outcome, error)

// StartOptions configures admission priority and optional opaque per-group concurrency limits.
// workflow never interprets group keys; callers supply opaque keys and positive limits.
type StartOptions struct {
	Background  bool
	GroupKeys   []string
	GroupLimits map[string]int
}

// Engine owns background execution and cancellation; it rejects at capacity without creating a wait or retry queue.
type Engine struct {
	store           *db.Store
	ctx             context.Context
	cancel          context.CancelFunc
	limit           int
	steps           chan struct{}
	backgroundSteps chan struct{}
	mu              sync.Mutex
	active          map[base.RunID]activeRun
	released        chan struct{}
	fgPending       bool
	closed          bool
	wg              sync.WaitGroup
	onError         func(error)
}

type activeRun struct {
	cancel     context.CancelFunc
	done       chan struct{}
	background bool
	groupKeys  []string
}

// New builds a bounded executor; ctx must have the service lifecycle, never an HTTP request context.
// onError receives terminal-state persistence or completion callback errors for the application's logging boundary.
func New(ctx context.Context, store *db.Store, limit, parallel int, onError func(error)) (*Engine, error) {
	if limit <= 0 || parallel <= 0 || onError == nil {
		return nil, errors.ErrInvalidArgument.New("Execution capacity and terminal error handler are required")
	}
	owned, cancel := context.WithCancel(ctx)
	return &Engine{
		store:           store,
		ctx:             owned,
		cancel:          cancel,
		limit:           limit,
		steps:           make(chan struct{}, parallel),
		backgroundSteps: make(chan struct{}, parallel),
		active:          make(map[base.RunID]activeRun),
		released:        make(chan struct{}),
		onError:         onError,
	}, nil
}

// Released returns a coalesced broadcast channel that closes when any active Run releases its execution slot.
// Callers should capture Released() before attempting admission and recheck capacity after waking.
func (e *Engine) Released() <-chan struct{} {
	e.mu.Lock()
	ch := e.released
	e.mu.Unlock()
	return ch
}

// SetForegroundPending informs the engine whether foreground work is waiting so MaxConcurrent==1
// yields the next released slot to foreground admission ahead of background retries.
func (e *Engine) SetForegroundPending(pending bool) {
	e.mu.Lock()
	wasPending := e.fgPending
	e.fgPending = pending
	if wasPending && !pending && e.released != nil {
		close(e.released)
		e.released = make(chan struct{})
	}
	e.mu.Unlock()
}

func (e *Engine) broadcastReleasedLocked() {
	if e.released != nil {
		close(e.released)
		e.released = make(chan struct{})
	}
}

// Start saves execution configuration before admission; once it returns, execution is independent of the caller's request lifetime.
// finished runs after the main terminal state is saved successfully, outside main execution capacity; it uses the service context without the Run's cancellation or deadline.
// Close cancels in-flight completion callbacks: once the service context is canceled, readback and callback failures only stop ancillary actions and are not reported to onError.
func (e *Engine) Start(ctx context.Context, run model.Run, work Work, finished func(context.Context, model.Run) error) (model.Run, error) {
	return e.start(ctx, run, work, finished, StartOptions{}, nil)
}

// StartBackground limits background executions to at most half the main capacity; total capacity of one permits one execution.
// It shares records, cancellation, and lifecycle with Start, adding no wait queue.
func (e *Engine) StartBackground(ctx context.Context, run model.Run, work Work, finished func(context.Context, model.Run) error) (model.Run, error) {
	return e.start(ctx, run, work, finished, StartOptions{Background: true}, nil)
}

// StartWithOptions starts a Run using explicit priority and opaque per-group concurrency limits.
func (e *Engine) StartWithOptions(ctx context.Context, run model.Run, opts StartOptions, work Work, finished func(context.Context, model.Run) error) (model.Run, error) {
	return e.start(ctx, run, work, finished, opts, nil)
}

// ClaimBackground reserves capacity before committing the owner's claim with its final Run ID.
func (e *Engine) ClaimBackground(ctx context.Context, claim func() (model.Run, error), work Work, finished func(context.Context, model.Run) error) (model.Run, error) {
	return e.start(ctx, model.Run{}, work, finished, StartOptions{Background: true}, claim)
}

func (e *Engine) ClaimForeground(ctx context.Context, claim func() (model.Run, error), work Work, finished func(context.Context, model.Run) error) (model.Run, error) {
	return e.start(ctx, model.Run{}, work, finished, StartOptions{}, claim)
}

// ClaimWithOptions reserves capacity and opaque per-group limits before committing the owner's claim.
func (e *Engine) ClaimWithOptions(ctx context.Context, opts StartOptions, claim func() (model.Run, error), work Work, finished func(context.Context, model.Run) error) (model.Run, error) {
	return e.start(ctx, model.Run{}, work, finished, opts, claim)
}

func normalizeGroupKeys(opts StartOptions) []string {
	if len(opts.GroupKeys) == 0 && len(opts.GroupLimits) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(opts.GroupKeys)+len(opts.GroupLimits))
	keys := make([]string, 0, len(opts.GroupKeys)+len(opts.GroupLimits))
	for _, k := range opts.GroupKeys {
		if k == "" {
			continue
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			keys = append(keys, k)
		}
	}
	for k := range opts.GroupLimits {
		if k == "" {
			continue
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			keys = append(keys, k)
		}
	}
	return keys
}

func (e *Engine) start(ctx context.Context, run model.Run, work Work, finished func(context.Context, model.Run) error, opts StartOptions, claim func() (model.Run, error)) (model.Run, error) {
	if work == nil {
		return model.Run{}, errors.ErrInvalidArgument.New("Run work is required")
	}
	background := opts.Background
	groupKeys := normalizeGroupKeys(opts)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.ctx.Err() != nil {
		return model.Run{}, errors.ErrUnavailable.New("Execution engine is closed")
	}
	running, backgrounds := 0, 0
	var groupCounts map[string]int
	if len(opts.GroupLimits) > 0 {
		groupCounts = make(map[string]int, len(opts.GroupLimits))
	}
	for _, state := range e.active {
		select {
		case <-state.done:
		default:
			running++
			if state.background {
				backgrounds++
			}
			if len(groupCounts) > 0 || len(opts.GroupLimits) > 0 {
				for _, gk := range state.groupKeys {
					if _, tracked := opts.GroupLimits[gk]; tracked {
						groupCounts[gk]++
					}
				}
			}
		}
	}
	if e.limit == 1 && background && e.fgPending {
		return model.Run{}, errors.ErrUnavailable.New("Execution capacity reserved for foreground")
	}
	if running >= e.limit || background && backgrounds >= max(1, e.limit/2) {
		return model.Run{}, errors.ErrUnavailable.New("Execution capacity is busy")
	}
	for key, limit := range opts.GroupLimits {
		if limit > 0 && groupCounts[key] >= limit {
			return model.Run{}, errors.ErrUnavailable.New("Execution group capacity is busy")
		}
	}
	if claim != nil {
		var err error
		run, err = claim()
		if err != nil {
			return model.Run{}, err
		}
	} else {
		run.ID = base.NewRunID()
	}
	if run.MaxParallel < 0 || run.MaxParallel > 100 {
		return model.Run{}, errors.ErrInvalidArgument
	}
	run.MaxParallel = cmp.Or(run.MaxParallel, 1)
	run.Status = "running"
	run.StartedAt = sqltype.NormalizeTime(time.Now())
	run.TotalSteps = -1
	if err := e.store.CreateRun(ctx, run); err != nil {
		return model.Run{}, err
	}
	owned, cancel := context.WithCancel(e.ctx)
	if !run.DeadlineAt.IsZero() {
		cancel()
		owned, cancel = context.WithDeadline(e.ctx, run.DeadlineAt)
	}
	state := activeRun{cancel: cancel, done: make(chan struct{}), background: background, groupKeys: groupKeys}
	e.active[run.ID] = state
	e.wg.Go(func() {
		defer func() {
			cancel()
			e.mu.Lock()
			delete(e.active, run.ID)
			e.broadcastReleasedLocked()
			e.mu.Unlock()
		}()
		shared := e.steps
		if background {
			shared = e.backgroundSteps
		}
		flow := newFlow(owned, e.store, run.ID, run.MaxParallel, shared)
		outcome, err := func() (outcome Outcome, err error) {
			defer recoverWork(&err)
			return work(owned, run, flow)
		}()
		if err != nil {
			cancel()
		}
		err = stderrors.Join(err, flow.close())
		if err == nil {
			err = owned.Err()
		}
		status, message := outcome.Status, ""
		if err != nil {
			status = "failed"
			report := errors.Describe(err)
			message = cmp.Or(report.Detail, report.Message)
			if report.Kind == errors.Canceled {
				status = "canceled"
			}
			if report.Kind == errors.DeadlineExceeded {
				message = "Execution deadline exceeded"
			}
		} else if status != "succeeded" && status != "partial" {
			status = "failed"
			message = "Work returned an invalid terminal state"
		}
		var content *trace.Content
		if len(outcome.Result) > 0 {
			if outcome.Result.IsValid() {
				content = new(db.NewContent(run.ID, "json", string(outcome.Result)))
			} else {
				status = "failed"
				message = "Work returned invalid result JSON"
			}
		}
		var factsContent *trace.Content
		if len(outcome.Facts) > 0 && outcome.Facts.IsValid() {
			factsContent = new(db.NewContent(run.ID, "run_facts", string(outcome.Facts)))
		} else if outcome.Usage != nil || outcome.InsertedRows > 0 {
			if rawFacts, mErr := json.Marshal(struct {
				InsertedRows int64      `json:"insertedRows,omitzero"`
				Usage        *llm.Usage `json:"usage,omitempty"`
			}{InsertedRows: outcome.InsertedRows, Usage: outcome.Usage}); mErr == nil {
				factsContent = new(db.NewContent(run.ID, "run_facts", string(rawFacts)))
			}
		}
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(e.ctx), 5*time.Second)
		defer finishCancel()
		finishOpts := []db.FinishOption{
			db.WithSummary(outcome.Summary),
			db.WithInsertedRows(outcome.InsertedRows),
			db.WithFacts(factsContent),
			db.WithRunKind(outcome.RunKind),
			db.WithHasPrimaryReport(outcome.HasPrimaryReport),
			db.WithSearchText(outcome.SearchText),
		}
		finishErr := e.store.FinishRun(finishCtx, run.ID, status, message, content, finishOpts...)
		if outcome.Cleanup != nil {
			outcome.Cleanup()
		}
		close(state.done)
		e.mu.Lock()
		e.broadcastReleasedLocked()
		e.mu.Unlock()
		if finishErr != nil {
			e.onError(finishErr)
			return
		}
		if finished != nil && e.ctx.Err() == nil {
			saved, err := e.store.Run(e.ctx, run.ID)
			if err == nil {
				err = finished(e.ctx, saved)
			}
			if err != nil && e.ctx.Err() == nil {
				e.onError(err)
			}
		}
	})
	return run, nil
}

// Cancel stops the current execution; cancellation does not undo external actions that already occurred.
func (e *Engine) Cancel(id base.RunID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	state, ok := e.active[id]
	if !ok {
		return errors.ErrConflict.New("Run is not active in this process")
	}
	select {
	case <-state.done:
		return errors.ErrConflict.New("Run has already finished")
	default:
	}
	state.cancel()
	return nil
}

// Active means this process may still write execution or ancillary call records, not that Run.Status=running.
func (e *Engine) Active(id base.RunID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.active[id]
	return ok
}

// Close stops admission, cancels all in-flight executions and completion callbacks, and waits for records to persist before returning.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	e.cancel()
	e.mu.Unlock()
	e.wg.Wait()
}

// Wait waits for this process's execution to finish and persist its terminal state; canceling the waiter does not cancel the Run.
// It can return while Active still protects the completion callback's records from cleanup.
func (e *Engine) Wait(ctx context.Context, id base.RunID) error {
	e.mu.Lock()
	state, ok := e.active[id]
	e.mu.Unlock()
	if !ok {
		return nil
	}
	select {
	case <-state.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
