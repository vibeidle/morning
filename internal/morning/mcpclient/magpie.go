package mcpclient

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultMagpieBaseURL       = "http://127.0.0.1:3425"
	defaultMagpieTimeout       = 3 * time.Second
	maxMagpieResponseBytes     = 1 << 20 // 1 MiB
	magpieHubPath              = "/mcp/magpie/hub"
	magpieHubSlug              = "magpie-hub"
	magpieHubName              = "Magpie MCP Hub"
	magpieSuggestedModeOnDem   = "on_demand"
	magpieEndpointKindServer   = "server"
	magpieEndpointKindSignedIn = "signed_in"
	magpieEndpointKindHub      = "hub"
)

// MagpieDiscoverOptions configures local or remote Magpie gateway discovery.
type MagpieDiscoverOptions struct {
	BaseURL             string
	APIKey              string
	Version             string
	GatewayFileOverride string
	XDGConfigHome       string
	ExistingURLs        map[string]string
	Timeout             time.Duration
}

// MagpieEndpoint describes a single MCP endpoint exposed by a Magpie gateway.
type MagpieEndpoint struct {
	Kind             string `json:"kind"`
	Slug             string `json:"slug"`
	Name             string `json:"name"`
	URL              string `json:"url"`
	Path             string `json:"path,omitempty"`
	Description      string `json:"description,omitempty"`
	SuggestedMode    string `json:"suggestedMode,omitempty"`
	ExistingServerID string `json:"existingServerID,omitempty"`
}

// MagpieDiscoverResult summarizes the outcome of probing a Magpie gateway.
type MagpieDiscoverResult struct {
	Found       bool             `json:"found"`
	RequiresKey bool             `json:"requiresKey,omitempty"`
	BaseURL     string           `json:"baseURL"`
	Version     string           `json:"version,omitempty"`
	MCPHub      bool             `json:"mcpHub,omitempty"`
	Servers     []MagpieEndpoint `json:"servers,omitempty"`
	SignedIn    []MagpieEndpoint `json:"signedIn,omitempty"`
	Hub         *MagpieEndpoint  `json:"hub,omitempty"`
	Error       string           `json:"error,omitempty"`
}

type magpieGatewayFile struct {
	Addr string `json:"addr"`
}

type magpieV1Response struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	MCPHub  bool   `json:"mcp_hub"`
}

