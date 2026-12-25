package channel_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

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
)

type pagedSessionSource struct {
	account  string
	declare  string
	mu       sync.Mutex
	sessions []channelclient.SessionResp
	failCode int
	filters  []string
}

func (s *pagedSessionSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account, SelfID: "self"}, nil
}

func (s *pagedSessionSource) ToolSpecs() []channelclient.ToolSpec {
	spec := channelclient.ToolSpec{Name: channelclient.ToolSessionList}
	if s.declare != "" {
		spec.InputSchema = jsontext.Value(s.declare)
	}
	return []channelclient.ToolSpec{spec}
}

func (s *pagedSessionSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, query := channeltest.Call(r)
	if name != channelclient.ToolSessionList {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code":"common.not_found"}`)
		return
	}
	s.mu.Lock()
	fail := s.failCode
	filterRaw := query.Get("filter")
	s.filters = append(s.filters, filterRaw)
	all := make([]channelclient.SessionResp, len(s.sessions))
	copy(all, s.sessions)
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if fail != 0 {
		w.WriteHeader(fail)
		code := "common.internal"
		if fail == http.StatusServiceUnavailable {
			code = "common.unavailable"
		}
		fmt.Fprintf(w, `{"code":%q,"message":"upstream failure"}`, code)
		return
	}

	var fObj struct {
		ContactID string `json:"contactID"`
		GroupID   string `json:"groupID"`
	}
	if filterRaw != "" {
		_ = json.Unmarshal([]byte(filterRaw), &fObj)
	}
	filtered := make([]channelclient.SessionResp, 0, len(all))
	for _, sess := range all {
		if fObj.GroupID != "" && sess.GroupID != fObj.GroupID {
			continue
		}
		if fObj.ContactID != "" && sess.ContactID != fObj.ContactID {
			continue
		}
		filtered = append(filtered, sess)
	}

	offset := 0
	if after := query.Get("after"); after != "" {
		offset, _ = strconv.Atoi(after)
	}
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	if offset > len(filtered) {
		offset = len(filtered)
	}
	end := min(offset+limit, len(filtered))
	page := channelclient.SessionPage{Items: filtered[offset:end]}
	if end < len(filtered) {
		page.Pagination = base.Pagination{HasMoreAfter: true, AfterCursor: strconv.Itoa(end)}
	}
	data, _ := json.Marshal(page)
	fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
}

const declaredContactGroupFilter = `{"type":"object","properties":{"filter":{"type":"object","properties":{"contactID":{"type":"string"},"groupID":{"type":"string"}},"additionalProperties":false}}}`

