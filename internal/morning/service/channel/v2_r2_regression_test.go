package channel_test

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type syntheticChannelAuthorizer struct{}

func (syntheticChannelAuthorizer) ChannelAccess(_ context.Context, authorization string) (*auth.Principal, error) {
	keyID := strings.TrimPrefix(authorization, "Bearer ")
	if keyID == "" || keyID == authorization {
		return nil, errors.ErrUnauthenticated
	}
	return &auth.Principal{
		Kind:     auth.APIKey,
		Subject:  keyID,
		APIKeyID: keyID,
		Admin:    true,
	}, nil
}

func connectCatalogPeerWithAccess(
	t *testing.T,
	ctx context.Context,
	svc *channel.Service,
	authorization string,
	socket bool,
	finger string,
	source channeltest.InfoReader,
) base.ChannelID {
	t.Helper()
	info, err := source.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	info.Finger = finger
	reg, err := svc.Register(ctx, authorization, socket, info)
	if err != nil {
		t.Fatal(err)
	}
	id := base.ChannelID(reg.ChannelID)
	connected := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connected <- svc.Connect(r.Context(), id, info.Finger, func() (*tunnel.Session, error) { return tunnel.Upgrade(w, r) })
	}))
	t.Cleanup(server.Close)
	session, err := tunnel.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	peer := &http.Server{Handler: channeltest.Handler(source)}
	var conns sync.WaitGroup
	peer.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			conns.Add(1)
		case http.StateClosed, http.StateHijacked:
			conns.Done()
		}
	}
	done := make(chan error, 1)
	go func() { done <- session.Serve(peer) }()
	t.Cleanup(func() {
		_ = peer.Close()
		_ = session.Close()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			return
		}
		drained := make(chan struct{})
		go func() {
			conns.Wait()
			close(drained)
		}()
		select {
		case <-drained:
		case <-timer.C:
		}
	})
	select {
	case err := <-connected:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatalf("channel did not connect: %v", ctx.Err())
	}
	return id
}

func setupCatalogStack(t *testing.T, ctx context.Context, store *db.Store) (*channel.Service, *entityservice.Service, *model.SessionTargets) {
	t.Helper()
	home := t.TempDir()
	st := model.NewSessionTargets()
	svc, err := channel.New(8, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, syntheticChannelAuthorizer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := svc.Close(); err != nil {
			t.Error(err)
		}
	})
	svc.SetSessionTargets(st)
	if err := svc.StartBackups(ctx, home, nil); err != nil {
		t.Fatal(err)
	}
	entSvc := entityservice.New(store)
	entSvc.SetChannelReader(svc)
	return svc, entSvc, st
}

// TestM1GroupMessageCreatedPreservesGroupOwnership verifies standard SDK MessageCreated events never rebind a group session into a sender DM or alter contact label rule matching.
func TestM1GroupMessageCreatedPreservesGroupOwnership(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		ctx := auth.WithPrincipal(t.Context(), admin)
		now := time.Now().UTC().Truncate(time.Second)

		src := &catalogTestSource{
			account: "m1-group-live",
			sessions: []channelclient.SessionResp{
				{ID: "room", GroupID: "guild", Name: "Guild Room", LastMessageTime: now.Add(-10 * time.Minute)},
			},
			messagesBySession: map[string][]channelclient.MessageResp{
				"room": {
					{ID: "m1", SessionID: "room", SenderID: "bob", Time: now.Add(-10 * time.Minute), Type: "text", Content: "bob says hi"},
					{ID: "m2", SessionID: "room", SenderID: "alice", Time: now.Add(-5 * time.Minute), Type: "text", Content: "alice says hi"},
				},
			},
		}

		svc, entSvc, st := setupCatalogStack(t, ctx, store)
		chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "fixture-m1", src)

		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: "guild", Name: "Guild"}, []model.GroupMember{
			{ChannelID: chID, GroupID: "guild", ContactID: "alice", DisplayName: "Alice"},
			{ChannelID: chID, GroupID: "guild", ContactID: "bob", DisplayName: "Bob"},
		}); err != nil {
			t.Fatal(err)
		}

		targets := []model.SessionTargetQuery{
			{Kind: model.IdentityKindGroup, SourceID: "guild"},
			{Kind: model.IdentityKindContact, SourceID: "alice"},
		}
		warm, complete, err := svc.ResolveIdentitySessionsOnline(ctx, chID, targets)
		if err != nil || !complete {
			t.Fatalf("warm resolve failed: complete=%v err=%v", complete, err)
		}
		if len(warm[model.SessionTargetKey{Kind: model.IdentityKindGroup, SourceID: "guild"}]) != 1 {
			t.Fatalf("expected guild group session pre-warmed, got %+v", warm)
		}

		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		labelRule := model.SessionRules{Labels: []string{"vip"}}
		hasLabels := func(identityURI string, labels []string) bool {
			return identityURI == aliceURI && slices.Contains(labels, "vip")
		}
		if st.MatchesRule(labelRule, chID, "room", hasLabels) {
			t.Fatalf("expected alice-only contact label rule to reject group room before event")
		}

		evTime := now
		evPayload, err := json.Marshal(channelmodel.Message{
			ID:        "m3",
			SessionID: "room",
			SenderID:  "alice",
			Time:      evTime,
			Type:      "text",
			Content:   "alice group message",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.WithSession(ctx, chID, "fixture-m1", func(sctx context.Context, info model.Channel) error {
			_, rErr := svc.ReportEvent(sctx, base.ChannelEvent{
				ChannelType: info.ChannelType,
				AccountID:   info.AccountID,
				Type:        "message.created",
				Time:        &evTime,
				Data:        evPayload,
			})
			return rErr
		}); err != nil {
			t.Fatalf("ReportEvent: %v", err)
		}

		after, complete, err := svc.ResolveIdentitySessionsOnline(ctx, chID, targets)
		if err != nil || !complete {
			t.Fatalf("after resolve failed: complete=%v err=%v", complete, err)
		}
		guildSessions := after[model.SessionTargetKey{Kind: model.IdentityKindGroup, SourceID: "guild"}]
		aliceSessions := after[model.SessionTargetKey{Kind: model.IdentityKindContact, SourceID: "alice"}]
		if len(guildSessions) != 1 || guildSessions[0].ID != "room" || !guildSessions[0].LastMessageTime.Equal(evTime) {
			t.Fatalf("expected room to stay bound to guild with updated time %v, got %+v", evTime, guildSessions)
		}
		if len(aliceSessions) != 0 {
			t.Fatalf("expected alice DM sessions to remain empty, got %+v", aliceSessions)
		}

		dmMsgs, err := entSvc.ListIdentityMessages(ctx, admin, aliceURI, "all", "dm", "", 30)
		if err != nil {
			t.Fatalf("ListIdentityMessages(dm): %v", err)
		}
		if len(dmMsgs.Items) != 0 {
			t.Fatalf("expected 0 DM messages for alice, got %+v", dmMsgs.Items)
		}
		if st.MatchesRule(labelRule, chID, "room", hasLabels) {
			t.Fatalf("expected alice-only contact label rule to STILL reject group room after MessageCreated")
		}
	})
}

