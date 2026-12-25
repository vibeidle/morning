package entity

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type fakeIdentityChannelReader struct {
	mu               sync.Mutex
	online           map[base.ChannelID]bool
	sessionIDsFn     func(ctx context.Context, req model.IdentitySessionIDsRequest) (model.IdentitySessionIDsResult, error)
	sessionsFn       func(ctx context.Context, req model.IdentitySessionsRequest) (model.IdentityChannelSessionsResult, error)
	messagesFn       func(ctx context.Context, req model.IdentityMessagesRequest) (model.IdentityChannelMessagesResult, error)
	filesFn          func(ctx context.Context, req model.IdentityFilesRequest) (model.IdentityFilesResult, error)
	messageCount30dF func(ctx context.Context, req model.IdentityMessageCount30dRequest) (model.IdentityMessageCount30dResult, error)

	sessionIDReqs []model.IdentitySessionIDsRequest
	sessionReqs   []model.IdentitySessionsRequest
	messageReqs   []model.IdentityMessagesRequest
	fileReqs      []model.IdentityFilesRequest
	statsReqs     []model.IdentityMessageCount30dRequest
}

func (f *fakeIdentityChannelReader) IsOnline(id base.ChannelID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.online[id]
}

func (f *fakeIdentityChannelReader) IdentitySessionIDs(ctx context.Context, req model.IdentitySessionIDsRequest) (model.IdentitySessionIDsResult, error) {
	f.mu.Lock()
	f.sessionIDReqs = append(f.sessionIDReqs, req)
	fn := f.sessionIDsFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return model.IdentitySessionIDsResult{}, nil
}

func (f *fakeIdentityChannelReader) IdentitySessions(ctx context.Context, req model.IdentitySessionsRequest) (model.IdentityChannelSessionsResult, error) {
	f.mu.Lock()
	f.sessionReqs = append(f.sessionReqs, req)
	fn := f.sessionsFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return model.IdentityChannelSessionsResult{}, nil
}

func (f *fakeIdentityChannelReader) IdentityMessages(ctx context.Context, req model.IdentityMessagesRequest) (model.IdentityChannelMessagesResult, error) {
	f.mu.Lock()
	f.messageReqs = append(f.messageReqs, req)
	fn := f.messagesFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return model.IdentityChannelMessagesResult{}, nil
}

func (f *fakeIdentityChannelReader) IdentityFiles(ctx context.Context, req model.IdentityFilesRequest) (model.IdentityFilesResult, error) {
	f.mu.Lock()
	f.fileReqs = append(f.fileReqs, req)
	fn := f.filesFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return model.IdentityFilesResult{}, nil
}

func (f *fakeIdentityChannelReader) IdentityMessageCount30d(ctx context.Context, req model.IdentityMessageCount30dRequest) (model.IdentityMessageCount30dResult, error) {
	f.mu.Lock()
	f.statsReqs = append(f.statsReqs, req)
	fn := f.messageCount30dF
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return model.IdentityMessageCount30dResult{}, nil
}

type fakeWorkspaceContentReader struct {
	fn func(ctx context.Context, principal *auth.Principal, targetURIs []string, targetToAccounts map[string][]string, keyword string) ([]model.IdentityContentItem, error)
}

func (f fakeWorkspaceContentReader) QueryIdentityContent(ctx context.Context, principal *auth.Principal, targetURIs []string, targetToAccounts map[string][]string, keyword string) ([]model.IdentityContentItem, error) {
	return f.fn(ctx, principal, targetURIs, targetToAccounts, keyword)
}

type fakeRunLivenessReader struct {
	runs map[base.RunID]workflowmodel.Run
}

func (f fakeRunLivenessReader) LiveRunsByIDs(_ context.Context, ids []base.RunID) (map[base.RunID]workflowmodel.Run, error) {
	out := make(map[base.RunID]workflowmodel.Run, len(ids))
	for _, id := range ids {
		if r, ok := f.runs[id]; ok {
			out[id] = r
		}
	}
	return out, nil
}

