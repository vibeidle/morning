package model

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// On-demand submessage block kinds; inline forwarded nodes use IM message types instead of these values.
const (
	// SubmessageTypeText is model body text.
	SubmessageTypeText = "text"
	// SubmessageTypeReasoning is readable reasoning.
	SubmessageTypeReasoning = "reasoning"
	// SubmessageTypeTool is a tool call and its result.
	SubmessageTypeTool = "tool"
	// SubmessageTypeCompaction is a context compaction summary.
	SubmessageTypeCompaction = "compaction"
	// SubmessageTypeNotice is a runtime notice.
	SubmessageTypeNotice = "notice"
)

// On-demand submessage states; pending is unique to blocks (known to execute but not yet started).
const (
	// SubmessageStatusPending means determined but not yet started.
	SubmessageStatusPending = "pending"
)

// ValidSubmessageType reports whether an on-demand block kind belongs to the protocol value domain.
func ValidSubmessageType(kind string) bool {
	switch kind {
	case SubmessageTypeText, SubmessageTypeReasoning, SubmessageTypeTool, SubmessageTypeCompaction, SubmessageTypeNotice:
		return true
	}
	return false
}

// ValidSubmessageStatus reports whether an on-demand block state belongs to the protocol value domain; empty is invalid.
func ValidSubmessageStatus(status string) bool {
	switch status {
	case MessageStatusAwaitingInput, SubmessageStatusPending, MessageStatusRunning, MessageStatusSucceeded, MessageStatusFailed, MessageStatusCanceled, MessageStatusInterrupted:
		return true
	}
	return false
}

// MaxSubmessageFieldBytes is the UTF-8 byte limit for data.output / data.arguments; excess content is truncated at a character boundary.
const MaxSubmessageFieldBytes = 256 << 10

// MaxSubmessageBytes is the total budget for a block serialized as event data, leaving JSON escaping headroom under the 1 MiB event limit.
const MaxSubmessageBytes = 960 << 10

const (
	// blockFlag is the JSON key for the block truncation flag.
	blockFlag = "truncated"
	// outputFlag is the JSON key for the output field truncation flag.
	outputFlag = "outputTruncated"
	// argumentsFlag is the JSON key for the arguments field truncation flag.
	argumentsFlag = "argumentsTruncated"
	// outputField is the JSON key for tool output.
	outputField = "output"
	// argumentsField is the JSON key for tool arguments.
	argumentsField = "arguments"
)

// Submessage is an ordered content block in a morning chat reply segment; external source blocks are not persisted.
// On-demand blocks are a one-way projection of execution store entries; ID and position can be recomputed from the entry.
type Submessage struct {
	// SessionID identifies the owning session and is the first primary key column; deletion by session uses the primary key prefix.
	SessionID string `json:"sessionID" gorm:"column:session_id;type:text;primaryKey;not null;uniqueIndex:idx_submessage_id,priority:2"`
	// MessageID identifies the owning reply segment message and is the second primary key column.
	MessageID string `json:"messageID" gorm:"column:message_id;type:text;primaryKey;not null;uniqueIndex:idx_submessage_id,priority:3"`
	// Position is the unique zero-based increasing sequence within a message, the third primary key column, and the pagination key.
	Position int64 `json:"position" gorm:"column:position;type:bigint;primaryKey;not null"`
	// ID is the unique block ID within a message (`<entryID>.<i>`), used to write back tool results.
	ID string `json:"id" gorm:"column:id;type:text;not null;uniqueIndex:idx_submessage_id,priority:4"`
	// Step groups blocks from the same model response; compaction blocks use the compaction entry ID.
	Step string `json:"step" gorm:"column:step;type:text;not null;default:''"`
	// SenderID identifies the sender; it is usually empty for built-in blocks.
	SenderID string `json:"senderID" gorm:"column:sender_id;type:text;not null;default:''"`
	// SenderName is the sender display name and may be empty.
	SenderName string `json:"senderName" gorm:"column:sender_name;type:text;not null;default:''"`
	// Time is the block start time, used only for display; ordering uses only Position, and zero means unknown.
	Time time.Time `json:"time" gorm:"column:time;type:time"`
	// Type is text/reasoning/tool/compaction/notice.
	Type string `json:"type" gorm:"column:type;type:text;not null"`
	// Status is pending/running/awaiting_input/succeeded/failed/canceled/interrupted.
	Status string `json:"status" gorm:"column:status;type:text;not null;default:''"`
	// Content is standard plain text with NUL replaced.
	Content string `json:"content" gorm:"column:content;type:text;not null;default:''"`
	// Truncated means content, data.output, or data.arguments within the block was truncated; see [Submessage.Sanitize].
	Truncated bool `json:"truncated" gorm:"column:truncated;type:boolean;not null;default:false"`
	// Media contains block media; empty is [].
	Media sqltype.JSON `json:"media" gorm:"column:media;type:json"`
	// Mentions contains mentions; empty is [].
	Mentions sqltype.JSON `json:"mentions" gorm:"column:mentions;type:json"`
	// Data contains structured fields (tool/compaction/usage).
	Data sqltype.JSON `json:"data" gorm:"column:data;type:json"`
	// Payload contains standard payload and source extensions.
	Payload sqltype.JSON `json:"payload" gorm:"column:payload;type:json"`
}