// TestM2MultiThreadContactColdResolution verifies cold resolution with session.get declared never drops secondary threads for a contact.
func TestM2MultiThreadContactColdResolution(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		ctx := auth.WithPrincipal(t.Context(), admin)
		now := time.Now().UTC().Truncate(time.Second)

		src := &catalogTestSource{
			account:           "m2-two-threads",
			declareSessionGet: true,
			sessions: []channelclient.SessionResp{
				{ID: "alice", ContactID: "alice", Name: "Alice Old", LastMessageTime: now.Add(-time.Hour)},
				{ID: "thread2", ContactID: "alice", Name: "Alice Thread 2", LastMessageTime: now},
			},
			messagesBySession: map[string][]channelclient.MessageResp{
				"alice":   {{ID: "1", SessionID: "alice", SenderID: "alice", Time: now.Add(-time.Hour), Type: "text", Content: "old"}},
				"thread2": {{ID: "2", SessionID: "thread2", SenderID: "alice", Time: now, Type: "text", Content: "new"}},
			},
		}

		svc, entSvc, _ := setupCatalogStack(t, ctx, store)
		chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "fixture-m2", src)

		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")

		sessList, complete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		if err != nil || !complete || len(sessList) != 2 || sessList[0].ID != "thread2" {
			t.Fatalf("expected both DM sessions newest-first with complete=true, got len=%d complete=%v list=%+v err=%v", len(sessList), complete, sessList, err)
		}

		dmMsgs, err := entSvc.ListIdentityMessages(ctx, admin, aliceURI, "all", "dm", "", 30)
		if err != nil || len(dmMsgs.Items) != 2 || dmMsgs.Items[0].MessageID != "2" {
			t.Fatalf("expected 2 DM messages newest ID=2, got %+v err=%v", dmMsgs, err)
		}

		stats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
		if err != nil || stats.MessageCount30d == nil || *stats.MessageCount30d != 2 || stats.MessageCount30dApprox {
			t.Fatalf("expected exact 30d count=2 approx=false, got %+v err=%v", stats, err)
		}
	})
}

// TestM3ConnectionTakeoverInvalidatesCaches verifies replacing an active channel binding immediately evicts both session catalog and 30d stats cache.
func TestM3ConnectionTakeoverInvalidatesCaches(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		ctx := auth.WithPrincipal(t.Context(), admin)
		now := time.Now().UTC().Truncate(time.Second)

		srcA := &catalogTestSource{
			account:         "m3-takeover",
			declareEstimate: true,
			sessions: []channelclient.SessionResp{
				{ID: "old", ContactID: "alice", Name: "Old Session", LastMessageTime: now},
			},
			estimatesBySess: map[string]int64{"old": 7},
		}
		srcB := &catalogTestSource{
			account:         "m3-takeover",
			declareEstimate: true,
			sessions: []channelclient.SessionResp{
				{ID: "new", ContactID: "alice", Name: "New Session", LastMessageTime: now},
			},
			estimatesBySess: map[string]int64{"new": 8},
		}

		svc, entSvc, _ := setupCatalogStack(t, ctx, store)
		chID := connectCatalogPeerWithAccess(t, ctx, svc, "Bearer key-a", false, "finger-a", srcA)
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")

		beforeSess, complete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		if err != nil || !complete || len(beforeSess) != 1 || beforeSess[0].ID != "old" {
			t.Fatalf("expected old session before takeover, got %+v complete=%v err=%v", beforeSess, complete, err)
		}
		beforeStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
		if err != nil || beforeStats.MessageCount30d == nil || *beforeStats.MessageCount30d != 7 {
			t.Fatalf("expected count=7 before takeover, got %+v err=%v", beforeStats, err)
		}

		chIDB := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "finger-b", srcB)
		if chIDB != chID {
			t.Fatalf("expected takeover to reuse channel ID %s, got %s", chID, chIDB)
		}

		afterSess, complete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		if err != nil || !complete || len(afterSess) != 1 || afterSess[0].ID != "new" {
			t.Fatalf("expected new session immediately after takeover, got %+v complete=%v err=%v", afterSess, complete, err)
		}
		afterStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
		if err != nil || afterStats.MessageCount30d == nil || *afterStats.MessageCount30d != 8 {
			t.Fatalf("expected count=8 immediately after takeover, got %+v err=%v", afterStats, err)
		}
	})
}