func TestKeyPageEndMatchesDatabaseSentinel(t *testing.T) {
	if model.KeyPageEnd != database.KeyPageEnd {
		t.Fatalf("model.KeyPageEnd = %q, want database.KeyPageEnd = %q", model.KeyPageEnd, database.KeyPageEnd)
	}
}

func TestListIdentityMessagesWithFakeChannelReader(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ch1, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "msg-ch1", DisplayName: "Discord 1"})
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "msg-ch2", DisplayName: "Feishu 2"})
		if err != nil {
			t.Fatal(err)
		}
		chHidden, err := store.SaveInfo(ctx, model.Channel{ChannelType: "slack", AccountID: "msg-hidden", DisplayName: "Hidden"})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []model.Contact{
			{ChannelID: ch1.ID, ID: "alice1", Name: "Alice 1", IsContact: true},
			{ChannelID: ch2.ID, ID: "alice2", Name: "Alice 2", IsContact: true},
			{ChannelID: chHidden.ID, ID: "alice3", Name: "Alice Hidden", IsContact: true},
		} {
			if err := store.SaveContact(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch1.ID, ID: "grp_shared", Name: "Shared Room"}, []model.GroupMember{
			{ChannelID: ch1.ID, GroupID: "grp_shared", ContactID: "alice1"},
		}); err != nil {
			t.Fatal(err)
		}

		alice1URI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "alice1")
		alice2URI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "alice2")
		aliceHiddenURI := uri.FormatIdentityURI(string(chHidden.ID), model.IdentityKindContact, "alice3")

		svc := New(store)
		if _, err := svc.LinkPerson(ctx, []string{alice1URI, alice2URI, aliceHiddenURI}, "Alice Unified"); err != nil {
			t.Fatal(err)
		}

		tTie := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		tNew := tTie.Add(time.Minute)
		tOld := tTie.Add(-time.Minute)

		highCh, lowCh := ch1.ID, ch2.ID
		if string(highCh) < string(lowCh) {
			highCh, lowCh = ch2.ID, ch1.ID
		}
		viaFor := func(id base.ChannelID) string {
			if id == ch1.ID {
				return alice1URI
			}
			return alice2URI
		}

		fake := &fakeIdentityChannelReader{
			messagesFn: func(callCtx context.Context, req model.IdentityMessagesRequest) (model.IdentityChannelMessagesResult, error) {
				if auth.FromContext(callCtx) == nil {
					t.Errorf("expected principal attached to context for IdentityMessages")
				}
				switch req.ChannelID {
				case highCh:
					return model.IdentityChannelMessagesResult{
						Items: []model.IdentityMessageItem{
							{MessageURI: uri.FormatMessageURI(string(highCh), "s_b", "m_2"), ChannelID: highCh, SessionID: "s_b", MessageID: "m_2", Time: tTie, Content: "tie high ch s_b", ViaAccountURI: viaFor(highCh)},
							{MessageURI: uri.FormatMessageURI(string(highCh), "s_a", "m_2"), ChannelID: highCh, SessionID: "s_a", MessageID: "m_2", Time: tTie, Content: "tie high ch s_a", ViaAccountURI: viaFor(highCh)},
							{MessageURI: uri.FormatMessageURI(string(highCh), "s_a", "m_1"), ChannelID: highCh, SessionID: "s_a", MessageID: "m_1", Time: tTie, Content: "tie high ch m_1", ViaAccountURI: viaFor(highCh)},
							{MessageURI: uri.FormatMessageURI(string(highCh), "s_a", "m_old"), ChannelID: highCh, SessionID: "s_a", MessageID: "m_old", Time: tOld, Content: "oldest", ViaAccountURI: viaFor(highCh)},
						},
						Coverage: model.IdentityChannelCoverage{Live: true, Incomplete: true},
					}, nil
				case lowCh:
					return model.IdentityChannelMessagesResult{
						Items: []model.IdentityMessageItem{
							{MessageURI: uri.FormatMessageURI(string(lowCh), "s_top", "m_top"), ChannelID: lowCh, SessionID: "s_top", MessageID: "m_top", Time: tNew, Content: "newest", ViaAccountURI: viaFor(lowCh)},
							{MessageURI: uri.FormatMessageURI(string(lowCh), "s_z", "m_9"), ChannelID: lowCh, SessionID: "s_z", MessageID: "m_9", Time: tTie, Content: "tie low ch", ViaAccountURI: viaFor(lowCh)},
						},
						Coverage: model.IdentityChannelCoverage{IndexPending: true},
					}, nil
				case chHidden.ID:
					return model.IdentityChannelMessagesResult{
						Coverage: model.IdentityChannelCoverage{Unbacked: true},
					}, nil
				default:
					return model.IdentityChannelMessagesResult{}, nil
				}
			},
		}
		svc.SetChannelReader(fake)

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		page1, err := svc.ListIdentityMessages(ctx, admin, alice1URI, "all", "all", "", 3)
		if err != nil {
			t.Fatalf("page1: %v", err)
		}
		if len(page1.Items) != 3 || !page1.HasMoreAfter || page1.AfterCursor == "" {
			t.Fatalf("unexpected page1: len=%d hasMore=%v cursor=%q", len(page1.Items), page1.HasMoreAfter, page1.AfterCursor)
		}
		wantPage1 := []string{"m_top", "m_2:s_b", "m_2:s_a"}
		gotPage1 := []string{
			page1.Items[0].MessageID,
			page1.Items[1].MessageID + ":" + page1.Items[1].SessionID,
			page1.Items[2].MessageID + ":" + page1.Items[2].SessionID,
		}
		if !slices.Equal(gotPage1, wantPage1) {
			t.Fatalf("4-tuple page1 order = %v, want %v", gotPage1, wantPage1)
		}
		if !slices.Contains(page1.Coverage.LiveChannels, highCh) || !slices.Contains(page1.Coverage.IncompleteChannels, highCh) ||
			!slices.Contains(page1.Coverage.IndexPending, lowCh) || !slices.Contains(page1.Coverage.UnbackedChannels, chHidden.ID) {
			t.Fatalf("unexpected coverage aggregation: %+v", page1.Coverage)
		}

		var sawCh1GroupRef bool
		for _, req := range fake.messageReqs {
			if req.ChannelID == ch1.ID && len(req.CommonGroups) == 1 && req.CommonGroups[0] == (model.EntityGroupRef{ID: "grp_shared", Name: "Shared Room"}) {
				sawCh1GroupRef = true
			}
		}
		if !sawCh1GroupRef {
			t.Fatalf("expected CommonGroups with EntityGroupRef{ID, Name} passed for ch1, got reqs=%+v", fake.messageReqs)
		}

		page2, err := svc.ListIdentityMessages(ctx, admin, alice1URI, "all", "all", page1.AfterCursor, 5)
		if err != nil {
			t.Fatalf("page2: %v", err)
		}
		if page2.HasMoreAfter || len(page2.Items) != 3 {
			t.Fatalf("unexpected page2: len=%d hasMore=%v items=%+v", len(page2.Items), page2.HasMoreAfter, page2.Items)
		}
		wantPage2 := []string{"m_1", "m_9", "m_old"}
		gotPage2 := []string{page2.Items[0].MessageID, page2.Items[1].MessageID, page2.Items[2].MessageID}
		if !slices.Equal(gotPage2, wantPage2) {
			t.Fatalf("4-tuple page2 order = %v, want %v", gotPage2, wantPage2)
		}

		if _, err := svc.ListIdentityMessages(ctx, admin, alice1URI, "account", "all", page1.AfterCursor, 5); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("mismatched scope cursor err = %v, want ErrInvalidArgument", err)
		}

		fake.mu.Lock()
		fake.messageReqs = nil
		fake.mu.Unlock()
		if _, err := svc.ListIdentityMessages(ctx, admin, alice1URI, "account", "dm", "", 10); err != nil {
			t.Fatalf("dm-only list: %v", err)
		}
		if len(fake.messageReqs) != 1 || len(fake.messageReqs[0].CommonGroups) != 0 {
			t.Fatalf("dm-only request must omit CommonGroups and scope to 1 account, got %+v", fake.messageReqs)
		}

		readerCh1Only := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_ch1_only",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
		})
		fake.mu.Lock()
		fake.messageReqs = nil
		fake.mu.Unlock()
		nonAdminRes, err := svc.ListIdentityMessages(ctx, readerCh1Only, alice1URI, "all", "all", "", 10)
		if err != nil {
			t.Fatalf("non-admin ListIdentityMessages: %v", err)
		}
		for _, req := range fake.messageReqs {
			if req.ChannelID != ch1.ID {
				t.Fatalf("non-admin queried unauthorized channel %s", req.ChannelID)
			}
		}
		for _, it := range nonAdminRes.Items {
			if it.ChannelID != ch1.ID {
				t.Fatalf("non-admin leaked message from unauthorized channel %s", it.ChannelID)
			}
		}
		if _, err := svc.ListIdentityMessages(ctx, readerCh1Only, alice2URI, "all", "all", "", 10); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("unauthorized target URI err = %v, want ErrNotFound", err)
		}
	})
}