// TableName fixes the on-demand submessage table name; it exists only in the business database, not backups.
func (Submessage) TableName() string { return "chat_submessages" }

// SubmessageQuery contains filters for an on-demand block read.
type SubmessageQuery struct {
	// SessionID identifies the owning session.
	SessionID string
	// MessageID identifies the owning reply segment.
	MessageID string
	// After is the exclusive lower cursor bound, mutually exclusive with Before; END is invalid.
	After string
	// Before is the exclusive upper cursor bound, mutually exclusive with After; END reads from the end.
	Before string
	// Limit is the page size; zero uses 100, and the maximum is 500.
	Limit int
}

// SubmessagePage is a page of blocks in ascending position order.
type SubmessagePage struct {
	// Items is the current page, always in ascending position order.
	Items []Submessage
	// Pagination contains bidirectional positions.
	Pagination base.Pagination `json:"pagination"`
	// Total is the matching count provided by the source; nil means not counted.
	Total *int64 `json:"total,omitempty"`
}

// SubmessageData contains a block's structured fields, populated according to block kind.
type SubmessageData struct {
	ScriptReceiptID string            `json:"scriptReceiptID,omitempty"`
	Targets         []ExecutionTarget `json:"targets,omitempty"`
	// ToolKind distinguishes function arguments from custom raw input stored as a JSON string in Arguments.
	ToolKind string `json:"toolKind,omitempty"`
	// Transport is the actual tool-call transport, including assistant_text for host-recognized patches.
	Transport string `json:"transport,omitempty"`

	// CallID is the tool call correlation ID, host-generated for assistant_text transport.
	CallID string `json:"callID,omitempty"`
	// Name is the tool name.
	Name string `json:"name,omitempty"`
	// Arguments contains call arguments as a JSON object or string; exceeding the limit replaces it with a truncated string.
	Arguments jsontext.Value `json:"arguments,omitempty"`
	// Output is the tool result actually seen by the model.
	Output string `json:"output,omitempty"`
	// Error contains known failure information.
	Error string `json:"error,omitempty"`
	// Kind is the tool display category.
	Kind string `json:"kind,omitempty"`
	// Title is the tool display title.
	Title string `json:"title,omitempty"`
	// SessionID identifies a child Agent session.
	SessionID string `json:"sessionID,omitempty"`
	// ArgumentsTruncated means arguments was truncated.
	ArgumentsTruncated bool `json:"argumentsTruncated,omitempty"`
	// OutputTruncated means output was truncated.
	OutputTruncated bool `json:"outputTruncated,omitempty"`
	// Outcome carries structured execution outcome metadata (for example "unknown" when a dispatched MCP call failed with uncertain remote effect).
	Outcome string `json:"outcome,omitempty"`
	// TruncatedBytes records how many bytes were omitted when model-facing tool output was head+tail truncated (for example the 20 KiB MCP limit).
	TruncatedBytes int `json:"truncatedBytes,omitempty"`
	// DurationMs is the actual elapsed execution time in milliseconds for a finished tool block.
	DurationMs int64 `json:"durationMs,omitempty"`
	// Usage is usage on the first block of this step; compaction usage is attached to the compaction block.
	Usage *TurnUsage `json:"usage,omitempty"`
}

