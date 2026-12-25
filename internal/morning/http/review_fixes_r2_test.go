package http

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestR2ReassignRetryAndRestoreIDAssignNewID(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)
		reqID := "ch_a3k9m2"

		inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f1","channelType":"fixture","accountID":"acct-1","selfID":"uid_alice","displayName":"Alice","avatarURL":"","requestedChannelID":"`+reqID+`"}`,
			http.StatusOK)

		if err := inst.store.SaveContact(t.Context(), model.Contact{ChannelID: base.ChannelID(reqID), ID: "c1", Name: "Client", DisplayName: "Client", SortName: "client"}); err != nil {
			t.Fatal(err)
		}
		oldURI := "morning://channels/" + reqID + "/contacts/c1"
		if _, err := inst.store.UpsertIdentityNote(t.Context(), oldURI, "history stays on old id", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f3","channelType":"fixture","accountID":"acct-2","selfID":"uid_bob","displayName":"Bob Conflict","avatarURL":"","requestedChannelID":"`+reqID+`"}`,
			http.StatusConflict)

		rawClaims := inst.request(t, http.MethodGet, "/api/v1/channel-claims?status=pending", inst.admin, "", http.StatusOK)
		var claimsEnv struct {
			Data ChannelOwnershipClaimsResp `json:"data"`
		}
		if err := json.Unmarshal(rawClaims, &claimsEnv); err != nil {
			t.Fatal(err)
		}
		if len(claimsEnv.Data.Items) != 1 || claimsEnv.Data.Items[0].Kind != model.ClaimKindAccountMismatch {
			t.Fatalf("expected 1 pending local account_mismatch claim, got %+v", claimsEnv.Data.Items)
		}
		claim := claimsEnv.Data.Items[0]

		rawRes := inst.request(t, http.MethodPost, "/api/v1/channel-claims/"+claim.ID+"/resolve", inst.admin,
			`{"action":"assign_new_id","revision":1}`, http.StatusOK)
		var resEnv struct {
			Data ChannelOwnershipClaimResp `json:"data"`
		}
		if err := json.Unmarshal(rawRes, &resEnv); err != nil {
			t.Fatal(err)
		}
		bobAssignedID := resEnv.Data.AssignedChannelID
		if bobAssignedID == "" || bobAssignedID == reqID {
			t.Fatalf("expected fresh assignedChannelID for conflicting adapter, got %q", bobAssignedID)
		}

		rawBobRetry := inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f3","channelType":"fixture","accountID":"acct-2","selfID":"uid_bob","displayName":"Bob Conflict","avatarURL":"","requestedChannelID":"`+reqID+`"}`,
			http.StatusOK)
		var bobRegEnv struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawBobRetry, &bobRegEnv); err != nil {
			t.Fatal(err)
		}
		if bobRegEnv.Data.ChannelID != bobAssignedID {
			t.Fatalf("conflicting adapter retry got %q, want assigned ID %q", bobRegEnv.Data.ChannelID, bobAssignedID)
		}

		rawReassigned := inst.request(t, http.MethodPost, "/api/v1/channels/"+reqID+"/reassign-id", inst.admin, "", http.StatusOK)
		var reassignEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(rawReassigned, &reassignEnv); err != nil {
			t.Fatal(err)
		}
		aliceNewID := reassignEnv.Data.ID
		if aliceNewID == reqID || len(aliceNewID) <= len(reqID) {
			t.Fatalf("expected longer reassigned ID, got %q", aliceNewID)
		}

		rawAliceRetry := inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f1","channelType":"fixture","accountID":"acct-1","selfID":"uid_alice","displayName":"Alice Reconnected","avatarURL":"","requestedChannelID":"`+reqID+`"}`,
			http.StatusOK)
		var aliceRegEnv struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawAliceRetry, &aliceRegEnv); err != nil {
			t.Fatal(err)
		}
		if aliceRegEnv.Data.ChannelID != aliceNewID {
			t.Fatalf("reassigned adapter reconnect resurrected old ID: got %q, want %q", aliceRegEnv.Data.ChannelID, aliceNewID)
		}

		allChs, err := inst.store.AllChannels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		aliceCount := 0
		for _, ch := range allChs {
			if ch.ID == base.ChannelID(reqID) {
				t.Fatalf("old reassigned ID %q must not be resurrected", reqID)
			}
			if ch.Finger == "f1" {
				aliceCount++
			}
		}
		if aliceCount != 1 {
			t.Fatalf("expected exactly 1 row for reassigned endpoint, got %d", aliceCount)
		}
		if _, err := inst.store.ChannelTombstone(t.Context(), base.ChannelID(reqID)); err != nil {
			t.Fatalf("tombstone for %q must remain intact after reassigned reconnect: %v", reqID, err)
		}
		ident, err := inst.store.Identity(t.Context(), oldURI)
		if err != nil || ident.Note != "history stays on old id" {
			t.Fatalf("historical note must remain on %q: ident=%+v err=%v", reqID, ident, err)
		}
	})
}

