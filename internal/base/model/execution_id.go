package model

import (
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// RunID identifies continually appended execution records using a UUIDv7 TypeID.
type RunID string

// NewRunID generates an execution record identity.
func NewRunID() RunID { return RunID(id.NewTypeID("run")) }

// Validate checks the type prefix and UUIDv7 encoding.
func (v RunID) Validate() error {
	if !id.ValidTypeID(string(v), "run") {
		return errors.ErrInvalidArgument.New("Invalid execution record ID")
	}
	return nil
}

// StepRunID identifies continually appended execution records using a UUIDv7 TypeID.
type StepRunID string

// NewStepRunID generates an execution record identity.
func NewStepRunID() StepRunID { return StepRunID(id.NewTypeID("step")) }

// Validate checks the type prefix and UUIDv7 encoding.
func (v StepRunID) Validate() error {
	if !id.ValidTypeID(string(v), "step") {
		return errors.ErrInvalidArgument.New("Invalid execution record ID")
	}
	return nil
}

// TraceContentID identifies continually appended execution records using a UUIDv7 TypeID.
type TraceContentID string

// NewTraceContentID generates an execution record identity.
func NewTraceContentID() TraceContentID { return TraceContentID(id.NewTypeID("trace")) }

// Validate checks the type prefix and UUIDv7 encoding.
func (v TraceContentID) Validate() error {
	if !id.ValidTypeID(string(v), "trace") {
		return errors.ErrInvalidArgument.New("Invalid execution record ID")
	}
	return nil
}

// TaskID identifies continually added background work configurations using a UUIDv7 TypeID.
type TaskID string

// NewTaskID generates a task identity.
func NewTaskID() TaskID { return TaskID(id.NewTypeID("task")) }

// Validate checks the task prefix and UUIDv7 encoding.
func (v TaskID) Validate() error {
	if !id.ValidTypeID(string(v), "task") {
		return errors.ErrInvalidArgument.New("Invalid task ID")
	}
	return nil
}
