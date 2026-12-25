package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"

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

// terminalError interprets only protocol reason codes, never provider error text.
func terminalError(reason string) error {
	switch reason {
	case "length", "max_tokens", "max_output_tokens", "MAX_TOKENS":
		return ErrLength.New("")
	case "content_filter", "refusal", "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return ErrContentFilter.New("")
	case "context_length_exceeded", "context_window_exceeded", "model_context_window_exceeded", "prompt_too_long":
		return ErrContextOverflow.New("")
	case "server_error", "rate_limit_exceeded", "overloaded_error", "api_error":
		return ErrTransient.New("Model provider reported a transient error")
	default:
		return ErrResponse.New("Model response did not complete")
	}
}

// providerError reads bounded structured codes without exposing the provider body.
func providerError(raw jsontext.Value) error {
	var wire struct {
		Code  jsontext.Value `json:"code"`
		Type  string         `json:"type"`
		Error jsontext.Value `json:"error"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return ErrResponse.New("Model provider reported an error")
	}
	if len(wire.Error) > 0 && string(wire.Error) != "null" {
		return providerError(wire.Error)
	}
	var code string
	if json.Unmarshal(wire.Code, &code) == nil && code != "" {
		return terminalError(code)
	}
	var status int
	if json.Unmarshal(wire.Code, &status) == nil && (status == 429 || status >= 500 && status <= 599) {
		return ErrTransient.New("Model provider reported a transient error")
	}
	if wire.Type != "" {
		return terminalError(wire.Type)
	}
	return ErrResponse.New("Model provider reported an error")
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
	classified := providerError(raw)
	if errors.Is(classified, ErrContextOverflow) {
		return classified
	}
	if resp.StatusCode == http.StatusBadRequest && isStrictSchemaUnsupportedBody(raw) {
		return ErrStrictSchemaUnsupported.New("Model provider rejected strict structured output (HTTP 400)")
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 && resp.StatusCode <= 599 {
		return ErrTransient.Newf("Model provider returned HTTP %d", resp.StatusCode)
	}
	return ErrResponse.Newf("Model provider returned HTTP %d", resp.StatusCode)
}
