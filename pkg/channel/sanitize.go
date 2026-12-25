package channel

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// MaxMessageContentBytes is the UTF-8 byte limit for main message content.
	MaxMessageContentBytes = 256 << 10
	// MaxSubmessageFieldBytes is the byte limit for data.output / data.arguments.
	MaxSubmessageFieldBytes = 256 << 10
	// MaxSubmessageBytes is the total compact JSON budget for one Submessage object.
	MaxSubmessageBytes = 960 << 10
	// MaxSubsessions is the limit on direct subsessions inlined in an anchor message.
	MaxSubsessions = 64
	// MaxSubsessionNameBytes is the UTF-8 byte limit for subsession names.
	MaxSubsessionNameBytes = 256
)

const (
	outputFlag      = "outputTruncated"
	argumentsFlag   = "argumentsTruncated"
	blockFlag       = "truncated"
	subsessionsFlag = "subsessionsTruncated"
	argumentsField  = "arguments"
	outputField     = "output"
	replaceRune     = "\uFFFD"
	compactNewline  = "\n"
	nothingToCutErr = "The block exceeds its byte budget and has no clippable field"
)

// SanitizeMessage cleans the main message at the source: invalid UTF-8 and NUL become U+FFFD,
// and content exceeding 256 KiB is truncated at a UTF-8 boundary with a truncated flag in payload.
// Unknown payload fields, zero values, null, and original number text are preserved; the return value indicates whether content was truncated.
func SanitizeMessage(message *channelmodel.Message) (bool, error) {
	if message == nil {
		return false, invalidArgument("Message is required")
	}
	message.Content = normalizeText(message.Content)
	truncated := len(message.Content) > MaxMessageContentBytes
	if truncated {
		message.Content = fitUTF8(message.Content, MaxMessageContentBytes)
	}
	subsessionsTruncated := sanitizeSubsessions(message)
	payload, err := sanitizePayload(message.Payload, truncated, subsessionsTruncated)
	if err != nil {
		return false, err
	}
	message.Payload = payload
	return truncated, nil
}

// sanitizeSubsessions cleans the anchor array: names are truncated at UTF-8 boundaries and items are sorted in stable creation order.
// Above 64 items, it keeps the first 64 and reports that a payload truncation flag is required. A nil array remains absent.
func sanitizeSubsessions(message *channelmodel.Message) bool {
	if message.Subsessions == nil {
		return false
	}
	for index := range message.Subsessions {
		item := &message.Subsessions[index]
		item.Name = normalizeText(item.Name)
		if len(item.Name) > MaxSubsessionNameBytes {
			item.Name = fitUTF8(item.Name, MaxSubsessionNameBytes)
		}
	}
	slices.SortStableFunc(message.Subsessions, compareSubsessions)
	if len(message.Subsessions) <= MaxSubsessions {
		return false
	}
	message.Subsessions = message.Subsessions[:MaxSubsessions]
	return true
}

// compareSubsessions sorts by ascending createdAt, unknown times last, breaking ties by ascending id.
func compareSubsessions(a, b channelmodel.SubsessionSummary) int {
	switch {
	case a.CreatedAt.IsZero() && b.CreatedAt.IsZero():
	case a.CreatedAt.IsZero():
		return 1
	case b.CreatedAt.IsZero():
		return -1
	default:
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
	}
	return strings.Compare(a.ID, b.ID)
}

// SanitizeSubmessage cleans one on-demand block at the source: it recursively replaces NUL and invalid UTF-8,
// limits output/arguments to 256 KiB each, and shrinks the complete block to 960 KiB based on actual compact JSON.
// It returns ErrInvalidArgument if trimming output, arguments, and content cannot meet the budget.
func SanitizeSubmessage(submessage *channelmodel.Submessage) (bool, error) {
	if submessage == nil {
		return false, invalidArgument("Submessage is required")
	}
	submessage.Content = normalizeText(submessage.Content)
	payload, err := sanitizeExtension(submessage.Payload)
	if err != nil {
		return false, err
	}
	submessage.Payload = payload
	truncated := submessage.Truncated

	fields, dataNull, present, err := parseData(submessage.Data)
	if err != nil {
		return false, err
	}
	if present && !dataNull {
		fieldTruncated, err := sanitizeDataFields(fields)
		if err != nil {
			return false, err
		}
		truncated = truncated || fieldTruncated
	}
	dataRaw, err := encodeData(fields, dataNull, present)
	if err != nil {
		return false, err
	}
	size, err := encodedBlockSize(*submessage, truncated, dataRaw)
	if err != nil {
		return false, err
	}
	if size > MaxSubmessageBytes {
		truncated = true
		dataRaw, err = trimBlock(submessage, fields, dataNull, present)
		if err != nil {
			return false, err
		}
	}
	submessage.Truncated = truncated
	submessage.Data = dataRaw
	return truncated, nil
}