type barrierCatalogSource struct {
	catalogTestSource
	listBarrierMu      sync.Mutex
	listBarrierActive  bool
	listBarrierReady   chan struct{}
	listBarrierRelease chan struct{}
	estBarrierMu       sync.Mutex
	estBarrierActive   bool
	estBarrierReady    chan struct{}
	estBarrierRelease  chan struct{}
}

func (b *barrierCatalogSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, query := channeltest.Call(r)
	if name == channelclient.ToolSessionList {
		b.listBarrierMu.Lock()
		active := b.listBarrierActive
		ready := b.listBarrierReady
		release := b.listBarrierRelease
		if active {
			b.listBarrierActive = false
		}
		b.listBarrierMu.Unlock()
		if active {
			b.catalogTestSource.mu.Lock()
			snap := slices.Clone(b.catalogTestSource.sessions)
			b.catalogTestSource.mu.Unlock()
			b.catalogTestSource.listSessionCalls.Add(1)
			close(ready)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			data, _ := json.Marshal(channelclient.SessionPage{Items: snap})
			fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
			return
		}
	}
	if name == channelclient.ToolMessageEstimate {
		b.estBarrierMu.Lock()
		active := b.estBarrierActive
		ready := b.estBarrierReady
		release := b.estBarrierRelease
		if active {
			b.estBarrierActive = false
		}
		b.estBarrierMu.Unlock()
		if active {
			sid := query.Get("sessionID")
			b.catalogTestSource.mu.Lock()
			cnt := b.catalogTestSource.estimatesBySess[sid]
			b.catalogTestSource.mu.Unlock()
			b.catalogTestSource.estimateCalls.Add(1)
			close(ready)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			now := time.Now().UTC().Truncate(24 * time.Hour)
			est := channelclient.MessageEstimate{
				G:     "day",
				Start: now.AddDate(0, 0, -30),
				End:   now.Add(24 * time.Hour),
				Total: channelclient.MessageEstimateCounts{Messages: cnt, TextBytes: cnt * 10, Types: map[string]int64{"text": cnt}},
				Items: []channelclient.MessageEstimateItem{
					{Start: now, End: now.Add(24 * time.Hour), Messages: cnt, TextBytes: cnt * 10, Types: map[string]int64{"text": cnt}},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			data, _ := json.Marshal(est)
			fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
			return
		}
	}
	b.catalogTestSource.serveCall(w, r, name, query)
}

// TestM3AndM4InFlightBarriers verifies epoch-isolated singleflight, pending activity merge during scan, and stats cache generation guard against stale overwrites.
func TestM3AndM4InFlightBarriers(t *testing.T) {
	t.Run("epoch_singleflight_isolation", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
			ctx := auth.WithPrincipal(t.Context(), admin)
			now := time.Now().UTC().Truncate(time.Second)

			ready := make(chan struct{})
			release := make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			defer releaseOnce()
			srcA := &barrierCatalogSource{
				account: "m3-epoch-barrier",
				sessions: []channelclient.SessionResp{
					{ID: "old", ContactID: "alice", Name: "Old", LastMessageTime: now},
				},
				listBarrierActive:  true,
				listBarrierReady:   ready,
				listBarrierRelease: release,
			}
			srcB := &catalogTestSource{
				account: "m3-epoch-barrier",
				sessions: []channelclient.SessionResp{
					{ID: "new", ContactID: "alice", Name: "New", LastMessageTime: now},
				},
			}

			svc, _, _ := setupCatalogStack(t, ctx, store)
			chID := connectCatalogPeerWithAccess(t, ctx, svc, "Bearer key-a", false, "finger-a", srcA)

			var wg sync.WaitGroup
			var firstSess []model.Session
			var firstErr error
			wg.Go(func() {
				firstSess, _, firstErr = svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
			})
			<-ready

			chIDB := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "finger-b", srcB)
			if chIDB != chID {
				t.Fatalf("expected same channel ID on takeover")
			}

			secondSess, complete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
			if err != nil || !complete || len(secondSess) != 1 || secondSess[0].ID != "new" {
				t.Fatalf("post-invalidation caller must get new session, got %+v complete=%v err=%v", secondSess, complete, err)
			}

			releaseOnce()
			wg.Wait()
			if firstErr == nil && (len(firstSess) != 1 || firstSess[0].ID != "new") {
				t.Fatalf("superseded caller must never return stale old session, got %+v", firstSess)
			}
		})
	})

	t.Run("inflight_scan_preserves_live_event_time", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
			ctx := auth.WithPrincipal(t.Context(), admin)
			oldTime := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
			newTime := oldTime.Add(time.Hour)

			ready := make(chan struct{})
			release := make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			defer releaseOnce()
			src := &barrierCatalogSource{
				account: "m4-event-barrier",
				sessions: []channelclient.SessionResp{
					{ID: "dm_alice", ContactID: "alice", Name: "Alice", LastMessageTime: oldTime},
				},
				listBarrierActive:  true,
				listBarrierReady:   ready,
				listBarrierRelease: release,
			}

			svc, _, _ := setupCatalogStack(t, ctx, store)
			chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "finger-m4e", src)

			var wg sync.WaitGroup
			wg.Go(func() {
				_, _, _ = svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
			})
			<-ready

			src.mu.Lock()
			src.sessions[0].LastMessageTime = newTime
			src.mu.Unlock()
			evPayload, _ := json.Marshal(channelmodel.Message{
				ID:        "live1",
				SessionID: "dm_alice",
				SenderID:  "alice",
				Time:      newTime,
				Type:      "text",
				Content:   "newer",
			})
			if err := svc.WithSession(ctx, chID, "finger-m4e", func(sctx context.Context, info model.Channel) error {
				_, rErr := svc.ReportEvent(sctx, base.ChannelEvent{
					ChannelType: info.ChannelType,
					AccountID:   info.AccountID,
					Type:        "message.created",
					Time:        &newTime,
					Data:        evPayload,
				})
				return rErr
			}); err != nil {
				t.Fatalf("ReportEvent: %v", err)
			}

			releaseOnce()
			wg.Wait()

			got, complete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
			if err != nil || !complete || len(got) != 1 || !got[0].LastMessageTime.Equal(newTime) {
				t.Fatalf("expected merged newer time %v after in-flight scan, got %+v complete=%v err=%v", newTime, got, complete, err)
			}
		})
	})

	t.Run("inflight_stats_cannot_overwrite_newer_cached_count", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
			ctx := auth.WithPrincipal(t.Context(), admin)
			now := time.Now().UTC().Truncate(time.Second)

			ready := make(chan struct{})
			release := make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			defer releaseOnce()
			src := &barrierCatalogSource{
				account:         "m4-stats-barrier",
				declareEstimate: true,
				sessions: []channelclient.SessionResp{
					{ID: "dm_alice", ContactID: "alice", Name: "Alice", LastMessageTime: now},
				},
				estimatesBySess:   map[string]int64{"dm_alice": 7},
				estBarrierActive:  true,
				estBarrierReady:   ready,
				estBarrierRelease: release,
			}

			svc, entSvc, _ := setupCatalogStack(t, ctx, store)
			chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "finger-m4s", src)
			if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
				t.Fatal(err)
			}
			aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")

			var wg sync.WaitGroup
			var firstStats model.IdentityStatsResult
			var firstErr error
			wg.Go(func() {
				firstStats, firstErr = entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			})
			<-ready

			src.mu.Lock()
			src.estimatesBySess["dm_alice"] = 8
			src.mu.Unlock()
			evTime := now.Add(time.Second)
			evPayload, _ := json.Marshal(channelmodel.Message{
				ID:        "live2",
				SessionID: "dm_alice",
				SenderID:  "alice",
				Time:      evTime,
				Type:      "text",
				Content:   "eighth",
			})
			if err := svc.WithSession(ctx, chID, "finger-m4s", func(sctx context.Context, info model.Channel) error {
				_, rErr := svc.ReportEvent(sctx, base.ChannelEvent{
					ChannelType: info.ChannelType,
					AccountID:   info.AccountID,
					Type:        "message.created",
					Time:        &evTime,
					Data:        evPayload,
				})
				return rErr
			}); err != nil {
				t.Fatalf("ReportEvent: %v", err)
			}

			secondStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			if err != nil || secondStats.MessageCount30d == nil || *secondStats.MessageCount30d != 8 {
				t.Fatalf("expected second stats=8, got %+v err=%v", secondStats, err)
			}

			releaseOnce()
			wg.Wait()
			if firstErr != nil || firstStats.MessageCount30d == nil || *firstStats.MessageCount30d != 7 {
				t.Fatalf("expected first stats=7, got %+v err=%v", firstStats, firstErr)
			}

			thirdStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			if err != nil || thirdStats.MessageCount30d == nil || *thirdStats.MessageCount30d != 8 {
				t.Fatalf("expected third stats to stay 8 (no stale overwrite by 7), got %+v err=%v", thirdStats, err)
			}
		})
	})
}

