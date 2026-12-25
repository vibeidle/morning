package channel

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"strings"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
)

const (
	maxErrorCodeBytes = 128
	maxErrorHintBytes = 512
)

var (
	errToolNotFound   = errors.Define("channel.tool_not_found", errors.NotFound, "Tool not found", "List the channel tools and use a declared name.")
	errActionRequired = errors.Define("channel.action_required", errors.Unavailable, "Manual action required", "Restore the source account and retry.")
)

type errorMeta struct {
	err       error
	errorCode string
	hint      string
}

func (e errorMeta) Error() string { return e.err.Error() }
func (e errorMeta) Unwrap() error { return e.err }

// WithErrorMeta attaches optional source errorCode and hint metadata to a Channel tool error.
func WithErrorMeta(err error, errorCode, hint string) error {
	if err == nil {
		return nil
	}
	return errorMeta{err: err, errorCode: errorCode, hint: hint}
}

// ToolNotFound indicates a tool absent from the actual registry, not a missing business resource.
func ToolNotFound() error { return errToolNotFound }

// Unavailable indicates that the source is temporarily unavailable.
func Unavailable(message string) error { return errors.ErrUnavailable.New(message) }

// ActionRequired indicates that the source requires manual action, such as scanning a code or entering a verification code.
func ActionRequired(message string) error { return errActionRequired.New(message) }

func validErrorCode(code string) bool {
	if len(code) == 0 || len(code) > maxErrorCodeBytes {
		return false
	}
	if code[0] < 'a' || code[0] > 'z' {
		return false
	}
	for i := 1; i < len(code); i++ {
		c := code[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func cleanErrorHint(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < ' ' || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, normalizeText(raw))
	return strings.TrimSpace(fitUTF8(strings.TrimSpace(cleaned), maxErrorHintBytes))
}

func toolError(err error, data any) (int, channelhttp.Response) {
	report := errors.Describe(err)
	status := errhttp.Status(report.Kind)
	response := channelhttp.Response{
		Code:          report.Code,
		Message:       cmp.Or(report.Detail, report.Message),
		MessageParams: report.Params,
		Data:          data,
	}
	meta := map[string]any{}
	if errors.Is(err, errActionRequired) {
		meta["reason"] = "action_required"
	}
	if tagged, ok := errors.AsType[errorMeta](err); ok {
		if validErrorCode(tagged.errorCode) {
			meta["errorCode"] = tagged.errorCode
		}
		if hint := cleanErrorHint(tagged.hint); hint != "" {
			meta["hint"] = hint
		}
	}
	if len(meta) > 0 {
		if response.Data == nil {
			response.Data = meta
		} else if raw, marshalErr := json.Marshal(response.Data); marshalErr == nil && object(raw) {
			var merged map[string]jsontext.Value
			if json.Unmarshal(raw, &merged) == nil && merged != nil {
				for key, value := range meta {
					if _, exists := merged[key]; !exists {
						if encoded, err := json.Marshal(value); err == nil {
							merged[key] = encoded
						}
					}
				}
				response.Data = merged
			}
		}
	}
	return status, response
}

func writeToolError(writer http.ResponseWriter, request *http.Request, err error, data any) {
	status, response := toolError(err, data)
	channelhttp.WriteResponse(writer, request, status, response)
}
