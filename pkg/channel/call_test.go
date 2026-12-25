package channel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestCallJSONResponseByteBoundary(t *testing.T) {
	const limit = 4 << 20
	for _, test := range []struct {
		name string
		size int
	}{
		{"below", limit - 1},
		{"exact", limit},
		{"over", limit + 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := strings.Repeat("a", test.size-len(`{"code":"ok","data":{"text":""}}`))
			response := httptest.NewRecorder()
			call := &Call{Request: httptest.NewRequest(http.MethodPost, "/call", nil), writer: response}
			err := call.JSON(map[string]string{"text": text})
			if test.size > limit {
				if !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatalf("oversized response error = %v, want InvalidArgument", err)
				}
				if response.Body.Len() != 0 {
					t.Fatalf("rejected response wrote %d partial bytes", response.Body.Len())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := `{"code":"ok","data":{"text":"` + text + `"}}`
			if response.Code != http.StatusOK || response.Body.Len() != test.size || response.Body.String() != want {
				t.Fatalf("response status=%d bytes=%d, want status=200 bytes=%d and intact text", response.Code, response.Body.Len(), test.size)
			}
		})
	}
}