type alignedEstimateSource struct {
	catalogTestSource
}

func (a *alignedEstimateSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, query := channeltest.Call(r)
	if name == channelclient.ToolMessageEstimate {
		a.estimateCalls.Add(1)
		sid := query.Get("sessionID")
		startStr := query.Get("start")
		startT, _ := time.Parse(time.RFC3339Nano, startStr)
		dayStart := startT.UTC().Truncate(24 * time.Hour)
		dayEnd := time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		a.mu.Lock()
		msgs := slices.Clone(a.messagesBySession[sid])
		a.mu.Unlock()
		buckets := map[int64]*channelclient.MessageEstimateItem{}
		var total int64
		for _, m := range msgs {
			if m.Time.Before(dayStart) || !m.Time.Before(dayEnd) {
				continue
			}
			bStart := m.Time.UTC().Truncate(24 * time.Hour)
			b := buckets[bStart.Unix()]
			if b == nil {
				b = &channelclient.MessageEstimateItem{
					Start: bStart,
					End:   bStart.Add(24 * time.Hour),
					Types: map[string]int64{},
				}
				buckets[bStart.Unix()] = b
			}
			b.Messages++
			b.Types["text"]++
			total++
		}
		items := make([]channelclient.MessageEstimateItem, 0, len(buckets))
		for _, b := range buckets {
			items = append(items, *b)
		}
		slices.SortFunc(items, func(x, y channelclient.MessageEstimateItem) int {
			return x.Start.Compare(y.Start)
		})
		est := channelclient.MessageEstimate{
			G:     "day",
			Start: dayStart,
			End:   dayEnd,
			Total: channelclient.MessageEstimateCounts{Messages: total, Types: map[string]int64{"text": total}},
			Items: items,
		}
		w.Header().Set("Content-Type", "application/json")
		data, _ := json.Marshal(est)
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
		return
	}
	a.catalogTestSource.serveCall(w, r, name, query)
}

