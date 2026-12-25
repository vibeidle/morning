// Package scan orchestrates read-only local agent discovery, parallel parsing, dedicated hot updates,
// and single-writer SQLite persistence.
package scan

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/xlog"
)

// State is the externally displayed index scheduler state.
type State string

const (
	StateScanning    State = "scanning"
	StateBackfilling State = "backfilling"
	StateReady       State = "ready"
	StateFailed      State = "failed"
)

// Mode defines the semantics of one scan pass.
type Mode uint8

const (
	ModeActive Mode = iota + 1
	ModeDiscovery
	ModeReconcile
)

const (
	coldBatchMaxSessions = 64
	coldBatchMaxWait     = 250 * time.Millisecond
	idleMaintenanceDelay = 30 * time.Second
)

// Progress reports session discovery and indexing coverage for agentchannel.ReportIndex.
type Progress struct {
	Indexed         int       `json:"indexed"`
	Discovered      int       `json:"discovered"`
	OldestIndexedAt time.Time `json:"oldestIndexedAt,omitzero"`
}

// Group represents one discoverable owner session group (e.g. a Claude root JSONL + its subagents).
type Group struct {
	Key             string
	OwnerID         string
	ModTime         time.Time
	Files           []string
	MetaFiles       []string
	ProtectedOwners []string
	AtomicGroup     string  // optional: groups sharing the same non-empty key commit all-or-nothing
	AtomicPeers     []Group // optional: coupled peer groups returned by ResolveOwner for atomic RefreshSession
	Blocked         bool
	BlockErr        string
	Payload         any // immutable provider-private snapshot carried into ParseGroup / DiscoverPlaceholder
}

// DiscoveryResult is returned by Provider.Discover during Stage 1.
type DiscoveryResult struct {
	Groups         []Group
	UnreadableDirs []string
	OrphanReasons  map[string]string
}

// ParseContext supplies per-worker reusable readers (C2), event-snapshot intent, and refresh/commit controls.
type ParseContext struct {
	Reader           *StreamReader
	Hot              bool
	NeedSnapshots    bool
	Force            bool // M8: bypass unchanged fast-paths and force full re-parse
	DeferCacheCommit bool // M3/M5: defer warm LRU commit to ParseResult.OnCommitted after SQLite commit
}

// PendingMedia carries one decoded image collected during parallel parsing so the Single Writer
// can allocate its KindFile TypeID on meta.db and write HOME/files/<fileID> without lock contention (0.3 #7).
type PendingMedia struct {
	MessageIndex int // index in SessionWrite.Messages
	BlockIndex   int // -1 for message-level media, >= 0 for block-level media
	NativeID     string
	Name         string
	MIMEType     string
	Data         []byte
}

// ParseResult is the pure in-memory output of parsing one Group.
type ParseResult struct {
	OwnerID         string
	Write           *store.SessionWrite
	PendingMedia    []PendingMedia
	RemovedOwners   []string
	ProtectedOwners []string
	OrphanReasons   map[string]string
	Unchanged       bool
	Blocked         bool // M6: member failure -> skip commit, keep old projection intact
	ParseError      string
	OnCommitted     func() // M3/M5: invoked ONLY after SQLite commit succeeds
}

// PassToken binds a scan pass to the connection state & epoch observed at BeginPass (M2).
type PassToken struct {
	Online bool
	Epoch  time.Time
}

// Provider is the unified v2 source contract implemented by claude, pi, codex, and agy.
type Provider interface {
	Agent() string
	WatchPaths() []string
	Discover(ctx context.Context) (DiscoveryResult, error)
	DiscoverPlaceholder(ctx context.Context, group Group) *store.SessionPlaceholder
	ResolveFiles(ctx context.Context, paths []string) ([]Group, error)
	ResolveOwner(ctx context.Context, ownerID string) (Group, bool, error)
	ParseGroup(ctx context.Context, group Group, pctx *ParseContext) (ParseResult, error)
	EvictGroup(key string)
}

// MediaResolver runs exclusively inside the Single SQLite Writer to resolve PendingMedia onto meta.db & HOME/files.
type MediaResolver interface {
	ResolvePendingMedia(ctx context.Context, agent string, w *store.SessionWrite, pending []PendingMedia, needSnapshots bool) error
}

// EventSink implements the M2 unified event safety protocol.
type EventSink interface {
	CanEmit(agent string) bool
	NeedsCatchUp(agent string) bool
	BeginPass(ctx context.Context, agent string) (PassToken, error)
	Emit(ctx context.Context, agent string, diffs []store.MessageDiff)
	CompletePass(ctx context.Context, agent string, token PassToken, full bool) error
}

type writeJob struct {
	agent         string
	ownerID       string
	atomicGroup   string
	parseSeq      uint64
	files         []string
	write         *store.SessionWrite
	pendingMedia  []PendingMedia
	removedOwners []string
	onCommitted   func()
	done          chan error
}

// Scheduler coordinates Stage 1 discovery, mtime-DESC parallel cold parsing (W_cold = min(max(2, GOMAXPROCS/2), 4)),
// 1 dedicated hot worker (M13), and a single SQLite writer with priority hot commits.
type Scheduler struct {
	store     *store.Store
	providers []Provider
	sink      EventSink
	media     MediaResolver
	clock     Clock
	logger    zerolog.Logger
	coldW     int

	mu           sync.Mutex
	state        State
	detail       string
	agentFailed  map[string]bool
	progress     map[string]Progress
	orphans      map[string]int
	sourceGate   func(context.Context) error
	slowPollOnly bool
	pollMu       sync.Mutex

	// M3/M5: monotonic per-owner and per-path write sequencing & serialized commit gate.
	nextParseSeq   atomic.Uint64
	commitMu       sync.Mutex
	ownerCommitted map[string]uint64
	pathCommitted  map[string]uint64

	// M5: retry markers for async hot commit failures and blocked-group discovery retries.
	retryMu              sync.Mutex
	retryAgents          map[string]bool
	discoveryRetryAgents map[string]bool

	// Dedicated hot worker & single writer channels (started lazily or during Run/Poll).
	hotWriteCh  chan []writeJob
	coldWriteCh chan []writeJob
}

