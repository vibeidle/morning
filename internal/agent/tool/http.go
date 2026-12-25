package tool

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/errors"
)

// HTTP executes an administrator-configured fixed endpoint; the model cannot rewrite its URL, method, or authentication.
type HTTP struct {
	// Client allows injecting a test or deployment transport; nil uses the standard client.
	Client *http.Client
	// Credentials resolves credential references without writing them to configuration snapshots.
	Credentials llm.Credentials
}

// ResolveHTTP validates template configuration and creates an executable instance.
func ResolveHTTP(id, name, description string, cfg HTTPToolConfig) (ResolvedTool, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return ResolvedTool{}, errors.ErrInvalidArgument.New("HTTP tool requires an HTTP URL without embedded credentials or fragment")
	}
	switch cfg.Method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return ResolvedTool{}, errors.ErrInvalidArgument.New("Unsupported HTTP tool method")
	}
	if cfg.TimeoutSeconds == 0 {
		cfg.TimeoutSeconds = 15
	}
	if cfg.TimeoutSeconds < 0 {
		return ResolvedTool{}, errors.ErrInvalidArgument.New("HTTP tool timeout must be positive")
	}
	for _, h := range cfg.Headers {
		if err := h.Validate(); err != nil {
			return ResolvedTool{}, err
		}
	}
	if _, err := CompileSchema(cfg.InputSchema); err != nil {
		return ResolvedTool{}, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return ResolvedTool{}, err
	}
	return ResolvedTool{ID: id, DefinitionID: "httptool", Name: name, Description: description, InputSchema: bytes.Clone(cfg.InputSchema), Config: raw, ReadOnly: cfg.ReadOnly, TimeoutSeconds: cfg.TimeoutSeconds}, nil
}

// Execute calls the HTTP endpoint; GET arguments are query parameters, while other methods send a JSON object.
func (h *HTTP) Execute(ctx context.Context, t ResolvedTool, args jsontext.Value) (string, error) {
	if t.DefinitionID != "httptool" {
		return "", PreDispatchError(errors.ErrInvalidArgument.New("HTTP executor requires an httptool instance"))
	}
	var cfg HTTPToolConfig
	if err := json.Unmarshal(t.Config, &cfg); err != nil {
		return "", PreDispatchError(errors.ErrInvalidArgument.New("Invalid HTTP tool configuration"))
	}
	schema, err := CompileSchema(cfg.InputSchema)
	if err != nil {
		return "", PreDispatchError(err)
	}
	if err := ValidateJSON(schema, args); err != nil {
		return "", PreDispatchError(err)
	}
	var values map[string]jsontext.Value
	if err := json.Unmarshal(args, &values); err != nil || values == nil {
		return "", PreDispatchError(errors.ErrInvalidArgument.New("HTTP tool arguments must be an object"))
	}
	if t.TimeoutSeconds <= 0 {
		return "", PreDispatchError(errors.ErrInvalidArgument.New("HTTP tool timeout must be positive"))
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.TimeoutSeconds)*time.Second)
	defer cancel()
	address := cfg.URL
	var body io.Reader = bytes.NewReader(args)
	if cfg.Method == http.MethodGet {
		u, err := url.Parse(address)
		if err != nil {
			return "", PreDispatchError(errors.ErrInvalidArgument.New("Invalid HTTP tool URL"))
		}
		query := u.Query()
		for key, value := range values {
			var text string
			if json.Unmarshal(value, &text) != nil {
				text = string(value)
			}
			query.Set(key, text)
		}
		u.RawQuery = query.Encode()
		address = u.String()
		body = nil
	}
	req, err := http.NewRequestWithContext(ctx, cfg.Method, address, body)
	if err != nil {
		return "", PreDispatchError(errors.ErrInvalidArgument.New("Invalid HTTP tool request"))
	}
	req.Header.Set("Content-Type", "application/json")
	for _, header := range cfg.Headers {
		if err := header.Validate(); err != nil {
			return "", PreDispatchError(err)
		}
		req.Header.Add(header.Name, header.Value)
	}
	if cfg.CredentialRef != "" {
		if h.Credentials == nil {
			return "", PreDispatchError(errors.ErrUnavailable.New("HTTP tool credential resolver is not configured"))
		}
		key, err := h.Credentials(ctx, cfg.CredentialRef)
		if err != nil {
			return "", PreDispatchError(err)
		}
		if key == "" {
			return "", PreDispatchError(errors.ErrUnavailable.New("HTTP tool credential is not configured"))
		}
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	if !cfg.ReadOnly {
		copy := *client
		transport := client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		copy.Transport = noReplayTransport{transport}
		client = &copy
	}
	MarkWriteStarted(ctx)
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		err = errors.ErrUpstream.Wrap(err, "HTTP tool request failed")
		if cfg.ReadOnly {
			err = Correctable(err)
		}
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := error(errors.ErrUpstream.Newf("HTTP tool returned HTTP %d", resp.StatusCode))
		if cfg.ReadOnly && resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			err = Correctable(err)
		}
		return "", err
	}
	const maxResult = 16 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResult+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		err = errors.ErrUpstream.Wrap(err, "HTTP tool response body read failed")
		if cfg.ReadOnly {
			err = Correctable(err)
		}
		return "", err
	}
	if len(data) > maxResult {
		err := error(errors.ErrResourceExhausted.New("HTTP tool result exceeds 16 MiB; use a paginated endpoint"))
		if cfg.ReadOnly {
			err = Correctable(err)
		}
		return "", err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		MarkInvalidEncoding(ctx)
	}
	return strings.ToValidUTF8(string(data), "�"), nil
}

// noReplayTransport prevents silent transport retries, including bodyless GETs, while leaving explicit redirects to the client.
type noReplayTransport struct {
	transport http.RoundTripper
}

func (t noReplayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.GetBody = nil
	if req.Body == nil || req.Body == http.NoBody {
		req.Body = io.NopCloser(http.NoBody)
	}
	return t.transport.RoundTrip(req)
}
