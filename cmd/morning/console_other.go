//go:build !windows

package main

func attachWindowsConsole([]string) {}

func setConsoleInterruptCancel(func()) func() { return func() {} }
