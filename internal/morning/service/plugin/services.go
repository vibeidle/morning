package plugin

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/childprocess"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	servicesPerPackage         = 8
	defaultServiceBackoff      = time.Second
	defaultServiceMaxBackoff   = 30 * time.Second
	defaultServiceStableWindow = time.Minute
	defaultServiceMaxCrashes   = 5
	maxServiceFailureBytes     = 512

	serviceSupervisedEnv = "MORNING_SERVICE_SUPERVISED"
	channelAddressEnv    = "MORNING_CHANNEL_ADDRESS"
)

type execStartServiceInput struct {
	Name string            `json:"name"`
	Argv []string          `json:"argv"`
	Env  map[string]string `json:"env"`
	Cwd  string            `json:"cwd"`
}

type managedService struct {
	pkg            string
	name           string
	argv           []string
	env            map[string]string
	cwd            string
	directory      string
	approvedDigest string
	desiredState   string
	phase          string
	failure        string
	restartCount   int
	startedAt      *time.Time
	updatedAt      time.Time
	digestMismatch bool

	cancel         context.CancelFunc
	done           chan struct{}
	firstReadyOnce sync.Once
	firstReady     chan struct{}
}

func (svc *managedService) markFirstReady() {
	if svc == nil || svc.firstReady == nil {
		return
	}
	svc.firstReadyOnce.Do(func() { close(svc.firstReady) })
}

func (svc *managedService) isActivePhaseLocked() bool {
	return svc.phase == model.PluginServicePhaseStarting ||
		svc.phase == model.PluginServicePhaseRunning ||
		svc.phase == model.PluginServicePhaseRestarting
}

func (svc *managedService) snapshotLocked() model.PluginServiceStatus {
	var startedCopy *time.Time
	if svc.startedAt != nil {
		t := *svc.startedAt
		startedCopy = &t
	}
	return model.PluginServiceStatus{
		Package:        svc.pkg,
		Name:           svc.name,
		Argv:           slices.Clone(svc.argv),
		Cwd:            svc.cwd,
		DesiredState:   svc.desiredState,
		Phase:          svc.phase,
		Failure:        svc.failure,
		RestartCount:   svc.restartCount,
		StartedAt:      startedCopy,
		UpdatedAt:      svc.updatedAt,
		DigestMismatch: svc.digestMismatch,
	}
}

// SetChannelSocketAddress configures the callback used to read the active local Channel socket address
// when launching supervised plugin services.
func (s *Service) SetChannelSocketAddress(fn func() string) {
	s.mu.Lock()
	s.channelSocketAddr = fn
	s.mu.Unlock()
}

func (s *Service) currentChannelSocketAddress() string {
	s.mu.Lock()
	fn := s.channelSocketAddr
	s.mu.Unlock()
	if fn == nil {
		return ""
	}
	return strings.TrimSpace(fn())
}

func (s *Service) serviceBackoffDuration() time.Duration {
	if s.serviceBackoff > 0 {
		return s.serviceBackoff
	}
	return defaultServiceBackoff
}

func (s *Service) serviceMaxBackoffDuration() time.Duration {
	if s.serviceMaxBackoff > 0 {
		return s.serviceMaxBackoff
	}
	return defaultServiceMaxBackoff
}

func (s *Service) serviceStableWindowDuration() time.Duration {
	if s.serviceStableWindow > 0 {
		return s.serviceStableWindow
	}
	return defaultServiceStableWindow
}

func (s *Service) serviceMaxCrashesCount() int {
	if s.serviceMaxCrashes > 0 {
		return s.serviceMaxCrashes
	}
	return defaultServiceMaxCrashes
}

func isServiceReservedEnvKey(key string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(key, pluginDataDirEnv) ||
			strings.EqualFold(key, serviceSupervisedEnv) ||
			strings.EqualFold(key, channelAddressEnv)
	}
	return key == pluginDataDirEnv || key == serviceSupervisedEnv || key == channelAddressEnv
}

// serviceEnvironment layers inherited env, offline defaults, caller env, and host-owned overrides.
// Caller env can never override MORNING_PLUGIN_DATA_DIR, MORNING_SERVICE_SUPERVISED, or MORNING_CHANNEL_ADDRESS.
func serviceEnvironment(inherited []string, dataDir, channelAddr string, explicit map[string]string) []string {
	env := make([]string, 0, len(inherited)+len(jobDefaultEnv)+len(explicit)+3)
	for _, entry := range inherited {
		if key, _, ok := strings.Cut(entry, "="); ok && isServiceReservedEnvKey(key) {
			continue
		}
		env = append(env, entry)
	}
	for _, key := range slices.Sorted(maps.Keys(jobDefaultEnv)) {
		if _, ok := explicit[key]; !ok {
			env = append(env, key+"="+jobDefaultEnv[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(explicit)) {
		if isServiceReservedEnvKey(key) {
			continue
		}
		env = append(env, key+"="+explicit[key])
	}
	if dataDir != "" {
		env = append(env, pluginDataDirEnv+"="+dataDir)
	}
	env = append(env, serviceSupervisedEnv+"=1")
	if channelAddr != "" {
		env = append(env, channelAddressEnv+"="+channelAddr)
	}
	return env
}

func decodeServiceRow(row model.PluginService) ([]string, map[string]string, error) {
	argv, err := row.ArgvJSON.Decode[[]string]()
	if err != nil {
		return nil, nil, err
	}
	var env map[string]string
	if !row.EnvJSON.IsSQLNull() {
		env, err = row.EnvJSON.Decode[map[string]string]()
		if err != nil {
			return nil, nil, err
		}
	}
	return argv, env, nil
}

func encodeServiceSpec(argv []string, env map[string]string) (sqltype.JSON, sqltype.JSON, error) {
	argvJSON, err := sqltype.EncodeJSON(argv)
	if err != nil {
		return sqltype.JSON{}, sqltype.JSON{}, err
	}
	var envJSON sqltype.JSON
	if len(env) > 0 {
		envJSON, err = sqltype.EncodeJSON(env)
		if err != nil {
			return sqltype.JSON{}, sqltype.JSON{}, err
		}
	}
	return argvJSON, envJSON, nil
}

func sameServiceEnv(left, right map[string]string) bool {
	if len(left) == 0 && len(right) == 0 {
		return true
	}
	return maps.Equal(left, right)
}

func truncateUTF8(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	end := limit
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}

// extractServiceFailure extracts the last structured JSON {"code","message"} diagnostic from stderr,
// falling back to the last non-empty stderr line (truncated to <=512B) or exit code summary.
func extractServiceFailure(rawStderr string, exitCode *int, startErr error) string {
	if startErr != nil {
		return truncateUTF8("Failed to start service: "+strings.TrimSpace(startErr.Error()), maxServiceFailureBytes)
	}
	lines := strings.Split(strings.ReplaceAll(rawStderr, "\r\n", "\n"), "\n")
	lastNonEmpty := ""
	for _, line := range slices.Backward(lines) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if lastNonEmpty == "" {
			lastNonEmpty = trimmed
		}
		if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
			var parsed struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(trimmed), &parsed) == nil && parsed.Code != "" && parsed.Message != "" {
				return truncateUTF8(parsed.Code+": "+parsed.Message, maxServiceFailureBytes)
			}
		}
	}
	if lastNonEmpty != "" {
		return truncateUTF8(lastNonEmpty, maxServiceFailureBytes)
	}
	if exitCode != nil {
		return fmt.Sprintf("Service exited with code %d", *exitCode)
	}
	return "Service exited unexpectedly"
}

