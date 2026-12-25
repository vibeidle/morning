package main

import (
	"io"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	guiKernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procGetConsoleWindow = guiKernel32.NewProc("GetConsoleWindow")
	guiUser32            = windows.NewLazySystemDLL("user32.dll")
	procMessageBoxW      = guiUser32.NewProc("MessageBoxW")
)

const (
	mbOK            = 0x00000000
	mbIconError     = 0x00000010
	mbSetForeground = 0x00010000
)

func showStartupFatalDialog(stdout, stderr io.Writer, title, message string) {
	if stdout != os.Stdout || stderr != os.Stderr {
		return
	}
	consoleWindow, _, _ := procGetConsoleWindow.Call()
	stdoutType, _ := syscall.GetFileType(syscall.Stdout)
	stderrType, _ := syscall.GetFileType(syscall.Stderr)
	if !shouldShowStartupFatalDialog(consoleWindow != 0, stdoutType, stderrType) {
		return
	}
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	msgPtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return
	}
	_, _, _ = procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(msgPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbOK|mbIconError|mbSetForeground,
	)
}
