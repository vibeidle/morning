package channel

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morningcli/identity"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	defaultWSLPollInterval = 15 * time.Second
	defaultWSLInspectTTL   = 60 * time.Second
	defaultWSLRetryAfter   = 60 * time.Second
	maxWSLAccountIDBytes   = 128
)

type cachedWSLDistro struct {
	info        wsl.DistroInfo
	inspectedAt time.Time
}

type wslStopOp struct {
	agent     string
	distro    string
	channelID base.ChannelID
}

type wslStartOp struct {
	agent     string
	distro    string
	channelID base.ChannelID
	accountID string
	uncRoot   string
}

// WSLInspector abstracts WSL distribution discovery and inspection for platform isolation and tests.
type WSLInspector interface {
	Available() bool
	ListRunning(ctx context.Context) ([]string, error)
	InspectDistro(ctx context.Context, distro string) (wsl.DistroInfo, error)
}

// WSLConfig configures parent-owned passive WSL collector supervision for LocalAgents.
type WSLConfig struct {
	Inspector    WSLInspector
	Command      func(ctx context.Context, agent, distro, accountID, uncRoot string) (LocalConfig, error)
	Hostname     func(ctx context.Context) (string, error)
	PollInterval time.Duration
	InspectTTL   time.Duration
	RetryAfter   time.Duration
	Now          func() time.Time
}

// WithWSL enables parent-owned WSL distribution polling and per-distro collector supervision.
func WithWSL(cfg WSLConfig) LocalAgentOption {
	return func(s *LocalAgents) {
		s.wslInspector = cfg.Inspector
		s.wslCommand = cfg.Command
		s.wslHostname = cfg.Hostname
		if cfg.PollInterval > 0 {
			s.wslPollInterval = cfg.PollInterval
		}
		if cfg.InspectTTL > 0 {
			s.wslInspectTTL = cfg.InspectTTL
		}
		if cfg.RetryAfter > 0 {
			s.wslRetryAfter = cfg.RetryAfter
		}
		if cfg.Now != nil {
			s.wslNow = cfg.Now
		}
	}
}

func (s *LocalAgents) startWSL() {
	if s.wslInspector == nil || s.wslCommand == nil {
		return
	}
	if s.wslPollInterval <= 0 {
		s.wslPollInterval = defaultWSLPollInterval
	}
	if s.wslInspectTTL <= 0 {
		s.wslInspectTTL = defaultWSLInspectTTL
	}
	if s.wslRetryAfter <= 0 {
		s.wslRetryAfter = defaultWSLRetryAfter
	}
	if s.wslNow == nil {
		s.wslNow = time.Now
	}
	if s.wslHostname == nil {
		s.wslHostname = identity.Hostname
	}
	s.syncWSL(s.wslCtx, nil)
	s.wslWG.Go(func() { s.runWSLPollLoop() })
}

func (s *LocalAgents) runWSLPollLoop() {
	ticker := time.NewTicker(s.wslPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.wslCtx.Done():
			return
		case <-ticker.C:
			s.syncWSL(s.wslCtx, nil)
		}
	}
}