func (s *Service) publishServiceChanged(ctx context.Context, pkg string) {
	if s.publisher == nil {
		return
	}
	now := s.nowTime()
	payload := model.PluginChanged{Name: pkg, Enabled: true}
	vis := model.PluginVisibilityAdmin
	if s.store != nil {
		if row, err := s.packageRow(context.WithoutCancel(ctx), pkg); err == nil {
			payload.Enabled = row.Enabled
			payload.Digest = row.Digest
			if m, mErr := row.Manifest.Decode[model.PluginManifest](); mErr == nil {
				vis = row.EffectiveVisibility(m)
			}
		}
	}
	s.publishChanged(ctx, payload, vis, now)
}

func (s *Service) startService(ctx context.Context, scope execScope, in execStartServiceInput) (model.PluginServiceStatus, error) {
	if s.store == nil {
		return model.PluginServiceStatus{}, errors.ErrUnavailable.New("Plugin store is unavailable")
	}
	if !id.ValidPackageName(scope.name) || !id.ValidSemantic(in.Name) {
		return model.PluginServiceStatus{}, errors.ErrInvalidArgument.New("Invalid plugin service name")
	}
	if _, err := s.pluginDataDir(scope.name); err != nil {
		return model.PluginServiceStatus{}, err
	}
	argv := slices.Clone(in.Argv)
	env := maps.Clone(in.Env)

	releasePkg, err := s.acquirePackageLock(ctx, scope.name)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	released := false
	unlockPkg := func() {
		if !released {
			released = true
			releasePkg()
		}
	}
	defer unlockPkg()

	if err := context.Cause(ctx); err != nil {
		return model.PluginServiceStatus{}, err
	}
	pkgRow, err := s.packageRow(ctx, scope.name)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	if pkgRow.Builtin {
		return model.PluginServiceStatus{}, errors.ErrPermissionDenied.New("Built-in plugins cannot run managed services")
	}
	if !pkgRow.Enabled {
		return model.PluginServiceStatus{}, errors.ErrUnavailable.New("Plugin is disabled")
	}
	b, diskDigest, err := s.readBundleWithDigest(pkgRow)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	if !b.Manifest.HasPermission(model.PluginPermExec) {
		return model.PluginServiceStatus{}, errors.ErrPermissionDenied.New(`Plugin must declare "exec" in permissions`)
	}
	var handlers map[string]model.PluginUIServerHandler
	if b.Manifest.HasServer() {
		if res, bErr := bundleBackend(ctx, b); bErr == nil {
			handlers = res.serverHandlers
		}
	}
	if err := s.checkCapabilitiesApproved(pkgRow, b, diskDigest, handlers); err != nil {
		return model.PluginServiceStatus{}, err
	}
	approvedDigest := cmp.Or(diskDigest, scope.digest, pkgRow.Digest)
	pkgDir := cmp.Or(s.packageDirectory(pkgRow), scope.directory)

	s.mu.Lock()
	if err := context.Cause(ctx); err != nil {
		s.mu.Unlock()
		return model.PluginServiceStatus{}, err
	}
	if s.closed || s.updating[scope.name] != nil {
		s.mu.Unlock()
		return model.PluginServiceStatus{}, errors.ErrUnavailable
	}
	if existing := s.services[scope.name][in.Name]; existing != nil &&
		existing.isActivePhaseLocked() &&
		!existing.digestMismatch &&
		existing.desiredState == model.PluginServiceDesiredRunning &&
		existing.approvedDigest == approvedDigest &&
		existing.cwd == in.Cwd &&
		slices.Equal(existing.argv, argv) &&
		sameServiceEnv(existing.env, env) {
		snap := existing.snapshotLocked()
		s.mu.Unlock()
		return snap, nil
	}
	s.mu.Unlock()

	argvJSON, envJSON, err := encodeServiceSpec(argv, env)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	now := sqltype.NormalizeTime(s.nowTime().UTC())
	err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		persisted, pErr := tx.PluginPackage(scope.name)
		if pErr != nil {
			return pErr
		}
		if persisted.Builtin {
			return errors.ErrPermissionDenied.New("Built-in plugins cannot run managed services")
		}
		if !persisted.Enabled {
			return errors.ErrUnavailable.New("Plugin is disabled")
		}
		_, lookupErr := tx.PluginService(scope.name, in.Name)
		if errors.Is(lookupErr, errors.ErrNotFound) {
			count, cErr := tx.CountPluginServices(scope.name)
			if cErr != nil {
				return cErr
			}
			if count >= servicesPerPackage {
				return errors.ErrResourceExhausted.New("Too many managed services for this plugin")
			}
		} else if lookupErr != nil {
			return lookupErr
		}
		return tx.SavePluginService(model.PluginService{
			Package:        scope.name,
			Name:           in.Name,
			ArgvJSON:       argvJSON,
			EnvJSON:        envJSON,
			Cwd:            in.Cwd,
			DesiredState:   model.PluginServiceDesiredRunning,
			ApprovedDigest: approvedDigest,
			CreatedAt:      now,
			UpdatedAt:      now,
		})
	})
	if err != nil {
		return model.PluginServiceStatus{}, err
	}

	svc, err := s.launchManagedService(ctx, scope.name, pkgDir, in.Name, argv, env, in.Cwd, approvedDigest, now)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	unlockPkg()
	select {
	case <-svc.firstReady:
	case <-ctx.Done():
		return model.PluginServiceStatus{}, context.Cause(ctx)
	}
	s.mu.Lock()
	snap := svc.snapshotLocked()
	s.mu.Unlock()
	s.publishServiceChanged(ctx, scope.name)
	return snap, nil
}

