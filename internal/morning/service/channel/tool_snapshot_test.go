package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type snapshotSource struct {
	mu      sync.Mutex
	invalid bool
}

func (s *snapshotSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "snapshot-account", SelfID: "self"}, nil
}

func (s *snapshotSource) ToolSpecs() []channelclient.ToolSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalid {
		return []channelclient.ToolSpec{{Name: "INVALID NAME", InputSchema: jsontext.Value(`{"type":"object"}`)}}
	}
	send, _ := channelclient.StandardTool(channelclient.ToolMessageSend)
	return []channelclient.ToolSpec{
		send,
		{
			Name:        "calendar.create_event",
			Title:       "Create calendar event",
			Description: "Create an event in the user calendar",
			InputSchema: jsontext.Value(`{"type":"object","properties":{"title":{"type":"string"}}}`),
			ReadOnly:    false,
		},
		{
			Name:        "calendar.list_events",
			Title:       "List calendar events",
			Description: "List upcoming calendar events",
			InputSchema: jsontext.Value(`{"type":"object"}`),
			ReadOnly:    true,
		},
	}
}

func (s *snapshotSource) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusNotFound)
	fmt.Fprint(writer, `{"code":"channel.tool_not_found"}`)
}

func TestChannelToolsSnapshotSurvivesRestartAndClearsOnInvalidDeclaration(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		source := &snapshotSource{}

		svc1, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		conn1 := channeltest.Connect(t, svc1, source, nil)
		rows, err := svc1.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("list channels: %+v %v", rows, err)
		}
		id := rows[0].ID
		_ = conn1.Close()
		if err := svc1.Close(); err != nil {
			t.Fatal(err)
		}

		svc2, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := svc2.Close(); err != nil {
				t.Error(err)
			}
		}()

		adminCtx := auth.LocalContext(t.Context())
		tools, online, toolsErr, err := svc2.Tools(adminCtx, id)
		if err != nil {
			t.Fatalf("Tools after restart: %v", err)
		}
		if online || toolsErr != "" {
			t.Fatalf("Tools after restart: online=%t toolsErr=%q, want false/empty", online, toolsErr)
		}
		gotNames := make([]string, 0, len(tools))
		for _, item := range tools {
			if item.Online {
				t.Fatalf("snapshot tool %s reported Online=true after restart", item.Name)
			}
			gotNames = append(gotNames, item.Name)
		}
		wantNames := []string{"calendar.create_event", "calendar.list_events", "channel.info", "message.send"}
		if !slices.Equal(gotNames, wantNames) {
			t.Fatalf("Tools after restart = %v, want %v", gotNames, wantNames)
		}

		searched, err := svc2.SearchTools(adminCtx, id, "calendar")
		if err != nil {
			t.Fatalf("SearchTools after restart: %v", err)
		}
		searchNames := make([]string, 0, len(searched))
		for _, item := range searched {
			if item.Online {
				t.Fatalf("SearchTools snapshot %s reported Online=true", item.Name)
			}
			searchNames = append(searchNames, item.Name)
		}
		if !slices.Equal(searchNames, []string{"calendar.create_event", "calendar.list_events"}) {
			t.Fatalf("SearchTools(id, calendar) = %v, want calendar.create_event & calendar.list_events", searchNames)
		}

		searchedAll, err := svc2.SearchTools(adminCtx, "", "")
		if err != nil {
			t.Fatalf("SearchTools all after restart: %v", err)
		}
		if len(searchedAll) != 4 {
			t.Fatalf("SearchTools all after restart returned %d items, want 4", len(searchedAll))
		}

		unauthCtx := auth.WithPrincipal(t.Context(), auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "ak_other"}))
		unauthTools, _, _, err := svc2.Tools(unauthCtx, id)
		if err != nil {
			t.Fatalf("unauth Tools err: %v", err)
		}
		if len(unauthTools) != 0 {
			t.Fatalf("unauth API key read %d snapshot tools, want 0", len(unauthTools))
		}
		unauthSearch, err := svc2.SearchTools(unauthCtx, "", "")
		if err != nil || len(unauthSearch) != 0 {
			t.Fatalf("unauth API key SearchTools = %+v %v, want empty", unauthSearch, err)
		}

		roCtx := auth.WithPrincipal(t.Context(), auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "ak_ro",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(id), ReadOnly: true}},
		}))
		roTools, _, _, err := svc2.Tools(roCtx, id)
		roToolNames := make([]string, 0, len(roTools))
		for _, item := range roTools {
			roToolNames = append(roToolNames, item.Name)
		}
		if err != nil || !slices.Equal(roToolNames, []string{"calendar.list_events", "channel.info"}) {
			t.Fatalf("read-only API key Tools = %v %v, want [calendar.list_events channel.info]", roToolNames, err)
		}
		roSearch, err := svc2.SearchTools(roCtx, id, "")
		roSearchNames := make([]string, 0, len(roSearch))
		for _, item := range roSearch {
			roSearchNames = append(roSearchNames, item.Name)
		}
		if err != nil || !slices.Equal(roSearchNames, []string{"calendar.list_events", "channel.info"}) {
			t.Fatalf("read-only API key SearchTools = %v %v, want [calendar.list_events channel.info]", roSearchNames, err)
		}

		source.mu.Lock()
		source.invalid = true
		source.mu.Unlock()
		conn2 := channeltest.Connect(t, svc2, source, nil)
		invalidTools, _, invalidErr, err := svc2.Tools(adminCtx, id)
		if err != nil || len(invalidTools) != 0 || invalidErr == "" {
			t.Fatalf("invalid declaration Tools: len=%d errStr=%q err=%v", len(invalidTools), invalidErr, err)
		}
		_ = conn2.Close()
		if err := svc2.Close(); err != nil {
			t.Fatal(err)
		}

		svc3, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := svc3.Close(); err != nil {
				t.Error(err)
			}
		}()
		afterInvalid, _, _, err := svc3.Tools(adminCtx, id)
		if err != nil || len(afterInvalid) != 0 {
			t.Fatalf("stale snapshot survived invalid declaration: %+v %v", afterInvalid, err)
		}
		afterInvalidSearch, err := svc3.SearchTools(adminCtx, id, "")
		if err != nil || len(afterInvalidSearch) != 0 {
			t.Fatalf("stale snapshot survived in SearchTools: %+v %v", afterInvalidSearch, err)
		}
	})
}

