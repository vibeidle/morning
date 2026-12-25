package childprocess

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processState struct {
	job  windows.Handle
	proc windows.Handle
}

var (
	processStates        sync.Map
	procGetConsoleWindow = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow")
)

// Start launches cmd suspended inside a kill-on-close Job Object and then resumes its threads.
// When WithAllowBreakaway is provided, the Job Object also sets JOB_OBJECT_LIMIT_BREAKAWAY_OK.
func Start(cmd *exec.Cmd, opts ...Option) error {
	cfg := applyStartOptions(opts)
	var attr syscall.SysProcAttr
	if cmd.SysProcAttr != nil {
		attr = *cmd.SysProcAttr
	}
	if hasNoConsole() && attr.CreationFlags&windows.DETACHED_PROCESS == 0 {
		attr.CreationFlags |= windows.CREATE_NO_WINDOW
	}
	attr.CreationFlags |= windows.CREATE_SUSPENDED
	cmd.SysProcAttr = &attr

	job, err := createJob(cfg.allowBreakaway)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return err
	}
	procHandle, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE,
		false,
		uint32(cmd.Process.Pid),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if err := windows.AssignProcessToJobObject(job, procHandle); err != nil {
		_ = windows.CloseHandle(job)
		job = 0
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			_ = windows.CloseHandle(procHandle)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return err
		}
	}
	if err := resumeProcessThreads(uint32(cmd.Process.Pid)); err != nil {
		if job != 0 {
			_ = windows.TerminateJobObject(job, 1)
			_ = windows.CloseHandle(job)
		} else {
			_ = cmd.Process.Kill()
		}
		_ = windows.CloseHandle(procHandle)
		_ = cmd.Wait()
		return err
	}
	processStates.Store(cmd, processState{job: job, proc: procHandle})
	return nil
}

// Wait observes leader process exit without blocking on stdio pipes and terminates the full job tree before cmd.Wait.
func Wait(cmd *exec.Cmd, stop <-chan struct{}, grace time.Duration) (bool, error) {
	var state processState
	if raw, ok := processStates.LoadAndDelete(cmd); ok {
		state = raw.(processState)
	}
	defer func() {
		if state.proc != 0 {
			_ = windows.CloseHandle(state.proc)
		}
		if state.job != 0 {
			_ = windows.CloseHandle(state.job)
		}
	}()

	exited := make(chan struct{})
	if state.proc != 0 {
		go func() {
			_, _ = windows.WaitForSingleObject(state.proc, windows.INFINITE)
			close(exited)
		}()
	} else {
		close(exited)
	}

	stopped := false
	select {
	case <-exited:
	case <-stop:
		stopped = true
		if grace > 0 {
			timer := time.NewTimer(grace)
			select {
			case <-exited:
				timer.Stop()
			case <-timer.C:
			}
		}
	}

	if state.job != 0 {
		_ = windows.TerminateJobObject(state.job, 1)
	} else if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	<-exited
	return stopped, cmd.Wait()
}

func hasNoConsole() bool {
	if err := procGetConsoleWindow.Find(); err != nil {
		return false
	}
	hwnd, _, _ := procGetConsoleWindow.Call()
	return hwnd == 0
}

func jobLimitFlags(allowBreakaway bool) uint32 {
	flags := uint32(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE)
	if allowBreakaway {
		flags |= windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	}
	return flags
}

func createJob(allowBreakaway bool) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = jobLimitFlags(allowBreakaway)
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func resumeProcessThreads(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	resumed := 0
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if openErr != nil {
			return openErr
		}
		_, resumeErr := windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread)
		if resumeErr != nil {
			return resumeErr
		}
		resumed++
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return err
	}
	if resumed == 0 {
		return windows.ERROR_NOT_FOUND
	}
	return nil
}
