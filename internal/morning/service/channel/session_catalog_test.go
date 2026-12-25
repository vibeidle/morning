package channel_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type catalogTestSource struct {
	account           string
	mu                sync.Mutex
	sessions          []channelclient.SessionResp
	messagesBySession map[string][]channelclient.MessageResp
	estimatesBySess   map[string]int64
	declareSessionGet bool
	declareEstimate   bool
	sessionPageSize   int
	listSessionDelay  time.Duration
	estimateDelay     time.Duration
	listSessionCalls  atomic.Int64
	getSessionCalls   atomic.Int64
	estimateCalls     atomic.Int64
	listMessageCalls  atomic.Int64
	messagePageSize   int
}

func (s *catalogTestSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "discord", AccountID: s.account, SelfID: "self"}, nil
}

func (s *catalogTestSource) ToolSpecs() []channelclient.ToolSpec {
	specs := []channelclient.ToolSpec{
		{Name: channelclient.ToolSessionList, InputSchema: jsontext.Value(`{"type":"object","properties":{"after":{"type":"string"},"limit":{"type":"integer"},"filter":{"type":"object","properties":{"type":{"type":"string"}},"additionalProperties":false}},"additionalProperties":false}`)},
		{Name: channelclient.ToolMessageList},
	}
	if s.declareSessionGet {
		specs = append(specs, channelclient.ToolSpec{Name: channelclient.ToolSessionGet})
	}
	if s.declareEstimate {
		specs = append(specs, channelclient.ToolSpec{Name: channelclient.ToolMessageEstimate})
	}
	return specs
}

func (s *catalogTestSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, query := channeltest.Call(r)
	s.serveCall(w, r, name, query)
}

