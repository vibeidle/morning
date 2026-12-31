package http

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	minCallFunctionWriteTimeout = 40 * time.Second
	executeCallWriteTimeout     = 240 * time.Second
	mcpCallWriteTimeout         = 615 * time.Second
)

// CatalogService is the shared JSON discovery and execution boundary.
type CatalogService interface {
	Search(context.Context, model.ToolQuery) (model.ToolSearch, error)
	Call(context.Context, string, string, jsontext.Value) (string, error)
}

// SetCatalog injects the function catalog before serving requests.
func (s *Service) SetCatalog(c CatalogService) { s.catalog = c }

func (s *Service) catalogContext(c *gin.Context) (context.Context, bool) {
	if s.catalog == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Tool catalog is unavailable"))
		return nil, false
	}
	p := auth.FromContext(c.Request.Context())
	caller := model.ToolCallerFrom(c.Request.Context())
	ctx := morningtool.WithAccess(c.Request.Context(), morningtool.Access{Subject: p.Subject, Management: p.IsAdmin(), ExecutionID: p.Subject})
	return model.WithToolCaller(ctx, caller.Kind, caller.ID), true
}

// handleSearchTools discovers callable JSON functions.
//
//	@Summary		List matching functions
//	@Description	Administrator only. Shared keys discover tools through the Channel endpoints.
//	@Description	names (1 to 5 exact names, repeatable) returns their complete declarations and lists absent ones in missing. Otherwise q matches any of 1 to 8 case-insensitive keywords (at most 256 bytes) against names, tags and descriptions, folding common English singular/plural forms; exact names rank first, then weighted relevance discounting common keywords. domain, kind (read or write) and channel (ID, alias or name) narrow the set. The top 5 return complete schemas, matches 6 to 20 return one-line summaries in more, and truncated marks further matches. Channel extension tools carry channel; standard protocol tools and offline Channels are never listed. Discovery never grants execution permission.
//	@ID				searchTools
//	@Tags			Tool
//	@Param			q		query	string		false	"Keywords in the semantic name, tags or description"	maxlength(256)
//	@Param			names	query	[]string	false	"Exact names whose complete declarations are returned"	collectionFormat(multi)
//	@Param			domain	query	string		false	"Discovery domain: a builtin domain, plugin package or channel"
//	@Param			kind	query	string		false	"Effect kind"	Enums(read, write)
//	@Param			channel	query	string		false	"Channel ID, alias or name"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ToolSearchResp]
//	@Failure		default	{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/toolcatalog [get]
func (s *Service) handleSearchTools(c *gin.Context) {
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	result, err := s.catalog.Search(ctx, model.ToolQuery{Names: c.QueryArray("names"), Q: c.Query("q"), Domain: c.Query("domain"), Kind: c.Query("kind"), Channel: c.Query("channel")})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := ToolSearchResp{Items: []CatalogToolResp{}, More: []ToolSummaryResp{}, Missing: result.Missing, Truncated: result.Truncated}
	for _, t := range result.Items {
		out.Items = append(out.Items, CatalogToolResp{Name: t.Name, Channel: t.Channel, Source: t.Source, Builtin: t.Builtin, Domain: t.Domain, Description: t.Description, Tags: t.Tags, InputKind: t.InputKind, Format: toolFormatResp(t.Format), InputSchema: t.InputSchema, ReadOnly: t.ReadOnly, OutputSchema: t.OutputSchema, ChatEntry: t.ChatEntry, OutputKind: t.OutputKind})
	}
	for _, t := range result.More {
		out.More = append(out.More, ToolSummaryResp{Name: t.Name, Channel: t.Channel, ReadOnly: t.ReadOnly, Summary: t.Summary})
	}
	basehttp.Success(c, out)
}

// handleCallFunction executes one JSON function through the same target boundary as Chat.
//
//	@Summary		Call a function
//	@Description	Administrator only. Shared keys call declared tools through the Channel's call endpoint.
//	@Description	Resolve and reauthorize the actual target on every call, then validate function objects against their schema or raw strings with the registered parser. A Channel extension tool is named by its source name with channel set to the Channel ID, alias or name; an ambiguous alias fails with the candidate IDs and an offline Channel fails as unavailable. Standard protocol tools are not callable this way. Execute once without retries; output preserves target text or serialized JSON, including known partial results on failure. Identity and management authority come only from authentication.
//	@ID				callFunction
//	@Tags			Tool
//	@Param			X-Call-ID	header	string			false	"Optional call_ UUIDv7 TypeID; invalid returns 400; response headers return the actual value"
//	@Param			body		body	CallFunctionReq	true	"Function name and args (object for JSON functions, string for raw tools); library writes use target-specific transport budgets"
//	@Accept			json
//	@Produce		json
//	@Success		200		{object}	SuccessResp[CallFunctionResp]
//	@Header			200		{string}	X-Call-ID	"Actual call ID"
//	@Failure		default	{object}	FailureResp[CallFunctionResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/call [post]
func (s *Service) handleCallFunction(c *gin.Context) {
	if _, ok := callIDFrom(c); !ok {
		return
	}
	var in CallFunctionReq
	var normalize func(string) string
	if ctxNorm, ok := s.catalog.(interface {
		NormalizeCallName(context.Context, string) string
	}); ok {
		normalize = func(name string) string { return ctxNorm.NormalizeCallName(c.Request.Context(), name) }
	} else if normalizer, ok := s.catalog.(interface{ NormalizeBuiltinName(string) string }); ok {
		normalize = normalizer.NormalizeBuiltinName
	}
	if !readCallJSONNormalized(c, &in, normalize) {
		return
	}
	if in.RequestKey != "" && !base.ValidKey(in.RequestKey) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid requestKey"))
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Now().Add(s.callFunctionWriteTimeout(in.Name, in.Channel) + 5*time.Second))
	if in.RequestKey != "" {
		ctx = morningtool.WithRequestKey(ctx, "request:"+in.RequestKey)
	}
	result, err := s.catalog.Call(ctx, in.Name, in.Channel, in.Args)
	_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err != nil {
		if result != "" {
			basehttp.FailData(c, err, CallFunctionResp{Output: result})
		} else {
			basehttp.Fail(c, err)
		}
		return
	}
	basehttp.Success(c, CallFunctionResp{Output: result})
}

func (s *Service) callFunctionWriteTimeout(name, channel string) time.Duration {
	timeout := minCallFunctionWriteTimeout
	switch {
	case channel != "":
		if s.channels != nil {
			timeout = max(timeout, s.channels.ToolTimeoutMax())
			if base.ChannelID(channel).Validate() == nil {
				timeout = max(timeout, s.channels.ToolCallTimeout(base.ChannelID(channel), name))
			}
		}
	case name == "plugin.install", name == "plugin.list":
		timeout = max(timeout, pluginSourceOperationTimeout)
	case model.IsMCPServerTool(name):
		timeout = max(timeout, mcpCallWriteTimeout)
	case name == "execute", model.PluginToolName(name):
		timeout = max(timeout, executeCallWriteTimeout)
	}
	return timeout
}