type r2LinkedSource struct {
	linkedSource
	account     string
	reqID       base.ChannelID
	channelType string
	selfID      string
	displayName string
}

func (s r2LinkedSource) Info(context.Context) (model.Channel, error) {
	chType := s.channelType
	if chType == "" {
		chType = "link-fixture"
	}
	return model.Channel{
		RequestedChannelID: s.reqID,
		ChannelType:        chType,
		AccountID:          s.account,
		SelfID:             s.selfID,
		DisplayName:        s.displayName,
	}, nil
}

func TestR2EmptyReplacementAndMatchedIntersection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		ch1ID := base.ChannelID("ch_r2m10a")
		ch2ID := base.ChannelID("ch_r2m10b")
		ch3ID := base.ChannelID("ch_r2m10c")

		_ = channeltest.Connect(t, b.channels, r2LinkedSource{
			account: "acct-1", reqID: ch1ID, selfID: "uid_alice", displayName: "Alice",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })
		_ = channeltest.Connect(t, b.channels, r2LinkedSource{
			account: "acct-2", reqID: ch2ID, selfID: "uid_bob", displayName: "Bob",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })

		keyB := allReadKey(t, b)
		remoteB := a.add(t, b, keyB.Key)
		awaitRemoteChannel(t, a, ch1ID, true)
		awaitRemoteChannel(t, a, ch2ID, true)

		addr := b.server.Listener.Addr().String()
		b.stop()

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		keyB2 := allReadKey(t, b2)

		rawEmpty := a.request(t, http.MethodPost, "/api/v1/remotes", a.admin, `{"url":"`+b2.server.URL+`","key":"`+keyB2.Key+`"}`, http.StatusConflict)
		var emptyEnv struct {
			Data struct {
				Candidate model.RemoteIdentityCandidate `json:"candidate"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawEmpty, &emptyEnv); err != nil {
			t.Fatal(err)
		}
		if emptyEnv.Data.Candidate.PreviousMorningID != base.MorningID(remoteB.ID) || len(emptyEnv.Data.Candidate.MatchedChannels) != 0 {
			t.Fatalf("empty replacement device must return 0 matchedChannels, got %+v", emptyEnv.Data.Candidate.MatchedChannels)
		}

		_ = channeltest.Connect(t, b2.channels, r2LinkedSource{
			account: "acct-1", reqID: ch1ID, selfID: "uid_alice", displayName: "Alice New",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })
		_ = channeltest.Connect(t, b2.channels, r2LinkedSource{
			account: "acct-2", reqID: ch2ID, selfID: "uid_mallory", displayName: "Mallory",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })
		_ = channeltest.Connect(t, b2.channels, r2LinkedSource{
			account: "acct-3", reqID: ch3ID, selfID: "uid_extra", displayName: "Extra",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })

		rawMatched := a.request(t, http.MethodPost, "/api/v1/remotes", a.admin, `{"url":"`+b2.server.URL+`","key":"`+keyB2.Key+`"}`, http.StatusConflict)
		var matchedEnv struct {
			Data struct {
				Candidate model.RemoteIdentityCandidate `json:"candidate"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawMatched, &matchedEnv); err != nil {
			t.Fatal(err)
		}
		matched := matchedEnv.Data.Candidate.MatchedChannels
		if len(matched) != 2 {
			t.Fatalf("expected 2 real matched channels (excluding extra ch3), got %+v", matched)
		}
		if matched[0].ChannelID != ch1ID || matched[0].AccountMatch != "matched" {
			t.Fatalf("expected ch1 matched, got %+v", matched[0])
		}
		if matched[1].ChannelID != ch2ID || matched[1].AccountMatch != "account_mismatch" {
			t.Fatalf("expected ch2 account_mismatch, got %+v", matched[1])
		}
	})
}