func (s *catalogTestSource) serveCall(w http.ResponseWriter, r *http.Request, name string, query url.Values) {
	w.Header().Set("Content-Type", "application/json")
	switch name {
	case channelclient.ToolSessionList:
		s.listSessionCalls.Add(1)
		s.mu.Lock()
		delay := s.listSessionDelay
		all := slices.Clone(s.sessions)
		pageSize := s.sessionPageSize
		s.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		limit, _ := strconv.Atoi(query.Get("limit"))
		if limit <= 0 {
			limit = 500
		}
		if pageSize > 0 && pageSize < limit {
			limit = pageSize
		}
		start := 0
		if after := query.Get("after"); strings.HasPrefix(after, "p:") {
			if n, err := strconv.Atoi(strings.TrimPrefix(after, "p:")); err == nil && n >= 0 {
				start = n
			}
		}
		if start > len(all) {
			start = len(all)
		}
		end := min(start+limit, len(all))
		var pag base.Pagination
		if end < len(all) {
			pag.HasMoreAfter = true
			pag.AfterCursor = fmt.Sprintf("p:%d", end)
		}
		data, _ := json.Marshal(channelclient.SessionPage{Items: all[start:end], Pagination: pag})
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
	case channelclient.ToolSessionGet:
		s.getSessionCalls.Add(1)
		sid := query.Get("sessionID")
		s.mu.Lock()
		all := slices.Clone(s.sessions)
		s.mu.Unlock()
		for _, sess := range all {
			if sess.ID == sid {
				data, _ := json.Marshal(sess)
				fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code":"common.not_found","message":"not found"}`)
	case channelclient.ToolMessageEstimate:
		s.estimateCalls.Add(1)
		sid := query.Get("sessionID")
		s.mu.Lock()
		delay := s.estimateDelay
		cnt, has := s.estimatesBySess[sid]
		s.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if !has {
			cnt = 0
		}
		now := time.Now().UTC().Truncate(24 * time.Hour)
		startT := now.AddDate(0, 0, -30)
		endT := now.Add(24 * time.Hour)
		types := map[string]int64{}
		items := []channelclient.MessageEstimateItem{}
		if cnt > 0 {
			types["text"] = cnt
			items = append(items, channelclient.MessageEstimateItem{
				Start:     now,
				End:       endT,
				Messages:  cnt,
				TextBytes: cnt * 10,
				Types:     map[string]int64{"text": cnt},
			})
		}
		est := channelclient.MessageEstimate{
			G:     "day",
			Start: startT,
			End:   endT,
			Total: channelclient.MessageEstimateCounts{
				Messages:  cnt,
				TextBytes: cnt * 10,
				Types:     types,
			},
			Items: items,
		}
		data, _ := json.Marshal(est)
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
	case channelclient.ToolMessageList:
		s.listMessageCalls.Add(1)
		sid := query.Get("sessionID")
		senderID := query.Get("senderID")
		startStr := query.Get("start")
		endStr := query.Get("end")
		before := query.Get("before")
		limit, _ := strconv.Atoi(query.Get("limit"))
		if limit <= 0 {
			limit = 100
		}
		var startTime, endTime time.Time
		if startStr != "" {
			startTime, _ = time.Parse(time.RFC3339Nano, startStr)
		}
		if endStr != "" {
			endTime, _ = time.Parse(time.RFC3339Nano, endStr)
		}
		s.mu.Lock()
		msgs := slices.Clone(s.messagesBySession[sid])
		mpSize := s.messagePageSize
		s.mu.Unlock()
		if mpSize > 0 && mpSize < limit {
			limit = mpSize
		}
		matched := make([]channelclient.MessageResp, 0, len(msgs))
		for _, m := range msgs {
			if senderID != "" && m.SenderID != senderID {
				continue
			}
			if !startTime.IsZero() && m.Time.Before(startTime) {
				continue
			}
			if !endTime.IsZero() && !m.Time.Before(endTime) {
				continue
			}
			matched = append(matched, m)
		}
		upper := len(matched)
		if before != "" && before != "END" && strings.HasPrefix(before, "idx:") {
			if n, err := strconv.Atoi(strings.TrimPrefix(before, "idx:")); err == nil && n >= 0 && n < upper {
				upper = n
			}
		}
		start := max(0, upper-limit)
		var pag base.Pagination
		if start > 0 {
			pag.HasMoreBefore = true
			pag.BeforeCursor = fmt.Sprintf("idx:%d", start)
		}
		data, _ := json.Marshal(channelclient.MessagePage{Items: matched[start:upper], Pagination: pag})
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code":"common.not_found"}`)
	}
}

func connectCatalogSource(t *testing.T, ctx context.Context, store *db.Store, src *catalogTestSource) (*channel.Service, base.ChannelID, *entityservice.Service) {
	t.Helper()
	home := t.TempDir()
	svc := newFilterService(t, store)
	if err := svc.StartBackups(ctx, home, nil); err != nil {
		t.Fatal(err)
	}
	channeltest.Connect(t, svc, src, nil)
	rows, err := svc.ListChannels(ctx, model.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var chID base.ChannelID
	for _, r := range rows {
		if r.AccountID == src.account {
			chID = r.ID
			break
		}
	}
	if chID == "" {
		t.Fatalf("missing channel %s", src.account)
	}
	entSvc := entityservice.New(store)
	entSvc.SetChannelReader(svc)
	return svc, chID, entSvc
}

func TestOnlineSessionCatalogSingleflightFastPathAuthAndZeroWrites(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		now := time.Now().UTC()
		sessions := make([]channelclient.SessionResp, 0, 12)
		sessions = append(sessions, channelclient.SessionResp{
			ID: "user_alpha", Name: "Alpha", ContactID: "user_alpha", LastMessageTime: now.Add(-2 * time.Hour),
		})
		for i := range 11 {
			gid := fmt.Sprintf("grp_%02d@group", i)
			sessions = append(sessions, channelclient.SessionResp{
				ID: gid, Name: fmt.Sprintf("Group %02d", i), GroupID: gid, LastMessageTime: now.Add(-time.Duration(i+1) * time.Minute),
			})
		}

		src := &catalogTestSource{
			account:           "dc-catalog-sf",
			sessions:          sessions,
			estimatesBySess:   map[string]int64{"user_alpha": 7, "grp_00@group": 360},
			declareSessionGet: true,
			declareEstimate:   true,
			sessionPageSize:   4,
			listSessionDelay:  30 * time.Millisecond,
		}
		svc, chID, _ := connectCatalogSource(t, ctx, store, src)
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)
		linkCtx := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.InstanceLink, Subject: "link_1"})
		deniedCtx := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.APIKey, Subject: "k1", APIKeyID: "key_denied"})

		var beforeToolCalls int64
		if err := handle.Read().WithContext(ctx).Model(&model.ToolCall{}).Count(&beforeToolCalls).Error; err != nil {
			t.Fatal(err)
		}

		if _, _, err := svc.GetSessionReadOnly(linkCtx, chID, "user_alpha"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied for InstanceLink on GetSessionReadOnly, got %v", err)
		}
		if _, _, err := svc.GetSessionReadOnly(deniedCtx, chID, "user_alpha"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied for unauthorized key on GetSessionReadOnly, got %v", err)
		}
		if _, _, err := svc.EstimateMessagesReadOnly(linkCtx, chID, model.MessageEstimateQuery{SessionID: "user_alpha", G: "day"}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied for InstanceLink on EstimateMessagesReadOnly, got %v", err)
		}
		if _, _, err := svc.ResolveIdentitySessionsOnline(linkCtx, chID, []model.SessionTargetQuery{{Kind: model.IdentityKindContact, SourceID: "user_alpha"}}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied for InstanceLink on ResolveIdentitySessionsOnline, got %v", err)
		}

		gotSess, declared, err := svc.GetSessionReadOnly(adminCtx, chID, "user_alpha")
		if err != nil || !declared || gotSess.ID != "user_alpha" {
			t.Fatalf("direct GetSessionReadOnly failed: sess=%+v declared=%v err=%v", gotSess, declared, err)
		}
		if src.getSessionCalls.Load() != 1 || src.listSessionCalls.Load() != 0 {
			t.Fatalf("expected 1 session.get and 0 session.list calls, got get=%d list=%d", src.getSessionCalls.Load(), src.listSessionCalls.Load())
		}

		targets := []model.SessionTargetQuery{
			{Kind: model.IdentityKindContact, SourceID: "user_alpha"},
			{Kind: model.IdentityKindGroup, SourceID: "grp_00@group"},
			{Kind: model.IdentityKindGroup, SourceID: "grp_10@group"},
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				res, complete, rErr := svc.ResolveIdentitySessionsOnline(adminCtx, chID, targets)
				if rErr != nil || !complete {
					t.Errorf("concurrent ResolveIdentitySessionsOnline failed: complete=%v err=%v", complete, rErr)
					return
				}
				if len(res[model.SessionTargetKey{Kind: model.IdentityKindGroup, SourceID: "grp_10@group"}]) != 1 {
					t.Errorf("missing grp_10@group in catalog result: %+v", res)
				}
			})
		}
		wg.Wait()
		if got := src.listSessionCalls.Load(); got != 3 {
			t.Fatalf("expected singleflight to scan 12 sessions in 3 pages once across 8 callers, got %d session.list calls", got)
		}

		_, _, err = svc.ResolveIdentitySessionsOnline(adminCtx, chID, targets)
		if err != nil {
			t.Fatal(err)
		}
		if got := src.listSessionCalls.Load(); got != 3 {
			t.Fatalf("expected warm catalog hit with 0 extra session.list calls, got %d", got)
		}

		var afterToolCalls int64
		if err := handle.Read().WithContext(ctx).Model(&model.ToolCall{}).Count(&afterToolCalls).Error; err != nil {
			t.Fatal(err)
		}
		if afterToolCalls != beforeToolCalls {
			t.Fatalf("read-only catalog/session.get/estimate wrote tool_calls: before=%d after=%d", beforeToolCalls, afterToolCalls)
		}
	})
}

