package notify

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

type dispatchItem struct {
	DedupKey        string
	Category        string
	Kind            string
	AlertEventType  string
	FaultDomain     string
	SourceID        string
	SourceName      string
	OccurrenceCount int
	SuppressedCount int
	ItemCount       int
	Severity        string
	Title           string
	Summary         string
	Link            string
	Recovery        bool
}

func producerEventType(category string) string {
	switch category {
	case model.NotificationCategoryOps:
		return event.SystemAlert
	case model.NotificationCategoryAttention:
		return event.SystemAttentionReminder
	case model.NotificationCategoryCustom:
		return event.SystemCustomNotification
	default:
		return ""
	}
}

func (s *Service) dispatch(ctx context.Context, item dispatchItem) (int, error) {
	cfg, err := s.Config(ctx)
	if err != nil {
		return 0, err
	}
	item.Title = model.SanitizeNotificationText(item.Title, model.NotificationMaxTitleRunes)
	item.Summary = model.SanitizeNotificationText(item.Summary, model.NotificationMaxSummaryRunes)
	item.SourceName = model.SanitizeNotificationText(item.SourceName, model.NotificationMaxTitleRunes)
	if validLink, err := model.ValidateNotificationLink(item.Link); err == nil {
		item.Link = validLink
	} else {
		item.Link = ""
	}

	if busType := producerEventType(item.Category); busType != "" {
		payload := model.NotificationEventPayload{
			DedupKey:        item.DedupKey,
			Category:        item.Category,
			Kind:            item.Kind,
			AlertEventType:  item.AlertEventType,
			FaultDomain:     item.FaultDomain,
			SourceID:        item.SourceID,
			SourceName:      item.SourceName,
			OccurrenceCount: item.OccurrenceCount,
			SuppressedCount: item.SuppressedCount,
			ItemCount:       item.ItemCount,
			Severity:        item.Severity,
			Title:           item.Title,
			Summary:         item.Summary,
			Link:            item.Link,
			Recovery:        item.Recovery,
		}
		if err := s.publishEvent(ctx, busType, payload); err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("eventType", busType), err).Msg("Failed to publish notification domain event")
		}
	}

	dispatched := 0
	if cfg.Desktop.Enabled && cfg.Desktop.Sources.Allows(item.Category) {
		if row, err := s.deliverDesktop(ctx, cfg, item); err == nil && isDeliveryDispatched(row.Status) {
			dispatched++
		}
	}
	if cfg.IM.Enabled && cfg.IM.Sources.Allows(item.Category) {
		if row, err := s.deliverIM(ctx, cfg, item); err == nil && isDeliveryDispatched(row.Status) {
			dispatched++
		}
	}
	return dispatched, nil
}

func isDeliveryDispatched(status string) bool {
	switch status {
	case model.NotificationStatusDispatched, model.NotificationStatusPending, model.NotificationStatusSent:
		return true
	default:
		return false
	}
}

func (s *Service) deliverDesktop(ctx context.Context, cfg model.NotificationConfig, item dispatchItem) (model.NotificationDelivery, error) {
	id := base.NewNotificationDeliveryID()
	payload := model.NotificationEventPayload{
		ID:              string(id),
		DedupKey:        item.DedupKey,
		Category:        item.Category,
		Kind:            item.Kind,
		AlertEventType:  item.AlertEventType,
		FaultDomain:     item.FaultDomain,
		SourceID:        item.SourceID,
		SourceName:      item.SourceName,
		OccurrenceCount: item.OccurrenceCount,
		SuppressedCount: item.SuppressedCount,
		ItemCount:       item.ItemCount,
		Severity:        item.Severity,
		Title:           item.Title,
		Summary:         item.Summary,
		Link:            item.Link,
		Silent:          cfg.Desktop.Silent,
		Recovery:        item.Recovery,
	}
	status := model.NotificationStatusDispatched
	errMsg := ""
	if err := s.publishEvent(ctx, event.SystemNotificationDesktop, payload); err != nil {
		status = model.NotificationStatusFailed
		errMsg = model.SanitizeNotificationText(errors.Describe(err).Message, model.NotificationMaxErrorRunes)
	}
	return s.recordDelivery(ctx, model.NotificationDelivery{
		ID:             id,
		DedupKey:       item.DedupKey,
		Category:       item.Category,
		Kind:           item.Kind,
		FaultDomain:    item.FaultDomain,
		SourceName:     item.SourceName,
		AlertEventType: item.AlertEventType,
		ItemCount:      item.ItemCount,
		ChannelKind:    model.NotificationChannelDesktop,
		Status:         status,
		Title:          item.Title,
		Summary:        item.Summary,
		Link:           item.Link,
		Error:          errMsg,
		CreatedAt:      s.now(),
	})
}