func TestListIdentitySessionsWithFakeChannelReader(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch1, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "sess-ch1", DisplayName: "Discord 1"})
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "sess-ch2", DisplayName: "Feishu 2"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "bob1", Name: "Bob 1", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "bob2", Name: "Bob 2", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		bob1URI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "bob1")
		bob2URI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "bob2")

		svc := New(store)
		if _, err := svc.LinkPerson(ctx, []string{bob1URI, bob2URI}, "Bob Unified"); err != nil {
			t.Fatal(err)
		}

		t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		t2 := t1.Add(time.Hour)
		fake := &fakeIdentityChannelReader{
			sessionsFn: func(_ context.Context, req model.IdentitySessionsRequest) (model.IdentityChannelSessionsResult, error) {
				if req.ChannelID == ch1.ID {
					return model.IdentityChannelSessionsResult{
						Items: []model.IdentitySessionItem{
							{SessionURI: uri.FormatSessionURI(string(ch1.ID), "s_dup"), ChannelID: ch1.ID, SessionID: "s_dup", Name: "Backup Copy", LastMessageTime: &t1, FromBackup: true, ViaAccountURI: bob1URI},
							{SessionURI: uri.FormatSessionURI(string(ch1.ID), "s_dup"), ChannelID: ch1.ID, SessionID: "s_dup", Name: "Live Copy", LastMessageTime: &t1, FromBackup: false, ViaAccountURI: bob1URI},
							{SessionURI: uri.FormatSessionURI(string(ch1.ID), "s_nil"), ChannelID: ch1.ID, SessionID: "s_nil", Name: "No Time", FromBackup: true, ViaAccountURI: bob1URI},
						},
						Coverage: model.IdentityChannelCoverage{Live: true, Incomplete: true},
					}, nil
				}
				return model.IdentityChannelSessionsResult{
					Items: []model.IdentitySessionItem{
						{SessionURI: uri.FormatSessionURI(string(ch2.ID), "s_newest"), ChannelID: ch2.ID, SessionID: "s_newest", Name: "Newest", LastMessageTime: &t2, FromBackup: false, ViaAccountURI: bob2URI},
					},
					Coverage: model.IdentityChannelCoverage{Unavailable: true},
				}, nil
			},
		}
		svc.SetChannelReader(fake)

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		res, err := svc.ListIdentitySessions(ctx, admin, bob1URI, "all", 2)
		if err != nil {
			t.Fatalf("ListIdentitySessions: %v", err)
		}
		if len(res.Items) != 2 {
			t.Fatalf("expected limit=2 sessions, got %+v", res.Items)
		}
		if res.Items[0].SessionID != "s_newest" || res.Items[1].SessionID != "s_dup" || res.Items[1].FromBackup || res.Items[1].Name != "Live Copy" {
			t.Fatalf("unexpected merged/deduped sessions: %+v", res.Items)
		}
		if !slices.Contains(res.Coverage.LiveChannels, ch1.ID) || !slices.Contains(res.Coverage.IncompleteChannels, ch1.ID) || !slices.Contains(res.Coverage.UnavailableChannels, ch2.ID) {
			t.Fatalf("unexpected sessions coverage: %+v", res.Coverage)
		}
	})
}

