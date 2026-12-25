//go:build !windows

package main

import "io"

func showStartupFatalDialog(io.Writer, io.Writer, string, string) {}
