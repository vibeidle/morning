// Package pipeline handles independent event forwarding with pre-compiled routing and per-target isolation.
package pipeline

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/jsontext"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Events provides global event subscription and post-delivery notification publishing for webhook consumers.
type Events interface {
	SubscribeAll(string) (*event.Subscription, error)
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// DropObserver receives lifecycle callbacks after webhook drop windows are recorded or acknowledged.
type DropObserver interface {
	OnWebhookDropRecorded(context.Context, base.WebhookID)
	OnWebhookDropAcked(context.Context, base.WebhookID)
}

var (
	// targetQueueMaxItems bounds queued deliveries per webhook target before dropping.
	// 1024 absorbs unpaced 3x200 (600) event bursts without drops on healthy targets while bounding slow targets.
	targetQueueMaxItems = 1024
	// targetQueueMaxBytes bounds queued payload bytes per webhook target (32 MiB) before dropping.
	targetQueueMaxBytes = 32 << 20
	// targetWorkerConcurrency bounds concurrent HTTP requests per webhook target.
	targetWorkerConcurrency = 4
)

type compiledWebhook struct {
	row      model.Webhook
	scope    model.WebhookScope
	patterns []string
	worker   *targetWorker
}

type routeTable struct {
	exact map[string][]*compiledWebhook
	globs []*compiledWebhook
}

// Service owns Webhook configuration, pre-compiled lock-free routing, per-target isolated worker pools,
// and direct delivery/drop persistence.
type Service struct {
	store          *db.Store
	client         *http.Client
	events         Events
	ctx            context.Context
	cancel         context.CancelFunc
	mu             sync.Mutex
	started        bool
	closed         bool
	sub            *event.Subscription
	workers        map[base.WebhookID]*targetWorker
	sems           map[base.WebhookID]chan struct{}
	activeRows     map[base.WebhookID]model.Webhook
	routesDirty    bool
	workersWG      sync.WaitGroup
	routes         atomic.Pointer[routeTable]
	readers        sync.WaitGroup
	labelSnapshot  atomic.Pointer[map[string]map[string]struct{}]
	labelLookupFn  model.SessionLabelLookup
	sessionTargets *model.SessionTargets
	dropObserver   atomic.Pointer[DropObserver]

	// loadEnabledOverride is a package-private test hook for injecting post-commit reload failures.
	loadEnabledOverride func(context.Context) ([]model.Webhook, error)
}

// SetDropObserver registers an optional observer notified after drop windows are persisted or acknowledged.
func (s *Service) SetDropObserver(obs DropObserver) {
	if s == nil {
		return
	}
	if obs == nil {
		s.dropObserver.Store(nil)
		return
	}
	s.dropObserver.Store(&obs)
}

func (s *Service) notifyDropRecorded(ctx context.Context, id base.WebhookID) {
	if s == nil {
		return
	}
	if ptr := s.dropObserver.Load(); ptr != nil && *ptr != nil {
		(*ptr).OnWebhookDropRecorded(ctx, id)
	}
}

func (s *Service) notifyDropAcked(ctx context.Context, id base.WebhookID) {
	if s == nil {
		return
	}
	if ptr := s.dropObserver.Load(); ptr != nil && *ptr != nil {
		(*ptr).OnWebhookDropAcked(ctx, id)
	}
}

// New injects domain dependencies; Start subscribes once before connections are accepted.
func New(store *db.Store, events Events) *Service {
	s := &Service{
		store:      store,
		events:     events,
		workers:    make(map[base.WebhookID]*targetWorker),
		sems:       make(map[base.WebhookID]chan struct{}),
		activeRows: make(map[base.WebhookID]model.Webhook),
		client: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	s.routes.Store(&routeTable{})
	return s
}

// SetLabelLookup injects the shared zero-window unified Labels lookup (owned by entity.Service).
func (s *Service) SetLabelLookup(fn model.SessionLabelLookup) {
	if s != nil {
		s.labelLookupFn = fn
	}
}

// SetSessionTargets injects the shared live-connection SessionTargets arbitrator.
func (s *Service) SetSessionTargets(st *model.SessionTargets) {
	if s != nil {
		s.sessionTargets = st
	}
}

// ReloadLabels refreshes the fallback in-memory identity label snapshot when no shared Labels lookup is injected.
func (s *Service) ReloadLabels(ctx context.Context) error {
	if s == nil || s.store == nil || s.labelLookupFn != nil {
		return nil
	}
	mappings, err := s.store.LoadAllLabelMappings(ctx)
	if err != nil {
		return err
	}
	s.labelSnapshot.Store(&mappings)
	return nil
}

// InvalidateLabels immediately refreshes the fallback in-memory identity label snapshot after a label mutation.
func (s *Service) InvalidateLabels() {
	if s == nil || s.store == nil || s.labelLookupFn != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.ReloadLabels(ctx); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Failed to refresh webhook identity label snapshot")
	}
}

func (s *Service) labelLookup() model.SessionLabelLookup {
	if s == nil {
		return model.MatchLabelSnapshot(nil)
	}
	if s.labelLookupFn != nil {
		return s.labelLookupFn
	}
	snap := s.labelSnapshot.Load()
	if snap == nil {
		return model.MatchLabelSnapshot(nil)
	}
	return model.MatchLabelSnapshot(*snap)
}

// Webhooks lists configurations without reading delivery bodies.
func (s *Service) Webhooks(ctx context.Context) ([]model.Webhook, error) {
	return s.store.Webhooks(ctx, false)
}

// Webhook reads the current configuration.
func (s *Service) Webhook(ctx context.Context, id base.WebhookID) (model.Webhook, error) {
	if err := id.Validate(); err != nil {
		return model.Webhook{}, err
	}
	return s.store.Webhook(ctx, id)
}

// WebhookSummaries computes compact 24h delivery and unacked drop summaries for the given webhooks.
func (s *Service) WebhookSummaries(ctx context.Context, ids []base.WebhookID) (map[base.WebhookID]model.WebhookSummary, error) {
	return s.store.WebhookSummaries(ctx, ids, time.Now().UTC().Add(-24*time.Hour))
}

// ResolveSessionNames resolves local display names for (channelID, sessionID) scope entries.
func (s *Service) ResolveSessionNames(ctx context.Context, refs []model.SessionRef) (map[string]string, error) {
	return s.store.ResolveSessionNames(ctx, refs)
}

// Drops lists retained drop windows for webhookID (even after deletion).
func (s *Service) Drops(ctx context.Context, id base.WebhookID) ([]model.WebhookDrop, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	return s.store.WebhookDrops(ctx, id, false)
}

// AckDrops acknowledges all unacked drop windows for webhookID with ended_at <= until (idempotent).
func (s *Service) AckDrops(ctx context.Context, id base.WebhookID, until time.Time) (int64, error) {
	if err := id.Validate(); err != nil {
		return 0, err
	}
	if until.IsZero() {
		return 0, errors.ErrInvalidArgument.New("until timestamp is required")
	}
	if _, err := s.store.Webhook(ctx, id); err != nil {
		return 0, err
	}
	acked, err := s.store.AckWebhookDrops(ctx, id, until)
	if err != nil {
		return 0, err
	}
	s.notifyDropAcked(ctx, id)
	return acked, nil
}

type atomicLockHeldKey struct{}

// WithAtomicApprovalLock acquires s.mu before an outer morning.db write transaction begins so atomic
// pending-action approval follows the global lock order (Service.mu -> morning.db WriteTx).
func (s *Service) WithAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || ctx.Value(atomicLockHeldKey{}) == s {
		return fn(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return fn(context.WithValue(ctx, atomicLockHeldKey{}, s))
}

func (s *Service) lockForMutation(ctx context.Context) func() {
	if ctx.Value(atomicLockHeldKey{}) == s {
		return func() {}
	}
	s.mu.Lock()
	return s.mu.Unlock
}

func (s *Service) validateSubscription(ctx context.Context, eventsList []string, scope *model.WebhookScope) error {
	if len(eventsList) == 0 {
		return errors.ErrInvalidArgument.New("Webhook requires at least one event pattern")
	}
	reachable := make(map[event.Domain]bool, 3)
	for i, pattern := range eventsList {
		if slices.Contains(eventsList[:i], pattern) {
			return errors.ErrInvalidArgument.Newf("Duplicate event pattern %q", pattern)
		}
		if err := event.ValidatePattern(pattern, event.PatternTargetWebhook); err != nil {
			return err
		}
		for _, d := range event.PatternDomains(pattern) {
			reachable[d] = true
		}
	}

	if scope.Channels != nil {
		if len(scope.Channels) == 0 {
			return errors.ErrInvalidArgument.New("scope.channels cannot be empty when specified; omit it to match all channels")
		}
		if !reachable[event.DomainChannel] {
			return errors.ErrInvalidArgument.New("scope.channels is not applicable to the subscribed events")
		}
		for i, r := range scope.Channels {
			if _, err := s.store.Channel(ctx, string(r.ChannelID)); err != nil {
				if errors.Is(err, errors.ErrNotFound) {
					return errors.ErrInvalidArgument.Newf("Referenced channel %q does not exist", r.ChannelID)
				}
				return err
			}
			if r.SessionIDs == nil {
				scope.Channels[i].SessionIDs = []string{}
			}
			for _, sid := range r.SessionIDs {
				if !base.ValidKey(sid) {
					return errors.ErrInvalidArgument.New("Invalid source session ID")
				}
			}
			if len(r.Labels) > 0 {
				normLabels, err := model.NormalizeIdentityLabels(r.Labels)
				if err != nil {
					return err
				}
				scope.Channels[i].Labels = normLabels
			}
		}
	}

	if scope.Automations != nil {
		if len(scope.Automations.BotIDs) == 0 && len(scope.Automations.AutomationIDs) == 0 {
			return errors.ErrInvalidArgument.New("scope.automations cannot be empty when specified; omit it to match all automations")
		}
		if !reachable[event.DomainAutomation] {
			return errors.ErrInvalidArgument.New("scope.automations is not applicable to the subscribed events")
		}
		seenBots := make(map[base.BotID]struct{}, len(scope.Automations.BotIDs))
		cleanBots := make([]base.BotID, 0, len(scope.Automations.BotIDs))
		for _, botID := range scope.Automations.BotIDs {
			if err := botID.Validate(); err != nil {
				return errors.ErrInvalidArgument.Newf("Invalid bot ID %q", botID)
			}
			if _, dup := seenBots[botID]; dup {
				continue
			}
			if _, err := s.store.Bot(ctx, botID); err != nil {
				if errors.Is(err, errors.ErrNotFound) {
					return errors.ErrInvalidArgument.Newf("Referenced bot %q does not exist", botID)
				}
				return err
			}
			seenBots[botID] = struct{}{}
			cleanBots = append(cleanBots, botID)
		}
		scope.Automations.BotIDs = cleanBots

		seenAutos := make(map[base.TaskID]struct{}, len(scope.Automations.AutomationIDs))
		cleanAutos := make([]base.TaskID, 0, len(scope.Automations.AutomationIDs))
		for _, autoID := range scope.Automations.AutomationIDs {
			if err := autoID.Validate(); err != nil {
				return errors.ErrInvalidArgument.Newf("Invalid automation ID %q", autoID)
			}
			if _, dup := seenAutos[autoID]; dup {
				continue
			}
			if _, err := s.store.Automation(ctx, autoID); err != nil {
				if errors.Is(err, errors.ErrNotFound) {
					return errors.ErrInvalidArgument.Newf("Referenced automation %q does not exist", autoID)
				}
				return err
			}
			seenAutos[autoID] = struct{}{}
			cleanAutos = append(cleanAutos, autoID)
		}
		scope.Automations.AutomationIDs = cleanAutos
	}
	return nil
}

func validateWebhookURL(raw string) error {
	target, err := url.Parse(raw)
	if err != nil || target.Hostname() == "" || (target.Scheme != "http" && target.Scheme != "https") || target.User != nil || target.Fragment != "" {
		return errors.ErrInvalidArgument.New("Webhook URL must be an absolute HTTP(S) URL without credentials or fragment")
	}
	return nil
}

func validateWebhookSecret(secret string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil || !strings.HasPrefix(secret, "whsec_") || len(key) < 24 || len(key) > 64 {
		return nil, errors.ErrInvalidArgument.New("Secret must be whsec_ plus Base64 of 24 to 64 random bytes")
	}
	return key, nil
}

// SaveWebhook creates configuration when id is empty, otherwise updating only supplied fields.
// Subscription validation (patterns, domain reachability, referenced IDs) runs on create or whenever events/scope change,
// allowing historical configurations whose references were later deleted to be disabled cleanly.
func (s *Service) SaveWebhook(ctx context.Context, id base.WebhookID, c model.WebhookChanges) (model.Webhook, error) {
	unlock := s.lockForMutation(ctx)
	defer unlock()
	var row model.Webhook
	if s.closed {
		return row, errors.ErrUnavailable
	}
	create := id == ""
	var scope model.WebhookScope
	if create {
		row.ID = base.NewWebhookID()
		row.Status = "enabled"
		row.Metadata, _ = sqltype.ParseJSON([]byte("{}"))
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return row, err
		}
		row.Secret = "whsec_" + base64.StdEncoding.EncodeToString(key)
	} else {
		var err error
		row, err = s.Webhook(ctx, id)
		if err != nil {
			return row, err
		}
		if !row.Scope.IsSQLNull() && len(row.Scope.Bytes()) > 0 {
			scope, err = row.Scope.Decode[model.WebhookScope]()
			if err != nil {
				return row, err
			}
		}
	}
	if c.Name == nil && c.URL == nil && c.Secret == nil && c.Scope == nil && c.Events == nil && c.Status == nil && c.Metadata == nil {
		return row, errors.ErrInvalidArgument.New("No webhook fields to update")
	}
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		if len(name) > 200 {
			return row, errors.ErrInvalidArgument.New("Webhook name must be at most 200 bytes")
		}
		row.Name = name
	}
	if c.URL != nil {
		row.URL = *c.URL
	}
	if c.Secret != nil {
		row.Secret = *c.Secret
	}
	if c.Status != nil {
		row.Status = *c.Status
	}
	if c.Metadata != nil {
		row.Metadata = *c.Metadata
	}
	if c.Scope != nil {
		scope = *c.Scope
	}
	if c.Events != nil {
		row.Events = slices.Clone(*c.Events)
	}

	if err := validateWebhookURL(row.URL); err != nil {
		return row, err
	}
	if _, err := validateWebhookSecret(row.Secret); err != nil {
		return row, err
	}
	if row.Status != "enabled" && row.Status != "disabled" {
		return row, errors.ErrInvalidArgument.New("Webhook status must be enabled or disabled")
	}
	if jsontext.Value(row.Metadata.Bytes()).Kind() != '{' {
		return row, errors.ErrInvalidArgument.New("Metadata must be a JSON object")
	}
	if create || c.Events != nil || c.Scope != nil {
		if err := s.validateSubscription(ctx, row.Events, &scope); err != nil {
			return row, err
		}
	}
	var err error
	row.Scope, err = sqltype.EncodeJSON(scope)
	if err != nil {
		return row, err
	}
	if err := s.store.SaveWebhook(ctx, &row, create); err != nil {
		return row, err
	}
	savedCopy := row
	if db.InTx(ctx) {
		db.RunAfterCommit(ctx, func() {
			s.refreshRoutesAfterMutationLocked(ctx, &savedCopy, "")
		})
		return row, nil
	}
	s.refreshRoutesAfterMutationLocked(ctx, &savedCopy, "")
	return row, nil
}

