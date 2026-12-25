//go:build windows

package wsl

import (
	"os"
	"syscall"
	"testing"
)

func TestIsUnavailableUNCErrorWindows(t *testing.T) {
	t.Parallel()
	uncPath := `\\wsl.localhost\Debian\home\alice\.claude\projects\p\root.jsonl`
	localPath := `C:\Users\alice\.claude\projects\p\root.jsonl`

	for _, code := range []syscall.Errno{53, 55, 59, 64, 67, 1231} {
		err := &os.PathError{Op: "stat", Path: uncPath, Err: code}
		if !IsUnavailableUNCError(uncPath, err) {
			t.Fatalf("IsUnavailableUNCError(%q, errno %d) = false, want true", uncPath, code)
		}
		if IsUnavailableUNCError(localPath, err) {
			t.Fatalf("IsUnavailableUNCError(%q, errno %d) = true, want false for local path", localPath, code)
		}
	}
	notFound := &os.PathError{Op: "stat", Path: uncPath, Err: syscall.ENOENT}
	if IsUnavailableUNCError(uncPath, notFound) {
		t.Fatalf("IsUnavailableUNCError(ENOENT) = true, want false")
	}
	if IsUnavailableUNCError(uncPath, nil) {
		t.Fatalf("IsUnavailableUNCError(nil) = true, want false")
	}
}