func (s *Service) launchManagedService(
	ctx context.Context,
	pkg, directory, name string,
	argv []string,
	env map[string]string,
	cwd, approvedDigest string,
	updatedAt time.Time,
) (*managedService, error) {
	lifetime, cancel := context.WithCancel(context.Background())
	svc := &managedService{
		pkg:            pkg,
		name:           name,
		argv:           slices.Clone(argv),
		env:            maps.Clone(env),
		cwd:            cwd,
		directory:      directory,
		approvedDigest: approvedDigest,
		desiredState:   model.PluginServiceDesiredRunning,
		phase:          model.PluginServicePhaseStarting,
		updatedAt:      updatedAt,
		cancel:         cancel,
		done:           make(chan struct{}),
		firstReady:     make(chan struct{}),
	}

	s.mu.Lock()
	if err := context.Cause(ctx); err != nil {
		s.mu.Unlock()
		cancel()
		return nil, err
	}
	if s.closed || s.updating[pkg] != nil {
		s.mu.Unlock()
		cancel()
		return nil, errors.ErrUnavailable
	}
	var prevDone <-chan struct{}
	if s.services == nil {
		s.services = map[string]map[string]*managedService{}
	}
	if s.services[pkg] == nil {
		s.services[pkg] = map[string]*managedService{}
	}
	if old := s.services[pkg][name]; old != nil {
		if old.cancel != nil {
			old.cancel()
		}
		prevDone = old.done
	}
	s.services[pkg][name] = svc
	s.mu.Unlock()

	go s.superviseService(lifetime, svc, prevDone)
	return svc, nil
}

func (s *Service) superviseService(ctx context.Context, svc *managedService, prevDone <-chan struct{}) {
	defer func() {
		svc.markFirstReady()
		close(svc.done)
	}()
	if prevDone != nil {
		<-prevDone
	}
	if ctx.Err() != nil {
		s.mu.Lock()
		svc.phase = model.PluginServicePhaseStopped
		svc.startedAt = nil
		svc.updatedAt = s.nowTime().UTC()
		s.mu.Unlock()
		return
	}

	baseBackoff := s.serviceBackoffDuration()
	maxBackoff := s.serviceMaxBackoffDuration()
	stableWindow := s.serviceStableWindowDuration()
	maxCrashes := s.serviceMaxCrashesCount()
	delay := baseBackoff

	for crashes := 0; ; {
		startedAt, failure, stopSupervision, digestMismatch := s.runServiceAttempt(ctx, svc)
		if ctx.Err() != nil {
			s.mu.Lock()
			svc.phase = model.PluginServicePhaseStopped
			svc.startedAt = nil
			svc.updatedAt = s.nowTime().UTC()
			s.mu.Unlock()
			return
		}
		if stopSupervision {
			s.mu.Lock()
			svc.phase = model.PluginServicePhaseStopped
			svc.startedAt = nil
			svc.updatedAt = s.nowTime().UTC()
			if digestMismatch {
				svc.digestMismatch = true
			}
			s.mu.Unlock()
			s.publishServiceChanged(context.Background(), svc.pkg)
			return
		}
		if !startedAt.IsZero() && s.nowTime().Sub(startedAt) >= stableWindow {
			crashes = 0
			delay = baseBackoff
		}
		crashes++
		now := s.nowTime().UTC()
		if crashes >= maxCrashes {
			s.mu.Lock()
			svc.restartCount++
			svc.phase = model.PluginServicePhaseFailed
			svc.failure = failure
			svc.startedAt = nil
			svc.updatedAt = now
			s.mu.Unlock()
			s.RecordLog(svc.pkg, model.PluginLogEntry{
				Source:  "service",
				Level:   "error",
				Frame:   svc.name,
				Message: fmt.Sprintf("Service stopped after %d consecutive failures: %s", crashes, failure),
			})
			s.publishServiceChanged(context.Background(), svc.pkg)
			return
		}
		s.mu.Lock()
		svc.restartCount++
		svc.phase = model.PluginServicePhaseRestarting
		svc.failure = failure
		svc.startedAt = nil
		svc.updatedAt = now
		s.mu.Unlock()
		s.publishServiceChanged(context.Background(), svc.pkg)

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			s.mu.Lock()
			svc.phase = model.PluginServicePhaseStopped
			svc.startedAt = nil
			svc.updatedAt = s.nowTime().UTC()
			s.mu.Unlock()
			return
		case <-timer.C:
		}
		delay = min(delay*2, maxBackoff)
		s.mu.Lock()
		svc.phase = model.PluginServicePhaseStarting
		svc.updatedAt = s.nowTime().UTC()
		s.mu.Unlock()
	}
}

