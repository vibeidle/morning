package channel_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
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

type liveMessageSource struct {
	account           string
	mu                sync.Mutex
	sessions          []channelclient.SessionResp
	messagesBySession map[string][]channelclient.MessageResp
	ignoreSenderID    map[string]bool
	failMessageList   map[string]bool
	omitMessageList   bool
	sessionPageSize   int
	messagePageSize   int
	listMessageCalls  int
}

func (s *liveMessageSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "discord", AccountID: s.account, SelfID: "self"}, nil
}

func (s *liveMessageSource) ToolSpecs() []channelclient.ToolSpec {
	specs := []channelclient.ToolSpec{
		{Name: channelclient.ToolSessionList, InputSchema: jsontext.Value(declaredContactGroupFilter)},
	}
	if !s.omitMessageList {
		specs = append(specs, channelclient.ToolSpec{Name: channelclient.ToolMessageList})
	}
	return specs
}

func (s *liveMessageSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, query := channeltest.Call(r)
	w.Header().Set("Content-Type", "application/json")
	switch name {
	case channelclient.ToolSessionList:
		s.mu.Lock()
		all := slices.Clone(s.sessions)
		sessPageSize := s.sessionPageSize
		s.mu.Unlock()
		var fObj struct {
			ContactID string `json:"contactID"`
			GroupID   string `json:"groupID"`
		}
		if raw := query.Get("filter"); raw != "" {
			_ = json.Unmarshal([]byte(raw), &fObj)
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
		limit, _ := strconv.Atoi(query.Get("limit"))
		if limit <= 0 {
			limit = 100
		}
		if sessPageSize > 0 && sessPageSize < limit {
			limit = sessPageSize
		}
		start := 0
		if after := query.Get("after"); strings.HasPrefix(after, "sidx:") {
			if n, err := strconv.Atoi(strings.TrimPrefix(after, "sidx:")); err == nil && n >= 0 {
				start = n
			}
		}
		if start > len(filtered) {
			start = len(filtered)
		}
		end := min(start+limit, len(filtered))
		var pag base.Pagination
		if end < len(filtered) {
			pag.HasMoreAfter = true
			pag.AfterCursor = fmt.Sprintf("sidx:%d", end)
		}
		data, _ := json.Marshal(channelclient.SessionPage{Items: filtered[start:end], Pagination: pag})
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
	case channelclient.ToolMessageList:
		sid := query.Get("sessionID")
		senderID := query.Get("senderID")
		endStr := query.Get("end")
		before := query.Get("before")
		limit, _ := strconv.Atoi(query.Get("limit"))
		if limit <= 0 {
			limit = 100
		}
		var endTime time.Time
		if endStr != "" {
			endTime, _ = time.Parse(time.RFC3339Nano, endStr)
		}
		s.mu.Lock()
		s.listMessageCalls++
		msgs := slices.Clone(s.messagesBySession[sid])
		ignoreSender := s.ignoreSenderID[sid]
		fail := s.failMessageList[sid] || s.failMessageList["*"]
		msgPageSize := s.messagePageSize
		s.mu.Unlock()

		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"code":"common.internal","message":"upstream failure"}`)
			return
		}
		if msgPageSize > 0 && msgPageSize < limit {
			limit = msgPageSize
		}

		matched := make([]channelclient.MessageResp, 0, len(msgs))
		for _, m := range msgs {
			if senderID != "" && !ignoreSender && m.SenderID != senderID {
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

func TestOnlineUnbackedMessagesSessionsAndContentZeroWrites(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()
		svc := newFilterService(t, store)
		if err := svc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}

		baseTime := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		src := &liveMessageSource{
			account: "dc-live-1",
			sessions: []channelclient.SessionResp{
				{ID: "ses-dm-alice", Name: "Alice DM", ContactID: "alice", LastMessageTime: baseTime.Add(5 * time.Minute)},
			},
			messagesBySession: map[string][]channelclient.MessageResp{
				"ses-dm-alice": {
					{ID: "dm-1", SessionID: "ses-dm-alice", SenderID: "alice", Time: baseTime.Add(1 * time.Minute), Type: "text", Content: "DM older"},
					{ID: "dm-2", SessionID: "ses-dm-alice", SenderID: "alice", Time: baseTime.Add(5 * time.Minute), Type: "text", Content: "DM latest"},
				},
			},
			ignoreSenderID: map[string]bool{
				"ses-grp-0": true,
			},
		}

		for i := range 14 {
			gid := fmt.Sprintf("grp-%d", i)
			sid := fmt.Sprintf("ses-grp-%d", i)
			src.sessions = append(src.sessions, channelclient.SessionResp{
				ID:              sid,
				Name:            fmt.Sprintf("Group %d", i),
				GroupID:         gid,
				LastMessageTime: baseTime.Add(time.Duration(14-i) * time.Minute),
			})
			src.messagesBySession[sid] = []channelclient.MessageResp{
				{ID: fmt.Sprintf("g%d-alice", i), SessionID: sid, SenderID: "alice", Time: baseTime.Add(time.Duration(i+2) * time.Minute), Type: "text", Content: fmt.Sprintf("Alice in group %d", i)},
				{ID: fmt.Sprintf("g%d-other", i), SessionID: sid, SenderID: "bob", Time: baseTime.Add(time.Duration(i+3) * time.Minute), Type: "text", Content: fmt.Sprintf("Bob in group %d", i)},
			}
		}

		liveSess := channeltest.Connect(t, svc, src, nil)
		rows, err := svc.ListChannels(ctx, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var chID base.ChannelID
		for _, r := range rows {
			if r.AccountID == "dc-live-1" {
				chID = r.ID
				break
			}
		}
		if chID == "" {
			t.Fatalf("missing connected channel dc-live-1: %+v", rows)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		for i := range 14 {
			gid := fmt.Sprintf("grp-%d", i)
			if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: gid, Name: fmt.Sprintf("Group %d", i)}, []model.GroupMember{
				{ChannelID: chID, GroupID: gid, ContactID: "alice"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		grp0URI := uri.FormatIdentityURI(string(chID), model.IdentityKindGroup, "grp-0")

		entSvc := entityservice.New(store)
		entSvc.SetChannelReader(svc)

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)

		var beforeToolCalls int64
		if err := handle.Read().WithContext(ctx).Model(&model.ToolCall{}).Count(&beforeToolCalls).Error; err != nil {
			t.Fatal(err)
		}
		var beforeIdentities int64
		if err := handle.Read().WithContext(ctx).Model(&model.Identity{}).Count(&beforeIdentities).Error; err != nil {
			t.Fatal(err)
		}

		if _, err := svc.ListMessagesReadOnly(adminCtx, chID, model.MessageQuery{SessionID: "ses-dm-alice", Before: "END", Limit: 5}); err != nil {
			t.Fatalf("ListMessagesReadOnly: %v", err)
		}

		dmAndGroup, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "all", "", 30)
		if err != nil {
			t.Fatalf("ListIdentityMessages(online contact): %v", err)
		}
		if len(dmAndGroup.Items) == 0 {
			t.Fatalf("expected live messages for online unbacked contact, got 0")
		}
		for _, m := range dmAndGroup.Items {
			if m.SessionKind == "group" && m.SenderID != "alice" {
				t.Fatalf("defensive senderID filter leaked non-alice group message: %+v", m)
			}
		}
		if !slices.Contains(dmAndGroup.Coverage.LiveChannels, chID) {
			t.Fatalf("expected liveChannels to contain %s, got %+v", chID, dmAndGroup.Coverage)
		}
		if len(dmAndGroup.Coverage.UnbackedChannels) != 0 {
			t.Fatalf("expected online channel not to appear in messages unbackedChannels, got %+v", dmAndGroup.Coverage)
		}
		if !slices.Contains(dmAndGroup.Coverage.IncompleteChannels, chID) {
			t.Fatalf("expected incompleteChannels due to >12 sessions fan-out cap, got %+v", dmAndGroup.Coverage)
		}

		dmOnlyPage1, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "dm", "", 1)
		if err != nil {
			t.Fatalf("ListIdentityMessages(dm page1): %v", err)
		}
		if len(dmOnlyPage1.Items) != 1 || dmOnlyPage1.Items[0].MessageID != "dm-2" || !dmOnlyPage1.HasMoreAfter || dmOnlyPage1.AfterCursor == "" {
			t.Fatalf("unexpected dm page1: %+v", dmOnlyPage1)
		}
		dmOnlyPage2, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "dm", dmOnlyPage1.AfterCursor, 5)
		if err != nil {
			t.Fatalf("ListIdentityMessages(dm page2): %v", err)
		}
		if len(dmOnlyPage2.Items) != 1 || dmOnlyPage2.Items[0].MessageID != "dm-1" {
			t.Fatalf("unexpected dm page2: %+v", dmOnlyPage2)
		}

		grpMsgs, err := entSvc.ListIdentityMessages(adminCtx, admin, grp0URI, "all", "all", "", 10)
		if err != nil {
			t.Fatalf("ListIdentityMessages(online group): %v", err)
		}
		if len(grpMsgs.Items) != 2 || !slices.Contains(grpMsgs.Coverage.LiveChannels, chID) {
			t.Fatalf("expected 2 live group messages + liveChannels, got %+v", grpMsgs)
		}

		sessionsRes, err := entSvc.ListIdentitySessions(adminCtx, admin, aliceURI, "all", 20)
		if err != nil {
			t.Fatalf("ListIdentitySessions(online): %v", err)
		}
		if len(sessionsRes.Items) != 1 || !slices.Contains(sessionsRes.Coverage.LiveChannels, chID) || len(sessionsRes.Coverage.UnbackedChannels) != 0 {
			t.Fatalf("expected online session with liveChannels and empty unbackedChannels, got %+v", sessionsRes)
		}

		chatSess := model.ChatSession{
			ID:   "cs_online_1",
			Name: "Online Session Linked Chat",
		}
		if err := handle.Write().WithContext(ctx).Create(&chatSess).Error; err != nil {
			t.Fatal(err)
		}
		ref := model.ContentRef{
			Kind:      model.ContentRefKindChat,
			SourceID:  chatSess.ID,
			ItemID:    "m_ref_1",
			TargetURI: uri.FormatSessionURI(string(chID), "ses-dm-alice"),
			At:        baseTime.Add(6 * time.Minute),
		}
		if err := handle.Write().WithContext(ctx).Create(&ref).Error; err != nil {
			t.Fatal(err)
		}
		contentRes, err := entSvc.ListIdentityContent(adminCtx, admin, model.IdentityContentQuery{
			URI:   aliceURI,
			Scope: "all",
			Kind:  model.IdentityContentKindAll,
			Limit: 20,
		})
		if err != nil {
			t.Fatalf("ListIdentityContent(online): %v", err)
		}
		if contentRes.Counts.Chat != 1 {
			t.Fatalf("expected online session expansion to recall linked chat, got counts=%+v coverage=%+v", contentRes.Counts, contentRes.Coverage)
		}
		if len(contentRes.Coverage.UnknownSessionBindings) != 0 {
			t.Fatalf("expected empty unknownSessionBindings when online sessions resolved completely, got %+v", contentRes.Coverage)
		}

		var toolCallCount int64
		if err := handle.Read().WithContext(ctx).Model(&model.ToolCall{}).Count(&toolCallCount).Error; err != nil {
			t.Fatal(err)
		}
		if toolCallCount != beforeToolCalls {
			t.Fatalf("expected 0 new tool_calls rows written by pure read-only live message reads, before=%d after=%d", beforeToolCalls, toolCallCount)
		}
		var identityCount int64
		if err := handle.Read().WithContext(ctx).Model(&model.Identity{}).Count(&identityCount).Error; err != nil {
			t.Fatal(err)
		}
		if identityCount != beforeIdentities {
			t.Fatalf("expected 0 new identities rows written by pure read-only live message reads, before=%d after=%d", beforeIdentities, identityCount)
		}

		_ = liveSess.Close()
		offlineDeadline := time.Now().Add(3 * time.Second)
		for svc.IsOnline(chID) && time.Now().Before(offlineDeadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if svc.IsOnline(chID) {
			t.Fatalf("channel %s remained online after session close", chID)
		}
		offlineMsgs, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "all", "", 10)
		if err != nil {
			t.Fatalf("ListIdentityMessages(offline): %v", err)
		}
		if len(offlineMsgs.Items) != 0 || !slices.Contains(offlineMsgs.Coverage.UnbackedChannels, chID) || len(offlineMsgs.Coverage.LiveChannels) != 0 {
			t.Fatalf("expected offline unbacked channel to return empty + unbackedChannels, got %+v", offlineMsgs)
		}
	})
}

func connectLiveSource(t *testing.T, ctx context.Context, store *db.Store, src *liveMessageSource) (*channel.Service, base.ChannelID, *entityservice.Service) {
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
		t.Fatalf("missing connected channel %s: %+v", src.account, rows)
	}
	entSvc := entityservice.New(store)
	entSvc.SetChannelReader(svc)
	return svc, chID, entSvc
}

func TestOnlineUnbackedUndeclaredToolAndInstanceLinkZeroToolCalls(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		baseTime := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
		src := &liveMessageSource{
			account:         "dc-no-msg-tool",
			omitMessageList: true,
			sessions: []channelclient.SessionResp{
				{ID: "ses-dm-u", Name: "DM Undeclared", ContactID: "alice", LastMessageTime: baseTime},
			},
		}
		svc, chID, entSvc := connectLiveSource(t, ctx, store, src)
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)

		var beforeToolCalls int64
		if err := handle.Read().WithContext(ctx).Model(&model.ToolCall{}).Count(&beforeToolCalls).Error; err != nil {
			t.Fatal(err)
		}

		res, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "all", "", 30)
		if err != nil {
			t.Fatalf("ListIdentityMessages(undeclared message.list): %v", err)
		}
		if len(res.Items) != 0 {
			t.Fatalf("expected 0 items when message.list is undeclared, got %+v", res.Items)
		}
		if !slices.Contains(res.Coverage.UnavailableChannels, chID) {
			t.Fatalf("expected unavailableChannels to contain %s, got %+v", chID, res.Coverage)
		}
		if slices.Contains(res.Coverage.LiveChannels, chID) {
			t.Fatalf("expected undeclared channel not to appear in liveChannels, got %+v", res.Coverage)
		}

		linkPrincipal := &auth.Principal{Kind: auth.InstanceLink, Subject: "link_1"}
		linkCtx := auth.WithPrincipal(ctx, linkPrincipal)
		if _, err := svc.ListMessagesReadOnly(linkCtx, chID, model.MessageQuery{SessionID: "ses-dm-u", Before: "END", Limit: 5}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied for InstanceLink on ListMessagesReadOnly, got %v", err)
		}
		if _, err := svc.ListSessionsReadOnly(linkCtx, chID, "", "", 5); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied for InstanceLink on ListSessionsReadOnly, got %v", err)
		}

		var afterToolCalls int64
		if err := handle.Read().WithContext(ctx).Model(&model.ToolCall{}).Count(&afterToolCalls).Error; err != nil {
			t.Fatal(err)
		}
		if afterToolCalls != beforeToolCalls {
			t.Fatalf("expected 0 tool_calls rows written when calling undeclared tool read-only, before=%d after=%d", beforeToolCalls, afterToolCalls)
		}
	})
}

func TestOnlineUnbackedPaginationDenseSameMicrosecondAndLimit500(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		sameTs := time.Date(2026, 12, 16, 12, 0, 0, 123456000, time.UTC)
		denseMsgs := make([]channelclient.MessageResp, 0, 61)
		for i := range 61 {
			denseMsgs = append(denseMsgs, channelclient.MessageResp{
				ID:        fmt.Sprintf("dense-%03d", i),
				SessionID: "ses-dense",
				SenderID:  "alice",
				Time:      sameTs,
				Type:      "text",
				Content:   fmt.Sprintf("same-micro-%03d", i),
			})
		}

		numericMsgs := make([]channelclient.MessageResp, 0, 61)
		for i := 1; i <= 61; i++ {
			numericMsgs = append(numericMsgs, channelclient.MessageResp{
				ID:        strconv.Itoa(i),
				SessionID: "ses-numeric",
				SenderID:  "carol",
				Time:      sameTs,
				Type:      "text",
				Content:   fmt.Sprintf("numeric-%d", i),
			})
		}

		spreadStart := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
		spreadMsgs := make([]channelclient.MessageResp, 0, 501)
		for i := range 501 {
			spreadMsgs = append(spreadMsgs, channelclient.MessageResp{
				ID:        fmt.Sprintf("spread-%03d", i),
				SessionID: "ses-spread",
				SenderID:  "bob",
				Time:      spreadStart.Add(time.Duration(i) * time.Second),
				Type:      "text",
				Content:   fmt.Sprintf("spread-%03d", i),
			})
		}

		src := &liveMessageSource{
			account:         "dc-dense-pag",
			messagePageSize: 25,
			sessions: []channelclient.SessionResp{
				{ID: "ses-dense", Name: "Alice Dense", ContactID: "alice", LastMessageTime: sameTs},
				{ID: "ses-numeric", Name: "Carol Numeric", ContactID: "carol", LastMessageTime: sameTs},
				{ID: "ses-spread", Name: "Bob Spread", ContactID: "bob", LastMessageTime: spreadStart.Add(501 * time.Second)},
			},
			messagesBySession: map[string][]channelclient.MessageResp{
				"ses-dense":   denseMsgs,
				"ses-numeric": numericMsgs,
				"ses-spread":  spreadMsgs,
			},
		}
		_, chID, entSvc := connectLiveSource(t, ctx, store, src)
		for _, id := range []string{"alice", "carol", "bob"} {
			if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: id, Name: id, IsContact: true}); err != nil {
				t.Fatal(err)
			}
		}
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)

		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		seenDense := make(map[string]bool)
		cursor := ""
		for range 10 {
			res, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "dm", cursor, 30)
			if err != nil {
				t.Fatalf("dense page err: %v", err)
			}
			for _, item := range res.Items {
				if seenDense[item.MessageID] {
					t.Fatalf("duplicate dense message ID %s", item.MessageID)
				}
				seenDense[item.MessageID] = true
			}
			if !res.HasMoreAfter {
				break
			}
			cursor = res.AfterCursor
		}
		if len(seenDense) != 61 {
			t.Fatalf("dense same-microsecond pagination read %d unique IDs, want 61", len(seenDense))
		}

		carolURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "carol")
		seenNumeric := make(map[string]bool)
		cursor = ""
		for range 10 {
			res, err := entSvc.ListIdentityMessages(adminCtx, admin, carolURI, "all", "dm", cursor, 30)
			if err != nil {
				t.Fatalf("numeric dense page err: %v", err)
			}
			for _, item := range res.Items {
				if seenNumeric[item.MessageID] {
					t.Fatalf("duplicate numeric message ID %s", item.MessageID)
				}
				seenNumeric[item.MessageID] = true
			}
			if !res.HasMoreAfter {
				break
			}
			cursor = res.AfterCursor
		}
		if len(seenNumeric) != 61 {
			t.Fatalf("plain numeric same-microsecond pagination read %d unique IDs, want 61", len(seenNumeric))
		}
		for i := 1; i <= 61; i++ {
			if !seenNumeric[strconv.Itoa(i)] {
				t.Fatalf("missing plain numeric message ID %d", i)
			}
		}

		src.mu.Lock()
		src.messagePageSize = 100
		src.mu.Unlock()
		bobURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "bob")
		page1, err := entSvc.ListIdentityMessages(adminCtx, admin, bobURI, "all", "dm", "", 500)
		if err != nil {
			t.Fatalf("limit=500 page1 err: %v", err)
		}
		if len(page1.Items) != 500 || !page1.HasMoreAfter || page1.AfterCursor == "" {
			t.Fatalf("limit=500 page1 len=%d hasMore=%v cursor=%q, want 500/true/non-empty", len(page1.Items), page1.HasMoreAfter, page1.AfterCursor)
		}
		page2, err := entSvc.ListIdentityMessages(adminCtx, admin, bobURI, "all", "dm", page1.AfterCursor, 500)
		if err != nil {
			t.Fatalf("limit=500 page2 err: %v", err)
		}
		if len(page2.Items) != 1 || page2.HasMoreAfter {
			t.Fatalf("limit=500 page2 len=%d hasMore=%v, want 1/false", len(page2.Items), page2.HasMoreAfter)
		}
		seenSpread := make(map[string]bool, 501)
		for _, item := range append(page1.Items, page2.Items...) {
			seenSpread[item.MessageID] = true
		}
		if len(seenSpread) != 501 {
			t.Fatalf("limit=500 pagination read %d unique IDs, want 501", len(seenSpread))
		}
	})
}

func TestOnlineSessionExpansionRecallBeyond20AndTruncationDisclosure(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		baseTime := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
		sessions := make([]channelclient.SessionResp, 0, 21)
		msgs := make(map[string][]channelclient.MessageResp, 21)
		for i := range 21 {
			sid := fmt.Sprintf("ses-21-%02d", i)
			ts := baseTime.Add(time.Duration(21-i) * time.Minute)
			sessions = append(sessions, channelclient.SessionResp{
				ID:              sid,
				Name:            fmt.Sprintf("DM %02d", i),
				ContactID:       "alice",
				LastMessageTime: ts,
			})
			msgs[sid] = []channelclient.MessageResp{
				{ID: fmt.Sprintf("m-%02d", i), SessionID: sid, SenderID: "alice", Time: ts, Type: "text", Content: fmt.Sprintf("msg %02d", i)},
			}
		}

		src := &liveMessageSource{
			account:           "dc-21-sessions",
			sessionPageSize:   10,
			sessions:          sessions,
			messagesBySession: msgs,
		}
		svc, chID, entSvc := connectLiveSource(t, ctx, store, src)
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)

		capped20, complete20, err := svc.ListIdentitySessionsOnline(adminCtx, chID, model.IdentityKindContact, "alice", 20)
		if err != nil {
			t.Fatalf("ListIdentitySessionsOnline(20): %v", err)
		}
		if len(capped20) != 20 || complete20 {
			t.Fatalf("ListIdentitySessionsOnline(20) len=%d complete=%v, want 20/false when 21st session exists", len(capped20), complete20)
		}

		all21, complete21, err := svc.ListIdentitySessionsOnline(adminCtx, chID, model.IdentityKindContact, "alice", 25)
		if err != nil {
			t.Fatalf("ListIdentitySessionsOnline(25): %v", err)
		}
		if len(all21) != 21 || !complete21 {
			t.Fatalf("ListIdentitySessionsOnline(25) len=%d complete=%v, want 21/true", len(all21), complete21)
		}

		chatSess := model.ChatSession{ID: "cs_21st", Name: "21st Session Linked Chat"}
		if err := handle.Write().WithContext(ctx).Create(&chatSess).Error; err != nil {
			t.Fatal(err)
		}
		ref := model.ContentRef{
			Kind:      model.ContentRefKindChat,
			SourceID:  chatSess.ID,
			ItemID:    "m_21st",
			TargetURI: uri.FormatSessionURI(string(chID), "ses-21-20"),
			At:        baseTime.Add(30 * time.Minute),
		}
		if err := handle.Write().WithContext(ctx).Create(&ref).Error; err != nil {
			t.Fatal(err)
		}

		contentRes, err := entSvc.ListIdentityContent(adminCtx, admin, model.IdentityContentQuery{
			URI:   aliceURI,
			Scope: "all",
			Kind:  model.IdentityContentKindAll,
			Limit: 20,
		})
		if err != nil {
			t.Fatalf("ListIdentityContent: %v", err)
		}
		if contentRes.Counts.Chat != 1 {
			t.Fatalf("expected 21st session linked chat to be recalled, got counts=%+v coverage=%+v", contentRes.Counts, contentRes.Coverage)
		}
		if len(contentRes.Coverage.UnknownSessionBindings) != 0 {
			t.Fatalf("expected empty unknownSessionBindings when all 21 sessions resolved, got %+v", contentRes.Coverage)
		}

		dmMsgsPruned, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "dm", "", 10)
		if err != nil {
			t.Fatalf("ListIdentityMessages(dm pruned): %v", err)
		}
		if len(dmMsgsPruned.Items) != 10 || len(dmMsgsPruned.Coverage.IncompleteChannels) != 0 {
			t.Fatalf("expected watermark-pruned 10 DM messages with empty incompleteChannels, got len=%d coverage=%+v", len(dmMsgsPruned.Items), dmMsgsPruned.Coverage)
		}

		dmMsgsCapped, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "dm", "", 15)
		if err != nil {
			t.Fatalf("ListIdentityMessages(dm >12 sessions): %v", err)
		}
		if !slices.Contains(dmMsgsCapped.Coverage.IncompleteChannels, chID) {
			t.Fatalf("expected incompleteChannels when DM sessions exceed online fan-out cap of 12 without pruning, got %+v", dmMsgsCapped.Coverage)
		}
	})
}

func TestOnlineUnbackedAllMessageFetchesFailDoesNotReportLive(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		baseTime := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
		src := &liveMessageSource{
			account: "dc-fail-all",
			sessions: []channelclient.SessionResp{
				{ID: "ses-dm-fail", Name: "DM Fail", ContactID: "alice", LastMessageTime: baseTime},
			},
			failMessageList: map[string]bool{"ses-dm-fail": true},
		}
		_, chID, entSvc := connectLiveSource(t, ctx, store, src)
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)

		res, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "all", "", 30)
		if err != nil {
			t.Fatalf("ListIdentityMessages(all fail): %v", err)
		}
		if !slices.Contains(res.Coverage.UnavailableChannels, chID) {
			t.Fatalf("expected unavailableChannels to include %s, got %+v", chID, res.Coverage)
		}
		if slices.Contains(res.Coverage.LiveChannels, chID) {
			t.Fatalf("expected channel with all message fetches failing NOT to be in liveChannels, got %+v", res.Coverage)
		}
	})
}

func TestOnlineUnbackedZeroMessageCallsDoesNotReportLive(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		baseTime := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
		src := &liveMessageSource{
			account: "dc-zero-calls",
			sessions: []channelclient.SessionResp{
				{ID: "ses-dm-empty", Name: "Alice Empty DM", ContactID: "alice", LastMessageTime: baseTime},
			},
			messagesBySession: map[string][]channelclient.MessageResp{
				"ses-dm-empty": {},
			},
		}
		_, chID, entSvc := connectLiveSource(t, ctx, store, src)
		for _, id := range []string{"alice", "nosess"} {
			if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: id, Name: id, IsContact: true}); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chID, ID: "grp-empty", Name: "Empty Group"}, nil); err != nil {
			t.Fatal(err)
		}

		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		noSessURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "nosess")
		grpURI := uri.FormatIdentityURI(string(chID), model.IdentityKindGroup, "grp-empty")
		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		adminCtx := auth.WithPrincipal(ctx, admin)

		assertCleanEmpty := func(label string, res model.IdentityMessagesResult) {
			t.Helper()
			if len(res.Items) != 0 || len(res.Coverage.LiveChannels) != 0 || len(res.Coverage.UnbackedChannels) != 0 || len(res.Coverage.UnavailableChannels) != 0 {
				t.Fatalf("%s expected clean empty without live/unbacked/unavailable, got items=%d coverage=%+v", label, len(res.Items), res.Coverage)
			}
		}

		resNoGroups, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "group", "", 30)
		if err != nil {
			t.Fatal(err)
		}
		assertCleanEmpty("contact-no-groups(group)", resNoGroups)

		resGroupDM, err := entSvc.ListIdentityMessages(adminCtx, admin, grpURI, "all", "dm", "", 30)
		if err != nil {
			t.Fatal(err)
		}
		assertCleanEmpty("group(dm)", resGroupDM)

		resGroupNoSess, err := entSvc.ListIdentityMessages(adminCtx, admin, grpURI, "all", "all", "", 30)
		if err != nil {
			t.Fatal(err)
		}
		assertCleanEmpty("group-no-sessions(all)", resGroupNoSess)

		resContactNoSess, err := entSvc.ListIdentityMessages(adminCtx, admin, noSessURI, "all", "all", "", 30)
		if err != nil {
			t.Fatal(err)
		}
		assertCleanEmpty("contact-no-sessions(all)", resContactNoSess)

		resEmptyLiveDM, err := entSvc.ListIdentityMessages(adminCtx, admin, aliceURI, "all", "dm", "", 30)
		if err != nil {
			t.Fatal(err)
		}
		if len(resEmptyLiveDM.Items) != 0 || !slices.Contains(resEmptyLiveDM.Coverage.LiveChannels, chID) {
			t.Fatalf("expected successful 0-item ListMessagesReadOnly to still report liveChannels, got items=%d coverage=%+v", len(resEmptyLiveDM.Items), resEmptyLiveDM.Coverage)
		}
	})
}