// NewScheduler creates a v2 Scheduler.
func NewScheduler(st *store.Store, providers []Provider, sink EventSink, media MediaResolver, clock Clock, logger zerolog.Logger) *Scheduler {
	if clock == nil {
		clock = RealClock{}
	}
	coldW := min(max(2, runtime.GOMAXPROCS(0)/2), 4)
	return &Scheduler{
		store:                st,
		providers:            providers,
		sink:                 sink,
		media:                media,
		clock:                clock,
		logger:               logger,
		coldW:                coldW,
		state:                StateScanning,
		agentFailed:          make(map[string]bool),
		progress:             make(map[string]Progress),
		orphans:              make(map[string]int),
		ownerCommitted:       make(map[string]uint64),
		pathCommitted:        make(map[string]uint64),
		retryAgents:          make(map[string]bool),
		discoveryRetryAgents: make(map[string]bool),
		hotWriteCh:           make(chan []writeJob, 32),
		coldWriteCh:          make(chan []writeJob, 64),
	}
}

// SetSourceGate installs an optional liveness check invoked before every scan or refresh pass.
// When gate returns an error, periodic polls skip cleanly without touching files and refreshes return the error.
func (s *Scheduler) SetSourceGate(gate func(context.Context) error) {
	s.mu.Lock()
	s.sourceGate = gate
	s.mu.Unlock()
}

// SetSlowPollOnly disables the 2-second metadata watch loop so periodic scans run only at DiscoveryInterval.
func (s *Scheduler) SetSlowPollOnly(slow bool) {
	s.mu.Lock()
	s.slowPollOnly = slow
	s.mu.Unlock()
}

func (s *Scheduler) getSourceGate() func(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sourceGate
}

func (s *Scheduler) isSlowPollOnly() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.slowPollOnly
}

// Status returns the current index scheduler state and safe detail text.
func (s *Scheduler) Status() (State, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.detail
}

// Progress returns current indexing coverage.
func (s *Scheduler) Progress() Progress {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out Progress
	for _, p := range s.progress {
		out.Indexed += p.Indexed
		out.Discovered += p.Discovered
		if !p.OldestIndexedAt.IsZero() && (out.OldestIndexedAt.IsZero() || p.OldestIndexedAt.Before(out.OldestIndexedAt)) {
			out.OldestIndexedAt = p.OldestIndexedAt
		}
	}
	return out
}

// OrphanReasons returns provider-level missing-parent orphan counts keyed by provider:<agent>:<reason>.
func (s *Scheduler) OrphanReasons() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.orphans))
	maps.Copy(out, s.orphans)
	return out
}

