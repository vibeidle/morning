package channelclient

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"testing"

	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRPCWritableErrorDropsUntrustedDataAndRetainsValidPartialResult(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		readOnly    bool
		rpcErr      *channelrpc.RPCError
		wantErr     error
		wantData    string
		wantNilData bool
	}{
		{
			name:        "writable-missing-code-drops-messageParams",
			readOnly:    false,
			rpcErr:      &channelrpc.RPCError{Code: 500, Message: "boom", Data: jsontext.Value(`{"messageParams":{"trace":"SYNTHETIC"}}`)},
			wantErr:     errors.ErrUpstream,
			wantNilData: true,
		},
		{
			name:        "writable-wrong-type-code-drops-metadata",
			readOnly:    false,
			rpcErr:      &channelrpc.RPCError{Code: 500, Message: "boom", Data: jsontext.Value(`{"code":500,"data":{"completed":1}}`)},
			wantErr:     errors.ErrUpstream,
			wantNilData: true,
		},
		{
			name:     "writable-valid-code-retains-business-partial-data",
			readOnly: false,
			rpcErr:   &channelrpc.RPCError{Code: 500, Message: "partial", Data: jsontext.Value(`{"code":"common.internal","data":{"completed":1}}`)},
			wantErr:  errors.ErrUpstream,
			wantData: `{"completed":1}`,
		},
		{
			name:        "readonly-clears-partial-data",
			readOnly:    true,
			rpcErr:      &channelrpc.RPCError{Code: 500, Message: "partial", Data: jsontext.Value(`{"code":"common.internal","data":{"completed":1}}`)},
			wantErr:     errors.ErrUpstream,
			wantNilData: true,
		},
		{
			name:        "tool-not-found-clears-partial-data",
			readOnly:    false,
			rpcErr:      &channelrpc.RPCError{Code: 404, Message: "missing", Data: jsontext.Value(`{"code":"channel.tool_not_found","data":{"completed":1}}`)},
			wantErr:     base.ErrToolNotFound,
			wantNilData: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, _ := rpcPair(t, func(_ context.Context, method string, _ jsontext.Value) (any, error) {
				if method == channelrpc.MethodToolsCall {
					return nil, tc.rpcErr
				}
				return map[string]any{}, nil
			}, RPCOptions{})
			data, err := client.CallTool(t.Context(), ToolRequest{
				CallID:    string(base.NewToolCallID()),
				Name:      "custom.write",
				Arguments: jsontext.Value(`{}`),
				ReadOnly:  tc.readOnly,
			}, nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v want=%v", err, tc.wantErr)
			}
			if tc.wantNilData {
				if len(data) != 0 {
					t.Fatalf("expected nil/empty partial data, got %s", string(data))
				}
				return
			}
			if string(data) != tc.wantData {
				t.Fatalf("partial data=%s want=%s", string(data), tc.wantData)
			}
		})
	}
}

func TestStreamValidatorPreservesExactSemanticCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		readOnly      bool
		frame         string
		wantCode      string
		wantSentinel  error
		wantReason    string
		wantFrameData bool
	}{
		{
			name:         "bad-request",
			readOnly:     true,
			frame:        `{"code":"common.bad_request","message":"malformed payload"}`,
			wantCode:     "common.bad_request",
			wantSentinel: errors.ErrBadRequest,
		},
		{
			name:         "invalid-argument",
			readOnly:     true,
			frame:        `{"code":"common.invalid_argument","message":"bad field"}`,
			wantCode:     "common.invalid_argument",
			wantSentinel: errors.ErrInvalidArgument,
		},
		{
			name:         "deadline-exceeded",
			readOnly:     true,
			frame:        `{"code":"common.deadline_exceeded","message":"timed out"}`,
			wantCode:     "common.deadline_exceeded",
			wantSentinel: errors.ErrDeadlineExceeded,
		},
		{
			name:         "canceled",
			readOnly:     true,
			frame:        `{"code":"common.canceled","message":"caller canceled"}`,
			wantCode:     "common.canceled",
			wantSentinel: errors.ErrCanceled,
		},
		{
			name:         "unavailable",
			readOnly:     true,
			frame:        `{"code":"common.unavailable","message":"temporarily unavailable"}`,
			wantCode:     "common.unavailable",
			wantSentinel: errors.ErrUnavailable,
		},
		{
			name:         "channel-offline-keeps-code-and-unavailable-sentinel",
			readOnly:     true,
			frame:        `{"code":"channel.offline","message":"Channel is offline."}`,
			wantCode:     "channel.offline",
			wantSentinel: errors.ErrUnavailable,
		},
		{
			name:          "action-required-keeps-safe-data-and-unavailable-sentinel",
			readOnly:      true,
			frame:         `{"code":"channel.action_required","message":"reauth needed","data":{"reason":"reauth","errorCode":"source.reauth","hint":"Re-login","extra":"drop"}}`,
			wantCode:      "channel.action_required",
			wantSentinel:  errors.ErrUnavailable,
			wantReason:    "reauth",
			wantFrameData: true,
		},
		{
			name:         "tool-not-found-clears-data",
			readOnly:     false,
			frame:        `{"code":"channel.tool_not_found","message":"unknown tool","data":{"completed":1}}`,
			wantCode:     "channel.tool_not_found",
			wantSentinel: base.ErrToolNotFound,
		},
		{
			name:         "unknown-code-maps-to-upstream-error",
			readOnly:     true,
			frame:        `{"code":"vendor.secret_fault","message":"raw secret stack","data":{"secret":"drop"}}`,
			wantCode:     "common.upstream_error",
			wantSentinel: errors.ErrUpstream,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var emitted []ToolFrame
			v := newToolStreamValidator(tc.readOnly, false, func(frame ToolFrame) error {
				emitted = append(emitted, frame)
				return nil
			})
			done, _, err := v.push(ToolFrame{
				ID:    1,
				Event: "error",
				Data:  jsontext.Value(tc.frame),
			})
			if !done {
				t.Fatalf("expected terminal error frame")
			}
			if !errors.Is(err, tc.wantSentinel) {
				t.Fatalf("err=%v want sentinel=%v", err, tc.wantSentinel)
			}
			if got := errors.Describe(err).Code; got != tc.wantCode {
				t.Fatalf("returned code=%q want=%q", got, tc.wantCode)
			}
			if len(emitted) != 1 || emitted[0].Event != "error" {
				t.Fatalf("expected 1 error frame emitted, got %+v", emitted)
			}
			var wire struct {
				Code    string         `json:"code"`
				Message string         `json:"message"`
				Data    map[string]any `json:"data"`
			}
			if unmarshalErr := json.Unmarshal(emitted[0].Data, &wire); unmarshalErr != nil {
				t.Fatalf("unmarshal emitted frame: %v (%s)", unmarshalErr, string(emitted[0].Data))
			}
			if wire.Code != tc.wantCode {
				t.Fatalf("emitted frame code=%q want=%q body=%s", wire.Code, tc.wantCode, string(emitted[0].Data))
			}
			if tc.wantFrameData {
				if wire.Data["reason"] != tc.wantReason || wire.Data["errorCode"] != "source.reauth" || wire.Data["hint"] != "Re-login" {
					t.Fatalf("emitted frame data=%#v", wire.Data)
				}
				if _, leaked := wire.Data["extra"]; leaked {
					t.Fatalf("emitted frame leaked untrusted field: %#v", wire.Data)
				}
			} else if len(wire.Data) != 0 {
				t.Fatalf("expected empty frame data, got %#v", wire.Data)
			}
		})
	}
}

