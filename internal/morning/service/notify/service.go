// Package notify implements the unified cross-cutting notification engine with strict three-source isolation
// (Ops health, Attention approvals/questions, and Custom plugin/automation alerts).
package notify

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	defaultSweepInterval    = 15 * time.Minute
	defaultOutboxWindow     = 30 * time.Second
	defaultAttentionWindow  = 30 * time.Second
	defaultIMExpireDuration = 30 * time.Minute
	customDedupTTL          = 5 * time.Minute
	customRateLimitWindow   = time.Minute
	customRateLimitMax      = 10
)

// Events provides global event subscription and domain event publishing.
type Events interface {
	SubscribeAll(string) (*event.Subscription, error)
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// Channels provides online checks and session metadata lookup for IM notification targets.
type Channels interface {
	IsOnline(base.ChannelID) bool
	GetSession(ctx context.Context, id base.ChannelID, key string) (model.Session, error)
}

// Outbox provides outbound task creation, status inspection, and cancellation for IM reminders.
type Outbox interface {
	CreateTask(context.Context, model.OutboxDraft) (*model.Outbox, error)
	GetTask(context.Context, string) (*model.Outbox, error)
	CancelTask(context.Context, string) (int64, *model.Outbox, error)
}

// DeferredReader inspects currently active Chat approvals and questions for Attention window verification.
type DeferredReader interface {
	ActiveDeferredCards(context.Context) ([]model.ActiveDeferredCard, error)
}

// Options configures optional timing and capability hooks (primarily for deterministic testing).
type Options struct {
	Clock            func() time.Time
	SweepInterval    time.Duration
	OutboxWindow     time.Duration
	AttentionWindow  time.Duration
	IMExpireDuration time.Duration
	DesktopSupported bool
	DisableTimers    bool
}

type attentionPendingItem struct {
	key     string
	kind    string // "outbox" | "pending_action" | "chat_approval" | "chat_question"
	id      string
	summary string
}

type outboxFailureBatch struct {
	outboxIDs     map[string]struct{}
	failedTargets int
	lastChannel   string
}

// Service owns notification configuration, active operational fault state, anti-spam backoff,
// attention short-window coalescing, custom send throttling, and multi-channel dispatch.
type Service struct {
	store            *db.Store
	events           Events
	channels         Channels
	outbox           Outbox
	deferred         DeferredReader
	clock            func() time.Time
	sweepInterval    time.Duration
	outboxWindow     time.Duration
	attentionWindow  time.Duration
	imExpireDuration time.Duration
	desktopSupported bool
	disableTimers    bool

	mu               sync.Mutex
	started          bool
	closed           bool
	ctx              context.Context
	cancel           context.CancelFunc
	sub              *event.Subscription
	wg               sync.WaitGroup
	outboxTimer      *time.Timer
	outboxBatch      outboxFailureBatch
	outboxKnownCnt   int
	attTimer         *time.Timer
	attBatch         map[string]attentionPendingItem
	customDedup      map[string]time.Time
	customRate       map[string][]time.Time
	backoffAttempted map[string]time.Time
}

// New constructs a notification engine without subscribing or starting background workers.
func New(store *db.Store, events Events, opts Options) *Service {
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	sweepInterval := opts.SweepInterval
	if sweepInterval <= 0 {
		sweepInterval = defaultSweepInterval
	}
	outboxWindow := opts.OutboxWindow
	if outboxWindow <= 0 {
		outboxWindow = defaultOutboxWindow
	}
	attentionWindow := opts.AttentionWindow
	if attentionWindow <= 0 {
		attentionWindow = defaultAttentionWindow
	}
	imExpire := opts.IMExpireDuration
	if imExpire <= 0 {
		imExpire = defaultIMExpireDuration
	}
	return &Service{
		store:            store,
		events:           events,
		clock:            clock,
		sweepInterval:    sweepInterval,
		outboxWindow:     outboxWindow,
		attentionWindow:  attentionWindow,
		imExpireDuration: imExpire,
		desktopSupported: opts.DesktopSupported,
		disableTimers:    opts.DisableTimers,
		outboxBatch:      outboxFailureBatch{outboxIDs: map[string]struct{}{}},
		attBatch:         map[string]attentionPendingItem{},
		customDedup:      map[string]time.Time{},
		customRate:       map[string][]time.Time{},
		backoffAttempted: map[string]time.Time{},
	}
}

// SetChannels injects channel status and session lookup support before Start.
func (s *Service) SetChannels(channels Channels) {
	s.mu.Lock()
	s.channels = channels
	s.mu.Unlock()
}

// SetOutbox injects outbound delivery support before Start.
func (s *Service) SetOutbox(outbox Outbox) {
	s.mu.Lock()
	s.outbox = outbox
	s.mu.Unlock()
}

// SetDeferredReader injects Chat pending approval/question lookup before Start.
func (s *Service) SetDeferredReader(reader DeferredReader) {
	s.mu.Lock()
	s.deferred = reader
	s.mu.Unlock()
}

// SetDesktopSupported records whether this process is running inside the desktop shell.
func (s *Service) SetDesktopSupported(supported bool) {
	s.mu.Lock()
	s.desktopSupported = supported
	s.mu.Unlock()
}

// Subscribe registers the Hub SubscribeAll subscription eagerly (must be called before Channels start).
func (s *Service) Subscribe() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sub != nil || s.events == nil {
		return nil
	}
	sub, err := s.events.SubscribeAll("notify")
	if err != nil {
		return err
	}
	s.sub = sub
	return nil
}

