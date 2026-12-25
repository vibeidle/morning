package channel_test

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type searchMockSource struct {
	mu       sync.Mutex
	account  string
	tools    []channelclient.ToolSpec
	messages []channelclient.MessageResp
	failCode int
	delay    time.Duration
}

func (s *searchMockSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/tools":
		s.mu.Lock()
		items := slices.Clone(s.tools)
		s.mu.Unlock()
		raw, _ := json.Marshal(map[string]any{"code": "ok", "data": map[string]any{"items": items}})
		_, _ = w.Write(raw)
	case r.Method == http.MethodPost && r.URL.Path == "/call":
		var req channelclient.ToolRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"common.bad_request","message":"bad request"}`))
			return
		}
		switch req.Name {
		case channelclient.ToolChannelInfo:
			raw, _ := json.Marshal(map[string]any{"code": "ok", "data": map[string]any{"displayName": s.account, "selfID": "self"}})
			_, _ = w.Write(raw)
		case channelclient.ToolMessageSearch:
			s.mu.Lock()
			failCode := s.failCode
			delay := s.delay
			all := slices.Clone(s.messages)
			s.mu.Unlock()
			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-r.Context().Done():
					return
				}
			}
			if failCode != 0 {
				w.WriteHeader(failCode)
				code := "common.internal"
				switch failCode {
				case http.StatusBadRequest:
					code = "common.invalid_argument"
				case http.StatusNotFound:
					code = "common.not_found"
				case http.StatusServiceUnavailable:
					code = "common.unavailable"
				}
				raw, _ := json.Marshal(map[string]any{"code": code, "message": "source search error"})
				_, _ = w.Write(raw)
				return
			}
			var q channelclient.MessageSearchQuery
			if err := json.Unmarshal(req.Arguments, &q); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"common.invalid_argument","message":"invalid args"}`))
				return
			}
			matched := make([]channelclient.MessageResp, 0)
			for _, m := range all {
				if !strings.Contains(m.Content, q.Keyword) {
					continue
				}
				if q.SessionID != "" && m.SessionID != q.SessionID {
					continue
				}
				if q.SubsessionID != "" && m.SubsessionID != q.SubsessionID {
					continue
				}
				if q.SenderID != "" && m.SenderID != q.SenderID {
					continue
				}
				if q.Type != "" && m.Type != q.Type {
					continue
				}
				matched = append(matched, m)
			}
			slices.SortFunc(matched, func(a, b channelclient.MessageResp) int {
				if !a.Time.Equal(b.Time) {
					if a.Time.After(b.Time) {
						return -1
					}
					return 1
				}
				return strings.Compare(b.ID, a.ID)
			})
			startIdx := 0
			if q.After != "" {
				for idx, item := range matched {
					if item.ID == q.After {
						startIdx = idx + 1
						break
					}
				}
			}
			limit := q.Limit
			if limit <= 0 {
				limit = 20
			}
			endIdx := min(startIdx+limit, len(matched))
			pageItems := matched[startIdx:endIdx]
			hasMore := endIdx < len(matched)
			pag := base.Pagination{HasMoreAfter: hasMore}
			if hasMore && len(pageItems) > 0 {
				pag.AfterCursor = pageItems[len(pageItems)-1].ID
			}
			raw, _ := json.Marshal(map[string]any{"code": "ok", "data": map[string]any{"items": pageItems, "pagination": pag}})
			_, _ = w.Write(raw)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"channel.tool_not_found","message":"not found"}`))
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type fakeRemoteSearchRouter struct {
	mu       sync.Mutex
	handlers map[base.ChannelID]http.HandlerFunc
}

func (f *fakeRemoteSearchRouter) DeleteRemoteChannel(context.Context, base.ChannelID) error {
	return nil
}

func (f *fakeRemoteSearchRouter) RemoteCatalog() []model.RemoteChannel { return nil }

func (f *fakeRemoteSearchRouter) RemoteRequest(ctx context.Context, id base.ChannelID, _ string, req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	h := f.handlers[id]
	f.mu.Unlock()
	if h == nil {
		return nil, errors.ErrUnavailable
	}
	rec := httptest.NewRecorder()
	h(rec, req.WithContext(ctx))
	return rec.Result(), nil
}

func seedBackupDB(t *testing.T, svc *channel.Service, chID base.ChannelID, rows []model.Message) {
	t.Helper()
	ctx := t.Context()
	if _, err := svc.UpdateMessageBackup(ctx, chID, true); err != nil {
		t.Fatal(err)
	}
	emptyArray, err := sqltype.EncodeJSON([]base.Media{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Media.IsSQLNull() {
			row.Media = emptyArray
		}
		if row.Mentions.IsSQLNull() {
			row.Mentions = emptyArray
		}
		if err := svc.SeedBackupEventForTest(ctx, chID, row); err != nil {
			t.Fatal(err)
		}
	}
}

func connectMockChannel(t *testing.T, svc *channel.Service, chType, account string, src *searchMockSource) (base.ChannelID, func()) {
	t.Helper()
	id, closer, connected := channeltest.StartPeer(
		t,
		t.Context(),
		svc,
		model.Channel{ChannelType: chType, AccountID: account, Finger: account + "-finger"},
		&http.Server{Handler: src},
	)
	select {
	case err := <-connected:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	return id, func() {
		_ = closer.Close()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if !svc.IsOnline(id) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestFederatedMessageSearchAC1AC2AndNoMainDBLeak(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		home := t.TempDir()
		svc, err := channel.New(20, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 10 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		if err := svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := svc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}

		t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
		agentSpec, _ := channelclient.StandardTool(channelclient.ToolMessageSearch)
		infoSpec, _ := channelclient.StandardTool(channelclient.ToolChannelInfo)

		agentSrc := &searchMockSource{
			account: "agent",
			tools:   []channelclient.ToolSpec{infoSpec, agentSpec},
			messages: []channelclient.MessageResp{
				{ID: "ag_1", SessionID: "s_vip", SenderID: "u1", Time: t0.Add(1 * time.Minute), Type: "text", Content: "VIP合同违约金上限"},
				{ID: "ag_2", SessionID: "s_other", SenderID: "u2", Time: t0.Add(2 * time.Minute), Type: "text", Content: "普通会话违约金讨论"},
				{ID: "ag_3", SessionID: "s_vip", SenderID: "u1", Time: t0.Add(3 * time.Minute), Type: "text", Content: "VIP二次确认违约金"},
			},
		}
		chAgent, disconnectAgent := connectMockChannel(t, svc, "claude-code", "agent", agentSrc)

		dcBakSrc := &searchMockSource{
			account: "dc-bak",
			tools:   []channelclient.ToolSpec{infoSpec},
		}
		chDCBak, _ := connectMockChannel(t, svc, "discord", "dc-bak", dcBakSrc)
		seedBackupDB(t, svc, chDCBak, []model.Message{
			{ChannelID: chDCBak, SessionID: "s_1", ID: "wb_1", SenderID: "c1", Time: t0.Add(1 * time.Minute), Type: "text", Content: "s1违约金条款一"},
			{ChannelID: chDCBak, SessionID: "s_1", SubsessionID: "sub_1", ID: "wb_2", SenderID: "c1", Time: t0.Add(2 * time.Minute), Type: "text", Content: "s1子线程违约金"},
			{ChannelID: chDCBak, SessionID: "s_2", ID: "wb_3", SenderID: "c2", Time: t0.Add(3 * time.Minute), Type: "text", Content: "s2跨会话违约金"},
		})

		dcLiveSrc := &searchMockSource{
			account: "dc-live",
			tools:   []channelclient.ToolSpec{infoSpec},
		}
		chDCLive, _ := connectMockChannel(t, svc, "discord", "dc-live", dcLiveSrc)

		remoteMorning := base.NewMorningID()
		chRemote := base.NewChannelID()
		if err := handle.Write().WithContext(ctx).Create(&model.Channel{
			ID:          chRemote,
			MorningID:   remoteMorning,
			ChannelType: "discord",
			AccountID:   "remote-acct",
			Name:        "remote-dc",
			Finger:      "remote-finger",
		}).Error; err != nil {
			t.Fatal(err)
		}
		router := &fakeRemoteSearchRouter{
			handlers: map[base.ChannelID]http.HandlerFunc{
				chRemote: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"code":"common.not_found","message":"not found"}`))
				},
			},
		}
		svc.SetRemotes(router)
		if err := store.SetChannelEnablement(ctx, chRemote, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}

		res, err := svc.SearchMessages(ctx, model.MessageSearchQuery{Keyword: "违约金"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res.Coverage.LiveSearchedChannels, []base.ChannelID{chAgent}) {
			t.Fatalf("liveSearchedChannels = %v, want [%s]", res.Coverage.LiveSearchedChannels, chAgent)
		}
		if !slices.Equal(res.Coverage.BackupSearchedChannels, []base.ChannelID{chDCBak}) {
			t.Fatalf("backupSearchedChannels = %v, want [%s]", res.Coverage.BackupSearchedChannels, chDCBak)
		}
		unsearched := map[base.ChannelID]string{}
		for _, u := range res.Coverage.UnsearchedChannels {
			unsearched[u.ChannelID] = u.Reason
		}
		if unsearched[chDCLive] != model.MessageSearchUnsearchedSourceUnsupported || unsearched[chRemote] != model.MessageSearchUnsearchedRemoteUnsupported || len(unsearched) != 2 {
			t.Fatalf("unsearchedChannels = %+v", res.Coverage.UnsearchedChannels)
		}
		groupsByCh := map[base.ChannelID]model.MessageSearchGroup{}
		for _, g := range res.Groups {
			groupsByCh[g.ChannelID] = g
		}
		if g := groupsByCh[chAgent]; g.Mode != model.MessageSearchModeLive || g.MatchSemantics != model.MessageSearchMatchLiteralSubstring || len(g.Items) != 3 {
			t.Fatalf("ch_agent group = %+v", g)
		}
		if g := groupsByCh[chDCBak]; g.Mode != model.MessageSearchModeBackup || g.BackupAsOf == nil || g.BackupAsOf.IsZero() || len(g.Items) != 3 {
			t.Fatalf("ch_dc_bak group = %+v", g)
		}

		scoped, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword:    "违约金",
			ChannelIDs: []base.ChannelID{chDCBak},
			SessionID:  "s_1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(scoped.Groups) != 1 || len(scoped.Groups[0].Items) != 2 {
			t.Fatalf("scoped s_1 = %+v", scoped)
		}
		for _, item := range scoped.Groups[0].Items {
			if item.SessionID != "s_1" {
				t.Fatalf("scoped s_1 leaked session %s", item.SessionID)
			}
		}

		subScoped, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword:      "违约金",
			ChannelIDs:   []base.ChannelID{chDCBak},
			SessionID:    "s_1",
			SubsessionID: "sub_1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(subScoped.Groups) != 1 || len(subScoped.Groups[0].Items) != 1 || subScoped.Groups[0].Items[0].ID != "wb_2" {
			t.Fatalf("subScoped = %+v", subScoped)
		}

		p1, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword:    "违约金",
			ChannelIDs: []base.ChannelID{chAgent},
			Limit:      2,
		})
		if err != nil || len(p1.Groups) != 1 || len(p1.Groups[0].Items) != 2 || !p1.Groups[0].Pagination.HasMore || p1.Groups[0].Pagination.AfterCursor == "" {
			t.Fatalf("live page 1 = %+v %v", p1, err)
		}
		p2, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword: "违约金",
			Limit:   2,
			Cursor: &model.MessageSearchCursor{
				ChannelID: chAgent,
				Mode:      model.MessageSearchModeLive,
				After:     p1.Groups[0].Pagination.AfterCursor,
			},
		})
		if err != nil || len(p2.Groups) != 1 || len(p2.Groups[0].Items) != 1 || p2.Groups[0].Items[0].ID != "ag_1" || p2.Groups[0].Pagination.HasMore {
			t.Fatalf("live page 2 = %+v %v", p2, err)
		}

		if _, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword:    "违约金",
			ChannelIDs: []base.ChannelID{chAgent, chDCBak},
			Cursor: &model.MessageSearchCursor{
				ChannelID: chAgent,
				Mode:      model.MessageSearchModeLive,
				After:     p1.Groups[0].Pagination.AfterCursor,
			},
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("cursor with multiple channels err = %v, want ErrInvalidArgument", err)
		}

		seedBackupDB(t, svc, chAgent, []model.Message{
			{ChannelID: chAgent, SessionID: "s_vip", ID: "ag_bak_1", SenderID: "u1", Time: t0.Add(1 * time.Minute), Type: "text", Content: "备份违约金记录"},
		})

		agentSrc.mu.Lock()
		agentSrc.failCode = http.StatusInternalServerError
		agentSrc.mu.Unlock()
		degraded, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword:    "违约金",
			ChannelIDs: []base.ChannelID{chAgent},
		})
		if err != nil || len(degraded.Groups) != 1 || degraded.Groups[0].Mode != model.MessageSearchModeBackup || degraded.Groups[0].DegradedFrom != model.MessageSearchModeLive || degraded.Groups[0].Items[0].ID != "ag_bak_1" {
			t.Fatalf("live error degradation = %+v %v", degraded, err)
		}

		svc.SetSearchSourceTimeoutForTest(60 * time.Millisecond)
		agentSrc.mu.Lock()
		agentSrc.failCode = 0
		agentSrc.delay = 250 * time.Millisecond
		agentSrc.mu.Unlock()
		degradedTimeout, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword:    "违约金",
			ChannelIDs: []base.ChannelID{chAgent},
		})
		if err != nil || len(degradedTimeout.Groups) != 1 || degradedTimeout.Groups[0].Mode != model.MessageSearchModeBackup || degradedTimeout.Groups[0].DegradedFrom != model.MessageSearchModeLive {
			t.Fatalf("live timeout degradation = %+v %v", degradedTimeout, err)
		}

		agentSrc.mu.Lock()
		agentSrc.delay = 0
		agentSrc.mu.Unlock()
		disconnectAgent()
		if _, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword: "违约金",
			Cursor: &model.MessageSearchCursor{
				ChannelID: chAgent,
				Mode:      model.MessageSearchModeLive,
				After:     p1.Groups[0].Pagination.AfterCursor,
			},
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("disconnected locked live cursor err = %v, want ErrConflict", err)
		}

		var fragmentCount int64
		if err := handle.Read().WithContext(ctx).Table("search_fragments").Where("text LIKE ?", "%违约金%").Count(&fragmentCount).Error; err != nil {
			t.Fatal(err)
		}
		if fragmentCount != 0 {
			t.Fatalf("search_fragments leaked %d message body rows into main DB", fragmentCount)
		}
	})
}