func TestWaveBOnlineReadOnlySessionsZeroWritesAndPagination(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()
		svc := newFilterService(t, store)
		if err := svc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}

		now := time.Now().UTC().Truncate(time.Second)
		sessions := make([]channelclient.SessionResp, 0, 102)
		for i := range 101 {
			sessions = append(sessions, channelclient.SessionResp{
				ID:              fmt.Sprintf("dm-%03d", i),
				ContactID:       fmt.Sprintf("c%d", i),
				Name:            fmt.Sprintf("User %d", i),
				LastMessageTime: now.Add(-time.Duration(i) * time.Minute),
			})
		}
		sessions = append(sessions, channelclient.SessionResp{
			ID:              "grp-100",
			GroupID:         "g100",
			ContactID:       "c100",
			Name:            "Group 100",
			LastMessageTime: now.Add(time.Minute),
		})

		srcDecl := &pagedSessionSource{account: "acc-decl", declare: declaredContactGroupFilter, sessions: sessions}
		channeltest.Connect(t, svc, srcDecl, nil)

		srcPlain := &pagedSessionSource{account: "acc-plain", declare: "", sessions: sessions}
		channeltest.Connect(t, svc, srcPlain, nil)

		rows, err := svc.ListChannels(ctx, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var chDeclID, chPlainID base.ChannelID
		for _, r := range rows {
			switch r.AccountID {
			case "acc-decl":
				chDeclID = r.ID
			case "acc-plain":
				chPlainID = r.ID
			}
		}
		if chDeclID == "" || chPlainID == "" {
			t.Fatalf("missing connected channels: %+v", rows)
		}

		countRows := func(table string) int64 {
			var n int64
			if err := handle.Read().WithContext(ctx).Table(table).Count(&n).Error; err != nil {
				t.Fatal(err)
			}
			return n
		}
		beforeCalls := countRows("tool_calls")
		beforeIdents := countRows("identities")

		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true})
		deniedCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: "denied", Kind: auth.APIKey, APIKeyID: "key_denied"})
		if _, _, err := svc.ListIdentitySessionsOnline(deniedCtx, chDeclID, model.IdentityKindContact, "c100", 20); err == nil {
			t.Fatal("expected permission denied for unauthorized non-admin")
		}

		gotDecl, completeDecl, err := svc.ListIdentitySessionsOnline(adminCtx, chDeclID, model.IdentityKindContact, "c100", 20)
		if err != nil || !completeDecl {
			t.Fatalf("declared filter query failed: err=%v complete=%v", err, completeDecl)
		}
		if len(gotDecl) != 1 || gotDecl[0].ID != "dm-100" {
			t.Fatalf("expected only dm-100 (group-first excluding grp-100), got %+v", gotDecl)
		}
		srcDecl.mu.Lock()
		sentFilter := ""
		if len(srcDecl.filters) > 0 {
			sentFilter = srcDecl.filters[len(srcDecl.filters)-1]
		}
		srcDecl.mu.Unlock()
		if sentFilter != `{"contactID":"c100"}` {
			t.Fatalf("expected targeted contactID filter, got %q", sentFilter)
		}

		gotGroup, completeGroup, err := svc.ListIdentitySessionsOnline(adminCtx, chDeclID, model.IdentityKindGroup, "g100", 20)
		if err != nil || !completeGroup || len(gotGroup) != 1 || gotGroup[0].ID != "grp-100" {
			t.Fatalf("expected grp-100 for group query, got %+v complete=%v err=%v", gotGroup, completeGroup, err)
		}

		gotPlain, completePlain, err := svc.ListIdentitySessionsOnline(adminCtx, chPlainID, model.IdentityKindContact, "c100", 20)
		if err != nil || !completePlain || len(gotPlain) != 1 || gotPlain[0].ID != "dm-100" {
			t.Fatalf("expected page-2 dm-100 without filter declaration, got %+v complete=%v err=%v", gotPlain, completePlain, err)
		}

		if afterCalls := countRows("tool_calls"); afterCalls != beforeCalls {
			t.Fatalf("M2 violation: online read-only sessions wrote tool_calls (%d -> %d)", beforeCalls, afterCalls)
		}
		if afterIdents := countRows("identities"); afterIdents != beforeIdents {
			t.Fatalf("M2 violation: online read-only sessions wrote identities (%d -> %d)", beforeIdents, afterIdents)
		}

		srcDecl.mu.Lock()
		srcDecl.failCode = http.StatusServiceUnavailable
		srcDecl.mu.Unlock()
		_, completeErr, err := svc.ListIdentitySessionsOnline(adminCtx, chDeclID, model.IdentityKindContact, "c100", 20)
		if err == nil || completeErr {
			t.Fatalf("expected error and complete=false on upstream failure, got complete=%v err=%v", completeErr, err)
		}
	})
}

func TestWaveBReadBackupAndEnableMigrationRace(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()
		svc, err := channel.New(2, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		if err := svc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}

		ch, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "race-acc", DisplayName: "Race"})
		if err != nil {
			t.Fatal(err)
		}
		dbPath := filepath.Join(home, "backup", string(ch.ID), "db", "backup.db")
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = dbPath
		bh, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		if err := db.InitBackup(ctx, bh); err != nil {
			t.Fatal(err)
		}
		for _, idx := range []string{
			"idx_backup_messages_sender_order",
			"idx_backup_messages_session_order",
			"idx_backup_sessions_contact",
			"idx_backup_sessions_group",
		} {
			if err := bh.Write().WithContext(ctx).Exec("DROP INDEX IF EXISTS " + idx).Error; err != nil {
				t.Fatal(err)
			}
		}
		_ = bh.Close()

		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 8 {
			wg.Go(func() {
				<-start
				for range 20 {
					_, _ = svc.ReadBackup(ctx, ch.ID, func(_ *database.Handle, st db.BackupIndexState) error {
						allTrue := st.SenderOrder && st.SessionOrder && st.SessionsContact && st.SessionsGroup
						allFalse := !st.SenderOrder && !st.SessionOrder && !st.SessionsContact && !st.SessionsGroup
						if !allTrue && !allFalse {
							t.Errorf("inconsistent indexState snapshot: %+v", st)
						}
						return nil
					})
				}
			})
		}
		wg.Go(func() {
			<-start
			_, _ = svc.UpdateMessageBackup(ctx, ch.ID, true)
		})
		close(start)
		wg.Wait()
	})
}