func TestStreamAndHTTPRemoteErrorClassificationParity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		status         int
		code           string
		readOnly       bool
		data           jsontext.Value
		message        string
		wantCode       string
		wantSentinels  []error
		wantRemoteWrap bool
	}{
		{
			name:          "common.bad_request",
			status:        400,
			code:          "common.bad_request",
			readOnly:      true,
			message:       "malformed body",
			wantCode:      "common.bad_request",
			wantSentinels: []error{errors.ErrBadRequest},
		},
		{
			name:          "channel.offline",
			status:        503,
			code:          "channel.offline",
			readOnly:      true,
			message:       "Channel is offline.",
			wantCode:      "channel.offline",
			wantSentinels: []error{base.ErrChannelOffline, ErrChannelOffline, errors.ErrUnavailable},
		},
		{
			name:          "channel.action_required",
			status:        503,
			code:          "channel.action_required",
			readOnly:      true,
			data:          jsontext.Value(`{"reason":"reauth","errorCode":"source.reauth"}`),
			message:       "Scan QR",
			wantCode:      "channel.action_required",
			wantSentinels: []error{errors.ErrUnavailable},
		},
		{
			name:           "unauthenticated-empty-still-wraps-remote",
			status:         401,
			code:           "common.unauthenticated",
			readOnly:       true,
			wantCode:       "common.unauthenticated",
			wantSentinels:  []error{errors.ErrUnauthenticated},
			wantRemoteWrap: true,
		},
		{
			name:           "permission-denied-empty-still-wraps-remote",
			status:         403,
			code:           "common.permission_denied",
			readOnly:       true,
			wantCode:       "common.permission_denied",
			wantSentinels:  []error{errors.ErrPermissionDenied},
			wantRemoteWrap: true,
		},
		{
			name:          "unknown-code-readonly-upstream",
			status:        502,
			code:          "vendor.custom_fault",
			readOnly:      true,
			message:       "secret stack",
			wantCode:      "common.upstream_error",
			wantSentinels: []error{errors.ErrUpstream},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			httpErr := toolRemoteError(tc.status, tc.code, tc.readOnly, tc.data, tc.message)
			streamErr := streamToolError(tc.code, tc.readOnly, tc.data, tc.message)
			for kind, err := range map[string]error{"http": httpErr, "stream": streamErr} {
				report := errors.Describe(err)
				if report.Code != tc.wantCode {
					t.Fatalf("%s: code=%q want=%q (err=%v)", kind, report.Code, tc.wantCode, err)
				}
				for _, sentinel := range tc.wantSentinels {
					if !errors.Is(err, sentinel) {
						t.Fatalf("%s: err=%v does not match sentinel %v", kind, err, sentinel)
					}
				}
				if tc.wantRemoteWrap {
					if _, ok := errors.AsType[*RemoteError](err); !ok {
						t.Fatalf("%s: expected *RemoteError wrapper, got %T", kind, err)
					}
				}
			}
		})
	}
}