func TestGetIdentityStatsRichDetailAndRedactionWithFakeChannelReader(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ch1, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "st-ch1", DisplayName: "Discord 1"})
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "st-ch2", DisplayName: "Feishu 2"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "carol1", Name: "Carol 1", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "carol2", Name: "Carol 2", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch1.ID, ID: "grp_c", Name: "Carol Group"}, []model.GroupMember{
			{ChannelID: ch1.ID, GroupID: "grp_c", ContactID: "carol1"},
		}); err != nil {
			t.Fatal(err)
		}
		carol1URI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "carol1")
		carol2URI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "carol2")

		svc := New(store)
		if _, err := svc.LinkPerson(ctx, []string{carol1URI, carol2URI}, "Carol Secret Person"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.UpdateNote(ctx, carol1URI, "Admin Only Note"); err != nil {
			t.Fatal(err)
		}

		mode := "normal"
		fake := &fakeIdentityChannelReader{
			online: map[base.ChannelID]bool{ch1.ID: true, ch2.ID: false},
			messageCount30dF: func(_ context.Context, req model.IdentityMessageCount30dRequest) (model.IdentityMessageCount30dResult, error) {
				switch mode {
				case "pending":
					if req.Budget <= 0 {
						t.Errorf("expected positive budget in GetRichDetail, got %v", req.Budget)
					}
					return model.IdentityMessageCount30dResult{
						Pending:  true,
						Coverage: model.IdentityChannelCoverage{Unbacked: true, Live: true},
					}, nil
				case "unavailable":
					if req.ChannelID == ch1.ID {
						return model.IdentityMessageCount30dResult{Count: 10, Counted: true}, nil
					}
					return model.IdentityMessageCount30dResult{
						Coverage: model.IdentityChannelCoverage{Unbacked: true, Live: true, Unavailable: true},
					}, nil
				default:
					if req.ChannelID == ch1.ID {
						return model.IdentityMessageCount30dResult{
							Count:    12,
							Counted:  true,
							Approx:   true,
							Coverage: model.IdentityChannelCoverage{Unbacked: true, Live: true},
						}, nil
					}
					return model.IdentityMessageCount30dResult{
						Count:   5,
						Counted: true,
					}, nil
				}
			},
		}
		svc.SetChannelReader(fake)

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		statsRes, err := svc.GetIdentityStats(ctx, admin, carol1URI, "all")
		if err != nil {
			t.Fatalf("GetIdentityStats: %v", err)
		}
		if statsRes.MessageCount30d == nil || *statsRes.MessageCount30d != 17 || !statsRes.MessageCount30dApprox {
			t.Fatalf("GetIdentityStats = %+v, want count=17 approx=true", statsRes)
		}
		if !slices.Contains(statsRes.Coverage.LiveChannels, ch1.ID) || !slices.Contains(statsRes.Coverage.UnbackedChannels, ch1.ID) {
			t.Fatalf("unexpected stats coverage: %+v", statsRes.Coverage)
		}
		var sawBudgetZero, sawCarol1URI bool
		for _, req := range fake.statsReqs {
			if req.Budget == 0 {
				sawBudgetZero = true
			}
			if req.ChannelID == ch1.ID && req.IdentityURI == carol1URI {
				sawCarol1URI = true
			}
		}
		if !sawBudgetZero || !sawCarol1URI {
			t.Fatalf("expected budget=0 and IdentityURI=%q passed, got reqs=%+v", carol1URI, fake.statsReqs)
		}

		mode = "pending"
		detailPending, err := svc.GetRichDetail(ctx, admin, carol1URI, "all")
		if err != nil {
			t.Fatalf("GetRichDetail(pending): %v", err)
		}
		if detailPending.Stats.MessageCount30d != nil || !detailPending.Stats.MessageCount30dPending {
			t.Fatalf("expected pending=true and nil count on timeout, got %+v", detailPending.Stats)
		}

		mode = "unavailable"
		statsUnavail, err := svc.GetIdentityStats(ctx, admin, carol1URI, "all")
		if err != nil {
			t.Fatalf("GetIdentityStats(unavailable): %v", err)
		}
		if statsUnavail.MessageCount30d != nil || !slices.Contains(statsUnavail.Coverage.UnavailableChannels, ch2.ID) {
			t.Fatalf("expected nil count + unavailable channel %s, got %+v", ch2.ID, statsUnavail)
		}

		mode = "normal"
		readerCh1 := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_carol_reader",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
		})
		nonAdminDetail, err := svc.GetRichDetail(ctx, readerCh1, carol1URI, "all")
		if err != nil {
			t.Fatalf("non-admin GetRichDetail: %v", err)
		}
		if nonAdminDetail.Details.Note != "" || nonAdminDetail.Person != nil || len(nonAdminDetail.Accounts) != 1 {
			t.Fatalf("non-admin GetRichDetail leaked admin note or hidden person: detail=%+v person=%+v accounts=%d", nonAdminDetail.Details, nonAdminDetail.Person, len(nonAdminDetail.Accounts))
		}
		if nonAdminDetail.Stats.MessageCount30d == nil || *nonAdminDetail.Stats.MessageCount30d != 12 {
			t.Fatalf("non-admin GetRichDetail stats = %+v, want 12 (ch1 only)", nonAdminDetail.Stats)
		}

		summary, err := svc.DirectorySummary(ctx, admin, false, false)
		if err != nil {
			t.Fatalf("DirectorySummary: %v", err)
		}
		onlineByCh := make(map[base.ChannelID]bool, len(summary.Channels))
		for _, ch := range summary.Channels {
			onlineByCh[ch.ChannelID] = ch.Online
		}
		if !onlineByCh[ch1.ID] || onlineByCh[ch2.ID] {
			t.Fatalf("DirectorySummary online flags = %+v, want ch1=true ch2=false", onlineByCh)
		}
	})
}

