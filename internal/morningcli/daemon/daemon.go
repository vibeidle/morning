// Package daemon manages the local morning service, its lifecycle, and Unix socket requests.
package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	json "encoding/json/v2"
	stderrors "errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"gopkg.in/natefinch/lumberjack.v2"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/agentchannel"
	"github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/identity"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/agy"
	"github.com/vibeidle/morning/internal/morningcli/provider/claude"
	"github.com/vibeidle/morning/internal/morningcli/provider/codex"
	"github.com/vibeidle/morning/internal/morningcli/provider/pi"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
	channelpkg "github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// InternalCommand is the hidden entry point for background re-exec, not part of the user command interface.
	InternalCommand = "__daemon"
	// nonceEnv lets the parent confirm it is waiting for the daemon it started; it is not a credential.
	nonceEnv = "MORNING_AGENT_SESSION_DAEMON_NONCE"

	shutdownGrace  = 5 * time.Second
	childExitGrace = 5 * time.Second
	pollInterval   = 100 * time.Millisecond
	requestTimeout = 5 * time.Second

	logMaxSizeMiB = 10
	logMaxBackups = 3

	// startupLogScanBytes limits the log tail searched for startup failure records.
	startupLogScanBytes = 64 << 10

	// ServiceStartReadyTimeout bounds how long `morning server start` waits for readiness,
	// accommodating pre-migration backups and migrations on large databases.
	ServiceStartReadyTimeout = 10 * time.Minute
)

// startReadyTimeout, stopWaitTimeout, scanStopGrace, and verifyStopGrace are package defaults;
// they are variables so tests can shorten deadlines, while production values must not change at runtime.
var (
	startReadyTimeout = 25 * time.Second
	stopWaitTimeout   = 10 * time.Second
	// scanStopGrace bounds how long shutdown waits before logging slow scan exit.
	scanStopGrace = 10 * time.Second
	// verifyStopGrace bounds how long shutdown waits before logging slow platform verification exit.
	verifyStopGrace = childExitGrace
)

// storeCloseBarrier marks the window before index closure for TestClosingDaemonRetainsHomeLock; it stays nil in production.
var storeCloseBarrier func()

// reportIndex runs index progress reporting; TestRunWaitsForReportIndexAndVerifyBeforeStoreClose wraps it to verify shutdown ordering.
var reportIndex = agentchannel.ReportIndex

// verifyPlatform runs credential verification; TestRunWaitsForReportIndexAndVerifyBeforeStoreClose wraps it to verify shutdown ordering.
var verifyPlatform = func(ctx context.Context, client *platform.Client) (platform.VerifyState, string) {
	return client.Verify(ctx)
}