func (s *Service) verifyServiceRunnable(ctx context.Context, svc *managedService) (bool, bool, string) {
	if s.store == nil {
		return false, false, ""
	}
	pkgRow, err := s.packageRow(ctx, svc.pkg)
	if err != nil || pkgRow.Builtin || !pkgRow.Enabled {
		return false, false, ""
	}
	b, diskDigest, readErr := s.readBundleWithDigest(pkgRow)
	if readErr != nil {
		return false, errors.Is(readErr, errBundleDigestMismatch), ""
	}
	if !b.Manifest.HasPermission(model.PluginPermExec) {
		return false, false, ""
	}
	var handlers map[string]model.PluginUIServerHandler
	if b.Manifest.HasServer() {
		if res, bErr := bundleBackend(ctx, b); bErr == nil {
			handlers = res.serverHandlers
		}
	}
	s.mu.Lock()
	approvedDigest := svc.approvedDigest
	s.mu.Unlock()

	if !s.autoApproveEnabled() {
		if err := s.checkCapabilitiesApproved(pkgRow, b, diskDigest, handlers); err != nil {
			return false, true, ""
		}
		if approvedDigest == "" || diskDigest == "" || approvedDigest != diskDigest {
			return false, true, ""
		}
	} else if diskDigest != "" && approvedDigest != diskDigest {
		now := sqltype.NormalizeTime(s.nowTime().UTC())
		if err := s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
			return tx.RefreshRunningPluginServicesDigest(svc.pkg, diskDigest, now)
		}); err != nil {
			return false, false, ""
		}
		s.mu.Lock()
		svc.approvedDigest = diskDigest
		svc.updatedAt = now
		s.mu.Unlock()
	}
	return true, false, s.packageDirectory(pkgRow)
}

func (s *Service) runServiceAttempt(ctx context.Context, svc *managedService) (time.Time, string, bool, bool) {
	if ctx.Err() != nil {
		svc.markFirstReady()
		return time.Time{}, "", true, false
	}
	runnable, mismatch, pkgDir := s.verifyServiceRunnable(ctx, svc)
	if !runnable {
		svc.markFirstReady()
		return time.Time{}, "", true, mismatch
	}
	dataDir, err := s.pluginDataDir(svc.pkg)
	if err != nil {
		failure := extractServiceFailure("", nil, err)
		s.RecordLog(svc.pkg, model.PluginLogEntry{
			Source:  "service",
			Level:   "error",
			Frame:   svc.name,
			Message: failure,
		})
		svc.markFirstReady()
		return time.Time{}, failure, false, false
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		failure := extractServiceFailure("", nil, err)
		s.RecordLog(svc.pkg, model.PluginLogEntry{
			Source:  "service",
			Level:   "error",
			Frame:   svc.name,
			Message: failure,
		})
		svc.markFirstReady()
		return time.Time{}, failure, false, false
	}

	cmd := exec.Command(svc.argv[0], svc.argv[1:]...)
	cmd.Dir = cmp.Or(pkgDir, svc.directory)
	if filepath.IsAbs(svc.cwd) {
		cmd.Dir = svc.cwd
	} else if svc.cwd != "" {
		cmd.Dir = filepath.Join(cmd.Dir, svc.cwd)
	}
	cmd.Env = serviceEnvironment(os.Environ(), dataDir, s.currentChannelSocketAddress(), svc.env)
	cmd.Stdin = stdinR
	cmd.WaitDelay = jobOutputDrain
	var stderr outputTail
	cmd.Stderr = &stderr

	if err := childprocess.Start(cmd); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		failure := extractServiceFailure("", nil, err)
		s.RecordLog(svc.pkg, model.PluginLogEntry{
			Source:  "service",
			Level:   "error",
			Frame:   svc.name,
			Message: failure,
		})
		svc.markFirstReady()
		return time.Time{}, failure, false, false
	}
	_ = stdinR.Close()

	started := s.nowTime().UTC()
	s.mu.Lock()
	wasRestart := svc.restartCount > 0
	svc.directory = cmp.Or(pkgDir, svc.directory)
	svc.phase = model.PluginServicePhaseRunning
	svc.failure = ""
	svc.digestMismatch = false
	svc.startedAt = &started
	svc.updatedAt = started
	s.mu.Unlock()
	svc.markFirstReady()
	if wasRestart {
		s.publishServiceChanged(context.Background(), svc.pkg)
	}

	var closeStdinOnce sync.Once
	closeStdin := func() {
		closeStdinOnce.Do(func() { _ = stdinW.Close() })
	}
	defer closeStdin()

	eofGrace := s.jobGrace / 2
	signalGrace := s.jobGrace - eofGrace
	stopCh := make(chan struct{})
	attemptDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			closeStdin()
			if eofGrace > 0 {
				timer := time.NewTimer(eofGrace)
				select {
				case <-attemptDone:
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			close(stopCh)
		case <-attemptDone:
		}
	}()

	_, _ = childprocess.Wait(cmd, stopCh, signalGrace)
	close(attemptDone)
	closeStdin()

	if ctx.Err() != nil {
		return started, "", false, false
	}
	var exitCode *int
	if cmd.ProcessState != nil {
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			exitCode = &code
		}
	}
	rawStderr, _ := stderr.snapshot()
	failure := extractServiceFailure(rawStderr, exitCode, nil)
	s.RecordLog(svc.pkg, model.PluginLogEntry{
		Source:  "service",
		Level:   "error",
		Frame:   svc.name,
		Message: failure,
	})
	return started, failure, false, false
}