// EncodeSubmessageData encodes structured fields; zero values encode as an empty object, remaining non-SQL-NULL.
func EncodeSubmessageData(value SubmessageData) (sqltype.JSON, error) {
	return sqltype.EncodeJSON(value)
}

// DecodeSubmessageData parses structured fields; SQL NULL returns the zero value.
func (s Submessage) DecodeSubmessageData() (SubmessageData, error) {
	if s.Data.IsSQLNull() {
		return SubmessageData{}, nil
	}
	return s.Data.Decode[SubmessageData]()
}

// Sanitize replaces invalid UTF-8/U+0000 in text, Data, and Payload, and enforces field and whole-block budgets using actual compact encoding.
// Truncation proceeds through data.output, data.arguments, then content; unknown Data fields and original numeric values are preserved.
func (s *Submessage) Sanitize() error {
	s.Content = ReplaceNUL(s.Content)
	if err := s.sanitizePayload(); err != nil {
		return err
	}
	fields, dataNull, present, err := s.sanitizeData()
	if err != nil {
		return err
	}
	truncated := s.Truncated
	if present && !dataNull {
		fieldTruncated, err := sanitizeDataFields(fields)
		if err != nil {
			return err
		}
		truncated = truncated || fieldTruncated
		if fieldTruncated {
			if err := s.setData(fields); err != nil {
				return err
			}
		}
	}
	s.Truncated = truncated
	return s.fit(fields, dataNull, present)
}

// SanitizeSubmessageData replaces NUL/invalid UTF-8 before encoding and limits output/arguments field lengths.
// It reports whether any field was truncated; Submessage.Sanitize handles the whole-block budget.
func SanitizeSubmessageData(data *SubmessageData) (bool, error) {
	truncated := false
	data.Output = ReplaceNUL(data.Output)
	if len(data.Arguments) > 0 {
		sanitized, err := sanitizeJSONDocument(data.Arguments)
		if err != nil {
			return false, err
		}
		data.Arguments = sanitized
	}
	if len(data.Arguments) > MaxSubmessageFieldBytes {
		text := string(data.Arguments)
		if data.Arguments.Kind() == '"' {
			if err := json.Unmarshal(data.Arguments, &text); err != nil {
				return false, invalidArgument("Submessage data.arguments is not a JSON value")
			}
		}
		data.Arguments = fitJSONString(text, MaxSubmessageFieldBytes)
		data.ArgumentsTruncated, truncated = true, true
	}
	if len(data.Output) > MaxSubmessageFieldBytes {
		data.Output = fitString(data.Output, MaxSubmessageFieldBytes)
		data.OutputTruncated, truncated = true, true
	}
	return truncated, nil
}

// sanitizePayload recursively cleans payload, preserving the distinction between SQL NULL and JSON null.
func (s *Submessage) sanitizePayload() error {
	if s.Payload.IsSQLNull() {
		return nil
	}
	sanitized, err := sanitizeJSONDocument(s.Payload.Bytes())
	if err != nil {
		return err
	}
	if sanitized.Kind() == '{' {
		fields, err := decodeObject(sanitized)
		if err != nil {
			return err
		}
		for _, key := range []string{blockFlag, outputFlag, argumentsFlag} {
			if err := checkFlagType(fields, key); err != nil {
				return err
			}
		}
		if sanitized, err = encodeObject(fields); err != nil {
			return err
		}
	}
	parsed, err := sqltype.ParseJSON(sanitized)
	if err != nil {
		return err
	}
	s.Payload = parsed
	return nil
}

// sanitizeData reads already validated SQL JSON; NULL and absence have no trimmable fields.
// Argument size limits apply to compact JSON, not the SQL encoding's escaped HTML or line separators.
func (s *Submessage) sanitizeData() (map[string]jsontext.Value, bool, bool, error) {
	if s.Data.IsSQLNull() {
		return nil, false, false, nil
	}
	raw := jsontext.Value(s.Data.Bytes())
	switch raw.Kind() {
	case 'n':
		return nil, true, true, nil
	case '{':
		fields, err := decodeObject(raw)
		if err != nil {
			return nil, false, false, err
		}
		if arguments, ok := fields[argumentsField]; ok {
			fields[argumentsField], err = sanitizeJSONDocument(arguments)
			if err != nil {
				return nil, false, false, err
			}
		}
		for _, key := range []string{blockFlag, outputFlag, argumentsFlag} {
			if err := checkFlagType(fields, key); err != nil {
				return nil, false, false, err
			}
		}
		return fields, false, true, nil
	default:
		return nil, false, false, invalidArgument("Submessage data must be a JSON object")
	}
}

