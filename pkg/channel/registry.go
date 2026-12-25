package channel

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// Handler executes one call; side effects should use Detach to escape request cancellation.
type Handler func(context.Context, *Call) error

type registeredTool struct {
	spec    model.ToolSpec
	schema  *jsonschema.Schema
	handler Handler
}

// Tool registers a validated declaration and handler before startup.
func (service *Service) Tool(spec model.ToolSpec, handler Handler) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.running {
		return errors.ErrConflict.New("Register tools before Run.")
	}
	if handler == nil {
		return errors.ErrInvalidArgument.New("Tool handler is required.")
	}
	if _, exists := service.tools[spec.Name]; exists {
		return errors.ErrConflict.New("Duplicate tool name.")
	}
	spec, schema, err := model.CompileTool(spec)
	if err != nil {
		return err
	}
	service.tools[spec.Name] = registeredTool{spec: spec, schema: schema, handler: handler}
	return nil
}

// Handle registers a standard tool; custom names must use Tool to provide a schema.
func (service *Service) Handle(name string, handler Handler) error {
	spec, ok := model.StandardTool(name)
	if !ok {
		return errors.ErrInvalidArgument.New("Handle requires a standard tool name.")
	}
	return service.Tool(spec, handler)
}

// Use wraps all downstream routes in registration order before startup.
func (service *Service) Use(middleware func(http.Handler) http.Handler) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.running {
		return errors.ErrConflict.New("Register middleware before Run.")
	}
	if middleware == nil {
		return errors.ErrInvalidArgument
	}
	service.middleware = append(service.middleware, middleware)
	service.handler = nil
	return nil
}

// Files registers the raw content handler for GET/HEAD /files/*.
func (service *Service) Files(handler http.Handler) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.running {
		return errors.ErrConflict.New("Register files before Run.")
	}
	if handler == nil {
		return errors.ErrInvalidArgument
	}
	service.files = handler
	return nil
}

// ServeHTTP exposes registry-generated tools, call, and file routes for reuse in local tests.
func (service *Service) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	service.mu.Lock()
	if service.handler == nil {
		middleware := slices.Clone(service.middleware)
		service.handler = sync.OnceValue(func() http.Handler {
			var handler http.Handler = http.HandlerFunc(service.serveTools)
			for _, wrap := range slices.Backward(middleware) {
				handler = wrap(handler)
			}
			return handler
		})
	}
	handler := service.handler
	service.mu.Unlock()
	handler().ServeHTTP(writer, request)
}