// Run runs the daemon in the foreground until ctx is canceled or stop is requested, using the same cleanup path for both.
// Neither the SDK connection nor the credential probe gates local readiness; the probe updates status.platform.
// When a supervised SDK connection ends, scanning and IPC stop too. Shutdown drains requests with its own
// deadline and cancels the SDK before closing its reader. Only the lock holder replaces or removes the socket,
// and it keeps the lock through socket and index cleanup, including on startup failure.
func Run(ctx context.Context, cfg config.Config) error {
	spec, ok := base.LookupLocalAgent(cfg.Agent)
	if !ok {
		return errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	localMode := os.Getenv("MORNING_CHANNEL_SUPERVISED") == "1"
	if localMode {
		if err := lowerPriority(); err != nil {
			return errors.ErrUnavailable.Wrap(err, "Cannot lower the Agent session process priority")
		}
	}
	home, err := config.ValidateHome(cfg.Home)
	if err != nil {
		return err
	}
	if err := validateSocketPath(home); err != nil {
		return err
	}
	logger, closeLog, err := openLogger(home)
	if err != nil {
		return err
	}
	defer closeLog()

	accountID, err := identity.Resolve(ctx, identity.System(), cfg.AccountID)
	if err != nil {
		return err
	}

	runDir := filepath.Join(home, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot create the run directory")
	}
	lock, err := acquireLock(filepath.Join(runDir, "lock"))
	if err != nil {
		return err
	}
	lockClosed := false
	releaseLock := func() {
		if lockClosed {
			return
		}
		lockClosed = true
		_ = lock.Close()
	}
	defer releaseLock()

	local, err := store.Open(ctx, home, accountID, logger, store.Options{Agent: cfg.Agent})
	if err != nil {
		return err
	}
	defer func() {
		if storeCloseBarrier != nil {
			storeCloseBarrier()
		}
		_ = local.Close()
	}()
	providers := singleProvider(cfg.Agent, local)
	wslDistro, err := validateAndResolveWSL(cfg.Agent, cfg.WSLDistro, providers)
	if err != nil {
		return err
	}
	var wslGate func(context.Context) error
	if wslDistro != "" {
		wslGate = wsl.RunningGate(wslDistro, wsl.ListRunning, 5*time.Second)
	}
	var scheduler *scan.Scheduler
	reader, err := query.Open(ctx, local, query.SourceReaders(providers), func(ctx context.Context, agent, ownerID string) error {
		return scheduler.RefreshSession(ctx, agent, ownerID)
	}, logger)
	if err != nil {
		return err
	}
	defer reader.Close()
	if wslGate != nil {
		reader.SetSourceGate(wslGate)
	}

	var platformClient *platform.Client
	if cfg.APIKey != "" {
		platformClient, err = platform.New(cfg.Server, cfg.APIKey)
		if err != nil {
			return err
		}
		defer platformClient.Close()
	}

	channelService, err := agentchannel.New(agentchannel.Options{
		Agent:     cfg.Agent,
		Home:      home,
		Server:    cfg.Server,
		APIKey:    cfg.APIKey,
		AccountID: accountID,
		Reader:    reader,
	})
	if err != nil {
		return err
	}
	publisher := agentchannel.NewPublisher(channelService)
	online := func() bool { return channelService.State().Phase == channelpkg.PhaseOnline }
	onlineAt := func() time.Time {
		state := channelService.State()
		if state.Phase != channelpkg.PhaseOnline {
			return time.Time{}
		}
		return state.ChangedAt
	}

	scanCtx, stopScan := context.WithCancel(context.Background())
	scanDone := make(chan struct{})
	sink := provider.NewSink(local, logger, online, onlineAt, publisher)
	scheduler = scan.NewScheduler(local, providers, sink, provider.NewMediaResolver(local), scan.RealClock{}, logger)
	if wslGate != nil {
		scheduler.SetSourceGate(wslGate)
		scheduler.SetSlowPollOnly(true)
	}
	agentNames := providerNames(providers)
	var scanWG sync.WaitGroup
	scanWG.Go(func() { reportIndex(scanCtx, channelService, scheduler, spec.Title) })
	scanWG.Go(func() { scheduler.Run(scanCtx) })
	go func() {
		scanWG.Wait()
		close(scanDone)
	}()
	defer func() {
		stopScan()
		waitForShutdown(scanDone, scanStopGrace, func() {
			logger.Warn().Str("event", "scan_shutdown_slow").Msg("Source scanning did not stop within the grace period; continuing to wait before closing storage")
		})
	}()

	listener, cleanupSocket, err := listenUnixSocket(SocketPath(home), func(err error) error {
		return errors.ErrInternal.Wrap(err, "Cannot listen on the daemon socket")
	})
	if err != nil {
		return err
	}
	defer cleanupSocket()

	nonce, _ := resolveNonce()
	server := &server{
		cfg:       cfg,
		home:      home,
		startedAt: time.Now().UTC(),
		nonce:     nonce,
		logger:    logger,
		stopping:  make(chan struct{}),
		store:     local,
		query:     reader,
		scanner:   scheduler,
		agents:    agentNames,
		channel:   channelService,
		platform:  platformClient,
	}
	serveErr, shutdownHTTP := serveUnixHTTP(listener, server.mux(), unixHTTPTimeouts{
		readHeader: 5 * time.Second,
		read:       30 * time.Second,
		write:      60 * time.Second,
		idle:       60 * time.Second,
	})

	channelCtx, stopChannel := context.WithCancel(logger.WithContext(context.Background()))
	channelDone := make(chan struct{})
	go func() {
		defer close(channelDone)
		if err := channelService.Run(channelCtx); err != nil {
			logger.Warn().Str("event", "channel_stopped").Str("errorCode", errors.Describe(err).Code).Msg("Channel connection stopped")
		}
	}()
	defer func() {
		stopChannel()
		select {
		case <-channelDone:
		case <-time.After(childExitGrace):
			logger.Warn().Str("event", "channel_shutdown_timeout").Msg("Channel shutdown did not finish in time")
		}
	}()

	if platformClient != nil {
		verifyCtx, cancelVerify := context.WithCancel(context.Background())
		verifyDone := make(chan struct{})
		go func() {
			defer close(verifyDone)
			state, detail := verifyPlatform(verifyCtx, platformClient)
			server.setPlatform(string(state), detail)
		}()
		defer func() {
			cancelVerify()
			waitForShutdown(verifyDone, verifyStopGrace, func() {
				logger.Warn().Str("event", "platform_verify_shutdown_slow").Msg("Platform verification did not stop within the grace period; continuing to wait before closing client and storage")
			})
		}()
	}

	logger.Info().
		Str("event", "daemon_ready").
		Str("home", home).
		Str("server", cfg.Server).
		Str("accountID", accountID).
		Msg("morning daemon is ready")

	var localDone <-chan struct{}
	if localMode {
		localDone = channelDone
	}
	var runErr error
	select {
	case <-ctx.Done():
	case <-server.stopping:
	case <-localDone:
	case err := <-serveErr:
		if !stderrors.Is(err, http.ErrServerClosed) {
			logger.Error().Str("event", "ipc_listener_stopped").Msg("The daemon IPC listener stopped unexpectedly")
			runErr = errors.ErrInternal.New("The daemon IPC listener stopped unexpectedly")
		}
	}

	_ = shutdownHTTP()
	logger.Info().Str("event", "daemon_stopped").Msg("morning daemon stopped")
	return runErr
}

// singleProvider instantiates the target local agent provider even when its source directory does not yet exist,
// so periodic discovery automatically indexes sessions after first use without requiring a restart.
func singleProvider(agent string, st *store.Store) []scan.Provider {
	switch agent {
	case base.LocalAgentClaude:
		if root := claude.DefaultRoot(); root != "" {
			return []scan.Provider{claude.NewAt(root, st)}
		}
	case base.LocalAgentCodex:
		if root := codex.DefaultRoot(); root != "" {
			return []scan.Provider{codex.NewAt(root, st)}
		}
	case base.LocalAgentPi:
		if root := pi.DefaultRoot(); root != "" {
			return []scan.Provider{pi.NewAt(root, st)}
		}
	case base.LocalAgentAntigravity:
		if len(agy.DefaultRoots()) > 0 {
			return []scan.Provider{agy.NewAt(nil, st)}
		}
	}
	return nil
}

func providerNames(providers []scan.Provider) []string {
	names := make([]string, 0, len(providers))
	for _, item := range providers {
		names = append(names, item.Agent())
	}
	return names
}

func validateAndResolveWSL(agent, configuredDistro string, providers []scan.Provider) (string, error) {
	paths := make([]string, 0, len(providers)*2)
	for _, source := range providers {
		if rooted, ok := source.(interface{ Root() string }); ok {
			if root := rooted.Root(); root != "" {
				paths = append(paths, root)
			}
		}
		if watched, ok := source.(interface{ WatchPaths() []string }); ok {
			for _, p := range watched.WatchPaths() {
				if p != "" {
					paths = append(paths, p)
				}
			}
		}
	}
	if !wsl.SupportedAgent(agent) {
		if configuredDistro != "" || slices.ContainsFunc(paths, wsl.IsUNCPath) {
			return "", errors.ErrInvalidArgument.Newf("Agent %q over WSL UNC paths is not supported", agent)
		}
		return "", nil
	}
	if configuredDistro != "" {
		if len(providers) == 0 || len(paths) == 0 {
			return "", errors.ErrInvalidArgument.Newf("WSL distribution %q requires a matching WSL UNC source path", configuredDistro)
		}
		for _, p := range paths {
			distro, ok := wsl.DistroFromUNCPath(p)
			if !ok || !strings.EqualFold(distro, configuredDistro) {
				return "", errors.ErrInvalidArgument.Newf("WSL distribution %q does not match provider source path", configuredDistro)
			}
		}
		return configuredDistro, nil
	}
	var detected string
	for _, p := range paths {
		distro, ok := wsl.DistroFromUNCPath(p)
		if !ok {
			continue
		}
		if detected != "" && !strings.EqualFold(detected, distro) {
			return "", errors.ErrInvalidArgument.New("Provider source paths span multiple WSL distributions")
		}
		detected = distro
	}
	return detected, nil
}

// waitForShutdown waits unconditionally for done to close, invoking onSlow once if waiting exceeds warnAfter.
func waitForShutdown(done <-chan struct{}, warnAfter time.Duration, onSlow func()) {
	timer := time.NewTimer(warnAfter)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
		onSlow()
		<-done
	}
}