// DeleteWebhook stops accepting future events, retaining existing delivery and drop records.
func (s *Service) DeleteWebhook(ctx context.Context, id base.WebhookID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	unlock := s.lockForMutation(ctx)
	defer unlock()
	if s.closed {
		return errors.ErrUnavailable
	}
	if err := s.store.DeleteWebhook(ctx, id); err != nil {
		return err
	}
	if db.InTx(ctx) {
		db.RunAfterCommit(ctx, func() {
			s.refreshRoutesAfterMutationLocked(ctx, nil, id)
		})
		return nil
	}
	s.refreshRoutesAfterMutationLocked(ctx, nil, id)
	return nil
}

// Start initializes the single global event subscription, pre-compiles the route table, launches per-target workers,
// and starts the 1-minute scheduled retention pruner.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.ErrUnavailable
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.started = true
	if err := s.ReloadLabels(ctx); err != nil {
		return err
	}
	if err := s.store.PruneWebhookCalls(ctx); err != nil {
		return err
	}
	if err := s.reloadRoutesLocked(ctx); err != nil {
		return err
	}
	s.readers.Go(func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				if err := s.store.PruneWebhookCalls(s.ctx); err != nil && s.ctx.Err() == nil {
					xlog.WithError(zerolog.Ctx(s.ctx).Error(), err).Msg("Webhook call cleanup failed")
				}
				s.mu.Lock()
				dirty := s.routesDirty && !s.closed
				if dirty {
					if err := s.reloadRoutesLocked(s.ctx); err != nil && s.ctx.Err() == nil {
						xlog.WithError(zerolog.Ctx(s.ctx).Warn(), err).Msg("Retrying dirty webhook route reload failed")
					}
				}
				s.mu.Unlock()
			}
		}
	})
	if s.events != nil {
		sub, err := s.events.SubscribeAll("webhook")
		if err != nil {
			return err
		}
		s.sub = sub
		s.readers.Go(func() {
			defer sub.Stop()
			for {
				select {
				case <-s.ctx.Done():
					return
				case <-sub.Done():
					return
				case ev := <-sub.Events():
					s.dispatch(s.ctx, ev)
				}
			}
		})
	}
	return nil
}

