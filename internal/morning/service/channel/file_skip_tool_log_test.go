package channel_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	filesvc "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/mediaref"
)

func TestInternalFileResolveAndDiscoverSkipToolLogAndWarnRateLimited(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		manager, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()

		okSrc := &resolveSource{account: "skip-log-ok", tools: []string{channelclient.ToolFileResolve}, mode: "direct"}
		failSrc := &resolveSource{account: "skip-log-fail", tools: []string{channelclient.ToolFileResolve}, mode: "fail"}
		var okCh, failCh model.Channel
		channeltest.Connect(t, manager, okSrc, func(ctx context.Context, info model.Channel) (model.Channel, error) {
			okCh, err = store.SaveInfo(ctx, info)
			return okCh, err
		})
		channeltest.Connect(t, manager, failSrc, func(ctx context.Context, info model.Channel) (model.Channel, error) {
			failCh, err = store.SaveInfo(ctx, info)
			return failCh, err
		})

		ref, err := mediaref.Parse("media://" + string(base.NewFileID()) + ".png")
		if err != nil {
			t.Fatal(err)
		}

		// Internal ResolveFiles and DiscoverFiles must NOT insert rows into tool_calls.
		if _, err := manager.ResolveFiles(t.Context(), okCh.ID, []mediaref.Reference{ref}); err != nil {
			t.Fatalf("ResolveFiles: %v", err)
		}
		if _, err := manager.DiscoverFiles(t.Context(), []mediaref.Reference{ref}, okCh.ID); err != nil {
			t.Fatalf("DiscoverFiles: %v", err)
		}
		calls, err := store.ToolCalls(t.Context(), model.ToolCallFilter{Name: channelclient.ToolFileResolve}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 0 {
			t.Fatalf("internal file.resolve/discover wrote %d tool_calls rows, want 0", len(calls))
		}

		// Repeated failures in internal ResolveFiles / DiscoverChannelFiles emit rate-limited warn logs and 0 tool_calls rows.
		var logBuf bytes.Buffer
		logCtx := zerolog.New(&logBuf).WithContext(t.Context())
		for range 5 {
			if _, err := manager.ResolveFiles(logCtx, failCh.ID, []mediaref.Reference{ref}); err != nil {
				t.Fatalf("ResolveFiles fail mode: %v", err)
			}
			_ = manager.DiscoverChannelFiles(logCtx, failCh.ID, []mediaref.Reference{ref})
		}
		calls, err = store.ToolCalls(t.Context(), model.ToolCallFilter{Name: channelclient.ToolFileResolve}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 0 {
			t.Fatalf("failing internal file.resolve wrote %d tool_calls rows, want 0", len(calls))
		}
		lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
		var resolveWarns, discoverWarns int
		for _, line := range lines {
			if strings.Contains(line, `"internal file.resolve failed"`) {
				if strings.Contains(line, `"op":"resolve"`) {
					resolveWarns++
				}
				if strings.Contains(line, `"op":"discover"`) {
					discoverWarns++
				}
			}
		}
		if resolveWarns != 1 || discoverWarns != 1 {
			t.Fatalf("rate-limited warn counts: resolve=%d discover=%d (want 1 each); log:\n%s", resolveWarns, discoverWarns, logBuf.String())
		}

		// Explicit external CallTool must continue logging into tool_calls normally.
		args, err := json.Marshal(channelclient.FileResolveReq{Refs: []string{ref.String()}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := manager.CallTool(t.Context(), model.ToolInvocation{
			ChannelID:  okCh.ID,
			Name:       channelclient.ToolFileResolve,
			Arguments:  jsontext.Value(args),
			CallerKind: "apikey",
			CallerID:   "explicit-caller",
		}, nil); err != nil {
			t.Fatalf("explicit CallTool(file.resolve): %v", err)
		}
		calls, err = store.ToolCalls(t.Context(), model.ToolCallFilter{Name: channelclient.ToolFileResolve}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || calls[0].CallerKind != "apikey" || calls[0].CallerID != "explicit-caller" {
			t.Fatalf("explicit CallTool tool_calls = %+v, want 1 row for apikey/explicit-caller", calls)
		}
	})
}

func TestBackupSyncListSessionsSkipsToolLog(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		home := t.TempDir()
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": home}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := filesvc.New(store, objects, nil, nil, "")
		manager, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		files.SetResolver(manager, "", time.Second)
		if err := manager.StartBackups(t.Context(), home, files); err != nil {
			t.Fatal(err)
		}

		src := &backupSource{}
		var info model.Channel
		channeltest.Connect(t, manager, src, func(ctx context.Context, ch model.Channel) (model.Channel, error) {
			info, err = store.SaveInfo(ctx, ch)
			return info, err
		})
		if _, err := manager.UpdateMessageBackup(t.Context(), info.ID, true); err != nil {
			t.Fatalf("UpdateMessageBackup: %v", err)
		}
		waitBackup(t, func() bool {
			status, err := manager.MessageBackupProgress(t.Context(), info.ID)
			return err == nil && status.Status == "ready"
		})

		calls, err := store.ToolCalls(t.Context(), model.ToolCallFilter{ChannelID: string(info.ID), Name: channelclient.ToolSessionList}, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 0 {
			t.Fatalf("backup worker ListSessions wrote %d tool_calls rows, want 0", len(calls))
		}
	})
}

// Compile-time check that backupSource implements http.Handler.
var _ http.Handler = (*backupSource)(nil)
