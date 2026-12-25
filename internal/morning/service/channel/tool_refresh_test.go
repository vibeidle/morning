package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// stallingToolsSource serves valid declarations until stalled; a stalled GET /tools never answers within the refresh timeout.
type stallingToolsSource struct {
	stalled atomic.Bool
	listed  atomic.Int32
	release chan struct{}
	once    sync.Once
}

func (s *stallingToolsSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "stalling-tools", SelfID: "self"}, nil
}

func (s *stallingToolsSource) ToolSpecs() []channelclient.ToolSpec {
	if s.stalled.Load() {
		s.listed.Add(1)
		<-s.release
	}
	list, _ := channelclient.StandardTool(channelclient.ToolSessionList)
	get, _ := channelclient.StandardTool(channelclient.ToolSessionGet)
	return []channelclient.ToolSpec{list, get}
}

func (s *stallingToolsSource) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	name, _ := channeltest.Call(request)
	writer.Header().Set("Content-Type", "application/json")
	if name == channelclient.ToolSessionList {
		fmt.Fprint(writer, `{"code":"ok","data":{"items":[{"id":"s","name":"session"}],"pagination":{"has_more_before":false,"has_more_after":false}}}`)
		return
	}
	writer.WriteHeader(http.StatusNotFound)
	fmt.Fprint(writer, `{"code":"channel.tool_not_found"}`)
}

// A background declaration refresh that times out keeps the last valid declarations callable.
func TestToolRefreshFailureKeepsCachedTools(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: 200 * time.Millisecond, TimeoutMax: time.Minute}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		source := &stallingToolsSource{release: make(chan struct{})}
		unstall := func() { source.once.Do(func() { close(source.release) }) }
		t.Cleanup(func() {
			unstall()
			if err := service.Close(); err != nil {
				t.Error(err)
			}
		})
		channeltest.Connect(t, service, source, nil)
		rows, err := service.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		id := rows[0].ID
		ctx := model.WithToolCaller(t.Context(), "user", "refresh-reader")
		if _, err := service.ListSessions(ctx, id, "", "", "", 0); err != nil {
			t.Fatalf("cached tool before refresh: %v", err)
		}
		source.stalled.Store(true)
		deadline := time.Now().Add(10 * time.Second)
		for source.listed.Load() < 2 {
			if _, _, toolsError, _ := service.Tools(ctx, id); toolsError != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("background refresh did not retry; listings=%d", source.listed.Load())
			}
			_, _ = service.CallTool(ctx, model.ToolInvocation{ChannelID: id, Name: channelclient.ToolSessionGet, Arguments: []byte(`{"sessionID":"s"}`)}, nil)
			time.Sleep(20 * time.Millisecond)
		}
		page, err := service.ListSessions(ctx, id, "", "", "", 0)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("cached tool after failed refresh: %+v %v (unavailable=%t)", page, err, errors.Is(err, errors.ErrUnavailable))
		}
		_, online, toolsError, err := service.Tools(ctx, id)
		if err != nil || !online || toolsError != "" {
			t.Fatalf("failed refresh published a declaration error: online=%t toolsError=%q err=%v", online, toolsError, err)
		}
	})
}

type reconnectRefreshSource struct {
	account            string
	blockNextTools     atomic.Bool
	declareSessionList atomic.Bool
	entered            chan struct{}
	enterOnce          sync.Once
	release            chan struct{}
	releaseOnce        sync.Once
}

func (s *reconnectRefreshSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account, SelfID: "self"}, nil
}

func (s *reconnectRefreshSource) ToolSpecs() []channelclient.ToolSpec {
	get, _ := channelclient.StandardTool(channelclient.ToolSessionGet)
	items := []channelclient.ToolSpec{get}
	if s.declareSessionList.Load() {
		list, _ := channelclient.StandardTool(channelclient.ToolSessionList)
		items = append(items, list)
	}
	if s.blockNextTools.Load() {
		s.enterOnce.Do(func() { close(s.entered) })
		<-s.release
	}
	return items
}

func (s *reconnectRefreshSource) unstall() {
	s.releaseOnce.Do(func() { close(s.release) })
}

