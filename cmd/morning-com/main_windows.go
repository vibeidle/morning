//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	createSuspended          uint32 = 0x00000004
	createUnicodeEnvironment uint32 = 0x00000400
	terminateWaitMillis      uint32 = 5000
	maxMarkerTailBytes       int64  = 1024
)

func main() {
	os.Exit(run())
}

func run() int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	tail, _ := readFileTail(self, maxMarkerTailBytes)
	target := resolveTargetFromBytes(self, tail)
	rawCmdLine := windows.UTF16PtrToString(windows.GetCommandLine())
	argsTail := extractArgsTail(rawCmdLine)
	if argsTail == "" {
		return launchGUI(target)
	}
	return runCLI(target, argsTail)
}

func launchGUI(target string) int {
	cmd := exec.Command(target)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       buildChildCommandLine(target, ""),
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func runCLI(target, argsTail string) int {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)

	code, err := spawnAndWaitInJob(target, argsTail, withMorningComEnv(os.Environ()), createAndAssignJob)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return code
}

func spawnAndWaitInJob(
	target, argsTail string,
	env []string,
	bindJob func(windows.Handle) (windows.Handle, error),
) (int, error) {
	appName, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return 1, err
	}
	cmdLineBuf, err := windows.UTF16FromString(buildChildCommandLine(target, argsTail))
	if err != nil {
		return 1, err
	}
	envBlock := createUnicodeEnvBlock(env)

	stdIn, closeIn, err := prepareInheritableStdHandle(windows.STD_INPUT_HANDLE, windows.GENERIC_READ)
	if err != nil {
		return 1, err
	}
	defer closeIn()
	stdOut, closeOut, err := prepareInheritableStdHandle(windows.STD_OUTPUT_HANDLE, windows.GENERIC_WRITE)
	if err != nil {
		return 1, err
	}
	defer closeOut()
	stdErr, closeErr, err := prepareInheritableStdHandle(windows.STD_ERROR_HANDLE, windows.GENERIC_WRITE)
	if err != nil {
		return 1, err
	}
	defer closeErr()

	si := windows.StartupInfo{
		Cb:        uint32(unsafe.Sizeof(windows.StartupInfo{})),
		Flags:     windows.STARTF_USESTDHANDLES,
		StdInput:  stdIn,
		StdOutput: stdOut,
		StdErr:    stdErr,
	}
	var pi windows.ProcessInformation
	err = windows.CreateProcess(
		appName,
		&cmdLineBuf[0],
		nil,
		nil,
		true,
		createSuspended|createUnicodeEnvironment,
		&envBlock[0],
		nil,
		&si,
		&pi,
	)
	runtime.KeepAlive(appName)
	runtime.KeepAlive(cmdLineBuf)
	runtime.KeepAlive(envBlock)
	if err != nil {
		return 1, err
	}

	job, jobErr := bindJob(pi.Process)
	if jobErr != nil {
		terminateAndCloseSuspendedChild(pi.Process, pi.Thread)
		return 1, fmt.Errorf("bind child process to job object: %w", jobErr)
	}
	defer windows.CloseHandle(job)

	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		terminateAndCloseSuspendedChild(pi.Process, pi.Thread)
		return 1, fmt.Errorf("resume child process thread: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)

	if _, err := windows.WaitForSingleObject(pi.Process, windows.INFINITE); err != nil {
		return 1, fmt.Errorf("wait for child process: %w", err)
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(pi.Process, &exitCode); err != nil {
		return 1, fmt.Errorf("read child exit code: %w", err)
	}
	return int(exitCode), nil
}

func terminateAndCloseSuspendedChild(proc, thread windows.Handle) {
	_ = windows.TerminateProcess(proc, 1)
	_, _ = windows.WaitForSingleObject(proc, terminateWaitMillis)
	_ = windows.CloseHandle(thread)
	_ = windows.CloseHandle(proc)
}

func prepareInheritableStdHandle(stdHandle uint32, fallbackAccess uint32) (windows.Handle, func(), error) {
	h, err := windows.GetStdHandle(stdHandle)
	if err == nil && h != 0 && h != windows.InvalidHandle {
		var dup windows.Handle
		cur := windows.CurrentProcess()
		if dupErr := windows.DuplicateHandle(cur, h, cur, &dup, 0, true, windows.DUPLICATE_SAME_ACCESS); dupErr == nil {
			return dup, func() { _ = windows.CloseHandle(dup) }, nil
		}
		return h, func() {}, nil
	}
	nulPtr, err := windows.UTF16PtrFromString("NUL")
	if err != nil {
		return 0, func() {}, err
	}
	sa := windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	f, err := windows.CreateFile(
		nulPtr,
		fallbackAccess,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		&sa,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return 0, func() {}, err
	}
	return f, func() { _ = windows.CloseHandle(f) }, nil
}

func createAndAssignJob(proc windows.Handle) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE |
				windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK |
				windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func readFileTail(path string, maxBytes int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	offset := max(size-maxBytes, 0)
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(file, maxBytes))
}
