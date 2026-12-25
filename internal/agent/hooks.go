package agent

import (
	"context"
	"slices"

	"github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/llm"
)

type hookBoundaryKey struct{}

type hookBoundary struct {
	step                int64
	write               bool
	records             []model.HookRecord
	save                func(context.Context, []model.HookRecord) error
	addedAt, addedCount int
	durable             bool
}

func (r *recording) hookBoundary(row model.Entry) (*hookBoundary, error) {
	boundary := &hookBoundary{durable: r.receipt.Checkpoint != nil, save: func(ctx context.Context, records []model.HookRecord) error {
		return r.store.SaveHooks(ctx, row.ID, records)
	}}
	if boundary.durable && !row.Hooks.IsSQLNull() {
		var err error
		boundary.records, err = row.Hooks.Decode[[]model.HookRecord]()
		if err != nil {
			return nil, err
		}
	}
	return boundary, nil
}

func DurableHooks(ctx context.Context) bool {
	boundary := boundaryFrom(ctx)
	return boundary != nil && boundary.durable
}

// WithoutHookBoundary returns a context detached from any durable Agent tool-call hook boundary.
func WithoutHookBoundary(ctx context.Context) context.Context {
	return context.WithValue(ctx, hookBoundaryKey{}, (*hookBoundary)(nil))
}

func HookHistory(ctx context.Context, point string) []model.HookRecord {
	boundary := boundaryFrom(ctx)
	if boundary == nil || !boundary.durable {
		return nil
	}
	var out []model.HookRecord
	for _, record := range boundary.records {
		if record.Point == point && record.Step == boundary.step {
			out = append(out, record)
		}
	}
	return out
}

func boundaryFrom(ctx context.Context) *hookBoundary {
	boundary, _ := ctx.Value(hookBoundaryKey{}).(*hookBoundary)
	return boundary
}

func HookStep(ctx context.Context) int64 {
	if boundary := boundaryFrom(ctx); boundary != nil {
		return boundary.step
	}
	return 0
}

func AppendHookMessages(ctx context.Context, req *llm.Request, messages []llm.Message) {
	if boundary := boundaryFrom(ctx); boundary != nil && len(messages) > 0 {
		if boundary.addedCount == 0 {
			boundary.addedAt = len(req.Messages)
		}
		boundary.addedCount += len(messages)
	}
	req.Messages = append(slices.Clone(req.Messages), messages...)
}

func NewHookRecord(ctx context.Context) func(context.Context, model.HookRecord) error {
	boundary := boundaryFrom(ctx)
	index := -1
	return func(ctx context.Context, record model.HookRecord) error {
		if boundary == nil {
			return nil
		}
		boundary.write = boundary.write || len(record.Writes) > 0
		if boundary.save == nil {
			return nil
		}
		record.Step = boundary.step
		if index < 0 {
			index = len(boundary.records)
			boundary.records = append(boundary.records, record)
		} else {
			boundary.records[index] = record
		}
		return boundary.save(ctx, boundary.records)
	}
}
