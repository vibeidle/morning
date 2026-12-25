package main

import "testing"

func TestWindowsConsoleAttachDecisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		args       []string
		supervised string
		wantSkip   bool
	}{
		{name: "no args GUI launch skips", args: nil, wantSkip: true},
		{name: "service skips", args: []string{"__service"}, wantSkip: true},
		{name: "agent-session daemon skips", args: []string{"agent-session", "__daemon"}, wantSkip: true},
		{name: "supervised channel skips", args: []string{"channel", "example"}, supervised: "1", wantSkip: true},
		{name: "normal CLI attaches", args: []string{"version"}, wantSkip: false},
		{name: "agent-session status attaches", args: []string{"agent-session", "status"}, wantSkip: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldSkipConsoleAttach(tc.args, tc.supervised); got != tc.wantSkip {
				t.Errorf("shouldSkipConsoleAttach(%v, %q) = %v, want %v", tc.args, tc.supervised, got, tc.wantSkip)
			}
		})
	}

	for _, tc := range []struct {
		name           string
		fromCom        bool
		inT, outT, err uint32
		want           bool
	}{
		{name: "from com always attaches", fromCom: true, inT: 3, outT: 3, err: 3, want: true},
		{name: "all redirected without com skips", fromCom: false, inT: 3, outT: 1, err: 3, want: false},
		{name: "missing stdout attaches", fromCom: false, inT: 3, outT: 0, err: 3, want: true},
		{name: "missing stdin attaches", fromCom: false, inT: 0, outT: 1, err: 1, want: true},
		{name: "missing stderr attaches", fromCom: false, inT: 1, outT: 1, err: 0, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldAttachConsole(tc.fromCom, tc.inT, tc.outT, tc.err); got != tc.want {
				t.Errorf("shouldAttachConsole(%v, %d, %d, %d) = %v, want %v", tc.fromCom, tc.inT, tc.outT, tc.err, got, tc.want)
			}
		})
	}
}
