package platform

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// PluginManagementTool describes one declared plugin tool from management listing.
type PluginManagementTool struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	ReadOnly     bool   `json:"readOnly,omitempty"`
	AgentVisible bool   `json:"agentVisible"`
}

// PluginManagementUIPage describes one declared plugin UI page from management listing.
type PluginManagementUIPage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// PluginManagementUIPanel describes one declared plugin UI panel from management listing.
type PluginManagementUIPanel struct {
	ID    string `json:"id"`
	Slot  string `json:"slot"`
	Title string `json:"title"`
}

// PluginManagementUI summarizes declared plugin views and snapshot digest.
type PluginManagementUI struct {
	Digest string                    `json:"digest,omitempty"`
	Pages  []PluginManagementUIPage  `json:"pages,omitempty"`
	Panels []PluginManagementUIPanel `json:"panels,omitempty"`
}

// PluginManagementItem represents one entry from GET /api/v1/plugins?management=true.
type PluginManagementItem struct {
	Name             string                 `json:"name"`
	Description      string                 `json:"description"`
	Version          string                 `json:"version"`
	Permissions      []string               `json:"permissions,omitempty"`
	RiskLevel        string                 `json:"riskLevel,omitempty"`
	Visibility       string                 `json:"visibility,omitempty"`
	Origin           string                 `json:"origin,omitempty"`
	Enabled          bool                   `json:"enabled"`
	ApprovalRequired bool                   `json:"approvalRequired,omitempty"`
	NeedsConfig      bool                   `json:"needsConfig,omitempty"`
	Capabilities     []string               `json:"capabilities,omitempty"`
	UI               *PluginManagementUI    `json:"ui,omitempty"`
	Tools            []PluginManagementTool `json:"tools"`
}

