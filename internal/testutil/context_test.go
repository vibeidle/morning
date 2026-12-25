package testutil

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestContext(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	if mode := os.Getenv("TESTUTIL_CONTEXT_CHILD"); mode != "" {
		ctx := Context(t)
		t.Cleanup(func() { t.Log("context cleanup ran") })
		switch mode {
		case "operation":
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, "ready")
			}))
			defer server.Close()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("ready state request failed: %v", err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || string(body) != "ready" {
				t.Fatalf("ready state response = %d, %q, %v", resp.StatusCode, body, err)
			}
			return
		case "long":
			deadline, _ := t.Deadline()
			got, ok := ctx.Deadline()
			if !ok || deadline.Sub(got) != 30*time.Second {
				t.Fatalf("long-budget cleanup margin = %v, bounded = %v; want 30s", deadline.Sub(got), ok)
			}
			return
		case "unbounded":
			if _, ok := ctx.Deadline(); ok {
				t.Fatal("-timeout=0 acquired a deadline")
			}
			return
		}
		<-ctx.Done()
		t.Fatalf("state did not arrive: %v", ctx.Err())
	}
	for _, tc := range []struct {
		name, timeout, want string
	}{
		{"operation", "5s", "PASS"},
		{"missing", "2s", "state did not arrive: context deadline exceeded"},
		{"long", "10m", "PASS"},
		{"unbounded", "0", "PASS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(Context(t), os.Args[0], "-test.run=^TestContext$", "-test.v", "-test.timeout="+tc.timeout)
			cmd.Env = append(os.Environ(), "TESTUTIL_CONTEXT_CHILD="+tc.name)
			output, err := cmd.CombinedOutput()
			if (err != nil) != (tc.name == "missing") || !strings.Contains(string(output), tc.want) || !strings.Contains(string(output), "context cleanup ran") || strings.Contains(string(output), "panic: test timed out") {
				t.Fatalf("child %s: %v\n%s", tc.name, err, output)
			}
		})
	}
}

func TestContextDeadlineAndLifetime(t *testing.T) {
	t.Parallel()
	started := time.Now()
	ctx := Context(t)
	deadline, bounded := t.Deadline()
	got, ok := ctx.Deadline()
	if ok != bounded || bounded && (!got.After(started) || !got.Before(deadline) || deadline.Sub(got) > 30*time.Second) {
		t.Fatalf("context deadline = %v, %v; package deadline = %v, %v", got, ok, deadline, bounded)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("context already canceled: %v", err)
	}
	t.Cleanup(func() {
		if ctx.Err() == nil {
			t.Error("context still live during cleanup")
		}
	})
}
