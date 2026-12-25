package main

import (
	"context"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestConfigureProcessDisablesCobraMousetrap(t *testing.T) {
	prev := cobra.MousetrapHelpText
	t.Cleanup(func() { cobra.MousetrapHelpText = prev })
	cobra.MousetrapHelpText = "enabled"
	configureProcess()
	if cobra.MousetrapHelpText != "" {
		t.Fatalf("cobra.MousetrapHelpText = %q, want empty string so Explorer launches run desktop/Settle", cobra.MousetrapHelpText)
	}
}

func TestShouldShowStartupFatalDialog(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		hasConsole     bool
		stdoutFileType uint32
		stderrFileType uint32
		want           bool
	}{
		{name: "gui launch without console or redirection", hasConsole: false, stdoutFileType: 0, stderrFileType: 0, want: true},
		{name: "attached console suppresses dialog", hasConsole: true, stdoutFileType: 0, stderrFileType: 0, want: false},
		{name: "redirected stderr pipe suppresses dialog", hasConsole: false, stdoutFileType: 0, stderrFileType: 3, want: false},
		{name: "redirected stdout file suppresses dialog", hasConsole: false, stdoutFileType: 1, stderrFileType: 0, want: false},
		{name: "both redirected suppresses dialog", hasConsole: false, stdoutFileType: 3, stderrFileType: 3, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldShowStartupFatalDialog(tc.hasConsole, tc.stdoutFileType, tc.stderrFileType); got != tc.want {
				t.Errorf("shouldShowStartupFatalDialog(%v, %d, %d) = %v, want %v", tc.hasConsole, tc.stdoutFileType, tc.stderrFileType, got, tc.want)
			}
		})
	}
}

func TestStartupFatalMessage(t *testing.T) {
	t.Parallel()
	err := errors.ErrUnavailable.New("Cannot start the desktop app (no interactive desktop session); use morning server or morning server start.")
	got := startupFatalMessage(err)
	if !strings.Contains(got, "no interactive desktop session") {
		t.Fatalf("startupFatalMessage() = %q", got)
	}
	violErr := errors.WithViolations(
		errors.ErrInvalidArgument.New("invalid config"),
		errors.Violation{Path: "MORNING_HTTP_ADDR", Code: "invalid", Message: "bad address"},
	)
	gotViol := startupFatalMessage(violErr)
	if !strings.Contains(gotViol, "MORNING_HTTP_ADDR") {
		t.Fatalf("startupFatalMessage(violations) = %q", gotViol)
	}
}

func TestShouldReportStartupFatalDialogRequiresRawNoArgs(t *testing.T) {
	t.Parallel()
	fatal := errors.ErrUnavailable.New("broken config")
	if !shouldReportStartupFatalDialog(nil, fatal) {
		t.Fatal("nil raw args should allow startup fatal dialog")
	}
	if !shouldReportStartupFatalDialog([]string{}, fatal) {
		t.Fatal("empty raw args should allow startup fatal dialog")
	}
	if shouldReportStartupFatalDialog([]string{"--env-file", "missing.env"}, fatal) {
		t.Fatal("raw args with --env-file must not trigger startup fatal dialog")
	}
	if shouldReportStartupFatalDialog(nil, context.Canceled) {
		t.Fatal("context.Canceled must not trigger startup fatal dialog")
	}
	if shouldReportStartupFatalDialog(nil, nil) {
		t.Fatal("nil error must not trigger startup fatal dialog")
	}
}
