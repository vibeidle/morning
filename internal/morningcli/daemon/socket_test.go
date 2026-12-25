package daemon

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestLongHomeControlRejected(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), strings.Repeat("long", 40))
	wantCode := "morningcli.socket_path_too_long"
	if _, err := Status(t.Context(), home); err == nil || errors.Describe(err).Code != wantCode {
		t.Fatalf("long-home status: got %v, want %s", err, wantCode)
	}
	if _, err := Stop(t.Context(), home); err == nil || errors.Describe(err).Code != wantCode {
		t.Fatalf("long-home stop: got %v, want %s", err, wantCode)
	}
}
