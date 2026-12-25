package desktop

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/vibeidle/morning/internal/desktop/locales"
)

// uiError is an error the desktop shell states itself in the active language.
type uiError func(locales.Messages) string

func (e uiError) Error() string { return e(locales.In("")) }

// socketClient has no TCP dial path, cookie jar, credentials, proxy or redirects.
func socketClient(home string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(home, "run", "channel.sock"))
	}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type socketError struct {
	status  int
	message string
}

func (e *socketError) Error() string { return e.message }

func socketRequest(ctx context.Context, client *http.Client, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, fmt.Errorf("invalid local API path")
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://socket"+path, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var failure struct {
			Message string `json:"message"`
		}
		e := &socketError{status: resp.StatusCode, message: fmt.Sprintf("local API returned HTTP %d", resp.StatusCode)}
		if err := json.UnmarshalRead(io.LimitReader(resp.Body, 1<<20), &failure); err == nil && failure.Message != "" {
			e.message = failure.Message
		}
		return nil, e
	}
	return resp, nil
}

func socketJSON(ctx context.Context, client *http.Client, method, path string, body any, result any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	resp, err := socketRequest(ctx, client, method, path, reader, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return decodeSocketJSON(resp.Body, result)
}

// decodeSocketJSON accepts a success envelope without data for operations
// such as updates or deletions that return no result.
func decodeSocketJSON(body io.Reader, result any) error {
	var envelope struct {
		Code    string         `json:"code"`
		Data    jsontext.Value `json:"data"`
		Message string         `json:"message"`
	}
	if err := json.UnmarshalRead(body, &envelope); err != nil {
		return err
	}
	if envelope.Code != "ok" {
		if envelope.Message != "" {
			return fmt.Errorf("%s", envelope.Message)
		}
		return fmt.Errorf("unexpected response code %q", envelope.Code)
	}
	if result == nil || len(envelope.Data) == 0 {
		return nil
	}
	return json.Unmarshal(envelope.Data, result)
}

type localAgentState struct {
	Agent        string `json:"agent"`
	ChannelType  string `json:"channelType"`
	ChannelID    string `json:"channelID,omitempty"`
	Title        string `json:"title"`
	Supported    bool   `json:"supported"`
	Available    bool   `json:"available"`
	SourcePath   string `json:"sourcePath,omitempty"`
	Enabled      bool   `json:"enabled"`
	Online       bool   `json:"online"`
	ProcessState string `json:"processState"`
	ProcessError string `json:"processError,omitempty"`
}

// readLocalAgents uses the same persistent local administrator client as the tray's writes.
func readLocalAgents(ctx context.Context, client *http.Client) ([]localAgentState, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://socket/api/v1/local-agents", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, uiError(locales.Messages.ServiceSocketUnavailable)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, uiError(locales.Messages.AgentStateUnavailable)
	}
	var payload struct {
		Items []localAgentState `json:"items"`
	}
	if err := decodeSocketJSON(io.LimitReader(resp.Body, 1<<20), &payload); err != nil {
		return nil, err
	}
	return payload.Items, nil
}

func setLocalAgentEnabled(ctx context.Context, client *http.Client, agent string, enabled bool) error {
	return socketJSON(ctx, client, http.MethodPut, "/api/v1/local-agents/"+agent, map[string]bool{"enabled": enabled}, nil)
}