// Start launches the event consumer loop, runs startup reconciliation, and starts the periodic sweep ticker.
func (s *Service) Start(ctx context.Context) error {
	if err := s.Subscribe(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.ErrUnavailable.New("Notification service is closed.")
	}
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.started = true
	sub := s.sub
	runCtx := s.ctx
	s.mu.Unlock()

	if err := s.Sweep(runCtx); err != nil && runCtx.Err() == nil {
		xlog.WithError(zerolog.Ctx(runCtx).Warn(), err).Msg("Notification startup reconciliation failed")
	}

	if sub != nil {
		s.wg.Go(func() {
			s.consumeLoop(runCtx, sub)
		})
	}

	if !s.disableTimers {
		s.wg.Go(func() {
			ticker := time.NewTicker(s.sweepInterval)
			defer ticker.Stop()
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					if err := s.Sweep(runCtx); err != nil && runCtx.Err() == nil {
						xlog.WithError(zerolog.Ctx(runCtx).Warn(), err).Msg("Notification periodic sweep failed")
					}
				}
			}
		})
	}
	return nil
}

// Close stops background workers, cancels pending window timers, and unsubscribes from events.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cancel := s.cancel
	sub := s.sub
	s.sub = nil
	if s.outboxTimer != nil {
		s.outboxTimer.Stop()
		s.outboxTimer = nil
	}
	if s.attTimer != nil {
		s.attTimer.Stop()
		s.attTimer = nil
	}
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if sub != nil {
		sub.Stop()
	}
	s.wg.Wait()
	return nil
}

func (s *Service) now() time.Time {
	return s.clock().UTC()
}

// Config loads the persisted notification configuration, falling back to safe defaults when unset.
func (s *Service) Config(ctx context.Context) (model.NotificationConfig, error) {
	cfg := model.DefaultNotificationConfig()
	if s.store == nil {
		return cfg, nil
	}
	raw, err := s.store.SettingValue(ctx, model.SettingNotificationsConfig)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return cfg, nil
		}
		return cfg, err
	}
	if strings.TrimSpace(raw) == "" {
		return cfg, nil
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return model.DefaultNotificationConfig(), nil
	}
	return cfg, nil
}

// ConfigView returns the notification configuration together with desktop capability and resolved IM target metadata.
func (s *Service) ConfigView(ctx context.Context) (model.NotificationConfigView, error) {
	cfg, err := s.Config(ctx)
	if err != nil {
		return model.NotificationConfigView{}, err
	}
	s.mu.Lock()
	desktopSupported := s.desktopSupported
	s.mu.Unlock()
	view := model.NotificationConfigView{
		Config:           cfg,
		DesktopSupported: desktopSupported,
	}
	if cfg.IMPrimary != nil {
		view.IMPrimaryInfo = s.resolveIMTargetInfo(ctx, *cfg.IMPrimary)
	}
	if cfg.IMFallback != nil {
		view.IMFallbackInfo = s.resolveIMTargetInfo(ctx, *cfg.IMFallback)
	}
	return view, nil
}