func (s *Service) semForLocked(id base.WebhookID) chan struct{} {
	if sem, ok := s.sems[id]; ok {
		return sem
	}
	sem := make(chan struct{}, max(1, targetWorkerConcurrency))
	s.sems[id] = sem
	return sem
}

func deliveryConfigEqual(a, b model.Webhook) bool {
	return a.URL == b.URL &&
		a.Secret == b.Secret &&
		bytes.Equal(a.Scope.Bytes(), b.Scope.Bytes()) &&
		slices.Equal(a.Events, b.Events)
}

func (s *Service) loadEnabledWebhooks(ctx context.Context) ([]model.Webhook, error) {
	if s.loadEnabledOverride != nil {
		return s.loadEnabledOverride(ctx)
	}
	return s.store.Webhooks(ctx, true)
}

// refreshRoutesAfterMutationLocked refreshes the in-memory route table after a DB commit using a
// cancellation-immune context. If DB reload transiently fails, it immediately applies the committed
// entity mutation to the in-memory routes and marks the cache dirty for periodic retry so deleted
// or modified targets never continue receiving stale deliveries.
func (s *Service) refreshRoutesAfterMutationLocked(ctx context.Context, saved *model.Webhook, deletedID base.WebhookID) {
	if s.closed {
		return
	}
	reloadCtx, cancel := context.WithTimeout(db.WithoutTx(context.WithoutCancel(ctx)), 5*time.Second)
	defer cancel()
	if err := s.reloadRoutesLocked(reloadCtx); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Failed to reload webhook route table after commit; applying committed mutation directly")
		if deletedID != "" {
			delete(s.activeRows, deletedID)
		} else if saved != nil {
			if saved.Status == "enabled" {
				s.activeRows[saved.ID] = *saved
			} else {
				delete(s.activeRows, saved.ID)
			}
		}
		rows := make([]model.Webhook, 0, len(s.activeRows))
		for _, r := range s.activeRows {
			rows = append(rows, r)
		}
		slices.SortFunc(rows, func(a, b model.Webhook) int {
			return strings.Compare(string(a.ID), string(b.ID))
		})
		s.applyRoutesLocked(rows)
		s.routesDirty = true
	}
}