func (s *Scheduler) recordOrphans(agent string, reasons map[string]string) {
	prefix := "provider:" + agent + ":"
	counts := make(map[string]int, len(reasons))
	for _, r := range reasons {
		if r != "" {
			counts[prefix+r]++
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.orphans {
		if strings.HasPrefix(k, prefix) {
			delete(s.orphans, k)
		}
	}
	maps.Copy(s.orphans, counts)
}

// Poll runs one synchronous scan pass across all providers.
// For initial cold builds / ModeDiscovery / ModeReconcile it runs Stage 1 (mtime DESC + placeholders)
// followed by Stage 2 parallel parsing + batched single-writer commits + baseline completion.
func (s *Scheduler) Poll(ctx context.Context, mode Mode) error {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	if gate := s.getSourceGate(); gate != nil {
		if err := gate(ctx); err != nil {
			s.logger.Debug().Str("event", "scan_gated").Msg("Skipping source scan while source is unavailable")
			return nil
		}
	}

	var firstErr error
	for _, p := range s.providers {
		err := s.scanProvider(ctx, p, mode)
		s.mu.Lock()
		if err != nil {
			s.agentFailed[p.Agent()] = true
			if firstErr == nil {
				firstErr = err
			}
		} else {
			delete(s.agentFailed, p.Agent())
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	if firstErr != nil || len(s.agentFailed) > 0 {
		s.state = StateFailed
		s.detail = "The last scan failed; existing projections are kept and the scan will retry"
	} else {
		s.state = StateReady
		s.detail = ""
	}
	s.mu.Unlock()
	return firstErr
}

// PollHotFiles executes a high-priority hot update for specific dirty file paths on one agent,
// bypassing cold batches so hot appends commit in < 100 ms (M13).
func (s *Scheduler) PollHotFiles(ctx context.Context, agent string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if gate := s.getSourceGate(); gate != nil {
		if err := gate(ctx); err != nil {
			s.logger.Debug().Str("event", "scan_gated").Msg("Skipping hot source scan while source is unavailable")
			return nil
		}
	}
	p := s.providerByAgent(agent)
	if p == nil {
		return fmt.Errorf("scan: provider %q unavailable", agent)
	}
	resolveSeq := s.nextParseSeq.Add(1)
	groups, err := p.ResolveFiles(ctx, paths)
	if err != nil {
		return err
	}
	if len(groups) == 0 {
		return nil
	}
	return s.runHotGroups(ctx, p, groups, false, resolveSeq)
}

// RefreshSession refreshes ONLY the target single session group (plus any atomic handoff peers) on ErrSourceChanged (Section 0.3 #6).
// If ownerID is empty, falls back to Refresh(ctx, agent).
func (s *Scheduler) RefreshSession(ctx context.Context, agent, ownerID string) error {
	if gate := s.getSourceGate(); gate != nil {
		if err := gate(ctx); err != nil {
			return err
		}
	}
	if ownerID == "" {
		return s.Refresh(ctx, agent)
	}
	p := s.providerByAgent(agent)
	if p == nil {
		return fmt.Errorf("scan: provider %q unavailable", agent)
	}
	resolveSeq := s.nextParseSeq.Add(1)
	group, found, err := p.ResolveOwner(ctx, ownerID)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	groups := make([]Group, 0, 1+len(group.AtomicPeers))
	groups = append(groups, group)
	groups = append(groups, group.AtomicPeers...)
	for _, g := range groups {
		if g.Blocked {
			s.markDiscoveryRetry(agent)
			return fmt.Errorf("scan: target session group is unreadable")
		}
	}
	for _, g := range groups {
		p.EvictGroup(g.Key)
	}
	return s.runHotGroups(ctx, p, groups, true, resolveSeq)
}

// Refresh forces a full reconciliation scan for one agent.
func (s *Scheduler) Refresh(ctx context.Context, agent string) error {
	p := s.providerByAgent(agent)
	if p == nil {
		return fmt.Errorf("scan: provider %q unavailable", agent)
	}
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	if gate := s.getSourceGate(); gate != nil {
		if err := gate(ctx); err != nil {
			return err
		}
	}
	return s.scanProvider(ctx, p, ModeReconcile)
}

func (s *Scheduler) markRetry(agent string) {
	s.retryMu.Lock()
	s.retryAgents[agent] = true
	s.retryMu.Unlock()
}

func (s *Scheduler) consumeRetry(agent string) bool {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if s.retryAgents[agent] {
		delete(s.retryAgents, agent)
		return true
	}
	return false
}

func (s *Scheduler) markDiscoveryRetry(agent string) {
	s.retryMu.Lock()
	s.discoveryRetryAgents[agent] = true
	s.retryMu.Unlock()
}

func (s *Scheduler) consumeDiscoveryRetry(agent string) bool {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if s.discoveryRetryAgents[agent] {
		delete(s.discoveryRetryAgents, agent)
		return true
	}
	return false
}

// Run starts the dedicated hot worker and single writer, runs the initial cold build,
// and continues scheduling 2s hot polls, 30s full Lstat syncs, reconnect catch-up sweeps, and 30s idle maintenance until ctx is canceled.
func (s *Scheduler) Run(ctx context.Context) {
	slowOnly := s.isSlowPollOnly()
	type watched struct {
		provider      Provider
		watcher       *Watcher
		needReconcile bool
	}
	list := make([]*watched, 0, len(s.providers))
	for _, p := range s.providers {
		var w *Watcher
		if !slowOnly {
			w = NewWatcher(p.WatchPaths, s.clock.Now)
			if filter, ok := p.(WatchFilter); ok {
				w.WithFilter(filter)
			}
			if gate := s.getSourceGate(); gate == nil || gate(ctx) == nil {
				_, _ = w.Sync()
				w.ConsumeReconcile()
			}
		}
		list = append(list, &watched{provider: p, watcher: w})
	}

	hotQueue := make(chan hotTask, 32)
	var bgWG sync.WaitGroup
	bgWG.Go(func() { s.runWriterLoop(ctx) })
	if !slowOnly {
		bgWG.Go(func() { s.runHotWorker(ctx, hotQueue) })
	}
	defer bgWG.Wait()

	runColdPass := func() {
		s.pollMu.Lock()
		defer s.pollMu.Unlock()
		if gate := s.getSourceGate(); gate != nil {
			if err := gate(ctx); err != nil {
				s.logger.Debug().Str("event", "scan_gated").Msg("Skipping initial source scan while source is unavailable")
				return
			}
		}
		for _, item := range list {
			if ctx.Err() != nil {
				return
			}
			agent := item.provider.Agent()
			err := s.scanProviderAsync(ctx, item.provider, ModeDiscovery)
			s.mu.Lock()
			if err != nil {
				s.agentFailed[agent] = true
			} else {
				delete(s.agentFailed, agent)
			}
			s.mu.Unlock()
			if err != nil {
				s.markRetry(agent)
			}
		}
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		if len(s.agentFailed) > 0 {
			s.state = StateFailed
			s.detail = "The last scan failed; existing projections are kept and the scan will retry"
		} else {
			s.state = StateReady
			s.detail = ""
		}
		s.mu.Unlock()
	}

	var coldDone chan struct{}
	coldFinished := false
	if slowOnly {
		runColdPass()
		coldFinished = true
		if ctx.Err() != nil {
			return
		}
	} else {
		coldDone = make(chan struct{})
		bgWG.Go(func() {
			defer close(coldDone)
			runColdPass()
		})
	}

	runSweep := func(item *watched) {
		if ctx.Err() != nil {
			return
		}
		s.pollMu.Lock()
		defer s.pollMu.Unlock()
		if gate := s.getSourceGate(); gate != nil {
			if err := gate(ctx); err != nil {
				s.logger.Debug().Str("event", "scan_gated").Msg("Skipping source sweep while source is unavailable")
				return
			}
		}
		if item.watcher != nil {
			_, _ = item.watcher.Sync()
			item.watcher.ConsumeReconcile()
		}
		item.needReconcile = false
		err := s.scanProviderAsync(ctx, item.provider, ModeDiscovery)
		if err != nil {
			item.needReconcile = true
		}
		if ctx.Err() == nil {
			agent := item.provider.Agent()
			s.mu.Lock()
			if err != nil {
				s.agentFailed[agent] = true
				s.state = StateFailed
				s.detail = "The last scan failed; existing projections are kept and the scan will retry"
			} else {
				delete(s.agentFailed, agent)
				if len(s.agentFailed) == 0 && (s.state == StateFailed || s.state == StateScanning || s.state == StateBackfilling) {
					s.state = StateReady
					s.detail = ""
				}
			}
			s.mu.Unlock()
		}
	}

	var activeC <-chan time.Time
	if !slowOnly {
		activeTicker := s.clock.NewTicker(ActiveInterval)
		defer activeTicker.Stop()
		activeC = activeTicker.C()
	}
	discoveryTicker := s.clock.NewTicker(DiscoveryInterval)
	defer discoveryTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-coldDone:
			coldFinished = true
			coldDone = nil
			for _, item := range list {
				agent := item.provider.Agent()
				needWatcher := item.watcher != nil && item.watcher.ConsumeReconcile()
				if (s.sink != nil && s.sink.NeedsCatchUp(agent)) || item.needReconcile || needWatcher || s.consumeRetry(agent) {
					runSweep(item)
				}
			}
		case <-activeC:
			if gate := s.getSourceGate(); gate != nil {
				if err := gate(ctx); err != nil {
					continue
				}
			}
			for _, item := range list {
				agent := item.provider.Agent()
				if coldFinished && ((s.sink != nil && s.sink.NeedsCatchUp(agent)) || item.needReconcile || s.consumeRetry(agent)) {
					runSweep(item)
					continue
				}
				mode, dirty := item.watcher.PollHot()
				switch mode {
				case ModeActive:
					if len(dirty) > 0 {
						select {
						case hotQueue <- hotTask{provider: item.provider, paths: dirty}:
						default:
							item.needReconcile = true
						}
					}
				case ModeDiscovery:
					changed, paths := item.watcher.Sync()
					if item.watcher.ConsumeReconcile() {
						if coldFinished {
							runSweep(item)
						} else {
							item.needReconcile = true
						}
					} else if changed && len(paths) > 0 {
						select {
						case hotQueue <- hotTask{provider: item.provider, paths: paths}:
						default:
							item.needReconcile = true
						}
					}
				}
			}
		case <-discoveryTicker.C():
			if !coldFinished {
				continue
			}
			if slowOnly {
				for _, item := range list {
					runSweep(item)
				}
				continue
			}
			if gate := s.getSourceGate(); gate != nil {
				if err := gate(ctx); err != nil {
					continue
				}
			}
			for _, item := range list {
				agent := item.provider.Agent()
				changed, _ := item.watcher.Sync()
				needRec := item.watcher.ConsumeReconcile() || item.needReconcile || s.consumeRetry(agent) || s.consumeDiscoveryRetry(agent)
				needCatchUp := s.sink != nil && s.sink.NeedsCatchUp(agent)
				if changed || needRec || needCatchUp {
					runSweep(item)
				}
			}
		}
	}
}

type hotTask struct {
	provider Provider
	paths    []string
}

func (s *Scheduler) runHotWorker(ctx context.Context, queue <-chan hotTask) {
	sr := NewStreamReader()
	defer sr.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case task := <-queue:
			if gate := s.getSourceGate(); gate != nil {
				if err := gate(ctx); err != nil {
					continue
				}
			}
			resolveSeq := s.nextParseSeq.Add(1)
			groups, err := task.provider.ResolveFiles(ctx, task.paths)
			if err != nil {
				xlog.WithError(s.logger.Warn().Str("event", "hot_resolve_failed").Str("agent", task.provider.Agent()), err).Msg("Hot file resolve failed; will retry on sweep")
				s.markRetry(task.provider.Agent())
				continue
			}
			if len(groups) == 0 {
				continue
			}
			agent := task.provider.Agent()
			needSnap := s.sink != nil && s.sink.CanEmit(agent)
			blockedAtomic := make(map[string]bool)
			var jobs []writeJob
			for _, g := range groups {
				if g.Blocked {
					s.markDiscoveryRetry(agent)
					if g.AtomicGroup != "" {
						blockedAtomic[g.AtomicGroup] = true
					}
					continue
				}
				res, err := task.provider.ParseGroup(ctx, g, &ParseContext{
					Reader:           sr,
					Hot:              true,
					NeedSnapshots:    needSnap,
					DeferCacheCommit: true,
				})
				if err != nil {
					xlog.WithError(s.logger.Warn().Str("event", "hot_parse_failed").Str("agent", agent), err).Msg("Hot parse failed; will retry")
					s.markRetry(agent)
					if g.AtomicGroup != "" {
						blockedAtomic[g.AtomicGroup] = true
					}
					continue
				}
				if res.Blocked {
					s.markDiscoveryRetry(agent)
					if g.AtomicGroup != "" {
						blockedAtomic[g.AtomicGroup] = true
					}
					continue
				}
				if res.Unchanged {
					continue
				}
				if res.Write == nil && len(res.RemovedOwners) == 0 {
					continue
				}
				ownerID := g.OwnerID
				if res.Write != nil && res.Write.OwnerID != "" {
					ownerID = res.Write.OwnerID
				}
				jobs = append(jobs, writeJob{
					agent:         agent,
					ownerID:       ownerID,
					atomicGroup:   g.AtomicGroup,
					parseSeq:      resolveSeq,
					files:         g.Files,
					write:         res.Write,
					pendingMedia:  res.PendingMedia,
					removedOwners: res.RemovedOwners,
					onCommitted:   res.OnCommitted,
				})
			}
			var readyJobs []writeJob
			var dones []chan error
			for _, j := range jobs {
				if j.atomicGroup != "" && blockedAtomic[j.atomicGroup] {
					continue
				}
				done := make(chan error, 1)
				j.done = done
				readyJobs = append(readyJobs, j)
				dones = append(dones, done)
			}
			if len(readyJobs) == 0 {
				continue
			}
			select {
			case s.hotWriteCh <- readyJobs:
				anyFailed := false
				for _, done := range dones {
					select {
					case commitErr := <-done:
						if commitErr != nil {
							anyFailed = true
							xlog.WithError(s.logger.Warn().Str("event", "hot_commit_failed").Str("agent", agent), commitErr).Msg("Hot commit failed; retaining retry state")
							s.markRetry(agent)
						}
					case <-ctx.Done():
						return
					}
				}
				if !anyFailed {
					s.refreshOldestIndexedAt(ctx, agent)
				}
			case <-ctx.Done():
				return
			}
		}
	}
}