func (s *LocalAgents) syncWSL(ctx context.Context, forceRefreshAgents map[string]bool) {
	if s.wslInspector == nil || s.wslCommand == nil || !s.wslInspector.Available() {
		return
	}
	s.wslSyncMu.Lock()
	defer s.wslSyncMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	running, err := s.wslInspector.ListRunning(ctx)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Str("event", "wsl_list_failed").Msg("Cannot list running WSL distributions; keeping current WSL collector state.")
		return
	}
	runningSet := make(map[string]bool, len(running))
	for _, distro := range running {
		if distro != "" {
			runningSet[distro] = true
		}
	}
	now := time.Now
	if s.wslNow != nil {
		now = s.wslNow
	}
	inspectTTL := s.wslInspectTTL
	if inspectTTL <= 0 {
		inspectTTL = defaultWSLInspectTTL
	}
	currentTime := now()

	s.mu.Lock()
	var toInspect []string
	for distro := range s.wslDistros {
		if !runningSet[distro] {
			delete(s.wslDistros, distro)
		}
	}
	for _, distro := range running {
		if distro == "" {
			continue
		}
		cached, ok := s.wslDistros[distro]
		needsInspect := !ok || currentTime.Sub(cached.inspectedAt) >= inspectTTL
		if !needsInspect && len(forceRefreshAgents) > 0 {
			for agent := range forceRefreshAgents {
				if wsl.SupportedAgent(agent) && cached.info.Roots[agent] == "" {
					needsInspect = true
					break
				}
			}
		}
		if needsInspect {
			toInspect = append(toInspect, distro)
		}
	}
	s.mu.Unlock()

	inspected := make(map[string]cachedWSLDistro, len(toInspect))
	for i, distro := range toInspect {
		if ctx.Err() != nil {
			return
		}
		if i > 0 {
			fresh, listErr := s.wslInspector.ListRunning(ctx)
			if listErr != nil {
				zerolog.Ctx(ctx).Warn().Str("event", "wsl_relist_failed").Msg("Cannot re-check running WSL distributions before inspection; deferring remaining inspections.")
				break
			}
			stillRunning := slices.Contains(fresh, distro)
			if !stillRunning {
				delete(runningSet, distro)
				continue
			}
		}
		info, err := s.wslInspector.InspectDistro(ctx, distro)
		if err != nil {
			zerolog.Ctx(ctx).Warn().Str("event", "wsl_inspect_failed").Str("distro", distro).Msg("Cannot inspect running WSL distribution; retrying on next poll.")
			continue
		}
		inspected[distro] = cachedWSLDistro{info: info, inspectedAt: now()}
	}

	host := ""
	if s.wslHostname != nil {
		if resolved, err := s.wslHostname(ctx); err == nil {
			host = resolved
		}
	}

	var toStop []wslStopOp
	var toStart []wslStartOp

	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	for distro := range s.wslDistros {
		if !runningSet[distro] {
			delete(s.wslDistros, distro)
		}
	}
	for distro, entry := range inspected {
		if runningSet[distro] {
			s.wslDistros[distro] = entry
		}
	}
	state, err := s.readSetting(ctx)
	if err != nil {
		s.mu.Unlock()
		return
	}
	if state.Agents == nil {
		state.Agents = make(map[string]model.LocalAgentEntry)
	}
	dirty := false
	for _, spec := range base.LocalAgentSpecs() {
		if !wsl.SupportedAgent(spec.Agent) {
			continue
		}
		entry := state.Agents[spec.Agent]
		if !entry.Enabled {
			for _, id := range s.collectWSLStopIDsLocked(spec.Agent, entry) {
				toStop = append(toStop, wslStopOp{agent: spec.Agent, channelID: id})
			}
			continue
		}
		if s.wslRunning[spec.Agent] == nil {
			s.wslRunning[spec.Agent] = make(map[string]base.ChannelID)
		}
		stoppedSeen := make(map[base.ChannelID]bool)
		for distro, chID := range s.wslRunning[spec.Agent] {
			if runningSet[distro] {
				continue
			}
			if chID != "" && !stoppedSeen[chID] {
				stoppedSeen[chID] = true
				toStop = append(toStop, wslStopOp{agent: spec.Agent, distro: distro, channelID: chID})
			}
		}
		for distro, chID := range entry.WSLChannels {
			if runningSet[distro] || chID == "" || stoppedSeen[chID] {
				continue
			}
			phase, _ := s.channels.LocalStatus(chID)
			if phase != "" && phase != "stopped" {
				stoppedSeen[chID] = true
				toStop = append(toStop, wslStopOp{agent: spec.Agent, distro: distro, channelID: chID})
			}
		}

		for _, distro := range running {
			if !runningSet[distro] {
				continue
			}
			cached, ok := s.wslDistros[distro]
			if !ok {
				continue
			}
			uncRoot := cached.info.Roots[spec.Agent]
			if uncRoot == "" {
				continue
			}
			if entry.WSLChannels == nil {
				entry.WSLChannels = make(map[string]base.ChannelID)
			}
			channelID := entry.WSLChannels[distro]
			var accountID string
			if channelID != "" {
				if row, err := s.channels.store.Channel(ctx, string(channelID)); err == nil {
					accountID = row.AccountID
				} else {
					channelID = ""
				}
			}
			if accountID == "" {
				accountID = buildWSLAccountID(cached.info.User, distro, host)
				if accountID == "" {
					continue
				}
			}
			if channelID == "" {
				row, err := s.channels.store.EnsureChannel(ctx, spec.ChannelType, accountID)
				if err != nil {
					zerolog.Ctx(ctx).Warn().Str("agent", spec.Agent).Str("distro", distro).Msg("Cannot ensure WSL Channel identity.")
					continue
				}
				s.assignDefaultName(ctx, row.ID, spec.Title+" (WSL: "+distro+")")
				channelID = row.ID
				entry.WSLChannels[distro] = channelID
				state.Agents[spec.Agent] = entry
				dirty = true
			}
			phase, failure := s.channels.LocalStatus(channelID)
			if phase == "starting" || phase == "online" || phase == "restarting" {
				s.wslRunning[spec.Agent][distro] = channelID
				delete(s.wslFailedAt, channelID)
				continue
			}
			if phase == "failed" && !forceRefreshAgents[spec.Agent] {
				if strings.Contains(strings.ToLower(failure), "socket path") {
					continue
				}
				now := time.Now()
				if s.wslNow != nil {
					now = s.wslNow()
				}
				retryAfter := s.wslRetryAfter
				if retryAfter <= 0 {
					retryAfter = defaultWSLRetryAfter
				}
				failedAt, recorded := s.wslFailedAt[channelID]
				if !recorded {
					s.wslFailedAt[channelID] = now
					continue
				}
				if now.Sub(failedAt) < retryAfter {
					continue
				}
				s.wslFailedAt[channelID] = now
			} else {
				delete(s.wslFailedAt, channelID)
			}
			if s.channels.SocketAddress() == "" {
				continue
			}
			toStart = append(toStart, wslStartOp{
				agent:     spec.Agent,
				distro:    distro,
				channelID: channelID,
				accountID: accountID,
				uncRoot:   uncRoot,
			})
		}
	}
	if dirty {
		if err := s.writeSetting(ctx, state); err != nil {
			zerolog.Ctx(ctx).Warn().Msg("Cannot persist WSL Channel mapping.")
		}
	}
	s.syncDisabledLocked(state)
	s.mu.Unlock()

	for _, op := range toStop {
		if err := s.channels.StopLocal(s.ctx, op.channelID); err != nil && !errors.Is(err, errors.ErrNotFound) {
			zerolog.Ctx(ctx).Warn().Str("agent", op.agent).Str("distro", op.distro).Msg("Failed to stop WSL collector.")
			continue
		}
		if op.distro != "" {
			s.mu.Lock()
			if s.wslRunning[op.agent][op.distro] == op.channelID {
				delete(s.wslRunning[op.agent], op.distro)
			}
			delete(s.wslFailedAt, op.channelID)
			s.mu.Unlock()
		}
	}

	for _, op := range toStart {
		if s.ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		stillEnabled := false
		if currentState, readErr := s.readSetting(ctx); readErr == nil {
			stillEnabled = currentState.Agents[op.agent].Enabled
		}
		s.mu.Unlock()
		if !stillEnabled {
			continue
		}
		cfg, err := s.wslCommand(ctx, op.agent, op.distro, op.accountID, op.uncRoot)
		if err != nil {
			zerolog.Ctx(ctx).Warn().Str("agent", op.agent).Str("distro", op.distro).Msg("Cannot build WSL collector command.")
			continue
		}
		if _, err := s.channels.StartLocal(s.ctx, cfg); err != nil && !errors.Is(err, errors.ErrConflict) {
			zerolog.Ctx(ctx).Warn().Str("agent", op.agent).Str("distro", op.distro).Msg("Cannot start WSL collector.")
			continue
		}
		s.mu.Lock()
		stillEnabledAfterStart := false
		if currentState, readErr := s.readSetting(ctx); readErr == nil {
			stillEnabledAfterStart = currentState.Agents[op.agent].Enabled
		}
		if stillEnabledAfterStart {
			if s.wslRunning[op.agent] == nil {
				s.wslRunning[op.agent] = make(map[string]base.ChannelID)
			}
			s.wslRunning[op.agent][op.distro] = op.channelID
		}
		s.mu.Unlock()
		if !stillEnabledAfterStart {
			_ = s.channels.StopLocal(s.ctx, op.channelID)
		}
	}
}

