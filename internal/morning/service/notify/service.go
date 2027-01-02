// Package notify implements the orthogonal producer-consumer notification architecture
// with fault-domain alert convergence, cascade suppression, ACK/Clear lifecycle,
// and independent Desktop and IM notification consumers.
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
	defaultBurstWindow      = 15 * time.Second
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
	BurstWindow      time.Duration
	IMExpireDuration time.Duration
	DesktopSupported bool
	DisableTimers    bool
}

type attentionPendingItem struct {
	key     string
	kind    string
	id      string
	summary string
}

type outboxFailureBatch struct {
	channelID   string
	channelName string
	outboxIDs   map[string]time.Time
}

// Service owns notification consumer configuration, fault-domain operational alerts,
// 15s burst coalescing, 6h/24h backoff, attention short-window coalescing,
// custom send throttling, and built-in Desktop and IM delivery.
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
	burstWindow      time.Duration
	imExpireDuration time.Duration
	desktopSupported bool
	disableTimers    bool

	mu              sync.Mutex
	outboxFlushMu   sync.Mutex
	rulesMu         sync.Mutex
	watermarkMu     sync.Mutex
	started         bool
	closed          bool
	ctx             context.Context
	cancel          context.CancelFunc
	sub             *event.Subscription
	wg              sync.WaitGroup
	outboxTimer     *time.Timer
	outboxBatches   map[string]*outboxFailureBatch
	outboxClearedAt map[string]time.Time
	burstTimer      *time.Timer
	alertBurstKeys  []string
	alertBurstSet   map[string]bool
	attTimer        *time.Timer
	attBatch        map[string]attentionPendingItem
	customDedup     map[string]time.Time
	customRate      map[string][]time.Time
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
	burstWindow := opts.BurstWindow
	if burstWindow <= 0 && !opts.DisableTimers {
		burstWindow = defaultBurstWindow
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
		burstWindow:      burstWindow,
		imExpireDuration: imExpire,
		desktopSupported: opts.DesktopSupported,
		disableTimers:    opts.DisableTimers,
		outboxBatches:    map[string]*outboxFailureBatch{},
		outboxClearedAt:  map[string]time.Time{},
		alertBurstSet:    map[string]bool{},
		attBatch:         map[string]attentionPendingItem{},
		customDedup:      map[string]time.Time{},
		customRate:       map[string][]time.Time{},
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
	if s.burstTimer != nil {
		s.burstTimer.Stop()
		s.burstTimer = nil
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

// Config loads the persisted notification consumer configuration, falling back to safe defaults when unset.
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

// AlertConfig loads persisted built-in operational alert conditions from settings["notifications.alert_config"].
// Missing fields inherit defaults; missing keys, corrupt JSON, or out-of-range values return full defaults
// (logging a warning for corrupt or out-of-range values); database read errors are returned to callers.
func (s *Service) AlertConfig(ctx context.Context) (model.NotificationAlertConfig, error) {
	cfg := model.DefaultNotificationAlertConfig()
	if s.store == nil {
		return cfg, nil
	}
	raw, err := s.store.SettingValue(ctx, model.SettingNotificationsAlertConfig)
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
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Corrupt notifications.alert_config JSON; falling back to defaults")
		return model.DefaultNotificationAlertConfig(), nil
	}
	if err := cfg.Validate(); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Out-of-range notifications.alert_config; falling back to defaults")
		return model.DefaultNotificationAlertConfig(), nil
	}
	return cfg, nil
}

func (s *Service) effectiveAlertConfig(ctx context.Context) model.NotificationAlertConfig {
	cfg, err := s.AlertConfig(ctx)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Failed to read notifications.alert_config; falling back to defaults")
		return model.DefaultNotificationAlertConfig()
	}
	return cfg
}

// UpdateAlertConfig validates and saves built-in alert conditions, immediately re-evaluates enabled automation
// failure alerts against the new threshold, enqueues enabled unnotified unacknowledged alerts into the burst queue,
// and publishes a fresh system.notification_health snapshot.
func (s *Service) UpdateAlertConfig(ctx context.Context, cfg model.NotificationAlertConfig) (model.NotificationAlertConfig, error) {
	if err := cfg.Validate(); err != nil {
		return model.NotificationAlertConfig{}, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return model.NotificationAlertConfig{}, err
	}

	s.rulesMu.Lock()
	if err := s.store.SetSetting(ctx, model.SettingNotificationsAlertConfig, string(raw), "Built-in operational alert conditions"); err != nil {
		s.rulesMu.Unlock()
		return model.NotificationAlertConfig{}, err
	}

	postCtx := context.WithoutCancel(ctx)
	s.reconcileAutomationFailuresForConfigLocked(postCtx, cfg.AutomationFailures.Threshold)

	var enqueueKeys []string
	if states, listErr := s.store.ListNotificationStates(postCtx); listErr != nil {
		xlog.WithError(zerolog.Ctx(postCtx).Warn(), listErr).Msg("Failed to list notification states after alert config update")
	} else {
		for _, st := range states {
			if cfg.KindEnabled(st.Kind) && st.AcknowledgedAt == nil && st.LastNotifiedAt == nil {
				enqueueKeys = append(enqueueKeys, st.DedupKey)
			}
		}
	}
	s.rulesMu.Unlock()

	if len(enqueueKeys) > 0 {
		s.enqueueAlertBurstBatch(postCtx, enqueueKeys)
	}
	s.publishHealth(postCtx)
	return cfg, nil
}