type magpieMCPEntry struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Path        string `json:"path"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

type magpieMCPResponse struct {
	Servers   []magpieMCPEntry `json:"servers"`
	SignedIn  []magpieMCPEntry `json:"signedIn"`
	SignedIn2 []magpieMCPEntry `json:"signed_in"`
}

// DiscoverMagpie probes a Magpie gateway and returns discovered MCP endpoints without
// ever returning an unhandled error (unreachable or non-Magpie targets return Found: false).
func DiscoverMagpie(ctx context.Context, opts MagpieDiscoverOptions) MagpieDiscoverResult {
	baseURL := strings.TrimSpace(opts.BaseURL)
	if baseURL == "" {
		baseURL = resolveMagpieBaseURL(opts.GatewayFileOverride, opts.XDGConfigHome)
	}
	baseURL = strings.TrimRight(baseURL, "/")

	redactor := NewSecretRedactor(baseURL, nil, opts.APIKey)

	if _, err := ValidateEndpointURL(baseURL); err != nil {
		return MagpieDiscoverResult{
			Found:   false,
			BaseURL: baseURL,
			Error:   redactor.SanitizeError(err),
		}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultMagpieTimeout
	}
	client := newMagpieHTTPClient(opts.Version, timeout)

	v1Status, v1Body, err := magpieGET(ctx, client, baseURL+"/v1", "")
	if err != nil {
		return MagpieDiscoverResult{
			Found:   false,
			BaseURL: baseURL,
			Error:   redactor.SanitizeError(err),
		}
	}
	if v1Status != http.StatusOK {
		return MagpieDiscoverResult{
			Found:   false,
			BaseURL: baseURL,
			Error:   fmt.Sprintf("Endpoint returned HTTP %d", v1Status),
		}
	}

	var v1Info magpieV1Response
	if err := json.Unmarshal(v1Body, &v1Info); err != nil || v1Info.Name != "magpie" {
		return MagpieDiscoverResult{
			Found:   false,
			BaseURL: baseURL,
			Error:   "Target endpoint is not a Magpie gateway",
		}
	}

	result := MagpieDiscoverResult{
		Found:   true,
		BaseURL: baseURL,
		Version: v1Info.Version,
		MCPHub:  v1Info.MCPHub,
	}

	mcpStatus, mcpBody, err := magpieGET(ctx, client, baseURL+"/v1/magpie/mcp", strings.TrimSpace(opts.APIKey))
	if err != nil {
		result.Error = redactor.SanitizeError(err)
		return result
	}
	if mcpStatus == http.StatusUnauthorized {
		result.RequiresKey = true
		return result
	}
	if mcpStatus != http.StatusOK {
		result.Error = fmt.Sprintf("Magpie MCP listing returned HTTP %d", mcpStatus)
		return result
	}

	var mcpResp magpieMCPResponse
	if err := json.Unmarshal(mcpBody, &mcpResp); err != nil {
		result.Error = "Invalid JSON response from Magpie MCP listing"
		return result
	}

	existingLookup := normalizeExistingURLs(opts.ExistingURLs)

	if len(mcpResp.Servers) > 0 {
		result.Servers = make([]MagpieEndpoint, 0, len(mcpResp.Servers))
		for _, entry := range mcpResp.Servers {
			ep, ok := buildMagpieEndpoint(baseURL, magpieEndpointKindServer, entry, existingLookup)
			if ok {
				result.Servers = append(result.Servers, ep)
			}
		}
	}

	signedInEntries := mcpResp.SignedIn
	if len(signedInEntries) == 0 && len(mcpResp.SignedIn2) > 0 {
		signedInEntries = mcpResp.SignedIn2
	}
	if len(signedInEntries) > 0 {
		result.SignedIn = make([]MagpieEndpoint, 0, len(signedInEntries))
		for _, entry := range signedInEntries {
			ep, ok := buildMagpieEndpoint(baseURL, magpieEndpointKindSignedIn, entry, existingLookup)
			if ok {
				result.SignedIn = append(result.SignedIn, ep)
			}
		}
	}

	if v1Info.MCPHub {
		hubURL := baseURL + magpieHubPath
		result.Hub = &MagpieEndpoint{
			Kind:             magpieEndpointKindHub,
			Slug:             magpieHubSlug,
			Name:             magpieHubName,
			URL:              hubURL,
			Path:             magpieHubPath,
			SuggestedMode:    magpieSuggestedModeOnDem,
			ExistingServerID: existingLookup[normalizeMatchURL(hubURL)],
		}
	}

	return result
}

func newMagpieHTTPClient(version string, timeout time.Duration) *http.Client {
	rt := &mcpRoundTripper{
		base:             newSafeTransport(),
		userAgent:        formatUserAgent(version),
		maxResponseBytes: maxMagpieResponseBytes,
	}
	return &http.Client{
		Transport: rt,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func magpieGET(ctx context.Context, client *http.Client, targetURL, apiKey string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func resolveMagpieBaseURL(gatewayFileOverride, xdgConfigHome string) string {
	path := strings.TrimSpace(gatewayFileOverride)
	if path == "" {
		cfgDir := strings.TrimSpace(xdgConfigHome)
		if cfgDir == "" {
			cfgDir = strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")) //nolint:forbidigo // Magpie stores gateway.json under XDG_CONFIG_HOME per XDG Base Directory spec.
		}
		if cfgDir == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				cfgDir = filepath.Join(home, ".config")
			}
		}
		if cfgDir != "" {
			path = filepath.Join(cfgDir, "magpie", "gateway.json")
		}
	}
	if path == "" {
		return defaultMagpieBaseURL
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return defaultMagpieBaseURL
	}
	var gw magpieGatewayFile
	if err := json.Unmarshal(raw, &gw); err != nil {
		return defaultMagpieBaseURL
	}
	if normalized := normalizeGatewayAddr(gw.Addr); normalized != "" {
		return normalized
	}
	return defaultMagpieBaseURL
}

func normalizeGatewayAddr(addr string) string {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" {
			return ""
		}
		host := u.Hostname()
		port := u.Port()
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		if port != "" {
			u.Host = net.JoinHostPort(host, port)
		} else {
			u.Host = host
		}
		return strings.TrimRight(u.String(), "/")
	}

	host, port, err := net.SplitHostPort(trimmed)
	if err != nil || port == "" {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func buildMagpieEndpoint(baseURL, kind string, entry magpieMCPEntry, existing map[string]string) (MagpieEndpoint, bool) {
	path := strings.TrimSpace(entry.Path)
	var fullURL string
	if path != "" {
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		fullURL = baseURL + path
	} else {
		fullURL = strings.TrimSpace(entry.URL)
		if fullURL == "" {
			return MagpieEndpoint{}, false
		}
	}
	slug := sanitizeMagpieSlug(firstNonEmpty(entry.Slug, entry.Name, pathLastSegment(path)))
	name := firstNonEmpty(entry.Title, entry.Name, entry.Slug, slug)
	return MagpieEndpoint{
		Kind:             kind,
		Slug:             slug,
		Name:             name,
		URL:              fullURL,
		Path:             path,
		Description:      entry.Description,
		SuggestedMode:    magpieSuggestedModeOnDem,
		ExistingServerID: existing[normalizeMatchURL(fullURL)],
	}, true
}

func sanitizeMagpieSlug(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return "magpie"
	}
	var b strings.Builder
	b.Grow(len(lower))
	for i := range len(lower) {
		c := lower[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		} else if c == ' ' || c == '/' || c == '.' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "magpie"
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

func pathLastSegment(p string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(p), "/")
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 && idx+1 < len(trimmed) {
		return trimmed[idx+1:]
	}
	return trimmed
}

func normalizeExistingURLs(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for u, id := range in {
		out[normalizeMatchURL(u)] = id
	}
	return out
}

func normalizeMatchURL(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}
