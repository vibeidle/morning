package llm

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/errors"
)

// Model failure definitions preserve provider-independent retry provenance.
var (
	ErrTransient               = errors.Define("llm.transient", errors.Upstream, "Transient model provider failure", "")
	ErrResponse                = errors.Define("llm.response", errors.Upstream, "Invalid model provider response", "")
	ErrLength                  = errors.Define("llm.length", errors.Upstream, "Model output reached its length limit", "")
	ErrContentFilter           = errors.Define("llm.content_filter", errors.Upstream, "Model output was blocked by a content filter", "")
	ErrOutputSchema            = errors.Define("llm.output_schema", errors.Upstream, "Model output does not match the configured schema", "")
	ErrContextOverflow         = errors.Define("llm.context_overflow", errors.Upstream, "Model context window was exceeded", "")
	ErrStrictSchemaUnsupported = errors.Define("llm.strict_schema_unsupported", errors.Upstream, "Model provider rejected strict output schema", "")
)

// ProviderErrorMeta describes bounded structured metadata extracted from a provider error response.
// It intentionally excludes upstream error message text to prevent leaking echoed user input.
type ProviderErrorMeta struct {
	HTTPStatus int
	Code       string
	Type       string
	RequestID  string
}

// ErrorMeta extracts bounded structured provider error metadata from err if present.
func ErrorMeta(err error) (ProviderErrorMeta, bool) {
	for cur := err; cur != nil; cur = errors.Unwrap(cur) {
		rep := errors.Describe(cur)
		if rep == nil || len(rep.Params) == 0 {
			continue
		}
		var meta ProviderErrorMeta
		if v, ok := rep.Params["httpStatus"]; ok {
			switch n := v.(type) {
			case int:
				meta.HTTPStatus = n
			case int64:
				meta.HTTPStatus = int(n)
			case float64:
				meta.HTTPStatus = int(n)
			}
		}
		if s, ok := rep.Params["code"].(string); ok {
			meta.Code = s
		}
		if s, ok := rep.Params["type"].(string); ok {
			meta.Type = s
		}
		if s, ok := rep.Params["requestID"].(string); ok {
			meta.RequestID = s
		}
		if meta != (ProviderErrorMeta{}) {
			return meta, true
		}
	}
	return ProviderErrorMeta{}, false
}

const maxProviderErrorFieldBytes = 128

