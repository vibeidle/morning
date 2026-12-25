package workflow

import (
	"cmp"
	"context"
	stderrors "errors"
	"slices"
	"sync"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// StepSpec describes one unit of actual work; dependencies may reference only handles already submitted to the same Run.
type StepSpec struct {
	// Name is a readable step name, not a behavior switch.
	Name string
	// InputID references persisted input; non-nil Input supplies its identity and is saved atomically.
	InputID base.TraceContentID
	// Input is large content not yet persisted; nil means use only InputID.
	Input *trace.Content
	// Needs lists prerequisites that must succeed.
	Needs []*Future
	// After lists prerequisites that need only finish; the work function must handle known gaps.
	After []*Future
}

// Step is an engine-assigned execution identity and output receiver, not a scheduler for child steps.
type Step struct {
	// ID is the current actual step's TypeID, linking model and tool records.
	ID     base.StepRunID
	output *trace.Content
}

// Result sets actual output and returns the business error; the engine handles status and persistence.
func (s *Step) Result(err error, output *trace.Content) error {
	s.output = output
	return err
}

// Future is a result handle within one Run; output and error become read-only on completion.
type Future struct {
	// ID is the admitted actual step's TypeID.
	ID     base.StepRunID
	scope  *flowScope
	done   chan struct{}
	output *trace.Content
	err    error
}

// Wait waits for step completion; canceling the waiter does not revoke the step. Cancel the Run to stop all work.
func (f *Future) Wait(ctx context.Context) (*trace.Content, error) {
	select {
	case <-f.done:
		return f.output, f.err
	default:
	}
	select {
	case <-f.done:
		return f.output, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Flow is a sequential orchestration path; parallel branches obtain independent paths through Parallel.
// Control code occupies no work slot, Do waits before continuing, and business code still expresses branches and loops.
// Do/Call/Parallel must not be called concurrently on the same path.
type Flow struct {
	scope    *flowScope
	frontier []*Future
}

type flowScope struct {
	store   *db.Store
	runID   base.RunID
	ctx     context.Context
	pending chan struct{}
	slots   chan struct{}
	shared  chan struct{}
	mu      sync.Mutex
	closed  bool
	fatal   error
	wg      sync.WaitGroup
}

func newFlow(ctx context.Context, store *db.Store, runID base.RunID, parallel int, shared chan struct{}) *Flow {
	return &Flow{scope: &flowScope{store: store, runID: runID, ctx: ctx, pending: make(chan struct{}, max(1, parallel)*2), slots: make(chan struct{}, max(1, parallel)), shared: shared}}
}

// Submit admits work; waiting for dependencies occupies no execution slot, and reaching the pending-work limit applies backpressure to submitters.
// fn executes only the current step; subsequent submissions and waits stay in the orchestration path to avoid holding a work slot while waiting for child steps.
// ctx should belong to the Run or its stage. Callers must Wait and return business errors or partial results to Work.
// The step inherits the stage deadline and call identity. Canceling the Run also cancels the step.
func (f *Flow) Submit(ctx context.Context, spec StepSpec, fn func(context.Context, *Step) error) (*Future, error) {
	s := f.scope
	if fn == nil || spec.Name == "" {
		return nil, errors.ErrInvalidArgument.New("Step requires a name and work")
	}
	deps := append(slices.Clone(spec.Needs), spec.After...)
	needs := slices.Clone(spec.Needs)
	ids := sqltype.StringList{}
	for _, dep := range deps {
		if dep == nil || dep.scope != s {
			return nil, errors.ErrInvalidArgument.New("Step dependency belongs to another run")
		}
		if !slices.Contains(ids, string(dep.ID)) {
			ids = append(ids, string(dep.ID))
		}
	}
	select {
	case s.pending <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil || ctx.Err() != nil {
		<-s.pending
		return nil, cmp.Or[error](ctx.Err(), s.ctx.Err(), errors.ErrConflict.New("Run no longer accepts steps"))
	}
	future := &Future{ID: base.NewStepRunID(), scope: s, done: make(chan struct{})}
	row := model.StepRun{ID: future.ID, RunID: s.runID, Name: spec.Name, Needs: ids, CreatedAt: sqltype.NormalizeTime(time.Now()), Status: "pending", InputContentID: spec.InputID}
	if err := s.store.CreateStep(ctx, row, spec.Input); err != nil {
		<-s.pending
		s.fatal = stderrors.Join(s.fatal, err)
		return nil, err
	}
	s.wg.Go(func() {
		defer func() { <-s.pending; close(future.done) }()
		stepCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(s.ctx, cancel)
		defer func() { stop(); cancel() }()
		status := "succeeded"
		for _, dep := range deps {
			_, err := dep.Wait(stepCtx)
			if stepCtx.Err() != nil {
				future.err = cmp.Or(ctx.Err(), stepCtx.Err())
				break
			}
			if err != nil && slices.Contains(needs, dep) {
				future.err = errors.ErrConflict.New("Required step did not succeed")
				status = "skipped"
				break
			}
		}
		if future.err == nil {
			future.err = cmp.Or(ctx.Err(), stepCtx.Err())
		}
		if future.err == nil {
			future.err = acquire(stepCtx, s.slots)
			if future.err == nil {
				defer func() { <-s.slots }()
				if s.shared != nil {
					future.err = acquire(stepCtx, s.shared)
					if future.err == nil {
						defer func() { <-s.shared }()
					}
				}
				if future.err == nil {
					future.err = s.store.StartStep(stepCtx, future.ID)
					if future.err != nil {
						s.recordFailure(future.err)
					} else {
						step := &Step{ID: future.ID}
						future.err = func() (err error) {
							defer recoverWork(&err)
							return fn(stepCtx, step)
						}()
						future.output = step.output
						if future.err == nil {
							future.err = cmp.Or(ctx.Err(), stepCtx.Err())
						}
					}
				}
			}
		}
		if stderrors.Is(future.err, context.Canceled) {
			future.err = cmp.Or(ctx.Err(), s.ctx.Err(), future.err)
		}
		if future.err != nil && status != "skipped" {
			status = "failed"
			if stderrors.Is(future.err, context.Canceled) {
				status = "canceled"
			}
		}
		message := ""
		if future.err != nil {
			report := errors.Describe(future.err)
			message = cmp.Or(report.Detail, report.Message)
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
		defer cancel()
		err := s.store.FinishStep(finish, future.ID, status, message, future.output)
		if err != nil {
			s.recordFailure(err)
			future.err = stderrors.Join(future.err, err)
		}
	})
	return future, nil
}

func acquire(ctx context.Context, slots chan struct{}) error {
	select {
	case slots <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-slots
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *flowScope) recordFailure(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fatal = stderrors.Join(s.fatal, err)
}

// Do executes the next step in a sequential path, starting only after prior steps finish; callers decide whether to continue after errors.
// Once the step is admitted, Do waits for its work and side effects to finish even if ctx is canceled.
func (f *Flow) Do(ctx context.Context, spec StepSpec, fn func(context.Context, *Step) error) error {
	spec.After = append(slices.Clone(spec.After), f.frontier...)
	future, err := f.Submit(ctx, spec, fn)
	if err != nil {
		return err
	}
	f.frontier = []*Future{future}
	_, err = future.Wait(context.WithoutCancel(ctx))
	return err
}

// Parallel executes bounded branches by input index and joins them; all branch steps use the same Run.
// Results follow input order; one branch's failure does not cancel others, and callers handle actual gaps.
func (f *Flow) Parallel(ctx context.Context, count int, fn func(context.Context, *Flow, int) error) []error {
	results := make([]error, count)
	tails := make([][]*Future, count)
	var mu sync.Mutex
	next := 0
	var wg sync.WaitGroup
	for range min(cap(f.scope.slots), count) {
		wg.Go(func() {
			for {
				mu.Lock()
				i := next
				next++
				mu.Unlock()
				if i >= count {
					return
				}
				if ctx.Err() != nil {
					results[i] = ctx.Err()
					continue
				}
				branch := &Flow{scope: f.scope, frontier: slices.Clone(f.frontier)}
				results[i] = func() (err error) {
					defer recoverWork(&err)
					return fn(ctx, branch, i)
				}()
				tails[i] = branch.frontier
			}
		})
	}
	wg.Wait()
	if count > 0 {
		f.frontier = nil
		for _, tail := range tails {
			f.frontier = append(f.frontier, tail...)
		}
	}
	return results
}

func (f *Flow) close() error {
	s := f.scope
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.wg.Wait()
	return s.fatal
}

// Ordered prepares windows in parallel and consumes them in input order; a slow first window does not stop other preparation branches from claiming work.
// Each branch persists its own content, retaining only step handles; consumption depends on its preparation branch and the previous consumption.
func (f *Flow) Ordered(ctx context.Context, count int, prepare func(context.Context, *Flow, int) error, consume func(context.Context, *Flow, int, error) error) []error {
	ready := make([]chan struct{}, count)
	tails := make([][]*Future, count)
	prepared := make([]error, count)
	for i := range ready {
		ready[i] = make(chan struct{})
	}
	source := &Flow{scope: f.scope, frontier: slices.Clone(f.frontier)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Close every ready even on cancellation, letting individual work receive cancellation so consumption cannot wait forever.
		var mu sync.Mutex
		next := 0
		var wg sync.WaitGroup
		for range min(cap(f.scope.slots), count) {
			wg.Go(func() {
				for {
					mu.Lock()
					i := next
					next++
					mu.Unlock()
					if i >= count {
						return
					}
					branch := &Flow{scope: f.scope, frontier: slices.Clone(source.frontier)}
					if ctx.Err() != nil {
						prepared[i] = ctx.Err()
					} else {
						prepared[i] = func() (err error) {
							defer recoverWork(&err)
							return prepare(ctx, branch, i)
						}()
					}
					tails[i] = branch.frontier
					close(ready[i])
				}
			})
		}
		wg.Wait()
	}()
	results := make([]error, count)
	for i := range count {
		<-ready[i]
		f.frontier = append(f.frontier, tails[i]...)
		if ctx.Err() != nil {
			results[i] = ctx.Err()
			continue
		}
		results[i] = consume(ctx, f, i, prepared[i])
	}
	<-done
	return results
}

// recoverWork recovers panics at the work closure boundary so existing finalization saves failure without exposing panic payloads.
func recoverWork(err *error) {
	if recover() != nil {
		*err = errors.ErrInternal.New("Workflow work panicked")
	}
}

type flowContextKey struct{}

// WithFlow attaches the active Run's Flow to ctx so nested tools (such as analyze.map) can submit child steps.
func WithFlow(ctx context.Context, flow *Flow) context.Context {
	if flow == nil {
		return ctx
	}
	return context.WithValue(ctx, flowContextKey{}, flow)
}

// FlowFrom returns the active Run's Flow from ctx, or nil outside a workflow Run.
func FlowFrom(ctx context.Context) *Flow {
	flow, _ := ctx.Value(flowContextKey{}).(*Flow)
	return flow
}

// RunID returns the workflow Run ID owned by this Flow.
func (f *Flow) RunID() base.RunID {
	return f.scope.runID
}

// SetStage updates the Run's current stage progress counts while the Run is executing.
func (f *Flow) SetStage(ctx context.Context, stage string, completed, total int64) error {
	return f.scope.store.SetStage(ctx, f.scope.runID, stage, completed, total)
}

// Call executes a sequential step with a named business result; large content still persists through Step.Result.
// Place generic methods after ordinary methods to keep Go 1.27 source and export-data method indexes aligned.
// Otherwise Staticcheck 0.8.1 misassigns Ordered's single-result fact to Call and panics.
func (f *Flow) Call[T any](ctx context.Context, spec StepSpec, fn func(context.Context, *Step) (T, error)) (T, error) {
	var value T
	err := f.Do(ctx, spec, func(ctx context.Context, step *Step) error {
		var err error
		value, err = fn(ctx, step)
		return err
	})
	return value, err
}