func (s *Service) deliverIM(ctx context.Context, cfg model.NotificationConfig, item dispatchItem) (model.NotificationDelivery, error) {
	id := base.NewNotificationDeliveryID()
	target := s.pickOnlineIMTarget(cfg)
	if target == nil {
		return s.recordDelivery(ctx, model.NotificationDelivery{
			ID:             id,
			DedupKey:       item.DedupKey,
			Category:       item.Category,
			Kind:           item.Kind,
			FaultDomain:    item.FaultDomain,
			SourceName:     item.SourceName,
			AlertEventType: item.AlertEventType,
			ItemCount:      item.ItemCount,
			ChannelKind:    model.NotificationChannelIM,
			Status:         model.NotificationStatusSkipped,
			Title:          item.Title,
			Summary:        item.Summary,
			Link:           item.Link,
			Error:          model.NotificationErrorIMTargetOffline,
			CreatedAt:      s.now(),
		})
	}
	s.mu.Lock()
	obSvc := s.outbox
	s.mu.Unlock()
	if obSvc == nil {
		return s.recordDelivery(ctx, model.NotificationDelivery{
			ID:             id,
			DedupKey:       item.DedupKey,
			Category:       item.Category,
			Kind:           item.Kind,
			FaultDomain:    item.FaultDomain,
			SourceName:     item.SourceName,
			AlertEventType: item.AlertEventType,
			ItemCount:      item.ItemCount,
			ChannelKind:    model.NotificationChannelIM,
			Status:         model.NotificationStatusFailed,
			Title:          item.Title,
			Summary:        item.Summary,
			Link:           item.Link,
			Error:          "outbox_unavailable",
			CreatedAt:      s.now(),
		})
	}

	draft := model.OutboxDraft{
		Name:       item.Title,
		Requested:  model.OutboxRequestedSend,
		AuthorKind: model.OutboxAuthorPrincipal,
		AuthorID:   model.NotificationOutboxAuthorID,
		Authorized: true,
		Subject:    auth.LocalAdmin,
		Targets: []model.OutboxTarget{
			{
				Position:  0,
				ChannelID: string(target.ChannelID),
				SessionID: target.SessionID,
			},
		},
		Candidates: []model.OutboxCandidateDraft{
			{
				Contents: []model.OutboxContentItem{
					{
						Type:    base.MessageTypeText,
						Content: formatIMText(item),
					},
				},
			},
		},
	}
	task, err := obSvc.CreateTask(ctx, draft)
	if err != nil {
		return s.recordDelivery(ctx, model.NotificationDelivery{
			ID:             id,
			DedupKey:       item.DedupKey,
			Category:       item.Category,
			Kind:           item.Kind,
			FaultDomain:    item.FaultDomain,
			SourceName:     item.SourceName,
			AlertEventType: item.AlertEventType,
			ItemCount:      item.ItemCount,
			ChannelKind:    model.NotificationChannelIM,
			Status:         model.NotificationStatusFailed,
			Title:          item.Title,
			Summary:        item.Summary,
			Link:           item.Link,
			Error:          model.SanitizeNotificationText(errors.Describe(err).Message, model.NotificationMaxErrorRunes),
			CreatedAt:      s.now(),
		})
	}

	row, recErr := s.recordDelivery(ctx, model.NotificationDelivery{
		ID:             id,
		DedupKey:       item.DedupKey,
		Category:       item.Category,
		Kind:           item.Kind,
		FaultDomain:    item.FaultDomain,
		SourceName:     item.SourceName,
		AlertEventType: item.AlertEventType,
		ItemCount:      item.ItemCount,
		ChannelKind:    model.NotificationChannelIM,
		Status:         model.NotificationStatusPending,
		OutboxID:       task.ID,
		Title:          item.Title,
		Summary:        item.Summary,
		Link:           item.Link,
		CreatedAt:      s.now(),
	})
	if recErr != nil {
		return row, recErr
	}

	if live, getErr := obSvc.GetTask(ctx, task.ID); getErr == nil && live != nil && model.IsTerminalOutboxStatus(live.Status) {
		status, errMsg := s.resolveOutboxTerminalDelivery(ctx, live.ID, live.Status)
		_, _ = s.store.UpdateNotificationDeliveryByOutboxID(ctx, live.ID, status, errMsg)
		row.Status = status
		row.Error = errMsg
	}
	return row, nil
}