// PluginLogEntry represents one entry from GET /api/v1/plugins/{name}/logs.
type PluginLogEntry struct {
	Seq       int64     `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Source    string    `json:"source"`
	Level     string    `json:"level"`
	Frame     string    `json:"frame,omitempty"`
	Location  string    `json:"location,omitempty"`
	Message   string    `json:"message"`
}

// ListPluginsManagement reads the administrator management listing of installed plugins.
func (c *Client) ListPluginsManagement(ctx context.Context) ([]PluginManagementItem, error) {
	data, _, err := c.get(ctx, "/api/v1/plugins", url.Values{"management": {"true"}})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []PluginManagementItem `json:"items"`
	}
	if err := decodeData(data, &resp); err != nil {
		return nil, err
	}
	if resp.Items == nil {
		resp.Items = []PluginManagementItem{}
	}
	return resp.Items, nil
}

// PluginLogs reads recent runtime and view console diagnostics for a plugin package.
func (c *Client) PluginLogs(ctx context.Context, name string, since int64, limit int) ([]PluginLogEntry, error) {
	if name == "" {
		return nil, ErrInvalid.New("A plugin name is required")
	}
	query := url.Values{}
	if since > 0 {
		query.Set("since", strconv.FormatInt(since, 10))
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	data, _, err := c.get(ctx, "/api/v1/plugins/"+url.PathEscape(name)+"/logs", query)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []PluginLogEntry `json:"items"`
	}
	if err := decodeData(data, &resp); err != nil {
		return nil, err
	}
	if resp.Items == nil {
		resp.Items = []PluginLogEntry{}
	}
	return resp.Items, nil
}

// CallPluginView invokes a manifest-local plugin function declaring the "view" surface.
func (c *Client) CallPluginView(ctx context.Context, pkg, fn string, args jsontext.Value) (string, error) {
	if c == nil {
		return "", ErrMissingAPIKey
	}
	if len(args) == 0 {
		args = jsontext.Value(`{}`)
	}
	body, err := json.Marshal(struct {
		Name string         `json:"name"`
		Args jsontext.Value `json:"args"`
	}{Name: fn, Args: args})
	if err != nil {
		return "", err
	}
	caller, transport := *c, *c.http
	transport.Timeout = 0
	caller.http = &transport
	data, _, err := caller.request(ctx, http.MethodPost, "/api/v1/views/plugin/"+url.PathEscape(pkg)+"/call", nil, bytes.NewReader(body))
	if err != nil && len(data) == 0 {
		return "", err
	}
	var result struct {
		Output string `json:"output"`
	}
	if decodeErr := decodeData(data, &result); decodeErr != nil {
		if err != nil {
			return "", err
		}
		return "", decodeErr
	}
	return result.Output, err
}

// FetchPluginViewDocument downloads the sandboxed HTML document for one plugin view entry.
func (c *Client) FetchPluginViewDocument(ctx context.Context, pkg, entryID, sha, scheme string, inlineKit bool) ([]byte, string, error) {
	if c == nil || (!c.local && c.apiKey == "") {
		return nil, "", ErrMissingAPIKey
	}
	query := url.Values{}
	if scheme != "" {
		query.Set("scheme", scheme)
	}
	if inlineKit {
		query.Set("inlineKit", "1")
	}
	endpoint := c.origin + "/api/v1/views/plugin/" + url.PathEscape(pkg) + "/" + url.PathEscape(entryID) + "/" + url.PathEscape(sha)
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", ErrInvalid.New("Cannot construct plugin view request")
	}
	req.Header.Set("Accept", "text/html")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", c.transportError(err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, "", c.transportError(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var wire struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Data    jsontext.Value `json:"data"`
		}
		if json.Unmarshal(raw, &wire) == nil && wire.Code != "" {
			return nil, "", c.remoteFailure(resp.StatusCode, wire.Code, wire.Message, wire.Data)
		}
		return nil, "", c.remoteFailure(resp.StatusCode, "", "", nil)
	}
	return raw, resp.Header.Get("Content-Security-Policy"), nil
}

// ProxyViewRequest forwards a validated HTTP request to the morning instance using this client's transport.
func (c *Client) ProxyViewRequest(ctx context.Context, method, reqPath string, query url.Values, headers http.Header, body []byte) (int, http.Header, []byte, error) {
	if c == nil || (!c.local && c.apiKey == "") {
		return 0, nil, nil, ErrMissingAPIKey
	}
	endpoint := c.origin + reqPath
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return 0, nil, nil, errors.ErrInvalidArgument.New("Cannot construct proxied request")
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, c.transportError(err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, nil, c.transportError(err)
	}
	return resp.StatusCode, resp.Header.Clone(), respBody, nil
}

// PluginVersions returns available versions, channels, and tracking state from GET /api/v1/plugins/{name}/versions.
func (c *Client) PluginVersions(ctx context.Context, name string) (jsontext.Value, error) {
	if name == "" {
		return nil, ErrInvalid.New("A plugin name is required")
	}
	caller, transport := *c, *c.http
	transport.Timeout = 0
	caller.http = &transport
	data, _, err := caller.get(ctx, "/api/v1/plugins/"+url.PathEscape(name)+"/versions", nil)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// SwitchPluginVersion previews or switches a plugin version via POST /api/v1/plugins/{name}/switch-version.
func (c *Client) SwitchPluginVersion(ctx context.Context, name, target string, dryRun bool, approvedDigest string) (jsontext.Value, error) {
	if name == "" || target == "" {
		return nil, ErrInvalid.New("Plugin name and target version or channel are required")
	}
	body, err := json.Marshal(struct {
		Target         string `json:"target"`
		DryRun         bool   `json:"dryRun,omitempty"`
		ApprovedDigest string `json:"approvedDigest,omitempty"`
	}{
		Target:         target,
		DryRun:         dryRun,
		ApprovedDigest: approvedDigest,
	})
	if err != nil {
		return nil, err
	}
	caller, transport := *c, *c.http
	transport.Timeout = 0
	caller.http = &transport
	data, _, err := caller.request(ctx, http.MethodPost, "/api/v1/plugins/"+url.PathEscape(name)+"/switch-version", nil, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	return data, nil
}