func sanitizeErrorField(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	cleaned := strings.Map(func(r rune) rune {
		if r < ' ' || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
	cleaned = strings.TrimSpace(cleaned)
	if len(cleaned) <= maxProviderErrorFieldBytes {
		return cleaned
	}
	n := maxProviderErrorFieldBytes
	for n > 0 && !utf8.RuneStart(cleaned[n]) {
		n--
	}
	return strings.TrimSpace(cleaned[:n])
}

func extractHeaderRequestID(h http.Header) string {
	if h == nil {
		return ""
	}
	return sanitizeErrorField(cmp.Or(h.Get("X-Request-Id"), h.Get("Request-Id")))
}

func unmarshalJSONString(raw jsontext.Value) string {
	if len(raw) == 0 || raw.Kind() != '"' {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return sanitizeErrorField(s)
}

func extractJSONRequestID(raw jsontext.Value) string {
	if len(raw) == 0 || !raw.IsValid() || raw.Kind() != '{' {
		return ""
	}
	var wire struct {
		RequestID1 jsontext.Value `json:"request_id"`
		RequestID2 jsontext.Value `json:"requestId"`
		RequestID3 jsontext.Value `json:"requestID"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return ""
	}
	return cmp.Or(
		unmarshalJSONString(wire.RequestID1),
		unmarshalJSONString(wire.RequestID2),
		unmarshalJSONString(wire.RequestID3),
	)
}

func sanitizeResponseErrorMetadata(raw jsontext.Value) jsontext.Value {
	if len(raw) == 0 || string(raw) == "null" {
		return raw
	}
	if !raw.IsValid() || raw.Kind() != '{' {
		return nil
	}
	var wire struct {
		Code  jsontext.Value `json:"code"`
		Type  jsontext.Value `json:"type"`
		Param jsontext.Value `json:"param"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return nil
	}
	safe := map[string]any{}
	if len(wire.Code) > 0 && string(wire.Code) != "null" {
		if s := unmarshalJSONString(wire.Code); s != "" {
			safe["code"] = s
		} else {
			var n int
			if json.Unmarshal(wire.Code, &n) == nil && n != 0 {
				safe["code"] = n
			}
		}
	}
	if t := unmarshalJSONString(wire.Type); t != "" {
		safe["type"] = t
	}
	if p := unmarshalJSONString(wire.Param); p != "" {
		safe["param"] = p
	}
	if len(safe) == 0 {
		return nil
	}
	encoded, err := json.Marshal(safe, json.Deterministic(true))
	if err != nil {
		return nil
	}
	return encoded
}

func extractStructuredErrorMeta(raw jsontext.Value) (ProviderErrorMeta, int, bool) {
	if len(raw) == 0 || !raw.IsValid() {
		return ProviderErrorMeta{}, 0, false
	}
	switch raw.Kind() {
	case '[':
		var items []jsontext.Value
		if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
			return extractStructuredErrorMeta(items[0])
		}
		return ProviderErrorMeta{}, 0, false
	case '{':
	default:
		return ProviderErrorMeta{}, 0, false
	}

	var wire struct {
		Code       jsontext.Value `json:"code"`
		Type       jsontext.Value `json:"type"`
		Status     jsontext.Value `json:"status"`
		RequestID1 jsontext.Value `json:"request_id"`
		RequestID2 jsontext.Value `json:"requestId"`
		RequestID3 jsontext.Value `json:"requestID"`
		Error      jsontext.Value `json:"error"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return ProviderErrorMeta{}, 0, false
	}

	var meta ProviderErrorMeta
	var numericCode int
	var hasNumericCode bool

	if len(wire.Code) > 0 && string(wire.Code) != "null" {
		if s := unmarshalJSONString(wire.Code); s != "" {
			meta.Code = s
		} else {
			var n int
			if json.Unmarshal(wire.Code, &n) == nil && n != 0 {
				numericCode = n
				hasNumericCode = true
				meta.Code = strconv.Itoa(n)
			}
		}
	}
	meta.Type = cmp.Or(unmarshalJSONString(wire.Type), unmarshalJSONString(wire.Status))
	meta.RequestID = cmp.Or(
		unmarshalJSONString(wire.RequestID1),
		unmarshalJSONString(wire.RequestID2),
		unmarshalJSONString(wire.RequestID3),
	)

	if len(wire.Error) > 0 && string(wire.Error) != "null" && (wire.Error.Kind() == '{' || wire.Error.Kind() == '[') {
		inner, innerNum, innerHasNum := extractStructuredErrorMeta(wire.Error)
		if inner.Code != "" {
			meta.Code = inner.Code
			numericCode = innerNum
			hasNumericCode = innerHasNum
		}
		if inner.Type != "" {
			meta.Type = inner.Type
		}
		if inner.RequestID != "" {
			meta.RequestID = inner.RequestID
		}
	}
	return meta, numericCode, hasNumericCode
}

// classifyReason interprets only protocol standard reason/error codes, never provider error text.
func classifyReason(reason string) *errors.Definition {
	switch reason {
	case "length", "max_tokens", "max_output_tokens", "MAX_TOKENS":
		return ErrLength
	case "content_filter", "content_policy_violation", "invalid_prompt", "refusal",
		"SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII",
		"IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION":
		return ErrContentFilter
	case "context_length_exceeded", "context_window_exceeded", "model_context_window_exceeded", "prompt_too_long":
		return ErrContextOverflow
	case "server_error", "rate_limit_exceeded", "overloaded_error", "api_error", "UNAVAILABLE", "service_unavailable":
		return ErrTransient
	default:
		return nil
	}
}

func classifyProviderMeta(meta ProviderErrorMeta, numericCode int, hasNumericCode bool) *errors.Definition {
	if def := classifyReason(meta.Code); def != nil {
		return def
	}
	if hasNumericCode && (numericCode == http.StatusTooManyRequests || (numericCode >= 500 && numericCode <= 599)) {
		return ErrTransient
	}
	if def := classifyReason(meta.Type); def != nil {
		return def
	}
	return nil
}

func buildProviderError(def *errors.Definition, baseTemplate string, meta ProviderErrorMeta) error {
	params := make(map[string]any, 4)
	if meta.HTTPStatus > 0 {
		params["httpStatus"] = meta.HTTPStatus
	}
	var fields []string
	if meta.Code != "" {
		params["code"] = meta.Code
		fields = append(fields, "code={code}")
	}
	if meta.Type != "" {
		params["type"] = meta.Type
		fields = append(fields, "type={type}")
	}
	if meta.RequestID != "" {
		params["requestID"] = meta.RequestID
		fields = append(fields, "requestID={requestID}")
	}
	if len(params) == 0 {
		return def.New(baseTemplate)
	}
	tmpl := baseTemplate
	if len(fields) > 0 {
		joined := strings.Join(fields, ", ")
		if tmpl != "" {
			tmpl += " (" + joined + ")"
		} else {
			tmpl = joined
		}
	}
	return def.NewParams(tmpl, params)
}

func llmDefinitionOf(err error) *errors.Definition {
	for _, def := range []*errors.Definition{
		ErrTransient,
		ErrResponse,
		ErrLength,
		ErrContentFilter,
		ErrOutputSchema,
		ErrContextOverflow,
		ErrStrictSchemaUnsupported,
	} {
		if errors.Is(err, def) {
			return def
		}
	}
	return nil
}

func formatRenderedMetaFields(meta ProviderErrorMeta) string {
	var fields []string
	if meta.Code != "" {
		fields = append(fields, "code="+meta.Code)
	}
	if meta.Type != "" {
		fields = append(fields, "type="+meta.Type)
	}
	if meta.RequestID != "" {
		fields = append(fields, "requestID="+meta.RequestID)
	}
	return strings.Join(fields, ", ")
}

// withErrorRequestID enriches a direct llm provider error with reqID when absent.
func withErrorRequestID(err error, reqID string) error {
	reqID = sanitizeErrorField(reqID)
	if err == nil || reqID == "" || errors.Unwrap(err) != nil {
		return err
	}
	meta, hadMeta := ErrorMeta(err)
	if meta.RequestID != "" {
		return err
	}
	def := llmDefinitionOf(err)
	if def == nil {
		return err
	}
	oldFields := ""
	if hadMeta {
		oldFields = formatRenderedMetaFields(meta)
	}
	meta.RequestID = reqID
	rep := errors.Describe(err)
	baseDetail := ""
	if rep != nil {
		baseDetail = rep.Detail
	}
	if oldFields != "" {
		if baseDetail == oldFields {
			baseDetail = ""
		} else if trimmed, ok := strings.CutSuffix(baseDetail, " ("+oldFields+")"); ok {
			baseDetail = trimmed
		}
	}
	return buildProviderError(def, baseDetail, meta)
}

// withResponseRequestID enriches a direct llm provider error with the HTTP response request ID header when absent.
func withResponseRequestID(err error, header http.Header) error {
	if err == nil || header == nil {
		return err
	}
	return withErrorRequestID(err, extractHeaderRequestID(header))
}

// terminalError interprets only protocol reason codes, never provider error text.
func terminalError(reason string) error {
	meta := ProviderErrorMeta{Code: sanitizeErrorField(reason)}
	switch def := classifyReason(reason); def {
	case ErrLength, ErrContentFilter, ErrContextOverflow:
		return buildProviderError(def, "", meta)
	case ErrTransient:
		return buildProviderError(ErrTransient, "Model provider reported a transient error", meta)
	default:
		return buildProviderError(ErrResponse, "Model response did not complete", meta)
	}
}

// providerError reads bounded structured codes without exposing the provider body.
func providerError(raw jsontext.Value) error {
	meta, numCode, hasNum := extractStructuredErrorMeta(raw)
	switch def := classifyProviderMeta(meta, numCode, hasNum); def {
	case ErrLength, ErrContentFilter, ErrContextOverflow:
		return buildProviderError(def, "", meta)
	case ErrTransient:
		return buildProviderError(ErrTransient, "Model provider reported a transient error", meta)
	default:
		return buildProviderError(ErrResponse, "Model provider reported an error", meta)
	}
}

// IsStrictSchemaUnsupportedMessage reports whether an error message explicitly indicates
// that strict structured-output / JSON schema mode is unsupported or rejected.
func IsStrictSchemaUnsupportedMessage(msg string) bool {
	return isStrictSchemaUnsupportedText(msg, "")
}

// extractProviderErrorFields reads bounded structured message/param fields without exposing provider text.
func extractProviderErrorFields(raw jsontext.Value) (string, string) {
	switch raw.Kind() {
	case '[':
		var items []jsontext.Value
		if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
			return extractProviderErrorFields(items[0])
		}
		return "", ""
	case '"':
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s, ""
		}
		return "", ""
	case '{':
	default:
		return "", ""
	}
	var wire struct {
		Message string         `json:"message"`
		Param   string         `json:"param"`
		Detail  string         `json:"detail"`
		Error   jsontext.Value `json:"error"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return "", ""
	}
	if len(wire.Error) > 0 && string(wire.Error) != "null" {
		if wire.Error.Kind() == '{' || wire.Error.Kind() == '[' {
			msg, param := extractProviderErrorFields(wire.Error)
			if msg == "" {
				msg = wire.Message
			}
			if msg == "" {
				msg = wire.Detail
			}
			if param == "" {
				param = wire.Param
			}
			return msg, param
		}
		var errStr string
		if wire.Error.Kind() == '"' && json.Unmarshal(wire.Error, &errStr) == nil && wire.Message == "" {
			wire.Message = errStr
		}
	}
	msg := wire.Message
	if msg == "" {
		msg = wire.Detail
	}
	return msg, wire.Param
}

// isStrictSchemaUnsupportedBody inspects bounded HTTP 400 error payloads for strict/schema rejection without surfacing provider text.
func isStrictSchemaUnsupportedBody(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	val := jsontext.Value(raw)
	if val.IsValid() {
		msg, param := extractProviderErrorFields(val)
		return isStrictSchemaUnsupportedText(msg, param)
	}
	return isStrictSchemaUnsupportedText(string(raw), "")
}

func isStrictSchemaUnsupportedText(msg, param string) bool {
	msg = strings.ToLower(strings.TrimSpace(msg))
	param = strings.ToLower(strings.TrimSpace(param))
	if msg == "" && param == "" {
		return false
	}
	hasStrict := strings.Contains(msg, "strict") || strings.Contains(param, "strict")
	hasSchemaTarget := strings.Contains(msg, "json_schema") ||
		strings.Contains(msg, "response_format") ||
		strings.Contains(msg, "text.format") ||
		strings.Contains(msg, "response_schema") ||
		strings.Contains(msg, "output_format") ||
		strings.Contains(msg, "additionalproperties") ||
		strings.Contains(msg, "structured output") ||
		strings.Contains(param, "json_schema") ||
		strings.Contains(param, "response_format") ||
		strings.Contains(param, "text.format") ||
		strings.Contains(param, "response_schema") ||
		strings.Contains(param, "output_format")
	hasSchemaWord := hasSchemaTarget ||
		strings.Contains(msg, "schema") ||
		strings.Contains(msg, "format")
	hasRejection := strings.Contains(msg, "unsupported") ||
		strings.Contains(msg, "not supported") ||
		strings.Contains(msg, "does not support") ||
		strings.Contains(msg, "doesn't support") ||
		strings.Contains(msg, "invalid") ||
		strings.Contains(msg, "unknown name") ||
		strings.Contains(msg, "unknown parameter") ||
		strings.Contains(msg, "not allowed") ||
		strings.Contains(msg, "required to be supplied") ||
		strings.Contains(msg, "rejected")

	if hasStrict && (hasSchemaWord || hasRejection) {
		return true
	}
	return hasSchemaTarget && hasRejection
}

func httpFailure(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	meta, numCode, hasNum := extractStructuredErrorMeta(jsontext.Value(raw))
	meta.HTTPStatus = resp.StatusCode
	if hdrReqID := extractHeaderRequestID(resp.Header); hdrReqID != "" {
		meta.RequestID = hdrReqID
	}

	const httpBase = "Model provider returned HTTP {httpStatus}"
	switch def := classifyProviderMeta(meta, numCode, hasNum); def {
	case ErrContextOverflow, ErrContentFilter, ErrLength, ErrTransient:
		return buildProviderError(def, httpBase, meta)
	}
	if resp.StatusCode == http.StatusBadRequest && isStrictSchemaUnsupportedBody(raw) {
		return buildProviderError(ErrStrictSchemaUnsupported, "Model provider rejected strict structured output (HTTP {httpStatus})", meta)
	}
	if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode <= 599) {
		return buildProviderError(ErrTransient, httpBase, meta)
	}
	return buildProviderError(ErrResponse, httpBase, meta)
}
