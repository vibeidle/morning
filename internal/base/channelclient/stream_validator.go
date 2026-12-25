package channelclient

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/errors"
)

// parseToolSpecs validates and parses raw tool declaration objects shared by HTTP GET /tools and JSON-RPC tools/list.
func parseToolSpecs(rawItems []jsontext.Value) ([]ToolSpec, error) {
	items := make([]ToolSpec, 0, len(rawItems))
	for index, raw := range rawItems {
		var spec ToolSpec
		var fields map[string]jsontext.Value
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return nil, ErrToolsInvalid.Newf("Invalid tool declaration at /items/%d.", index)
		}
		if fields["name"].Kind() != '"' || json.Unmarshal(fields["name"], &spec.Name) != nil {
			return nil, ErrToolsInvalid.Newf("Invalid tool declaration at /items/%d/name.", index)
		}
		_, standard := StandardTool(spec.Name)
		targets := map[string]any{
			"title":          &spec.Title,
			"description":    &spec.Description,
			"inputSchema":    &spec.InputSchema,
			"outputSchema":   &spec.OutputSchema,
			"timeoutSeconds": &spec.TimeoutSeconds,
			"readOnly":       &spec.ReadOnly,
			"stream":         &spec.Stream,
		}
		for _, field := range []string{"title", "description", "inputSchema", "outputSchema", "timeoutSeconds", "readOnly", "stream"} {
			value, present := fields[field]
			if !present || standard && field != "timeoutSeconds" && !(spec.Name == ToolSessionList && field == "inputSchema") {
				continue
			}
			invalid := false
			switch field {
			case "title", "description":
				invalid = value.Kind() != '"'
			case "inputSchema", "outputSchema":
				invalid = !validToolObject(value)
			case "readOnly", "stream":
				invalid = string(value) != "true" && string(value) != "false"
			case "timeoutSeconds":
				var seconds int
				invalid = json.Unmarshal(value, &seconds) != nil || seconds <= 0
			}
			if field == "inputSchema" && string(value) == "null" && spec.Name == ToolSessionList {
				continue
			}
			if invalid {
				return nil, ErrToolsInvalid.Newf("Invalid tool declaration at /items/%d/%s.", index, field)
			}
			if json.Unmarshal(value, targets[field]) != nil {
				return nil, ErrToolsInvalid.Newf("Invalid tool declaration at /items/%d/%s.", index, field)
			}
		}
		items = append(items, spec)
	}
	return items, nil
}

// toolStreamValidator enforces the single shared stream frame contract across HTTP SSE and JSON-RPC transports (C-VAL-08):
// consecutive IDs starting at 1, nonempty event name, <= 4 MiB JSON object payload, 1 GiB sync.pull byte cap,
// sanitized error terminal frames, and exactly one terminal done/error frame.
type toolStreamValidator struct {
	readOnly  bool
	maxBytes  int64
	totalSize int64
	sequence  int
	started   bool
	terminal  bool
	emit      func(ToolFrame) error
}

func newToolStreamValidator(readOnly bool, syncPull bool, emit func(ToolFrame) error) *toolStreamValidator {
	var maxBytes int64
	if syncPull {
		maxBytes = 1 << 30
	}
	return &toolStreamValidator{
		readOnly: readOnly,
		maxBytes: maxBytes,
		emit:     emit,
	}
}

func (v *toolStreamValidator) start() error {
	if v.started {
		return nil
	}
	v.started = true
	if v.emit != nil {
		return v.emit(ToolFrame{})
	}
	return nil
}

func validStreamEventName(name string) bool {
	if name == "" || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func compactToolObject(raw jsontext.Value) (jsontext.Value, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	compacted := jsontext.Value(bytes.Clone(trimmed))
	if err := compacted.Compact(); err != nil {
		return nil, false
	}
	if len(compacted) == 0 || compacted[0] != '{' || len(compacted) > 4<<20 {
		return nil, false
	}
	return compacted, true
}

func (v *toolStreamValidator) push(current ToolFrame) (bool, jsontext.Value, error) {
	if v.terminal {
		return false, nil, errors.ErrUpstream.New("Invalid Channel SSE frame.")
	}
	compacted, ok := compactToolObject(current.Data)
	if current.ID != v.sequence+1 || !validStreamEventName(current.Event) || !ok {
		return false, nil, errors.ErrUpstream.New("Invalid Channel SSE frame.")
	}
	current.Data = compacted
	if v.maxBytes > 0 {
		v.totalSize += int64(len(current.Data))
		if v.totalSize > v.maxBytes {
			return false, nil, errors.ErrResourceExhausted
		}
	}
	v.sequence++
	if current.Event == "error" {
		v.terminal = true
		var wire struct {
			Code    string         `json:"code"`
			Data    jsontext.Value `json:"data"`
			Message string         `json:"message"`
		}
		if json.Unmarshal(current.Data, &wire) != nil || wire.Code == "" || wire.Code == codeOK {
			return false, nil, errors.ErrUpstream.New("Invalid Channel SSE error.")
		}
		if len(wire.Data) > 0 && !validToolObject(wire.Data) {
			return false, nil, errors.ErrUpstream.New("Invalid Channel partial result.")
		}
		failure := streamToolError(wire.Code, v.readOnly, wire.Data, wire.Message)
		report := errors.Describe(failure)
		frameData := wire.Data
		if v.readOnly || wire.Code == codeToolNotFound {
			wire.Data = nil
			frameData = nil
			if remote, ok := errors.AsType[*RemoteError](failure); ok && len(remote.Data()) > 0 {
				frameData, _ = json.Marshal(remote.Data())
			}
		}
		current.Data, _ = json.Marshal(struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Data    jsontext.Value `json:"data,omitempty"`
		}{report.Code, cmp.Or(report.Detail, report.Message), frameData})
		if v.emit != nil {
			if err := v.emit(current); err != nil {
				return true, nil, err
			}
		}
		return true, wire.Data, failure
	}
	if v.emit != nil {
		if err := v.emit(current); err != nil {
			return false, nil, err
		}
	}
	if current.Event == "done" {
		v.terminal = true
		return true, current.Data, nil
	}
	return false, nil, nil
}

func (v *toolStreamValidator) finish() error {
	if !v.terminal {
		return errors.ErrUpstream.New("Channel stream ended without a terminal frame.")
	}
	return nil
}

func streamToolError(code string, readOnly bool, data jsontext.Value, message string) error {
	return toolRemoteError(statusFromCode(code), code, readOnly, data, message)
}