func (s *Service) stopService(ctx context.Context, pkg, name string) (model.PluginServiceStatus, error) {
	if s.store == nil {
		return model.PluginServiceStatus{}, errors.ErrUnavailable.New("Plugin store is unavailable")
	}
	if !id.ValidPackageName(pkg) || !id.ValidSemantic(name) {
		return model.PluginServiceStatus{}, errors.ErrInvalidArgument.New("Invalid plugin service name")
	}
	releasePkg, err := s.acquirePackageLock(ctx, pkg)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	released := false
	unlockPkg := func() {
		if !released {
			released = true
			releasePkg()
		}
	}
	defer unlockPkg()

	row, err := s.store.PluginService(ctx, pkg, name)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	now := sqltype.NormalizeTime(s.nowTime().UTC())
	if err := s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		_, err := tx.SetPluginServiceDesiredState(pkg, name, model.PluginServiceDesiredStopped, "", now)
		return err
	}); err != nil {
		return model.PluginServiceStatus{}, err
	}

	s.mu.Lock()
	var done <-chan struct{}
	svc := s.services[pkg][name]
	if svc != nil {
		svc.desiredState = model.PluginServiceDesiredStopped
		svc.digestMismatch = false
		if svc.cancel != nil {
			svc.cancel()
		}
		done = svc.done
	}
	s.mu.Unlock()
	unlockPkg()

	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return model.PluginServiceStatus{}, context.Cause(ctx)
		}
	}

	argv, _, decErr := decodeServiceRow(row)
	if decErr != nil {
		argv = []string{}
	}
	var status model.PluginServiceStatus
	s.mu.Lock()
	if cur := s.services[pkg][name]; cur != nil {
		cur.desiredState = model.PluginServiceDesiredStopped
		cur.phase = model.PluginServicePhaseStopped
		cur.digestMismatch = false
		cur.startedAt = nil
		cur.updatedAt = now
		status = cur.snapshotLocked()
	} else {
		status = model.PluginServiceStatus{
			Package:      row.Package,
			Name:         row.Name,
			Argv:         argv,
			Cwd:          row.Cwd,
			DesiredState: model.PluginServiceDesiredStopped,
			Phase:        model.PluginServicePhaseStopped,
			UpdatedAt:    now,
		}
	}
	s.mu.Unlock()

	s.publishServiceChanged(ctx, pkg)
	return status, nil
}

// ListServices returns all persisted and live managed services across all installed packages (administrator only),
// omitting environment variables.
func (s *Service) ListServices(ctx context.Context) ([]model.PluginServiceStatus, error) {
	if _, err := s.manager(ctx); err != nil {
		return nil, err
	}
	return s.listServices(ctx, "")
}

// StopService stops one managed service and persists desired_state = "stopped" (administrator only).
func (s *Service) StopService(ctx context.Context, pkg, name string) (model.PluginServiceStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, s.jobGrace+jobOutputDrain+time.Second)
	defer cancel()
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	return s.stopService(ctx, pkg, name)
}

// RestartService verifies enablement, exec permission, and capability approval, refreshes approved_digest,
// sets desired_state = "running", resets crash counters, and restarts the service (administrator only).
func (s *Service) RestartService(ctx context.Context, pkg, name string) (model.PluginServiceStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, s.jobGrace+jobOutputDrain+time.Second)
	defer cancel()
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	if s.store == nil {
		return model.PluginServiceStatus{}, errors.ErrUnavailable.New("Plugin store is unavailable")
	}
	if !id.ValidPackageName(pkg) || !id.ValidSemantic(name) {
		return model.PluginServiceStatus{}, errors.ErrInvalidArgument.New("Invalid plugin service name")
	}
	initialPkg, err := s.packageRow(ctx, pkg)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	if initialPkg.Builtin {
		return model.PluginServiceStatus{}, errors.ErrPermissionDenied.New("Built-in plugins cannot run managed services")
	}
	if !initialPkg.Enabled {
		return model.PluginServiceStatus{}, errors.ErrUnavailable.New("Plugin is disabled")
	}
	if _, err := s.store.PluginService(ctx, pkg, name); err != nil {
		return model.PluginServiceStatus{}, err
	}
	if _, err := s.pluginDataDir(pkg); err != nil {
		return model.PluginServiceStatus{}, err
	}

	releasePkg, err := s.acquirePackageLock(ctx, pkg)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	released := false
	unlockPkg := func() {
		if !released {
			released = true
			releasePkg()
		}
	}
	defer unlockPkg()

	if err := context.Cause(ctx); err != nil {
		return model.PluginServiceStatus{}, err
	}
	pkgRow, err := s.packageRow(ctx, pkg)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	if pkgRow.Builtin {
		return model.PluginServiceStatus{}, errors.ErrPermissionDenied.New("Built-in plugins cannot run managed services")
	}
	if !pkgRow.Enabled {
		return model.PluginServiceStatus{}, errors.ErrUnavailable.New("Plugin is disabled")
	}
	if pkgRow.Epoch != initialPkg.Epoch {
		return model.PluginServiceStatus{}, errors.ErrConflict.New("Plugin lifecycle changed during restart")
	}
	b, diskDigest, err := s.readBundleWithDigest(pkgRow)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	if !b.Manifest.HasPermission(model.PluginPermExec) {
		return model.PluginServiceStatus{}, errors.ErrPermissionDenied.New(`Plugin must declare "exec" in permissions`)
	}
	var handlers map[string]model.PluginUIServerHandler
	if b.Manifest.HasServer() {
		if res, bErr := bundleBackend(ctx, b); bErr == nil {
			handlers = res.serverHandlers
		}
	}
	if err := s.checkCapabilitiesApproved(pkgRow, b, diskDigest, handlers); err != nil {
		return model.PluginServiceStatus{}, err
	}

	now := sqltype.NormalizeTime(s.nowTime().UTC())
	var latestSvc model.PluginService
	var argv []string
	var env map[string]string
	if err := s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		persisted, pErr := tx.PluginPackage(pkg)
		if pErr != nil {
			return pErr
		}
		if persisted.Builtin {
			return errors.ErrPermissionDenied.New("Built-in plugins cannot run managed services")
		}
		if !persisted.Enabled {
			return errors.ErrUnavailable.New("Plugin is disabled")
		}
		if persisted.Epoch != initialPkg.Epoch {
			return errors.ErrConflict.New("Plugin lifecycle changed during restart")
		}
		row, rErr := tx.PluginService(pkg, name)
		if rErr != nil {
			return rErr
		}
		decArgv, decEnv, decErr := decodeServiceRow(row)
		if decErr != nil {
			return decErr
		}
		found, err := tx.SetPluginServiceDesiredState(pkg, name, model.PluginServiceDesiredRunning, diskDigest, now)
		if err != nil {
			return err
		}
		if !found {
			return errors.ErrNotFound.New("Plugin service not found")
		}
		latestSvc = row
		argv = decArgv
		env = decEnv
		return nil
	}); err != nil {
		return model.PluginServiceStatus{}, err
	}

	svc, err := s.launchManagedService(ctx, pkg, s.packageDirectory(pkgRow), name, argv, env, latestSvc.Cwd, diskDigest, now)
	if err != nil {
		return model.PluginServiceStatus{}, err
	}
	unlockPkg()
	select {
	case <-svc.firstReady:
	case <-ctx.Done():
		return model.PluginServiceStatus{}, context.Cause(ctx)
	}
	s.mu.Lock()
	snap := svc.snapshotLocked()
	s.mu.Unlock()
	s.publishServiceChanged(ctx, pkg)
	return snap, nil
}