func TestR2ProviderAckOnInboundConnection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		chKeep := base.ChannelID("ch_m12k12")
		chTake := base.ChannelID("ch_m12t23")

		oldOwner := base.NewMorningID()
		if err := a.store.SaveRemote(t.Context(), model.Morning{ID: oldOwner, Name: "OldOwner", DirectLink: false}, false); err != nil {
			t.Fatal(err)
		}
		if _, err := a.store.SaveRemoteChannelsV2(t.Context(), oldOwner, []model.RemoteChannel{
			{Channel: model.Channel{ID: chKeep, MorningID: oldOwner, ChannelType: "link-fixture", AccountID: "a-keep", SelfID: "uid_k", Name: "keep-ch"}, MorningName: "OldOwner"},
			{Channel: model.Channel{ID: chTake, MorningID: oldOwner, ChannelType: "link-fixture", AccountID: "a-take", SelfID: "uid_t", Name: "take-ch"}, MorningName: "OldOwner"},
		}, nil); err != nil {
			t.Fatal(err)
		}

		_ = channeltest.Connect(t, b.channels, r2LinkedSource{
			account: "b-keep", reqID: chKeep, selfID: "uid_k", displayName: "Keep",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })
		_ = channeltest.Connect(t, b.channels, r2LinkedSource{
			account: "b-take", reqID: chTake, selfID: "uid_t", displayName: "Take",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })

		keyB := allReadKey(t, b)
		a.add(t, b, keyB.Key)
		aMorning, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		aID := string(aMorning.ID)

		awaitProviderAck := func(chID base.ChannelID, want string) {
			t.Helper()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				row := remoteRow(b.list(t), aID)
				if row.InboundConnected && row.SharedChannelStatuses[string(chID)] == want {
					return
				}
				time.Sleep(25 * time.Millisecond)
			}
			t.Fatalf("provider B did not see inbound ACK %s=%q; row=%+v", chID, want, remoteRow(b.list(t), aID))
		}

		awaitProviderAck(chKeep, model.LinkChannelStatusPending)
		awaitProviderAck(chTake, model.LinkChannelStatusPending)

		rawClaims := a.request(t, http.MethodGet, "/api/v1/channel-claims?status=pending", a.admin, "", http.StatusOK)
		var claimsEnv struct {
			Data ChannelOwnershipClaimsResp `json:"data"`
		}
		if err := json.Unmarshal(rawClaims, &claimsEnv); err != nil {
			t.Fatal(err)
		}
		byCh := map[string]ChannelOwnershipClaimResp{}
		for _, cl := range claimsEnv.Data.Items {
			byCh[cl.ChannelID] = cl
		}
		if _, ok := byCh[string(chKeep)]; !ok {
			t.Fatalf("missing pending claim for %s: %+v", chKeep, claimsEnv.Data.Items)
		}
		if _, ok := byCh[string(chTake)]; !ok {
			t.Fatalf("missing pending claim for %s: %+v", chTake, claimsEnv.Data.Items)
		}

		a.request(t, http.MethodPost, "/api/v1/channel-claims/"+byCh[string(chKeep)].ID+"/resolve", a.admin,
			`{"action":"keep","revision":1}`, http.StatusOK)
		a.request(t, http.MethodPost, "/api/v1/channel-claims/"+byCh[string(chTake)].ID+"/resolve", a.admin,
			`{"action":"take_over","revision":1}`, http.StatusOK)

		awaitProviderAck(chKeep, model.LinkChannelStatusRefused)
		awaitProviderAck(chTake, model.LinkChannelStatusAccepted)
	})
}

