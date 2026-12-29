package llm

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

// Credentials lets the assembly layer resolve tool keys by credential reference; this package does not read environment variables or business tables. An empty string means no authentication.
type Credentials func(context.Context, string) (string, error)

// ModelKey resolves provider keys from the snapshot at call time; implementations must confirm that the snapshot address is still the provider's current address to avoid sending new keys to old addresses.
// An empty string means no authentication.
type ModelKey func(context.Context, ResolvedModel) (string, error)

// Client performs one call using an explicitly provided HTTP client and key resolver.
type Client struct {
	http           *http.Client
	keys           ModelKey
	localMagpieURL string
}

// SetLocalMagpieURL overrides the local Magpie probe address for this client (intended for synthetic tests).
func (c *Client) SetLocalMagpieURL(baseURL string) {
	c.localMagpieURL = strings.TrimSpace(baseURL)
}

func (c *Client) localMagpieBaseURL() string {
	if c.localMagpieURL != "" {
		return NormalizeBaseURL(c.localMagpieURL, "magpie")
	}
	return NormalizeBaseURL(LocalMagpieBaseURL, "magpie")
}

// New creates a client; each call's context controls its time limit.
// Do not follow redirects: the standard library does not strip Anthropic and Gemini authentication headers on cross-site redirects.
func New(client *http.Client, keys ModelKey) *Client {
	if client == nil {
		client = http.DefaultClient
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{http: &c, keys: keys}
}

// protocol encodes and decodes a wire protocol; Agent and business logic only see neutral messages.
type protocol interface {
	// body encodes the complete request body; when budget is true, media retains only category placeholders for budget estimation.
	body(r Request, choice toolChoice, budget bool) (map[string]any, error)
	// conversation is the request body field carrying the conversation, stored separately during recording.
	conversation() string
	// path is the request path relative to BaseURL.
	path(r Request) string
	// headers writes fixed protocol and authentication headers; empty key means no authentication.
	headers(h http.Header, key string)
	// decode parses a non-streaming response.
	decode(raw jsontext.Value) (Response, error)
	// stream parses SSE.
	stream(reader io.Reader, emit func(Event) error) (Response, error)
}

// requestHeaderer is optionally implemented by protocols that add per-request headers (e.g. Anthropic beta flags).
type requestHeaderer interface {
	applyRequestHeaders(h http.Header, r Request)
}

// protocolFor selects adapters only from explicit configuration, never by guessing from addresses or model names.
func protocolFor(kind string) (protocol, error) {
	switch kind {
	case ProtocolResponses:
		return responsesProtocol{}, nil
	case ProtocolCompletions:
		return completionsProtocol{}, nil
	case ProtocolAnthropic:
		return anthropicProtocol{}, nil
	case ProtocolGemini:
		return geminiProtocol{}, nil
	}
	return nil, errors.ErrInvalidArgument.New("Unsupported model provider protocol")
}

// encode selects an adapter and encodes the actual request; the synthetic schemaMode=tool tool counts toward both request and budget.
func encode(r Request, budget bool) (protocol, Request, map[string]any, error) {
	p, err := protocolFor(r.Model.Protocol)
	if err != nil {
		return nil, r, nil, err
	}
	r, choice, err := schemaRequest(r)
	if err != nil {
		return nil, r, nil, err
	}
	r, err = prepareTools(r)
	if err != nil {
		return nil, r, nil, err
	}
	r = schemaPrompt(r)
	fields, err := p.body(r, choice, budget)
	return p, r, fields, err
}

// Generate calls a model once; missing a successful terminal state returns an error even after receiving partial text.
// emit processes deltas synchronously; its errors immediately stop reading without repeating the request.
// Streaming-capable models stream even with nil emit to keep the upstream connection active. Nil emit suppresses only delta delivery.
// Incremental validation checks final structured text in native and prompt modes. Body read errors are distinct from JSON syntax errors, and HTTP errors omit upstream content.
func (c *Client) Generate(ctx context.Context, request Request, emit func(Event) error) (Response, error) {
	return c.generateOnce(ctx, request, emit)
}

func (c *Client) generateOnce(ctx context.Context, request Request, emit func(Event) error) (Response, error) {
	if request.Model.Info.Kind != KindLLM {
		return Response{}, errors.ErrInvalidArgument.New("Generation requires an llm model")
	}
	if !request.Model.Info.ToolCalling && slices.ContainsFunc(request.Tools, func(t Tool) bool { return t.Kind != ToolCustom || request.Model.SupportsCustomTools() }) {
		return Response{}, errors.ErrInvalidArgument.New("Requested tools are not supported by this model")
	}
	if err := request.CheckInputBudget(); err != nil {
		return Response{}, err
	}
	p, sent, fields, err := encode(request, false)
	if err != nil {
		return Response{}, err
	}
	body, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(request.Model.BaseURL, "/")+p.path(sent), bytes.NewReader(body))
	if err != nil {
		return Response{}, errors.ErrInvalidArgument.New("Invalid provider request address")
	}
	for _, h := range request.Model.Headers {
		if !validHeader(h) {
			return Response{}, errors.ErrInvalidArgument.New("Invalid provider header")
		}
		req.Header.Add(h.Name, h.Value)
	}
	req.Header.Set("Content-Type", "application/json")
	if request.Model.Info.Streaming {
		req.Header.Set("Accept", "text/event-stream")
	}
	// Read the latest provider key at call time rather than freezing it in the execution snapshot.
	var key string
	if c.keys != nil {
		key, err = c.keys(ctx, request.Model)
		if err != nil {
			return Response{}, err
		}
	}
	p.headers(req.Header, key)
	if rh, ok := p.(requestHeaderer); ok {
		rh.applyRequestHeaders(req.Header, sent)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, context.Cause(ctx)
		}
		return Response{}, ErrTransient.Wrap(err, "Model request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, httpFailure(resp)
	}
	var result Response
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		structured := len(request.OutputSchema) > 0 && request.Model.SchemaMode != "tool" && (request.DisableTools || len(request.Tools) == 0)
		if structured {
			result, err = readStructuredStream(resp.Body, emit, p.stream)
		} else {
			result, err = p.stream(resp.Body, emit)
		}
	} else {
		data, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			if ctx.Err() != nil {
				return Response{}, context.Cause(ctx)
			}
			return Response{}, ErrTransient.Wrap(readErr, "Model response was interrupted")
		}
		var raw jsontext.Value
		if e := json.Unmarshal(data, &raw); e != nil {
			if ctx.Err() != nil {
				return Response{}, context.Cause(ctx)
			}
			if errors.Is(e, io.ErrUnexpectedEOF) {
				return Response{}, ErrTransient.Wrap(e, "Model response was interrupted")
			}
			return Response{}, ErrResponse.New("Invalid model response JSON")
		}
		result, err = p.decode(raw)
	}
	if err != nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	} else if err != nil {
		err = withResponseRequestID(err, resp.Header)
	}
	result = schemaResponse(request, result)
	if err == nil {
		result = textToolResponse(request, result)
	}
	if len(request.OutputSchema) > 0 {
		result.Text = DropOptionalNulls(request.OutputSchema, result.Text)
	}
	if len(result.Message.Parts) > 0 {
		origin := OriginOf(request.Model)
		result.Message.Origin = &origin
	}
	return result, err
}

// RequestBody returns the actual outgoing request body without keys; media must already be prepared for transport.
func RequestBody(r Request) (jsontext.Value, error) {
	_, _, fields, err := encode(r, false)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fields, json.Deterministic(true))
}

// RequestParameters returns the request envelope without conversation fields; the conversation is recorded as individual neutral messages.
func RequestParameters(r Request) (jsontext.Value, error) {
	if r.Model.Protocol == ProtocolSystemOne {
		return json.Marshal(map[string]any{"model": r.Model.ForwardID, "instructions": r.Instructions}, json.Deterministic(true))
	}
	p, _, fields, err := encode(r, true)
	if err != nil {
		return nil, err
	}
	delete(fields, p.conversation())
	return json.Marshal(fields, json.Deterministic(true))
}
