//go:build windows

package main

import (
	"os"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"
)

var (
	consoleKernel32           = windows.NewLazySystemDLL("kernel32.dll")
	procAttachConsole         = consoleKernel32.NewProc("AttachConsole")
	procSetConsoleCtrlHandler = consoleKernel32.NewProc("SetConsoleCtrlHandler")

	consoleCancelMu        sync.Mutex
	consoleInterruptCancel func()
	consoleInterruptFired  bool
	consoleCtrlCallback    uintptr
)

const attachParentProcess = ^uintptr(0)

func attachWindowsConsole(args []string) {
	fromCom := os.Getenv("MORNING_COM") != ""
	_ = os.Unsetenv("MORNING_COM")
	if shouldSkipConsoleAttach(args, os.Getenv("MORNING_CHANNEL_SUPERVISED")) {
		return
	}
	inType, _ := syscall.GetFileType(syscall.Stdin)
	outType, _ := syscall.GetFileType(syscall.Stdout)
	errType, _ := syscall.GetFileType(syscall.Stderr)
	if !shouldAttachConsole(fromCom, inType, outType, errType) {
		return
	}
	attached, _, _ := procAttachConsole.Call(attachParentProcess)
	if attached == 0 {
		return
	}
	installConsoleCtrlHandler()
	if inType == 0 {
		if h, err := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE); err == nil && h != 0 && h != syscall.InvalidHandle {
			os.Stdin = os.NewFile(uintptr(h), "/dev/stdin")
		}
	}
	if outType == 0 {
		if h, err := syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE); err == nil && h != 0 && h != syscall.InvalidHandle {
			os.Stdout = os.NewFile(uintptr(h), "/dev/stdout")
		}
	}
	if errType == 0 {
		if h, err := syscall.GetStdHandle(syscall.STD_ERROR_HANDLE); err == nil && h != 0 && h != syscall.InvalidHandle {
			os.Stderr = os.NewFile(uintptr(h), "/dev/stderr")
		}
	}
}

func installConsoleCtrlHandler() {
	consoleCancelMu.Lock()
	defer consoleCancelMu.Unlock()
	if consoleCtrlCallback != 0 {
		return
	}
	_, _, _ = procSetConsoleCtrlHandler.Call(0, 0)
	consoleCtrlCallback = syscall.NewCallback(handleWindowsConsoleCtrl)
	_, _, _ = procSetConsoleCtrlHandler.Call(consoleCtrlCallback, 1)
}

func handleWindowsConsoleCtrl(ctrlType uint32) uintptr {
	if ctrlType != windows.CTRL_C_EVENT && ctrlType != windows.CTRL_BREAK_EVENT && ctrlType != windows.CTRL_CLOSE_EVENT {
		return 0
	}
	consoleCancelMu.Lock()
	cancel := consoleInterruptCancel
	alreadyFired := consoleInterruptFired
	if cancel != nil && !alreadyFired {
		consoleInterruptFired = true
	}
	consoleCancelMu.Unlock()
	if cancel == nil || alreadyFired {
		return 0
	}
	cancel()
	return 1
}

func setConsoleInterruptCancel(cancel func()) func() {
	consoleCancelMu.Lock()
	consoleInterruptCancel = cancel
	consoleInterruptFired = false
	consoleCancelMu.Unlock()
	return func() {
		consoleCancelMu.Lock()
		consoleInterruptCancel = nil
		consoleInterruptFired = false
		consoleCancelMu.Unlock()
	}
}