func (s *Service) pickOnlineIMTarget(cfg model.NotificationConfig) *model.NotificationIMTarget {
	s.mu.Lock()
	channels := s.channels
	s.mu.Unlock()
	if channels == nil {
		return nil
	}
	if cfg.IM.Primary != nil && channels.IsOnline(cfg.IM.Primary.ChannelID) {
		t := *cfg.IM.Primary
		return &t
	}
	if cfg.IM.Fallback != nil && channels.IsOnline(cfg.IM.Fallback.ChannelID) {
		t := *cfg.IM.Fallback
		return &t
	}
	return nil
}

func formatIMText(item dispatchItem) string {
	if item.Summary == "" {
		return fmt.Sprintf("[morning] %s", item.Title)
	}
	return fmt.Sprintf("[morning] %s\n%s", item.Title, item.Summary)
}

func (s *Service) syncIMDeliveryFromOutbox(ctx context.Context, outboxID, outboxStatus string) {
	if s.store == nil || outboxID == "" || !model.IsTerminalOutboxStatus(outboxStatus) {
		return
	}
	status, errMsg := s.resolveOutboxTerminalDelivery(ctx, outboxID, outboxStatus)
	_, _ = s.store.UpdateNotificationDeliveryByOutboxID(ctx, outboxID, status, errMsg)
}

func (s *Service) resolveOutboxTerminalDelivery(ctx context.Context, outboxID, outboxStatus string) (status string, errMsg string) {
	switch outboxStatus {
	case model.OutboxStatusDone:
		return model.NotificationStatusSent, ""
	case model.OutboxStatusCanceled:
		return model.NotificationStatusSkipped, "outbox_canceled"
	default:
		if s.store != nil {
			if targets, err := s.store.OutboxTargetsByStatus(ctx, outboxID, model.OutboxTargetStatusFailed); err == nil {
				for _, tgt := range targets {
					if msg := strings.TrimSpace(tgt.Error); msg != "" {
						return model.NotificationStatusFailed, model.SanitizeNotificationText(msg, model.NotificationMaxErrorRunes)
					}
					if code := strings.TrimSpace(tgt.ErrorCode); code != "" {
						return model.NotificationStatusFailed, model.SanitizeNotificationText(code, model.NotificationMaxErrorRunes)
					}
				}
			}
		}
		return model.NotificationStatusFailed, "outbox_failed"
	}
}

func (s *Service) recordDelivery(ctx context.Context, row model.NotificationDelivery) (model.NotificationDelivery, error) {
	if s.store == nil {
		return row, nil
	}
	return s.store.CreateNotificationDelivery(ctx, row)
}

func (s *Service) publishHealth(ctx context.Context) {
	if s.events == nil || s.store == nil {
		return
	}
	snap, err := s.Alerts(ctx)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Failed to build notification alerts snapshot")
		return
	}
	_ = s.publishEvent(ctx, event.SystemNotificationHealth, snap)
}

func (s *Service) publishEvent(ctx context.Context, eventType string, payload any) error {
	if s.events == nil {
		return nil
	}
	raw, err := json.Marshal(payload, base.LocalTimes)
	if err != nil {
		return err
	}
	_, err = s.events.Publish(ctx, event.Event{
		Type: eventType,
		Time: s.now(),
		Data: jsontext.Value(raw),
	})
	return err
}

func (s *Service) allowCustomRateLocked(caller string, now time.Time) bool {
	cutoff := now.Add(-customRateLimitWindow)
	times := s.customRate[caller]
	kept := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= customRateLimitMax {
		s.customRate[caller] = kept
		return false
	}
	s.customRate[caller] = append(kept, now)
	return true
}

func (s *Service) isCustomDedupedLocked(key string, now time.Time) bool {
	if len(s.customDedup) > 256 {
		for k, exp := range s.customDedup {
			if !now.Before(exp) {
				delete(s.customDedup, k)
			}
		}
	}
	exp, ok := s.customDedup[key]
	return ok && now.Before(exp)
}
