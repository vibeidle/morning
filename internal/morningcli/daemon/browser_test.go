package daemon

import (
	"context"
	"encoding/json/v2"
	"net/http/httptest"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/pkg/errors"
)

// The service's control socket answers the browser address, or why HTTP is
// not listening, and nothing else; the standalone collector and the old
// desktop-session call answer nothing.
func TestBrowserAddressRoute(t *testing.T) {
	t.Parallel()
	address, failure := "http://127.0.0.1:18893/", error(nil)
	control := &server{browserAddress: func(context.Context) (string, error) { return address, failure }}
	call := func(s *server, method, path string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, "http://unix"+path, nil)
		req.Header.Set(ipc.Header, ipc.Version)
		w := httptest.NewRecorder()
		withProtocol(s.mux()).ServeHTTP(w, req)
		var envelope map[string]any
		if w.Code == 200 || w.Code >= 500 {
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("%s %s: %v %s", method, path, err, w.Body)
			}
		}
		return w.Code, envelope
	}
	code, envelope := call(control, "GET", "/v1/browser-address")
	if data, _ := envelope["data"].(map[string]any); code != 200 || len(data) != 1 || data["url"] != address {
		t.Fatalf("address: %d %v", code, envelope)
	}
	failure = errors.ErrUnavailable.New("listen tcp 127.0.0.1:18893: bind: address already in use")
	code, envelope = call(control, "GET", "/v1/browser-address")
	if code != 503 || envelope["message"] != failure.Error() || envelope["data"] != nil {
		t.Fatalf("bind failure: %d %v", code, envelope)
	}
	if code, _ := call(control, "POST", "/v1/desktop-session"); code != 404 && code != 405 {
		t.Fatalf("desktop-session still answers: %d", code)
	}
	if code, _ := call(&server{}, "GET", "/v1/browser-address"); code != 404 {
		t.Fatalf("collector exposes the browser address: %d", code)
	}
}
