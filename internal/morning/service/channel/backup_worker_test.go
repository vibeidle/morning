package channel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type remoteBackupFile struct {
	url     string
	openErr error
	// resolveErr, when nonempty, makes Resolve return that failure for each item.
	resolveErr string
}

func (f *remoteBackupFile) Get(context.Context, base.FileID) (*model.File, error) {
	return &model.File{Status: model.FileStatusSuccess}, nil
}

func (f *remoteBackupFile) Open(ctx context.Context, _ string, _ base.ChannelID) (*http.Response, error) {
	if f.resolveErr != "" {
		return nil, errors.ErrNotFound
	}
	if f.openErr != nil {
		return nil, f.openErr
	}
	req, err := http.NewRequestWithContext(ctx, "GET", f.url, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

// TestBackupDefersUnavailableSharedFile verifies that not_found/pending skips content reads and leaves the file undownloaded for retry.
func TestBackupDefersUnavailableSharedFile(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{model.FileErrorNotFound, model.FileErrorPending} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "files"), 0700); err != nil {
			t.Fatal(err)
		}
		files := &remoteBackupFile{resolveErr: reason}
		b := &backupManager{files: files}
		m := model.BackupFile{URL: "media://" + string(base.NewFileID())}
		err := b.download(t.Context(), &backupEntry{dir: dir}, &m)
		if !errors.Is(err, errFileDeferred) || m.Downloaded {
			t.Fatalf("%s: err=%v downloaded=%v", reason, err, m.Downloaded)
		}
		for _, tc := range []struct {
			label string
			err   error
		}{
			{"direct", err},
			{"wrapped", errors.Wrap(err, "backup download")},
		} {
			if !errors.Is(tc.err, errors.ErrConflict) {
				t.Errorf("%s/%s: errors.Is(ErrConflict) = false, got %v", reason, tc.label, tc.err)
			}
			if !errors.Is(tc.err, errFileDeferred) {
				t.Errorf("%s/%s: errors.Is(errFileDeferred) = false, got %v", reason, tc.label, tc.err)
			}
			report := errors.Describe(tc.err)
			if report.Code != "common.conflict" || report.Kind != errors.Conflict || report.Message != "Operation conflicts with the current state" || report.Detail != "Shared file is not available yet; backup will retry." {
				t.Errorf("%s/%s: unexpected report: %+v", reason, tc.label, report)
			}
			for _, frame := range errors.Stack(tc.err) {
				if strings.Contains(frame, ".init") {
					t.Errorf("%s/%s: captured init() stack frame: %s", reason, tc.label, frame)
				}
			}
		}
	}
}

func TestBackupSharedFileRemoteAndLocalError(t *testing.T) {
	t.Parallel()
	const content = "shared remote file bytes"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, content)
	}))
	defer server.Close()
	for _, tc := range []struct {
		name string
		err  error
	}{{name: "remote"}, {name: "local read failure", err: os.ErrPermission}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "files"), 0700); err != nil {
				t.Fatal(err)
			}
			files := &remoteBackupFile{url: server.URL, openErr: tc.err}
			b := &backupManager{files: files}
			m := model.BackupFile{URL: "media://" + string(base.NewFileID())}
			err := b.download(t.Context(), &backupEntry{dir: dir}, &m)
			if tc.err != nil {
				if !errors.Is(err, tc.err) || m.Downloaded {
					t.Fatalf("local error was replaced by remote fallback: err=%v downloaded=%v", err, m.Downloaded)
				}
				return
			}
			if err != nil || !m.Downloaded || m.MIMEType != "text/plain" || m.Size != int64(len(content)) {
				t.Fatalf("remote file was not backed up: err=%v media=%+v", err, m)
			}
			got, err := os.ReadFile(filepath.Join(dir, m.Path))
			if err != nil || string(got) != content {
				t.Fatalf("backup content=%q err=%v", got, err)
			}
		})
	}
}