func TestFederatedMessageSearchRemoteForwardAnd501(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		svc, err := channel.New(10, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 10 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		remoteMorning := base.NewMorningID()
		chSupported := base.NewChannelID()
		chNotImpl := base.NewChannelID()
		for _, pair := range []struct {
			id      base.ChannelID
			account string
		}{{chSupported, "rem-ok"}, {chNotImpl, "rem-501"}} {
			if err := handle.Write().WithContext(ctx).Create(&model.Channel{
				ID:          pair.id,
				MorningID:   remoteMorning,
				ChannelType: "discord",
				AccountID:   pair.account,
				Name:        pair.account,
				Finger:      pair.account + "-f",
			}).Error; err != nil {
				t.Fatal(err)
			}
		}

		page1Cursor := channel.EncodeSearchCursorForTest(chSupported, model.MessageSearchModeLive, "a", "tok1")
		conflictNow := false
		router := &fakeRemoteSearchRouter{
			handlers: map[base.ChannelID]http.HandlerFunc{
				chNotImpl: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotImplemented)
					_, _ = w.Write([]byte(`{"code":"common.unimplemented","message":"not implemented"}`))
				},
				chSupported: func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if conflictNow {
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte(`{"code":"common.conflict","message":"mode changed"}`))
						return
					}
					if r.URL.Query().Get("after") == page1Cursor {
						raw, _ := json.Marshal(map[string]any{
							"code": "ok",
							"data": map[string]any{
								"groups": []map[string]any{{
									"channelID":      chSupported,
									"mode":           "live",
									"matchSemantics": "literal_substring",
									"items":          []map[string]any{{"id": "rm_2", "channelID": chSupported, "sessionID": "rs1", "type": "text", "content": "remote hit 2"}},
									"pagination":     map[string]any{"hasMore": false},
								}},
								"coverage": map[string]any{
									"liveSearchedChannels":   []base.ChannelID{chSupported},
									"backupSearchedChannels": []base.ChannelID{},
									"unsearchedChannels":     []any{},
								},
							},
						})
						_, _ = w.Write(raw)
						return
					}
					raw, _ := json.Marshal(map[string]any{
						"code": "ok",
						"data": map[string]any{
							"groups": []map[string]any{{
								"channelID":      chSupported,
								"mode":           "live",
								"matchSemantics": "literal_substring",
								"items":          []map[string]any{{"id": "rm_1", "channelID": chSupported, "sessionID": "rs1", "type": "text", "content": "remote hit 1"}},
								"pagination":     map[string]any{"afterCursor": page1Cursor, "hasMore": true},
							}},
							"coverage": map[string]any{
								"liveSearchedChannels":   []base.ChannelID{chSupported},
								"backupSearchedChannels": []base.ChannelID{},
								"unsearchedChannels":     []any{},
							},
						},
					})
					_, _ = w.Write(raw)
				},
			},
		}
		svc.SetRemotes(router)
		for _, id := range []base.ChannelID{chSupported, chNotImpl} {
			if err := store.SetChannelEnablement(ctx, id, model.ChannelEnablementEnabled); err != nil {
				t.Fatal(err)
			}
		}

		res, err := svc.SearchMessages(ctx, model.MessageSearchQuery{Keyword: "remote"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Groups) != 1 || res.Groups[0].ChannelID != chSupported || len(res.Groups[0].Items) != 1 || res.Groups[0].Items[0].ID != "rm_1" || !res.Groups[0].Pagination.HasMore {
			t.Fatalf("remote federated page1 = %+v", res)
		}
		if len(res.Coverage.UnsearchedChannels) != 1 || res.Coverage.UnsearchedChannels[0].ChannelID != chNotImpl || res.Coverage.UnsearchedChannels[0].Reason != model.MessageSearchUnsearchedRemoteUnsupported {
			t.Fatalf("remote 501 coverage = %+v", res.Coverage)
		}

		res2, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword: "remote",
			Cursor: &model.MessageSearchCursor{
				ChannelID: chSupported,
				Mode:      model.MessageSearchModeLive,
				After:     res.Groups[0].Pagination.AfterCursor,
			},
		})
		if err != nil || len(res2.Groups) != 1 || res2.Groups[0].Items[0].ID != "rm_2" || res2.Groups[0].Pagination.HasMore {
			t.Fatalf("remote federated page2 = %+v %v", res2, err)
		}

		conflictNow = true
		if _, err := svc.SearchMessages(ctx, model.MessageSearchQuery{
			Keyword: "remote",
			Cursor: &model.MessageSearchCursor{
				ChannelID: chSupported,
				Mode:      model.MessageSearchModeLive,
				After:     page1Cursor,
			},
		}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("remote conflict err = %v, want ErrConflict", err)
		}

		if _, err := os.Stat(filepath.Join(t.TempDir(), string(chSupported))); !os.IsNotExist(err) {
			t.Fatal("remote channel must not touch local backup")
		}
	})
}

