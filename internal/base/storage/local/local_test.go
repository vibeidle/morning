package local

import (
	"context"
	stderrors "errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/conf"
)

type stagedReader struct {
	read func([]byte) (int, error)
}

func (r stagedReader) Read(p []byte) (int, error) { return r.read(p) }

func TestUploadFailureAfterReading(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"partial-error", "cancel-at-eof"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			s, err := New("local", conf.LocalConfig{BasePath: dir})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Upload(t.Context(), "object", "", strings.NewReader("original")); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			reader := stagedReader{read: func(p []byte) (int, error) {
				calls++
				if calls == 1 {
					return copy(p, "replacement"), nil
				}
				if stage == "cancel-at-eof" {
					cancel()
					return 0, io.EOF
				}
				return 0, io.ErrUnexpectedEOF
			}}
			wantErr := error(io.ErrUnexpectedEOF)
			if stage == "cancel-at-eof" {
				wantErr = context.Canceled
			}
			err = s.Upload(ctx, "object", "", reader)
			if !stderrors.Is(err, wantErr) {
				t.Fatalf("staged upload = %v", err)
			}
			assertObject := func(want string) {
				t.Helper()
				data, err := os.ReadFile(dir + "/object")
				if err != nil || string(data) != want {
					t.Fatalf("object = %q, want %q, %v", data, want, err)
				}
				files, err := os.ReadDir(dir)
				if err != nil || len(files) != 1 || files[0].Name() != "object" {
					t.Fatalf("temporary files not cleaned: %v, %v", files, err)
				}
			}
			assertObject("original")
			if err := s.Upload(t.Context(), "object", "", strings.NewReader("recovered")); err != nil {
				t.Fatal(err)
			}
			assertObject("recovered")
		})
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func TestAtomicUploadAndRootBoundary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := New("local", conf.LocalConfig{BasePath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Upload(t.Context(), "object", "", strings.NewReader("original")); err != nil {
		t.Fatal(err)
	}
	if err := s.Upload(t.Context(), "object", "", failingReader{}); err == nil {
		t.Fatal("accepted broken stream")
	}
	data, err := os.ReadFile(dir + "/object")
	if err != nil || string(data) != "original" {
		t.Fatalf("truncated existing object: %q %v", data, err)
	}
	for _, name := range []string{"../outside", "/tmp/outside", ".", "nested/path"} {
		if err := s.Upload(t.Context(), name, "", strings.NewReader("x")); err == nil {
			t.Fatalf("unsafe path %s", name)
		}
	}
	outside := t.TempDir() + "/secret"
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir+"/symlink"); err != nil {
		t.Fatal(err)
	}
	if f, err := s.Open(t.Context(), "symlink"); err == nil {
		f.Close()
		t.Fatal("symlink escaped root")
	}
}

// TestUploadDefaultPermissions uses ordinary file creation as its reference so it respects the caller's umask.
func TestUploadDefaultPermissions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Mkdir(root+"/reference", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/reference/object", []byte("reference"), 0644); err != nil {
		t.Fatal(err)
	}
	s, err := New("local", conf.LocalConfig{BasePath: root + "/objects"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Upload(t.Context(), "object", "", strings.NewReader("stored")); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "/object"} {
		want, err := os.Stat(root + "/reference" + suffix)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.Stat(root + "/objects" + suffix)
		if err != nil || got.Mode().Perm() != want.Mode().Perm() {
			t.Fatalf("%s: %v, %v; want mode %v", suffix, got, err, want.Mode().Perm())
		}
	}
}