func reportChannelEvent(t *testing.T, service *channel.Service, id base.ChannelID, eventType string) {
	t.Helper()
	if err := service.WithSession(t.Context(), id, "fixture", func(sessionCtx context.Context, info model.Channel) error {
		_, err := service.ReportEvent(sessionCtx, base.ChannelEvent{
			ChannelType: info.ChannelType,
			AccountID:   info.AccountID,
			Type:        eventType,
			Data:        jsontext.Value(`{}`),
		})
		return err
	}); err != nil {
		t.Fatalf("report %s: %v", eventType, err)
	}
}

func hasTool(tools []model.ChannelTool, name string) bool {
	return slices.ContainsFunc(tools, func(tool model.ChannelTool) bool {
		return tool.Name == name
	})
}

// Disconnecting mid-refresh must not leave refreshing stuck across a subsequent reconnect.
func TestRefreshRecoversAfterReconnect(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: time.Minute}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		source := &reconnectRefreshSource{
			account: "reconnect-refresh",
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		t.Cleanup(func() {
			source.unstall()
			if err := service.Close(); err != nil {
				t.Error(err)
			}
		})

		firstSession := channeltest.Connect(t, service, source, nil)
		rows, err := service.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("ListChannels = %+v, %v", rows, err)
		}
		id := rows[0].ID

		tools, online, toolsErr, err := service.Tools(t.Context(), id)
		if err != nil || !online || toolsErr != "" || hasTool(tools, channelclient.ToolSessionList) {
			t.Fatalf("initial Tools = %+v online=%t toolsErr=%q err=%v", tools, online, toolsErr, err)
		}

		source.blockNextTools.Store(true)
		reportChannelEvent(t, service, id, event.ToolsChanged)
		select {
		case <-source.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("mid-refresh GET /tools barrier was never reached")
		}

		if err := firstSession.Close(); err != nil {
			t.Fatalf("close first tunnel: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for service.IsOnline(id) {
			if time.Now().After(deadline) {
				t.Fatal("channel did not go offline after closing tunnel")
			}
			time.Sleep(10 * time.Millisecond)
		}
		source.blockNextTools.Store(false)
		source.unstall()

		channeltest.Connect(t, service, source, nil)
		if !service.IsOnline(id) {
			t.Fatal("channel did not come back online after reconnect")
		}

		source.declareSessionList.Store(true)
		reportChannelEvent(t, service, id, event.ToolsChanged)

		deadline = time.Now().Add(3 * time.Second)
		for {
			tools, online, toolsErr, err = service.Tools(t.Context(), id)
			if err != nil {
				t.Fatalf("Tools after reconnect: %v", err)
			}
			if online && toolsErr == "" && hasTool(tools, channelclient.ToolSessionList) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("tools.changed after reconnect never refreshed declarations: online=%t toolsErr=%q tools=%+v", online, toolsErr, tools)
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

type pendingRefreshSource struct {
	account            string
	docRef             string
	declareSessionList atomic.Bool
	uiSHA              atomic.Pointer[string]
	toolCalls          atomic.Int32
	resourceCalls      atomic.Int32
	blockOnToolCall    atomic.Int32
	entered            chan struct{}
	enterOnce          sync.Once
	release            chan struct{}
	releaseOnce        sync.Once
}

func (s *pendingRefreshSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account, SelfID: "self"}, nil
}

func (s *pendingRefreshSource) ToolSpecs() []channelclient.ToolSpec {
	get, _ := channelclient.StandardTool(channelclient.ToolSessionGet)
	items := []channelclient.ToolSpec{get}
	if s.declareSessionList.Load() {
		list, _ := channelclient.StandardTool(channelclient.ToolSessionList)
		items = append(items, list)
	}
	if s.toolCalls.Add(1) == s.blockOnToolCall.Load() {
		s.enterOnce.Do(func() { close(s.entered) })
		<-s.release
	}
	return items
}

func (s *pendingRefreshSource) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Content-Type", "application/json")
	switch {
	case request.Method == http.MethodGet && request.URL.Path == "/resources":
		s.resourceCalls.Add(1)
		fmt.Fprintf(writer, `{"code":"ok","data":{"resources":[{"uri":%q,"name":"ui-manifest","mimeType":%q}]}}`, channelclient.UIManifestResourceURI, channelclient.UIManifestMIMEType)
		return
	case request.Method == http.MethodPost && request.URL.Path == "/resources/read":
		var req struct {
			URI string `json:"uri"`
		}
		_ = json.UnmarshalRead(request.Body, &req)
		if req.URI != channelclient.UIManifestResourceURI {
			writer.WriteHeader(http.StatusNotFound)
			fmt.Fprint(writer, `{"code":"common.not_found"}`)
			return
		}
		manifestText := fmt.Sprintf(`{"builtinView":"conversation","ui":{"document":%q,"sha256":%q,"bridge":1}}`, s.docRef, *s.uiSHA.Load())
		payload, _ := json.Marshal(channelclient.ResourceReadResult{
			Contents: []channelclient.ResourceContent{{
				URI:      channelclient.UIManifestResourceURI,
				MIMEType: channelclient.UIManifestMIMEType,
				Text:     manifestText,
			}},
		})
		fmt.Fprintf(writer, `{"code":"ok","data":%s}`, payload)
		return
	}
	writer.WriteHeader(http.StatusNotFound)
	fmt.Fprint(writer, `{"code":"channel.tool_not_found"}`)
}

