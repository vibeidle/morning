package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

// Mode selects the MCP tool surface exposed on an endpoint.
type Mode string

const (
	// ModeFull flattens authorized morning built-in tools (underscore aliases) alongside search, call, and execute.
	ModeFull Mode = "full"
	// ModeCompact exposes only search, call, and execute for minimal context consumption.
	ModeCompact Mode = "compact"
	// OnDemandQueryParam is the HTTP query parameter selecting MCP tool-surface mode.
	OnDemandQueryParam = "tools"
	// OnDemandQueryValue selects on-demand compact mode exposing only search, call, and execute.
	OnDemandQueryValue = "on-demand"
)

const (
	searchInputSchema  = `{"type":"object","properties":{"q":{"type":"string"},"names":{"type":"array","items":{"type":"string"}},"domain":{"type":"string"},"kind":{"enum":["read","write"]},"channel":{"type":"string"}}}`
	callInputSchema    = `{"type":"object","required":["name","args"],"properties":{"name":{"type":"string"},"args":{"type":"object"},"channel":{"type":"string"}}}`
	executeInputSchema = `{"type":"object","required":["code"],"properties":{"code":{"type":"string"},"input":{}}}`
)

// MaxRequestBodyBytes exceeds morning's largest catalog envelope (plugin.install / table.batch / doc.write)
// plus JSON-RPC framing overhead while individual tool calls enforce model.LibraryEnvelopeLimit.
func MaxRequestBodyBytes() int64 {
	return max(
		model.LibraryEnvelopeLimit("plugin.install"),
		model.LibraryEnvelopeLimit("table.batch"),
		model.LibraryEnvelopeLimit("doc.write"),
	) + 64<<10
}

// Catalog is the narrow discovery and execution boundary required by the MCP server.
type Catalog interface {
	Search(context.Context, model.ToolQuery) (model.ToolSearch, error)
	Call(context.Context, string, string, jsontext.Value) (string, error)
	BuiltinDefinitions() []agenttool.ToolDefinition
	NormalizeBuiltinName(string) string
	BuiltinAlias(string) (string, bool)
}

// MessageReader reads one authorized message for morning:// message resource requests.
type MessageReader func(ctx context.Context, channelID base.ChannelID, sessionID, messageID string) (any, error)

// Config configures a stateless Streamable HTTP MCP server instance.
type Config struct {
	Mode     Mode
	Version  string
	Catalog  Catalog
	Messages MessageReader
	Logger   *zerolog.Logger
}

type httpRequestCtxKey struct{}

// NewHTTPHandler constructs morning's stateless Streamable HTTP MCP handler with
// reverse-proxy compatibility, raised body limits matching morning's envelope budgets,
// and request-context propagation across all negotiated MCP protocol versions.
func NewHTTPHandler(getServer func(*http.Request) *sdkmcp.Server) http.Handler {
	inner := sdkmcp.NewStreamableHTTPHandler(getServer, &sdkmcp.StreamableHTTPOptions{
		Stateless:                    true,
		DisableLocalhostProtection:   true,
		MaxRequestBodyBytes:          MaxRequestBodyBytes(),
		PropagateRequestCancellation: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCtx := r.Context()
		inner.ServeHTTP(w, r.WithContext(context.WithValue(reqCtx, httpRequestCtxKey{}, reqCtx)))
	})
}

func propagateHTTPRequestCancellation(next sdkmcp.MethodHandler) sdkmcp.MethodHandler {
	return func(ctx context.Context, method string, req sdkmcp.Request) (sdkmcp.Result, error) {
		reqCtx, ok := ctx.Value(httpRequestCtxKey{}).(context.Context)
		if !ok || reqCtx == nil || reqCtx.Done() == nil {
			return next(ctx, method, req)
		}
		callCtx, cancel := context.WithCancelCause(ctx)
		stop := context.AfterFunc(reqCtx, func() {
			cancel(context.Cause(reqCtx))
		})
		defer func() {
			stop()
			cancel(nil)
		}()
		if reqCtx.Err() != nil {
			cancel(context.Cause(reqCtx))
		}
		return next(callCtx, method, req)
	}
}

// NewServer builds a configured go-sdk MCP server for Full or Compact mode.
func NewServer(cfg Config) *sdkmcp.Server {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "morning",
		Title:   "morning",
		Version: cmp.Or(cfg.Version, version.Current()),
	}, &sdkmcp.ServerOptions{
		Instructions: Instructions,
		Capabilities: &sdkmcp.ServerCapabilities{
			Tools:     &sdkmcp.ToolCapabilities{},
			Resources: &sdkmcp.ResourceCapabilities{},
		},
		SetCacheable: func(_ context.Context, _ sdkmcp.Request, c *sdkmcp.Cacheable) {
			c.CacheScope = "private"
		},
	})

	server.AddReceivingMiddleware(propagateHTTPRequestCancellation)
	registerMetaTools(server, cfg.Catalog)
	if cfg.Mode == ModeFull && cfg.Catalog != nil {
		registerBuiltinTools(server, cfg.Catalog, cfg.Logger)
	}
	registerMessageResource(server, cfg.Messages)
	return server
}

