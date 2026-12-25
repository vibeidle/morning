package channel_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	service "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type adapter struct {
	identity model.Channel
	calls    atomic.Int64
	cancel   context.CancelFunc
}

func TestStartRepairDoesNotBlockHeartbeat(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		manager, err := service.New(2, service.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		registration, err := manager.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "start", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		row := model.ToolCall{ID: base.NewToolCallID(), Name: "test.interrupted", Status: "running"}
		if err := store.InsertToolCall(t.Context(), &row); err != nil {
			t.Fatal(err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		var updates atomic.Int32
		if err := handle.Write().Callback().Update().Before("gorm:update").Register("test:block_repair", func(tx *gorm.DB) {
			if tx.Statement.Table == "tool_calls" {
				if updates.Add(1) == 1 {
					close(entered)
				}
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		defer handle.Write().Callback().Update().Remove("test:block_repair")
		started := make(chan error, 1)
		go func() { started <- manager.Start(t.Context()) }()
		defer func() {
			close(release)
			if err := <-started; err != nil {
				t.Error(err)
			}
			if err := manager.Start(t.Context()); !errors.Is(err, errors.ErrConflict) {
				t.Error("repeated Start was not rejected", err)
			}
			repaired, err := store.ToolCall(t.Context(), row.ID)
			if err != nil || repaired.Status != "failed" || repaired.FinishedAt.IsZero() {
				t.Error("Start returned before repair", repaired, err)
			}
		}()
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("startup repair did not start")
		}
		heartbeat := make(chan error, 1)
		go func() {
			heartbeat <- manager.Heartbeat(base.ChannelID(registration.ChannelID), "fixture")
		}()
		select {
		case err := <-heartbeat:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("startup UPDATE held the connection lock")
		}
	})
}

func (a *adapter) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: a.identity.ChannelType, AccountID: a.identity.AccountID}, nil
}
func (a *adapter) SendMessage(ctx context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
	a.calls.Add(1)
	if len(r.Contents) == 1 && r.Contents[0].Content == "wait" {
		a.cancel()
		<-ctx.Done()
		return channelclient.SendResp{}, ctx.Err()
	}
	messages := make([]channelclient.MessageResp, 0, len(r.Contents))
	for _, content := range r.Contents {
		messages = append(messages, channelclient.MessageResp{ID: "sent", SessionID: r.SessionID, Type: content.Type, Content: content.Content})
	}
	return channelclient.SendResp{Messages: messages}, nil
}

func TestReverseConnection(t *testing.T) {
	t.Parallel()
	manager, err := service.New(4, service.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, channeltest.Store(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	ctx, cancel := context.WithCancel(model.WithToolCaller(t.Context(), "internal", "test"))
	defer cancel()
	a := &adapter{identity: model.Channel{ChannelType: "mock", AccountID: "account-a", Finger: "fixture"}, cancel: cancel}
	channelID, session, connected := channeltest.StartPeer(t, t.Context(), manager, a.identity, &http.Server{Handler: channeltest.Handler(a), ReadHeaderTimeout: time.Second})
	select {
	case err := <-connected:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("probe did not finish")
	}
	client, err := manager.GetClient(channelID)
	info, _ := manager.GetChannel(t.Context(), string(channelID))
	if err != nil || (info.ChannelType != a.identity.ChannelType || info.AccountID != a.identity.AccountID) {
		t.Fatal(info, err)
	}
	if _, err := client.SendMessage(model.WithToolCaller(t.Context(), "internal", "test"), channelclient.SendReq{SessionID: "s", Contents: []channelclient.SendContent{{Type: "text", Content: "hello"}}}); err != nil {
		t.Fatal(err)
	}
	if a.calls.Load() != 1 {
		t.Fatal("native operation repeated")
	}
	called := false
	err = manager.Connect(t.Context(), channelID, "fixture", func() (*tunnel.Session, error) { called = true; return nil, nil })
	if !errors.Is(err, errors.ErrConflict) || called {
		t.Fatal("conflict was not rejected before upgrade", err)
	}
	if _, err := client.SendMessage(ctx, channelclient.SendReq{SessionID: "s", Contents: []channelclient.SendContent{{Type: "text", Content: "wait"}}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request error = %v, want context.Canceled", err)
	}
	if a.calls.Load() != 2 {
		t.Fatalf("canceled operation calls = %d, want 2 including the successful call", a.calls.Load())
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for manager.IsOnline(channelID) {
		select {
		case <-deadline.C:
			t.Fatal("closed connection remains executable")
		case <-ticker.C:
		}
	}

	if err := manager.ApplyCurrent(channelID, client, func() error { t.Error("offline full sync reached commit"); return nil }); !errors.Is(err, errors.ErrConflict) {
		t.Fatal("offline full sync was not fenced", err)
	}
	if _, err := client.SendMessage(model.WithToolCaller(t.Context(), "internal", "test"), channelclient.SendReq{SessionID: "s", Contents: []channelclient.SendContent{{Type: "text"}}}); err == nil {
		t.Fatal("disconnected client executed")
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSyncCommitDoesNotBlockHeartbeat(t *testing.T) {
	t.Parallel()
	s, err := service.New(4, service.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, channeltest.Store(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	source := &adapter{identity: model.Channel{ChannelType: "mock", AccountID: "slow"}}
	channeltest.Connect(t, s, source, nil)
	resources, _ := s.ListChannels(t.Context(), model.Page{Limit: 100})
	info := resources[0]
	client, err := s.GetClient(info.ID)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := s.Register(t.Context(), "", true, model.Channel{Finger: "other", ChannelType: "mock", AccountID: "fast"})
	if err != nil {
		t.Fatal(err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.ApplyCurrent(info.ID, client, func() error { close(entered); <-release; return nil })
	}()
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	<-entered
	heartbeat := make(chan error, 1)
	go func() { heartbeat <- s.Heartbeat(base.ChannelID(reg.ChannelID), "other") }()
	select {
	case err := <-heartbeat:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("full sync commit blocked another Channel heartbeat")
	}
}

type reportedInfo struct{ calls atomic.Int32 }

func (s *reportedInfo) Info(context.Context) (model.Channel, error) {
	if s.calls.Add(1) == 1 {
		return model.Channel{ChannelType: "mock", AccountID: "registered"}, nil
	}
	return model.Channel{ChannelType: "different", AccountID: "reported", SelfID: "native-self", DisplayName: "display name"}, nil
}

func TestInfoUpdatesDisplayWithoutReplacingRegisteredIdentity(t *testing.T) {
	t.Parallel()
	s, err := service.New(2, service.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, channeltest.Store(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	channeltest.Connect(t, s, &reportedInfo{}, nil)
	rows, err := s.ListChannels(t.Context(), model.Page{Limit: 100})
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	row := rows[0]
	if row.ChannelType != "mock" || row.AccountID != "registered" || row.SelfID != "native-self" || row.DisplayName != "display name" || row.Name != "registered" || !s.IsOnline(row.ID) {
		t.Fatal("Info replaced registration identity or rejected a live connection", row)
	}
}

// TestClosePreservesReverseRequestFinalization creates the setup channel outside synctest so virtual time cannot advance during the network handshake.
func TestClosePreservesReverseRequestFinalization(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		setup := make(chan struct{})
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() { _ = h.Close() })
			ready := sync.OnceFunc(func() { close(setup) })
			defer ready()
			go func() { <-setup }()
			accepted := make(chan *tunnel.Session, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				session, err := tunnel.Upgrade(w, r)
				if err != nil {
					t.Error(err)
					return
				}
				accepted <- session
			}))
			defer server.Close()
			peer, err := tunnel.Dial(t.Context(), server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			session := <-accepted
			defer session.Close()
			info := model.Channel{ChannelType: "mock", AccountID: "close-finalization", Finger: "fixture"}
			remote := &http.Server{Handler: channeltest.Handler(&adapter{identity: info})}
			remoteDone := make(chan struct{})
			go func() { defer close(remoteDone); _ = peer.Serve(remote) }()
			defer func() { _ = remote.Close(); <-remoteDone }()
			s, err := service.New(2, service.ToolConfig{Timeout: time.Second}, store, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			row := model.ToolCall{ID: base.NewToolCallID(), Name: "test.finalization", Status: "running"}
			if err := store.InsertToolCall(t.Context(), &row); err != nil {
				t.Fatal(err)
			}
			entered, finalized := make(chan struct{}), make(chan struct{})
			s.SetHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(finalized)
				close(entered)
				<-r.Context().Done()
				time.Sleep(time.Millisecond)
				if err := h.Write().WithContext(context.WithoutCancel(r.Context())).Model(&model.ToolCall{}).Where("id = ?", row.ID).Update("status", "failed").Error; err != nil {
					t.Error(err)
				}
			}))
			reg, err := s.Register(t.Context(), "", true, info)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Connect(t.Context(), base.ChannelID(reg.ChannelID), "fixture", func() (*tunnel.Session, error) { return session, nil }); err != nil {
				t.Fatal(err)
			}
			requestDone := make(chan struct{})
			go func() {
				defer close(requestDone)
				response, _ := (&http.Client{Transport: peer.Transport()}).Get("http://morning.internal/finalize")
				if response != nil {
					response.Body.Close()
				}
			}()
			<-entered
			server.Close()
			ready()
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := store.ToolCall(t.Context(), row.ID)
			if err != nil || got.Status != "failed" {
				t.Errorf("Close returned with an unfinished reverse request record: status=%s err=%v", got.Status, err)
			}
			<-requestDone
			<-finalized
		})
	})
}
