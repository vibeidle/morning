package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
)

type apiClient struct {
	cfg    config
	client *http.Client
}

type envelope struct {
	Code jsontext.Value `json:"code"`
	Data jsontext.Value `json:"data"`
}

func newAPI(c config) (*apiClient, error) {
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("url must be an HTTP(S) origin without credentials or path")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &apiClient{c, &http.Client{Jar: jar, Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func decodeEnvelope(raw []byte, dst any) error {
	var e envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	if !isSuccessCode(e.Code) {
		return errors.New("API/CLI returned a missing or non-ok code")
	}
	if dst != nil {
		return json.Unmarshal(e.Data, dst)
	}
	return nil
}

func isSuccessCode(raw jsontext.Value) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s == "ok"
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n == 0
	}
	return false
}

func (a *apiClient) request(ctx context.Context, method, path string, input, dst any) error {
	var b []byte
	var err error
	if input != nil {
		b, err = json.Marshal(input)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, a.cfg.URL+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", a.cfg.URL)
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: connection failed", path)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if path == "/docs/openapi.json" {
		return json.Unmarshal(raw, dst)
	}
	return decodeEnvelope(raw, dst)
}

func (a *apiClient) health(ctx context.Context) error {
	var data struct {
		Status string `json:"status"`
	}
	if err := a.request(ctx, "GET", "/health", nil, &data); err != nil {
		return err
	}
	if data.Status != "ok" {
		return errors.New("health status is not ok")
	}
	return nil
}

func wait(ctx context.Context, check func() error) error {
	var last error
	for {
		if last = check(); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("readiness deadline: %w", last)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *apiClient) waitHealth(ctx context.Context) error {
	return wait(ctx, func() error { return a.health(ctx) })
}

func (a *apiClient) login(ctx context.Context) error {
	key := os.Getenv(a.cfg.AdminKeyEnv)
	if key == "" {
		return errors.New("administrator key environment variable is empty")
	}
	var data struct {
		Admin bool `json:"admin"`
	}
	if err := a.request(ctx, "POST", "/api/v1/login", map[string]string{"key": key}, &data); err != nil {
		return err
	}
	if !data.Admin {
		return errors.New("instance-wide checks require the administrator key")
	}
	return nil
}

func (a *apiClient) spec(ctx context.Context, want string) error {
	var spec struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]jsontext.Value `json:"paths"`
	}
	if err := a.request(ctx, "GET", "/docs/openapi.json", nil, &spec); err != nil {
		return err
	}
	if spec.Info.Version != want {
		return fmt.Errorf("running HTTP version %q does not match artifact %q", spec.Info.Version, want)
	}
	for _, path := range []string{"/api/v1/login", "/api/v1/events", "/api/v1/outbox", "/api/v1/runs", "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}"} {
		if _, ok := spec.Paths[path]; !ok {
			return fmt.Errorf("instance specification lacks %s", path)
		}
	}
	return nil
}

func (a *apiClient) quiet(ctx context.Context) error {
	for _, path := range []string{"/api/v1/runs?status=running&limit=1", "/api/v1/outbox?status=pending,running,scheduled&limit=1", "/api/v1/toolcalls?status=running&limit=1"} {
		var page struct {
			Items *[]jsontext.Value `json:"items"`
		}
		if err := a.request(ctx, "GET", path, nil, &page); err != nil {
			return err
		}
		if page.Items == nil {
			return fmt.Errorf("%s: missing items; cannot establish idle state", path)
		}
		if len(*page.Items) > 0 {
			return fmt.Errorf("in-flight work / queue backlog at %s; drain first", path)
		}
	}
	return nil
}

func messagePath(c config) string {
	return "/api/v1/channels/" + url.PathEscape(c.CLIChannelID) + "/sessions/" + url.PathEscape(c.CLISessionID) + "/messages/" + url.PathEscape(c.CLIMessageID)
}

type probeMessage struct {
	ID      string `json:"id"`
	Content string `json:"content"`
}