func TestListIdentityContentAndExpandAuthorizedSessionURIsWithFakeChannelReader(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch1, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "cnt-ch1", DisplayName: "Discord 1"})
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "cnt-ch2", DisplayName: "Feishu 2"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "dave1", Name: "Dave 1", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "dave2", Name: "Dave 2", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		dave1URI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "dave1")
		dave2URI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "dave2")
		sess1URI := uri.FormatSessionURI(string(ch1.ID), "ses_backup_1")
		sess2URI := uri.FormatSessionURI(string(ch2.ID), "ses_live_2")

		svc := New(store)
		if _, err := svc.LinkPerson(ctx, []string{dave1URI, dave2URI}, "Dave Unified"); err != nil {
			t.Fatal(err)
		}

		now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
		if err := store.CreateChatSession(ctx, model.ChatSession{ID: "chat_dave", Name: "Dave Chat", LastMessageTime: now.Add(-time.Minute), Content: "hello"}); err != nil {
			t.Fatal(err)
		}
		if err := store.AppendChatMessage(ctx, model.ChatMessage{SessionID: "chat_dave", ID: "cm1", SenderID: "user", Time: now.Add(-time.Minute), Content: "ref " + sess2URI, Status: model.MessageStatusSucceeded}); err != nil {
			t.Fatal(err)
		}

		runID := base.NewRunID()
		runCfg, _ := sqltype.EncodeJSON(model.RunConfig{
			Name:     "Dave Run",
			Sessions: []model.SessionRef{{ChannelID: ch1.ID, SessionID: "ses_backup_1"}},
		})
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{ID: runID, Lane: "lane-1", OriginKind: model.RunOriginAPI, Config: runCfg}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SettleAssignment(ctx, runID, "succeeded", "", now.Add(-2*time.Minute), "", true); err != nil {
			t.Fatal(err)
		}
		svc.SetRunLivenessReader(fakeRunLivenessReader{
			runs: map[base.RunID]workflowmodel.Run{
				runID: {ID: runID, OriginKind: model.RunOriginAPI, Title: "Dave Run", Status: "succeeded", StartedAt: now.Add(-2 * time.Minute), FinishedAt: now.Add(-2 * time.Minute)},
			},
		})

		svc.SetWorkspaceContentReader(fakeWorkspaceContentReader{
			fn: func(_ context.Context, _ *auth.Principal, targetURIs []string, targetToAccounts map[string][]string, _ string) ([]model.IdentityContentItem, error) {
				if !slices.Contains(targetURIs, sess2URI) {
					return nil, nil
				}
				return []model.IdentityContentItem{
					{
						Kind:           model.IdentityContentKindDocument,
						ResourceKey:    "doc_live_session",
						Title:          "Session Linked Doc",
						Path:           "/notes/dave.md",
						UpdatedAt:      now,
						ViaAccountURIs: slices.Clone(targetToAccounts[sess2URI]),
					},
				}, nil
			},
		})

		fake := &fakeIdentityChannelReader{
			sessionIDsFn: func(_ context.Context, req model.IdentitySessionIDsRequest) (model.IdentitySessionIDsResult, error) {
				if req.ChannelID == ch1.ID {
					return model.IdentitySessionIDsResult{
						SessionIDs: []string{"ses_backup_1"},
					}, nil
				}
				if req.BackupOnly {
					return model.IdentitySessionIDsResult{
						Coverage: model.IdentityChannelCoverage{Unbacked: true},
					}, nil
				}
				return model.IdentitySessionIDsResult{
					SessionIDs: []string{"ses_live_2"},
					Coverage:   model.IdentityChannelCoverage{Unbacked: true},
				}, nil
			},
			filesFn: func(_ context.Context, req model.IdentityFilesRequest) (model.IdentityFilesResult, error) {
				if req.ChannelID == ch1.ID {
					return model.IdentityFilesResult{
						Items: []model.IdentityContentItem{
							{
								Kind:             model.IdentityContentKindFile,
								ResourceKey:      "shared_key",
								Title:            "older-report.pdf",
								UpdatedAt:        now.Add(-5 * time.Minute),
								ViaAccountURIs:   []string{dave1URI},
								SourceMessageURI: uri.FormatMessageURI(string(ch1.ID), "ses_backup_1", "m_old"),
								FileURL:          "https://example.com/old.pdf",
								FileName:         "older-report.pdf",
								ChannelID:        ch1.ID,
							},
						},
					}, nil
				}
				return model.IdentityFilesResult{
					Items: []model.IdentityContentItem{
						{
							Kind:             model.IdentityContentKindFile,
							ResourceKey:      "shared_key",
							Title:            "newer-report.pdf",
							UpdatedAt:        now.Add(-30 * time.Second),
							ViaAccountURIs:   []string{dave2URI},
							SourceMessageURI: uri.FormatMessageURI(string(ch2.ID), "ses_live_2", "m_new"),
							FileURL:          "https://example.com/new.pdf",
							FileName:         "newer-report.pdf",
							ChannelID:        ch2.ID,
						},
					},
					Coverage: model.IdentityChannelCoverage{Unbacked: true},
				}, nil
			},
		}
		svc.SetChannelReader(fake)

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}

		expanded, err := svc.ExpandAuthorizedSessionURIs(ctx, admin, []string{dave1URI, dave2URI})
		if err != nil {
			t.Fatalf("ExpandAuthorizedSessionURIs: %v", err)
		}
		if !slices.Equal(expanded, []string{sess1URI}) {
			t.Fatalf("ExpandAuthorizedSessionURIs = %v, want [%s] (BackupOnly must skip unbacked ch2)", expanded, sess1URI)
		}
		for _, req := range fake.sessionIDReqs {
			if !req.BackupOnly {
				t.Fatalf("ExpandAuthorizedSessionURIs must always set BackupOnly=true, got %+v", req)
			}
		}

		fake.mu.Lock()
		fake.sessionIDReqs = nil
		fake.mu.Unlock()

		contentRes, err := svc.ListIdentityContent(ctx, admin, model.IdentityContentQuery{
			URI:   dave1URI,
			Scope: "all",
			Kind:  model.IdentityContentKindAll,
			Limit: 2,
		})
		if err != nil {
			t.Fatalf("ListIdentityContent: %v", err)
		}
		for _, req := range fake.sessionIDReqs {
			if req.BackupOnly {
				t.Fatalf("ListIdentityContent must set BackupOnly=false, got %+v", req)
			}
		}
		if contentRes.Counts.All != 4 || contentRes.Counts.Document != 1 || contentRes.Counts.Chat != 1 || contentRes.Counts.Run != 1 || contentRes.Counts.File != 1 {
			t.Fatalf("unexpected content counts: %+v", contentRes.Counts)
		}
		if !slices.Contains(contentRes.Coverage.UnbackedChannels, ch2.ID) || len(contentRes.Coverage.UnknownSessionBindings) != 0 {
			t.Fatalf("unexpected content coverage: %+v", contentRes.Coverage)
		}
		if !contentRes.HasMoreAfter || contentRes.AfterCursor == "" || len(contentRes.Items) != 2 {
			t.Fatalf("expected paginated content page 1, got len=%d hasMore=%v cursor=%q", len(contentRes.Items), contentRes.HasMoreAfter, contentRes.AfterCursor)
		}
		var mergedFile model.IdentityContentItem
		allContent, err := svc.ListIdentityContent(ctx, admin, model.IdentityContentQuery{URI: dave1URI, Scope: "all", Kind: model.IdentityContentKindFile, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(allContent.Items) != 1 {
			t.Fatalf("expected 1 deduplicated shared file, got %+v", allContent.Items)
		}
		mergedFile = allContent.Items[0]
		if mergedFile.FileName != "newer-report.pdf" || mergedFile.ChannelID != ch2.ID || len(mergedFile.ViaAccountURIs) != 2 {
			t.Fatalf("shared file dedup must preserve newest metadata and merge ViaAccountURIs, got %+v", mergedFile)
		}

		nonAdminNoWS := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_no_ws",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
		})
		nonAdminContent, err := svc.ListIdentityContent(ctx, nonAdminNoWS, model.IdentityContentQuery{
			URI:   dave1URI,
			Scope: "all",
			Kind:  model.IdentityContentKindAll,
			Limit: 10,
		})
		if err != nil {
			t.Fatalf("non-admin ListIdentityContent: %v", err)
		}
		if nonAdminContent.Counts.Chat != 0 || nonAdminContent.Counts.Run != 0 || nonAdminContent.Counts.Document != 0 || nonAdminContent.Counts.File != 1 {
			t.Fatalf("non-admin without workspace must see only authorized ch1 file, got counts=%+v", nonAdminContent.Counts)
		}
	})
}