// sanitizeDataFields applies the 256 KiB field limit to output/arguments.
func sanitizeDataFields(fields map[string]jsontext.Value) (bool, error) {
	truncated := false
	if raw, ok := fields[outputField]; ok {
		if raw.Kind() != '"' {
			return false, invalidArgument("Submessage data.output must be a string")
		}
		var output string
		if err := json.Unmarshal(raw, &output); err != nil {
			return false, invalidArgument("Submessage data.output must be a string")
		}
		output = ReplaceNUL(output)
		if len(output) > MaxSubmessageFieldBytes {
			output = fitString(output, MaxSubmessageFieldBytes)
			if err := setFlag(fields, outputFlag); err != nil {
				return false, err
			}
			truncated = true
		}
		fields[outputField] = mustMarshal(output)
	}
	raw, ok := fields[argumentsField]
	if !ok || len(raw) <= MaxSubmessageFieldBytes {
		return truncated, nil
	}
	text := string(raw)
	if raw.Kind() == '"' {
		if err := json.Unmarshal(raw, &text); err != nil {
			return false, invalidArgument("Submessage data.arguments is not a JSON value")
		}
	}
	fields[argumentsField] = fitJSONString(text, MaxSubmessageFieldBytes)
	if err := setFlag(fields, argumentsFlag); err != nil {
		return false, err
	}
	return true, nil
}

// fit shrinks the actual encoding in output, arguments, then content order; it errors if the budget is still exceeded after clearing all three.
func (s *Submessage) fit(fields map[string]jsontext.Value, dataNull, present bool) error {
	if s.Size() <= MaxSubmessageBytes {
		return nil
	}
	s.Truncated = true
	if present && !dataNull {
		if raw, ok := fields[outputField]; ok && nonEmptyString(raw) {
			var output string
			if err := json.Unmarshal(raw, &output); err != nil {
				return invalidArgument("Submessage data.output must be a string")
			}
			if err := setFlag(fields, outputFlag); err != nil {
				return err
			}
			fitted, err := s.fitDataField(fields, dataNull, present, outputField, output)
			if err != nil {
				return err
			}
			if fitted {
				return s.setData(fields)
			}
		}
		if raw, ok := fields[argumentsField]; ok && len(raw) > 0 {
			text := string(raw)
			if raw.Kind() == '"' {
				if err := json.Unmarshal(raw, &text); err != nil {
					return invalidArgument("Submessage data.arguments is not a JSON value")
				}
			}
			if err := setFlag(fields, argumentsFlag); err != nil {
				return err
			}
			fitted, err := s.fitDataField(fields, dataNull, present, argumentsField, text)
			if err != nil {
				return err
			}
			if fitted {
				return s.setData(fields)
			}
		}
	}
	if s.Content != "" {
		fitted, err := s.fitContent(fields, dataNull, present)
		if err != nil {
			return err
		}
		if fitted {
			if present && !dataNull {
				return s.setData(fields)
			}
			return nil
		}
	}
	if present && !dataNull {
		if err := s.setData(fields); err != nil {
			return err
		}
	}
	return invalidArgument("The block exceeds its byte budget and has no clippable field")
}

// fitDataField uses binary search for the longest UTF-8 prefix that fits the budget; false means even an empty value exceeds it.
func (s *Submessage) fitDataField(fields map[string]jsontext.Value, dataNull, present bool, key, text string) (bool, error) {
	fields[key] = mustMarshal("")
	size, err := s.sizeWith(fields, dataNull, present, s.Content)
	if err != nil {
		return false, err
	}
	if size > MaxSubmessageBytes {
		return false, nil
	}
	fields[key] = fitJSONString(text, MaxSubmessageBytes-size+2)
	return true, nil
}

