package channelhttp

import (
	"net/http/httptest"
	"testing"
)

func TestResponseOmissionAndEmptyLists(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		data any
		want string
	}{{nil, `{"code":"ok"}`}, {[]string{}, `{"code":"ok","data":[]}`}, {false, `{"code":"ok","data":false}`}, {0, `{"code":"ok","data":0}`}} {
		w := httptest.NewRecorder()
		Write(w, httptest.NewRequest("GET", "/", nil), tc.data, nil)
		if w.Body.String() != tc.want {
			t.Fatalf("got %s want %s", w.Body, tc.want)
		}
	}
}
