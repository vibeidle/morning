// Package channelhttp provides the JSON response helpers for Channel HTTP handlers.
// Handlers and routes belong to the Channel implementation, not the SDK.
package channelhttp

import (
	"cmp"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"mime"
	"net/http"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
)

// CodeOK is the explicit success code in every Channel HTTP envelope.
const CodeOK = "ok"

// Response is the common HTTP envelope. Code "ok" means success.
// The v1 omission option preserves explicitly supplied empty arrays in Data.
type Response struct {
	Code          string         `json:"code"`
	Message       string         `json:"message,omitempty"`
	MessageParams map[string]any `json:"messageParams,omitempty"`
	Data          any            `json:"data,omitempty"`
}

// Write preserves known partial results when an operation fails.
func Write(w http.ResponseWriter, r *http.Request, data any, err error) {
	response := Response{Code: CodeOK, Data: data}
	status := http.StatusOK
	if err != nil {
		report := errors.Describe(err)
		status = errhttp.Status(report.Kind)
		response.Code, response.Message, response.MessageParams = report.Code, cmp.Or(report.Detail, report.Message), report.Params
	}
	WriteResponse(w, r, status, response)
}

// WriteResponse writes a single envelope; HEAD has no body.
func WriteResponse(w http.ResponseWriter, r *http.Request, status int, response Response) {
	data, err := json.Marshal(response, jsonv1.OmitEmptyWithLegacySemantics(true))
	if err != nil {
		status = 500
		data = []byte(`{"code":"common.internal","message":"Response encoding failed"}`)
	}
	WriteRaw(w, r, status, data)
}

// WriteRaw writes already encoded response bytes; callers must have checked their size.
func WriteRaw(w http.ResponseWriter, r *http.Request, status int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// Read decodes exactly one bounded JSON request. Operation validation belongs to the handler.
func Read(w http.ResponseWriter, r *http.Request, value any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errors.ErrBadRequest.New("Content-Type must be application/json.")
	}
	if err := json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 1<<20), value, json.RejectUnknownMembers(true)); err != nil {
		return errors.ErrBadRequest.New("Expected one JSON value of at most 1 MiB.")
	}
	return nil
}

// DecodeResponse reads a bounded envelope, including data on failure.
func DecodeResponse(resp *http.Response, output any) error {
	defer resp.Body.Close()
	var wire struct {
		Code    *string        `json:"code"`
		Message string         `json:"message"`
		Data    jsontext.Value `json:"data"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		return errors.ErrUpstream.New("Invalid HTTP response size.")
	}
	if err = json.Unmarshal(raw, &wire); err != nil || wire.Code == nil {
		return errors.ErrUpstream.New("Invalid HTTP response envelope.")
	}
	if output != nil && len(wire.Data) > 0 {
		if err = json.Unmarshal(wire.Data, output); err != nil {
			return errors.ErrUpstream.New("Invalid HTTP response data.")
		}
	}
	if *wire.Code != CodeOK || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &StatusError{Status: resp.StatusCode, Code: *wire.Code}
	}
	return nil
}

// StatusError carries protocol status without reflecting untrusted remote messages.
type StatusError struct {
	Status int
	Code   string
}

// Error returns the status and message of a source HTTP error.
func (e *StatusError) Error() string { return "Channel HTTP request failed" }