func (s *Service) resolveIMTargetInfo(ctx context.Context, target model.NotificationIMTarget) *model.NotificationIMTargetInfo {
	info := &model.NotificationIMTargetInfo{
		ChannelID:   target.ChannelID,
		ChannelName: string(target.ChannelID),
		SessionID:   target.SessionID,
		SessionName: target.SessionID,
	}
	if s.store != nil {
		if ch, err := s.store.Channel(ctx, string(target.ChannelID)); err == nil {
			info.ChannelName = cmp.Or(strings.TrimSpace(ch.DisplayName), strings.TrimSpace(ch.Alias), strings.TrimSpace(ch.Name), string(ch.ID))
			info.ChannelType = ch.ChannelType
		}
		if names, err := s.store.ResolveSessionNames(ctx, []model.SessionRef{{ChannelID: target.ChannelID, SessionID: target.SessionID}}); err == nil {
			if name := strings.TrimSpace(names[string(target.ChannelID)+":"+target.SessionID]); name != "" {
				info.SessionName = name
			}
		}
	}
	s.mu.Lock()
	channels := s.channels
	s.mu.Unlock()
	if channels != nil {
		info.Online = channels.IsOnline(target.ChannelID)
		if info.Online {
			if sess, err := channels.GetSession(ctx, target.ChannelID, target.SessionID); err == nil {
				if name := strings.TrimSpace(sess.Name); name != "" {
					info.SessionName = name
				}
				if sess.GroupID != "" {
					info.SessionType = "group"
				} else if sess.ContactID != "" {
					info.SessionType = "direct"
				}
			}
		}
	}
	return info
}

// UpdateConfig validates and persists NotificationConfig to settings["notifications.config"].
func (s *Service) UpdateConfig(ctx context.Context, cfg model.NotificationConfig) (model.NotificationConfigView, error) {
	if err := cfg.Validate(); err != nil {
		return model.NotificationConfigView{}, err
	}
	if cfg.IMEnabled {
		if cfg.IMPrimary != nil {
			if err := s.validateIMTarget(ctx, *cfg.IMPrimary, "Primary"); err != nil {
				return model.NotificationConfigView{}, err
			}
		}
		if cfg.IMFallback != nil {
			if err := s.validateIMTarget(ctx, *cfg.IMFallback, "Fallback"); err != nil {
				return model.NotificationConfigView{}, err
			}
		}
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return model.NotificationConfigView{}, err
	}
	if err := s.store.SetSetting(ctx, model.SettingNotificationsConfig, string(raw), "Unified notification configuration"); err != nil {
		return model.NotificationConfigView{}, err
	}
	return s.ConfigView(ctx)
}

func (s *Service) validateIMTarget(ctx context.Context, target model.NotificationIMTarget, role string) error {
	if s.store != nil {
		if _, err := s.store.Channel(ctx, string(target.ChannelID)); err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				return errors.ErrInvalidArgument.Newf("%s IM channel was not found.", role)
			}
			return err
		}
	}
	s.mu.Lock()
	channels := s.channels
	s.mu.Unlock()
	if channels != nil && channels.IsOnline(target.ChannelID) {
		if _, err := channels.GetSession(ctx, target.ChannelID, target.SessionID); err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				return errors.ErrInvalidArgument.Newf("%s IM session was not found on the online channel.", role)
			}
		}
	}
	return nil
}

// Health returns the current snapshot of active operational faults.
func (s *Service) Health(ctx context.Context) (model.NotificationHealthSnapshot, error) {
	items, err := s.store.ListNotificationStates(ctx)
	if err != nil {
		return model.NotificationHealthSnapshot{}, err
	}
	return model.NotificationHealthSnapshot{
		ActiveCount: len(items),
		Items:       items,
	}, nil
}

