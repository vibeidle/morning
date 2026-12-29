package tool_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type staticToolAccounts map[string]*auth.Principal

func (a staticToolAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if p, ok := a[subject]; ok {
		return p, nil
	}
	return nil, errors.ErrUnauthenticated
}

type liveSearchFixture struct {
	mu       sync.Mutex
	messages []channelclient.MessageResp
}

func (f *liveSearchFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && r.URL.Path == "/tools" {
		infoSpec, _ := channelclient.StandardTool(channelclient.ToolChannelInfo)
		searchSpec, _ := channelclient.StandardTool(channelclient.ToolMessageSearch)
		raw, _ := json.Marshal(map[string]any{"code": "ok", "data": map[string]any{"items": []channelclient.ToolSpec{infoSpec, searchSpec}}})
		_, _ = w.Write(raw)
		return
	}
	var req channelclient.ToolRequest
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch req.Name {
	case channelclient.ToolChannelInfo:
		_, _ = w.Write([]byte(`{"code":"ok","data":{"displayName":"agent","selfID":"self"}}`))
	case channelclient.ToolMessageSearch:
		var q channelclient.MessageSearchQuery
		_ = json.Unmarshal(req.Arguments, &q)
		startT, endT, _ := q.TimeRange()
		f.mu.Lock()
		all := slices.Clone(f.messages)
		f.mu.Unlock()
		matched := make([]channelclient.MessageResp, 0)
		for _, m := range all {
			if !strings.Contains(m.Content, q.Keyword) {
				continue
			}
			if q.SessionID != "" && m.SessionID != q.SessionID {
				continue
			}
			if !startT.IsZero() && m.Time.Before(startT) {
				continue
			}
			if !endT.IsZero() && !m.Time.Before(endT) {
				continue
			}
			matched = append(matched, m)
		}
		reverse := q.Before != "" || (q.After == "" && q.Start == "")
		slices.SortFunc(matched, func(a, b channelclient.MessageResp) int {
			if !a.Time.Equal(b.Time) {
				if reverse {
					if a.Time.After(b.Time) {
						return -1
					}
					return 1
				}
				if a.Time.Before(b.Time) {
					return -1
				}
				return 1
			}
			if reverse {
				return strings.Compare(b.ID, a.ID)
			}
			return strings.Compare(a.ID, b.ID)
		})
		startIdx := 0
		anchor := q.After
		if reverse {
			anchor = q.Before
		}
		if anchor != "" && anchor != "END" {
			for idx, item := range matched {
				if item.ID == anchor {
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
		pageItems := slices.Clone(matched[startIdx:endIdx])
		more := endIdx < len(matched)
		if reverse {
			slices.Reverse(pageItems)
		}
		pagination := base.Pagination{}
		if len(pageItems) > 0 {
			if reverse {
				pagination.HasMoreBefore = more
				if more {
					pagination.BeforeCursor = pageItems[0].ID
				}
				if q.Before != "" && q.Before != "END" {
					pagination.HasMoreAfter = true
					pagination.AfterCursor = pageItems[len(pageItems)-1].ID
				}
			} else {
				pagination.HasMoreAfter = more
				if more {
					pagination.AfterCursor = pageItems[len(pageItems)-1].ID
				}
				if q.After != "" {
					pagination.HasMoreBefore = true
					pagination.BeforeCursor = pageItems[0].ID
				}
			}
		}
		raw, _ := json.Marshal(map[string]any{"code": "ok", "data": map[string]any{"items": pageItems, "pagination": pagination}})
		_, _ = w.Write(raw)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type fakeToolRemoteRouter struct {
	mu       sync.Mutex
	handlers map[base.ChannelID]http.HandlerFunc
}

func (r *fakeToolRemoteRouter) RemoteRequest(_ context.Context, channelID base.ChannelID, _ string, req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	h, ok := r.handlers[channelID]
	r.mu.Unlock()
	if !ok {
		return nil, errors.ErrUnavailable.New("remote offline")
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec.Result(), nil
}

func (*fakeToolRemoteRouter) DeleteRemoteChannel(context.Context, base.ChannelID) error {
	return nil
}

func (*fakeToolRemoteRouter) RemoteCatalog() []model.RemoteChannel { return nil }

func TestBuiltinMessageSearchBusinessSessionIsolationAC3(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc, err := channel.New(10, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 10 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		if err := svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		backupHome := t.TempDir()
		chOther, err := store.EnsureChannel(ctx, "discord", "ac3-other")
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		emptyArr, err := sqltype.EncodeJSON([]base.Media{})
		if err != nil {
			t.Fatal(err)
		}
		seedToolBackup(t, backupHome, chOther.ID, []model.Message{{
			ChannelID: chOther.ID, SessionID: "s_other_ch", ID: "other_1", SenderID: "u3",
			Time: t0.Add(3 * time.Minute), Type: "text", Content: "另一渠道违约金",
			Media: emptyArr, Mentions: emptyArr,
		}})
		if err := svc.StartBackups(ctx, backupHome, nil); err != nil {
			t.Fatal(err)
		}

		agentSrc := &liveSearchFixture{
			messages: []channelclient.MessageResp{
				{ID: "vip_1", SessionID: "s_vip", SenderID: "u1", Time: t0.Add(1 * time.Minute), Type: "text", Content: "VIP合同违约金"},
				{ID: "leak_1", SessionID: "s_secret", SenderID: "u2", Time: t0.Add(2 * time.Minute), Type: "text", Content: "机密群违约金"},
			},
		}
		chAgent, _, connected := channeltest.StartPeer(
			t,
			ctx,
			svc,
			model.Channel{ChannelType: "claude-code", AccountID: "ac3-agent", Finger: "ac3-agent-f"},
			&http.Server{Handler: agentSrc},
		)
		if err := <-connected; err != nil {
			t.Fatal(err)
		}

		accounts := staticToolAccounts{
			auth.LocalAdmin: {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
		}
		var searchEntry agenttool.Entry
		found := false
		for _, e := range morningtool.MessageEntries(accounts, svc) {
			if e.Definition.ID == "message.search" {
				searchEntry = e
				found = true
				break
			}
		}
		if !found {
			t.Fatal("message.search entry not registered")
		}
		resolved := agenttool.ResolvedTool{ID: searchEntry.Definition.ID, ReadOnly: true}

		bizCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			Management:  false,
			ExecutionID: "exec-biz-1",
			Sessions:    []model.SessionRef{{ChannelID: chAgent, SessionID: "s_vip"}},
		})
		out, err := searchEntry.Execute(bizCtx, resolved, jsontext.Value(`{"keyword":"违约金"}`))
		if err != nil {
			t.Fatalf("business message.search failed: %v", err)
		}
		var parsedTr struct {
			Groups []struct {
				ChannelID  base.ChannelID `json:"channelID"`
				Mode       string         `json:"mode"`
				Transcript string         `json:"transcript"`
				Count      int            `json:"count"`
			} `json:"groups"`
			Coverage struct {
				LiveSearchedChannels   []base.ChannelID `json:"liveSearchedChannels"`
				BackupSearchedChannels []base.ChannelID `json:"backupSearchedChannels"`
				UnsearchedChannels     []struct {
					ChannelID base.ChannelID `json:"channelID"`
				} `json:"unsearchedChannels"`
			} `json:"coverage"`
		}
		if err := json.Unmarshal([]byte(out), &parsedTr); err != nil {
			t.Fatal(err)
		}
		if len(parsedTr.Groups) != 1 || parsedTr.Groups[0].ChannelID != chAgent || parsedTr.Groups[0].Count != 1 {
			t.Fatalf("business search leaked scope: %s", out)
		}
		wantURIBase := uri.FormatMessageURI(string(chAgent), "s_vip", "")
		if !strings.Contains(parsedTr.Groups[0].Transcript, "vip_1") || !strings.Contains(parsedTr.Groups[0].Transcript, wantURIBase) || strings.Contains(parsedTr.Groups[0].Transcript, "leak_1") {
			t.Fatalf("business search transcript = %s", parsedTr.Groups[0].Transcript)
		}
		if !slices.Equal(parsedTr.Coverage.LiveSearchedChannels, []base.ChannelID{chAgent}) || len(parsedTr.Coverage.BackupSearchedChannels) != 0 || len(parsedTr.Coverage.UnsearchedChannels) != 0 {
			t.Fatalf("business coverage leaked other channels: %+v", parsedTr.Coverage)
		}

		outJSON, err := searchEntry.Execute(bizCtx, resolved, jsontext.Value(`{"keyword":"违约金","format":"json"}`))
		if err != nil {
			t.Fatalf("business message.search format=json failed: %v", err)
		}
		var parsed struct {
			Groups []struct {
				ChannelID base.ChannelID `json:"channelID"`
				Mode      string         `json:"mode"`
				Items     []struct {
					ID        string `json:"id"`
					SessionID string `json:"sessionID"`
					URI       string `json:"uri"`
				} `json:"items"`
			} `json:"groups"`
		}
		if err := json.Unmarshal([]byte(outJSON), &parsed); err != nil {
			t.Fatal(err)
		}
		if len(parsed.Groups) != 1 || parsed.Groups[0].ChannelID != chAgent || len(parsed.Groups[0].Items) != 1 {
			t.Fatalf("business search json leaked scope: %s", outJSON)
		}
		gotItem := parsed.Groups[0].Items[0]
		wantURI := uri.FormatMessageURI(string(chAgent), "s_vip", "vip_1")
		if gotItem.ID != "vip_1" || gotItem.SessionID != "s_vip" || gotItem.URI != wantURI {
			t.Fatalf("business search item = %+v, want vip_1/s_vip/%s", gotItem, wantURI)
		}

		if _, err := searchEntry.Execute(bizCtx, resolved, jsontext.Value(`{"keyword":"违约金","sessionID":"s_secret"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("business search unfrozen session err = %v, want ErrPermissionDenied", err)
		}
		otherChannelArgs, _ := json.Marshal(map[string]any{"keyword": "违约金", "channelIDs": []base.ChannelID{chOther.ID}})
		if _, err := searchEntry.Execute(bizCtx, resolved, otherChannelArgs); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("business search unfrozen channel err = %v, want ErrPermissionDenied", err)
		}

		emptyBizCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			Management:  false,
			ExecutionID: "exec-biz-empty",
			Sessions:    nil,
		})
		emptyOut, err := searchEntry.Execute(emptyBizCtx, resolved, jsontext.Value(`{"keyword":"违约金"}`))
		if err != nil {
			t.Fatalf("empty sessions business search err = %v", err)
		}
		if strings.Contains(emptyOut, "vip_1") || strings.Contains(emptyOut, "other_1") {
			t.Fatalf("empty business execution leaked messages: %s", emptyOut)
		}

		mgmtCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			Management:  true,
			ExecutionID: "exec-mgmt-1",
		})
		mgmtOut, err := searchEntry.Execute(mgmtCtx, resolved, jsontext.Value(`{"keyword":"违约金"}`))
		if err != nil {
			t.Fatalf("management search failed: %v", err)
		}
		if !strings.Contains(mgmtOut, "vip_1") || !strings.Contains(mgmtOut, "leak_1") || !strings.Contains(mgmtOut, "other_1") {
			t.Fatalf("management search missing expected results: %s", mgmtOut)
		}
	})
}

func TestBuiltinMessageSearchMultiSessionPaginationLiveAndRemote(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		svc, err := channel.New(10, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 10 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		if err := svc.Start(ctx); err != nil {
			t.Fatal(err)
		}

		t0 := time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC)
		liveSrc := &liveSearchFixture{
			messages: []channelclient.MessageResp{
				{ID: "la_1", SessionID: "s_alpha", SenderID: "u1", Time: t0.Add(2 * time.Minute), Type: "text", Content: "项目进度 alpha 1"},
				{ID: "lb_1", SessionID: "s_beta", SenderID: "u2", Time: t0.Add(3 * time.Minute), Type: "text", Content: "项目进度 beta 1"},
				{ID: "la_2", SessionID: "s_alpha", SenderID: "u1", Time: t0.Add(4 * time.Minute), Type: "text", Content: "项目进度 alpha 2"},
				{ID: "lb_2", SessionID: "s_beta", SenderID: "u2", Time: t0.Add(4 * time.Minute), Type: "text", Content: "项目进度 beta 2"},
				{ID: "la_3", SessionID: "s_alpha", SenderID: "u1", Time: t0.Add(5 * time.Minute), Type: "text", Content: "项目进度 alpha 3"},
				{ID: "lb_3", SessionID: "s_beta", SenderID: "u2", Time: t0.Add(6 * time.Minute), Type: "text", Content: "项目进度 beta 3"},
				{ID: "lx_1", SessionID: "s_secret", SenderID: "u9", Time: t0.Add(7 * time.Minute), Type: "text", Content: "项目进度 secret leak"},
			},
		}
		chLive, liveSession, connected := channeltest.StartPeer(
			t,
			ctx,
			svc,
			model.Channel{ChannelType: "claude-code", AccountID: "multi-live", Finger: "multi-live-f"},
			&http.Server{Handler: liveSrc},
		)
		if err := <-connected; err != nil {
			t.Fatal(err)
		}

		remoteMorning := base.NewMorningID()
		chRemote := base.NewChannelID()
		if err := handle.Write().WithContext(ctx).Create(&model.Channel{
			ID:          chRemote,
			MorningID:   remoteMorning,
			ChannelType: "discord",
			AccountID:   "multi-remote",
			Name:        "multi-remote",
			Finger:      "multi-remote-f",
		}).Error; err != nil {
			t.Fatal(err)
		}

		remoteMsgs := []channelclient.MessageResp{
			{ID: "ra_1", SessionID: "rs_alpha", SenderID: "u1", Time: t0.Add(2 * time.Minute), Type: "text", Content: "项目进度 remote alpha 1"},
			{ID: "rb_1", SessionID: "rs_beta", SenderID: "u2", Time: t0.Add(3 * time.Minute), Type: "text", Content: "项目进度 remote beta 1"},
			{ID: "ra_2", SessionID: "rs_alpha", SenderID: "u1", Time: t0.Add(4 * time.Minute), Type: "text", Content: "项目进度 remote alpha 2"},
			{ID: "rb_2", SessionID: "rs_beta", SenderID: "u2", Time: t0.Add(4 * time.Minute), Type: "text", Content: "项目进度 remote beta 2"},
			{ID: "ra_3", SessionID: "rs_alpha", SenderID: "u1", Time: t0.Add(5 * time.Minute), Type: "text", Content: "项目进度 remote alpha 3"},
			{ID: "rb_3", SessionID: "rs_beta", SenderID: "u2", Time: t0.Add(6 * time.Minute), Type: "text", Content: "项目进度 remote beta 3"},
			{ID: "rx_1", SessionID: "rs_secret", SenderID: "u9", Time: t0.Add(7 * time.Minute), Type: "text", Content: "项目进度 remote secret leak"},
		}
		var remoteMu sync.Mutex
		remoteOffline := false
		router := &fakeToolRemoteRouter{
			handlers: map[base.ChannelID]http.HandlerFunc{
				chRemote: func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					remoteMu.Lock()
					offline := remoteOffline
					remoteMu.Unlock()
					if offline {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(`{"code":"common.unavailable","message":"offline"}`))
						return
					}
					q := r.URL.Query()
					kw := q.Get("keyword")
					sid := q.Get("sessionID")
					after := q.Get("after")
					startT, endT, _ := (channelclient.MessageQuery{Start: q.Get("start"), End: q.Get("end")}).TimeRange()
					limit, _ := strconv.Atoi(q.Get("limit"))
					if limit <= 0 {
						limit = 20
					}
					matched := make([]channelclient.MessageResp, 0)
					for _, m := range remoteMsgs {
						if !strings.Contains(m.Content, kw) {
							continue
						}
						if sid != "" && m.SessionID != sid {
							continue
						}
						if !startT.IsZero() && m.Time.Before(startT) {
							continue
						}
						if !endT.IsZero() && !m.Time.Before(endT) {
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
					if after != "" {
						for idx, item := range matched {
							if item.ID == after {
								startIdx = idx + 1
								break
							}
						}
					}
					endIdx := min(startIdx+limit, len(matched))
					pageItems := matched[startIdx:endIdx]
					nextCur := ""
					hasMore := false
					if endIdx < len(matched) && len(pageItems) > 0 {
						hasMore = true
						nextCur = pageItems[len(pageItems)-1].ID
					}
					raw, _ := json.Marshal(map[string]any{
						"code": "ok",
						"data": map[string]any{
							"groups": []map[string]any{{
								"channelID":      chRemote,
								"mode":           model.MessageSearchModeLive,
								"matchSemantics": model.MessageSearchMatchLiteralSubstring,
								"items":          pageItems,
								"pagination": map[string]any{
									"afterCursor": nextCur,
									"hasMore":     hasMore,
								},
							}},
							"coverage": map[string]any{
								"liveSearchedChannels":   []base.ChannelID{chRemote},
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

		accounts := staticToolAccounts{
			auth.LocalAdmin: {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
		}
		var searchEntry agenttool.Entry
		for _, e := range morningtool.MessageEntries(accounts, svc) {
			if e.Definition.ID == "message.search" {
				searchEntry = e
				break
			}
		}
		resolved := agenttool.ResolvedTool{ID: searchEntry.Definition.ID, ReadOnly: true}

		type searchEnvelope struct {
			Groups []struct {
				ChannelID base.ChannelID `json:"channelID"`
				Mode      string         `json:"mode"`
				Items     []struct {
					ID        string `json:"id"`
					SessionID string `json:"sessionID"`
				} `json:"items"`
				Pagination struct {
					AfterCursor string `json:"afterCursor"`
					HasMore     bool   `json:"hasMore"`
				} `json:"pagination"`
			} `json:"groups"`
		}

		collectAll := func(t *testing.T, runCtx context.Context, chID base.ChannelID, limit int, start string) ([]string, string, string) {
			t.Helper()
			var ids []string
			seen := map[string]bool{}
			var firstCursor, firstMode string
			cur := ""
			mode := ""
			for page := 1; page <= 10; page++ {
				reqMap := map[string]any{"keyword": "项目进度", "limit": limit, "format": "json"}
				if start != "" {
					reqMap["start"] = start
				}
				if cur != "" {
					reqMap["cursor"] = map[string]any{"channelID": chID, "mode": mode, "after": cur}
				}
				rawArgs, _ := json.Marshal(reqMap)
				out, execErr := searchEntry.Execute(runCtx, resolved, rawArgs)
				if execErr != nil {
					t.Fatalf("page %d failed: %v", page, execErr)
				}
				var env searchEnvelope
				if err := json.Unmarshal([]byte(out), &env); err != nil {
					t.Fatalf("page %d unmarshal: %v (%s)", page, err, out)
				}
				if len(env.Groups) != 1 || env.Groups[0].ChannelID != chID {
					t.Fatalf("page %d unexpected groups: %s", page, out)
				}
				g := env.Groups[0]
				for _, item := range g.Items {
					if seen[item.ID] {
						t.Fatalf("page %d duplicated message %s", page, item.ID)
					}
					seen[item.ID] = true
					ids = append(ids, item.ID)
				}
				if page == 1 {
					if !g.Pagination.HasMore || g.Pagination.AfterCursor == "" {
						t.Fatalf("page 1 expected hasMore=true and non-empty afterCursor, got %+v", g.Pagination)
					}
					firstCursor = g.Pagination.AfterCursor
					firstMode = g.Mode
				}
				if !g.Pagination.HasMore {
					if g.Pagination.AfterCursor != "" {
						t.Fatalf("final page expected empty afterCursor, got %q", g.Pagination.AfterCursor)
					}
					break
				}
				if g.Pagination.AfterCursor == "" {
					t.Fatalf("page %d hasMore=true but afterCursor is empty", page)
				}
				cur = g.Pagination.AfterCursor
				mode = g.Mode
			}
			return ids, firstCursor, firstMode
		}

		liveCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			Management:  false,
			ExecutionID: "exec-multi-live",
			Sessions: []model.SessionRef{
				{ChannelID: chLive, SessionID: "s_beta"},
				{ChannelID: chLive, SessionID: "s_alpha"},
			},
		})
		liveIDs, liveFirstCur, liveFirstMode := collectAll(t, liveCtx, chLive, 2, "")
		wantLive := []string{"lb_3", "la_3", "la_2", "lb_2", "lb_1", "la_1"}
		if !slices.Equal(liveIDs, wantLive) {
			t.Fatalf("live multi-session order (limit=2) = %v, want %v", liveIDs, wantLive)
		}
		liveBoundaryIDs, liveBoundaryCur, liveBoundaryMode := collectAll(t, liveCtx, chLive, 3, "")
		if !slices.Equal(liveBoundaryIDs, wantLive) {
			t.Fatalf("live multi-session order (limit=3) = %v, want %v", liveBoundaryIDs, wantLive)
		}
		windowStart := t0.Add(3 * time.Minute).Format(time.RFC3339)
		liveWindowIDs, _, _ := collectAll(t, liveCtx, chLive, 2, windowStart)
		wantLiveWindow := []string{"lb_3", "la_3", "la_2", "lb_2", "lb_1"}
		if !slices.Equal(liveWindowIDs, wantLiveWindow) {
			t.Fatalf("live multi-session windowed order (start=%s, limit=2) = %v, want %v", windowStart, liveWindowIDs, wantLiveWindow)
		}
		singleSessionCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			Management:  false,
			ExecutionID: "exec-single-live",
			Sessions:    []model.SessionRef{{ChannelID: chLive, SessionID: "s_alpha"}},
		})
		singleIDs, _, _ := collectAll(t, singleSessionCtx, chLive, 2, t0.Add(2*time.Minute).Format(time.RFC3339))
		wantSingle := []string{"la_3", "la_2", "la_1"}
		if !slices.Equal(singleIDs, wantSingle) {
			t.Fatalf("live single-session windowed order (limit=2) = %v, want %v", singleIDs, wantSingle)
		}
		liveModeConflictArgs, _ := json.Marshal(map[string]any{
			"keyword": "项目进度",
			"limit":   2,
			"source":  "backup",
			"cursor":  map[string]any{"channelID": chLive, "mode": liveFirstMode, "after": liveFirstCur},
		})
		if _, err := searchEntry.Execute(liveCtx, resolved, liveModeConflictArgs); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("live multi-session cursor source mismatch err = %v, want ErrInvalidArgument", err)
		}
		differentSessionsCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			Management:  false,
			ExecutionID: "exec-multi-live-other",
			Sessions: []model.SessionRef{
				{ChannelID: chLive, SessionID: "s_alpha"},
				{ChannelID: chLive, SessionID: "s_gamma"},
			},
		})
		mismatchScopeArgs, _ := json.Marshal(map[string]any{
			"keyword": "项目进度",
			"limit":   2,
			"cursor":  map[string]any{"channelID": chLive, "mode": liveFirstMode, "after": liveFirstCur},
		})
		if _, err := searchEntry.Execute(differentSessionsCtx, resolved, mismatchScopeArgs); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("live multi-session cursor frozen-set mismatch err = %v, want ErrInvalidArgument", err)
		}
		oversizedArgs, _ := json.Marshal(map[string]any{
			"keyword": "项目进度",
			"limit":   2,
			"cursor":  map[string]any{"channelID": chLive, "mode": liveFirstMode, "after": strings.Repeat("a", 8193)},
		})
		if _, err := searchEntry.Execute(liveCtx, resolved, oversizedArgs); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("oversized cursor err = %v, want ErrInvalidArgument", err)
		}

		_ = liveSession.Close()
		liveDead := time.Now().Add(3 * time.Second)
		for svc.IsOnline(chLive) && time.Now().Before(liveDead) {
			time.Sleep(10 * time.Millisecond)
		}
		for _, pair := range []struct{ mode, cur string }{{liveFirstMode, liveFirstCur}, {liveBoundaryMode, liveBoundaryCur}} {
			liveConflictArgs, _ := json.Marshal(map[string]any{
				"keyword": "项目进度",
				"limit":   2,
				"cursor":  map[string]any{"channelID": chLive, "mode": pair.mode, "after": pair.cur},
			})
			if _, err := searchEntry.Execute(liveCtx, resolved, liveConflictArgs); !errors.Is(err, errors.ErrConflict) {
				t.Fatalf("live multi-session cursor after offline err = %v, want ErrConflict", err)
			}
		}

		remoteCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			Management:  false,
			ExecutionID: "exec-multi-remote",
			Sessions: []model.SessionRef{
				{ChannelID: chRemote, SessionID: "rs_beta"},
				{ChannelID: chRemote, SessionID: "rs_alpha"},
			},
		})
		remoteIDs, remoteFirstCur, remoteFirstMode := collectAll(t, remoteCtx, chRemote, 2, "")
		wantRemote := []string{"rb_3", "ra_3", "ra_2", "rb_2", "rb_1", "ra_1"}
		if !slices.Equal(remoteIDs, wantRemote) {
			t.Fatalf("remote multi-session order (limit=2) = %v, want %v", remoteIDs, wantRemote)
		}
		remoteBoundaryIDs, remoteBoundaryCur, remoteBoundaryMode := collectAll(t, remoteCtx, chRemote, 3, "")
		if !slices.Equal(remoteBoundaryIDs, wantRemote) {
			t.Fatalf("remote multi-session order (limit=3) = %v, want %v", remoteBoundaryIDs, wantRemote)
		}
		remoteWindowIDs, _, _ := collectAll(t, remoteCtx, chRemote, 2, windowStart)
		wantRemoteWindow := []string{"rb_3", "ra_3", "ra_2", "rb_2", "rb_1"}
		if !slices.Equal(remoteWindowIDs, wantRemoteWindow) {
			t.Fatalf("remote multi-session windowed order (start=%s, limit=2) = %v, want %v", windowStart, remoteWindowIDs, wantRemoteWindow)
		}

		remoteMu.Lock()
		remoteOffline = true
		remoteMu.Unlock()
		for _, pair := range []struct{ mode, cur string }{{remoteFirstMode, remoteFirstCur}, {remoteBoundaryMode, remoteBoundaryCur}} {
			remoteConflictArgs, _ := json.Marshal(map[string]any{
				"keyword": "项目进度",
				"limit":   2,
				"cursor":  map[string]any{"channelID": chRemote, "mode": pair.mode, "after": pair.cur},
			})
			if _, err := searchEntry.Execute(remoteCtx, resolved, remoteConflictArgs); !errors.Is(err, errors.ErrConflict) {
				t.Fatalf("remote multi-session cursor after offline err = %v, want ErrConflict", err)
			}
		}
	})
}

func seedToolBackup(t *testing.T, home string, chID base.ChannelID, rows []model.Message) {
	t.Helper()
	dbDir := filepath.Join(home, "backup", string(chID), "db")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(dbDir, "backup.db")
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if err := db.InitBackup(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := db.SaveBackupEvent(t.Context(), h, row, false); err != nil {
			t.Fatal(err)
		}
	}
}