func registerMetaTools(server *sdkmcp.Server, catalog Catalog) {
	searchSchema, _ := parseObjectSchema(jsontext.Value(searchInputSchema))
	server.AddTool(&sdkmcp.Tool{
		Name:        "search",
		Title:       "Search tools",
		Description: "Find tools by q (keywords) or exact names; filter by domain, kind (read|write) or channel.",
		InputSchema: searchSchema,
		Annotations: &sdkmcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		if catalog == nil {
			return toolErrorResult("", errors.ErrUnavailable.New("Tool catalog is unavailable")), nil
		}
		rawArgs := normalizeToolArgs(req.Params.Arguments)
		if int64(len(rawArgs)) > model.LibraryEnvelopeLimit("search") {
			return toolErrorResult("", errors.ErrBadRequest.New("Tool arguments exceed the target transport budget")), nil
		}
		var query model.ToolQuery
		if err := json.Unmarshal(rawArgs, &query, json.RejectUnknownMembers(true)); err != nil {
			return toolErrorResult("", errors.ErrInvalidArgument.Wrap(err, "Invalid search arguments")), nil
		}
		res, err := catalog.Search(ctx, query)
		if err != nil {
			return toolErrorResult("", err), nil
		}
		encoded, err := json.Marshal(res, base.LocalTimes)
		if err != nil {
			return toolErrorResult("", err), nil
		}
		return toolSuccessResult(string(encoded)), nil
	})

	callSchema, _ := parseObjectSchema(jsontext.Value(callInputSchema))
	server.AddTool(&sdkmcp.Tool{
		Name:        "call",
		Title:       "Call tool",
		Description: "Run one tool by name with args; pass channel for a Channel tool. Built-in tools accept both dotted internal names and underscore aliases.",
		InputSchema: callSchema,
		Annotations: &sdkmcp.ToolAnnotations{ReadOnlyHint: false},
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		if catalog == nil {
			return toolErrorResult("", errors.ErrUnavailable.New("Tool catalog is unavailable")), nil
		}
		rawArgs := normalizeToolArgs(req.Params.Arguments)
		var in struct {
			Name    string         `json:"name"`
			Args    jsontext.Value `json:"args"`
			Channel string         `json:"channel"`
		}
		if err := json.Unmarshal(rawArgs, &in, json.RejectUnknownMembers(true)); err != nil {
			return toolErrorResult("", errors.ErrInvalidArgument.Wrap(err, "Invalid call arguments")), nil
		}
		if strings.TrimSpace(in.Name) == "" {
			return toolErrorResult("", errors.ErrInvalidArgument.New("name is required")), nil
		}
		if len(in.Args) == 0 || in.Args.Kind() != '{' {
			return toolErrorResult("", errors.ErrInvalidArgument.New("args must be a JSON object")), nil
		}
		targetName := in.Name
		if in.Channel == "" {
			if ctxNorm, ok := catalog.(interface {
				NormalizeCallName(context.Context, string) string
			}); ok {
				targetName = ctxNorm.NormalizeCallName(ctx, in.Name)
			} else {
				targetName = catalog.NormalizeBuiltinName(in.Name)
			}
		}
		if int64(len(in.Args)) > model.LibraryEnvelopeLimit(targetName) {
			return toolErrorResult("", errors.ErrBadRequest.New("Tool arguments exceed the target transport budget")), nil
		}
		output, err := catalog.Call(ctx, in.Name, in.Channel, in.Args)
		if err != nil {
			return toolErrorResult(output, err), nil
		}
		return toolSuccessResult(output), nil
	})

	execSchema, _ := parseObjectSchema(jsontext.Value(executeInputSchema))
	server.AddTool(&sdkmcp.Tool{
		Name:        "execute",
		Title:       "Execute script",
		Description: "Run a JS/TS module whose default export maps input to JSON. Use morning.call(name, args, {channel}) for tools, morning.llm.generate and morning.agent.run for models. No filesystem, network or ask_user.",
		InputSchema: execSchema,
		Annotations: &sdkmcp.ToolAnnotations{ReadOnlyHint: false},
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		if catalog == nil {
			return toolErrorResult("", errors.ErrUnavailable.New("Tool catalog is unavailable")), nil
		}
		rawArgs := normalizeToolArgs(req.Params.Arguments)
		if int64(len(rawArgs)) > model.LibraryEnvelopeLimit("execute") {
			return toolErrorResult("", errors.ErrBadRequest.New("Tool arguments exceed the target transport budget")), nil
		}
		output, err := catalog.Call(ctx, "execute", "", rawArgs)
		if err != nil {
			return toolErrorResult(output, err), nil
		}
		return toolSuccessResult(output), nil
	})
}