// Mute sets or clears muted_until on an active operational fault state.
// durationHours == 0 clears the mute; durationHours < 0 defaults to 24 hours.
func (s *Service) Mute(ctx context.Context, dedupKey string, durationHours int) (model.NotificationState, error) {
	key := strings.TrimSpace(dedupKey)
	if key == "" {
		return model.NotificationState{}, errors.ErrInvalidArgument.New("dedupKey is required.")
	}
	if durationHours < 0 {
		durationHours = model.NotificationDefaultMuteHours
	}
	if durationHours > model.NotificationMaxMuteHours {
		return model.NotificationState{}, errors.ErrInvalidArgument.Newf("durationHours cannot exceed %d.", model.NotificationMaxMuteHours)
	}
	now := s.now()
	var mutedUntil *time.Time
	if durationHours > 0 {
		t := now.Add(time.Duration(durationHours) * time.Hour)
		mutedUntil = &t
	}
	updated, err := s.store.UpdateNotificationStateMute(ctx, key, mutedUntil, now)
	if err != nil {
		return model.NotificationState{}, err
	}
	s.publishHealth(ctx)
	return updated, nil
}

// Dismiss manually deletes an active operational fault state.
func (s *Service) Dismiss(ctx context.Context, dedupKey string) (bool, error) {
	key := strings.TrimSpace(dedupKey)
	if key == "" {
		return false, errors.ErrInvalidArgument.New("dedupKey is required.")
	}
	_, deleted, err := s.store.DeleteNotificationState(ctx, key)
	if err != nil {
		return false, err
	}
	if deleted {
		s.mu.Lock()
		delete(s.backoffAttempted, key)
		if key == outboxFailedDedupKey {
			s.outboxKnownCnt = 0
		}
		s.mu.Unlock()
		s.publishHealth(ctx)
	}
	return deleted, nil
}

// Deliveries returns paginated recent delivery receipts (newest first).
func (s *Service) Deliveries(ctx context.Context, beforeID base.NotificationDeliveryID, limit int) (model.NotificationDeliveriesPage, error) {
	if beforeID != "" {
		if err := beforeID.Validate(); err != nil {
			return model.NotificationDeliveriesPage{}, err
		}
	}
	items, hasMore, err := s.store.ListNotificationDeliveries(ctx, beforeID, limit)
	if err != nil {
		return model.NotificationDeliveriesPage{}, err
	}
	return model.NotificationDeliveriesPage{
		Items:   items,
		HasMore: hasMore,
	}, nil
}

// Test sends a single test notification through the specified channel strictly using saved configuration.
func (s *Service) Test(ctx context.Context, channel string) (model.NotificationTestResult, error) {
	cfg, err := s.Config(ctx)
	if err != nil {
		return model.NotificationTestResult{}, err
	}
	title := "Test notification"
	summary := "This is a test notification from morning to verify your delivery settings."
	link := "/admin/notifications"
	dedupKey := "test:" + channel

	switch channel {
	case model.NotificationChannelDesktop:
		if !cfg.DesktopEnabled {
			return model.NotificationTestResult{}, errors.ErrConflict.New("Desktop notifications are disabled.")
		}
		row, err := s.deliverDesktop(ctx, cfg, dispatchItem{
			DedupKey: dedupKey,
			Category: model.NotificationCategoryTest,
			Kind:     model.NotificationKindTest,
			Title:    title,
			Summary:  summary,
			Link:     link,
		})
		if err != nil {
			return model.NotificationTestResult{}, err
		}
		return model.NotificationTestResult{
			Channel:    channel,
			Status:     row.Status,
			DeliveryID: row.ID,
			Error:      row.Error,
		}, nil

	case model.NotificationChannelIM:
		if !cfg.IMEnabled || cfg.IMPrimary == nil {
			return model.NotificationTestResult{}, errors.ErrConflict.New("IM notifications are disabled or primary chat is not configured.")
		}
		row, err := s.deliverIM(ctx, cfg, dispatchItem{
			DedupKey: dedupKey,
			Category: model.NotificationCategoryTest,
			Kind:     model.NotificationKindTest,
			Title:    title,
			Summary:  summary,
			Link:     link,
		})
		if err != nil {
			return model.NotificationTestResult{}, err
		}
		return model.NotificationTestResult{
			Channel:    channel,
			Status:     row.Status,
			DeliveryID: row.ID,
			OutboxID:   row.OutboxID,
			Error:      row.Error,
		}, nil

	case model.NotificationChannelWebhook:
		if !cfg.WebhookEnabled {
			return model.NotificationTestResult{}, errors.ErrConflict.New("Webhook notifications are disabled.")
		}
		row, err := s.deliverWebhook(ctx, dispatchItem{
			DedupKey: dedupKey,
			Category: model.NotificationCategoryTest,
			Kind:     model.NotificationKindTest,
			Title:    title,
			Summary:  summary,
			Link:     link,
		})
		if err != nil {
			return model.NotificationTestResult{}, err
		}
		return model.NotificationTestResult{
			Channel:    channel,
			Status:     row.Status,
			DeliveryID: row.ID,
			Error:      row.Error,
		}, nil

	default:
		return model.NotificationTestResult{}, errors.ErrInvalidArgument.Newf("Unsupported notification channel %q.", channel)
	}
}