type packageDigestCheck struct {
	checked    bool
	pkgDigest  string
	pkgEpoch   string
	diskDigest string
	mismatched bool
}

func (s *Service) inspectPackageDigestForServices(ctx context.Context, pkg string) packageDigestCheck {
	row, err := s.packageRow(ctx, pkg)
	if err != nil || row.Builtin {
		return packageDigestCheck{checked: true}
	}
	_, diskDigest, readErr := s.readBundleWithDigest(row)
	if errors.Is(readErr, errBundleDigestMismatch) {
		if latestRow, latestErr := s.packageRow(ctx, pkg); latestErr == nil && (latestRow.Digest != row.Digest || latestRow.Epoch != row.Epoch) {
			row = latestRow
			_, diskDigest, readErr = s.readBundleWithDigest(row)
		}
	}
	if errors.Is(readErr, errBundleDigestMismatch) {
		return packageDigestCheck{
			checked:    true,
			pkgDigest:  row.Digest,
			pkgEpoch:   row.Epoch,
			mismatched: true,
		}
	}
	if readErr != nil {
		return packageDigestCheck{
			checked:   true,
			pkgDigest: row.Digest,
			pkgEpoch:  row.Epoch,
		}
	}
	return packageDigestCheck{
		checked:    true,
		pkgDigest:  row.Digest,
		pkgEpoch:   row.Epoch,
		diskDigest: diskDigest,
	}
}

func (s *Service) listServices(ctx context.Context, pkg string) ([]model.PluginServiceStatus, error) {
	if s.store == nil {
		return []model.PluginServiceStatus{}, nil
	}
	rows, err := s.store.PluginServices(ctx, pkg)
	if err != nil {
		return nil, err
	}
	type serviceKey struct{ pkg, name string }
	initialActive := make(map[serviceKey]*managedService, len(rows))
	s.mu.Lock()
	for _, row := range rows {
		if svc := s.services[row.Package][row.Name]; svc != nil && svc.isActivePhaseLocked() {
			initialActive[serviceKey{pkg: row.Package, name: row.Name}] = svc
		}
	}
	s.mu.Unlock()

	digestChecks := map[string]packageDigestCheck{}
	autoOK := s.autoApproveEnabled()
	type driftedService struct {
		pkg    string
		name   string
		target *managedService
		check  packageDigestCheck
	}
	var drifted []driftedService

	for _, row := range rows {
		check, seen := digestChecks[row.Package]
		if !seen {
			check = s.inspectPackageDigestForServices(ctx, row.Package)
			digestChecks[row.Package] = check
		}
		if autoOK || !check.checked {
			continue
		}
		target := initialActive[serviceKey{pkg: row.Package, name: row.Name}]
		if target == nil {
			continue
		}
		s.mu.Lock()
		cur := s.services[row.Package][row.Name]
		if cur == target && cur.isActivePhaseLocked() {
			if check.mismatched || (check.diskDigest != "" && cur.approvedDigest != "" && cur.approvedDigest != check.diskDigest) {
				drifted = append(drifted, driftedService{
					pkg:    row.Package,
					name:   row.Name,
					target: target,
					check:  check,
				})
			}
		}
		s.mu.Unlock()
	}
	for _, item := range drifted {
		s.stopServiceIfDrifted(ctx, item.pkg, item.name, item.target, item.check)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]model.PluginServiceStatus, 0, len(rows))
	for _, row := range rows {
		argv, _, decErr := decodeServiceRow(row)
		if decErr != nil {
			argv = []string{}
		}
		check := digestChecks[row.Package]
		svc := s.services[row.Package][row.Name]
		active := svc != nil && svc.isActivePhaseLocked()
		effectiveDesired := row.DesiredState
		effectiveApprovedDigest := row.ApprovedDigest
		if active {
			if svc.desiredState != "" {
				effectiveDesired = svc.desiredState
			}
			if svc.approvedDigest != "" {
				effectiveApprovedDigest = svc.approvedDigest
			}
		}
		desiredOrActive := effectiveDesired == model.PluginServiceDesiredRunning || active
		rowMismatch := !autoOK && desiredOrActive && (check.mismatched || (check.diskDigest != "" && effectiveApprovedDigest != "" && check.diskDigest != effectiveApprovedDigest))
		status := model.PluginServiceStatus{
			Package:        row.Package,
			Name:           row.Name,
			Argv:           argv,
			Cwd:            row.Cwd,
			DesiredState:   effectiveDesired,
			Phase:          model.PluginServicePhaseStopped,
			UpdatedAt:      row.UpdatedAt,
			DigestMismatch: rowMismatch,
		}
		if svc != nil {
			if active {
				if len(svc.argv) > 0 {
					status.Argv = slices.Clone(svc.argv)
				}
				status.Cwd = svc.cwd
			}
			status.Phase = svc.phase
			status.Failure = svc.failure
			status.RestartCount = svc.restartCount
			if svc.startedAt != nil {
				t := *svc.startedAt
				status.StartedAt = &t
			}
			if svc.updatedAt.After(status.UpdatedAt) {
				status.UpdatedAt = svc.updatedAt
			}
			status.DigestMismatch = rowMismatch || (desiredOrActive && svc.digestMismatch)
		}
		items = append(items, status)
	}
	slices.SortFunc(items, func(left, right model.PluginServiceStatus) int {
		return cmp.Or(cmp.Compare(left.Package, right.Package), cmp.Compare(left.Name, right.Name))
	})
	return items, nil
}

