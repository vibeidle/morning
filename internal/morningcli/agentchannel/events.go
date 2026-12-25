package agentchannel

import (
	"context"
	json "encoding/json/v2"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const defaultPublishTimeout = 10 * time.Second

// Publisher connects provider event decisions to the SDK: only live new or changed messages are reported.
type Publisher struct {
	service *channel.Service
	// timeout bounds the total time for one report; a timeout remains a best-effort failure and does not block later scans.
	timeout time.Duration
}

// NewPublisher reports committed message snapshots from this batch without reentering query/rebuild paths during scan commits.
func NewPublisher(service *channel.Service) *Publisher {
	return &Publisher{service: service, timeout: defaultPublishTimeout}
}

// Publish sends message.created or message.updated for committed snapshots.
// Delivery is best effort: Sink records failures without rolling back committed projections.
func (p *Publisher) Publish(ctx context.Context, _ string, ownerID string, kind store.EventKind, snapshot []byte) error {
	if p.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.timeout)
		defer cancel()
	}
	var message channelmodel.Message
	if err := json.Unmarshal(snapshot, &message); err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot read the committed message snapshot")
	}
	message.SessionID = ownerID
	query.LocalMessage(&message)
	var event channelmodel.Event
	var err error
	switch kind {
	case store.EventCreated:
		event, err = channel.MessageCreated(message)
	case store.EventUpdated:
		event, err = channel.MessageUpdated(message)
	default:
		return errors.ErrInvalidArgument.New("Unsupported message event.")
	}
	if err != nil {
		return err
	}
	if !message.Time.IsZero() {
		at := message.Time
		event.Time = &at
	}
	results, err := p.service.ReportEvents(ctx, []channelmodel.Event{event})
	if err != nil {
		return err
	}
	if len(results) != 1 {
		return errors.ErrUpstream.New("Event result count does not match the batch.")
	}
	if results[0].Notification == "rejected" {
		if results[0].Reason != "" {
			return errors.ErrInvalidArgument.Newf("Event rejected: %s", results[0].Reason)
		}
		return errors.ErrInvalidArgument.New("Event rejected.")
	}
	return nil
}