func checkMessage(c config, m probeMessage) error {
	if m.ID != c.CLIMessageID || m.Content != c.MessageContent {
		return errors.New("known message ID/content changed or was not read")
	}
	return nil
}

func cliStatusArgsFor(ctx context.Context, cli []string, cliAgent string) ([]string, error) {
	helpOut, helpErr := command(ctx, append(append([]string{}, cli...), "agent-session", "status", "--help")...)
	helpText := string(helpOut)
	isMultiAgent := helpErr == nil && strings.Contains(helpText, "--agent")
	isLegacyAgentSession := helpErr == nil && strings.Contains(helpText, "Usage:") && !isMultiAgent
	if isMultiAgent {
		if cliAgent == "" {
			return nil, errors.New("probe CLI supports multi-agent status (--agent); set cliAgent in upgrade config before switching")
		}
		return append(append([]string{}, cli...), "agent-session", "status", "--json", "--agent", cliAgent), nil
	}
	if isLegacyAgentSession {
		return append(append([]string{}, cli...), "agent-session", "status", "--json"), nil
	}
	if helpErr != nil && isStandaloneMorningCLI(cli[0]) {
		if cliAgent != "" {
			return nil, errors.New("standalone morning-cli does not support cliAgent; omit cliAgent or use morning")
		}
		return append(append([]string{}, cli...), "status", "--json"), nil
	}
	statusArgs := append(append([]string{}, cli...), "agent-session", "status", "--json")
	if cliAgent != "" {
		statusArgs = append(statusArgs, "--agent", cliAgent)
	}
	return statusArgs, nil
}

func isStandaloneMorningCLI(exe string) bool {
	base := filepath.Base(exe)
	return strings.EqualFold(base, "morning-cli") ||
		strings.EqualFold(base, "morning-cli.exe") ||
		strings.EqualFold(base, "morning-cli.com")
}

func (a *apiClient) cliStatusArgs(ctx context.Context) ([]string, error) {
	return cliStatusArgsFor(ctx, a.cfg.CLI, a.cfg.CLIAgent)
}

func (a *apiClient) cli(ctx context.Context) error {
	statusArgs, err := a.cliStatusArgs(ctx)
	if err != nil {
		return err
	}
	b, err := command(ctx, statusArgs...)
	if err != nil {
		return err
	}
	var status struct {
		Items   jsontext.Value `json:"items"`
		Channel struct {
			State string `json:"state"`
		} `json:"channel"`
		Platform struct {
			State string `json:"state"`
		} `json:"platform"`
	}
	if err := decodeEnvelope(b, &status); err != nil {
		return err
	}
	if len(status.Items) > 0 {
		return errors.New("probe CLI returned multi-agent list (data.items); set cliAgent in upgrade config to target one agent")
	}
	if status.Channel.State != "online" || status.Platform.State != "verified" {
		return errors.New("agent session Channel has not reconnected / verified platform credentials")
	}
	b, err = command(ctx, append(append([]string{}, a.cfg.CLI...), "channel", a.cfg.CLIChannelID, "session", a.cfg.CLISessionID, "message", a.cfg.CLIMessageID, "--json")...)
	if err != nil {
		return err
	}
	var m probeMessage
	if err := decodeEnvelope(b, &m); err != nil {
		return err
	}
	return checkMessage(a.cfg, m)
}

func (a *apiClient) websocket(ctx context.Context) error {
	head := http.Header{"Origin": {a.cfg.URL}}
	u, err := url.Parse(a.cfg.URL)
	if err != nil {
		return err
	}
	for _, cookie := range a.client.Jar.Cookies(u) {
		head.Add("Cookie", cookie.String())
	}
	ws, _, err := websocket.Dial(ctx, strings.Replace(a.cfg.URL, "http", "ws", 1)+"/api/v1/events", &websocket.DialOptions{HTTPHeader: head})
	if err != nil {
		return errors.New("WebSocket reconnect failed")
	}
	defer ws.CloseNow()
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for {
			if _, _, err := ws.Read(readCtx); err != nil {
				return
			}
		}
	}()
	if err := ws.Ping(ctx); err != nil {
		return errors.New("WebSocket reconnect did not answer ping")
	}
	return nil
}