func TestOnlineMessagesOffByOneSinglePageAndWatermarkPruning(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)

		activeMsgs := make([]channelclient.MessageResp, 0, 40)
		for i := range 40 {
			activeMsgs = append(activeMsgs, channelclient.MessageResp{
				ID:        fmt.Sprintf("act-%03d", i),
				SessionID: "grp_00@group",
				SenderID:  "user_alpha",
				Time:      now.Add(-time.Duration(40-i) * time.Minute),
				Type:      "text",
				Content:   fmt.Sprintf("active %d", i),
			})
		}

		sessions := []channelclient.SessionResp{
			{ID: "user_alpha", Name: "Alpha DM", ContactID: "user_alpha", LastMessageTime: now.AddDate(-2, 0, 0)},
			{ID: "grp_00@group", Name: "Active Group", GroupID: "grp_00@group", LastMessageTime: now.Add(-time.Minute)},
		}
		msgsBySess := map[string][]channelclient.MessageResp{
			"user_alpha": {
				{ID: "dm-old", SessionID: "user_alpha", SenderID: "user_alpha", Time: now.AddDate(-2, 0, 0), Type: "text", Content: "old dm"},
			},
			"grp_00@group": activeMsgs,
		}
		for i := 1; i <= 14; i++ {
			gid := fmt.Sprintf("grp_%02d@group", i)
			oldT := now.AddDate(-1, 0, -i)
			sessions = append(sessions, channelclient.SessionResp{
				ID: gid, Name: fmt.Sprintf("Old Group %02d", i), GroupID: gid, LastMessageTime: oldT,
			})
			msgsBySess[gid] = []channelclient.MessageResp{
				{ID: fmt.Sprintf("old-%02d", i), SessionID: gid, SenderID: "user_alpha", Time: oldT, Type: "text", Content: "old group msg"},
			}
		}

		src := &catalogTestSource{
			account:           "dc-prune",
			sessions:          sessions,
			messagesBySession: msgsBySess,
			declareSessionGet: true,
			declareEstimate:   true,
		}
		_, chID, entSvc := connectCatalogSource(t, ctx, store, src)
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "user_alpha", Name: "Alpha", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i <= 14; i++ {
			gid := fmt.Sprintf("grp_%02d@group", i)
			if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: gid, Name: gid}, []model.GroupMember{
				{ChannelID: chID, GroupID: gid, ContactID: "user_alpha"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)
		alphaURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "user_alpha")
		grp0URI := uri.FormatIdentityURI(string(chID), model.IdentityKindGroup, "grp_00@group")

		grpRes, err := entSvc.ListIdentityMessages(adminCtx, admin, grp0URI, "all", "all", "", 30)
		if err != nil {
			t.Fatalf("group ListIdentityMessages: %v", err)
		}
		if len(grpRes.Items) != 30 || !grpRes.HasMoreAfter {
			t.Fatalf("group page got len=%d hasMore=%v, want 30/true", len(grpRes.Items), grpRes.HasMoreAfter)
		}
		if calls := src.listMessageCalls.Load(); calls != 1 {
			t.Fatalf("off-by-one regression: expected exactly 1 message.list call for 30 distinct-timestamp messages, got %d", calls)
		}

		src.listMessageCalls.Store(0)
		allRes, err := entSvc.ListIdentityMessages(adminCtx, admin, alphaURI, "all", "all", "", 30)
		if err != nil {
			t.Fatalf("contact ListIdentityMessages: %v", err)
		}
		if len(allRes.Items) != 30 || !allRes.HasMoreAfter {
			t.Fatalf("contact page got len=%d hasMore=%v, want 30/true", len(allRes.Items), allRes.HasMoreAfter)
		}
		if len(allRes.Coverage.IncompleteChannels) != 0 {
			t.Fatalf("expected watermark pruning to avoid false incompleteChannels across 15 groups, got %+v", allRes.Coverage)
		}
		if calls := src.listMessageCalls.Load(); calls > 4 {
			t.Fatalf("expected watermark pruning after first batch (<=4 message.list calls), got %d", calls)
		}
	})
}