func (s *Scheduler) runWriterLoop(ctx context.Context) {
	var coldBatch []writeJob
	flushTimer := time.NewTimer(coldBatchMaxWait)
	if !flushTimer.Stop() {
		select {
		case <-flushTimer.C:
		default:
		}
	}
	timerRunning := false
	idleTimer := time.NewTimer(idleMaintenanceDelay)
	defer idleTimer.Stop()

	resetIdle := func() {
		if !idleTimer.Stop() {
			select {
			case <-idleTimer.C:
			default:
			}
		}
		idleTimer.Reset(idleMaintenanceDelay)
	}
	flushCold := func() {
		if len(coldBatch) == 0 {
			return
		}
		if timerRunning {
			if !flushTimer.Stop() {
				select {
				case <-flushTimer.C:
				default:
				}
			}
			timerRunning = false
		}
		s.commitJobs(ctx, coldBatch)
		coldBatch = coldBatch[:0]
		resetIdle()
	}

	for {
		select {
		case jobs := <-s.hotWriteCh:
			flushCold()
			s.commitJobs(ctx, jobs)
			resetIdle()
			continue
		default:
		}

		select {
		case <-ctx.Done():
			flushCold()
			return
		case jobs := <-s.hotWriteCh:
			flushCold()
			s.commitJobs(ctx, jobs)
			resetIdle()
		case jobs := <-s.coldWriteCh:
			coldBatch = append(coldBatch, jobs...)
			if !timerRunning {
				flushTimer.Reset(coldBatchMaxWait)
				timerRunning = true
			}
			if len(coldBatch) >= coldBatchMaxSessions {
				flushCold()
			}
		case <-flushTimer.C:
			timerRunning = false
			flushCold()
		case <-idleTimer.C:
			flushCold()
			_ = s.store.IdleMaintenance(ctx)
		}
	}
}