type staticChannelAuth struct {
	principal *auth.Principal
}

func (a staticChannelAuth) ChannelAccess(context.Context, string) (*auth.Principal, error) {
	return a.principal, nil
}

type customToolsSource struct {
	accountID string
	toolName  string
}

func (s *customToolsSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.accountID, SelfID: "self"}, nil
}

func (s *customToolsSource) ToolSpecs() []channelclient.ToolSpec {
	return []channelclient.ToolSpec{
		{
			Name:        s.toolName,
			Title:       s.toolName,
			Description: "Test tool " + s.toolName,
			InputSchema: jsontext.Value(`{"type":"object"}`),
			ReadOnly:    true,
		},
	}
}

func (s *customToolsSource) ServeHTTP(writer http.ResponseWriter, _ *http.Request) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusNotFound)
	fmt.Fprint(writer, `{"code":"channel.tool_not_found"}`)
}

func startPeerWithAuth(
	t *testing.T,
	ctx context.Context,
	svc *channel.Service,
	authorization string,
	socket bool,
	info model.Channel,
	source channeltest.InfoReader,
	afterRegister func(),
) (base.ChannelID, *tunnel.Session, <-chan error) {
	t.Helper()
	reg, err := svc.Register(ctx, authorization, socket, info)
	if err != nil {
		t.Fatal(err)
	}
	if afterRegister != nil {
		afterRegister()
	}
	id := base.ChannelID(reg.ChannelID)
	connected := make(chan error, 1)
	var started atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if started.Swap(true) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		connected <- svc.Connect(r.Context(), id, info.Finger, func() (*tunnel.Session, error) {
			return tunnel.Upgrade(w, r)
		})
	}))
	t.Cleanup(srv.Close)
	sess, err := tunnel.Dial(ctx, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	peer := &http.Server{Handler: channeltest.Handler(source), ReadHeaderTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- sess.Serve(peer) }()
	t.Cleanup(func() {
		_ = peer.Close()
		_ = sess.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	})
	return id, sess, connected
}