// ConfigView returns the consumer configuration together with desktop capability and resolved IM target metadata.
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
	if cfg.IM.Primary != nil {
		view.IMPrimaryInfo = s.resolveIMTargetInfo(ctx, *cfg.IM.Primary)
	}
	if cfg.IM.Fallback != nil {
		view.IMFallbackInfo = s.resolveIMTargetInfo(ctx, *cfg.IM.Fallback)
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
	if cfg.IM.Enabled {
		if cfg.IM.Primary != nil {
			if err := s.validateIMTarget(ctx, *cfg.IM.Primary, "Primary"); err != nil {
				return model.NotificationConfigView{}, err
			}
		}
		if cfg.IM.Fallback != nil {
			if err := s.validateIMTarget(ctx, *cfg.IM.Fallback, "Fallback"); err != nil {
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

// Alerts returns the current snapshot of enabled active operational alerts enriched with channel types.
func (s *Service) Alerts(ctx context.Context) (model.NotificationAlertsSnapshot, error) {
	rows, err := s.store.ListNotificationStates(ctx)
	if err != nil {
		return model.NotificationAlertsSnapshot{}, err
	}
	alertCfg := s.effectiveAlertConfig(ctx)
	items := make([]model.NotificationAlert, 0, len(rows))
	channelTypes := map[string]string{}
	unacked := 0
	for _, st := range rows {
		if !alertCfg.KindEnabled(st.Kind) {
			continue
		}
		if st.AcknowledgedAt == nil {
			unacked++
		}
		alert := model.NotificationAlertFromState(st, s.resolveChannelType(ctx, st.FaultDomain, channelTypes))
		items = append(items, alert)
	}
	return model.NotificationAlertsSnapshot{
		ActiveCount:         len(items),
		UnacknowledgedCount: unacked,
		Items:               items,
	}, nil
}

// Ack sets or clears acknowledged_at on an active operational alert.
// When acknowledging, disabled alert kinds and alerts with newer failures than seenOccurredAt are left untouched.
func (s *Service) Ack(ctx context.Context, dedupKey string, acknowledged bool, seenOccurredAt *time.Time) (model.NotificationAlert, error) {
	key := strings.TrimSpace(dedupKey)
	if key == "" {
		return model.NotificationAlert{}, errors.ErrInvalidArgument.New("dedupKey is required.")
	}
	now := s.now()
	var (
		updated  model.NotificationState
		modified bool
		err      error
	)
	if acknowledged {
		ackAt := now
		s.rulesMu.Lock()
		alertCfg := s.effectiveAlertConfig(ctx)
		updated, modified, err = s.store.UpdateNotificationStateAck(ctx, key, &ackAt, now, seenOccurredAt, alertCfg.DisabledKinds()...)
		s.rulesMu.Unlock()
	} else {
		updated, modified, err = s.store.UpdateNotificationStateAck(ctx, key, nil, now, nil)
	}
	if err != nil {
		return model.NotificationAlert{}, err
	}
	if modified {
		s.publishHealth(ctx)
	}
	return model.NotificationAlertFromState(updated, s.resolveChannelType(ctx, updated.FaultDomain, nil)), nil
}

// AckAll marks every currently unacknowledged enabled operational alert as acknowledged.
func (s *Service) AckAll(ctx context.Context) (int64, error) {
	now := s.now()
	s.rulesMu.Lock()
	alertCfg := s.effectiveAlertConfig(ctx)
	count, err := s.store.AckAllNotificationStates(ctx, now, alertCfg.DisabledKinds()...)
	s.rulesMu.Unlock()
	if err != nil {
		return 0, err
	}
	if count > 0 {
		s.publishHealth(ctx)
	}
	return count, nil
}

// Clear removes a clearable operational alert and records anti-retrigger watermarks or drop acknowledgements.
// Ongoing channel_offline alerts cannot be falsely cleared and return ErrInvalidArgument.
func (s *Service) Clear(ctx context.Context, dedupKey string) (bool, error) {
	key := strings.TrimSpace(dedupKey)
	if key == "" {
		return false, errors.ErrInvalidArgument.New("dedupKey is required.")
	}
	if strings.HasPrefix(key, "ops:outbox_failed:") {
		s.outboxFlushMu.Lock()
		defer s.outboxFlushMu.Unlock()
	} else if strings.HasPrefix(key, "ops:automation_failures:") {
		s.rulesMu.Lock()
		defer s.rulesMu.Unlock()
	}
	st, err := s.store.NotificationState(ctx, key)
	if err != nil {
		return false, err
	}
	if st.Kind == model.NotificationKindChannelOffline {
		return false, errors.ErrInvalidArgument.New("Ongoing channel offline alerts cannot be cleared.")
	}
	now := s.now()
	switch st.Kind {
	case model.NotificationKindAutomationFailures:
		if err := s.setClearWatermark(ctx, st.SourceID, now); err != nil {
			return false, err
		}
	case model.NotificationKindWebhookDrop:
		if st.SourceID != "" {
			if _, err := s.store.AckWebhookDrops(ctx, base.WebhookID(st.SourceID), now); err != nil {
				return false, err
			}
		}
	case model.NotificationKindOutboxFailed:
		s.pruneOutboxBatchOnClear(key, now)
	}
	s.removeFromAlertBurst(key)
	_, deleted, err := s.store.DeleteNotificationState(ctx, key)
	if err != nil {
		return false, err
	}
	if deleted {
		s.publishHealth(ctx)
	}
	return deleted, nil
}

func (s *Service) pruneOutboxBatchOnClear(dedupKey string, clearedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.outboxClearedAt[dedupKey]; !ok || clearedAt.After(prev) {
		s.outboxClearedAt[dedupKey] = clearedAt
	}
	batch := s.outboxBatches[dedupKey]
	if batch == nil {
		return
	}
	for id, arrivedAt := range batch.outboxIDs {
		if !arrivedAt.After(clearedAt) {
			delete(batch.outboxIDs, id)
		}
	}
	if len(batch.outboxIDs) == 0 {
		delete(s.outboxBatches, dedupKey)
	}
}

func (s *Service) removeFromAlertBurst(dedupKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.alertBurstSet[dedupKey] {
		return
	}
	delete(s.alertBurstSet, dedupKey)
	filtered := s.alertBurstKeys[:0]
	for _, k := range s.alertBurstKeys {
		if k != dedupKey {
			filtered = append(filtered, k)
		}
	}
	s.alertBurstKeys = filtered
}

func (s *Service) loadClearWatermarks(ctx context.Context) map[string]time.Time {
	out := map[string]time.Time{}
	if s.store == nil {
		return out
	}
	raw, err := s.store.SettingValue(ctx, model.SettingNotificationsClearWatermarks)
	if err != nil || strings.TrimSpace(raw) == "" {
		return out
	}
	var stored map[string]string
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return out
	}
	for k, v := range stored {
		if ts, parseErr := time.Parse(time.RFC3339Nano, v); parseErr == nil {
			out[k] = ts.UTC()
		}
	}
	return out
}

func (s *Service) automationClearWatermark(ctx context.Context, automationID string) *time.Time {
	s.watermarkMu.Lock()
	defer s.watermarkMu.Unlock()
	marks := s.loadClearWatermarks(ctx)
	if ts, ok := marks[automationID]; ok {
		return &ts
	}
	return nil
}

func (s *Service) setClearWatermark(ctx context.Context, automationID string, ts time.Time) error {
	if automationID == "" || s.store == nil {
		return nil
	}
	s.watermarkMu.Lock()
	defer s.watermarkMu.Unlock()
	utc := ts.UTC()
	return s.store.UpdateNotificationClearWatermark(ctx, automationID, &utc)
}

func (s *Service) deleteClearWatermark(ctx context.Context, automationID string) {
	if automationID == "" || s.store == nil {
		return
	}
	s.watermarkMu.Lock()
	defer s.watermarkMu.Unlock()
	_ = s.store.UpdateNotificationClearWatermark(ctx, automationID, nil)
}

// Deliveries returns paginated recent built-in consumer delivery receipts (newest first).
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
	channelTypes := map[string]string{}
	for i := range items {
		items[i].ChannelType = s.resolveChannelType(ctx, items[i].FaultDomain, channelTypes)
	}
	return model.NotificationDeliveriesPage{
		Items:   items,
		HasMore: hasMore,
	}, nil
}

func (s *Service) resolveChannelType(ctx context.Context, faultDomain string, cache map[string]string) string {
	chID, ok := strings.CutPrefix(faultDomain, "channel:")
	if !ok || chID == "" {
		return ""
	}
	if cache != nil {
		if ct, cached := cache[chID]; cached {
			return ct
		}
	}
	var ct string
	if s.store != nil {
		if ch, err := s.store.Channel(ctx, chID); err == nil {
			ct = ch.ChannelType
		}
	}
	if cache != nil {
		cache[chID] = ct
	}
	return ct
}

// Test sends a single test notification through desktop or im strictly using saved configuration.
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
		if !cfg.Desktop.Enabled {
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
		if !cfg.IM.Enabled || cfg.IM.Primary == nil {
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
		DedupKey:   fullDedup,
		Category:   model.NotificationCategoryCustom,
		Kind:       model.NotificationKindCustom,
		SourceName: caller,
		Severity:   severity,
		Title:      title,
		Summary:    summary,
		Link:       link,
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