// sanitizeExtension recursively cleans source extension JSON while preserving unknown fields and original number text.
func sanitizeExtension(raw jsontext.Value) (jsontext.Value, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	sanitized, err := sanitizeJSON(raw)
	if err != nil {
		return nil, err
	}
	if sanitized.Kind() != '{' {
		return sanitized, nil
	}
	fields, err := decodeObject(sanitized)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{blockFlag, outputFlag, argumentsFlag} {
		if err := checkFlagType(fields, key); err != nil {
			return nil, err
		}
	}
	return encodeObject(fields)
}

// sanitizePayload cleans the top-level payload object and maintains truncated / subsessionsTruncated flags.
// Nil and JSON null become objects when flags are needed; other non-object values are retained only when no flags are needed.
func sanitizePayload(raw jsontext.Value, truncated, subsessionsTruncated bool) (jsontext.Value, error) {
	marked := truncated || subsessionsTruncated
	if len(raw) == 0 {
		if marked {
			return markerPayload(truncated, subsessionsTruncated)
		}
		return nil, nil
	}
	sanitized, err := sanitizeJSON(raw)
	if err != nil {
		return nil, err
	}
	kind := sanitized.Kind()
	if kind == 'n' {
		if marked {
			return markerPayload(truncated, subsessionsTruncated)
		}
		return sanitized, nil
	}
	if kind != '{' {
		if marked {
			return nil, invalidArgument("Message payload must be an object when a truncation flag is set")
		}
		return sanitized, nil
	}
	fields, err := decodeObject(sanitized)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{blockFlag, subsessionsFlag} {
		if err := checkFlagType(fields, key); err != nil {
			return nil, err
		}
	}
	if truncated {
		fields[blockFlag] = jsontext.Value("true")
	}
	if subsessionsTruncated {
		fields[subsessionsFlag] = jsontext.Value("true")
	}
	return encodeObject(fields)
}

func markerPayload(truncated, subsessionsTruncated bool) (jsontext.Value, error) {
	fields := make(map[string]jsontext.Value, 2)
	if truncated {
		fields[blockFlag] = jsontext.Value("true")
	}
	if subsessionsTruncated {
		fields[subsessionsFlag] = jsontext.Value("true")
	}
	return encodeObject(fields)
}