func (s *Scheduler) commitJobs(ctx context.Context, jobs []writeJob) error {
	if len(jobs) == 0 {
		return nil
	}
	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	byAgent := make(map[string][]writeJob, 1)
	for _, j := range jobs {
		byAgent[j.agent] = append(byAgent[j.agent], j)
	}
	var firstErr error
	for agent, list := range byAgent {
		bestSeq := make(map[string]uint64, len(list))
		for _, j := range list {
			if j.ownerID != "" && j.parseSeq > bestSeq[j.ownerID] {
				bestSeq[j.ownerID] = j.parseSeq
			}
		}
		needDiff := s.sink != nil && s.sink.CanEmit(agent)
		type removedEntry struct {
			id       string
			parseSeq uint64
		}
		var activeJobs []writeJob
		var writes []*store.SessionWrite
		var removed []removedEntry
		jobErrors := make(map[int]error)
		droppedAtomic := make(map[string]bool)
		atomicErrs := make(map[string]error)
		var agentErr error
		candidateIdx := make([]int, 0, len(list))
		for idx, j := range list {
			if j.parseSeq > 0 {
				if j.ownerID != "" {
					key := agent + "\x00" + j.ownerID
					if j.parseSeq < s.ownerCommitted[key] || j.parseSeq < bestSeq[j.ownerID] {
						if j.atomicGroup != "" {
							droppedAtomic[j.atomicGroup] = true
						}
						continue
					}
				}
				if s.hasSupersededPathLocked(agent, j.files, j.write, j.parseSeq) {
					if j.atomicGroup != "" {
						droppedAtomic[j.atomicGroup] = true
					}
					continue
				}
			}
			if j.write != nil && len(j.pendingMedia) > 0 && s.media != nil {
				if err := s.media.ResolvePendingMedia(ctx, agent, j.write, j.pendingMedia, needDiff); err != nil {
					jobErrors[idx] = err
					if agentErr == nil {
						agentErr = err
					}
					if j.atomicGroup != "" {
						droppedAtomic[j.atomicGroup] = true
						if atomicErrs[j.atomicGroup] == nil {
							atomicErrs[j.atomicGroup] = err
						}
					}
					continue
				}
			}
			candidateIdx = append(candidateIdx, idx)
		}
		for _, idx := range candidateIdx {
			j := list[idx]
			if j.atomicGroup != "" && droppedAtomic[j.atomicGroup] {
				if err := atomicErrs[j.atomicGroup]; err != nil {
					jobErrors[idx] = err
				}
				continue
			}
			if j.write != nil {
				writes = append(writes, j.write)
			}
			for _, oldID := range j.removedOwners {
				if oldID != "" {
					removed = append(removed, removedEntry{id: oldID, parseSeq: j.parseSeq})
				}
			}
			activeJobs = append(activeJobs, j)
		}

		var commitErr error
		var diffs []store.MessageDiff
		if len(removed) > 0 {
			writtenOwners := make(map[string]bool, len(writes))
			for _, w := range writes {
				if w != nil && !w.RemoveOwner && w.OwnerID != "" {
					writtenOwners[w.OwnerID] = true
				}
			}
			delWrites := make([]*store.SessionWrite, 0, len(removed)+len(writes))
			seenDel := make(map[string]bool, len(removed))
			for _, entry := range removed {
				if entry.id == "" || seenDel[entry.id] || writtenOwners[entry.id] {
					continue
				}
				if entry.parseSeq > 0 && s.ownerCommitted[agent+"\x00"+entry.id] >= entry.parseSeq {
					continue
				}
				seenDel[entry.id] = true
				delWrites = append(delWrites, &store.SessionWrite{OwnerID: entry.id, RemoveOwner: true})
			}
			writes = append(delWrites, writes...)
		}
		if len(writes) > 0 {
			var err error
			diffs, err = s.store.CommitBatch(ctx, writes, needDiff)
			if err != nil && commitErr == nil {
				commitErr = err
			}
		}
		if commitErr == nil {
			for _, j := range activeJobs {
				if j.parseSeq > 0 {
					if j.ownerID != "" {
						key := agent + "\x00" + j.ownerID
						if j.parseSeq > s.ownerCommitted[key] {
							s.ownerCommitted[key] = j.parseSeq
						}
					}
					for _, oldID := range j.removedOwners {
						if oldID != "" {
							key := agent + "\x00" + oldID
							if j.parseSeq > s.ownerCommitted[key] {
								s.ownerCommitted[key] = j.parseSeq
							}
						}
					}
					for _, f := range j.files {
						if f != "" {
							key := agent + "\x00" + f
							if j.parseSeq > s.pathCommitted[key] {
								s.pathCommitted[key] = j.parseSeq
							}
						}
					}
					if j.write != nil {
						for _, sf := range j.write.Sources {
							if sf.Path != "" {
								key := agent + "\x00" + sf.Path
								if j.parseSeq > s.pathCommitted[key] {
									s.pathCommitted[key] = j.parseSeq
								}
							}
						}
					}
				}
				if j.onCommitted != nil {
					j.onCommitted()
				}
			}
			if len(diffs) > 0 && s.sink != nil {
				s.sink.Emit(ctx, agent, diffs)
			}
		}
		if commitErr != nil && agentErr == nil {
			agentErr = commitErr
		}
		if agentErr != nil && firstErr == nil {
			firstErr = agentErr
		}
		for idx, j := range list {
			if j.done != nil {
				if err, has := jobErrors[idx]; has {
					j.done <- err
				} else {
					j.done <- commitErr
				}
			}
		}
	}
	return firstErr
}

func (s *Scheduler) hasSupersededPathLocked(agent string, files []string, w *store.SessionWrite, seq uint64) bool {
	if seq == 0 {
		return false
	}
	for _, f := range files {
		if f != "" && s.pathCommitted[agent+"\x00"+f] > seq {
			return true
		}
	}
	if w != nil {
		for _, sf := range w.Sources {
			if sf.Path != "" && s.pathCommitted[agent+"\x00"+sf.Path] > seq {
				return true
			}
		}
	}
	return false
}