func (s *LocalAgents) collectAgentStopIDsLocked(agent string, entry model.LocalAgentEntry, nativePhase string) []base.ChannelID {
	var ids []base.ChannelID
	seen := make(map[base.ChannelID]bool)
	if entry.ChannelID != "" && nativePhase != "" {
		seen[entry.ChannelID] = true
		ids = append(ids, entry.ChannelID)
	}
	for _, id := range s.collectWSLStopIDsLocked(agent, entry) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *LocalAgents) collectWSLStopIDsLocked(agent string, entry model.LocalAgentEntry) []base.ChannelID {
	var ids []base.ChannelID
	seen := make(map[base.ChannelID]bool)
	for distro, chID := range s.wslRunning[agent] {
		if chID != "" && !seen[chID] {
			seen[chID] = true
			ids = append(ids, chID)
		}
		delete(s.wslRunning[agent], distro)
	}
	for _, chID := range entry.WSLChannels {
		if chID == "" || seen[chID] {
			continue
		}
		if phase, _ := s.channels.LocalStatus(chID); phase != "" && phase != "stopped" {
			seen[chID] = true
			ids = append(ids, chID)
		}
	}
	return ids
}

func (s *LocalAgents) wslFallbackRootsLocked() map[string]string {
	if len(s.wslDistros) == 0 {
		return nil
	}
	result := make(map[string]string)
	for _, distro := range slices.Sorted(maps.Keys(s.wslDistros)) {
		cached := s.wslDistros[distro]
		for agent, root := range cached.info.Roots {
			if wsl.SupportedAgent(agent) && root != "" && result[agent] == "" {
				result[agent] = root
			}
		}
	}
	return result
}

func buildWSLAccountID(linuxUser, distro, host string) string {
	sanitizedDistro := wsl.SanitizeDistro(distro)
	if sanitizedDistro == "" {
		return ""
	}
	user := sanitizeAccountToken(linuxUser)
	if user == "" {
		user = "wsl"
	}
	sanitizedHost := sanitizeAccountToken(host)
	if sanitizedHost == "" {
		sanitizedHost = "localhost"
	}
	accountID := user + "@" + sanitizedDistro + "." + sanitizedHost
	if len(accountID) > maxWSLAccountIDBytes {
		accountID = strings.TrimRight(accountID[:maxWSLAccountIDBytes], "-.")
	}
	return accountID
}

func sanitizeAccountToken(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for i := range len(value) {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}