// reloadRoutesLocked reloads enabled webhooks from storage and atomically swaps routes/workers. Caller must hold s.mu.
func (s *Service) reloadRoutesLocked(ctx context.Context) error {
	rows, err := s.loadEnabledWebhooks(ctx)
	if err != nil {
		return err
	}
	s.applyRoutesLocked(rows)
	s.routesDirty = false
	return nil
}

// applyRoutesLocked rebuilds the immutable routeTable and retires any worker whose target was deleted,
// disabled, or had its URL/Secret/Scope/Events modified. Caller must hold s.mu.
func (s *Service) applyRoutesLocked(rows []model.Webhook) {
	next := &routeTable{
		exact: make(map[string][]*compiledWebhook),
	}
	nextWorkers := make(map[base.WebhookID]*targetWorker, len(rows))
	nextActive := make(map[base.WebhookID]model.Webhook, len(rows))
	var toStop []*targetWorker

	for i := range rows {
		row := rows[i]
		nextActive[row.ID] = row
		var scope model.WebhookScope
		if !row.Scope.IsSQLNull() && len(row.Scope.Bytes()) > 0 {
			scope, _ = row.Scope.Decode[model.WebhookScope]()
		}
		var worker *targetWorker
		if s.started && !s.closed {
			prev := s.workers[row.ID]
			if prev != nil && deliveryConfigEqual(prev.cfg, row) {
				worker = prev
			} else {
				if prev != nil {
					toStop = append(toStop, prev)
				}
				worker = newTargetWorker(s, row, s.semForLocked(row.ID))
				worker.start(s.ctx, &s.workersWG)
			}
			nextWorkers[row.ID] = worker
		}
		cw := &compiledWebhook{
			row:    row,
			scope:  scope,
			worker: worker,
		}
		for _, pattern := range row.Events {
			if event.HasGlobMeta(pattern) {
				cw.patterns = append(cw.patterns, pattern)
			} else {
				next.exact[pattern] = append(next.exact[pattern], cw)
			}
		}
		if len(cw.patterns) > 0 {
			next.globs = append(next.globs, cw)
		}
	}

	for id, oldW := range s.workers {
		if nextWorkers[id] != oldW {
			toStop = append(toStop, oldW)
		}
	}

	s.workers = nextWorkers
	s.activeRows = nextActive
	s.routes.Store(next)

	for _, w := range toStop {
		w.stop()
	}
}

// Close stops event acceptance, retires all per-target workers, flushes pending drops,
// and waits for all in-flight HTTP deliveries and recording calls (including previously retired workers) to finish.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	if s.sub != nil {
		s.sub.Stop()
	}
	if s.cancel != nil {
		s.cancel()
	}
	workers := make([]*targetWorker, 0, len(s.workers))
	for id, w := range s.workers {
		workers = append(workers, w)
		delete(s.workers, id)
	}
	s.activeRows = make(map[base.WebhookID]model.Webhook)
	s.routes.Store(&routeTable{})
	s.mu.Unlock()

	for _, w := range workers {
		w.stop()
	}
	s.readers.Wait()
	s.workersWG.Wait()
}
