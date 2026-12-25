package script

import (
	"context"
	"encoding/json/jsontext"
	"sync"
	"time"

	"github.com/MoeForge/moejs"

	"github.com/vibeidle/morning/pkg/errors"
)

func modelOperation(name string) bool { return name == "llm.generate" || name == "agent.run" }

type modelQueue struct {
	mu        sync.Mutex
	active    int
	waiting   []func()
	serial    chan struct{}
	threshold time.Duration
	timer     *time.Timer
	deadline  time.Time
	inFlight  int
}

func (q *modelQueue) submit(job func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.active == 10 {
		q.waiting = append(q.waiting, job)
		return
	}
	q.active++
	go func() {
		for {
			job()
			q.mu.Lock()
			if len(q.waiting) == 0 {
				q.active--
				q.mu.Unlock()
				return
			}
			job = q.waiting[0]
			q.waiting[0] = nil
			q.waiting = q.waiting[1:]
			q.mu.Unlock()
		}
	}()
}

type modelJobs struct {
	ctx     context.Context
	state   *State
	parent  string
	rt      *moejs.Runtime
	mu      sync.Mutex
	ready   chan struct{}
	settled []func() error
	pending int
	group   sync.WaitGroup
}

func (q *modelQueue) watch(state *State, threshold time.Duration) func() {
	q.threshold = threshold
	q.deadline = time.Now().Add(threshold)
	q.timer = time.AfterFunc(threshold, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if !q.deadline.IsZero() && !time.Now().Before(q.deadline) {
			state.stop(errors.ErrResourceExhausted.New("Run-owned script stalled without host progress"))
		}
	})
	return func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.deadline = time.Time{}
		q.timer.Stop()
	}
}

func (q *modelQueue) progress(delta int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.inFlight += delta
	if q.inFlight > 0 {
		q.deadline = time.Time{}
		q.timer.Stop()
	} else {
		q.deadline = time.Now().Add(q.threshold)
		q.timer.Reset(q.threshold)
	}
}

func (j *modelJobs) finish(err error) {
	if !j.state.RunOwned() {
		return
	}
	if j.pending > 0 && err != nil {
		j.state.stop(err)
	}
	j.group.Wait()
}

func (j *modelJobs) call(name string, raw jsontext.Value) (output jsontext.Value, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			err = j.state.stop(internalFailure("Script model host failed", failure))
		}
	}()
	return j.state.Call(j.ctx, j.parent, name, raw)
}

func (j *modelJobs) sync(name string, raw jsontext.Value) (jsontext.Value, error) {
	var output jsontext.Value
	var err error
	done := make(chan struct{})
	j.state.worker.submit(func() {
		output, err = j.call(name, raw)
		close(done)
	})
	<-done
	return output, err
}

func (j *modelJobs) start(name string, raw jsontext.Value) moejs.Value {
	promise, resolve, reject := j.rt.NewPromise()
	j.pending++
	j.group.Add(1)
	j.state.worker.submit(func() {
		defer j.group.Done()
		out, err := j.call(name, raw)
		j.mu.Lock()
		j.settled = append(j.settled, func() error {
			if err != nil {
				value, ok := j.rt.ThrownValue(err)
				if !ok {
					return err
				}
				return reject(value)
			}
			value, err := j.rt.ParseJSON(out)
			if err != nil {
				return err
			}
			return resolve(value)
		})
		j.mu.Unlock()
		select {
		case j.ready <- struct{}{}:
		default:
		}
	})
	return promise
}

func (j *modelJobs) drain() error {
	for j.pending > 0 {
		select {
		case <-j.ctx.Done():
			return context.Cause(j.ctx)
		case <-j.ready:
		}
		j.mu.Lock()
		batch := j.settled
		j.settled = nil
		j.mu.Unlock()
		for _, settle := range batch {
			j.pending--
			if err := settle(); err != nil {
				return err
			}
		}
	}
	return nil
}