func TestOnlineStats30dEstimatePruningCacheAndPendingBudget(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)

		grpMsgs := make([]channelclient.MessageResp, 0, 35)
		for i := range 30 {
			grpMsgs = append(grpMsgs, channelclient.MessageResp{
				ID:        fmt.Sprintf("w-%02d", i),
				SessionID: "grp_active@group",
				SenderID:  "user_alpha",
				Time:      now.Add(-time.Duration(i+1) * time.Hour),
				Type:      "text",
				Content:   "hi",
			})
		}
		for i := range 5 {
			grpMsgs = append(grpMsgs, channelclient.MessageResp{
				ID:        fmt.Sprintf("other-%02d", i),
				SessionID: "grp_active@group",
				SenderID:  "bob",
				Time:      now.Add(-time.Duration(i+1) * time.Hour),
				Type:      "text",
				Content:   "other",
			})
		}

		src := &catalogTestSource{
			account: "dc-stats-30d",
			sessions: []channelclient.SessionResp{
				{ID: "user_alpha", Name: "Alpha", ContactID: "user_alpha", LastMessageTime: now.AddDate(-1, 0, 0)},
				{ID: "grp_active@group", Name: "Active", GroupID: "grp_active@group", LastMessageTime: now.Add(-time.Hour)},
				{ID: "grp_idle@group", Name: "Idle", GroupID: "grp_idle@group", LastMessageTime: now.AddDate(0, -3, 0)},
			},
			messagesBySession: map[string][]channelclient.MessageResp{
				"grp_active@group": grpMsgs,
			},
			estimatesBySess: map[string]int64{
				"grp_active@group": 360,
			},
			declareSessionGet: true,
			declareEstimate:   true,
		}
		svc, chID, entSvc := connectCatalogSource(t, ctx, store, src)
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "user_alpha", Name: "Alpha", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		for _, gid := range []string{"grp_active@group", "grp_idle@group"} {
			if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: gid, Name: gid}, []model.GroupMember{
				{ChannelID: chID, GroupID: gid, ContactID: "user_alpha"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)
		alphaURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "user_alpha")
		activeGrpURI := uri.FormatIdentityURI(string(chID), model.IdentityKindGroup, "grp_active@group")
		idleGrpURI := uri.FormatIdentityURI(string(chID), model.IdentityKindGroup, "grp_idle@group")

		var beforeToolCalls int64
		if err := handle.Read().WithContext(ctx).Model(&model.ToolCall{}).Count(&beforeToolCalls).Error; err != nil {
			t.Fatal(err)
		}

		activeDetail, err := entSvc.GetRichDetail(adminCtx, admin, activeGrpURI, "all")
		if err != nil {
			t.Fatalf("active group detail: %v", err)
		}
		if activeDetail.Stats.MessageCount30d == nil || *activeDetail.Stats.MessageCount30d != 360 || activeDetail.Stats.MessageCount30dApprox || activeDetail.Stats.MessageCount30dPending {
			t.Fatalf("active group 30d stats = %+v, want exact 360", activeDetail.Stats)
		}

		idleDetail, err := entSvc.GetRichDetail(adminCtx, admin, idleGrpURI, "all")
		if err != nil {
			t.Fatalf("idle group detail: %v", err)
		}
		if idleDetail.Stats.MessageCount30d == nil || *idleDetail.Stats.MessageCount30d != 0 {
			t.Fatalf("idle group 30d stats = %+v, want 0 via LastMessageTime pruning", idleDetail.Stats)
		}
		if src.estimateCalls.Load() != 1 {
			t.Fatalf("expected 1 estimate call total (idle group pruned), got %d", src.estimateCalls.Load())
		}

		contactDetail, err := entSvc.GetRichDetail(adminCtx, admin, alphaURI, "all")
		if err != nil {
			t.Fatalf("contact detail: %v", err)
		}
		if contactDetail.Stats.MessageCount30d == nil || *contactDetail.Stats.MessageCount30d != 30 {
			t.Fatalf("contact 30d stats = %+v, want exact 30", contactDetail.Stats)
		}
		callsAfterFirst := src.listMessageCalls.Load()
		if callsAfterFirst != 1 {
			t.Fatalf("expected only 1 message.list call (DM and idle group pruned), got %d", callsAfterFirst)
		}

		cachedDetail, err := entSvc.GetRichDetail(adminCtx, admin, alphaURI, "all")
		if err != nil {
			t.Fatal(err)
		}
		if cachedDetail.Stats.MessageCount30d == nil || *cachedDetail.Stats.MessageCount30d != 30 {
			t.Fatalf("cached contact detail stats = %+v, want 30", cachedDetail.Stats)
		}
		if src.listMessageCalls.Load() != callsAfterFirst {
			t.Fatalf("expected stats cache hit with 0 extra message.list calls, got %d", src.listMessageCalls.Load())
		}

		svc.InvalidateIdentityStatsForTest(chID, "", "grp_active@group", "", "user_alpha")
		src.mu.Lock()
		src.estimateDelay = 550 * time.Millisecond
		src.mu.Unlock()
		slowDetail, err := entSvc.GetRichDetail(adminCtx, admin, activeGrpURI, "all")
		if err != nil {
			t.Fatalf("slow group detail: %v", err)
		}
		if slowDetail.Stats.MessageCount30d != nil || !slowDetail.Stats.MessageCount30dPending {
			t.Fatalf("expected pending=true when online estimate exceeds 400ms budget, got %+v", slowDetail.Stats)
		}

		asyncStats, err := entSvc.GetIdentityStats(adminCtx, admin, activeGrpURI, "all")
		if err != nil {
			t.Fatalf("GetIdentityStats: %v", err)
		}
		if asyncStats.MessageCount30d == nil || *asyncStats.MessageCount30d != 360 {
			t.Fatalf("GetIdentityStats = %+v, want 360", asyncStats)
		}

		var afterToolCalls int64
		if err := handle.Read().WithContext(ctx).Model(&model.ToolCall{}).Count(&afterToolCalls).Error; err != nil {
			t.Fatal(err)
		}
		if afterToolCalls != beforeToolCalls {
			t.Fatalf("30d online stats wrote tool_calls: before=%d after=%d", beforeToolCalls, afterToolCalls)
		}
	})
}
