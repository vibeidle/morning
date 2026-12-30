package channel

import (
	"context"
	json "encoding/json/v2"
	"sync"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
	"github.com/vibeidle/morning/pkg/errors"
)

const localAgentsSetting = "localAgents"

// LocalAgentSettings persists per-agent collector switches and the locked local account identity.
type LocalAgentSettings interface {
	Get(context.Context, string) (string, error)
	Set(context.Context, string, string, string) error
}

// LocalAgentOption customizes LocalAgents during construction.
type LocalAgentOption func(*LocalAgents)

// LocalAgents manages independent supervised collector children for each supported local coding agent.
type LocalAgents struct {
	mu              sync.Mutex
	ctx             context.Context
	channels        *Service
	settings        LocalAgentSettings
	command         func(context.Context, string, string) (LocalConfig, error)
	probe           func(string) (string, bool)
	supported       bool
	disabled        map[base.ChannelID]bool
	agentOps        map[string]*sync.Mutex
	wslSyncMu       sync.Mutex
	wslInspector    WSLInspector
	wslCommand      func(context.Context, string, string, string, string) (LocalConfig, error)
	wslHostname     func(context.Context) (string, error)
	wslPollInterval time.Duration
	wslInspectTTL   time.Duration
	wslRetryAfter   time.Duration
	wslNow          func() time.Time
	wslDistros      map[string]cachedWSLDistro
	wslRunning      map[string]map[string]base.ChannelID
	wslFailedAt     map[base.ChannelID]time.Time
	wslCtx          context.Context
	wslCancel       context.CancelFunc
	wslWG           sync.WaitGroup
}