// fitContent shrinks content; false means even empty content exceeds the budget.
func (s *Submessage) fitContent(fields map[string]jsontext.Value, dataNull, present bool) (bool, error) {
	original := s.Content
	size, err := s.sizeWith(fields, dataNull, present, "")
	if err != nil {
		return false, err
	}
	if size > MaxSubmessageBytes {
		s.Content = original
		return false, nil
	}
	encoded := fitJSONString(original, MaxSubmessageBytes-size+2)
	if err := json.Unmarshal(encoded, &s.Content); err != nil {
		return false, err
	}
	return true, nil
}

// sizeWith computes the actual compact encoding of candidate content and Data without modifying the receiver.
func (s Submessage) sizeWith(fields map[string]jsontext.Value, dataNull, present bool, content string) (int, error) {
	if present {
		if dataNull {
			body := s.budgetView()
			body.Content = content
			body.Data = jsontext.Value("null")
			raw, err := json.Marshal(body)
			return len(raw), err
		}
		raw, err := json.Marshal(fields, json.Deterministic(true))
		if err != nil {
			return 0, err
		}
		body := s.budgetView()
		body.Content = content
		body.Data = raw
		encoded, err := json.Marshal(body)
		return len(encoded), err
	}
	body := s.budgetView()
	body.Content = content
	body.Data = nil
	raw, err := json.Marshal(body)
	return len(raw), err
}

func (s *Submessage) setData(fields map[string]jsontext.Value) error {
	raw, err := encodeObject(fields)
	if err != nil {
		return err
	}
	parsed, err := sqltype.ParseJSON(raw)
	if err != nil {
		return err
	}
	s.Data = parsed
	return nil
}

// Size returns one block's actual compact JSON byte size, excluding the event envelope.
func (s Submessage) Size() int {
	raw, err := json.Marshal(s.budgetView())
	if err != nil {
		return MaxSubmessageBytes + 1
	}
	return len(raw)
}

// budgetView exposes only the on-demand block's own fields, matching the SDK Submessage JSON shape.
func (s Submessage) budgetView() submessageBody {
	return submessageBody{
		ID:         s.ID,
		Position:   s.Position,
		Step:       s.Step,
		SenderID:   s.SenderID,
		SenderName: s.SenderName,
		Time:       s.Time,
		Type:       s.Type,
		Status:     s.Status,
		Content:    s.Content,
		Media:      jsontext.Value(s.Media.Bytes()),
		Mentions:   jsontext.Value(s.Mentions.Bytes()),
		Data:       jsontext.Value(s.Data.Bytes()),
		Payload:    jsontext.Value(s.Payload.Bytes()),
		Truncated:  s.Truncated,
	}
}

// submessageBody is the encoding shape for the block budget, excluding session ownership.
type submessageBody struct {
	ID         string         `json:"id,omitempty"`
	Position   int64          `json:"position"`
	Step       string         `json:"step,omitempty"`
	SenderID   string         `json:"senderID,omitempty"`
	SenderName string         `json:"senderName,omitempty"`
	Time       time.Time      `json:"time,omitzero"`
	Type       string         `json:"type"`
	Status     string         `json:"status,omitempty"`
	Content    string         `json:"content"`
	Media      jsontext.Value `json:"media,omitempty"`
	Mentions   jsontext.Value `json:"mentions,omitempty"`
	Data       jsontext.Value `json:"data,omitempty"`
	Payload    jsontext.Value `json:"payload,omitempty"`
	Truncated  bool           `json:"truncated,omitzero"`
}

// ReplaceNUL replaces invalid UTF-8 first, then replaces U+0000 with U+FFFD.
func ReplaceNUL(value string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(value, "\uFFFD"), "\x00", "\uFFFD")
}

// sanitizeJSONDocument recursively replaces invalid bytes/NUL in strings and keys using token-level reads and writes, preserving original numeric text.
func sanitizeJSONDocument(raw jsontext.Value) (jsontext.Value, error) {
	raw = jsontext.Value(bytes.ToValidUTF8(raw, []byte("\uFFFD")))
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	var out bytes.Buffer
	encoder := jsontext.NewEncoder(&out)
	if err := sanitizeJSONToken(decoder, encoder); err != nil {
		return nil, err
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return nil, invalidArgument("The JSON value has trailing content")
	}
	return jsontext.Value(bytes.TrimSuffix(out.Bytes(), []byte("\n"))), nil
}