// TestM5DayBucketBoundaryAlignment verifies rolling 30d online stats exclude day-0 pre-cutoff messages for both groups and DMs.
func TestM5DayBucketBoundaryAlignment(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		ctx := auth.WithPrincipal(t.Context(), admin)
		now := time.Now().UTC().Truncate(time.Second)
		day0Midnight := now.AddDate(0, 0, -30).Truncate(24 * time.Hour)
		if !day0Midnight.Before(now.AddDate(0, 0, -30)) {
			day0Midnight = day0Midnight.Add(-time.Second)
		}

		src := &alignedEstimateSource{
			account:         "m5-aligned",
			declareEstimate: true,
			sessions: []channelclient.SessionResp{
				{ID: "grp_a", GroupID: "grp_a", Name: "Group A", LastMessageTime: now},
				{ID: "dm_alice", ContactID: "alice", Name: "Alice", LastMessageTime: now},
			},
			messagesBySession: map[string][]channelclient.MessageResp{
				"grp_a": {
					{ID: "g_old", SessionID: "grp_a", SenderID: "bob", Time: day0Midnight, Type: "text", Content: "before cutoff"},
					{ID: "g_now", SessionID: "grp_a", SenderID: "bob", Time: now.Add(-time.Minute), Type: "text", Content: "inside window"},
				},
				"dm_alice": {
					{ID: "d_old", SessionID: "dm_alice", SenderID: "alice", Time: day0Midnight, Type: "text", Content: "before cutoff"},
					{ID: "d_now", SessionID: "dm_alice", SenderID: "alice", Time: now.Add(-time.Minute), Type: "text", Content: "inside window"},
				},
			},
		}

		svc, entSvc, _ := setupCatalogStack(t, ctx, store)
		chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "finger-m5", src)

		if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: "grp_a", Name: "Group A"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}

		grpURI := uri.FormatIdentityURI(string(chID), model.IdentityKindGroup, "grp_a")
		grpStats, err := entSvc.GetIdentityStats(ctx, admin, grpURI, "all")
		if err != nil || grpStats.MessageCount30d == nil || *grpStats.MessageCount30d != 1 || grpStats.MessageCount30dApprox {
			t.Fatalf("group expected exact 1 (excluding day-0 pre-cutoff msg), got %+v err=%v", grpStats, err)
		}

		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		dmStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
		if err != nil || dmStats.MessageCount30d == nil || *dmStats.MessageCount30d != 1 || dmStats.MessageCount30dApprox {
			t.Fatalf("DM expected exact 1 (excluding day-0 pre-cutoff msg), got %+v err=%v", dmStats, err)
		}
	})
}

// TestM6CommonGroupCapNeverEvictsDM verifies 12 active common groups do not evict a zero-LastMessageTime DM in 30d stats.
func TestM6CommonGroupCapNeverEvictsDM(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		ctx := auth.WithPrincipal(t.Context(), admin)
		now := time.Now().UTC().Truncate(time.Second)

		sessions := []channelclient.SessionResp{
			{ID: "dm_alice", ContactID: "alice", Name: "Alice"},
		}
		msgsBySess := map[string][]channelclient.MessageResp{
			"dm_alice": {{ID: "dm1", SessionID: "dm_alice", SenderID: "alice", Time: now, Type: "text", Content: "dm msg"}},
		}
		for i := range 12 {
			gid := fmt.Sprintf("grp_%02d", i)
			sessions = append(sessions, channelclient.SessionResp{
				ID:              gid,
				GroupID:         gid,
				Name:            gid,
				LastMessageTime: now.Add(-time.Duration(i+1) * time.Minute),
			})
			msgsBySess[gid] = []channelclient.MessageResp{
				{ID: fmt.Sprintf("g%d", i), SessionID: gid, SenderID: "alice", Time: now.Add(-time.Duration(i+1) * time.Minute), Type: "text", Content: "grp msg"},
			}
		}

		src := &catalogTestSource{
			account:           "m6-cap-dm",
			sessions:          sessions,
			messagesBySession: msgsBySess,
		}
		svc, entSvc, _ := setupCatalogStack(t, ctx, store)
		chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "fixture-m6", src)

		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		for i := range 12 {
			gid := fmt.Sprintf("grp_%02d", i)
			if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: gid, Name: gid}, []model.GroupMember{
				{ChannelID: chID, GroupID: gid, ContactID: "alice", DisplayName: "Alice"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		stats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
		if err != nil || stats.MessageCount30d == nil || *stats.MessageCount30d != 13 || stats.MessageCount30dApprox {
			t.Fatalf("expected exact 13 (12 groups + 1 zero-time DM) approx=false, got %+v err=%v", stats, err)
		}
	})
}