// NewLocalAgents restores previously enabled local coding agent collectors in fixed display order.
// Reading or initializing never creates per-agent runtime directories for disabled agents.
func NewLocalAgents(
	ctx context.Context,
	channels *Service,
	settings LocalAgentSettings,
	command func(context.Context, string, string) (LocalConfig, error),
	probe func(string) (string, bool),
	opts ...LocalAgentOption,
) (*LocalAgents, error) {
	wslCtx, wslCancel := context.WithCancel(ctx)
	agentOps := make(map[string]*sync.Mutex)
	for _, spec := range base.LocalAgentSpecs() {
		agentOps[spec.Agent] = &sync.Mutex{}
	}
	s := &LocalAgents{
		ctx:         ctx,
		channels:    channels,
		settings:    settings,
		command:     command,
		probe:       probe,
		supported:   true,
		disabled:    make(map[base.ChannelID]bool),
		agentOps:    agentOps,
		wslDistros:  make(map[string]cachedWSLDistro),
		wslRunning:  make(map[string]map[string]base.ChannelID),
		wslFailedAt: make(map[base.ChannelID]time.Time),
		wslCtx:      wslCtx,
		wslCancel:   wslCancel,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	state, err := s.readSetting(ctx)
	if err != nil {
		wslCancel()
		return nil, err
	}
	s.syncDisabledLocked(state)
	disabledIDs := make([]base.ChannelID, 0, len(s.disabled))
	for id := range s.disabled {
		disabledIDs = append(disabledIDs, id)
	}
	s.channels.SetChannelDisabledChecker(s.IsChannelDisabled)
	s.channels.SetLocalAgentDeleter(s.DeleteManagedChannel)
	for _, id := range disabledIDs {
		s.channels.CancelOfflineTimer(id)
	}
	for _, spec := range base.LocalAgentSpecs() {
		entry := state.Agents[spec.Agent]
		if !entry.Enabled {
			continue
		}
		if _, err := s.setEnabled(ctx, spec.Agent, true, false); err != nil {
			if s.supported && errors.Is(err, errors.ErrUnavailable) && s.channels.SocketAddress() == "" {
				zerolog.Ctx(ctx).Warn().Str("agent", spec.Agent).Msg("Skipping local Agent auto-start because the Channel socket is unavailable.")
				continue
			}
			wslCancel()
			return nil, err
		}
	}
	s.startWSL()
	if s.channels.isStarted() {
		s.channels.StartOfflineMonitoring(ctx)
	}
	return s, nil
}

// Close stops background WSL lifecycle supervision and waits for its loop to exit.
func (s *LocalAgents) Close() {
	if s == nil {
		return
	}
	if s.wslCancel != nil {
		s.wslCancel()
	}
	s.wslWG.Wait()
}

// List returns status for all manageable local coding agents in fixed display order without creating directories.
func (s *LocalAgents) List(ctx context.Context) ([]model.LocalAgentStatus, error) {
	s.mu.Lock()
	state, err := s.readSetting(ctx)
	if err == nil {
		s.syncDisabledLocked(state)
	}
	wslRoots := s.wslFallbackRootsLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	specs := base.LocalAgentSpecs()
	items := make([]model.LocalAgentStatus, 0, len(specs))
	for _, spec := range specs {
		items = append(items, s.statusFor(spec, state.Agents[spec.Agent], wslRoots[spec.Agent]))
	}
	return items, nil
}

// SetEnabled persists consent for one local coding agent and starts or stops only its supervised child.
// Disabling waits for child exit and preserves both the Channel identity and indexed history on disk.
func (s *LocalAgents) SetEnabled(ctx context.Context, agent string, enabled bool) (model.LocalAgentStatus, error) {
	return s.setEnabled(ctx, agent, enabled, true)
}

func (s *LocalAgents) setEnabled(ctx context.Context, agent string, enabled, syncWSL bool) (model.LocalAgentStatus, error) {
	spec, ok := base.LookupLocalAgent(agent)
	if !ok {
		return model.LocalAgentStatus{}, errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	if enabled && !s.supported {
		return model.LocalAgentStatus{}, errors.ErrUnavailable.New("Local Agent collection is not supported on this platform.")
	}
	if opMu := s.agentOps[spec.Agent]; opMu != nil {
		opMu.Lock()
		defer opMu.Unlock()
	}
	s.mu.Lock()
	if err := s.ctx.Err(); err != nil {
		s.mu.Unlock()
		return model.LocalAgentStatus{}, err
	}
	state, err := s.readSetting(ctx)
	if err != nil {
		s.mu.Unlock()
		return model.LocalAgentStatus{}, err
	}
	if state.Agents == nil {
		state.Agents = make(map[string]model.LocalAgentEntry)
	}
	entry := state.Agents[spec.Agent]
	var cfg LocalConfig
	if enabled {
		account := state.AccountID
		if account == "" && entry.ChannelID != "" {
			row, err := s.channels.store.Channel(ctx, string(entry.ChannelID))
			if err != nil {
				s.mu.Unlock()
				return model.LocalAgentStatus{}, err
			}
			account = row.AccountID
		}
		cfg, err = s.command(ctx, spec.Agent, account)
		if err != nil {
			s.mu.Unlock()
			return model.LocalAgentStatus{}, err
		}
		if state.AccountID == "" {
			state.AccountID = cfg.Info.AccountID
		}
		if entry.ChannelID == "" {
			row, err := s.channels.store.EnsureChannel(ctx, cfg.Info.ChannelType, cfg.Info.AccountID)
			if err != nil {
				s.mu.Unlock()
				return model.LocalAgentStatus{}, err
			}
			s.assignDefaultName(ctx, row.ID, spec.Title)
			entry.ChannelID = row.ID
		}
	}
	entry.Enabled = enabled
	state.Agents[spec.Agent] = entry
	if err := s.writeSetting(ctx, state); err != nil {
		s.mu.Unlock()
		return model.LocalAgentStatus{}, err
	}
	s.syncDisabledLocked(state)
	phase, _ := s.channels.LocalStatus(entry.ChannelID)
	if !enabled {
		toStop := s.collectAgentStopIDsLocked(spec.Agent, entry, phase)
		disabledIDs := make([]base.ChannelID, 0, len(toStop)+1+len(entry.WSLChannels))
		disabledIDs = append(disabledIDs, toStop...)
		if entry.ChannelID != "" {
			disabledIDs = append(disabledIDs, entry.ChannelID)
		}
		for _, id := range entry.WSLChannels {
			if id != "" {
				disabledIDs = append(disabledIDs, id)
			}
		}
		wslRoot := s.wslFallbackRootsLocked()[spec.Agent]
		s.mu.Unlock()
		for _, id := range disabledIDs {
			s.channels.CancelOfflineTimer(id)
		}
		for _, id := range toStop {
			if err := s.channels.StopLocal(s.ctx, id); err != nil && !errors.Is(err, errors.ErrNotFound) {
				return model.LocalAgentStatus{}, err
			}
		}
		for _, id := range disabledIDs {
			s.channels.CancelOfflineTimer(id)
		}
		return s.statusFor(spec, entry, wslRoot), nil
	}
	shouldStartNative := phase != "starting" && phase != "online" && phase != "restarting"
	wslRoot := s.wslFallbackRootsLocked()[spec.Agent]
	s.mu.Unlock()
	if shouldStartNative {
		if _, err := s.channels.StartLocal(s.ctx, cfg); err != nil && !errors.Is(err, errors.ErrConflict) {
			return model.LocalAgentStatus{}, err
		}
	}
	if syncWSL && wsl.SupportedAgent(spec.Agent) {
		s.syncWSL(ctx, map[string]bool{spec.Agent: true})
		s.mu.Lock()
		if updated, err := s.readSetting(ctx); err == nil {
			entry = updated.Agents[spec.Agent]
		}
		wslRoot = s.wslFallbackRootsLocked()[spec.Agent]
		s.mu.Unlock()
	}
	return s.statusFor(spec, entry, wslRoot), nil
}

// IsChannelDisabled reports whether channelID belongs to a managed local agent that is currently disabled.
func (s *LocalAgents) IsChannelDisabled(id base.ChannelID) bool {
	if s == nil || id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disabled[id]
}

// DeleteManagedChannel serializes local Agent disablement, supervisor stop, DB deletion, and ChannelID detachment
// under the per-agent operation mutex so concurrent SetEnabled(true) cannot resurrect or bind to the deleted ID.
func (s *LocalAgents) DeleteManagedChannel(ctx context.Context, id base.ChannelID, deleteFn func(context.Context) error) error {
	if s == nil || id == "" {
		return deleteFn(ctx)
	}
	s.mu.Lock()
	state, err := s.readSetting(ctx)
	s.mu.Unlock()
	if err != nil {
		return errors.ErrConflict.Wrap(err, "Cannot read local Agent settings before deleting Channel.")
	}
	var targetAgent string
	for agent, entry := range state.Agents {
		if _, ok := base.LookupLocalAgent(agent); !ok {
			continue
		}
		if entry.ChannelID == id {
			targetAgent = agent
			break
		}
		for _, wslID := range entry.WSLChannels {
			if wslID == id {
				targetAgent = agent
				break
			}
		}
		if targetAgent != "" {
			break
		}
	}
	if targetAgent == "" {
		return deleteFn(ctx)
	}
	if opMu := s.agentOps[targetAgent]; opMu != nil {
		opMu.Lock()
		defer opMu.Unlock()
	}
	s.mu.Lock()
	if err := s.ctx.Err(); err != nil {
		s.mu.Unlock()
		return errors.ErrConflict.Wrap(err, "Local Agent supervisor is shutting down.")
	}
	state, err = s.readSetting(ctx)
	if err != nil {
		s.mu.Unlock()
		return errors.ErrConflict.Wrap(err, "Cannot read local Agent settings before deleting Channel.")
	}
	entry, ok := state.Agents[targetAgent]
	if !ok {
		s.mu.Unlock()
		return deleteFn(ctx)
	}
	matched := entry.ChannelID == id
	if !matched {
		for _, wslID := range entry.WSLChannels {
			if wslID == id {
				matched = true
				break
			}
		}
	}
	if !matched {
		s.mu.Unlock()
		return deleteFn(ctx)
	}
	if s.channels.IsOnline(id) {
		s.mu.Unlock()
		return errors.ErrConflict.New("Channel is online.")
	}
	wasEnabled := entry.Enabled
	nativePhase, _ := s.channels.LocalStatus(entry.ChannelID)
	var toStop []base.ChannelID
	if wasEnabled {
		toStop = s.collectAgentStopIDsLocked(targetAgent, entry, nativePhase)
	}
	if !wasEnabled {
		if phase, _ := s.channels.LocalStatus(id); phase != "" && phase != "stopped" {
			toStop = append(toStop, id)
		}
	}
	entry.Enabled = false
	if state.Agents == nil {
		state.Agents = make(map[string]model.LocalAgentEntry)
	}
	state.Agents[targetAgent] = entry
	if err := s.writeSetting(ctx, state); err != nil {
		s.mu.Unlock()
		return errors.ErrConflict.Wrap(err, "Cannot disable local Agent before deleting Channel.")
	}
	s.syncDisabledLocked(state)
	s.mu.Unlock()

	s.channels.CancelOfflineTimer(id)
	seen := make(map[base.ChannelID]bool, len(toStop))
	for _, stopID := range toStop {
		if stopID == "" || seen[stopID] {
			continue
		}
		seen[stopID] = true
		s.channels.CancelOfflineTimer(stopID)
		if err := s.channels.StopLocal(s.ctx, stopID); err != nil && !errors.Is(err, errors.ErrNotFound) {
			return errors.ErrConflict.Wrap(err, "Cannot stop local Agent supervisor for this Channel.")
		}
		s.channels.CancelOfflineTimer(stopID)
	}

	if err := deleteFn(ctx); err != nil {
		return err
	}

	unbindCtx := context.WithoutCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	updated, rErr := s.readSetting(unbindCtx)
	if rErr != nil {
		return rErr
	}
	if updated.Agents == nil {
		updated.Agents = make(map[string]model.LocalAgentEntry)
	}
	cur := updated.Agents[targetAgent]
	cur.Enabled = false
	if cur.ChannelID == id {
		cur.ChannelID = ""
	}
	for distro, wslID := range cur.WSLChannels {
		if wslID == id {
			delete(cur.WSLChannels, distro)
		}
	}
	updated.Agents[targetAgent] = cur
	if wErr := s.writeSetting(unbindCtx, updated); wErr != nil {
		return wErr
	}
	s.syncDisabledLocked(updated)
	return nil
}

func (s *LocalAgents) statusFor(spec base.LocalAgentSpec, entry model.LocalAgentEntry, wslRoot string) model.LocalAgentStatus {
	var sourcePath string
	var available bool
	if s.probe != nil {
		sourcePath, available = s.probe(spec.Agent)
	}
	if !available && wslRoot != "" {
		sourcePath = wslRoot
		available = true
	}
	phase, failure := s.channels.LocalStatus(entry.ChannelID)
	if phase == "" {
		phase = "stopped"
	}
	return model.LocalAgentStatus{
		Agent:        spec.Agent,
		ChannelType:  spec.ChannelType,
		Title:        spec.Title,
		Supported:    s.supported,
		Available:    available,
		SourcePath:   sourcePath,
		Enabled:      entry.Enabled,
		ChannelID:    entry.ChannelID,
		Online:       entry.ChannelID != "" && s.channels.IsOnline(entry.ChannelID),
		ProcessState: phase,
		ProcessError: failure,
	}
}

func (s *LocalAgents) assignDefaultName(ctx context.Context, id base.ChannelID, title string) {
	if title == "" {
		return
	}
	if _, err := s.channels.UpdateChannel(ctx, id, model.ChannelChanges{Name: &title}); err == nil {
		return
	}
	raw := string(id)
	suffix := raw
	if len(raw) > 6 {
		suffix = raw[len(raw)-6:]
	}
	fallback := title + " (" + suffix + ")"
	_, _ = s.channels.UpdateChannel(ctx, id, model.ChannelChanges{Name: &fallback})
}

func (s *LocalAgents) readSetting(ctx context.Context) (model.LocalAgentsSetting, error) {
	raw, err := s.settings.Get(ctx, localAgentsSetting)
	if errors.Is(err, errors.ErrNotFound) {
		return model.LocalAgentsSetting{}, nil
	}
	if err != nil {
		return model.LocalAgentsSetting{}, err
	}
	var state model.LocalAgentsSetting
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return state, errors.ErrInternal.Wrap(err, "Cannot read the local agents setting.")
	}
	return state, nil
}

func (s *LocalAgents) writeSetting(ctx context.Context, state model.LocalAgentsSetting) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.settings.Set(ctx, localAgentsSetting, string(raw), "Local agent Channels consent and identity")
}

func (s *LocalAgents) syncDisabledLocked(state model.LocalAgentsSetting) {
	clear(s.disabled)
	for agent, entry := range state.Agents {
		if _, ok := base.LookupLocalAgent(agent); !ok {
			continue
		}
		if !entry.Enabled {
			if entry.ChannelID != "" {
				s.disabled[entry.ChannelID] = true
			}
			for _, id := range entry.WSLChannels {
				if id != "" {
					s.disabled[id] = true
				}
			}
		}
	}
}
