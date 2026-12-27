package plugin

import (
	"cmp"
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/vibeidle/morning/internal/base/childprocess"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	jobOutputLimit = 64 << 10
	jobOutputDrain = time.Second
	jobRetention   = 10 * time.Minute
	jobsPerPackage = 16
	jobRunning     = "running"
	jobExited      = "exited"
	jobKilled      = "killed"
	jobStartFailed = "failed_to_start"
)

type execKey struct{}

type execScope struct {
	name, directory, digest string
	execAllowed             bool
}

type execStartInput struct {
	Argv           []string          `json:"argv"`
	Env            map[string]string `json:"env"`
	Stdin          string            `json:"stdin"`
	RedactStdin    bool              `json:"redactStdin"`
	RedactEnv      bool              `json:"redactEnv"`
	Cwd            string            `json:"cwd"`
	AllowBreakaway bool              `json:"allowBreakaway"`
}

type jobResult struct {
	Status    string `json:"status"`
	ExitCode  *int   `json:"exitCode,omitzero"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
}

type execJob struct {
	model.PluginJob
	stdout, stderr outputTail
	exitCode       *int
	stop           context.CancelFunc
	done           chan struct{}
	expiry         *time.Timer
}

const pluginDataDirEnv = "MORNING_PLUGIN_DATA_DIR"

// jobDefaultEnv keeps helper toolchains offline unless the calling function sets the variable itself:
// uv must not download Python interpreters and npm must not run package lifecycle scripts.
var jobDefaultEnv = map[string]string{"UV_PYTHON_DOWNLOADS": "never", "NPM_CONFIG_IGNORE_SCRIPTS": "true"}

func isPluginDataDirKey(key string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(key, pluginDataDirEnv)
	}
	return key == pluginDataDirEnv
}

// jobEnvironment layers the inherited environment, the offline defaults, the caller's explicit values,
// and the host-owned MORNING_PLUGIN_DATA_DIR; later entries win and caller explicit env cannot override MORNING_PLUGIN_DATA_DIR.
func jobEnvironment(inherited []string, dataDir string, explicit map[string]string) []string {
	env := make([]string, 0, len(inherited)+len(jobDefaultEnv)+len(explicit)+1)
	for _, entry := range inherited {
		if dataDir != "" {
			if key, _, ok := strings.Cut(entry, "="); ok && isPluginDataDirKey(key) {
				continue
			}
		}
		env = append(env, entry)
	}
	for _, key := range slices.Sorted(maps.Keys(jobDefaultEnv)) {
		if _, ok := explicit[key]; !ok {
			env = append(env, key+"="+jobDefaultEnv[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(explicit)) {
		if dataDir != "" && isPluginDataDirKey(key) {
			continue
		}
		env = append(env, key+"="+explicit[key])
	}
	if dataDir != "" {
		env = append(env, pluginDataDirEnv+"="+dataDir)
	}
	return env
}

func ensureRootDirNoSymlink(root *os.Root, rel string) error {
	info, err := root.Lstat(rel)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.ErrInvalidArgument.New("Plugin data path must be a regular directory")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if err := root.Mkdir(rel, 0o755); err != nil && !os.IsExist(err) {
		return err
	}
	info, err = root.Lstat(rel)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.ErrInvalidArgument.New("Plugin data path must be a regular directory")
	}
	return nil
}

func allowedRealHomePath(absHome, realHome string) bool {
	if realHome == absHome {
		return true
	}
	return runtime.GOOS == "darwin" && realHome == filepath.Join("/private", absHome)
}

func (s *Service) pluginDataDir(name string) (string, error) {
	if !id.ValidPackageName(name) {
		return "", errors.ErrInvalidArgument.New("Invalid plugin package name")
	}
	if s.directory == "" {
		return "", nil
	}
	absHome, err := filepath.Abs(filepath.Dir(s.directory))
	if err != nil {
		return "", err
	}
	homeInfo, err := os.Lstat(absHome)
	if err != nil {
		return "", err
	}
	if homeInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.ErrInvalidArgument.New("Plugin data path must not traverse symbolic links")
	}
	if !homeInfo.IsDir() {
		return "", errors.ErrInvalidArgument.New("Plugin data path must be a regular directory")
	}
	realHome, err := filepath.EvalSymlinks(absHome)
	if err != nil {
		return "", err
	}
	if !allowedRealHomePath(absHome, realHome) {
		return "", errors.ErrInvalidArgument.New("Plugin data path must not traverse symbolic links")
	}
	root, err := os.OpenRoot(realHome)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for _, rel := range []string{"data", filepath.Join("data", "plugins"), filepath.Join("data", "plugins", name)} {
		if err := ensureRootDirNoSymlink(root, rel); err != nil {
			return "", err
		}
	}
	return filepath.Join(realHome, "data", "plugins", name), nil
}

func (s *Service) startJob(ctx context.Context, scope execScope, in execStartInput) (string, error) {
	dataDir, err := s.pluginDataDir(scope.name)
	if err != nil {
		return "", err
	}
	cmd := exec.Command(in.Argv[0], in.Argv[1:]...)
	cmd.Dir = scope.directory
	if filepath.IsAbs(in.Cwd) {
		cmd.Dir = in.Cwd
	} else if in.Cwd != "" {
		cmd.Dir = filepath.Join(cmd.Dir, in.Cwd)
	}
	cmd.Env = jobEnvironment(cmd.Environ(), dataDir, in.Env)
	if in.Stdin != "" {
		cmd.Stdin = strings.NewReader(in.Stdin)
	}
	cmd.WaitDelay = jobOutputDrain
	lifetime, stop := context.WithCancel(context.Background())
	job := &execJob{ID: uuid.NewV7().String(), Package: scope.name, Argv: in.Argv, Status: jobRunning, stop: stop, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &job.stdout, &job.stderr

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := context.Cause(ctx); err != nil {
		stop()
		return "", err
	}
	if s.closed || s.updating[scope.name] != nil {
		stop()
		return "", errors.ErrUnavailable
	}
	running := 0
	for _, existing := range s.jobs[scope.name] {
		if existing.Status == jobRunning {
			running++
		}
	}
	if running >= jobsPerPackage {
		stop()
		return "", errors.ErrResourceExhausted.New("Too many running exec jobs for this plugin")
	}
	if s.jobs[scope.name] == nil {
		s.jobs[scope.name] = map[string]*execJob{}
	}
	job.StartedAt = time.Now().UTC()
	s.jobs[scope.name][job.ID] = job
	var startOpts []childprocess.Option
	if in.AllowBreakaway {
		startOpts = append(startOpts, childprocess.WithAllowBreakaway())
	}
	if err := childprocess.Start(cmd, startOpts...); err != nil {
		s.finishJob(job, jobStartFailed, nil)
		return job.ID, nil
	}
	go func() {
		killed, _ := childprocess.Wait(cmd, lifetime.Done(), s.jobGrace)
		status, code := jobExited, cmd.ProcessState.ExitCode()
		if killed {
			status = jobKilled
		}
		var exitCode *int
		if code >= 0 {
			exitCode = &code
		}
		s.mu.Lock()
		s.finishJob(job, status, exitCode)
		s.mu.Unlock()
	}()
	return job.ID, nil
}

func (s *Service) finishJob(job *execJob, status string, code *int) {
	job.Status, job.exitCode = status, code
	job.stop()
	close(job.done)
	if s.closed {
		return
	}
	job.expiry = time.AfterFunc(jobRetention, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.jobs[job.Package], job.ID)
		if len(s.jobs[job.Package]) == 0 {
			delete(s.jobs, job.Package)
		}
	})
}

func (s *Service) waitJob(ctx context.Context, pkg, id string, timeout <-chan time.Time) (jobResult, error) {
	s.mu.Lock()
	job := s.jobs[pkg][id]
	s.mu.Unlock()
	if job == nil {
		return jobResult{}, errors.ErrNotFound
	}
	select {
	case <-job.done:
	case <-timeout:
	case <-ctx.Done():
		return jobResult{}, context.Cause(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	stdout, outTruncated := job.stdout.snapshot()
	stderr, errTruncated := job.stderr.snapshot()
	return jobResult{Status: job.Status, ExitCode: job.exitCode, Stdout: stdout, Stderr: stderr, Truncated: outTruncated || errTruncated}, nil
}

func (s *Service) killJob(ctx context.Context, pkg, id string) (model.PluginJob, error) {
	s.mu.Lock()
	if err := context.Cause(ctx); err != nil {
		s.mu.Unlock()
		return model.PluginJob{}, err
	}
	job := s.jobs[pkg][id]
	if job != nil {
		job.stop()
	}
	s.mu.Unlock()
	if job == nil {
		return model.PluginJob{}, errors.ErrNotFound
	}
	select {
	case <-job.done:
		return job.PluginJob, nil
	case <-ctx.Done():
		return model.PluginJob{}, context.Cause(ctx)
	}
}

func (s *Service) ListJobs(ctx context.Context) ([]model.PluginJob, error) {
	if _, err := s.manager(ctx); err != nil {
		return nil, err
	}
	return s.listJobs("", true), nil
}

func (s *Service) KillJob(ctx context.Context, pkg, id string) (model.PluginJob, error) {
	ctx, cancel := context.WithTimeout(ctx, s.jobGrace+jobOutputDrain+time.Second)
	defer cancel()
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginJob{}, err
	}
	return s.killJob(ctx, pkg, id)
}

func (s *Service) listJobs(pkg string, runningOnly bool) []model.PluginJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	jobs := []model.PluginJob{}
	for name, own := range s.jobs {
		if pkg != "" && pkg != name {
			continue
		}
		for _, job := range own {
			if !runningOnly || job.Status == jobRunning {
				jobs = append(jobs, job.PluginJob)
			}
		}
	}
	slices.SortFunc(jobs, func(left, right model.PluginJob) int {
		return cmp.Or(right.StartedAt.Compare(left.StartedAt), cmp.Compare(left.ID, right.ID))
	})
	return jobs
}

func (s *Service) stopJobs(pkg string) []<-chan struct{} {
	var done []<-chan struct{}
	for name, jobs := range s.jobs {
		if pkg != "" && name != pkg {
			continue
		}
		for _, job := range jobs {
			if job.Status == jobRunning {
				job.stop()
				done = append(done, job.done)
			}
		}
	}
	return done
}

func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	stopChecks, checksDone := s.stopChecks, s.checksDone
	s.stopChecks, s.checksDone = nil, nil
	stopWatch, watchDone := s.stopWatch, s.watchDone
	s.stopWatch, s.watchDone = nil, nil
	var calls []*activeCall
	for _, own := range s.active {
		for _, call := range own {
			call.cancel(context.Canceled)
			calls = append(calls, call)
		}
	}
	done := s.stopJobs("")
	_, svcDone := s.stopPackageServicesLocked("", false)
	done = append(done, svcDone...)
	s.mu.Unlock()
	if stopChecks != nil {
		stopChecks()
		<-checksDone
	}
	if stopWatch != nil {
		stopWatch()
		<-watchDone
	}
	for _, call := range calls {
		<-call.done
	}
	for _, stopped := range done {
		<-stopped
	}
	s.httpTransportMu.Lock()
	sharedTr := s.sharedHTTPTr
	s.httpTransportMu.Unlock()
	if sharedTr != nil {
		sharedTr.CloseIdleConnections()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, jobs := range s.jobs {
		for _, job := range jobs {
			if job.expiry != nil {
				job.expiry.Stop()
			}
		}
	}
	clear(s.jobs)
}

type outputTail struct {
	mu        sync.Mutex
	data      []byte
	next      int
	truncated bool
}

func (tail *outputTail) Write(data []byte) (int, error) {
	tail.mu.Lock()
	defer tail.mu.Unlock()
	size := len(data)
	if size >= jobOutputLimit {
		tail.truncated = tail.truncated || len(tail.data) != 0 || size > jobOutputLimit
		tail.data = append(tail.data[:0], data[size-jobOutputLimit:]...)
		tail.next = 0
		return size, nil
	}
	fill := min(jobOutputLimit-len(tail.data), size)
	tail.data = append(tail.data, data[:fill]...)
	if fill != size {
		tail.truncated = true
		remaining := data[fill:]
		written := copy(tail.data[tail.next:], remaining)
		copy(tail.data, remaining[written:])
		tail.next = (tail.next + len(remaining)) % jobOutputLimit
	}
	return size, nil
}

func (tail *outputTail) snapshot() (string, bool) {
	tail.mu.Lock()
	defer tail.mu.Unlock()
	return strings.ToValidUTF8(string(tail.data[tail.next:])+string(tail.data[:tail.next]), "\uFFFD"), tail.truncated
}