func TestChannelToolsSnapshotReplacementDoesNotRegressToOldRefresh(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		authorizer := staticChannelAuth{
			principal: auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
				ID:            "ak_old_conn",
				ChannelAccess: true,
				AllChannels:   true,
			}),
		}
		svc1, err := channel.New(4, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: time.Minute}, store, authorizer, nil)
		if err != nil {
			t.Fatal(err)
		}

		oldPersisting := make(chan struct{})
		releaseOld := make(chan struct{})
		var armed atomic.Bool
		var pausedOld atomic.Bool
		const cbName = "test:pause_old_snapshot"
		if err := handle.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if !armed.Load() || tx.Statement.Table != "channels" {
				return
			}
			ch, ok := tx.Statement.Dest.(*model.Channel)
			if !ok || ch.AccountID != "replace-race" || ch.Finger != "old-finger" {
				return
			}
			if pausedOld.CompareAndSwap(false, true) {
				close(oldPersisting)
				<-releaseOld
			}
		}); err != nil {
			t.Fatal(err)
		}
		var releaseOnce sync.Once
		unblockOld := func() { releaseOnce.Do(func() { close(releaseOld) }) }
		defer func() {
			unblockOld()
			_ = handle.Read().Callback().Query().Remove(cbName)
		}()

		oldSource := &customToolsSource{accountID: "replace-race", toolName: "legacy.tool"}
		newSource := &customToolsSource{accountID: "replace-race", toolName: "fresh.tool"}

		id, oldSess, oldConnected := startPeerWithAuth(
			t,
			t.Context(),
			svc1,
			"Bearer old-key",
			false,
			model.Channel{ChannelType: "mock", AccountID: "replace-race", Finger: "old-finger"},
			oldSource,
			func() { armed.Store(true) },
		)

		select {
		case <-oldPersisting:
		case err := <-oldConnected:
			t.Fatalf("old connection completed without hitting snapshot barrier: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for old refresh to reach snapshot persistence")
		}

		newRegistered := make(chan struct{})
		newDone := make(chan error, 1)
		var newID base.ChannelID
		var newSess *tunnel.Session
		go func() {
			reg, err := svc1.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "replace-race", Finger: "new-finger"})
			if err != nil {
				newDone <- err
				return
			}
			close(newRegistered)
			newID = base.ChannelID(reg.ChannelID)
			connected := make(chan error, 1)
			var started atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if started.Swap(true) {
					w.WriteHeader(http.StatusConflict)
					return
				}
				connected <- svc1.Connect(r.Context(), newID, "new-finger", func() (*tunnel.Session, error) {
					return tunnel.Upgrade(w, r)
				})
			}))
			t.Cleanup(srv.Close)
			sess, err := tunnel.Dial(t.Context(), srv.URL, nil)
			if err != nil {
				newDone <- err
				return
			}
			newSess = sess
			peer := &http.Server{Handler: channeltest.Handler(newSource), ReadHeaderTimeout: time.Second}
			done := make(chan error, 1)
			go func() { done <- sess.Serve(peer) }()
			t.Cleanup(func() {
				_ = peer.Close()
				_ = sess.Close()
				select {
				case <-done:
				case <-time.After(time.Second):
				}
			})
			newDone <- <-connected
		}()

		select {
		case <-newRegistered:
			unblockOld()
			t.Fatal("replacement Register overtook in-flight old snapshot persistence without commit fence")
		case err := <-newDone:
			unblockOld()
			t.Fatalf("replacement connection finished early while old snapshot persistence was in flight: %v", err)
		case <-time.After(200 * time.Millisecond):
		}

		unblockOld()

		select {
		case err := <-newDone:
			if err != nil {
				t.Fatalf("replacement connection failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for replacement connection")
		}

		select {
		case <-oldConnected:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for old connection to finish")
		}

		if newID != id {
			t.Fatalf("replacement channel ID = %s, want %s", newID, id)
		}
		_ = oldSess.Close()
		if newSess != nil {
			_ = newSess.Close()
		}
		if err := svc1.Close(); err != nil {
			t.Fatal(err)
		}

		row, err := store.Channel(t.Context(), string(id))
		if err != nil {
			t.Fatalf("reload channel row: %v", err)
		}
		snap, err := row.DecodeToolsSnapshot()
		if err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		snapNames := make([]string, 0, len(snap))
		for _, item := range snap {
			snapNames = append(snapNames, item.Name)
		}
		want := []string{"channel.info", "fresh.tool"}
		if !slices.Equal(snapNames, want) {
			t.Fatalf("persisted DB snapshot = %v, want %v (stale old refresh overwrote new snapshot)", snapNames, want)
		}

		svc2, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := svc2.Close(); err != nil {
				t.Error(err)
			}
		}()

		adminCtx := auth.LocalContext(t.Context())
		restartedTools, online, _, err := svc2.Tools(adminCtx, id)
		if err != nil || online {
			t.Fatalf("restarted Tools: online=%t err=%v", online, err)
		}
		toolNames := make([]string, 0, len(restartedTools))
		for _, item := range restartedTools {
			toolNames = append(toolNames, item.Name)
		}
		if !slices.Equal(toolNames, want) {
			t.Fatalf("restarted Tools = %v, want %v", toolNames, want)
		}

		restartedSearch, err := svc2.SearchTools(adminCtx, id, "")
		if err != nil {
			t.Fatalf("restarted SearchTools: %v", err)
		}
		searchNames := make([]string, 0, len(restartedSearch))
		for _, item := range restartedSearch {
			searchNames = append(searchNames, item.Name)
		}
		if !slices.Equal(searchNames, want) {
			t.Fatalf("restarted SearchTools = %v, want %v", searchNames, want)
		}
	})
}
