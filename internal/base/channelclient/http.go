package channelclient

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	stderrors "errors"
	"io"
	"mime"
	"net"
	"net/http"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (c *Client) call[T any](ctx context.Context, method, path string, input any) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var value T
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			return value, err
		}
		if len(raw) > 1<<20 {
			return value, errors.ErrInvalidArgument
		}
		body = io.NopCloser(bytes.NewReader(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://channel.internal"+path, body)
	if err != nil {
		return value, err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return value, transportError(err, true)
	}
	defer resp.Body.Close()
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return value, errors.ErrUpstream.New("Invalid Channel response type.")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return value, transportError(err, true)
	}
	if len(raw) > 4<<20 {
		return value, errors.ErrUpstream.New("Invalid Channel response size.")
	}
	var wire struct {
		Code    *string        `json:"code"`
		Data    jsontext.Value `json:"data"`
		Message string         `json:"message"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.Code == nil {
		return value, errors.ErrUpstream.New("Invalid Channel response envelope.")
	}
	if len(wire.Data) > 0 {
		if err := json.Unmarshal(wire.Data, &value); err != nil {
			return value, errors.ErrUpstream.New("Invalid Channel response data.")
		}
	}
	if *wire.Code != codeOK || resp.StatusCode != http.StatusOK {
		if *wire.Code == "" || *wire.Code == codeOK {
			return value, errors.ErrUpstream.New("Invalid Channel error envelope.")
		}
		return value, remoteErrorWithCode(resp.StatusCode, *wire.Code, wire.Data, wire.Message)
	}
	return value, nil
}

// remoteError maps remote failures by status code; 4xx/503 retain only agreed safe fields.
func remoteError(status int, data jsontext.Value) error {
	return remoteErrorWithCode(status, "", data, "")
}

// RemoteHTTPError maps a non-200 HTTP response envelope using the Channel safe-field whitelist.
func RemoteHTTPError(status int, code string, data jsontext.Value, message string) error {
	return remoteErrorWithCode(status, code, data, message)
}

type remoteErrorSpec struct {
	status       int
	definition   *errors.Definition
	wrapSentinel error
	direct       bool
}

var knownRemoteErrors = map[string]remoteErrorSpec{
	codeToolNotFound:            {status: http.StatusNotFound, definition: base.ErrToolNotFound, direct: true},
	codeActionRequired:          {status: http.StatusServiceUnavailable, definition: errChannelActionRequired, wrapSentinel: errors.ErrUnavailable},
	codeChannelOffline:          {status: http.StatusServiceUnavailable, definition: ErrChannelOffline, wrapSentinel: errors.ErrUnavailable},
	"common.bad_request":        {status: http.StatusBadRequest, definition: errors.ErrBadRequest},
	"common.invalid_argument":   {status: http.StatusBadRequest, definition: errors.ErrInvalidArgument},
	"common.unauthenticated":    {status: http.StatusUnauthorized, definition: errors.ErrUnauthenticated},
	"common.permission_denied":  {status: http.StatusForbidden, definition: errors.ErrPermissionDenied},
	"common.not_found":          {status: http.StatusNotFound, definition: errors.ErrNotFound},
	"common.conflict":           {status: http.StatusConflict, definition: errors.ErrConflict},
	"common.content_too_large":  {status: http.StatusRequestEntityTooLarge, definition: errors.ErrContentTooLarge},
	"common.resource_exhausted": {status: http.StatusTooManyRequests, definition: errors.ErrResourceExhausted},
	"common.unavailable":        {status: http.StatusServiceUnavailable, definition: errors.ErrUnavailable},
	"common.deadline_exceeded":  {status: http.StatusServiceUnavailable, definition: errors.ErrDeadlineExceeded},
	"common.canceled":           {status: http.StatusServiceUnavailable, definition: errors.ErrCanceled},
	"common.upstream_timeout":   {status: http.StatusGatewayTimeout, definition: errors.ErrUpstreamTimeout, direct: true},
}

func statusFromCode(code string) int {
	if spec, ok := knownRemoteErrors[code]; ok {
		return spec.status
	}
	return http.StatusBadGateway
}

func remoteErrorWithCode(status int, code string, data jsontext.Value, message string) error {
	var definition *errors.Definition
	var wrapSentinel error
	if spec, ok := knownRemoteErrors[code]; ok && (status == 0 || status == spec.status) {
		if spec.direct {
			return spec.definition
		}
		definition = spec.definition
		wrapSentinel = spec.wrapSentinel
	} else {
		switch status {
		case http.StatusBadRequest:
			definition = errors.ErrInvalidArgument
		case http.StatusUnauthorized:
			definition = errors.ErrUnauthenticated
		case http.StatusForbidden:
			definition = errors.ErrPermissionDenied
		case http.StatusNotFound:
			definition = errors.ErrNotFound
		case http.StatusConflict:
			definition = errors.ErrConflict
		case http.StatusRequestEntityTooLarge:
			definition = errors.ErrContentTooLarge
		case http.StatusTooManyRequests:
			definition = errors.ErrResourceExhausted
		case http.StatusServiceUnavailable:
			definition = errors.ErrUnavailable
		case http.StatusGatewayTimeout:
			return errors.ErrUpstreamTimeout
		default:
			return errors.ErrUpstream.New("Channel operation failed; known partial results are retained.")
		}
	}
	retained := safeData(data)
	clean := cleanRemoteText(message, maxRemoteErrorTextBytes)
	if retained == nil && clean == "" && wrapSentinel == nil {
		return definition
	}
	var cause error
	if wrapSentinel != nil {
		cause = definition.Wrap(wrapSentinel, clean)
	} else if clean != "" {
		cause = definition.New(clean)
	}
	return &RemoteError{definition: definition, cause: cause, data: retained}
}

// transportError classifies failures both before headers and while reading bodies.
func transportError(err error, readOnly bool) error {
	timeout := false
	if e, ok := stderrors.AsType[net.Error](err); ok && e.Timeout() || stderrors.Is(err, context.DeadlineExceeded) {
		timeout = true
	}
	if readOnly {
		if timeout {
			return errors.ErrUpstreamTimeout.Wrap(err, "Channel read timed out.")
		}
		return errors.ErrUpstream.Wrap(err, "Channel read failed.")
	}
	kind := errors.ErrUpstream
	if timeout {
		kind = errors.ErrUpstreamTimeout
	}
	return kind.Wrap(err, "Channel call failed; the native operation may have executed.")
}

func idleTimeoutError(readOnly bool) error {
	if readOnly {
		return errors.ErrUpstreamTimeout.New("Channel read timed out.")
	}
	return errors.ErrUpstreamTimeout
}