// TestM1OwnerlessSessionReResolvedOnEvent verifies a cataloged session with empty GroupID and ContactID triggers authoritative refresh on MessageCreated instead of staying stuck ownerless.
func TestM1OwnerlessSessionReResolvedOnEvent(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		ctx := auth.WithPrincipal(t.Context(), admin)
		oldTime := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
		evTime := time.Now().UTC().Truncate(time.Second)

		src := &catalogTestSource{
			account: "m1-ownerless",
			sessions: []channelclient.SessionResp{
				{ID: "notyet", Name: "Pending Group", LastMessageTime: oldTime},
				{ID: "dm_alice", ContactID: "alice", Name: "Alice", LastMessageTime: oldTime},
			},
		}

		svc, _, _ := setupCatalogStack(t, ctx, store)
		chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "fixture-m1-ownerless", src)

		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: "guild", Name: "Guild"}, nil); err != nil {
			t.Fatal(err)
		}

		warm, complete, err := svc.ResolveIdentitySessionsOnline(ctx, chID, []model.SessionTargetQuery{
			{Kind: model.IdentityKindGroup, SourceID: "guild"},
			{Kind: model.IdentityKindContact, SourceID: "alice"},
		})
		if err != nil || !complete {
			t.Fatalf("warm resolve failed: complete=%v err=%v", complete, err)
		}
		if len(warm[model.SessionTargetKey{Kind: model.IdentityKindGroup, SourceID: "guild"}]) != 0 {
			t.Fatalf("expected guild empty before ownership populated, got %+v", warm)
		}

		src.mu.Lock()
		src.sessions[0].GroupID = "guild"
		src.sessions[0].LastMessageTime = evTime
		src.mu.Unlock()

		evPayload, _ := json.Marshal(channelmodel.Message{
			ID:        "ownerless-1",
			SessionID: "notyet",
			SenderID:  "alice",
			Time:      evTime,
			Type:      "text",
			Content:   "now owned by guild",
		})
		if err := svc.WithSession(ctx, chID, "fixture-m1-ownerless", func(sctx context.Context, info model.Channel) error {
			_, rErr := svc.ReportEvent(sctx, base.ChannelEvent{
				ChannelType: info.ChannelType,
				AccountID:   info.AccountID,
				Type:        "message.created",
				Time:        &evTime,
				Data:        evPayload,
			})
			return rErr
		}); err != nil {
			t.Fatalf("ReportEvent: %v", err)
		}

		after, complete, err := svc.ResolveIdentitySessionsOnline(ctx, chID, []model.SessionTargetQuery{
			{Kind: model.IdentityKindGroup, SourceID: "guild"},
			{Kind: model.IdentityKindContact, SourceID: "alice"},
		})
		if err != nil || !complete {
			t.Fatalf("after resolve failed: complete=%v err=%v", complete, err)
		}
		guildRows := after[model.SessionTargetKey{Kind: model.IdentityKindGroup, SourceID: "guild"}]
		aliceRows := after[model.SessionTargetKey{Kind: model.IdentityKindContact, SourceID: "alice"}]
		if len(guildRows) != 1 || guildRows[0].ID != "notyet" {
			t.Fatalf("expected guild to resolve notyet after ownerless event, got %+v", guildRows)
		}
		if len(aliceRows) != 1 || aliceRows[0].ID != "dm_alice" {
			t.Fatalf("expected alice DM to stay strictly dm_alice, got %+v", aliceRows)
		}

		selfTime := evTime.Add(time.Minute)
		selfPayload, _ := json.Marshal(channelmodel.Message{
			ID:        "dm-self-1",
			SessionID: "dm_alice",
			SenderID:  "self",
			Time:      selfTime,
			Type:      "text",
			Content:   "self dm ping",
		})
		if err := svc.WithSession(ctx, chID, "fixture-m1-ownerless", func(sctx context.Context, info model.Channel) error {
			_, rErr := svc.ReportEvent(sctx, base.ChannelEvent{
				ChannelType: info.ChannelType,
				AccountID:   info.AccountID,
				Type:        "message.created",
				Time:        &selfTime,
				Data:        selfPayload,
			})
			return rErr
		}); err != nil {
			t.Fatalf("ReportEvent(self dm): %v", err)
		}
		afterSelf, complete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		if err != nil || !complete || len(afterSelf) != 1 || !afterSelf[0].LastMessageTime.Equal(selfTime) {
			t.Fatalf("expected known DM self message to advance time to %v, got %+v complete=%v err=%v", selfTime, afterSelf, complete, err)
		}
	})
}