func (a *apiClient) testSource(ctx context.Context) error {
	var channel struct {
		Type      string `json:"type"`
		AccountID string `json:"accountID"`
		Online    bool   `json:"online"`
	}
	for {
		if err := a.request(ctx, "GET", "/api/v1/channels/"+url.PathEscape(a.cfg.TestChannelID), nil, &channel); err != nil {
			return err
		}
		if channel.Type != "mock" || channel.AccountID != "testsource@e2e" {
			return errors.New("external send refused: selected Channel is not the repository testsource")
		}
		if channel.Online {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("testsource did not reconnect before the deadline")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *apiClient) queue(ctx context.Context) error {
	if err := a.testSource(ctx); err != nil {
		return err
	}
	content := "upgrade-drill-" + rand.Text()
	body := map[string]any{"name": "Upgrade check (synthetic)", "requested": "send", "authorChoice": 0, "targets": []any{map[string]string{"channelID": a.cfg.TestChannelID, "sessionID": a.cfg.TestSessionID}}, "candidates": []any{map[string]any{"contents": []any{map[string]string{"type": "text", "content": content}}}}}
	var created struct {
		ID string `json:"id"`
	}
	if err := a.request(ctx, "POST", "/api/v1/outbox", body, &created); err != nil {
		return err
	}
	if created.ID == "" {
		return errors.New("outbox did not return an ID")
	}
	if err := wait(ctx, func() error {
		var task struct {
			Status     string `json:"status"`
			DoneCount  int    `json:"doneCount"`
			TotalCount int    `json:"totalCount"`
		}
		if err := a.request(ctx, "GET", "/api/v1/outbox/"+url.PathEscape(created.ID), nil, &task); err != nil {
			return err
		}
		if task.Status != "done" || task.DoneCount != 1 || task.TotalCount != 1 {
			return fmt.Errorf("test outbox %s status=%s done=%d/%d", created.ID, task.Status, task.DoneCount, task.TotalCount)
		}
		return nil
	}); err != nil {
		return err
	}
	var page struct {
		Items []probeMessage `json:"items"`
	}
	path := "/api/v1/channels/" + url.PathEscape(a.cfg.TestChannelID) + "/sessions/" + url.PathEscape(a.cfg.TestSessionID) + "/messages?limit=100"
	if err := a.request(ctx, "GET", path, nil, &page); err != nil {
		return err
	}
	for _, m := range page.Items {
		if m.Content == content && m.ID != "" {
			fmt.Printf("post queue: %s done, exact synthetic content read from source\n", created.ID)
			return nil
		}
	}
	return errors.New("outbox reports done but test source does not contain the sent content")
}

func (o *operation) postChecks(ctx context.Context, want string) error {
	checks := []struct {
		name string
		fn   func() error
	}{
		{"health", func() error { return o.api.health(ctx) }},
		{"version/spec", func() error { return o.api.spec(ctx, want) }},
		{"login", func() error { return o.api.login(ctx) }},
		{"message read", func() error {
			return wait(ctx, func() error {
				var m probeMessage
				if err := o.api.request(ctx, "GET", messagePath(o.cfg), nil, &m); err != nil {
					return err
				}
				return checkMessage(o.cfg, m)
			})
		}},
		{"WebSocket reconnect", func() error { return o.api.websocket(ctx) }},
		{"morning-cli reconnect/read", func() error { return wait(ctx, func() error { return o.api.cli(ctx) }) }},
		{"persistent queue", func() error { return o.api.queue(ctx) }},
	}
	for _, check := range checks {
		if err := check.fn(); err != nil {
			return fmt.Errorf("post check %s: %w", check.name, err)
		}
		fmt.Println("PASS", check.name)
	}
	return nil
}