// Start re-execs the internal entry point in the background and waits for local-ready; an existing healthy instance returns idempotently.
// The started result indicates whether this call launched a new process.
func Start(ctx context.Context, cfg config.Config) (*ipc.Status, bool, error) {
	if _, ok := base.LookupLocalAgent(cfg.Agent); !ok {
		return nil, false, errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	if _, err := config.ValidateHome(cfg.Home); err != nil {
		return nil, false, err
	}
	return StartProcess(ctx, cfg.Home, cfg.Root, startReadyTimeout, "agent-session", InternalCommand, "--agent", cfg.Agent)
}

// StartProcess launches this executable and uses the data directory's control socket to await readiness.
// readyTimeout covers readiness probes and status reads (defaulting to startReadyTimeout when non-positive).
// If another instance becomes ready first, StartProcess returns its status with started=false.
// Pass no credentials in args: the child reloads .env and the inherited environment, replacing stale HOME
// and nonce values. The child opens its own rotating JSON log rather than inheriting a log descriptor;
// the parent reads a safe startup failure summary there.
func StartProcess(ctx context.Context, home, root string, readyTimeout time.Duration, args ...string) (*ipc.Status, bool, error) {
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, false, err
	}
	if readyTimeout <= 0 {
		readyTimeout = startReadyTimeout
	}
	readyCtx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	status, err := Status(readyCtx, home)
	if err == nil {
		return status, false, nil
	}
	if !errors.Is(err, ErrNotRunning) {
		return nil, false, err
	}
	nonce, err := newNonce()
	if err != nil {
		return nil, false, errors.ErrInternal.Wrap(err, "Cannot generate a daemon start nonce")
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, false, errors.ErrInternal.Wrap(err, "Cannot resolve the current executable")
	}
	logPath := filepath.Join(home, "logs", "service.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return nil, false, errors.ErrInternal.Wrap(err, "Cannot create the log directory")
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, false, errors.ErrInternal.Wrap(err, "Cannot open the daemon log file")
	}
	if err := logFile.Close(); err != nil {
		return nil, false, errors.ErrInternal.Wrap(err, "Cannot close the daemon log file")
	}

	buildCmd := func() *exec.Cmd {
		cmd := exec.Command(executable, args...)
		cmd.Env = append(withoutEnv(os.Environ(), "MORNING_HOME", nonceEnv), "MORNING_HOME="+root, nonceEnv+"="+nonce)
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		detach(cmd)
		return cmd
	}
	cmd, err := startDetached(buildCmd)
	if err != nil {
		return nil, false, errStart.Wrap(err, "Cannot spawn the daemon process")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if health, err := probe(readyCtx, home); err == nil && health.Nonce == nonce {
			if status, err := Status(readyCtx, home); err == nil {
				return status, true, nil
			}
		}
		select {
		case <-ctx.Done():
			stopChild(cmd, done)
			return nil, false, ctx.Err()
		case <-readyCtx.Done():
			stopChild(cmd, done)
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			return nil, false, errors.ErrDeadlineExceeded.Newf("The daemon did not become ready within %s and was signaled to stop", readyTimeout)
		case <-done:
			if status, err := Status(readyCtx, home); err == nil {
				return status, false, nil
			}
			if detail := startupFailureDetail(logPath); detail != "" {
				return nil, false, errStart.New("The daemon exited before becoming ready: " + detail)
			}
			return nil, false, errStart.New("The daemon exited before becoming ready")
		case <-ticker.C:
		}
	}
}

