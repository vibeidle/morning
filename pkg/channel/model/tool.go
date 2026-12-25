package model

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/vibeidle/morning/pkg/errors"
)

const (
	ToolChannelInfo     = "channel.info"
	ToolContactGet      = "contact.get"
	ToolGroupGet        = "group.get"
	ToolSessionList     = "session.list"
	ToolSessionGet      = "session.get"
	ToolSessionCreate   = "session.create"
	ToolSessionCancel   = "session.cancel"
	ToolMessageList     = "message.list"
	ToolMessageEstimate = "message.estimate"
	// ToolMessageSearch is a standard optional Channel protocol tool; CompileTool overrides any custom
	// declaration named "message.search" with the standard schema, so third-party Channels with an
	// incompatible custom "message.search" must align with the standard schema or rename their tool.
	ToolMessageSearch  = "message.search"
	ToolMessageGet     = "message.get"
	ToolMessageSend    = "message.send"
	ToolSubmessageList = "submessage.list"
	ToolSubsessionGet  = "subsession.get"
	ToolSyncPull       = "sync.pull"
	ToolFileResolve    = "file.resolve"
)

// ToolSpec is a complete tool declaration; the SDK fills fixed metadata for standard names.
type ToolSpec struct {
	// Name is a case-sensitive dotted name.
	Name string `json:"name"`
	// Title is an optional display name.
	Title string `json:"title,omitempty"`
	// Description is used for discovery and search.
	Description string `json:"description,omitempty"`
	// InputSchema is a 2020-12 schema with an object root.
	InputSchema jsontext.Value `json:"inputSchema"`
	// OutputSchema describes the result only and is not validated at runtime.
	OutputSchema jsontext.Value `json:"outputSchema,omitempty"`
	// TimeoutSeconds uses morning's default time limit when zero.
	TimeoutSeconds int `json:"timeoutSeconds,omitzero"`
	// ReadOnly indicates potential side effects when false.
	ReadOnly bool `json:"readOnly"`
	// Stream indicates support for explicitly requested SSE.
	Stream bool `json:"stream"`
}

var toolName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// CompileTool validates a declaration and returns its normalized form and compiled argument schema.
func CompileTool(spec ToolSpec) (ToolSpec, *jsonschema.Schema, error) {
	if len(spec.Name) > 64 || !toolName.MatchString(spec.Name) || spec.TimeoutSeconds < 0 {
		return spec, nil, errors.ErrInvalidArgument.New("Invalid tool name or timeoutSeconds.")
	}
	var filter jsontext.Value
	if spec.Name == ToolSessionList {
		declared := declaredSessionFilter(spec.InputSchema)
		if len(declared) > 0 {
			if err := validateFilterSchema(declared); err != nil {
				return spec, nil, err
			}
			filter = declared
		}
	}
	if standard, ok := standardTool(spec.Name, filter); ok {
		standard.TimeoutSeconds = spec.TimeoutSeconds
		spec = standard
	}
	var root struct {
		Type  string `json:"type"`
		Draft string `json:"$schema"`
	}
	if json.Unmarshal(spec.InputSchema, &root) != nil || root.Type != "object" || root.Draft != "" && root.Draft != "https://json-schema.org/draft/2020-12/schema" {
		return spec, nil, errors.ErrInvalidArgument.New("Tool inputSchema must have type object.")
	}
	spec.InputSchema = spec.InputSchema.Clone()
	spec.OutputSchema = spec.OutputSchema.Clone()
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(spec.InputSchema))
	if err != nil {
		return spec, nil, errors.ErrInvalidArgument.New("Invalid tool inputSchema.")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(toolSchemaLoader{})
	const location = "https://morning.invalid/tool"
	if err := compiler.AddResource(location, document); err != nil {
		return spec, nil, errors.ErrInvalidArgument.New("Invalid tool inputSchema resource.")
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		return spec, nil, errors.ErrInvalidArgument.New("Tool inputSchema cannot be compiled with local references.")
	}
	return spec, schema, nil
}

type toolSchemaLoader struct{}

func (toolSchemaLoader) Load(string) (any, error) {
	return nil, errors.ErrInvalidArgument.New("External schema references are not supported.")
}

// StandardTool returns fixed metadata for reserved names; unknown names return false.
func StandardTool(name string) (ToolSpec, bool) {
	return standardTool(name, nil)
}

