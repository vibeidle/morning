package channel

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// MaxTasks bounds the complete current list, including finished tasks.
	MaxTasks = 64
	// FinishedTaskLimit bounds recent outcomes retained by the SDK.
	FinishedTaskLimit = 8
	// FinishedTaskRetention is the maximum time a finished outcome remains listed.
	FinishedTaskRetention = 30 * time.Second
	// TaskReportDelay coalesces changes into a single snapshot on a healthy connection.
	TaskReportDelay = 100 * time.Millisecond
)

// Task updates one task in its original connection's list; disconnected or removed handles expire.
type Task struct {
	service *Service
	value   model.Task
}

// StartTask declares pending or running work. The SDK supplies timestamps and reports asynchronously.
// Work declared before the first connection is sent on connection; disconnection discards the list.
func (r *Service) StartTask(value model.Task) (*Task, error) {
	if value.State != "pending" && value.State != "running" {
		return nil, errors.ErrInvalidArgument.New("A new task must be pending or running.")
	}
	if err := validateTask(value); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneTasks(time.Now())
	if len(r.tasks) >= MaxTasks {
		return nil, errors.ErrInvalidArgument.New("Task list exceeds 64 items.")
	}
	for _, task := range r.tasks {
		if task.value.ID == value.ID {
			return nil, errors.ErrConflict.New("Task ID is already listed.")
		}
	}
	value.StartedAt = time.Now()
	value.UpdatedAt = value.StartedAt
	value.Progress = cloneTaskProgress(value.Progress)
	task := &Task{service: r, value: value}
	r.tasks = append(r.tasks, task)
	r.wakeTasks()
	return task, nil
}

// Update replaces state, progress and message. Running cannot return to pending and finished tasks cannot change.
// Use succeeded, failed or cancelled to finish; errors contain no automatically copied diagnostics.
func (t *Task) Update(state string, progress *model.TaskProgress, message string) error {
	r := t.service
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.tasks, t) {
		return errors.ErrNotFound.New("Task is no longer listed.")
	}
	if finishedTask(t.value.State) || t.value.State == "running" && state == "pending" {
		return errors.ErrConflict.New("Task state cannot move backwards or change after finishing.")
	}
	value := t.value
	value.State, value.Progress, value.Message = state, progress, message
	if err := validateTask(value); err != nil {
		return err
	}
	value.Progress = cloneTaskProgress(progress)
	value.UpdatedAt = time.Now()
	t.value = value
	r.pruneTasks(value.UpdatedAt)
	r.wakeTasks()
	return nil
}

func finishedTask(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled"
}

func validateTask(v model.Task) error {
	for _, field := range []struct {
		value    string
		max      int
		required bool
	}{{v.ID, 128, true}, {v.Type, 64, true}, {v.Title, 256, true}, {v.Message, 1024, false}} {
		if !taskText(field.value, field.max, field.required) {
			return errors.ErrInvalidArgument.New("Task field is empty, invalid UTF-8, or exceeds its byte limit.")
		}
	}
	if v.State != "pending" && v.State != "running" && !finishedTask(v.State) {
		return errors.ErrInvalidArgument.New("Unknown task state.")
	}
	if p := v.Progress; p != nil {
		if p.Current < 0 || math.IsNaN(p.Current) || math.IsInf(p.Current, 0) || !taskText(p.Unit, 32, false) || p.Total != nil && (*p.Total < 0 || math.IsNaN(*p.Total) || math.IsInf(*p.Total, 0)) {
			return errors.ErrInvalidArgument.New("Invalid task progress.")
		}
	}
	return nil
}

func taskText(v string, limit int, required bool) bool {
	return len(v) <= limit && utf8.ValidString(v) && !strings.ContainsRune(v, 0) && (!required || strings.TrimSpace(v) != "")
}

func cloneTaskProgress(p *model.TaskProgress) *model.TaskProgress {
	if p == nil {
		return nil
	}
	copy := *p
	if p.Total != nil {
		copy.Total = new(*p.Total)
	}
	return &copy
}

// wakeTasks coalesces notifications under mu; the existing connection loop owns all reporting.
func (r *Service) wakeTasks() {
	select {
	case r.taskWake <- struct{}{}:
	default:
	}
}

func (r *Service) pruneTasks(now time.Time) {
	finished := make([]*Task, 0)
	for _, task := range r.tasks {
		if finishedTask(task.value.State) {
			finished = append(finished, task)
		}
	}
	slices.SortFunc(finished, func(a, b *Task) int { return b.value.UpdatedAt.Compare(a.value.UpdatedAt) })
	r.tasks = slices.DeleteFunc(r.tasks, func(task *Task) bool {
		return finishedTask(task.value.State) && (now.Sub(task.value.UpdatedAt) >= FinishedTaskRetention || slices.Index(finished, task) >= FinishedTaskLimit)
	})
}

// reportTasks reports removal before publishing a new task that reuses a previously reported ID, even when updates coalesce.
func (r *Service) reportTasks(ctx context.Context, reported map[string]*Task) (time.Time, error) {
	r.mu.Lock()
	r.pruneTasks(time.Now())
	tasks := slices.Clone(r.tasks)
	items := make([]model.Task, 0, len(r.tasks))
	retained := make([]model.Task, 0, len(r.tasks))
	var next time.Time
	for _, task := range tasks {
		v := task.value
		v.Progress = cloneTaskProgress(v.Progress)
		items = append(items, v)
		if old := reported[v.ID]; old == nil || old == task {
			retained = append(retained, v)
		}
		if finishedTask(v.State) {
			expires := v.UpdatedAt.Add(FinishedTaskRetention)
			if next.IsZero() || expires.Before(next) {
				next = expires
			}
		}
	}
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	report := func(items []model.Task) error {
		return r.reportResult(ctx, "/api/channel/tasks", struct {
			Items []model.Task `json:"items"`
		}{items}, nil)
	}
	if len(retained) != len(items) {
		if err := report(retained); err != nil {
			return next, err
		}
	}
	if err := report(items); err != nil {
		return next, err
	}
	clear(reported)
	for i, task := range tasks {
		reported[items[i].ID] = task
	}
	return next, nil
}
