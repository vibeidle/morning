package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/tunnel"
)

const reverseYamuxTasksHelperMode = "reverse-yamux-tasks-helper"

type tasksPostObservation struct {
	StatusCode  int    `json:"statusCode"`
	ContentType string `json:"contentType"`
	Body        string `json:"body"`
	Error       string `json:"error,omitempty"`
}

func TestReverseYamuxTasksHelperProcess(t *testing.T) {
	args := flag.Args()
	if os.Getenv("MORNING_CHANNEL_SUPERVISED") != "1" || len(args) < 2 || args[0] != reverseYamuxTasksHelperMode {
		return
	}

	baseURL := strings.TrimRight(os.Getenv("MORNING_CHANNEL_ADDRESS"), "/")
	apiKey := os.Getenv("MORNING_API_KEY")
	resultPath := args[1]

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	client := &http.Client{Timeout: 5 * time.Second}

	regReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/channel", bytes.NewBufferString(`{"displayName":"Synthetic Yamux Channel"}`))
	if err != nil {
		t.Fatalf("build register request: %v", err)
	}
	regReq.Header.Set("Authorization", "Bearer "+apiKey)
	regReq.Header.Set("Content-Type", "application/json")
	regResp, err := client.Do(regReq)
	if err != nil {
		t.Fatalf("register channel: %v", err)
	}
	_, _ = io.Copy(io.Discard, regResp.Body)
	_ = regResp.Body.Close()

	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+apiKey)
	sess, err := tunnel.Dial(ctx, baseURL+"/api/channel/tunnel", headers)
	if err != nil {
		t.Fatalf("dial yamux tunnel: %v", err)
	}
	defer func() { _ = sess.Close() }()

	mux := http.NewServeMux()
	mux.HandleFunc("/tools", func(w http.ResponseWriter, r *http.Request) {
		obs := tasksPostObservation{}
		req, reqErr := http.NewRequestWithContext(r.Context(), http.MethodPost, baseURL+"/api/channel/tasks", bytes.NewBufferString(`{"items":[]}`))
		if reqErr != nil {
			obs.Error = reqErr.Error()
		} else {
			req.Header.Set("Authorization", "Bearer "+apiKey)
			req.Header.Set("Content-Type", "application/json")
			resp, doErr := client.Do(req)
			if doErr != nil {
				obs.Error = doErr.Error()
			} else {
				raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				obs.StatusCode = resp.StatusCode
				obs.ContentType = resp.Header.Get("Content-Type")
				obs.Body = string(raw)
				if readErr != nil {
					obs.Error = readErr.Error()
				}
			}
		}
		if encoded, marshalErr := json.Marshal(obs); marshalErr == nil {
			_ = os.WriteFile(resultPath, encoded, 0o600)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[]}}`))
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	_ = sess.Serve(srv)
	_ = srv.Close()
}

func TestOpenReverseYamuxHarnessHandlesChannelTasks(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	resultPath := filepath.Join(t.TempDir(), "tasks-response.json")

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	harness, err := openReverseYamuxHarness(ctx, []string{
		exe,
		"-test.run=^TestReverseYamuxTasksHelperProcess$",
		"--",
		reverseYamuxTasksHelperMode,
		resultPath,
	})
	if err != nil {
		t.Fatalf("openReverseYamuxHarness failed: %v", err)
	}

	if _, err := harness.client.ListTools(ctx); err != nil {
		harness.cleanup()
		t.Fatalf("ListTools over yamux tunnel failed: %v", err)
	}
	harness.cleanup()

	raw, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read helper observation %s: %v", resultPath, err)
	}
	var obs tasksPostObservation
	if err := json.Unmarshal(raw, &obs); err != nil {
		t.Fatalf("unmarshal helper observation: %v raw=%s", err, raw)
	}
	if obs.Error != "" {
		t.Fatalf("helper POST /api/channel/tasks error: %s", obs.Error)
	}
	if obs.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/channel/tasks status = %d, want %d (body=%q)", obs.StatusCode, http.StatusOK, obs.Body)
	}
	if obs.ContentType != "application/json" {
		t.Fatalf("POST /api/channel/tasks Content-Type = %q, want %q", obs.ContentType, "application/json")
	}
	if obs.Body != `{"code":"ok"}` {
		t.Fatalf("POST /api/channel/tasks body = %q, want %q", obs.Body, `{"code":"ok"}`)
	}
}
