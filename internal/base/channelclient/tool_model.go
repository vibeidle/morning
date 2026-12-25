package channelclient

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/url"
	"regexp"

	"github.com/santhosh-tekuri/jsonschema/v6"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	ToolChannelInfo     = channelmodel.ToolChannelInfo
	ToolContactGet      = channelmodel.ToolContactGet
	ToolGroupGet        = channelmodel.ToolGroupGet
	ToolSessionList     = channelmodel.ToolSessionList
	ToolSessionGet      = channelmodel.ToolSessionGet
	ToolSessionCreate   = channelmodel.ToolSessionCreate
	ToolSessionCancel   = channelmodel.ToolSessionCancel
	ToolMessageList     = channelmodel.ToolMessageList
	ToolMessageEstimate = channelmodel.ToolMessageEstimate
	ToolMessageSearch   = channelmodel.ToolMessageSearch
	ToolMessageGet      = channelmodel.ToolMessageGet
	ToolMessageSend     = channelmodel.ToolMessageSend
	ToolSubmessageList  = channelmodel.ToolSubmessageList
	ToolSubsessionGet   = channelmodel.ToolSubsessionGet
	ToolSyncPull        = channelmodel.ToolSyncPull
	ToolFileResolve     = channelmodel.ToolFileResolve
)

// standardTools are the protocol tools morning consumes through its own entry points (sync, outbox, files).
var standardTools = map[string]bool{
	ToolChannelInfo: true, ToolContactGet: true, ToolGroupGet: true, ToolSessionList: true, ToolSessionGet: true,
	ToolSessionCreate: true, ToolSessionCancel: true, ToolMessageList: true, ToolMessageEstimate: true, ToolMessageSearch: true, ToolMessageGet: true,
	ToolMessageSend: true, ToolSubmessageList: true, ToolSubsessionGet: true, ToolSyncPull: true, ToolFileResolve: true,
}

// IsStandardTool reports a protocol tool that Agents reach only through morning's own tools, never as a raw Channel extension.
func IsStandardTool(name string) bool { return standardTools[name] }

// ToolRequest is a request over a fixed connection.
type ToolRequest struct {
	// CallID is the unique correlation identifier for this call.
	CallID string `json:"callID"`
	// Name is a declared tool.
	Name string `json:"name"`
	// Arguments contains validated object arguments.
	Arguments jsontext.Value `json:"arguments"`
	// Stream derives Accept: text/event-stream when true.
	Stream bool `json:"stream"`
	// ReadOnly affects only local error wording and is not written to the protocol.
	ReadOnly bool `json:"-"`
}

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// CompileTool validates and normalizes a declaration without accepting remote schema references.
func CompileTool(spec ToolSpec) (ToolSpec, *jsonschema.Schema, error) {
	if len(spec.Name) > 64 || !toolNamePattern.MatchString(spec.Name) {
		return spec, nil, errors.ErrInvalidArgument.New("/name")
	}
	if spec.TimeoutSeconds < 0 {
		return spec, nil, errors.ErrInvalidArgument.New("/timeoutSeconds")
	}
	if IsStandardTool(spec.Name) {
		normalized, schema, err := channelmodel.CompileTool(spec)
		if err != nil {
			if spec.Name == ToolSessionList {
				return spec, nil, errors.ErrInvalidArgument.New("/inputSchema/properties/filter")
			}
			return spec, nil, errors.ErrInvalidArgument.New("/inputSchema")
		}
		return normalized, schema, nil
	}
	var root map[string]jsontext.Value
	if !validToolObject(spec.InputSchema) || json.Unmarshal(spec.InputSchema, &root) != nil {
		return spec, nil, errors.ErrInvalidArgument.New("/inputSchema")
	}
	var kind, draft string
	if json.Unmarshal(root["type"], &kind) != nil || kind != "object" {
		return spec, nil, errors.ErrInvalidArgument.New("/inputSchema/type")
	}
	if raw, ok := root["$schema"]; ok && (raw.Kind() != '"' || json.Unmarshal(raw, &draft) != nil || draft != "https://json-schema.org/draft/2020-12/schema") {
		return spec, nil, errors.ErrInvalidArgument.New("/inputSchema/$schema")
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(spec.InputSchema))
	if err != nil {
		return spec, nil, errors.ErrInvalidArgument.New("/inputSchema")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(toolSchemaLoader{})
	const location = "https://morning.invalid/tool"
	if err := compiler.AddResource(location, doc); err != nil {
		return spec, nil, errors.ErrInvalidArgument.New("/inputSchema")
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		path := "/inputSchema"
		if failure, ok := err.(*jsonschema.SchemaValidationError); ok {
			if location, parseErr := url.Parse(failure.URL); parseErr == nil {
				path += location.Fragment
			}
			if validation, ok := failure.Err.(*jsonschema.ValidationError); ok {
				for len(validation.Causes) > 0 {
					validation = validation.Causes[0]
				}
				path += validation.BasicOutput().InstanceLocation
			}
		}
		return spec, nil, errors.ErrInvalidArgument.New(path)
	}
	return spec, schema, nil
}

type toolSchemaLoader struct{}

func (toolSchemaLoader) Load(string) (any, error) {
	return nil, errors.ErrInvalidArgument.New("External schema references are not supported.")
}

// StandardTool maintains fixed metadata for server-reserved names; session.list uses an empty default filter.
func StandardTool(name string) (ToolSpec, bool) {
	return channelmodel.StandardTool(name)
}

// ValidateArguments reports only the first failing instance path without exposing raw argument values.
func ValidateArguments(schema *jsonschema.Schema, raw jsontext.Value) error {
	if !validToolObject(raw) {
		return errors.ErrInvalidArgument.New("Arguments must be an object.")
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return errors.ErrInvalidArgument.New("Invalid arguments.")
	}
	if err := schema.Validate(value); err != nil {
		if failure, ok := err.(*jsonschema.ValidationError); ok {
			output := failure.BasicOutput()
			if len(output.Errors) > 0 {
				return errors.ErrInvalidArgument.Newf("Arguments do not match inputSchema at %s.", output.Errors[0].InstanceLocation)
			}
		}
		return errors.ErrInvalidArgument.New("Arguments do not match inputSchema.")
	}
	return nil
}