func registerBuiltinTools(server *sdkmcp.Server, catalog Catalog, logger *zerolog.Logger) {
	for _, def := range catalog.BuiltinDefinitions() {
		if def.RequiresConfig || def.Kind == llm.ToolCustom {
			continue
		}
		if def.ID == "ask_user" || def.ID == "search" || def.ID == "call" || def.ID == "execute" {
			continue
		}
		if strings.HasPrefix(def.ID, "mcp.") {
			continue
		}
		alias, ok := catalog.BuiltinAlias(def.ID)
		if !ok || alias == "" {
			if logger != nil {
				logger.Warn().Str("tool", def.ID).Msg("skipping MCP built-in tool without registered alias")
			}
			continue
		}
		schemaObj, ok := parseObjectSchema(def.InputSchema)
		if !ok {
			if logger != nil {
				logger.Warn().Str("tool", def.ID).Str("alias", alias).Msg("skipping MCP built-in tool with non-object input schema")
			}
			continue
		}
		internalID := def.ID
		server.AddTool(&sdkmcp.Tool{
			Name:        alias,
			Title:       def.Name,
			Description: def.Description,
			InputSchema: schemaObj,
			Annotations: &sdkmcp.ToolAnnotations{ReadOnlyHint: def.ReadOnly},
		}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			rawArgs := normalizeToolArgs(req.Params.Arguments)
			if int64(len(rawArgs)) > model.LibraryEnvelopeLimit(internalID) {
				return toolErrorResult("", errors.ErrBadRequest.New("Tool arguments exceed the target transport budget")), nil
			}
			output, err := catalog.Call(ctx, internalID, "", rawArgs)
			if err != nil {
				return toolErrorResult(output, err), nil
			}
			return toolSuccessResult(output), nil
		})
	}
}

func registerMessageResource(server *sdkmcp.Server, reader MessageReader) {
	server.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		Name:        "message",
		Title:       "morning message",
		Description: "Read a single morning message by its canonical morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId} URI. Each opaque ID component must be independently percent-encoded.",
		MIMEType:    "application/json",
		URITemplate: MessageResourceTemplate,
	}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		if reader == nil {
			return nil, resourceError(req.Params.URI, errors.ErrUnavailable.New("Message service is unavailable"))
		}
		ref, err := ParseMessageURI(req.Params.URI)
		if err != nil {
			return nil, resourceError(req.Params.URI, err)
		}
		msg, err := reader(ctx, base.ChannelID(ref.ChannelID), ref.SessionID, ref.MessageID)
		if err != nil {
			return nil, resourceError(req.Params.URI, err)
		}
		encoded, err := json.Marshal(msg, base.LocalTimes)
		if err != nil {
			return nil, resourceError(req.Params.URI, err)
		}
		return &sdkmcp.ReadResourceResult{
			Contents: []*sdkmcp.ResourceContents{{
				URI:      req.Params.URI,
				MIMEType: "application/json",
				Text:     string(encoded),
			}},
		}, nil
	})
}

func parseObjectSchema(raw jsontext.Value) (map[string]any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, false
	}
	typ, _ := obj["type"].(string)
	if typ != "object" {
		return nil, false
	}
	return obj, true
}

func normalizeToolArgs(raw []byte) jsontext.Value {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return jsontext.Value(`{}`)
	}
	return jsontext.Value(trimmed)
}

func toolSuccessResult(output string) *sdkmcp.CallToolResult {
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: output},
		},
	}
}

func toolErrorResult(partialOutput string, err error) *sdkmcp.CallToolResult {
	msg := errors.Describe(err).Text()
	if partialOutput != "" {
		msg = msg + "\n\nPartial output:\n" + partialOutput
	}
	return &sdkmcp.CallToolResult{
		IsError: true,
		Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: msg},
		},
	}
}

func resourceError(uri string, err error) error {
	report := errors.Describe(err)
	switch report.Kind {
	case errors.InvalidArgument, errors.BadRequest:
		return &jsonrpc.Error{
			Code:    jsonrpc.CodeInvalidParams,
			Message: report.Text(),
		}
	case errors.NotFound:
		return sdkmcp.ResourceNotFoundError(uri)
	default:
		return &jsonrpc.Error{
			Code:    jsonrpc.CodeInternalError,
			Message: report.Text(),
		}
	}
}
