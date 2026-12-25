//go:build windows

package query

import (
	"os"
	"syscall"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/store"
)

func TestMissingSourcesWindowsUNCErrnoNeverDeletes(t *testing.T) {
	t.Parallel()
	uncPath := `\\wsl.localhost\Debian\home\alice\.claude\projects\p\root.jsonl`
	for _, code := range []syscall.Errno{53, 64} {
		r := &Reader{
			stat: func(string) (os.FileInfo, error) {
				return nil, &os.PathError{Op: "stat", Path: uncPath, Err: code}
			},
		}
		missing, err := r.missingSources(
			t.Context(),
			[]store.SourceFile{{Path: uncPath}},
			[]store.SourceRef{{FileID: "root"}},
		)
		if missing || err == nil {
			t.Fatalf("errno %d: missingSources() = (%v, %v), want (false, non-nil error)", code, missing, err)
		}
	}
}