// withoutEnv returns a copy of the environment without the specified key, preserving the remaining order.
func withoutEnv(env []string, keys ...string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		skip := slices.Contains(keys, key)
		if !skip {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

// stopChild waits for the daemon it launched to exit within a bounded time, without force-killing it.
func stopChild(cmd *exec.Cmd, done <-chan error) {
	if cmd.Process == nil {
		return
	}
	signalChild(cmd)
	select {
	case <-done:
	case <-time.After(childExitGrace):
	}
}

// Status queries a running daemon, returning ErrNotRunning when none is running.
func Status(ctx context.Context, home string) (*ipc.Status, error) {
	envelope, err := request(ctx, home, http.MethodGet, "/v1/status", nil)
	if err != nil {
		return nil, err
	}
	var status ipc.Status
	if err := unmarshalData(envelope, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// LocalRoute uses the instance socket directly so browsing does not require a collector or an API key.
func LocalRoute(ctx context.Context, root string, req route.Request) (*ipc.Envelope, error) {
	c := platform.NewLocal(filepath.Join(root, "run", "channel.sock"))
	defer c.Close()
	value, err := (&server{platform: c}).readChannelRoute(ctx, req)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &ipc.Envelope{Data: data}, nil
}

// Route passes a structured route to the daemon; unsupported routes return an unimplemented error.
func Route(ctx context.Context, home string, req route.Request) (*ipc.Envelope, error) {
	return request(ctx, home, http.MethodPost, "/v1/route", req)
}

// Stop asks the daemon to exit and waits for the target instance to finish cleanup and release the lock; false means it was already stopped.
// The initial probe, stop request and final wait share one 10-second deadline.
func Stop(ctx context.Context, home string) (bool, error) {
	stopCtx, cancel := context.WithTimeout(ctx, stopWaitTimeout)
	defer cancel()
	stopping, err := probe(stopCtx, home)
	if err != nil {
		if errors.Is(err, ErrNotRunning) {
			return awaitLockRelease(stopCtx, ctx, home)
		}
		return false, err
	}
	if _, err := request(stopCtx, home, http.MethodPost, "/v1/stop", nil); err != nil && !errors.Is(err, ErrNotRunning) {
		return true, err
	}
	for {
		if exited(stopCtx, home, stopping) {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-stopCtx.Done():
			return true, errors.ErrDeadlineExceeded.Newf("The daemon did not finish cleanup within %s; it was not killed", stopWaitTimeout)
		case <-time.After(pollInterval):
		}
	}
}

// awaitLockRelease handles the window where health probes fail while the old instance is still cleaning up: the listener is closed but flock remains held.
// Without an initial PID/nonce, it cannot identify a new instance or report that the old one stopped; only after lock release may it return already stopped.
func awaitLockRelease(stopCtx, parent context.Context, home string) (bool, error) {
	lockPath := filepath.Join(home, "run", "lock")
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if lockAvailable(lockPath) {
			return false, nil
		}
		select {
		case <-parent.Done():
			return false, parent.Err()
		case <-stopCtx.Done():
			return false, errors.ErrDeadlineExceeded.Newf("The daemon is still cleaning up after %s; it was not killed", stopWaitTimeout)
		case <-ticker.C:
		}
	}
}

// exited reports whether the stopped instance has finished cleanup and released its lock.
// The PID and per-start nonce distinguish a replacement, including a foreground instance, from the original exit target.
func exited(ctx context.Context, home string, initial *ipc.Health) bool {
	if current, err := probe(ctx, home); err == nil {
		return current.PID != initial.PID || current.Nonce != initial.Nonce
	}
	return lockAvailable(filepath.Join(home, "run", "lock"))
}

// prepareSocket cleans up a stale socket after locking, but does not delete it while a process still listens.
func prepareSocket(path string) error {
	info, err := os.Lstat(path)
	if stderrors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot inspect the daemon socket")
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errSocketState.New("The daemon socket path is occupied by a non-socket file")
	}
	conn, err := net.DialTimeout("unix", path, 500*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return errSocketState.New("Another process is listening on the daemon socket")
	}
	if err := os.Remove(path); err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot remove the stale daemon socket")
	}
	return nil
}

func socketPathLimit() int {
	if runtime.GOOS == "darwin" {
		return 104
	}
	return 108
}

// startupLogRecord is the public field subset of startup failure log records.
type startupLogRecord struct {
	Event   string `json:"event"`
	Message string `json:"message"`
	Detail  string `json:"detail"`
}

// startupFailureDetail reads the latest startup failure from the log tail for start to display when its child exits early.
func startupFailureDetail(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	offset := max(info.Size()-startupLogScanBytes, 0)
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(file, startupLogScanBytes))
	if err != nil {
		return ""
	}
	lines := bytes.Split(raw, []byte("\n"))
	for _, line := range slices.Backward(lines) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var record startupLogRecord
		if json.Unmarshal(line, &record) != nil || record.Event != "daemon_start_failed" {
			continue
		}
		if record.Detail == "" {
			return record.Message
		}
		return record.Message + ": " + record.Detail
	}
	return ""
}