// StartManagedServices restores persisted desired_state = 'running' services on morning startup
// after ListenChannel and plugins.Initialize complete. Never blocks startup on invalid/unapproved packages.
func (s *Service) StartManagedServices(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	rows, err := s.store.PluginServices(ctx, "")
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("Failed to load plugin managed services on startup")
		return
	}
	byPkg := map[string][]model.PluginService{}
	for _, row := range rows {
		if row.DesiredState == model.PluginServiceDesiredRunning {
			byPkg[row.Package] = append(byPkg[row.Package], row)
		}
	}
	for _, pkg := range slices.Sorted(maps.Keys(byPkg)) {
		s.startManagedServicesForPackage(ctx, pkg, byPkg[pkg], true)
	}
}

func (s *Service) startManagedServicesForPackage(ctx context.Context, pkg string, rows []model.PluginService, allowAutoRefresh bool) {
	if len(rows) == 0 {
		return
	}
	pkgRow, err := s.packageRow(ctx, pkg)
	if err != nil || !pkgRow.Enabled || pkgRow.Builtin {
		return
	}
	b, diskDigest, readErr := s.readBundleWithDigest(pkgRow)
	if readErr != nil {
		if errors.Is(readErr, errBundleDigestMismatch) {
			s.recordStoppedMismatchServices(pkg, rows, true)
		}
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("plugin", pkg), readErr).Msg("Skipping managed services due to unreadable or modified plugin bundle")
		return
	}
	if !b.Manifest.HasPermission(model.PluginPermExec) {
		return
	}
	var handlers map[string]model.PluginUIServerHandler
	if b.Manifest.HasServer() {
		if res, bErr := bundleBackend(ctx, b); bErr == nil {
			handlers = res.serverHandlers
		}
	}

	autoOK := s.autoApproveEnabled()
	now := sqltype.NormalizeTime(s.nowTime().UTC())
	if autoOK && allowAutoRefresh {
		needsRefresh := false
		for _, svcRow := range rows {
			if svcRow.ApprovedDigest != diskDigest {
				needsRefresh = true
				break
			}
		}
		if needsRefresh {
			if err := s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
				return tx.RefreshRunningPluginServicesDigest(pkg, diskDigest, now)
			}); err != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("plugin", pkg), err).Msg("Failed to refresh approved digest for managed services")
				return
			}
			for i := range rows {
				rows[i].ApprovedDigest = diskDigest
				rows[i].UpdatedAt = now
			}
		}
	}

	capErr := s.checkCapabilitiesApproved(pkgRow, b, diskDigest, handlers)
	pkgDir := s.packageDirectory(pkgRow)
	var launched []*managedService
	for _, svcRow := range rows {
		if !autoOK && (capErr != nil || svcRow.ApprovedDigest == "" || svcRow.ApprovedDigest != diskDigest) {
			mismatch := svcRow.ApprovedDigest != diskDigest || errors.Is(capErr, ErrApprovalRequired)
			s.recordStoppedMismatchServices(pkg, []model.PluginService{svcRow}, mismatch)
			continue
		}
		argv, env, decErr := decodeServiceRow(svcRow)
		if decErr != nil {
			continue
		}
		svc, launchErr := s.launchManagedService(ctx, pkg, pkgDir, svcRow.Name, argv, env, svcRow.Cwd, diskDigest, now)
		if launchErr != nil {
			continue
		}
		launched = append(launched, svc)
	}
	for _, svc := range launched {
		select {
		case <-svc.firstReady:
		case <-ctx.Done():
			return
		}
	}
}

func (s *Service) recordStoppedMismatchServices(pkg string, rows []model.PluginService, mismatch bool) {
	now := s.nowTime().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.services == nil {
		s.services = map[string]map[string]*managedService{}
	}
	if s.services[pkg] == nil {
		s.services[pkg] = map[string]*managedService{}
	}
	for _, row := range rows {
		argv, env, _ := decodeServiceRow(row)
		if existing := s.services[pkg][row.Name]; existing != nil {
			existing.digestMismatch = existing.digestMismatch || mismatch
			existing.phase = model.PluginServicePhaseStopped
			existing.startedAt = nil
			existing.updatedAt = now
			continue
		}
		s.services[pkg][row.Name] = &managedService{
			pkg:            row.Package,
			name:           row.Name,
			argv:           argv,
			env:            env,
			cwd:            row.Cwd,
			approvedDigest: row.ApprovedDigest,
			desiredState:   row.DesiredState,
			phase:          model.PluginServicePhaseStopped,
			updatedAt:      now,
			digestMismatch: mismatch,
		}
	}
}

// resumeManagedServicesForPackage starts all desired_state = 'running' services of pkg whose approved_digest
// matches the current approved package digest (used after approved upgrades, Approve, version switches, or autoApprove).
func (s *Service) resumeManagedServicesForPackage(ctx context.Context, pkg string) {
	if s == nil || s.store == nil {
		return
	}
	rows, err := s.store.PluginServices(ctx, pkg)
	if err != nil {
		return
	}
	var running []model.PluginService
	for _, row := range rows {
		if row.DesiredState == model.PluginServiceDesiredRunning {
			running = append(running, row)
		}
	}
	if len(running) == 0 {
		return
	}
	s.startManagedServicesForPackage(ctx, pkg, running, true)
	s.publishServiceChanged(ctx, pkg)
}