func TestR3RemoteAssignedID(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)
		reqID := base.ChannelID("ch_aaaaa2")
		remoteOwner := base.NewMorningID()
		if err := inst.store.SaveRemote(t.Context(), model.Morning{ID: remoteOwner, Name: "RemotePeer", DirectLink: true, Enabled: true, URL: "http://127.0.0.1:9"}, true); err != nil {
			t.Fatal(err)
		}
		if _, err := inst.store.SaveRemoteChannelsV2(t.Context(), remoteOwner, []model.RemoteChannel{{
			Channel:     model.Channel{ID: reqID, MorningID: remoteOwner, ChannelType: "fixture", AccountID: "remote-acct", SelfID: "uid_remote", Name: "remote-ch"},
			MorningName: "RemotePeer",
			Online:      true,
		}}, nil); err != nil {
			t.Fatal(err)
		}

		localBody := `{"protocolVersion":1,"finger":"f-local-r3","channelType":"fixture","accountID":"local-acct","selfID":"uid_local","displayName":"Local Adapter","avatarURL":"","requestedChannelID":"` + string(reqID) + `"}`
		inst.request(t, http.MethodPost, "/api/channel", inst.admin, localBody, http.StatusConflict)

		rawClaims := inst.request(t, http.MethodGet, "/api/v1/channel-claims?status=pending", inst.admin, "", http.StatusOK)
		var claimsEnv struct {
			Data ChannelOwnershipClaimsResp `json:"data"`
		}
		if err := json.Unmarshal(rawClaims, &claimsEnv); err != nil {
			t.Fatal(err)
		}
		if len(claimsEnv.Data.Items) != 1 || claimsEnv.Data.Items[0].ChannelID != string(reqID) || claimsEnv.Data.Items[0].Kind != model.ClaimKindAccountMismatch {
			t.Fatalf("expected 1 pending remote-vs-local account_mismatch claim, got %+v", claimsEnv.Data.Items)
		}

		rawRes := inst.request(t, http.MethodPost, "/api/v1/channel-claims/"+claimsEnv.Data.Items[0].ID+"/resolve", inst.admin,
			`{"action":"assign_new_id","revision":1}`, http.StatusOK)
		var resEnv struct {
			Data ChannelOwnershipClaimResp `json:"data"`
		}
		if err := json.Unmarshal(rawRes, &resEnv); err != nil {
			t.Fatal(err)
		}
		assignedID := resEnv.Data.AssignedChannelID
		if assignedID == "" || assignedID == string(reqID) {
			t.Fatalf("expected fresh assignedChannelID, got %q", assignedID)
		}

		rawRetry := inst.request(t, http.MethodPost, "/api/channel", inst.admin, localBody, http.StatusOK)
		var retryEnv struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawRetry, &retryEnv); err != nil {
			t.Fatal(err)
		}
		if retryEnv.Data.ChannelID != assignedID {
			t.Fatalf("retried local adapter got %q, want assigned ID %q", retryEnv.Data.ChannelID, assignedID)
		}

		remoteRow, err := inst.store.Channel(t.Context(), string(reqID))
		if err != nil || remoteRow.MorningID != remoteOwner || remoteRow.SelfID != "uid_remote" {
			t.Fatalf("original remote channel must remain untouched: row=%+v err=%v", remoteRow, err)
		}
	})
}

