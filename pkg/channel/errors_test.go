package channel

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWithErrorMeta(t *testing.T) {
	t.Parallel()
	if WithErrorMeta(nil, "a.b", "hint") != nil {
		t.Fatal("nil error must stay nil")
	}

	err := WithErrorMeta(errors.ErrPermissionDenied.New("需要管理员权限"), "source.privilege_required", "请以提权模式启动\n后重试。")
	if !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("errors.Is lost definition: %v", err)
	}
	status, resp := toolError(err, nil)
	if status != 403 || resp.Code != "common.permission_denied" || resp.Message != "需要管理员权限" {
		t.Fatalf("status=%d resp=%+v", status, resp)
	}
	data, ok := resp.Data.(map[string]any)
	if !ok || data["errorCode"] != "source.privilege_required" || data["hint"] != "请以提权模式启动 后重试。" {
		t.Fatalf("unexpected error meta data: %#v", resp.Data)
	}

	actionErr := WithErrorMeta(ActionRequired("请重新扫码登录"), "source.login_required", "打开客户端扫码")
	status, resp = toolError(actionErr, nil)
	data, ok = resp.Data.(map[string]any)
	if status != 503 || !ok || data["reason"] != "action_required" || data["errorCode"] != "source.login_required" || data["hint"] != "打开客户端扫码" {
		t.Fatalf("action required meta = %d %#v", status, resp)
	}

	invalidCode := WithErrorMeta(errors.ErrNotFound.New("missing"), "Bad-Code", strings.Repeat("汉", 200))
	_, resp = toolError(invalidCode, nil)
	data, ok = resp.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected truncated hint map, got %#v", resp.Data)
	}
	if _, exists := data["errorCode"]; exists {
		t.Fatalf("invalid errorCode retained: %#v", data)
	}
	hint, _ := data["hint"].(string)
	if len(hint) == 0 || len(hint) > 512 || !utf8.ValidString(hint) {
		t.Fatalf("hint not UTF-8 bounded: len=%d valid=%t", len(hint), utf8.ValidString(hint))
	}
}

func TestWithErrorMetaTypedPartialThroughSDKHandler(t *testing.T) {
	t.Parallel()
	type partialResult struct {
		Completed int    `json:"completed"`
		Cursor    string `json:"cursor"`
	}

	service, err := New(Config{
		MorningURL: "http://127.0.0.1:8080",
		Info:       channelmodel.Info{ChannelType: "fixture", AccountID: "partial-meta"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Tool(channelmodel.ToolSpec{
		Name:        "demo.batch",
		Stream:      true,
		InputSchema: jsontext.Value(`{"type":"object"}`),
	}, func(_ context.Context, call *Call) error {
		failure := WithErrorMeta(errors.ErrConflict.New("Operation is busy"), "source.busy", "Wait for the operation.")
		partial := partialResult{Completed: 2, Cursor: "cur_2"}
		if call.Stream {
			stream, err := call.SSE()
			if err != nil {
				return err
			}
			defer stream.Close()
			return call.Fail(failure, partial)
		}
		return call.Fail(failure, partial)
	}); err != nil {
		t.Fatal(err)
	}

	t.Run("json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/call", strings.NewReader(`{"callID":"call_0000000000e008000000000001","name":"demo.batch","arguments":{},"stream":false}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		service.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var env struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Data    map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode response: %v (%s)", err, rec.Body.String())
		}
		if env.Code != "common.conflict" || env.Message != "Operation is busy" {
			t.Fatalf("unexpected envelope: %+v", env)
		}
		if env.Data["completed"] != float64(2) || env.Data["cursor"] != "cur_2" || env.Data["errorCode"] != "source.busy" || env.Data["hint"] != "Wait for the operation." {
			t.Fatalf("typed partial or error meta lost: %#v", env.Data)
		}
	})

	t.Run("sse", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/call", strings.NewReader(`{"callID":"call_0000000000e008000000000002","name":"demo.batch","arguments":{},"stream":true}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		rec := httptest.NewRecorder()
		service.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, "event: error\n") {
			t.Fatalf("unexpected sse response: status=%d body=%s", rec.Code, body)
		}
		for _, want := range []string{`"completed":2`, `"cursor":"cur_2"`, `"errorCode":"source.busy"`, `"hint":"Wait for the operation."`} {
			if !strings.Contains(body, want) {
				t.Fatalf("sse error frame missing %s: %s", want, body)
			}
		}
	})
}