// restoreManagedServicesAfterRollback restarts the previously running managed services of pkg
// without altering database rows after a failed update rolls back to the previous package version.
func (s *Service) restoreManagedServicesAfterRollback(ctx context.Context, pkg string, names []string) {
	if s == nil || s.store == nil || len(names) == 0 {
		return
	}
	wanted := make(map[string]bool, len(names))
	for _, n := range names {
		wanted[n] = true
	}
	rows, err := s.store.PluginServices(ctx, pkg)
	if err != nil {
		return
	}
	var toRestore []model.PluginService
	for _, row := range rows {
		if wanted[row.Name] && row.DesiredState == model.PluginServiceDesiredRunning {
			toRestore = append(toRestore, row)
		}
	}
	if len(toRestore) == 0 {
		return
	}
	s.startManagedServicesForPackage(ctx, pkg, toRestore, false)
	s.publishServiceChanged(ctx, pkg)
}

func (s *Service) stopPackageServicesLocked(pkg string, markDigestMismatch bool) ([]string, []<-chan struct{}) {
	var wasRunning []string
	var dones []<-chan struct{}
	for name, own := range s.services {
		if pkg != "" && name != pkg {
			continue
		}
		for _, svc := range own {
			if svc == nil {
				continue
			}
			active := svc.isActivePhaseLocked()
			if active {
				wasRunning = append(wasRunning, svc.name)
			}
			if markDigestMismatch && (active || svc.desiredState == model.PluginServiceDesiredRunning) {
				svc.digestMismatch = true
			}
			if svc.cancel != nil {
				svc.cancel()
			}
			if svc.done != nil {
				dones = append(dones, svc.done)
			}
		}
	}
	return wasRunning, dones
}

func (s *Service) markPackageServicesDesiredStoppedLocked(pkg string) {
	for _, svc := range s.services[pkg] {
		if svc != nil {
			svc.desiredState = model.PluginServiceDesiredStopped
			svc.digestMismatch = false
		}
	}
}

func (s *Service) clearPackageServicesLocked(pkg string) {
	delete(s.services, pkg)
}

func (s *Service) stopServiceIfDrifted(ctx context.Context, pkg, name string, target *managedService, check packageDigestCheck) {
	if check.pkgDigest != "" || check.pkgEpoch != "" {
		latestRow, err := s.packageRow(ctx, pkg)
		if err != nil {
			return
		}
		if latestRow.Digest != check.pkgDigest || latestRow.Epoch != check.pkgEpoch {
			return
		}
	}
	s.mu.Lock()
	svc := s.services[pkg][name]
	if svc == nil || (target != nil && svc != target) {
		s.mu.Unlock()
		return
	}
	stillDrifted := check.mismatched || (check.diskDigest != "" && svc.approvedDigest != "" && svc.approvedDigest != check.diskDigest)
	if !stillDrifted {
		s.mu.Unlock()
		return
	}
	wasRunning := svc.isActivePhaseLocked()
	if wasRunning || svc.desiredState == model.PluginServiceDesiredRunning {
		svc.digestMismatch = true
	}
	if svc.cancel != nil {
		svc.cancel()
	}
	done := svc.done
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
	if wasRunning {
		s.publishServiceChanged(ctx, pkg)
	}
}

func (s *Service) waitStoppedServicesOrRestore(ctx context.Context, pkg string, stoppedServices []string, svcDones []<-chan struct{}) error {
	for i, done := range svcDones {
		select {
		case <-done:
		case <-ctx.Done():
			if len(stoppedServices) > 0 {
				recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.jobGrace+jobOutputDrain+2*time.Second)
				defer cancel()
				for _, rem := range svcDones[i:] {
					select {
					case <-rem:
					case <-recoverCtx.Done():
					}
				}
				s.restoreManagedServicesAfterRollback(recoverCtx, pkg, stoppedServices)
			}
			return ctx.Err()
		}
	}
	return nil
}

// stopServicesOnDigestMismatch gracefully stops running managed services for pkg when an unapproved
// on-disk modification is detected, preserving DB approved_digest and marking digestMismatch=true.
func (s *Service) stopServicesOnDigestMismatch(ctx context.Context, pkg string) {
	s.mu.Lock()
	wasRunning, dones := s.stopPackageServicesLocked(pkg, true)
	s.mu.Unlock()
	for _, done := range dones {
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
	if len(wasRunning) > 0 {
		s.publishServiceChanged(ctx, pkg)
	}
}

// checkActiveServicesForDigestDrift scans packages with active managed services and stops any
// whose on-disk bundle digest drifted without approval.
func (s *Service) checkActiveServicesForDigestDrift(ctx context.Context) {
	if s == nil || s.store == nil || s.autoApproveEnabled() {
		return
	}
	s.mu.Lock()
	pkgs := make([]string, 0, len(s.services))
	for pkg, own := range s.services {
		for _, svc := range own {
			if svc != nil && svc.isActivePhaseLocked() {
				pkgs = append(pkgs, pkg)
				break
			}
		}
	}
	s.mu.Unlock()

	for _, pkg := range pkgs {
		if ctx.Err() != nil {
			return
		}
		type activeEntry struct {
			name   string
			target *managedService
		}
		var snapshot []activeEntry
		s.mu.Lock()
		for _, svc := range s.services[pkg] {
			if svc != nil && svc.isActivePhaseLocked() {
				snapshot = append(snapshot, activeEntry{name: svc.name, target: svc})
			}
		}
		s.mu.Unlock()
		if len(snapshot) == 0 {
			continue
		}
		check := s.inspectPackageDigestForServices(ctx, pkg)
		if !check.checked {
			continue
		}
		if check.mismatched {
			for _, entry := range snapshot {
				s.stopServiceIfDrifted(ctx, pkg, entry.name, entry.target, check)
			}
			continue
		}
		if check.diskDigest == "" {
			continue
		}
		for _, entry := range snapshot {
			s.mu.Lock()
			cur := s.services[pkg][entry.name]
			drifted := cur == entry.target && cur.isActivePhaseLocked() && cur.approvedDigest != "" && cur.approvedDigest != check.diskDigest
			s.mu.Unlock()
			if drifted {
				s.stopServiceIfDrifted(ctx, pkg, entry.name, entry.target, check)
			}
		}
	}
}