func TestWaveBPartialBackupOnlineSessionOverlapAndFallback(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()
		svc := newFilterService(t, store)
		if err := svc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}

		now := time.Now().UTC().Truncate(time.Second)
		src := &pagedSessionSource{
			account: "acc-overlap",
			declare: declaredContactGroupFilter,
			sessions: []channelclient.SessionResp{
				{
					ID:              "second",
					ContactID:       "a",
					Name:            "second",
					Content:         "second preview",
					LastMessageTime: now.Add(-1 * time.Hour),
				},
				{
					ID:              "s",
					ContactID:       "a",
					Name:            "live",
					Content:         "live preview",
					LastMessageTime: now,
				},
			},
		}
		channeltest.Connect(t, svc, src, nil)

		rows, err := svc.ListChannels(ctx, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var chID base.ChannelID
		for _, r := range rows {
			if r.AccountID == "acc-overlap" {
				chID = r.ID
				break
			}
		}
		if chID == "" {
			t.Fatalf("missing connected channel acc-overlap in %+v", rows)
		}

		dbPath := filepath.Join(home, "backup", string(chID), "db", "backup.db")
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = dbPath
		bh, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		if err := db.InitBackup(ctx, bh); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupSession(ctx, bh, model.Session{
			ID:              "s",
			ChannelID:       chID,
			ContactID:       "a",
			Name:            "old",
			Content:         "old preview",
			LastMessageTime: now.Add(-24 * time.Hour),
		}, now.Add(-24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := bh.Close(); err != nil {
			t.Fatal(err)
		}

		entSvc := entityservice.New(store)
		entSvc.SetChannelReader(svc)
		admin := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
		contactURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "a")

		verifyLiveMerge := func(label string) {
			t.Helper()
			res1, err := entSvc.ListIdentitySessions(ctx, admin, contactURI, model.IdentityAnnotateScopeAccount, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(res1.Items) != 1 || res1.Items[0].SessionID != "s" || res1.Items[0].Name != "live" || res1.Items[0].Content != "live preview" || res1.Items[0].FromBackup || res1.Items[0].LastMessageTime == nil || !res1.Items[0].LastMessageTime.Equal(now) {
				t.Fatalf("M3 violation (%s limit=1): expected live s at %v with FromBackup=false, got %+v", label, now, res1.Items)
			}
			if len(res1.Coverage.UnavailableChannels) != 0 {
				t.Fatalf("expected no unavailable channels on healthy online read (%s), got %+v", label, res1.Coverage)
			}

			res2, err := entSvc.ListIdentitySessions(ctx, admin, contactURI, model.IdentityAnnotateScopeAccount, 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(res2.Items) != 2 {
				t.Fatalf("M3 violation (%s limit=2): expected 2 sessions, got %+v", label, res2.Items)
			}
			if res2.Items[0].SessionID != "s" || res2.Items[0].Name != "live" || res2.Items[0].Content != "live preview" || res2.Items[0].FromBackup || res2.Items[0].LastMessageTime == nil || !res2.Items[0].LastMessageTime.Equal(now) {
				t.Fatalf("M3 violation (%s limit=2 first): expected live s at %v with FromBackup=false, got %+v", label, now, res2.Items[0])
			}
			if res2.Items[1].SessionID != "second" || res2.Items[1].FromBackup || res2.Items[1].LastMessageTime == nil || !res2.Items[1].LastMessageTime.Equal(now.Add(-1*time.Hour)) {
				t.Fatalf("M3 violation (%s limit=2 second): expected second at T-1h, got %+v", label, res2.Items[1])
			}
		}

		verifyLiveMerge("unsorted-page")

		src.mu.Lock()
		src.sessions = []channelclient.SessionResp{
			{
				ID:              "s",
				ContactID:       "a",
				Name:            "live",
				Content:         "live preview",
				LastMessageTime: now,
			},
			{
				ID:              "second",
				ContactID:       "a",
				Name:            "second",
				Content:         "second preview",
				LastMessageTime: now.Add(-1 * time.Hour),
			},
		}
		src.mu.Unlock()
		verifyLiveMerge("newest-first-page")

		src.mu.Lock()
		src.failCode = http.StatusServiceUnavailable
		src.mu.Unlock()

		res503, err := entSvc.ListIdentitySessions(ctx, admin, contactURI, model.IdentityAnnotateScopeAccount, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(res503.Items) != 1 || res503.Items[0].SessionID != "s" || res503.Items[0].Name != "old" || !res503.Items[0].FromBackup {
			t.Fatalf("M3 503 fallback violation: expected backup s (old, FromBackup=true), got %+v", res503.Items)
		}
		if len(res503.Coverage.UnavailableChannels) != 1 || res503.Coverage.UnavailableChannels[0] != chID {
			t.Fatalf("M3 503 disclosure violation: expected unavailableChannels=[%s], got %+v", chID, res503.Coverage)
		}
	})
}