func TestFederatedMessageSearchMultiTargetErrorCoverageDisclosure(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		svc, err := channel.New(10, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 10 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		remoteMorning := base.NewMorningID()
		ch403 := base.NewChannelID()
		ch409 := base.NewChannelID()
		ch501 := base.NewChannelID()
		for _, pair := range []struct {
			id      base.ChannelID
			account string
		}{{ch403, "rem-403"}, {ch409, "rem-409"}, {ch501, "rem-501"}} {
			if err := handle.Write().WithContext(ctx).Create(&model.Channel{
				ID:          pair.id,
				MorningID:   remoteMorning,
				ChannelType: "discord",
				AccountID:   pair.account,
				Name:        pair.account,
				Finger:      pair.account + "-f",
			}).Error; err != nil {
				t.Fatal(err)
			}
		}

		router := &fakeRemoteSearchRouter{
			handlers: map[base.ChannelID]http.HandlerFunc{
				ch403: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"code":"common.permission_denied","message":"revoked"}`))
				},
				ch409: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"code":"common.conflict","message":"conflict"}`))
				},
				ch501: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotImplemented)
					_, _ = w.Write([]byte(`{"code":"common.unimplemented","message":"not implemented"}`))
				},
			},
		}
		svc.SetRemotes(router)
		for _, id := range []base.ChannelID{ch403, ch409, ch501} {
			if err := store.SetChannelEnablement(ctx, id, model.ChannelEnablementEnabled); err != nil {
				t.Fatal(err)
			}
		}

		res, err := svc.SearchMessages(ctx, model.MessageSearchQuery{Keyword: "probe"})
		if err != nil {
			t.Fatalf("multi-target federated search err = %v", err)
		}
		byID := map[base.ChannelID]model.UnsearchedChannel{}
		for _, u := range res.Coverage.UnsearchedChannels {
			byID[u.ChannelID] = u
		}
		if len(byID) != 3 {
			t.Fatalf("expected all 3 targets in unsearchedChannels, got %+v", res.Coverage)
		}
		if byID[ch403].Reason != model.MessageSearchUnsearchedSourceError || byID[ch403].Error == "" {
			t.Fatalf("ch403 unsearched = %+v, want source_error with error text", byID[ch403])
		}
		if byID[ch409].Reason != model.MessageSearchUnsearchedSourceError || byID[ch409].Error == "" {
			t.Fatalf("ch409 unsearched = %+v, want source_error with error text", byID[ch409])
		}
		if byID[ch501].Reason != model.MessageSearchUnsearchedRemoteUnsupported {
			t.Fatalf("ch501 unsearched = %+v, want remote_unsupported", byID[ch501])
		}

		if _, err := svc.SearchMessages(ctx, model.MessageSearchQuery{Keyword: "probe", ChannelIDs: []base.ChannelID{ch403}}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("single-target 403 err = %v, want ErrPermissionDenied", err)
		}
		if _, err := svc.SearchMessages(ctx, model.MessageSearchQuery{Keyword: "probe", ChannelIDs: []base.ChannelID{ch409}}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("single-target 409 err = %v, want ErrConflict", err)
		}
	})
}