// standardTool allows session.list to replace the default filter subtree with the source declaration.
func standardTool(name string, filter jsontext.Value) (ToolSpec, bool) {
	spec := ToolSpec{Name: name, Title: name, ReadOnly: true, OutputSchema: jsontext.Value(`{"type":"object"}`)}
	properties := map[string]any{}
	required := []string{}
	stringField := func(key string) { properties[key] = map[string]any{"type": "string"}; required = append(required, key) }
	page := func() {
		properties["after"] = map[string]any{"type": "string"}
		properties["before"] = map[string]any{"type": "string"}
		properties["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 500}
	}
	switch name {
	case ToolChannelInfo:
	case ToolContactGet:
		stringField("contactID")
	case ToolGroupGet:
		stringField("groupID")
	case ToolSessionList:
		page()
		if len(filter) == 0 {
			filter = jsontext.Value(`{"type":"object","maxProperties":0}`)
		}
		properties["filter"] = filter
	case ToolSessionGet:
		stringField("sessionID")
	case ToolSessionCancel:
		stringField("sessionID")
		spec.ReadOnly = false
	case ToolSessionCreate:
		spec.ReadOnly = false
		properties["name"] = map[string]any{"type": "string"}
		properties["options"] = map[string]any{"type": "object"}
	case ToolMessageList:
		stringField("sessionID")
		page()
		for _, key := range []string{"subsessionID", "start", "end", "type", "senderID"} {
			properties[key] = map[string]any{"type": "string"}
		}
	case ToolMessageEstimate:
		stringField("sessionID")
		for _, key := range []string{"subsessionID", "start", "end"} {
			properties[key] = map[string]any{"type": "string"}
		}
		properties["g"] = map[string]any{"type": "string", "enum": []string{"hour", "day"}}
		spec.OutputSchema = estimateOutputSchema()
	case ToolMessageSearch:
		properties["keyword"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 4096}
		required = append(required, "keyword")
		for _, key := range []string{"sessionID", "subsessionID", "senderID", "start", "end", "type", "after", "before"} {
			properties[key] = map[string]any{"type": "string", "minLength": 1}
		}
		properties["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 500}
	case ToolMessageGet:
		stringField("sessionID")
		stringField("messageID")
	case ToolSubmessageList:
		stringField("sessionID")
		stringField("messageID")
		page()
	case ToolSubsessionGet:
		stringField("sessionID")
		stringField("subsessionID")
	case ToolMessageSend:
		spec.ReadOnly, spec.Stream = false, true
		stringField("sessionID")
		properties["subsessionID"] = map[string]any{"type": "string"}
		properties["anchorMessageID"] = map[string]any{"type": "string"}
		properties["contents"] = map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object"}}
		required = append(required, "contents")
		properties["options"] = map[string]any{"type": "object"}
	case ToolSyncPull:
		spec.Stream = true
		properties["refresh"] = map[string]any{"type": "boolean"}
	case ToolFileResolve:
		properties["refs"] = map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "items": map[string]any{"type": "string"}}
		required = append(required, "refs")
	default:
		return ToolSpec{}, false
	}
	root := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		root["required"] = required
	}
	spec.InputSchema, _ = json.Marshal(root)
	return spec, true
}

// declaredSessionFilter reads the filter subtree from the source declaration; absent or unparseable declarations return empty.
func declaredSessionFilter(raw jsontext.Value) jsontext.Value {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil
	}
	var root map[string]jsontext.Value
	if json.Unmarshal(raw, &root) != nil {
		return nil
	}
	properties, ok := root["properties"]
	if !ok || properties.Kind() != '{' {
		return nil
	}
	var members map[string]jsontext.Value
	if json.Unmarshal(properties, &members) != nil {
		return nil
	}
	return members["filter"]
}

// validateFilterSchema ensures the filter subtree compiles independently, contains no remote references, and accepts an empty object.
func validateFilterSchema(raw jsontext.Value) error {
	if raw.Kind() != '{' {
		return errors.ErrInvalidArgument.New("Invalid session.list filter schema.")
	}
	if hasFilterReference(raw) {
		return errors.ErrInvalidArgument.New("Session.list filter schema cannot use references.")
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return errors.ErrInvalidArgument.New("Invalid session.list filter schema.")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(toolSchemaLoader{})
	const location = "https://morning.invalid/filter"
	if err := compiler.AddResource(location, document); err != nil {
		return errors.ErrInvalidArgument.New("Invalid session.list filter schema.")
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		return errors.ErrInvalidArgument.New("Invalid session.list filter schema.")
	}
	if err := schema.Validate(map[string]any{}); err != nil {
		return errors.ErrInvalidArgument.New("Session.list filter schema must accept an empty object.")
	}
	return nil
}

// hasFilterReference rejects schema reference keywords at any depth in the filter subtree.
func hasFilterReference(raw jsontext.Value) bool {
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	return scanFilterReferences(decoder)
}

func scanFilterReferences(decoder *jsontext.Decoder) bool {
	switch decoder.PeekKind() {
	case '{':
		if _, err := decoder.ReadToken(); err != nil {
			return true
		}
		for decoder.PeekKind() != '}' {
			name, err := decoder.ReadToken()
			if err != nil {
				return true
			}
			switch name.String() {
			case "$ref", "$defs", "$dynamicRef":
				return true
			}
			if scanFilterReferences(decoder) {
				return true
			}
		}
		_, err := decoder.ReadToken()
		return err != nil
	case '[':
		if _, err := decoder.ReadToken(); err != nil {
			return true
		}
		for decoder.PeekKind() != ']' {
			if scanFilterReferences(decoder) {
				return true
			}
		}
		_, err := decoder.ReadToken()
		return err != nil
	default:
		_, err := decoder.ReadToken()
		return err != nil
	}
}