func TestR3ReplacementPagination(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		matchID := base.ChannelID("ch_zzz9m2")

		_ = channeltest.Connect(t, b.channels, r2LinkedSource{
			account: "acct-match", reqID: matchID, selfID: "uid_alice", displayName: "Alice Page2",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })

		keyB := allReadKey(t, b)
		remoteB := a.add(t, b, keyB.Key)
		awaitRemoteChannel(t, a, matchID, true)
		awaitLink(t, func() bool {
			raw := a.request(t, http.MethodGet, "/api/v1/remotes/"+remoteB.ID+"/channels", a.admin, "", http.StatusOK)
			var env struct {
				Data RemoteChannelsResp `json:"data"`
			}
			return json.Unmarshal(raw, &env) == nil && len(env.Data.Items) == 1 && env.Data.Items[0].ChannelID == string(matchID)
		})

		addr := b.server.Listener.Addr().String()
		b.stop()

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		keyB2 := b2.admin

		b2Local, err := b2.store.EnsureMorning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		const pageOneFill = 500
		fillRows := make([]model.Channel, 0, pageOneFill)
		for i := range pageOneFill {
			fillRows = append(fillRows, model.Channel{
				ID:          base.ChannelID(fmt.Sprintf("ch_00%03d", i)),
				MorningID:   b2Local.ID,
				ChannelType: "link-fixture",
				AccountID:   fmt.Sprintf("fill-%03d", i),
				Name:        fmt.Sprintf("fill-%03d", i),
			})
		}
		if err := hB2.Write().CreateInBatches(fillRows, 200).Error; err != nil {
			t.Fatal(err)
		}
		_ = channeltest.Connect(t, b2.channels, r2LinkedSource{
			account: "acct-match", reqID: matchID, selfID: "uid_alice", displayName: "Alice Page2 Restored",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })

		rawPage1 := b2.request(t, http.MethodGet, "/api/v1/channels?limit=500", keyB2, "", http.StatusOK)
		var page1Env struct {
			Data ChannelsResp `json:"data"`
		}
		if err := json.Unmarshal(rawPage1, &page1Env); err != nil {
			t.Fatal(err)
		}
		if len(page1Env.Data.Items) != 500 || !page1Env.Data.Pagination.HasMoreAfter || page1Env.Data.Pagination.AfterCursor == nil {
			t.Fatalf("expected full page 1 with has_more_after=true, got items=%d pagination=%+v", len(page1Env.Data.Items), page1Env.Data.Pagination)
		}
		for _, it := range page1Env.Data.Items {
			if it.ID == string(matchID) {
				t.Fatalf("expected %s on page 2, found on page 1", matchID)
			}
		}

		raw409 := a.request(t, http.MethodPost, "/api/v1/remotes", a.admin, `{"url":"`+b2.server.URL+`","key":"`+keyB2+`"}`, http.StatusConflict)
		var errEnv struct {
			Data struct {
				Candidate model.RemoteIdentityCandidate `json:"candidate"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw409, &errEnv); err != nil {
			t.Fatal(err)
		}
		if errEnv.Data.Candidate.PreviousMorningID != base.MorningID(remoteB.ID) {
			t.Fatalf("unexpected candidate: %+v", errEnv.Data.Candidate)
		}
		matched := errEnv.Data.Candidate.MatchedChannels
		if len(matched) != 1 || matched[0].ChannelID != matchID || matched[0].AccountMatch != "matched" {
			t.Fatalf("page 2 matched channel missing from replacement candidate: %+v", matched)
		}
	})
}

func TestR3FreeRequestedID(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)

		raw1 := inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"install-0","channelType":"fixture","accountID":"endpoint-0","selfID":"uid_alice","displayName":"Alice 0","avatarURL":"","requestedChannelID":"ch_aaaaa2"}`,
			http.StatusOK)
		var env1 struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw1, &env1); err != nil {
			t.Fatal(err)
		}
		if env1.Data.ChannelID != "ch_aaaaa2" {
			t.Fatalf("first adapter got %q, want ch_aaaaa2", env1.Data.ChannelID)
		}

		raw2 := inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"install-1","channelType":"fixture","accountID":"endpoint-1","selfID":"uid_alice","displayName":"Alice 1","avatarURL":"","requestedChannelID":"ch_bbbbb2"}`,
			http.StatusOK)
		var env2 struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw2, &env2); err != nil {
			t.Fatal(err)
		}
		if env2.Data.ChannelID != "ch_bbbbb2" {
			t.Fatalf("second adapter with free requestedChannelID got %q, want ch_bbbbb2", env2.Data.ChannelID)
		}

		chA, err := inst.store.Channel(t.Context(), "ch_aaaaa2")
		if err != nil {
			t.Fatal(err)
		}
		chB, err := inst.store.Channel(t.Context(), "ch_bbbbb2")
		if err != nil {
			t.Fatal(err)
		}
		if chA.AccountID != "endpoint-0" || chA.Finger != "install-0" {
			t.Fatalf("first endpoint was overwritten by second adapter: %+v", chA)
		}
		if chB.AccountID != "endpoint-1" || chB.Finger != "install-1" {
			t.Fatalf("second endpoint metadata mismatch: %+v", chB)
		}
	})
}

func TestR4AssignedBeforeRemoval(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)
		reqID := base.ChannelID("ch_aaaaa2")
		remoteOwner := base.NewMorningID()
		if err := inst.store.SaveRemote(t.Context(), model.Morning{ID: remoteOwner, Name: "RemotePeerR4", DirectLink: true, Enabled: true, URL: "http://127.0.0.1:9"}, true); err != nil {
			t.Fatal(err)
		}
		if _, err := inst.store.SaveRemoteChannelsV2(t.Context(), remoteOwner, []model.RemoteChannel{{
			Channel:     model.Channel{ID: reqID, MorningID: remoteOwner, ChannelType: "fixture", AccountID: "remote-acct", SelfID: "uid_remote", Name: "remote-ch"},
			MorningName: "RemotePeerR4",
			Online:      true,
		}}, nil); err != nil {
			t.Fatal(err)
		}

		localBody := `{"protocolVersion":1,"finger":"f-r4-assign","channelType":"fixture","accountID":"local-acct","selfID":"uid_local","displayName":"Local Adapter","avatarURL":"","requestedChannelID":"` + string(reqID) + `"}`
		inst.request(t, http.MethodPost, "/api/channel", inst.admin, localBody, http.StatusConflict)

		rawClaims := inst.request(t, http.MethodGet, "/api/v1/channel-claims?status=pending", inst.admin, "", http.StatusOK)
		var claimsEnv struct {
			Data ChannelOwnershipClaimsResp `json:"data"`
		}
		if err := json.Unmarshal(rawClaims, &claimsEnv); err != nil {
			t.Fatal(err)
		}
		if len(claimsEnv.Data.Items) != 1 {
			t.Fatalf("expected 1 pending claim, got %+v", claimsEnv.Data.Items)
		}

		rawRes := inst.request(t, http.MethodPost, "/api/v1/channel-claims/"+claimsEnv.Data.Items[0].ID+"/resolve", inst.admin,
			`{"action":"assign_new_id","revision":1}`, http.StatusOK)
		var resEnv struct {
			Data ChannelOwnershipClaimResp `json:"data"`
		}
		if err := json.Unmarshal(rawRes, &resEnv); err != nil {
			t.Fatal(err)
		}
		assignedID := resEnv.Data.AssignedChannelID
		if assignedID == "" || assignedID == string(reqID) {
			t.Fatalf("expected fresh assignedChannelID, got %q", assignedID)
		}

		inst.request(t, http.MethodDelete, "/api/v1/remotes/"+string(remoteOwner)+"?mode=standard", inst.admin, "", http.StatusOK)
		if _, err := inst.store.Channel(t.Context(), string(reqID)); err == nil {
			t.Fatalf("expected remote channel %q to be removed before retry", reqID)
		}

		rawRetry := inst.request(t, http.MethodPost, "/api/channel", inst.admin, localBody, http.StatusOK)
		var retryEnv struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawRetry, &retryEnv); err != nil {
			t.Fatal(err)
		}
		if retryEnv.Data.ChannelID != assignedID {
			t.Fatalf("retry after remote removal resurrected old ID: got %q, want %q", retryEnv.Data.ChannelID, assignedID)
		}

		allChs, err := inst.store.AllChannels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var fingerIDs []string
		for _, ch := range allChs {
			if ch.Finger == "f-r4-assign" {
				fingerIDs = append(fingerIDs, string(ch.ID))
			}
		}
		if len(fingerIDs) != 1 || fingerIDs[0] != assignedID {
			t.Fatalf("expected single channel %q for finger, got %v", assignedID, fingerIDs)
		}
		if _, err := inst.store.ChannelTombstone(t.Context(), reqID); err != nil {
			t.Fatalf("removed remote tombstone for %q must remain intact: %v", reqID, err)
		}

		rawReassign := inst.request(t, http.MethodPost, "/api/v1/channels/"+assignedID+"/reassign-id", inst.admin, "", http.StatusOK)
		var reassignEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(rawReassign, &reassignEnv); err != nil {
			t.Fatal(err)
		}
		thirdID := reassignEnv.Data.ID
		rawRetry2 := inst.request(t, http.MethodPost, "/api/channel", inst.admin, localBody, http.StatusOK)
		var retryEnv2 struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawRetry2, &retryEnv2); err != nil {
			t.Fatal(err)
		}
		if retryEnv2.Data.ChannelID != thirdID {
			t.Fatalf("retry after assign_new_id + reassign-id got %q, want %q", retryEnv2.Data.ChannelID, thirdID)
		}
	})
}

func TestR4TwoOfflineReassignments(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)
		idA := "ch_a3k9m2"

		regBody := `{"protocolVersion":1,"finger":"f-r4-chain","channelType":"fixture","accountID":"acct-chain","selfID":"uid_alice","displayName":"Alice","avatarURL":"","requestedChannelID":"` + idA + `"}`
		inst.request(t, http.MethodPost, "/api/channel", inst.admin, regBody, http.StatusOK)

		if err := inst.store.SaveContact(t.Context(), model.Contact{ChannelID: base.ChannelID(idA), ID: "c1", Name: "Client", DisplayName: "Client", SortName: "client"}); err != nil {
			t.Fatal(err)
		}
		oldURI := "morning://channels/" + idA + "/contacts/c1"
		if _, err := inst.store.UpsertIdentityNote(t.Context(), oldURI, "history stays on A", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		rawB := inst.request(t, http.MethodPost, "/api/v1/channels/"+idA+"/reassign-id", inst.admin, "", http.StatusOK)
		var envB struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(rawB, &envB); err != nil {
			t.Fatal(err)
		}
		idB := envB.Data.ID
		if idB == "" || idB == idA {
			t.Fatalf("unexpected first reassigned ID: %q", idB)
		}

		rawC := inst.request(t, http.MethodPost, "/api/v1/channels/"+idB+"/reassign-id", inst.admin, "", http.StatusOK)
		var envC struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(rawC, &envC); err != nil {
			t.Fatal(err)
		}
		idC := envC.Data.ID
		if idC == "" || idC == idB || idC == idA {
			t.Fatalf("unexpected second reassigned ID: %q", idC)
		}

		rawRetry := inst.request(t, http.MethodPost, "/api/channel", inst.admin, regBody, http.StatusOK)
		var retryEnv struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawRetry, &retryEnv); err != nil {
			t.Fatal(err)
		}
		if retryEnv.Data.ChannelID != idC {
			t.Fatalf("retry with persisted A after A->B->C got %q, want %q", retryEnv.Data.ChannelID, idC)
		}

		allChs, err := inst.store.AllChannels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var fingerIDs []string
		for _, ch := range allChs {
			if ch.Finger == "f-r4-chain" {
				fingerIDs = append(fingerIDs, string(ch.ID))
			}
		}
		if len(fingerIDs) != 1 || fingerIDs[0] != idC {
			t.Fatalf("expected single channel %q for finger, got %v", idC, fingerIDs)
		}
		if _, err := inst.store.ChannelTombstone(t.Context(), base.ChannelID(idA)); err != nil {
			t.Fatalf("tombstone for %q must remain intact after A->B->C reconnect: %v", idA, err)
		}
		ident, err := inst.store.Identity(t.Context(), oldURI)
		if err != nil || ident.Note != "history stays on A" {
			t.Fatalf("historical note on %q must remain intact: ident=%+v err=%v", idA, ident, err)
		}
	})
}

func TestR5MovedOriginalAfterAssignment(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		idA := base.ChannelID("ch_aaaaa2")

		_ = channeltest.Connect(t, b.channels, r2LinkedSource{
			account: "default", reqID: idA, channelType: "fixture", selfID: "uid_remote", displayName: "Remote Original",
		}, func(_ context.Context, row model.Channel) (model.Channel, error) { return row, nil })

		keyB := allReadKey(t, b)
		remoteB := a.add(t, b, keyB.Key)
		awaitRemoteChannel(t, a, idA, true)

		localApplicantBody := `{"protocolVersion":1,"finger":"f-r4-assign","channelType":"fixture","accountID":"default","selfID":"uid_local","displayName":"Local Applicant","avatarURL":"","requestedChannelID":"` + string(idA) + `"}`
		a.request(t, http.MethodPost, "/api/channel", a.admin, localApplicantBody, http.StatusConflict)

		rawClaims := a.request(t, http.MethodGet, "/api/v1/channel-claims?status=pending", a.admin, "", http.StatusOK)
		var claimsEnv struct {
			Data ChannelOwnershipClaimsResp `json:"data"`
		}
		if err := json.Unmarshal(rawClaims, &claimsEnv); err != nil {
			t.Fatal(err)
		}
		if len(claimsEnv.Data.Items) != 1 {
			t.Fatalf("expected 1 pending claim, got %+v", claimsEnv.Data.Items)
		}
		rawRes := a.request(t, http.MethodPost, "/api/v1/channel-claims/"+claimsEnv.Data.Items[0].ID+"/resolve", a.admin,
			`{"action":"assign_new_id","revision":1}`, http.StatusOK)
		var resEnv struct {
			Data ChannelOwnershipClaimResp `json:"data"`
		}
		if err := json.Unmarshal(rawRes, &resEnv); err != nil {
			t.Fatal(err)
		}
		idB := resEnv.Data.AssignedChannelID
		if idB == "" || idB == string(idA) {
			t.Fatalf("expected fresh assignedChannelID B, got %q", idB)
		}

		a.request(t, http.MethodDelete, "/api/v1/remotes/"+remoteB.ID+"?mode=standard", a.admin, "", http.StatusOK)
		if _, err := a.store.Channel(t.Context(), string(idA)); err == nil {
			t.Fatalf("expected remote channel %q removed before original moves local", idA)
		}

		movedRemoteBody := `{"protocolVersion":1,"finger":"fixture","channelType":"fixture","accountID":"default","selfID":"uid_remote","displayName":"Moved Original","avatarURL":"","requestedChannelID":"` + string(idA) + `"}`
		rawMoved := a.request(t, http.MethodPost, "/api/channel", a.admin, movedRemoteBody, http.StatusOK)
		var movedEnv struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawMoved, &movedEnv); err != nil {
			t.Fatal(err)
		}
		if movedEnv.Data.ChannelID != string(idA) {
			t.Fatalf("moved original adapter got %q, want original ID %q", movedEnv.Data.ChannelID, idA)
		}

		chB, err := a.store.Channel(t.Context(), idB)
		if err != nil {
			t.Fatal(err)
		}
		if chB.SelfID != "uid_local" || chB.Finger != "f-r4-assign" {
			t.Fatalf("assigned local channel B was overwritten by moved remote adapter: %+v", chB)
		}

		chA, err := a.store.Channel(t.Context(), string(idA))
		if err != nil {
			t.Fatal(err)
		}
		if chA.SelfID != "uid_remote" || chA.Finger != "fixture" {
			t.Fatalf("restored channel A metadata mismatch: %+v", chA)
		}

		rawApplicantRetry := a.request(t, http.MethodPost, "/api/channel", a.admin, localApplicantBody, http.StatusOK)
		var applicantEnv struct {
			Data struct {
				ChannelID string `json:"channelID"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawApplicantRetry, &applicantEnv); err != nil {
			t.Fatal(err)
		}
		if applicantEnv.Data.ChannelID != idB {
			t.Fatalf("local applicant retry got %q, want assigned ID %q", applicantEnv.Data.ChannelID, idB)
		}
	})
}