func (s *Scheduler) isGroupSupersededLocked(agent string, g Group, seq uint64) bool {
	if seq == 0 {
		return false
	}
	if g.OwnerID != "" && s.ownerCommitted[agent+"\x00"+g.OwnerID] > seq {
		return true
	}
	if g.Key != "" && s.pathCommitted[agent+"\x00"+g.Key] > seq {
		return true
	}
	for _, f := range g.Files {
		if f != "" && s.pathCommitted[agent+"\x00"+f] > seq {
			return true
		}
	}
	return false
}

func (s *Scheduler) isGroupSuperseded(agent string, g Group, seq uint64) bool {
	if seq == 0 {
		return false
	}
	s.commitMu.Lock()
	superseded := s.isGroupSupersededLocked(agent, g, seq)
	s.commitMu.Unlock()
	return superseded
}

func allGroupFilesKnown(g Group, knownSourcePaths map[string]bool) bool {
	if len(g.Files) == 0 {
		return knownSourcePaths[g.Key]
	}
	for _, f := range g.Files {
		if !knownSourcePaths[f] {
			return false
		}
	}
	return true
}

func (s *Scheduler) runHotGroups(ctx context.Context, p Provider, groups []Group, force bool, parseSeq uint64) error {
	agent := p.Agent()
	if s.sink != nil {
		if _, err := s.sink.BeginPass(ctx, agent); err != nil {
			return err
		}
	}
	needSnap := s.sink != nil && s.sink.CanEmit(agent)
	sr := NewStreamReader()
	defer sr.Close()

	blockedAtomic := make(map[string]bool)
	anyBlocked := false
	var jobs []writeJob
	for _, g := range groups {
		if g.Blocked {
			s.markDiscoveryRetry(agent)
			anyBlocked = true
			if g.AtomicGroup != "" {
				blockedAtomic[g.AtomicGroup] = true
			}
			continue
		}
		res, err := p.ParseGroup(ctx, g, &ParseContext{
			Reader:           sr,
			Hot:              true,
			NeedSnapshots:    needSnap,
			Force:            force,
			DeferCacheCommit: true,
		})
		if err != nil {
			return err
		}
		if res.Blocked {
			s.markDiscoveryRetry(agent)
			anyBlocked = true
			if g.AtomicGroup != "" {
				blockedAtomic[g.AtomicGroup] = true
			}
			continue
		}
		if res.Unchanged {
			continue
		}
		if res.Write != nil || len(res.RemovedOwners) > 0 {
			ownerID := g.OwnerID
			if res.Write != nil && res.Write.OwnerID != "" {
				ownerID = res.Write.OwnerID
			}
			jobs = append(jobs, writeJob{
				agent:         agent,
				ownerID:       ownerID,
				atomicGroup:   g.AtomicGroup,
				parseSeq:      parseSeq,
				files:         g.Files,
				write:         res.Write,
				pendingMedia:  res.PendingMedia,
				removedOwners: res.RemovedOwners,
				onCommitted:   res.OnCommitted,
			})
		}
	}
	var readyJobs []writeJob
	for _, j := range jobs {
		if j.atomicGroup != "" && blockedAtomic[j.atomicGroup] {
			continue
		}
		readyJobs = append(readyJobs, j)
	}
	if len(readyJobs) > 0 {
		if err := s.commitJobs(ctx, readyJobs); err != nil {
			return err
		}
		s.refreshOldestIndexedAt(ctx, agent)
	}
	if force && anyBlocked {
		return fmt.Errorf("scan: target session group is unreadable")
	}
	return nil
}

// scanProvider runs Stage 1 + Stage 2 synchronously (for Poll / Refresh / tests).
func (s *Scheduler) scanProvider(ctx context.Context, p Provider, mode Mode) error {
	return s.scanProviderCore(ctx, p, mode, false)
}

// scanProviderAsync routes cold writes through the shared runWriterLoop so hot writes can preempt cold batches.
func (s *Scheduler) scanProviderAsync(ctx context.Context, p Provider, mode Mode) error {
	return s.scanProviderCore(ctx, p, mode, true)
}

