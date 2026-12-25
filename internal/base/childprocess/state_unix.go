//go:build darwin || linux

package childprocess

import (
	"os/exec"
	"syscall"
	"time"
)

func Start(cmd *exec.Cmd, opts ...Option) error {
	cfg := applyStartOptions(opts)
	_ = cfg.allowBreakaway
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd.Start()
}

// Wait keeps the leader unreaped until the last signal so its process group ID cannot be reused.
func Wait(cmd *exec.Cmd, stop <-chan struct{}, grace time.Duration) (bool, error) {
	pid := cmd.Process.Pid
	exited := make(chan struct{})
	go func() { observeExit(pid); close(exited) }()
	stopped := false
	select {
	case <-exited:
	case <-stop:
		stopped = true
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		timer := time.NewTimer(grace)
		select {
		case <-exited:
			timer.Stop()
		case <-timer.C:
		}
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	<-exited
	return stopped, cmd.Wait()
}