// TestM4MissingSessionDuringScanNotCachedAsExactZero verifies an unknown session arriving during an in-flight catalog scan never returns complete=true empty or caches exact 0 in GetIdentityStats.
func TestM4MissingSessionDuringScanNotCachedAsExactZero(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		ctx := auth.WithPrincipal(t.Context(), admin)
		now := time.Now().UTC().Truncate(time.Second)

		ready := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()

		src := &barrierCatalogSource{
			account: "m4-r2-missing-session",
			sessions: []channelclient.SessionResp{
				{ID: "other", ContactID: "bob", Name: "Bob", LastMessageTime: now},
			},
			messagesBySession:  map[string][]channelclient.MessageResp{},
			listBarrierActive:  true,
			listBarrierReady:   ready,
			listBarrierRelease: release,
		}

		svc, entSvc, _ := setupCatalogStack(t, ctx, store)
		chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "fixture-m4-r2", src)
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")

		var wg sync.WaitGroup
		var initialRows []model.Session
		var initialComplete bool
		var initialErr error
		wg.Go(func() {
			initialRows, initialComplete, initialErr = svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		})
		<-ready

		src.mu.Lock()
		src.sessions = append(src.sessions, channelclient.SessionResp{
			ID:              "late",
			ContactID:       "alice",
			Name:            "Alice Late",
			LastMessageTime: now,
		})
		src.messagesBySession["late"] = []channelclient.MessageResp{
			{ID: "m1", SessionID: "late", SenderID: "alice", Time: now, Type: "text", Content: "hello"},
		}
		src.mu.Unlock()

		evPayload, _ := json.Marshal(channelmodel.Message{
			ID:        "m1",
			SessionID: "late",
			SenderID:  "alice",
			Time:      now,
			Type:      "text",
			Content:   "hello",
		})
		if err := svc.WithSession(ctx, chID, "fixture-m4-r2", func(sctx context.Context, info model.Channel) error {
			_, rErr := svc.ReportEvent(sctx, base.ChannelEvent{
				ChannelType: info.ChannelType,
				AccountID:   info.AccountID,
				Type:        "message.created",
				Time:        &now,
				Data:        evPayload,
			})
			return rErr
		}); err != nil {
			t.Fatalf("ReportEvent: %v", err)
		}

		var statsRes model.IdentityStatsResult
		var statsErr error
		wg.Go(func() {
			statsRes, statsErr = entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
		})
		unblock()
		wg.Wait()

		if initialErr != nil {
			t.Fatalf("initial sessions error: %v", initialErr)
		}
		if initialComplete && len(initialRows) == 0 {
			t.Fatalf("missed new session but claimed complete empty history")
		}
		if statsErr != nil {
			t.Fatalf("post-event GetIdentityStats error: %v", statsErr)
		}
		if statsRes.MessageCount30d == nil || *statsRes.MessageCount30d != 1 || statsRes.MessageCount30dApprox {
			t.Fatalf("expected post-event GetIdentityStats to return exact 1 (never cache 0), got %+v", statsRes)
		}

		nextRows, nextComplete, err := svc.ListIdentitySessionsOnline(ctx, chID, model.IdentityKindContact, "alice", 20)
		if err != nil || !nextComplete || len(nextRows) != 1 || nextRows[0].ID != "late" {
			t.Fatalf("expected subsequent lookup to see late session, got %+v complete=%v err=%v", nextRows, nextComplete, err)
		}
		thirdStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
		if err != nil || thirdStats.MessageCount30d == nil || *thirdStats.MessageCount30d != 1 || thirdStats.MessageCount30dApprox {
			t.Fatalf("expected cached stats=1, got %+v err=%v", thirdStats, err)
		}
	})
}

type dmBarrierCatalogSource struct {
	catalogTestSource
	dmSessionID string
	dmCalls     atomic.Int64
	dmBarrier   atomic.Bool
	dmReady     chan struct{}
	dmRelease   chan struct{}
}

func (s *dmBarrierCatalogSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, query := channeltest.Call(r)
	if name == channelclient.ToolMessageList && query.Get("sessionID") == s.dmSessionID {
		s.dmCalls.Add(1)
		if s.dmBarrier.CompareAndSwap(true, false) {
			close(s.dmReady)
			select {
			case <-s.dmRelease:
			case <-r.Context().Done():
				return
			}
		}
	}
	s.serveCall(w, r, name, query)
}

type pausingStatsChannelReader struct {
	*channel.Service
	pauseOnce atomic.Bool
	entered   chan struct{}
	release   chan struct{}
}

func (r *pausingStatsChannelReader) IdentityMessageCount30d(ctx context.Context, req model.IdentityMessageCount30dRequest) (model.IdentityMessageCount30dResult, error) {
	if r.pauseOnce.CompareAndSwap(true, false) {
		close(r.entered)
		select {
		case <-r.release:
		case <-ctx.Done():
			return model.IdentityMessageCount30dResult{}, ctx.Err()
		}
	}
	return r.Service.IdentityMessageCount30d(ctx, req)
}

