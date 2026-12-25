package channel

import (
	"context"
	"slices"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ReportTasks atomically replaces transient state on the authenticated live connection.
func (m *Service) ReportTasks(ctx context.Context, items []model.ChannelTask) error {
	b, ok := ctx.Value(sessionKey{}).(*binding)
	if !ok {
		return errors.ErrUnauthenticated
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.bindings[b.info.ID] != b || !b.alive() || !b.ready {
		return model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "Channel is offline.")
	}
	for _, item := range items {
		for _, old := range b.tasks {
			if old.ID != item.ID {
				continue
			}
			if old.State == "running" && item.State == "pending" || (old.State == "succeeded" || old.State == "failed" || old.State == "cancelled") && item != old {
				return errors.ErrInvalidArgument.New("Task state cannot move backwards or change after finishing.")
			}
		}
	}
	b.tasks = slices.Clone(items)
	return nil
}

// ListTasks returns only the current live binding's snapshot; offline Channels return an empty list.
func (m *Service) ListTasks(id base.ChannelID) []model.ChannelTask {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b := m.bindings[id]; !m.closed && b.alive() && b.ready {
		return slices.Clone(b.tasks)
	}
	return nil
}
