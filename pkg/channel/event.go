package channel

import (
	"encoding/json/v2"

	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// NewEvent encodes an object event; registration identity is supplied by morning.
func NewEvent(kind string, data any) (model.Event, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return model.Event{}, err
	}
	if !object(raw) || len(raw) > 1<<20 {
		return model.Event{}, errors.ErrInvalidArgument.New("Event data must be an object of at most 1 MiB.")
	}
	return model.Event{Type: kind, Data: raw}, nil
}

// ChannelUpdated reports mutable profile fields; omitted fields remain unchanged.
func ChannelUpdated(info model.ChannelInfo) (model.Event, error) {
	if err := info.Icon.Validate(); err != nil {
		return model.Event{}, err
	}
	if info.Icon != nil {
		info.Icon = info.Icon.Normalized()
	}
	return NewEvent("channel.updated", info)
}

// ToolsChanged requests a fresh declaration list.
func ToolsChanged() (model.Event, error) { return NewEvent("tools.changed", struct{}{}) }

// ResourcesChanged requests a fresh resource declaration list.
func ResourcesChanged() (model.Event, error) { return NewEvent("resources.changed", struct{}{}) }

// MessageCreated reports a complete message snapshot.
func MessageCreated(message model.Message) (model.Event, error) {
	return NewEvent("message.created", message)
}

// MessageUpdated replaces a complete message snapshot, including zero values.
func MessageUpdated(message model.Message) (model.Event, error) {
	return NewEvent("message.updated", message)
}

// MessageRemoved reports a deletion within a session.
func MessageRemoved(sessionID, messageID string) (model.Event, error) {
	return NewEvent("message.removed", model.MessageRemoved{SessionID: sessionID, ID: messageID})
}

// SubsessionUpdated reports authoritative thread metadata.
func SubsessionUpdated(thread model.Subsession) (model.Event, error) {
	return NewEvent("subsession.updated", thread)
}

// SyncDeltaEvent constructs an incremental directory event without acknowledging it.
func SyncDeltaEvent(delta model.SyncDelta) (model.Event, error) {
	return NewEvent("sync.delta", delta)
}