func (s *Scheduler) scanProviderCore(ctx context.Context, p Provider, mode Mode, useWriterLoop bool) error {
	agent := p.Agent()
	if err := s.store.SetAgent(ctx, agent); err != nil {
		return err
	}
	var passToken PassToken
	if s.sink != nil {
		var err error
		passToken, err = s.sink.BeginPass(ctx, agent)
		if err != nil {
			return err
		}
	}

	discoverSeq := s.nextParseSeq.Add(1)
	disc, err := p.Discover(ctx)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.store.SyncDirErrors(ctx, disc.UnreadableDirs, "One or more source directories could not be read"); err != nil {
		return err
	}
	s.recordOrphans(agent, disc.OrphanReasons)

	groups := disc.Groups
	slices.SortFunc(groups, func(a, b Group) int {
		if c := b.ModTime.Compare(a.ModTime); c != 0 {
			return c
		}
		return cmp.Compare(a.Key, b.Key)
	})

	discoveredCount := 0
	for _, g := range groups {
		if !g.Blocked {
			discoveredCount++
		}
	}
	existingOldest, _ := s.store.OldestIndexedAt(ctx)
	s.mu.Lock()
	if existingOldest.IsZero() {
		existingOldest = s.progress[agent].OldestIndexedAt
	}
	s.progress[agent] = Progress{Discovered: discoveredCount, OldestIndexedAt: existingOldest}
	if discoveredCount > 0 && s.state == StateScanning {
		s.state = StateBackfilling
	}
	s.mu.Unlock()

	existingOwners, err := s.store.SessionOwnerIDs(ctx)
	if err != nil {
		return err
	}
	existingSet := make(map[string]bool, len(existingOwners))
	for _, id := range existingOwners {
		existingSet[id] = true
	}
	knownSourcePaths, err := s.store.SourcePaths(ctx)
	if err != nil {
		return err
	}

	var placeholders []store.SessionPlaceholder
	var placeholderGroups []Group
	discoveredOwners := make(map[string]bool, len(groups))
	protectedOwners := make(map[string]bool)
	blockedAtomic := make(map[string]bool)
	for _, g := range groups {
		if g.AtomicGroup != "" && (g.Blocked || s.isGroupSuperseded(agent, g, discoverSeq)) {
			blockedAtomic[g.AtomicGroup] = true
		}
	}
	for _, g := range groups {
		if g.OwnerID != "" {
			discoveredOwners[g.OwnerID] = true
		}
		if g.Blocked || (g.AtomicGroup != "" && blockedAtomic[g.AtomicGroup]) {
			if g.OwnerID != "" {
				protectedOwners[g.OwnerID] = true
			}
			for _, id := range g.ProtectedOwners {
				if id != "" {
					protectedOwners[id] = true
				}
			}
			continue
		}
		if g.AtomicGroup != "" {
			continue
		}
		if (g.OwnerID != "" && existingSet[g.OwnerID]) || allGroupFilesKnown(g, knownSourcePaths) {
			continue
		}
		if s.isGroupSuperseded(agent, g, discoverSeq) {
			continue
		}
		if ph := p.DiscoverPlaceholder(ctx, g); ph != nil {
			placeholders = append(placeholders, *ph)
			placeholderGroups = append(placeholderGroups, g)
		}
	}
	insertedPlaceholders := make(map[string]bool, len(placeholders))
	if len(placeholders) > 0 {
		s.commitMu.Lock()
		validPlaceholders := make([]store.SessionPlaceholder, 0, len(placeholders))
		for i, ph := range placeholders {
			if s.isGroupSupersededLocked(agent, placeholderGroups[i], discoverSeq) {
				continue
			}
			validPlaceholders = append(validPlaceholders, ph)
			if ph.ID != "" && !existingSet[ph.ID] {
				insertedPlaceholders[ph.ID] = true
			}
		}
		var phErr error
		if len(validPlaceholders) > 0 {
			phErr = s.store.DiscoverPlaceholders(ctx, validPlaceholders)
		}
		s.commitMu.Unlock()
		if phErr != nil {
			return phErr
		}
	}

	bulkLoad := len(groups) >= 32
	if bulkLoad {
		_ = s.store.BeginBulkLoad(ctx)
		defer func() { _ = s.store.EndBulkLoad(ctx) }()
	}

	needSnap := s.sink != nil && s.sink.CanEmit(agent)
	jobCh := make(chan Group, len(groups))
	supersededCount := 0
	atomicExpected := make(map[string]int)
	for _, g := range groups {
		if g.Blocked || (g.AtomicGroup != "" && blockedAtomic[g.AtomicGroup]) {
			continue
		}
		if s.isGroupSuperseded(agent, g, discoverSeq) {
			supersededCount++
			continue
		}
		if mode == ModeReconcile {
			p.EvictGroup(g.Key)
		}
		if g.AtomicGroup != "" {
			atomicExpected[g.AtomicGroup]++
		}
		jobCh <- g
	}
	close(jobCh)
	if supersededCount > 0 {
		s.mu.Lock()
		s.progress[agent] = Progress{Indexed: supersededCount, Discovered: discoveredCount, OldestIndexedAt: existingOldest}
		s.mu.Unlock()
	}

	type parsedItem struct {
		ownerID         string
		atomicGroup     string
		files           []string
		protectedOwners []string
		parseSeq        uint64
		res             ParseResult
		err             error
		superseded      bool
	}
	resultsCh := make(chan parsedItem, s.coldW*4)

	workerCount := min(s.coldW, max(1, len(groups)))
	var parseWG sync.WaitGroup
	defer parseWG.Wait()
	for range workerCount {
		parseWG.Go(func() {
			sr := NewStreamReader()
			defer sr.Close()
			for g := range jobCh {
				if ctx.Err() != nil {
					return
				}
				if s.isGroupSuperseded(agent, g, discoverSeq) {
					select {
					case resultsCh <- parsedItem{ownerID: g.OwnerID, atomicGroup: g.AtomicGroup, files: g.Files, protectedOwners: g.ProtectedOwners, parseSeq: discoverSeq, superseded: true}:
					case <-ctx.Done():
						return
					}
					continue
				}
				res, parseErr := p.ParseGroup(ctx, g, &ParseContext{
					Reader:           sr,
					Hot:              false,
					NeedSnapshots:    needSnap,
					Force:            mode == ModeReconcile,
					DeferCacheCommit: true,
				})
				select {
				case resultsCh <- parsedItem{ownerID: g.OwnerID, atomicGroup: g.AtomicGroup, files: g.Files, protectedOwners: g.ProtectedOwners, parseSeq: discoverSeq, res: res, err: parseErr}:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		parseWG.Wait()
		close(resultsCh)
	}()

	var batch []writeJob
	failedPlaceholders := make(map[string]bool)
	indexed := supersededCount
	oldest := existingOldest
	extraOrphans := maps.Clone(disc.OrphanReasons)
	if extraOrphans == nil {
		extraOrphans = make(map[string]string)
	}
	var lastFlush = time.Now()

	markBatchFailed := func(jobs []writeJob) {
		for _, j := range jobs {
			for _, oldID := range j.removedOwners {
				if oldID != "" {
					protectedOwners[oldID] = true
				}
			}
			if j.ownerID != "" && insertedPlaceholders[j.ownerID] {
				failedPlaceholders[j.ownerID] = true
			}
		}
	}

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		flushed := slices.Clone(batch)
		batch = batch[:0]
		if useWriterLoop {
			dones := make([]chan error, len(flushed))
			for i := range flushed {
				dones[i] = make(chan error, 1)
				flushed[i].done = dones[i]
			}
			select {
			case s.coldWriteCh <- flushed:
			case <-ctx.Done():
				markBatchFailed(flushed)
				return ctx.Err()
			}
			var batchErr error
			for i, d := range dones {
				select {
				case err := <-d:
					if err != nil {
						if batchErr == nil {
							batchErr = err
						}
						markBatchFailed(flushed[i : i+1])
					}
				case <-ctx.Done():
					markBatchFailed(flushed[i:])
					return ctx.Err()
				}
			}
			if batchErr != nil {
				return batchErr
			}
		} else {
			if err := s.commitJobs(ctx, flushed); err != nil {
				markBatchFailed(flushed)
				return err
			}
		}
		lastFlush = time.Now()
		return nil
	}

	protectItem := func(item parsedItem) {
		if item.ownerID != "" {
			protectedOwners[item.ownerID] = true
			if insertedPlaceholders[item.ownerID] {
				failedPlaceholders[item.ownerID] = true
			}
		}
		if item.res.OwnerID != "" {
			protectedOwners[item.res.OwnerID] = true
		}
		for _, id := range item.protectedOwners {
			if id != "" {
				protectedOwners[id] = true
			}
		}
		for _, id := range item.res.ProtectedOwners {
			if id != "" {
				protectedOwners[id] = true
			}
		}
	}

	acceptItem := func(item parsedItem) (writeJob, bool) {
		indexed++
		if item.res.OwnerID != "" {
			discoveredOwners[item.res.OwnerID] = true
		}
		if item.res.Write != nil {
			if item.res.Write.OwnerID != "" {
				discoveredOwners[item.res.Write.OwnerID] = true
			}
			if t := item.res.Write.LastMessageTime; !t.IsZero() && (oldest.IsZero() || t.Before(oldest)) {
				oldest = t
			}
		}
		s.mu.Lock()
		s.progress[agent] = Progress{Indexed: indexed, Discovered: discoveredCount, OldestIndexedAt: oldest}
		s.mu.Unlock()
		if item.res.Unchanged {
			return writeJob{}, false
		}
		if item.res.Write == nil && len(item.res.RemovedOwners) == 0 {
			return writeJob{}, false
		}
		ownerID := item.ownerID
		if item.res.Write != nil && item.res.Write.OwnerID != "" {
			ownerID = item.res.Write.OwnerID
		}
		return writeJob{
			agent:         agent,
			ownerID:       ownerID,
			atomicGroup:   item.atomicGroup,
			parseSeq:      item.parseSeq,
			files:         item.files,
			write:         item.res.Write,
			pendingMedia:  item.res.PendingMedia,
			removedOwners: item.res.RemovedOwners,
			onCommitted:   item.res.OnCommitted,
		}, true
	}

	atomicReceived := make(map[string]int)
	atomicItems := make(map[string][]parsedItem)
	var firstErr error
	for item := range resultsCh {
		if item.atomicGroup != "" {
			ag := item.atomicGroup
			atomicReceived[ag]++
			if item.superseded {
				blockedAtomic[ag] = true
				protectItem(item)
			} else if item.err != nil {
				blockedAtomic[ag] = true
				protectItem(item)
				xlog.WithError(s.logger.Warn().Str("event", "group_parse_failed").Str("agent", agent), item.err).Msg("Group parse failed; retaining old projection")
			} else {
				maps.Copy(extraOrphans, item.res.OrphanReasons)
				if item.res.Blocked {
					blockedAtomic[ag] = true
					protectItem(item)
				} else {
					atomicItems[ag] = append(atomicItems[ag], item)
				}
			}
			if atomicReceived[ag] == atomicExpected[ag] {
				buffered := atomicItems[ag]
				delete(atomicItems, ag)
				if blockedAtomic[ag] {
					for _, bi := range buffered {
						protectItem(bi)
					}
				} else {
					var agJobs []writeJob
					for _, bi := range buffered {
						if job, ok := acceptItem(bi); ok {
							agJobs = append(agJobs, job)
						}
					}
					if len(agJobs) > 0 {
						if len(batch) > 0 && len(batch)+len(agJobs) > coldBatchMaxSessions {
							if err := flush(); err != nil && firstErr == nil {
								firstErr = err
							}
						}
						batch = append(batch, agJobs...)
						if len(batch) >= coldBatchMaxSessions || time.Since(lastFlush) >= coldBatchMaxWait {
							if err := flush(); err != nil && firstErr == nil {
								firstErr = err
							}
						}
					}
				}
			}
			continue
		}
		if item.superseded {
			indexed++
			s.mu.Lock()
			s.progress[agent] = Progress{Indexed: indexed, Discovered: discoveredCount, OldestIndexedAt: oldest}
			s.mu.Unlock()
			continue
		}
		if item.err != nil {
			protectItem(item)
			xlog.WithError(s.logger.Warn().Str("event", "group_parse_failed").Str("agent", agent), item.err).Msg("Group parse failed; retaining old projection")
			continue
		}
		maps.Copy(extraOrphans, item.res.OrphanReasons)
		if item.res.Blocked {
			if item.res.OwnerID != "" {
				discoveredOwners[item.res.OwnerID] = true
			}
			protectItem(item)
			continue
		}
		if job, ok := acceptItem(item); ok {
			batch = append(batch, job)
			if len(batch) >= coldBatchMaxSessions || time.Since(lastFlush) >= coldBatchMaxWait {
				if err := flush(); err != nil && firstErr == nil {
					firstErr = err
				}
			}
		}
	}
	for _, buffered := range atomicItems {
		for _, bi := range buffered {
			protectItem(bi)
		}
	}
	if err := flush(); err != nil && firstErr == nil {
		firstErr = err
	}
	s.recordOrphans(agent, extraOrphans)

	if len(failedPlaceholders) > 0 && ctx.Err() == nil {
		s.commitMu.Lock()
		var cleanupPlaceholders []string
		for id := range failedPlaceholders {
			if s.ownerCommitted[agent+"\x00"+id] <= discoverSeq {
				cleanupPlaceholders = append(cleanupPlaceholders, id)
			}
		}
		if len(cleanupPlaceholders) > 0 {
			_ = s.store.DeleteOwners(ctx, cleanupPlaceholders, nil)
		}
		s.commitMu.Unlock()
	}

	if len(disc.UnreadableDirs) == 0 && ctx.Err() == nil {
		s.commitMu.Lock()
		var disappeared []string
		for _, id := range existingOwners {
			if !discoveredOwners[id] && !protectedOwners[id] && s.ownerCommitted[agent+"\x00"+id] <= discoverSeq {
				disappeared = append(disappeared, id)
			}
		}
		if len(disappeared) > 0 {
			if err := s.store.DeleteOwners(ctx, disappeared, nil); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		s.commitMu.Unlock()
	}

	s.refreshOldestIndexedAt(ctx, agent)

	if firstErr == nil && ctx.Err() == nil && s.sink != nil {
		if err := s.sink.CompletePass(ctx, agent, passToken, true); err != nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Scheduler) refreshOldestIndexedAt(ctx context.Context, agent string) {
	if ctx.Err() != nil {
		return
	}
	dbOldest, err := s.store.OldestIndexedAt(ctx)
	if err != nil {
		return
	}
	s.mu.Lock()
	cur := s.progress[agent]
	cur.OldestIndexedAt = dbOldest
	s.progress[agent] = cur
	s.mu.Unlock()
}

func (s *Scheduler) providerByAgent(agent string) Provider {
	for _, p := range s.providers {
		if p.Agent() == agent {
			return p
		}
	}
	return nil
}