func sanitizeJSONToken(decoder *jsontext.Decoder, encoder *jsontext.Encoder) error {
	token, err := decoder.ReadToken()
	if err != nil {
		return invalidArgument("The JSON value is invalid")
	}
	switch token.Kind() {
	case '{':
		if err := encoder.WriteToken(token); err != nil {
			return err
		}
		seen := make(map[string]struct{})
		for decoder.PeekKind() != '}' {
			key, err := decoder.ReadToken()
			if err != nil || key.Kind() != '"' {
				return invalidArgument("The JSON object key is invalid")
			}
			name := ReplaceNUL(key.String())
			if _, duplicate := seen[name]; duplicate {
				return invalidArgument("Replacing NUL produced duplicate JSON object keys")
			}
			seen[name] = struct{}{}
			if err := encoder.WriteToken(jsontext.String(name)); err != nil {
				return err
			}
			if err := sanitizeJSONToken(decoder, encoder); err != nil {
				return err
			}
		}
		end, err := decoder.ReadToken()
		if err != nil {
			return err
		}
		return encoder.WriteToken(end)
	case '[':
		if err := encoder.WriteToken(token); err != nil {
			return err
		}
		for decoder.PeekKind() != ']' {
			if err := sanitizeJSONToken(decoder, encoder); err != nil {
				return err
			}
		}
		end, err := decoder.ReadToken()
		if err != nil {
			return err
		}
		return encoder.WriteToken(end)
	case '"':
		return encoder.WriteToken(jsontext.String(ReplaceNUL(token.String())))
	default:
		return encoder.WriteToken(token)
	}
}

func decodeObject(raw jsontext.Value) (map[string]jsontext.Value, error) {
	fields := make(map[string]jsontext.Value)
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, invalidArgument("Submessage data must be a JSON object")
	}
	return fields, nil
}

func encodeObject(fields map[string]jsontext.Value) (jsontext.Value, error) {
	raw, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return nil, invalidArgument("Cannot encode the JSON object")
	}
	return raw, nil
}

func checkFlagType(fields map[string]jsontext.Value, key string) error {
	raw, ok := fields[key]
	if !ok {
		return nil
	}
	kind := raw.Kind()
	if kind != 't' && kind != 'f' {
		return invalidArgument("Reserved JSON flag must be a boolean")
	}
	return nil
}

func setFlag(fields map[string]jsontext.Value, key string) error {
	if err := checkFlagType(fields, key); err != nil {
		return err
	}
	fields[key] = jsontext.Value("true")
	return nil
}

func nonEmptyString(raw jsontext.Value) bool {
	if raw.Kind() != '"' {
		return false
	}
	var value string
	return json.Unmarshal(raw, &value) == nil && value != ""
}

// fitJSONString returns an encoded JSON string within limit bytes whose content is the longest UTF-8 prefix of text that fits.
func fitJSONString(text string, limit int) jsontext.Value {
	encoded := mustMarshal(text)
	if len(encoded) <= limit {
		return encoded
	}
	low, high, best := 0, len(text), mustMarshal("")
	for low < high {
		middle := low + (high-low+1)/2
		middle = previousRuneBoundary(text, middle)
		if middle == low {
			break
		}
		candidate := mustMarshal(text[low:middle])
		if len(best)+len(candidate)-2 <= limit {
			low = middle
			best = append(best[:len(best)-1], candidate[1:]...)
		} else {
			high = middle - 1
		}
	}
	return best
}

func mustMarshal(value any) jsontext.Value {
	raw, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return jsontext.Value(`""`)
	}
	return raw
}

// previousRuneBoundary returns the largest UTF-8 starting position not exceeding limit.
func previousRuneBoundary(value string, limit int) int {
	if limit >= len(value) {
		return len(value)
	}
	if limit < 0 {
		return 0
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return limit
}

// fitString retains a prefix of at most limit bytes at a character boundary.
func fitString(value string, limit int) string {
	if limit >= len(value) {
		return value
	}
	if limit < 0 {
		limit = 0
	}
	return value[:previousRuneBoundary(value, limit)]
}

func invalidArgument(detail string) error { return errors.ErrInvalidArgument.New(detail) }
