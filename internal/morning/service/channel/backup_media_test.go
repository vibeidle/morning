package channel_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

func TestOfflineBackupMediaMissingBytes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		home := t.TempDir()
		service, err := channel.New(2, channel.ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := service.Close(); err != nil {
				t.Error(err)
			}
		})
		if err := service.StartBackups(t.Context(), home, nil); err != nil {
			t.Fatal(err)
		}
		row, err := store.EnsureChannel(t.Context(), "test", "media-backup")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.UpdateMessageBackup(t.Context(), row.ID, true); err != nil {
			t.Fatal(err)
		}
		if _, err := service.UpdateMessageBackup(t.Context(), row.ID, false); err != nil {
			t.Fatal(err)
		}
		handle := backupHandle(t, home, row.ID)
		id := base.NewFileID()
		ref, err := mediaref.Parse("media://" + string(id))
		if err != nil {
			t.Fatal(err)
		}
		copy := model.BackupFile{SourceID: string(id), URL: ref.String(), Path: "files/copy", MIMEType: "text/plain", Size: 4, Downloaded: true}
		if err := handle.Write().Create(&copy).Error; err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(home, "backup", string(row.ID), copy.Path)
		if err := os.WriteFile(path, []byte("copy"), 0600); err != nil {
			t.Fatal(err)
		}
		response, err := service.GetFile(t.Context(), row.ID, http.MethodGet, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		content, readErr := io.ReadAll(response.Body)
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil || string(content) != "copy" || response.Header.Get("X-Morning-Source") != "backup" || response.Header.Get("Accept-Ranges") != "bytes" {
			t.Fatalf("backup media: %q %v %v %v", content, readErr, closeErr, response.Header)
		}
		partial, err := service.GetFile(t.Context(), row.ID, http.MethodGet, ref, http.Header{"Range": {"bytes=1-2"}})
		if err != nil {
			t.Fatal(err)
		}
		partBytes, partReadErr := io.ReadAll(partial.Body)
		partCloseErr := partial.Body.Close()
		if partReadErr != nil || partCloseErr != nil || partial.StatusCode != http.StatusPartialContent || string(partBytes) != "op" || partial.Header.Get("Content-Range") != "bytes 1-2/4" || partial.Header.Get("Content-Length") != "2" || partial.Header.Get("Accept-Ranges") != "bytes" || partial.Header.Get("X-Morning-Source") != "backup" {
			t.Fatalf("backup range: status=%d body=%q headers=%v err=%v/%v", partial.StatusCode, partBytes, partial.Header, partReadErr, partCloseErr)
		}
		invalid, err := service.GetFile(t.Context(), row.ID, http.MethodGet, ref, http.Header{"Range": {"bytes=10-"}})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, invalid.Body)
		_ = invalid.Body.Close()
		if invalid.StatusCode != http.StatusRequestedRangeNotSatisfiable || invalid.Header.Get("Content-Range") != "bytes */4" || invalid.Header.Get("X-Morning-Source") != "backup" {
			t.Fatalf("backup 416: status=%d headers=%v", invalid.StatusCode, invalid.Header)
		}
		headResp, err := service.GetFile(t.Context(), row.ID, http.MethodHead, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		headBytes, headReadErr := io.ReadAll(headResp.Body)
		headCloseErr := headResp.Body.Close()
		if headReadErr != nil || headCloseErr != nil || headResp.StatusCode != http.StatusOK || len(headBytes) != 0 || headResp.Header.Get("Content-Length") != "4" || headResp.Header.Get("Accept-Ranges") != "bytes" || headResp.Header.Get("X-Morning-Source") != "backup" {
			t.Fatalf("backup head: status=%d len=%d headers=%v", headResp.StatusCode, len(headBytes), headResp.Header)
		}
		for _, tc := range []struct {
			name    string
			headers http.Header
		}{
			{"stale strong If-Range", http.Header{"Range": {"bytes=1-2"}, "If-Range": {`"stale"`}}},
			{"weak If-Range with unsatisfiable range", http.Header{"Range": {"bytes=100-"}, "If-Range": {`W/"x"`}}},
		} {
			ifRangeResp, err := service.GetFile(t.Context(), row.ID, http.MethodGet, ref, tc.headers)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			gotBytes, gotReadErr := io.ReadAll(ifRangeResp.Body)
			gotCloseErr := ifRangeResp.Body.Close()
			if gotReadErr != nil || gotCloseErr != nil || ifRangeResp.StatusCode != http.StatusOK || string(gotBytes) != "copy" || ifRangeResp.Header.Get("Content-Length") != "4" || ifRangeResp.Header.Get("Accept-Ranges") != "bytes" || ifRangeResp.Header.Get("X-Morning-Source") != "backup" {
				t.Fatalf("%s: status=%d body=%q headers=%v err=%v/%v", tc.name, ifRangeResp.StatusCode, gotBytes, ifRangeResp.Header, gotReadErr, gotCloseErr)
			}
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := service.GetFile(t.Context(), row.ID, http.MethodGet, ref, nil); !errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing backup bytes: %v", err)
		}
		if err := os.WriteFile(path, []byte("cut"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := service.GetFile(t.Context(), row.ID, http.MethodGet, ref, nil); !errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("incomplete backup bytes: %v", err)
		}
	})
}