// parseData recursively cleans Data and parses objects into a field map retaining original child values.
// Nil/JSON null has no trimmable fields but still counts toward the total block budget.
func parseData(raw jsontext.Value) (map[string]jsontext.Value, bool, bool, error) {
	if len(raw) == 0 {
		return nil, false, false, nil
	}
	sanitized, err := sanitizeJSON(raw)
	if err != nil {
		return nil, false, false, err
	}
	switch sanitized.Kind() {
	case 'n':
		return nil, true, true, nil
	case '{':
		fields, err := decodeObject(sanitized)
		if err != nil {
			return nil, false, false, err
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

// sanitizeDataFields applies field limits; it replaces text first, then measures arguments by actual JSON encoding.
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
		output = normalizeText(output)
		if len(output) > MaxSubmessageFieldBytes {
			output = fitUTF8(output, MaxSubmessageFieldBytes)
			fields[outputField] = mustMarshal(output)
			if err := setFlag(fields, outputFlag); err != nil {
				return false, err
			}
			truncated = true
		} else {
			fields[outputField] = mustMarshal(output)
		}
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
	encoded := fitJSONString(text, MaxSubmessageFieldBytes)
	fields[argumentsField] = encoded
	if err := setFlag(fields, argumentsFlag); err != nil {
		return false, err
	}
	return true, nil
}

// trimBlock shrinks the actual encoding in output, arguments, content order until it fits the budget.
// If all trimmable fields are empty and the limit is still exceeded, return ErrInvalidArgument without discarding unknown extension fields.
func trimBlock(submessage *channelmodel.Submessage, fields map[string]jsontext.Value, dataNull, present bool) (jsontext.Value, error) {
	truncated := true
	if raw, ok := fields[outputField]; ok && len(raw) > 0 {
		var output string
		if raw.Kind() == '"' {
			if err := json.Unmarshal(raw, &output); err != nil {
				return nil, invalidArgument("Submessage data.output must be a string")
			}
		}
		if output != "" {
			if err := setFlag(fields, outputFlag); err != nil {
				return nil, err
			}
			fitted, err := trimTextField(submessage, fields, dataNull, present, truncated, outputField, output)
			if err != nil {
				return nil, err
			}
			if fitted != nil {
				return fitted, nil
			}
		}
	}
	if raw, ok := fields[argumentsField]; ok && len(raw) > 0 {
		text := string(raw)
		if raw.Kind() == '"' {
			if err := json.Unmarshal(raw, &text); err != nil {
				return nil, invalidArgument("Submessage data.arguments is not a JSON value")
			}
		}
		if text != "" {
			if err := setFlag(fields, argumentsFlag); err != nil {
				return nil, err
			}
			fitted, err := trimTextField(submessage, fields, dataNull, present, truncated, argumentsField, text)
			if err != nil {
				return nil, err
			}
			if fitted != nil {
				return fitted, nil
			}
		}
	}
	if submessage.Content != "" {
		fitted, ok, err := fitContent(submessage, fields, dataNull, present, truncated)
		if err != nil {
			return nil, err
		}
		if ok {
			return fitted, nil
		}
	}
	raw, err := encodeData(fields, dataNull, present)
	if err != nil {
		return nil, err
	}
	size, err := encodedBlockSize(*submessage, truncated, raw)
	if err != nil {
		return nil, err
	}
	if size > MaxSubmessageBytes {
		return nil, invalidArgument(nothingToCutErr)
	}
	return raw, nil
}

// trimTextField uses binary search for the largest UTF-8 prefix that fits; nil means the budget is exceeded even with the field empty.
func trimTextField(submessage *channelmodel.Submessage, fields map[string]jsontext.Value, dataNull, present, truncated bool, key, text string) (jsontext.Value, error) {
	fields[key] = mustMarshal("")
	raw, err := encodeData(fields, dataNull, present)
	if err != nil {
		return nil, err
	}
	size, err := encodedBlockSize(*submessage, truncated, raw)
	if err != nil {
		return nil, err
	}
	if size > MaxSubmessageBytes {
		return nil, nil
	}
	fields[key] = fitJSONString(text, MaxSubmessageBytes-size+2)
	return encodeData(fields, dataNull, present)
}

// fitContent shrinks content and returns a data envelope within budget; ok=false means the limit is exceeded even when empty.
func fitContent(submessage *channelmodel.Submessage, fields map[string]jsontext.Value, dataNull, present, truncated bool) (jsontext.Value, bool, error) {
	original := submessage.Content
	raw, err := encodeData(fields, dataNull, present)
	if err != nil {
		return nil, false, err
	}
	submessage.Content = ""
	size, err := encodedBlockSize(*submessage, truncated, raw)
	if err != nil || size > MaxSubmessageBytes {
		submessage.Content = original
		return nil, false, err
	}
	encoded := fitJSONString(original, MaxSubmessageBytes-size+2)
	if err := json.Unmarshal(encoded, &submessage.Content); err != nil {
		submessage.Content = original
		return nil, false, err
	}
	return raw, true, nil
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

func encodeData(fields map[string]jsontext.Value, dataNull, present bool) (jsontext.Value, error) {
	if !present {
		return nil, nil
	}
	if dataNull {
		return jsontext.Value("null"), nil
	}
	return encodeObject(fields)
}

// encodedBlockSize returns the actual compact JSON size of a block without estimating fixed overhead.
func encodedBlockSize(submessage channelmodel.Submessage, truncated bool, data jsontext.Value) (int, error) {
	submessage.Truncated = truncated
	if data == nil {
		submessage.Data = nil
	} else {
		submessage.Data = data
	}
	raw, err := json.Marshal(submessage)
	if err != nil {
		return 0, invalidArgument("Cannot encode the submessage")
	}
	return len(raw), nil
}

// sanitizeJSON recursively replaces invalid bytes/NUL in strings and keys with token-level reads and writes, preserving number text and object order.
func sanitizeJSON(raw jsontext.Value) (jsontext.Value, error) {
	raw = jsontext.Value(bytes.ToValidUTF8(raw, []byte(replaceRune)))
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	var out bytes.Buffer
	encoder := jsontext.NewEncoder(&out)
	if err := sanitizeJSONValue(decoder, encoder); err != nil {
		return nil, err
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return nil, invalidArgument("The JSON value has trailing content")
	}
	return jsontext.Value(bytes.TrimSuffix(out.Bytes(), []byte(compactNewline))), nil
}

func sanitizeJSONValue(decoder *jsontext.Decoder, encoder *jsontext.Encoder) error {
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
			name := normalizeText(key.String())
			if _, duplicate := seen[name]; duplicate {
				return invalidArgument("Replacing NUL produced duplicate JSON object keys")
			}
			seen[name] = struct{}{}
			if err := encoder.WriteToken(jsontext.String(name)); err != nil {
				return err
			}
			if err := sanitizeJSONValue(decoder, encoder); err != nil {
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
			if err := sanitizeJSONValue(decoder, encoder); err != nil {
				return err
			}
		}
		end, err := decoder.ReadToken()
		if err != nil {
			return err
		}
		return encoder.WriteToken(end)
	case '"':
		return encoder.WriteToken(jsontext.String(normalizeText(token.String())))
	default:
		return encoder.WriteToken(token)
	}
}

// normalizeText replaces invalid UTF-8 first, then NUL with U+FFFD; D4 fixes this order.
func normalizeText(value string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(value, replaceRune), "\x00", replaceRune)
}

// fitUTF8 keeps at most the first limit bytes without splitting UTF-8 characters.
func fitUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:previousRuneBoundary(value, limit)]
}

// previousRuneBoundary returns the largest UTF-8 start position at or below limit.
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

// fitJSONString returns an encoded JSON string of at most limit bytes containing the largest UTF-8 prefix of text.
func fitJSONString(text string, limit int) jsontext.Value {
	encoded := mustMarshal(text)
	if len(encoded) <= limit {
		return encoded
	}
	low, high := 0, len(text)
	best := mustMarshal("")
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

func invalidArgument(detail string) error { return errors.ErrInvalidArgument.New(detail) }