func (service *Service) serveTools(writer http.ResponseWriter, request *http.Request) {
	fail := func(err error) { writeToolError(writer, request, err, nil) }
	switch {
	case request.URL.Path == "/tools":
		if request.Method != "GET" {
			channelhttp.WriteResponse(writer, request, 405, channelhttp.Response{Code: "common.method_not_allowed", Message: "Method not allowed."})
			return
		}
		service.mu.Lock()
		items := make([]model.ToolSpec, 0, len(service.tools))
		for _, tool := range service.tools {
			items = append(items, tool.spec)
		}
		service.mu.Unlock()
		slices.SortFunc(items, func(first, second model.ToolSpec) int { return strings.Compare(first.Name, second.Name) })
		channelhttp.Write(writer, request, struct {
			Items []model.ToolSpec `json:"items"`
		}{items}, nil)
	case request.URL.Path == "/call":
		if request.Method != "POST" {
			channelhttp.WriteResponse(writer, request, 405, channelhttp.Response{Code: "common.method_not_allowed", Message: "Method not allowed."})
			return
		}
		call := &Call{Request: request, writer: writer}
		if err := channelhttp.Read(writer, request, call); err != nil {
			fail(err)
			return
		}
		if !id.ValidTypeID(call.CallID, "call") {
			fail(errors.ErrInvalidArgument.New("Invalid callID."))
			return
		}
		service.mu.Lock()
		tool, ok := service.tools[call.Name]
		service.mu.Unlock()
		if !ok {
			fail(ToolNotFound())
			return
		}
		if call.Stream && !tool.spec.Stream || call.Name == model.ToolSyncPull && !call.Stream {
			fail(errors.ErrInvalidArgument.New("Unsupported stream mode."))
			return
		}
		if len(call.Arguments) == 0 {
			call.Arguments = jsontext.Value(`{}`)
		}
		if !object(call.Arguments) {
			fail(errors.ErrInvalidArgument.New("Arguments must be an object."))
			return
		}
		if call.Name == model.ToolSessionList {
			filter, found, err := sessionListFilter(call.Arguments)
			if err != nil {
				fail(errors.ErrInvalidArgument.New("Invalid filter."))
				return
			}
			if found {
				if err := model.ValidateSessionFilter(tool.schema, filter); err != nil {
					fail(err)
					return
				}
			}
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(call.Arguments))
		if err != nil || tool.schema.Validate(value) != nil {
			fail(errors.ErrInvalidArgument.New("Arguments do not match inputSchema."))
			return
		}
		err = tool.handler(request.Context(), call)
		if call.sse != nil {
			if err != nil {
				_ = call.sse.Error(err, nil)
			} else {
				_ = call.sse.Done(struct{}{})
			}
			call.sse.Close()
			return
		}
		if err != nil && !call.written {
			fail(err)
		} else if !call.written {
			fail(errors.ErrInternal.New("Tool handler returned without a result."))
		}
	case request.URL.Path == "/resources":
		if request.Method != http.MethodGet {
			channelhttp.WriteResponse(writer, request, 405, channelhttp.Response{Code: "common.method_not_allowed", Message: "Method not allowed."})
			return
		}
		cursor := request.URL.Query().Get("cursor")
		service.mu.Lock()
		all := make([]model.ResourceSpec, 0, len(service.resources))
		for _, res := range service.resources {
			all = append(all, cloneResourceSpec(res.spec))
		}
		service.mu.Unlock()
		slices.SortFunc(all, func(first, second model.ResourceSpec) int { return strings.Compare(first.URI, second.URI) })
		items := make([]model.ResourceSpec, 0, min(len(all), defaultResourcePageSize))
		for _, item := range all {
			if cursor != "" && item.URI <= cursor {
				continue
			}
			items = append(items, item)
		}
		var nextCursor string
		if len(items) > defaultResourcePageSize {
			items = items[:defaultResourcePageSize]
			nextCursor = items[len(items)-1].URI
		}
		channelhttp.Write(writer, request, model.ResourceListResult{Resources: items, NextCursor: nextCursor}, nil)
	case request.URL.Path == "/resources/read":
		if request.Method != http.MethodPost {
			channelhttp.WriteResponse(writer, request, 405, channelhttp.Response{Code: "common.method_not_allowed", Message: "Method not allowed."})
			return
		}
		var req struct {
			URI string `json:"uri"`
		}
		if err := channelhttp.Read(writer, request, &req); err != nil {
			fail(err)
			return
		}
		if strings.TrimSpace(req.URI) == "" {
			fail(errors.ErrInvalidArgument.New("Resource URI is required."))
			return
		}
		service.mu.Lock()
		res, ok := service.resources[req.URI]
		service.mu.Unlock()
		if !ok {
			fail(errors.ErrNotFound.New("Resource not found."))
			return
		}
		content, err := res.handler(request.Context())
		if err != nil {
			fail(err)
			return
		}
		if content.URI == "" {
			content.URI = req.URI
		} else if content.URI != req.URI {
			fail(errors.ErrInternal.New("Resource handler returned mismatched URI."))
			return
		}
		if content.MIMEType == "" {
			content.MIMEType = res.spec.MIMEType
		}
		channelhttp.Write(writer, request, model.ResourceReadResult{Contents: []model.ResourceContent{content}}, nil)
	case strings.HasPrefix(request.URL.Path, "/files/"):
		if request.Method != "GET" && request.Method != "HEAD" {
			channelhttp.WriteResponse(writer, request, 405, channelhttp.Response{Code: "common.method_not_allowed", Message: "Method not allowed."})
			return
		}
		service.mu.Lock()
		files := service.files
		service.mu.Unlock()
		if files == nil {
			fail(errors.ErrNotFound)
			return
		}
		files.ServeHTTP(writer, request)
	default:
		fail(errors.ErrNotFound)
	}
}

// Tool strictly decodes typed arguments and returns the result as a JSON object.
func Tool[In, Out any](service *Service, spec model.ToolSpec, handler func(context.Context, In) (Out, error)) error {
	if handler == nil {
		return errors.ErrInvalidArgument.New("Tool handler is required.")
	}
	return service.Tool(spec, func(ctx context.Context, call *Call) error {
		var input In
		if err := json.Unmarshal(call.Arguments, &input, json.RejectUnknownMembers(true)); err != nil {
			return errors.ErrInvalidArgument.New("Invalid tool arguments.")
		}
		result, err := handler(ctx, input)
		if err != nil {
			return err
		}
		return call.JSON(result)
	})
}

// Detach preserves context values without propagating cancellation to side effects that have started.
func Detach(ctx context.Context) context.Context { return context.WithoutCancel(ctx) }

func object(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{' && jsontext.Value(raw).IsValid()
}

// sessionListFilter extracts the original filter text from arguments JSON, retaining whitespace and duplicate keys for shared validation.
func sessionListFilter(raw []byte) (jsontext.Value, bool, error) {
	decoder := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(true))
	if _, err := decoder.ReadToken(); err != nil {
		return nil, false, err
	}
	for decoder.PeekKind() != '}' {
		name, err := decoder.ReadToken()
		if err != nil {
			return nil, false, err
		}
		if name.String() == "filter" {
			value, err := decoder.ReadValue()
			if err != nil {
				return nil, false, err
			}
			return value, true, nil
		}
		if err := decoder.SkipValue(); err != nil {
			return nil, false, err
		}
	}
	return nil, false, nil
}