// LogStartupFailure records startup failures through the daemon's zerolog/lumberjack pipeline,
// keeping background startup failures in the same JSON format as service logs; callers must provide a resolved HOME.
func LogStartupFailure(home string, err error) {
	report := errors.Describe(err)
	if report == nil {
		return
	}
	logger, closeLog, logErr := openLogger(home)
	if logErr != nil {
		return
	}
	defer closeLog()
	logger.Error().
		Str("event", "daemon_start_failed").
		Str("code", report.Code).
		Str("detail", report.Detail).
		Str("hint", report.Hint).
		Msg(report.Message)
}

// openLogger creates a zerolog JSON logger and precreates a 0644 file; rotation reuses the existing lumberjack dependency.
func openLogger(home string) (zerolog.Logger, func(), error) {
	dir := filepath.Join(home, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return zerolog.Nop(), func() {}, errors.ErrInternal.Wrap(err, "Cannot create the log directory")
	}
	path := filepath.Join(dir, "service.log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return zerolog.Nop(), func() {}, errors.ErrInternal.Wrap(err, "Cannot open the log file")
	}
	if err := file.Close(); err != nil {
		return zerolog.Nop(), func() {}, errors.ErrInternal.Wrap(err, "Cannot close the log file")
	}
	writer := &lumberjack.Logger{
		Filename:   path,
		MaxSize:    logMaxSizeMiB,
		MaxBackups: logMaxBackups,
		LocalTime:  true,
	}
	logger := zerolog.New(zerolog.SyncWriter(writer)).Level(zerolog.InfoLevel).With().Timestamp().Logger()
	return logger, func() { _ = writer.Close() }, nil
}

func newNonce() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