// TestGroupMembershipChangeStatsBarrier verifies a group membership update and message.created event landing
// before or after IdentityMessageCount30d starts can never allow an older in-flight stats call to overwrite a newer cached count.
func TestGroupMembershipChangeStatsBarrier(t *testing.T) {
	buildFixture := func(now time.Time) *dmBarrierCatalogSource {
		dmMsgs := make([]channelclient.MessageResp, 0, 7)
		for i := range 7 {
			dmMsgs = append(dmMsgs, channelclient.MessageResp{
				ID:        fmt.Sprintf("dm_%d", i),
				SessionID: "dm_alice",
				SenderID:  "alice",
				Time:      now.Add(-time.Duration(i+1) * time.Minute),
				Type:      "text",
				Content:   fmt.Sprintf("dm %d", i),
			})
		}
		src := &dmBarrierCatalogSource{
			account: "m1-group-stats-barrier",
			sessions: []channelclient.SessionResp{
				{ID: "dm_alice", ContactID: "alice", Name: "Alice", LastMessageTime: now.Add(-time.Minute)},
				{ID: "room", GroupID: "g", Name: "", LastMessageTime: now.Add(-time.Minute)},
			},
			messagesBySession: map[string][]channelclient.MessageResp{
				"dm_alice": dmMsgs,
				"room": {
					{ID: "g_1", SessionID: "room", SenderID: "alice", Time: now.Add(-30 * time.Second), Type: "text", Content: "group msg"},
				},
			},
			dmSessionID: "dm_alice",
			dmReady:     make(chan struct{}),
			dmRelease:   make(chan struct{}),
		}
		return src
	}

	t.Run("pre_stats_entry_pause_cannot_overwrite_newer_cached_count", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
			ctx := auth.WithPrincipal(t.Context(), admin)
			now := time.Now().UTC().Truncate(time.Second)

			src := buildFixture(now)
			releaseDMOnce := sync.OnceFunc(func() { close(src.dmRelease) })
			defer releaseDMOnce()

			svc, entSvc, _ := setupCatalogStack(t, ctx, store)
			wrapper := &pausingStatsChannelReader{
				Service: svc,
				entered: make(chan struct{}),
				release: make(chan struct{}),
			}
			wrapper.pauseOnce.Store(true)
			releaseEnterOnce := sync.OnceFunc(func() { close(wrapper.release) })
			defer releaseEnterOnce()
			entSvc.SetChannelReader(wrapper)

			chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "finger-m1-pre", src)
			if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: "g", Name: "Shared Room"}, nil); err != nil {
				t.Fatal(err)
			}
			aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")

			var wg sync.WaitGroup
			var firstStats model.IdentityStatsResult
			var firstErr error
			wg.Go(func() {
				firstStats, firstErr = entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			})
			<-wrapper.entered

			if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: "g", Name: "Shared Room"}, []model.GroupMember{
				{ChannelID: chID, GroupID: "g", ContactID: "alice", DisplayName: "Alice"},
			}); err != nil {
				t.Fatal(err)
			}
			evTime := now.Add(time.Second)
			evPayload, _ := json.Marshal(channelmodel.Message{
				ID:        "g_live",
				SessionID: "room",
				SenderID:  "alice",
				Time:      evTime,
				Type:      "text",
				Content:   "joined room",
			})
			if err := svc.WithSession(ctx, chID, "finger-m1-pre", func(sctx context.Context, info model.Channel) error {
				_, rErr := svc.ReportEvent(sctx, base.ChannelEvent{
					ChannelType: info.ChannelType,
					AccountID:   info.AccountID,
					Type:        "message.created",
					Time:        &evTime,
					Data:        evPayload,
				})
				return rErr
			}); err != nil {
				t.Fatalf("ReportEvent: %v", err)
			}

			src.dmBarrier.Store(true)
			releaseEnterOnce()
			<-src.dmReady

			secondStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			if err != nil || secondStats.MessageCount30d == nil || *secondStats.MessageCount30d != 8 || secondStats.MessageCount30dApprox {
				t.Fatalf("expected second stats=8 exact, got %+v err=%v", secondStats, err)
			}

			releaseDMOnce()
			wg.Wait()
			if firstErr != nil || firstStats.MessageCount30d == nil {
				t.Fatalf("expected first stats without error, got %+v err=%v", firstStats, firstErr)
			}

			thirdStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			if err != nil || thirdStats.MessageCount30d == nil || *thirdStats.MessageCount30d != 8 || thirdStats.MessageCount30dApprox {
				t.Fatalf("expected third stats=8 exact (no stale overwrite), got first=%d second=%d third=%+v err=%v", *firstStats.MessageCount30d, *secondStats.MessageCount30d, thirdStats, err)
			}
			if got := src.dmCalls.Load(); got != 2 {
				t.Fatalf("expected dmCalls=2 proving third hit cache, got %d", got)
			}
		})
	})

	t.Run("post_group_load_dm_barrier_cannot_overwrite_newer_cached_count", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
			ctx := auth.WithPrincipal(t.Context(), admin)
			now := time.Now().UTC().Truncate(time.Second)

			src := buildFixture(now)
			src.dmBarrier.Store(true)
			releaseDMOnce := sync.OnceFunc(func() { close(src.dmRelease) })
			defer releaseDMOnce()

			svc, entSvc, _ := setupCatalogStack(t, ctx, store)
			chID := connectCatalogPeerWithAccess(t, ctx, svc, "", true, "finger-m1-post", src)
			if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: "g", Name: "Shared Room"}, nil); err != nil {
				t.Fatal(err)
			}
			aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")

			var wg sync.WaitGroup
			var firstStats model.IdentityStatsResult
			var firstErr error
			wg.Go(func() {
				firstStats, firstErr = entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			})
			<-src.dmReady

			if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: "g", Name: "Shared Room"}, []model.GroupMember{
				{ChannelID: chID, GroupID: "g", ContactID: "alice", DisplayName: "Alice"},
			}); err != nil {
				t.Fatal(err)
			}
			evTime := now.Add(time.Second)
			evPayload, _ := json.Marshal(channelmodel.Message{
				ID:        "g_live",
				SessionID: "room",
				SenderID:  "alice",
				Time:      evTime,
				Type:      "text",
				Content:   "joined room",
			})
			if err := svc.WithSession(ctx, chID, "finger-m1-post", func(sctx context.Context, info model.Channel) error {
				_, rErr := svc.ReportEvent(sctx, base.ChannelEvent{
					ChannelType: info.ChannelType,
					AccountID:   info.AccountID,
					Type:        "message.created",
					Time:        &evTime,
					Data:        evPayload,
				})
				return rErr
			}); err != nil {
				t.Fatalf("ReportEvent: %v", err)
			}

			secondStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			if err != nil || secondStats.MessageCount30d == nil || *secondStats.MessageCount30d != 8 || secondStats.MessageCount30dApprox {
				t.Fatalf("expected second stats=8 exact, got %+v err=%v", secondStats, err)
			}

			releaseDMOnce()
			wg.Wait()
			if firstErr != nil || firstStats.MessageCount30d == nil || *firstStats.MessageCount30d != 7 {
				t.Fatalf("expected first stats=7, got %+v err=%v", firstStats, firstErr)
			}

			thirdStats, err := entSvc.GetIdentityStats(ctx, admin, aliceURI, "all")
			if err != nil || thirdStats.MessageCount30d == nil || *thirdStats.MessageCount30d != 8 || thirdStats.MessageCount30dApprox {
				t.Fatalf("expected third stats=8 exact (no stale overwrite by 7), got %+v err=%v", thirdStats, err)
			}
			if got := src.dmCalls.Load(); got != 2 {
				t.Fatalf("expected dmCalls=2 proving third hit cache, got %d", got)
			}
		})
	})
}