// SendCustom handles controlled custom alerts from authorized plugins or admin automation scripts.
func (s *Service) SendCustom(ctx context.Context, callerID string, in model.NotificationSendInput) (model.NotificationSendResult, error) {
	caller := sanitizeCallerID(callerID)
	if caller == "" {
		return model.NotificationSendResult{}, errors.ErrPermissionDenied.New("Notification caller identity is required.")
	}
	title := model.SanitizeNotificationText(in.Title, model.NotificationMaxTitleRunes)
	if title == "" {
		return model.NotificationSendResult{}, errors.ErrInvalidArgument.New("Notification title is required.")
	}
	summary := model.SanitizeNotificationText(in.Summary, model.NotificationMaxSummaryRunes)
	link, err := model.ValidateNotificationLink(in.Link)
	if err != nil {
		return model.NotificationSendResult{}, err
	}
	severity := strings.TrimSpace(in.Severity)
	switch severity {
	case "", "info", "warning", "error":
	default:
		return model.NotificationSendResult{}, errors.ErrInvalidArgument.Newf("Unsupported severity %q.", severity)
	}

	rawDedup := strings.TrimSpace(in.DedupKey)
	prefix := fmt.Sprintf("custom:%s:", caller)
	suffixBudget := model.NotificationMaxDedupKeyRunes - utf8.RuneCountInString(prefix)
	hasExplicitDedup := rawDedup != ""
	suffix := "default"
	if hasExplicitDedup {
		suffix = rawDedup
	}
	if suffixBudget > 0 {
		suffix = model.SanitizeNotificationText(suffix, suffixBudget)
	} else {
		suffix = ""
	}
	fullDedup := prefix + suffix

	now := s.now()
	s.mu.Lock()
	if !s.allowCustomRateLocked(caller, now) {
		s.mu.Unlock()
		return model.NotificationSendResult{}, errors.ErrResourceExhausted.New("Notification rate limit exceeded (max 10 per minute).")
	}
	if hasExplicitDedup && s.isCustomDedupedLocked(fullDedup, now) {
		s.mu.Unlock()
		return model.NotificationSendResult{
			Sent:     false,
			Deduped:  true,
			DedupKey: fullDedup,
		}, nil
	}
	if hasExplicitDedup {
		s.customDedup[fullDedup] = now.Add(customDedupTTL)
	}
	s.mu.Unlock()

	dispatched, err := s.dispatch(ctx, dispatchItem{
		DedupKey: fullDedup,
		Category: model.NotificationCategoryCustom,
		Kind:     model.NotificationKindCustom,
		Severity: severity,
		Title:    title,
		Summary:  summary,
		Link:     link,
	})
	if err != nil {
		return model.NotificationSendResult{}, err
	}
	return model.NotificationSendResult{
		Sent:       dispatched > 0,
		DedupKey:   fullDedup,
		Dispatched: dispatched,
	}, nil
}

func sanitizeCallerID(caller string) string {
	trimmed := strings.TrimSpace(caller)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
