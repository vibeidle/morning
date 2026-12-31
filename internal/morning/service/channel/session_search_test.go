package channel_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type searchSessionsSource struct {
	sessions        []channelclient.SessionResp
	filteredByGroup map[string][]channelclient.SessionResp
	hasMore         bool
	declareFilter   bool
	listCalls       atomic.Int64
	lastListLimit   atomic.Int64
	failListCalls   atomic.Bool
}

func (*searchSessionsSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "search-sessions", SelfID: "self"}, nil
}

func (s *searchSessionsSource) ToolSpecs() []channelclient.ToolSpec {
	spec := channelclient.ToolSpec{Name: channelclient.ToolSessionList}
	if s.declareFilter {
		spec.InputSchema = jsontext.Value(`{"type":"object","properties":{"filter":{"type":"object","properties":{"groupID":{"type":"string"},"contactID":{"type":"string"}}}}}`)
	}
	return []channelclient.ToolSpec{
		spec,
		{Name: channelclient.ToolSessionGet},
	}
}

func (s *searchSessionsSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	if name != channelclient.ToolSessionList {
		http.NotFound(w, r)
		return
	}
	s.listCalls.Add(1)
	limit, _ := strconv.Atoi(args.Get("limit"))
	s.lastListLimit.Store(int64(limit))
	if s.failListCalls.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	items := s.sessions
	if rawFilter := args.Get("filter"); rawFilter != "" {
		var parsed struct {
			GroupID   string `json:"groupID"`
			ContactID string `json:"contactID"`
		}
		if json.Unmarshal([]byte(rawFilter), &parsed) == nil && parsed.GroupID != "" {
			items = s.filteredByGroup[parsed.GroupID]
		} else {
			items = nil
		}
	}
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	if s.hasMore && args.Get("filter") == "" && limit > 0 && len(items) == limit {
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, struct {
			Code string                    `json:"code"`
			Data channelclient.SessionPage `json:"data"`
		}{
			Code: "ok",
			Data: channelclient.SessionPage{
				Items:      items,
				Pagination: base.Pagination{HasMoreAfter: true, AfterCursor: "next-cursor"},
			},
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, struct {
		Code string                    `json:"code"`
		Data channelclient.SessionPage `json:"data"`
	}{
		Code: "ok",
		Data: channelclient.SessionPage{
			Items:      items,
			Pagination: base.Pagination{},
		},
	})
}

func TestSearchSessionsMergesBackupDirectoryAndOnlineBounded(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()

		src := &searchSessionsSource{
			declareFilter: true,
			sessions: []channelclient.SessionResp{
				{
					ID:              "sess_online_only",
					Name:            "恒越在线新群",
					GroupID:         "grp_online_only",
					LastMessageTime: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC),
					Content:         "最新在线消息",
				},
				{
					ID:              "sess_dup",
					Name:            "恒越核心交付群",
					GroupID:         "grp_dup",
					LastMessageTime: time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC),
					Content:         "在线最新预览",
				},
			},
			filteredByGroup: map[string][]channelclient.SessionResp{
				"grp_dir_resolved": {
					{
						ID:              "sess_real_from_filter",
						Name:            "恒越华东售后群",
						GroupID:         "grp_dir_resolved",
						LastMessageTime: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC),
						Content:         "售后工单跟进",
					},
				},
			},
			hasMore: true,
		}

		svc, err := channel.New(8, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		channeltest.Connect(t, svc, src, nil)
		channels, err := svc.ListChannels(ctx, model.Page{Limit: 10})
		if err != nil || len(channels) != 1 {
			t.Fatalf("ListChannels: %v, len=%d", err, len(channels))
		}
		chID := channels[0].ID

		backupDir := filepath.Join(home, "backup", string(chID), "db")
		if err := os.MkdirAll(backupDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = filepath.Join(backupDir, "backup.db")
		bh, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		if err := db.InitBackup(ctx, bh); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupSession(ctx, bh, model.Session{
			ID:              "sess_dup",
			ChannelID:       chID,
			GroupID:         "grp_dup",
			Name:            "恒越核心交付群",
			LastMessageTime: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC),
			Content:         "备份中的旧预览",
		}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupSession(ctx, bh, model.Session{
			ID:              "sess_bak_contact",
			ChannelID:       chID,
			ContactID:       "ct_chen",
			Name:            "陈雨薇",
			LastMessageTime: time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC),
			Content:         "合同审批已通过",
		}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := bh.Close(); err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{
			ChannelID:   chID,
			ID:          "ct_chen",
			Name:        "陈雨薇",
			DisplayName: "陈雨薇",
			Remark:      "恒越精密采购负责人",
			IsContact:   true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{
			ChannelID:   chID,
			ID:          "grp_dir_resolved",
			Name:        "恒越华东售后群",
			DisplayName: "恒越华东售后群",
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{
			ChannelID:   chID,
			ID:          "grp_unmapped_only",
			Name:        "恒越未映射纯目录群",
			DisplayName: "恒越未映射纯目录群",
		}, nil); err != nil {
			t.Fatal(err)
		}

		res, err := svc.SearchSessions(ctx, chID, "恒越", 50)
		if err != nil {
			t.Fatalf("SearchSessions error: %v", err)
		}

		gotByID := map[string]model.SessionSearchItem{}
		for _, item := range res.Items {
			if _, dup := gotByID[item.ID]; dup {
				t.Fatalf("duplicate session id returned: %s", item.ID)
			}
			gotByID[item.ID] = item
		}
		if item, ok := gotByID["sess_dup"]; !ok {
			t.Fatalf("expected deduplicated sess_dup in results, got %+v", res.Items)
		} else if item.Source != model.SessionSearchSourceOnline {
			t.Fatalf("expected online source priority for sess_dup, got %q", item.Source)
		}
		if item, ok := gotByID["sess_bak_contact"]; !ok {
			t.Fatalf("expected directory contact remark match to resolve to backup session sess_bak_contact, got %+v", res.Items)
		} else if item.Remark != "恒越精密采购负责人" || item.Kind != model.IdentityKindContact {
			t.Fatalf("expected remark and contact kind preserved, got %+v", item)
		}
		if _, ok := gotByID["ct_chen"]; ok {
			t.Fatalf("should not emit phantom raw contact ID ct_chen when mapped to sess_bak_contact")
		}
		if item, ok := gotByID["sess_real_from_filter"]; !ok || item.Source != model.SessionSearchSourceOnline || item.Kind != model.IdentityKindGroup {
			t.Fatalf("expected directory group to resolve via session.list groupID filter to real session sess_real_from_filter, got %+v", res.Items)
		}
		if _, ok := gotByID["grp_dir_resolved"]; ok {
			t.Fatalf("must not emit raw group sourceID grp_dir_resolved as sessionID")
		}
		if _, ok := gotByID["grp_unmapped_only"]; ok {
			t.Fatalf("M1 violation: must NEVER fabricate sessionID from unmapped directory SourceID grp_unmapped_only")
		}
		if item, ok := gotByID["sess_online_only"]; !ok || item.Source != model.SessionSearchSourceOnline {
			t.Fatalf("expected online fallback hit sess_online_only, got %+v", gotByID["sess_online_only"])
		}

		pyRes, err := svc.SearchSessions(ctx, chID, "hyhd", 20)
		if err != nil {
			t.Fatalf("pinyin SearchSessions error: %v", err)
		}
		foundPinyin := false
		for _, item := range pyRes.Items {
			if item.ID == "sess_real_from_filter" {
				foundPinyin = true
			}
		}
		if !foundPinyin {
			t.Fatalf("expected pinyin initials hyhd to resolve to real session sess_real_from_filter, got %+v", pyRes.Items)
		}

		src.failListCalls.Store(true)
		offlineRes, err := svc.SearchSessions(ctx, chID, "合同审批", 20)
		if err != nil {
			t.Fatalf("offline SearchSessions should gracefully serve backup/directory, got err: %v", err)
		}
		if len(offlineRes.Items) != 1 || offlineRes.Items[0].ID != "sess_bak_contact" {
			t.Fatalf("expected backup content hit sess_bak_contact, got %+v", offlineRes.Items)
		}
		offlineUnmappedRes, err := svc.SearchSessions(ctx, chID, "恒越未映射纯目录群", 20)
		if err != nil {
			t.Fatalf("offline unmapped directory search error: %v", err)
		}
		if len(offlineUnmappedRes.Items) != 0 {
			t.Fatalf("offline unmapped directory entry must not return fabricated sourceID, got %+v", offlineUnmappedRes.Items)
		}

		if _, err := svc.SearchSessions(ctx, chID, "test", 101); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for limit=101, got %v", err)
		}
	})
}
