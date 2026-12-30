package channelclient

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"math"
	"strings"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	maxRemoteErrorCodeBytes = 128
	maxRemoteErrorTextBytes = 512
)

// ErrToolsInvalid indicates only invalid declaration content after a successful read, excluding remote HTTP errors.
var ErrToolsInvalid = errors.Define("channel.tools_invalid", errors.InvalidArgument, "Invalid tool declaration", "Check the channel tool declarations.")

// ErrResourcesUnsupported indicates the Channel does not implement the resources protocol (HTTP 404 on /resources or JSON-RPC -32601).
var ErrResourcesUnsupported = errors.Define("channel.resources_unsupported", errors.NotFound, "Channel resources unsupported", "The Channel does not support resources.")

// ErrResourceNotFound indicates the requested resource URI does not exist (HTTP 404 on /resources/read or JSON-RPC -32002).
var ErrResourceNotFound = errors.Define("channel.resource_not_found", errors.NotFound, "Channel resource not found", "Check the resource URI.")

// ErrResourcesInvalid indicates invalid resource declaration or read payload after a successful transport response.
var ErrResourcesInvalid = errors.Define("channel.resources_invalid", errors.InvalidArgument, "Invalid resource declaration", "Check the channel resource declarations.")

var errChannelActionRequired = errors.Define("channel.action_required", errors.Unavailable, "Manual action required", "Restore the source account and retry.")

// ErrChannelOffline aliases the canonical offline Channel error definition shared across packages.
var ErrChannelOffline = base.ErrChannelOffline

const (
	codeOK             = "ok"
	codeToolNotFound   = "channel.tool_not_found"
	codeActionRequired = "channel.action_required"
	codeChannelOffline = "channel.offline"
)

// RemoteError retains known data and bounded 4xx/503 messages from Channel failure responses.
// Definition still determines public semantics; Data is only passed through to callers and does not affect classification.
type RemoteError struct {
	definition *errors.Definition
	cause      error
	data       map[string]any
}

// Error returns the sanitized remote message when present, or the definition's stable summary.
func (e *RemoteError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return e.definition.Error()
}

// Unwrap lets Is/Describe classify by the category mapped from the remote status while retaining safe detail.
func (e *RemoteError) Unwrap() error {
	if e.cause != nil {
		return e.cause
	}
	return e.definition
}

// Data returns safe fields from the failure response, or empty if absent.
func (e *RemoteError) Data() map[string]any { return e.data }

// MaxRecordBytes is the encoded size limit for a single source record; exceeding it violates the source contract.
const MaxRecordBytes = 3670016

// recordTooLarge attaches safe data to oversized records; the category remains ErrUpstream.
type recordTooLarge struct{ err error }

func (e recordTooLarge) Error() string { return e.err.Error() }
func (e recordTooLarge) Unwrap() error { return e.err }
func (e recordTooLarge) Data() map[string]any {
	return map[string]any{"reason": "record_too_large"}
}

func validateRecordSize(value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return errors.ErrUpstream.New("Cannot encode the Channel record.")
	}
	if len(raw) > MaxRecordBytes {
		return recordTooLarge{errors.ErrUpstream.New("Channel record exceeds the byte limit.")}
	}
	return nil
}

// paginationError attaches fixed safe data to source pagination violations; the inner error still determines the category.
type paginationError struct{ err error }

func (e paginationError) Error() string        { return e.err.Error() }
func (e paginationError) Unwrap() error        { return e.err }
func (e paginationError) Data() map[string]any { return map[string]any{"reason": "invalid_pagination"} }

// InvalidPagination marks source pagination violations so public handlers can pass through data.reason=invalid_pagination.
func InvalidPagination(err error) error {
	if err == nil {
		return nil
	}
	return paginationError{err}
}

// safeData retains only agreed safe fields from source errors without propagating arbitrary upstream data.
func safeData(raw jsontext.Value) map[string]any {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil
	}
	var data map[string]jsontext.Value
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	out := map[string]any{}
	if reason, ok := data["reason"]; ok && reason.Kind() == '"' {
		var value string
		if json.Unmarshal(reason, &value) == nil && value != "" {
			out["reason"] = value
		}
	}
	if maxBytes, ok := data["maxBytes"]; ok && maxBytes.Kind() == '0' {
		var value int64
		if json.Unmarshal(maxBytes, &value) == nil && value >= 0 {
			out["maxBytes"] = value
		}
	}
	if retryAfter, ok := data["retryAfterSeconds"]; ok && retryAfter.Kind() == '0' {
		var value int64
		if json.Unmarshal(retryAfter, &value) == nil && value >= 0 {
			out["retryAfterSeconds"] = value
		} else {
			var floatVal float64
			if json.Unmarshal(retryAfter, &floatVal) == nil && !math.IsNaN(floatVal) && !math.IsInf(floatVal, 0) && floatVal >= 0 && floatVal <= math.MaxInt64/2 {
				out["retryAfterSeconds"] = int64(math.Ceil(floatVal))
			}
		}
	}
	if errorCode, ok := data["errorCode"]; ok && errorCode.Kind() == '"' {
		var value string
		if json.Unmarshal(errorCode, &value) == nil && validRemoteErrorCode(value) {
			out["errorCode"] = value
		}
	}
	if hint, ok := data["hint"]; ok && hint.Kind() == '"' {
		var value string
		if json.Unmarshal(hint, &value) == nil {
			if clean := cleanRemoteText(value, maxRemoteErrorTextBytes); clean != "" {
				out["hint"] = clean
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func validRemoteErrorCode(code string) bool {
	if len(code) == 0 || len(code) > maxRemoteErrorCodeBytes {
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

func cleanRemoteText(raw string, limit int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < ' ' || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(raw, "\uFFFD"))
	cleaned = strings.TrimSpace(cleaned)
	if len(cleaned) > limit {
		end := limit
		for end > 0 && !utf8.RuneStart(cleaned[end]) {
			end--
		}
		cleaned = strings.TrimSpace(cleaned[:end])
	}
	return cleaned
}