func (s *pendingRefreshSource) unstall() {
	s.releaseOnce.Do(func() { close(s.release) })
}

// Notifications arriving mid-refresh on the same binding coalesce into one follow-up refresh without busy-looping.
func TestRefreshPendingCoalescesWithoutBusyLoop(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: time.Minute}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		sha1, sha2 := strings.Repeat("1", 64), strings.Repeat("2", 64)
		source := &pendingRefreshSource{
			account: "pending-refresh",
			docRef:  "media://" + string(base.NewFileID()),
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		source.uiSHA.Store(&sha1)
		source.blockOnToolCall.Store(2)
		t.Cleanup(func() {
			source.unstall()
			if err := service.Close(); err != nil {
				t.Error(err)
			}
		})

		channeltest.Connect(t, service, source, nil)
		rows, err := service.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("ListChannels = %+v, %v", rows, err)
		}
		id := rows[0].ID

		if manifest, err := service.UIManifest(t.Context(), id, false); err != nil || manifest == nil || manifest.UI == nil || manifest.UI.SHA256 != sha1 {
			t.Fatalf("initial UIManifest = %+v, %v", manifest, err)
		}

		reportChannelEvent(t, service, id, event.ToolsChanged)
		select {
		case <-source.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("blocked refresh barrier was never reached")
		}

		source.declareSessionList.Store(true)
		source.uiSHA.Store(&sha2)
		reportChannelEvent(t, service, id, event.ResourcesChanged)
		reportChannelEvent(t, service, id, event.ToolsChanged)

		source.unstall()

		deadline := time.Now().Add(5 * time.Second)
		for {
			tools, online, toolsErr, err := service.Tools(t.Context(), id)
			if err != nil {
				t.Fatalf("Tools after pending refresh: %v", err)
			}
			manifest, err := service.UIManifest(t.Context(), id, false)
			if err != nil {
				t.Fatalf("UIManifest after pending refresh: %v", err)
			}
			if online && toolsErr == "" && hasTool(tools, channelclient.ToolSessionList) && manifest != nil && manifest.UI != nil && manifest.UI.SHA256 == sha2 && source.resourceCalls.Load() >= 3 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("pending refresh did not apply updated declarations: online=%t toolsErr=%q tools=%+v manifest=%+v toolCalls=%d resourceCalls=%d", online, toolsErr, tools, manifest, source.toolCalls.Load(), source.resourceCalls.Load())
			}
			time.Sleep(20 * time.Millisecond)
		}

		time.Sleep(300 * time.Millisecond)
		if gotTools, gotResources := source.toolCalls.Load(), source.resourceCalls.Load(); gotTools != 3 || gotResources != 3 {
			t.Fatalf("refresh counts did not settle cleanly: toolCalls=%d resourceCalls=%d, want 3/3", gotTools, gotResources)
		}
	})
}
