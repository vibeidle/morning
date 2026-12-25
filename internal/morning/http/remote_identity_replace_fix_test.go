package http

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func postReplacePreview(t *testing.T, inst *linkInstance, ref, body string) RemoteIdentityCandidateResp {
	t.Helper()
	raw := inst.request(t, http.MethodPost, "/api/v1/remotes/"+ref+"/replace-preview", inst.admin, body, http.StatusOK)
	var env struct {
		Data RemoteIdentityCandidateResp `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal replace-preview: %v (raw=%s)", err, raw)
	}
	return env.Data
}

func attachLinkedSourceWithSelfID(t *testing.T, inst *linkInstance, h *database.Handle, account, selfID string) model.Channel {
	t.Helper()
	var ch model.Channel
	_ = channeltest.Connect(t, inst.channels, linkedSource{account: account}, func(ctx context.Context, row model.Channel) (model.Channel, error) {
		if selfID != "" {
			if err := h.Write().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", row.ID).Update("self_id", selfID).Error; err != nil {
				return row, err
			}
			row.SelfID = selfID
		}
		ch = row
		return row, nil
	})
	if selfID != "" {
		if err := h.Write().Model(&model.Channel{}).Where("id = ?", ch.ID).Update("self_id", selfID).Error; err != nil {
			t.Fatal(err)
		}
		ch.SelfID = selfID
	}
	return ch
}

// TestCase1ReplacePreviewProbeStatesAndDefaultChecked covers SPEC v2 §4.2 Case 1, S1, S2:
//   - 0 channels on new device -> keyValid=true, probeStatus="ok", defaultChecked=false;
//   - invalid key -> keyValid=false, probeStatus="auth_failed", defaultChecked=false;
//   - restricted key (no visible channels) -> keyValid=true, probeStatus="ok", defaultChecked=false;
//   - likelyReplacedBy match -> defaultChecked=true ONLY for ownedByPrevious && unmatched && single match;
//   - account_mismatch & type_mismatch same-ID channels -> enter cleanableChannels with defaultChecked=false;
//   - side-effect-free probe does not create any peer row on the new device;
//   - identityUnchanged=true when probing the unchanged peer;
//   - unified 409 candidate matches replace-preview shape.
func TestCase1ReplacePreviewProbeStatesAndDefaultChecked(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		hB1 := databasetest.Open(t, h.Backend())
		a := newLinkInstance(t, h)
		b1 := newLinkInstance(t, hB1)
		chOld1 := attachLinkedSourceWithSelfID(t, b1, hB1, "acct-1", "dc_same_1")
		chOld2 := attachLinkedSourceWithSelfID(t, b1, hB1, "acct-2", "dc_same_2")
		keyB1 := allReadKey(t, b1)
		remoteB1 := a.add(t, b1, keyB1.Key)
		awaitRemoteChannel(t, a, chOld1.ID, true)
		awaitRemoteChannel(t, a, chOld2.ID, true)

		if err := h.Write().Model(&model.Channel{}).Where("id = ?", chOld1.ID).Updates(map[string]any{
			"alias":   "work-discord",
			"comment": "local note",
			"self_id": "dc_same_1",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Model(&model.Channel{}).Where("id = ?", chOld2.ID).Update("self_id", "dc_same_2").Error; err != nil {
			t.Fatal(err)
		}
		if err := a.store.SaveContact(t.Context(), model.Contact{ChannelID: chOld1.ID, ID: "c1", Name: "Alice", DisplayName: "Alice", SortName: "alice"}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.store.UpsertIdentityNote(t.Context(), "morning://channels/"+string(chOld1.ID)+"/contacts/c1", "VIP", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		rulesJSON := mustJSON(t, []model.SessionRules{{ChannelID: chOld1.ID}})
		emptyJSON := mustJSON(t, []any{})
		emptySenders := mustJSON(t, model.SenderSelection{})
		actionJSON := mustJSON(t, map[string]any{"kind": "agent", "prompt": "hi"})
		if err := a.store.CreateAutomation(t.Context(), &model.Automation{
			ID:             base.NewTaskID(),
			Subject:        "admin",
			Name:           "Auto1",
			Trigger:        "message",
			Enabled:        true,
			Senders:        emptySenders,
			SessionRules:   rulesJSON,
			MessageFilters: emptyJSON,
			Action:         actionJSON,
		}); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Webhook{
			ID:       base.NewWebhookID(),
			URL:      "http://127.0.0.1:9/hook",
			Secret:   "whsec_synthetic",
			Status:   "enabled",
			Scope:    mustJSON(t, model.WebhookScope{Channels: []model.SessionRules{{ChannelID: chOld1.ID}}}),
			Events:   sqltype.StringList{"message.created"},
			Metadata: mustJSON(t, map[string]any{}),
		}).Error; err != nil {
			t.Fatal(err)
		}

		unchanged := postReplacePreview(t, a, remoteB1.ID, "")
		if !unchanged.IdentityUnchanged || !unchanged.KeyValid || unchanged.ProbeStatus != model.ReplaceProbeStatusOK || unchanged.NewMorningID != remoteB1.ID {
			t.Fatalf("expected identityUnchanged preview, got %+v", unchanged)
		}

		addr := b1.server.Listener.Addr().String()
		b1.stop()

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		b2Morning, err := b2.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		authFailed := postReplacePreview(t, a, remoteB1.ID, "")
		if authFailed.IdentityUnchanged || authFailed.KeyValid || authFailed.ProbeStatus != model.ReplaceProbeStatusAuthFailed {
			t.Fatalf("expected auth_failed preview, got %+v", authFailed)
		}
		if authFailed.NewMorningID != string(b2Morning.ID) || len(authFailed.CleanableChannels) != 2 {
			t.Fatalf("unexpected auth_failed candidate: %+v", authFailed)
		}
		for _, ch := range authFailed.CleanableChannels {
			if ch.DefaultChecked {
				t.Fatalf("auth_failed must never default-check channel: %+v", ch)
			}
		}

		b2Remotes, err := b2.store.DirectLinkMornings(t.Context())
		if err != nil || len(b2Remotes) != 0 {
			t.Fatalf("replace-preview created peer rows on B2: %+v, err=%v", b2Remotes, err)
		}

		zeroCh := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+b2.admin+`"}`)
		if !zeroCh.KeyValid || zeroCh.ProbeStatus != model.ReplaceProbeStatusOK || len(zeroCh.MatchedChannels) != 0 {
			t.Fatalf("expected 0-channel ok preview, got %+v", zeroCh)
		}
		if len(zeroCh.CleanableChannels) != 2 {
			t.Fatalf("expected 2 cleanable channels, got %+v", zeroCh.CleanableChannels)
		}
		for _, ch := range zeroCh.CleanableChannels {
			if ch.DefaultChecked || ch.LikelyReplacedBy != nil {
				t.Fatalf("0-channel preview must never default-check or match replacement: %+v", ch)
			}
			if ch.ChannelID == string(chOld1.ID) {
				if !ch.HasLocalAliasOrComment || ch.ContactsCount != 1 || ch.ArchivedCount != 1 || ch.AutomationsCount != 1 || ch.WebhooksCount != 1 {
					t.Fatalf("missing S1 metadata/counts on chOld1: %+v", ch)
				}
			}
		}

		restrictedKey, err := b2.keys.Create(t.Context(), &model.APIKey{Name: "restricted"})
		if err != nil {
			t.Fatal(err)
		}
		restrictedPrev := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+restrictedKey.Key+`"}`)
		if !restrictedPrev.KeyValid || restrictedPrev.ProbeStatus != model.ReplaceProbeStatusOK {
			t.Fatalf("expected restricted key preview keyValid=true ok, got %+v", restrictedPrev)
		}
		for _, ch := range restrictedPrev.CleanableChannels {
			if ch.DefaultChecked {
				t.Fatalf("restricted key preview must never default-check: %+v", ch)
			}
		}

		chNew1 := attachLinkedSourceWithSelfID(t, b2, hB2, "acct-1-reinstalled", "dc_same_1")
		if err := hB2.Write().Create(&model.Channel{
			ID:          chOld2.ID,
			MorningID:   b2Morning.ID,
			ChannelType: chOld2.ChannelType,
			AccountID:   "acct-2-other",
			SelfID:      "dc_different_user",
			Name:        "OtherUser",
		}).Error; err != nil {
			t.Fatal(err)
		}

		matchedPrev := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+b2.admin+`"}`)
		if !matchedPrev.KeyValid || matchedPrev.ProbeStatus != model.ReplaceProbeStatusOK {
			t.Fatalf("matched preview failed: %+v", matchedPrev)
		}
		if len(matchedPrev.MatchedChannels) != 1 || matchedPrev.MatchedChannels[0].ChannelID != string(chOld2.ID) || matchedPrev.MatchedChannels[0].AccountMatch != model.CleanableReasonAccountMismatch {
			t.Fatalf("expected chOld2 in matchedChannels with account_mismatch, got %+v", matchedPrev.MatchedChannels)
		}
		byID := make(map[string]RemoteIdentityCleanableChannelResp)
		for _, c := range matchedPrev.CleanableChannels {
			byID[c.ChannelID] = c
		}
		c1, ok1 := byID[string(chOld1.ID)]
		c2, ok2 := byID[string(chOld2.ID)]
		if !ok1 || !ok2 {
			t.Fatalf("expected both chOld1 and account_mismatch chOld2 in cleanableChannels: %+v", matchedPrev.CleanableChannels)
		}
		if !c1.DefaultChecked || c1.CleanableReason != model.CleanableReasonUnmatched || c1.LikelyReplacedBy == nil || c1.LikelyReplacedBy.ChannelID != string(chNew1.ID) {
			t.Fatalf("chOld1 should be defaultChecked with likelyReplacedBy=%s, got %+v", chNew1.ID, c1)
		}
		if c2.DefaultChecked || c2.CleanableReason != model.CleanableReasonAccountMismatch {
			t.Fatalf("account_mismatch chOld2 must be cleanable with defaultChecked=false, got %+v", c2)
		}

		raw409 := a.request(t, http.MethodPost, "/api/v1/remotes", a.admin, `{"url":"`+b2.server.URL+`","key":"`+b2.admin+`"}`, http.StatusConflict)
		var errEnv struct {
			Data struct {
				Candidate RemoteIdentityCandidateResp `json:"candidate"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw409, &errEnv); err != nil {
			t.Fatal(err)
		}
		if !errEnv.Data.Candidate.KeyValid || errEnv.Data.Candidate.ProbeStatus != model.ReplaceProbeStatusOK || len(errEnv.Data.Candidate.CleanableChannels) != 2 {
			t.Fatalf("POST /remotes 409 candidate mismatch: %+v", errEnv.Data.Candidate)
		}
	})
}

// TestCase2ReplaceExpectedMorningIDGuardAndRollback covers SPEC v2 §4.2 Case 2 (M3):
//   - missing/invalid expectedMorningID -> 400;
//   - peer switched to a 3rd identity or reverted to old identity after preview -> 409, old row & connection intact;
//   - target morningID already has another outbound URL -> 409 link.duplicate.
func TestCase2ReplaceExpectedMorningIDGuardAndRollback(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b1 := linkPair(t, h)
		keyB1 := allReadKey(t, b1)
		remoteB1 := a.add(t, b1, keyB1.Key)
		addr := b1.server.Listener.Addr().String()

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin, `{"mode":"replace"}`, http.StatusBadRequest)
		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin, `{"expectedMorningID":"bad-id"}`, http.StatusBadRequest)
		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin, `{"expectedMorningID":"`+remoteB1.ID+`"}`, http.StatusConflict)

		b1.stop()
		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		candB2 := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+b2.admin+`"}`)
		b2.stop()

		hB3 := databasetest.Open(t, h.Backend())
		b3 := newLinkInstance(t, hB3)
		b3.stop()
		b3.start(t, addr)

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"key":"`+b3.admin+`","expectedMorningID":"`+candB2.NewMorningID+`"}`,
			http.StatusConflict)

		oldRow, err := a.store.MorningByID(t.Context(), base.MorningID(remoteB1.ID))
		if err != nil || !oldRow.DirectLink || oldRow.URL == "" {
			t.Fatalf("failed replace mutated old row: %+v, err=%v", oldRow, err)
		}

		hC := databasetest.Open(t, h.Backend())
		c := newLinkInstance(t, hC)
		cMorning, err := c.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		a.request(t, http.MethodPost, "/api/v1/remotes", a.admin, `{"url":"`+c.server.URL+`","key":"`+c.admin+`"}`, http.StatusOK)
		dupRaw := a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"url":"`+c.server.URL+`","key":"`+c.admin+`","expectedMorningID":"`+string(cMorning.ID)+`"}`,
			http.StatusConflict)
		if !strings.Contains(string(dupRaw), "link.duplicate") {
			t.Fatalf("expected link.duplicate 409, got %s", dupRaw)
		}
	})
}

// TestCase3BidirectionalReplaceDedicatedKeyModeAndEvent covers SPEC v2 §4.2 Case 3 (M4, M5, M9):
//   - Bidirectional link A <-> B1 using dedicated key on A;
//   - B1 stops; B2 starts at B1's address;
//   - A previews (previousHasInbound=true, previousStillConnected=false) and replaces B1 with B2;
//   - WS event remote.updated(identity_replaced) includes previousRemoteID=B1;
//   - Old row B1 is GC'd; dedicated key stays active;
//   - B2 reconnects outbound to A with the same key -> keyMode on A is still "dedicated".
func TestCase3BidirectionalReplaceDedicatedKeyModeAndEvent(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b1 := linkPair(t, h)
		keyOnA, err := a.keys.Create(t.Context(), &model.APIKey{
			Name:          "dedicated-for-b",
			AllChannels:   true,
			MorningAccess: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		remoteB1 := a.add(t, b1, b1.admin)
		b1.add(t, a, keyOnA.Key)
		awaitLink(t, func() bool {
			r := remoteRow(a.list(t), remoteB1.ID)
			return r.OutboundConnected && r.InboundConnected && r.KeyMode == model.RemoteKeyModeDedicated
		})

		stream := subscribeLinkEvents(t, a, a.admin)

		addr := b1.server.Listener.Addr().String()
		b1.stop()
		awaitLink(t, func() bool {
			r := remoteRow(a.list(t), remoteB1.ID)
			return !r.InboundConnected
		})

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		b2Morning, err := b2.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		cand := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+b2.admin+`"}`)
		if !cand.PreviousHasInbound || cand.PreviousStillConnected {
			t.Fatalf("expected previousHasInbound=true previousStillConnected=false, got %+v", cand)
		}

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"key":"`+b2.admin+`","mode":"replace","expectedMorningID":"`+string(b2Morning.ID)+`"}`,
			http.StatusOK)

		sawReplaced := false
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		for !sawReplaced {
			select {
			case frame := <-stream.frames:
				if frame.Type != "remote.updated" {
					continue
				}
				var payload struct {
					RemoteID         string `json:"remoteID"`
					PreviousRemoteID string `json:"previousRemoteID"`
					Reason           string `json:"reason"`
				}
				if json.Unmarshal(frame.Data, &payload) == nil && payload.Reason == "identity_replaced" {
					if payload.RemoteID != string(b2Morning.ID) || payload.PreviousRemoteID != remoteB1.ID {
						t.Fatalf("unexpected identity_replaced payload: %+v", payload)
					}
					sawReplaced = true
				}
			case wsErr := <-stream.failures:
				t.Fatalf("ws error: %v", wsErr)
			case <-deadline.C:
				t.Fatal("timed out waiting for identity_replaced remote.updated event")
			}
		}

		if _, err := a.store.MorningByID(t.Context(), base.MorningID(remoteB1.ID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected old B1 row GC'd, got err=%v", err)
		}
		b2.add(t, a, keyOnA.Key)
		awaitLink(t, func() bool {
			r := remoteRow(a.list(t), string(b2Morning.ID))
			return r.OutboundConnected && r.InboundConnected && r.KeyMode == model.RemoteKeyModeDedicated
		})
	})
}

// TestCase4ReplaceRejectedWhenPreviousInboundStillConnected covers SPEC v2 §4.2 Case 4 (M4 / Q1):
//   - B1 is still connected inbound to A while a different machine B2 serves the target URL;
//   - replace-preview returns previousStillConnected=true;
//   - replace(mode="replace") returns 409 Conflict;
//   - replace(mode="keep_separate") succeeds.
func TestCase4ReplaceRejectedWhenPreviousInboundStillConnected(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b1 := linkPair(t, h)
		keyOnA, err := a.keys.Create(t.Context(), &model.APIKey{Name: "b1-inbound", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		remoteB1 := a.add(t, b1, b1.admin)
		b1.add(t, a, keyOnA.Key)
		awaitLink(t, func() bool {
			r := remoteRow(a.list(t), remoteB1.ID)
			return r.OutboundConnected && r.InboundConnected
		})

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2Morning, err := b2.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		cand := postReplacePreview(t, a, remoteB1.ID, `{"url":"`+b2.server.URL+`","key":"`+b2.admin+`"}`)
		if !cand.PreviousStillConnected {
			t.Fatalf("expected previousStillConnected=true, got %+v", cand)
		}

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"url":"`+b2.server.URL+`","key":"`+b2.admin+`","mode":"replace","expectedMorningID":"`+string(b2Morning.ID)+`"}`,
			http.StatusConflict)

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"url":"`+b2.server.URL+`","key":"`+b2.admin+`","mode":"keep_separate","expectedMorningID":"`+string(b2Morning.ID)+`"}`,
			http.StatusOK)

		list := a.list(t)
		r1 := remoteRow(list, remoteB1.ID)
		r2 := remoteRow(list, string(b2Morning.ID))
		if r1.ID == "" || !r1.InboundConnected || r2.ID == "" || !r2.OutboundConnected {
			t.Fatalf("keep_separate state invalid: b1=%+v b2=%+v", r1, r2)
		}
	})
}

// TestCase5DirectOwnerWithdrawsOfferAndMultiPathProtection covers SPEC v2 §4.2 Case 5 (M8 / Q4):
//   - Direct owner withdraws an offer -> detachedReason == "withdrawn", connectionState == "disconnected", viaMorningID == "";
//   - DELETE ?requireDetached=true succeeds;
//   - Multi-path channel still offered by another direct peer -> DELETE ?requireDetached=true returns 409 Conflict.
func TestCase5DirectOwnerWithdrawsOfferAndMultiPathProtection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		ch1 := attachLinkedSource(t, b, "withdrawn-acct")
		ch2 := attachLinkedSource(t, b, "keep-acct")
		keyB := allReadKey(t, b)
		a.add(t, b, keyB.Key)
		awaitRemoteChannel(t, a, ch1.ID, true)
		awaitRemoteChannel(t, a, ch2.ID, true)

		keyB.AllChannels = false
		keyB.AllChannelsReadOnly = false
		keyB.ChannelPermissions = permissionJSON(t, true, string(ch2.ID))
		if _, err := b.keys.Update(t.Context(), keyB); err != nil {
			t.Fatal(err)
		}

		awaitLink(t, func() bool {
			raw := a.request(t, http.MethodGet, "/api/v1/channels/"+string(ch1.ID), a.admin, "", http.StatusOK)
			var env struct {
				Data ChannelResp `json:"data"`
			}
			if json.Unmarshal(raw, &env) != nil || env.Data.Source == nil {
				return false
			}
			return env.Data.Source.DetachedReason == model.ChannelDetachedWithdrawn &&
				env.Data.Source.ConnectionState == "disconnected" &&
				env.Data.Source.ViaMorningID == ""
		})

		a.request(t, http.MethodDelete, "/api/v1/channels/"+string(ch2.ID)+"?requireDetached=true", a.admin, "", http.StatusConflict)

		peerC := base.NewMorningID()
		if err := a.store.SaveRemote(t.Context(), model.Morning{ID: peerC, Name: "HubC", URL: "http://127.0.0.1:9", Key: "synthetic-key", DirectLink: true}, true); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := a.store.UpsertPeerChannelOffers(t.Context(), peerC, []model.PeerChannelOffer{{
			PeerDeviceID: peerC, ChannelID: ch1.ID, OriginMorningID: ch1.MorningID, OriginMorningName: "B",
			ChannelType: ch1.ChannelType, Name: ch1.Name, Hops: 2, FirstSeenAt: now, LastSeenAt: now,
		}}, true, nil); err != nil {
			t.Fatal(err)
		}
		a.request(t, http.MethodDelete, "/api/v1/channels/"+string(ch1.ID)+"?requireDetached=true", a.admin, "", http.StatusConflict)

		if err := a.store.UpsertPeerChannelOffers(t.Context(), peerC, nil, true, nil); err != nil {
			t.Fatal(err)
		}
		a.request(t, http.MethodDelete, "/api/v1/channels/"+string(ch1.ID)+"?requireDetached=true", a.admin, "", http.StatusOK)
		if _, err := a.store.Channel(t.Context(), string(ch1.ID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected ch1 deleted, got err=%v", err)
		}
	})
}

// TestCase6And7DisabledUndecidedCleanupGhostGCAndTombstoneResolution covers SPEC v2 §4.2 Cases 6 & 7 (M5, M6, M7, S4):
//   - enabled, disabled, and undecided old channels ALL appear in cleanableChannels;
//   - after replace, all 3 have detachedReason="source_removed" and delete cleanly via DELETE ?requireDetached=true (bypassing GetChannel gate);
//   - after all old channels are deleted: ghost morning row is GC'd, tombstone remains, identities rows are retained,
//     historical URI / directory still resolves entity names, and revoked offers / pending claims are cleaned up.
func TestCase6And7DisabledUndecidedCleanupGhostGCAndTombstoneResolution(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b1 := linkPair(t, h)
		chEnabled := attachLinkedSource(t, b1, "acct-enabled")
		chDisabled := attachLinkedSource(t, b1, "acct-disabled")
		chUndecided := attachLinkedSource(t, b1, "acct-undecided")
		keyB1 := allReadKey(t, b1)
		remoteB1 := a.add(t, b1, keyB1.Key)
		awaitRemoteChannel(t, a, chEnabled.ID, true)
		awaitRemoteChannel(t, a, chDisabled.ID, true)
		awaitRemoteChannel(t, a, chUndecided.ID, true)

		if err := a.store.SaveContact(t.Context(), model.Contact{ChannelID: chEnabled.ID, ID: "c1", Name: "Grace", DisplayName: "Grace", SortName: "grace"}); err != nil {
			t.Fatal(err)
		}
		noteURI := "morning://channels/" + string(chEnabled.ID) + "/contacts/c1"
		if _, err := a.store.UpsertIdentityNote(t.Context(), noteURI, "Keep forever", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		addr := b1.server.Listener.Addr().String()
		b1.stop()

		if err := a.store.SetChannelEnablement(t.Context(), chDisabled.ID, model.ChannelEnablementDisabled); err != nil {
			t.Fatal(err)
		}
		if err := a.store.SetChannelEnablement(t.Context(), chUndecided.ID, model.ChannelEnablementUndecided); err != nil {
			t.Fatal(err)
		}

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		b2Morning, err := b2.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		cand := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+b2.admin+`"}`)
		enableByID := make(map[string]string)
		for _, c := range cand.CleanableChannels {
			enableByID[c.ChannelID] = c.Enablement
		}
		if enableByID[string(chEnabled.ID)] != model.ChannelEnablementEnabled ||
			enableByID[string(chDisabled.ID)] != model.ChannelEnablementDisabled ||
			enableByID[string(chUndecided.ID)] != model.ChannelEnablementUndecided {
			t.Fatalf("cleanableChannels missing disabled/undecided states: %+v", enableByID)
		}

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"key":"`+b2.admin+`","mode":"replace","expectedMorningID":"`+string(b2Morning.ID)+`"}`,
			http.StatusOK)

		chRaw := a.request(t, http.MethodGet, "/api/v1/channels/"+string(chEnabled.ID), a.admin, "", http.StatusOK)
		var chEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(chRaw, &chEnv); err != nil {
			t.Fatal(err)
		}
		if chEnv.Data.Source == nil || chEnv.Data.Source.DetachedReason != model.ChannelDetachedSourceRemoved || chEnv.Data.Source.ViaMorningID != "" {
			t.Fatalf("expected source_removed detached state, got %+v", chEnv.Data.Source)
		}

		for _, id := range []base.ChannelID{chDisabled.ID, chUndecided.ID, chEnabled.ID} {
			a.request(t, http.MethodDelete, "/api/v1/channels/"+string(id)+"?requireDetached=true", a.admin, "", http.StatusOK)
		}

		if _, err := a.store.MorningByID(t.Context(), base.MorningID(remoteB1.ID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected ghost morning %s to be GC'd after deleting last channel, got err=%v", remoteB1.ID, err)
		}
		tomb, err := a.store.ChannelTombstone(t.Context(), chEnabled.ID)
		if err != nil || tomb.ArchiveReason != model.ArchiveReasonChannelRemoved {
			t.Fatalf("expected tombstone after cleanup, got %+v, err=%v", tomb, err)
		}
		ident, err := a.store.Identity(t.Context(), noteURI)
		if err != nil || ident.Note != "Keep forever" || ident.Name != "Grace" || ident.OriginMorningName == "" {
			t.Fatalf("expected frozen identity retained with resolved name & origin, got %+v, err=%v", ident, err)
		}
		allowed, err := a.store.IdentityChannelAllowed(t.Context(), chEnabled.ID)
		if err != nil || !allowed {
			t.Fatalf("IdentityChannelAllowed = %v, %v; want true", allowed, err)
		}
		var l1Contacts int64
		_ = h.Read().Model(&model.Contact{}).Where("channel_id = ?", chEnabled.ID).Count(&l1Contacts).Error
		if l1Contacts != 0 {
			t.Fatalf("expected 0 L1 contacts after cleanup, got %d", l1Contacts)
		}
	})
}

// TestConnectRedialAfterIdentityChangedS5AliasAndS6RemovalPreview covers:
//   - M11 / N6: lastErrorCode persisted on identity_changed (enabled=false), Connect redials after peer restores;
//   - S5: Replace does not overwrite an existing target morning row's non-empty alias with empty string;
//   - S6 / N11: RemovalPreview includes live-route-only protected channels so revision matches RemoveWithOptions.
func TestConnectRedialAfterIdentityChangedS5AliasAndS6RemovalPreview(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		hB1 := databasetest.Open(t, h.Backend())
		a := newLinkInstance(t, h)
		b1 := newLinkInstance(t, hB1)
		keyB1 := allReadKey(t, b1)
		remoteB1 := a.add(t, b1, keyB1.Key)
		addr := b1.server.Listener.Addr().String()

		b1.stop()
		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)

		awaitLink(t, func() bool {
			r := remoteRow(a.list(t), remoteB1.ID)
			return !r.Enabled && r.LastErrorCode == "link.identity_changed"
		})

		b2.stop()
		b1Restored := newLinkInstance(t, hB1)
		b1Restored.stop()
		b1Restored.start(t, addr)

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/connect", a.admin, `{"direction":"outbound"}`, http.StatusOK)
		awaitLink(t, func() bool {
			r := remoteRow(a.list(t), remoteB1.ID)
			return r.OutboundConnected && r.Enabled && r.LastError == "" && r.LastErrorCode == ""
		})

		a.request(t, http.MethodPut, "/api/v1/remotes/"+remoteB1.ID, a.admin, `{"alias":""}`, http.StatusOK)
		b1Restored.stop()
		hB3 := databasetest.Open(t, h.Backend())
		b3 := newLinkInstance(t, hB3)
		b3.stop()
		b3.start(t, addr)
		b3Morning, err := b3.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := a.store.SaveRemote(t.Context(), model.Morning{ID: b3Morning.ID, Name: b3Morning.Name, Alias: "target-alias", DirectLink: true}, false); err != nil {
			t.Fatal(err)
		}
		if err := a.store.SetMorningAlias(t.Context(), b3Morning.ID, "target-alias"); err != nil {
			t.Fatal(err)
		}

		repRaw := a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"key":"`+b3.admin+`","mode":"replace","expectedMorningID":"`+string(b3Morning.ID)+`"}`,
			http.StatusOK)
		var repEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(repRaw, &repEnv); err != nil {
			t.Fatal(err)
		}
		if repEnv.Data.Alias != "target-alias" {
			t.Fatalf("S5: target row non-empty alias was overwritten: got %q, want %q", repEnv.Data.Alias, "target-alias")
		}

		chShared := attachLinkedSource(t, b3, "shared-live-only")
		awaitRemoteChannel(t, a, chShared.ID, true)
		hHub := databasetest.Open(t, h.Backend())
		hub := newLinkInstance(t, hHub)
		hub.add(t, b3, b3.admin)
		awaitRemoteChannel(t, hub, chShared.ID, true)
		remoteHub := a.add(t, hub, hub.admin)
		awaitLink(t, func() bool {
			offers, err := a.store.PeerChannelOffers(t.Context(), base.MorningID(remoteHub.ID), false)
			if err != nil {
				return false
			}
			for _, o := range offers {
				if o.ChannelID == chShared.ID {
					return true
				}
			}
			return false
		})
		if err := h.Write().Where("peer_device_id = ?", base.MorningID(remoteHub.ID)).Delete(&model.PeerChannelOffer{}).Error; err != nil {
			t.Fatal(err)
		}

		prevRaw := a.request(t, http.MethodGet, "/api/v1/remotes/"+string(b3Morning.ID)+"/removal-preview", a.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}
		if len(prevEnv.Data.MultiPathChannels) != 1 || prevEnv.Data.MultiPathChannels[0].ChannelID != string(chShared.ID) || len(prevEnv.Data.ExclusiveChannels) != 0 {
			t.Fatalf("S6: RemovalPreview missed live-route-only protected channel: excl=%+v multi=%+v", prevEnv.Data.ExclusiveChannels, prevEnv.Data.MultiPathChannels)
		}
		a.request(t, http.MethodDelete, "/api/v1/remotes/"+string(b3Morning.ID)+"?mode=standard&revision="+prevEnv.Data.Revision, a.admin, "", http.StatusOK)
	})
}

// TestFixM1ReplaceIdentityChecksTargetBeforeKeyOrSaveRemote verifies M1:
//   - Address drifts from previewed B2 to C (C rejects B2's key) -> replace returns 409 (NOT 502) and C has 0 direct-link rows;
//   - Address drifts from previewed B2 to C (C accepts B2's key) -> replace returns 409, C has 0 direct-link rows, and A restores previous outbound.
func TestFixM1ReplaceIdentityChecksTargetBeforeKeyOrSaveRemote(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		hB1 := databasetest.Open(t, h.Backend())
		a := newLinkInstance(t, h)
		b1 := newLinkInstance(t, hB1)
		keyB1 := allReadKey(t, b1)
		remoteB1 := a.add(t, b1, keyB1.Key)
		addr := b1.server.Listener.Addr().String()

		b1.stop()
		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		keyB2, err := b2.keys.Create(t.Context(), &model.APIKey{Name: "b2-key", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		candB2 := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+keyB2.Key+`"}`)
		b2.stop()

		hC1 := databasetest.Open(t, h.Backend())
		c1 := newLinkInstance(t, hC1)
		c1.stop()
		c1.start(t, addr)
		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"key":"`+keyB2.Key+`","mode":"replace","expectedMorningID":"`+candB2.NewMorningID+`"}`,
			http.StatusConflict)
		c1Remotes, err := c1.store.DirectLinkMornings(t.Context())
		if err != nil || len(c1Remotes) != 0 {
			t.Fatalf("M1 (rejected key): C1 persisted peer rows: %+v, err=%v", c1Remotes, err)
		}
		c1.stop()

		hC2 := databasetest.Open(t, h.Backend())
		c2 := newLinkInstance(t, hC2)
		c2.stop()
		c2.start(t, addr)
		keyC2, err := c2.keys.Create(t.Context(), &model.APIKey{Name: "c2-reused-key", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c2.keys.UpdateKey(t.Context(), keyC2.ID, keyB2.Key); err != nil {
			t.Fatal(err)
		}

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"key":"`+keyB2.Key+`","mode":"replace","expectedMorningID":"`+candB2.NewMorningID+`"}`,
			http.StatusConflict)
		c2Remotes, err := c2.store.DirectLinkMornings(t.Context())
		if err != nil || len(c2Remotes) != 0 {
			t.Fatalf("M1 (accepted key): C2 persisted peer rows: %+v, err=%v", c2Remotes, err)
		}
		c2.stop()

		b1Restored := newLinkInstance(t, hB1)
		b1Restored.stop()
		b1Restored.start(t, addr)
		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/connect", a.admin, `{"direction":"outbound"}`, http.StatusOK)
		awaitLink(t, func() bool {
			return remoteRow(a.list(t), remoteB1.ID).OutboundConnected
		})

		hC3 := databasetest.Open(t, h.Backend())
		c3 := newLinkInstance(t, hC3)
		keyC3, err := c3.keys.Create(t.Context(), &model.APIKey{Name: "c3-reused-key", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c3.keys.UpdateKey(t.Context(), keyC3.ID, keyB2.Key); err != nil {
			t.Fatal(err)
		}
		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"url":"`+c3.server.URL+`","key":"`+keyB2.Key+`","mode":"replace","expectedMorningID":"`+candB2.NewMorningID+`"}`,
			http.StatusConflict)
		c3Remotes, err := c3.store.DirectLinkMornings(t.Context())
		if err != nil || len(c3Remotes) != 0 {
			t.Fatalf("M1 (live outbound rollback): C3 persisted peer rows: %+v, err=%v", c3Remotes, err)
		}
		awaitLink(t, func() bool {
			return remoteRow(a.list(t), remoteB1.ID).OutboundConnected
		})
	})
}

// TestFixM2ReadOnlyProbeNeverWritesPeerMornings verifies M2:
//   - A disconnected, B removes A (keeping key active); A runs replace-preview -> A never appears on B's /api/v1/remotes (0 writes to B's mornings);
//   - B keeps existing A row; A runs replace-preview -> B's mornings.updated_at for A is completely unchanged.
func TestFixM2ReadOnlyProbeNeverWritesPeerMornings(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		aMorning, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		keyOnB := allReadKey(t, b)
		remoteB := a.add(t, b, keyOnB.Key)
		awaitLink(t, func() bool {
			return remoteRow(b.list(t), string(aMorning.ID)).InboundConnected
		})

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB.ID+"/disconnect", a.admin, `{"direction":"outbound"}`, http.StatusOK)
		awaitLink(t, func() bool {
			return !remoteRow(b.list(t), string(aMorning.ID)).InboundConnected
		})

		beforeRow, err := b.store.MorningByID(t.Context(), aMorning.ID)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
		candSame := postReplacePreview(t, a, remoteB.ID, `{}`)
		if !candSame.IdentityUnchanged || !candSame.KeyValid {
			t.Fatalf("M2: expected identityUnchanged=true keyValid=true, got %+v", candSame)
		}
		afterRow, err := b.store.MorningByID(t.Context(), aMorning.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !afterRow.UpdatedAt.Equal(beforeRow.UpdatedAt) {
			t.Fatalf("M2: replace-preview mutated peer mornings.updated_at: before=%v after=%v", beforeRow.UpdatedAt, afterRow.UpdatedAt)
		}

		prevRaw := b.request(t, http.MethodGet, "/api/v1/remotes/"+string(aMorning.ID)+"/removal-preview", b.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}
		b.request(t, http.MethodDelete, "/api/v1/remotes/"+string(aMorning.ID)+"?mode=standard&disableAPIKey=false&revision="+prevEnv.Data.Revision, b.admin, "", http.StatusOK)
		if rows := b.list(t); len(rows) != 0 {
			t.Fatalf("expected B remotes empty after removal, got %+v", rows)
		}

		candAfterRemove := postReplacePreview(t, a, remoteB.ID, `{}`)
		if !candAfterRemove.IdentityUnchanged || !candAfterRemove.KeyValid {
			t.Fatalf("M2 (removed peer): expected identityUnchanged=true keyValid=true, got %+v", candAfterRemove)
		}
		if rows := b.list(t); len(rows) != 0 {
			t.Fatalf("M2: replace-preview recreated A on B's /api/v1/remotes: %+v", rows)
		}
		if _, err := b.store.MorningByID(t.Context(), aMorning.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("M2: expected A absent from B mornings table, got err=%v", err)
		}
	})
}

// TestFixM3AdminDetachedDisabledAndUndecidedChannels verifies M3:
//   - Disabled & undecided detached remote channels remain hidden from default GET /api/v1/channels and from non-admins;
//   - Admin GET /api/v1/channels?includeDetached=true returns them with enablement and detachedReason="source_removed";
//   - Admin GET /api/v1/channels/{id} and /directory return 200 for detached disabled/undecided channels, while non-detached disabled returns 404;
//   - DELETE /api/v1/channels/{id}?requireDetached=true returns 200.
func TestFixM3AdminDetachedDisabledAndUndecidedChannels(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b1 := linkPair(t, h)
		chDisabled := attachLinkedSource(t, b1, "m3-disabled")
		chUndecided := attachLinkedSource(t, b1, "m3-undecided")
		remoteB1 := a.add(t, b1, b1.admin)

		hC := databasetest.Open(t, h.Backend())
		c := newLinkInstance(t, hC)
		chActiveDisabled := attachLinkedSource(t, c, "m3-active-disabled")
		addCRaw, _ := json.Marshal(AddRemoteReq{URL: c.server.URL, Key: c.admin, Alias: new("peer-c")})
		cRespRaw := a.request(t, http.MethodPost, "/api/v1/remotes", a.admin, string(addCRaw), http.StatusOK)
		var cRespEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(cRespRaw, &cRespEnv); err != nil {
			t.Fatal(err)
		}
		remoteC := cRespEnv.Data
		awaitLink(t, func() bool {
			offers, err := a.store.PeerChannelOffers(t.Context(), base.MorningID(remoteC.ID), false)
			return err == nil && len(offers) >= 1
		})
		a.request(t, http.MethodPatch, "/api/v1/remotes/"+remoteC.ID+"/channels", a.admin,
			`{"updates":[{"channelID":"`+string(chActiveDisabled.ID)+`","state":"enabled"}]}`, http.StatusOK)
		a.request(t, http.MethodPatch, "/api/v1/remotes/"+remoteC.ID+"/channels", a.admin,
			`{"updates":[{"channelID":"`+string(chActiveDisabled.ID)+`","state":"disabled","purgeCache":false}]}`, http.StatusOK)

		awaitLink(t, func() bool {
			offers, err := a.store.PeerChannelOffers(t.Context(), base.MorningID(remoteB1.ID), false)
			return err == nil && len(offers) >= 2
		})
		a.request(t, http.MethodPatch, "/api/v1/remotes/"+remoteB1.ID+"/channels", a.admin,
			`{"updates":[{"channelID":"`+string(chDisabled.ID)+`","state":"enabled"}]}`, http.StatusOK)
		a.request(t, http.MethodPatch, "/api/v1/remotes/"+remoteB1.ID+"/channels", a.admin,
			`{"updates":[{"channelID":"`+string(chDisabled.ID)+`","state":"disabled","purgeCache":false}]}`, http.StatusOK)

		addr := b1.server.Listener.Addr().String()
		b1.stop()
		if err := h.Write().Model(&model.ChannelEnablement{}).
			Where("channel_id = ?", chUndecided.ID).
			Update("state", model.ChannelEnablementUndecided).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := a.store.Channel(t.Context(), string(chUndecided.ID)); errors.Is(err, errors.ErrNotFound) {
			if err := h.Write().Create(&model.Channel{
				ID:          chUndecided.ID,
				MorningID:   base.MorningID(remoteB1.ID),
				ChannelType: chUndecided.ChannelType,
				AccountID:   chUndecided.AccountID,
				Name:        chUndecided.Name,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}
		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		b2Morning, err := b2.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin,
			`{"key":"`+b2.admin+`","mode":"replace","expectedMorningID":"`+string(b2Morning.ID)+`"}`, http.StatusOK)

		defaultRaw := a.request(t, http.MethodGet, "/api/v1/channels", a.admin, "", http.StatusOK)
		var listEnv struct {
			Data ChannelsResp `json:"data"`
		}
		if err := json.Unmarshal(defaultRaw, &listEnv); err != nil {
			t.Fatal(err)
		}
		if len(listEnv.Data.Items) != 0 {
			t.Fatalf("M3: default GET /api/v1/channels exposed unenabled channels: %+v", listEnv.Data.Items)
		}

		nonAdminKey, err := a.keys.Create(t.Context(), &model.APIKey{Name: "non-admin", AllChannels: true})
		if err != nil {
			t.Fatal(err)
		}
		nonAdminRaw := a.request(t, http.MethodGet, "/api/v1/channels?includeDetached=true", nonAdminKey.Key, "", http.StatusOK)
		if err := json.Unmarshal(nonAdminRaw, &listEnv); err != nil {
			t.Fatal(err)
		}
		if len(listEnv.Data.Items) != 0 {
			t.Fatalf("M3: non-admin includeDetached=true must return 0, got %+v", listEnv.Data.Items)
		}
		a.request(t, http.MethodGet, "/api/v1/channels/"+string(chDisabled.ID), nonAdminKey.Key, "", http.StatusNotFound)

		detachedRaw := a.request(t, http.MethodGet, "/api/v1/channels?includeDetached=true", a.admin, "", http.StatusOK)
		if err := json.Unmarshal(detachedRaw, &listEnv); err != nil {
			t.Fatal(err)
		}
		byID := make(map[string]ChannelResp, len(listEnv.Data.Items))
		for _, item := range listEnv.Data.Items {
			byID[item.ID] = item
		}
		if len(byID) != 2 {
			t.Fatalf("M3: expected 2 detached channels (disabled+undecided), got %+v", listEnv.Data.Items)
		}
		if d := byID[string(chDisabled.ID)]; d.Enablement != model.ChannelEnablementDisabled || d.Source == nil || d.Source.DetachedReason != model.ChannelDetachedSourceRemoved {
			t.Fatalf("M3: unexpected disabled detached item: %+v", d)
		}
		if u := byID[string(chUndecided.ID)]; u.Enablement != model.ChannelEnablementUndecided || u.Source == nil || u.Source.DetachedReason != model.ChannelDetachedSourceRemoved {
			t.Fatalf("M3: unexpected undecided detached item: %+v", u)
		}
		if _, leaked := byID[string(chActiveDisabled.ID)]; leaked {
			t.Fatalf("M3: non-detached disabled channel must not appear in includeDetached=true")
		}

		detailRaw := a.request(t, http.MethodGet, "/api/v1/channels/"+string(chDisabled.ID), a.admin, "", http.StatusOK)
		var detailEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(detailRaw, &detailEnv); err != nil {
			t.Fatal(err)
		}
		if detailEnv.Data.Enablement != model.ChannelEnablementDisabled || detailEnv.Data.Source == nil || detailEnv.Data.Source.DetachedReason != model.ChannelDetachedSourceRemoved {
			t.Fatalf("M3: unexpected detail response for detached disabled channel: %+v", detailEnv.Data)
		}
		a.request(t, http.MethodGet, "/api/v1/channels/"+string(chDisabled.ID)+"/directory", a.admin, "", http.StatusOK)
		a.request(t, http.MethodGet, "/api/v1/channels/"+string(chUndecided.ID), a.admin, "", http.StatusOK)
		a.request(t, http.MethodGet, "/api/v1/channels/"+string(chActiveDisabled.ID), a.admin, "", http.StatusNotFound)

		a.request(t, http.MethodDelete, "/api/v1/channels/"+string(chDisabled.ID)+"?requireDetached=true", a.admin, "", http.StatusOK)
		a.request(t, http.MethodDelete, "/api/v1/channels/"+string(chUndecided.ID)+"?requireDetached=true", a.admin, "", http.StatusOK)
	})
}

// TestFixM4DeleteRemoteChannelBroadcastsChannelRemovedWS verifies M4:
//   - Subscribing admin WS before DELETE /api/v1/channels/{id} receives a channel.removed frame with channelID within 500ms;
//   - RemoveRemoteDevice deleting an exclusive channel also broadcasts channel.removed.
func TestFixM4DeleteRemoteChannelBroadcastsChannelRemovedWS(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		ch1 := attachLinkedSource(t, b, "m4-ch1")
		ch2 := attachLinkedSource(t, b, "m4-ch2")
		remoteB := a.add(t, b, b.admin)
		awaitRemoteChannel(t, a, ch1.ID, true)
		awaitRemoteChannel(t, a, ch2.ID, true)

		b.stop()
		awaitRemoteChannel(t, a, ch1.ID, false)

		stream := subscribeLinkEvents(t, a, a.admin)

		a.request(t, http.MethodDelete, "/api/v1/channels/"+string(ch1.ID), a.admin, "", http.StatusOK)

		waitChannelRemoved := func(wantID base.ChannelID, timeout time.Duration) {
			t.Helper()
			timer := time.NewTimer(timeout)
			defer timer.Stop()
			for {
				select {
				case frame := <-stream.frames:
					if frame.Type != "channel.removed" {
						continue
					}
					var payload struct {
						ChannelID string `json:"channelID"`
					}
					if json.Unmarshal(frame.Data, &payload) == nil && payload.ChannelID == string(wantID) {
						if frame.Source != "/channels/"+string(wantID) {
							t.Fatalf("unexpected channel.removed source=%q want %q", frame.Source, "/channels/"+string(wantID))
						}
						return
					}
				case wsErr := <-stream.failures:
					t.Fatalf("ws error waiting for channel.removed: %v", wsErr)
				case <-timer.C:
					t.Fatalf("timed out after %v waiting for channel.removed for %s", timeout, wantID)
				}
			}
		}
		waitChannelRemoved(ch1.ID, 500*time.Millisecond)

		prevRaw := a.request(t, http.MethodGet, "/api/v1/remotes/"+remoteB.ID+"/removal-preview", a.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}
		a.request(t, http.MethodDelete, "/api/v1/remotes/"+remoteB.ID+"?mode=standard&revision="+prevEnv.Data.Revision, a.admin, "", http.StatusOK)
		waitChannelRemoved(ch2.ID, 500*time.Millisecond)
	})
}

// TestFixM6ReplaceIdentityAliasPreservationMatrix verifies M6 (S5):
//   - Old device alias="nas", existing target alias="new-alias":
//   - omit alias -> keeps "new-alias";
//   - pass alias="" -> keeps "new-alias";
//   - pass alias="explicit-alias" -> becomes "explicit-alias";
//   - Old device alias="nas", brand-new target without alias, omit alias -> inherits "nas".
func TestFixM6ReplaceIdentityAliasPreservationMatrix(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		runCase := func(t *testing.T, existingTargetAlias string, reqAliasJSON string, wantAlias string) {
			t.Helper()
			hLocal := databasetest.Open(t, h.Backend())
			a, b1 := linkPair(t, hLocal)
			remoteB1 := a.add(t, b1, b1.admin)
			a.request(t, http.MethodPut, "/api/v1/remotes/"+remoteB1.ID, a.admin, `{"alias":"nas"}`, http.StatusOK)
			addr := b1.server.Listener.Addr().String()
			b1.stop()

			hB2 := databasetest.Open(t, h.Backend())
			b2 := newLinkInstance(t, hB2)
			b2.stop()
			b2.start(t, addr)
			b2Morning, err := b2.store.Morning(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if existingTargetAlias != "" {
				if err := a.store.SaveRemote(t.Context(), model.Morning{ID: b2Morning.ID, Name: b2Morning.Name, DirectLink: true}, false); err != nil {
					t.Fatal(err)
				}
				if err := a.store.SetMorningAlias(t.Context(), b2Morning.ID, existingTargetAlias); err != nil {
					t.Fatal(err)
				}
			}

			body := `{"key":"` + b2.admin + `","mode":"replace","expectedMorningID":"` + string(b2Morning.ID) + `"` + reqAliasJSON + `}`
			repRaw := a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace", a.admin, body, http.StatusOK)
			var repEnv struct {
				Data RemoteResp `json:"data"`
			}
			if err := json.Unmarshal(repRaw, &repEnv); err != nil {
				t.Fatal(err)
			}
			if repEnv.Data.Alias != wantAlias {
				t.Fatalf("alias mismatch: got %q, want %q (existingTarget=%q reqAlias=%s)", repEnv.Data.Alias, wantAlias, existingTargetAlias, reqAliasJSON)
			}
		}

		t.Run("omit alias preserves existing target alias", func(t *testing.T) {
			runCase(t, "new-alias", "", "new-alias")
		})
		t.Run("empty alias preserves existing target alias", func(t *testing.T) {
			runCase(t, "new-alias", `,"alias":""`, "new-alias")
		})
		t.Run("explicit alias overwrites existing target alias", func(t *testing.T) {
			runCase(t, "new-alias", `,"alias":"explicit-alias"`, "explicit-alias")
		})
		t.Run("brand-new target inherits old alias when omitted", func(t *testing.T) {
			runCase(t, "", "", "nas")
		})
		t.Run("brand-new target explicit empty alias inherits old alias", func(t *testing.T) {
			runCase(t, "", `,"alias":""`, "nas")
		})
		t.Run("brand-new target explicit non-empty alias overrides old alias", func(t *testing.T) {
			runCase(t, "", `,"alias":"override"`, "override")
		})
	})
}

// TestFixM7ReplacePreviewKeyRestrictedDistinction verifies M7:
//   - Empty peer with admin key -> probeStatus="ok", keyValid=true, keyRestricted=false;
//   - Peer with 1 channel hidden from restricted key -> probeStatus="ok", keyValid=true, keyRestricted=true,
//     matchedChannels=[], defaultChecked=false, and zero leakage of hidden channel details.
func TestFixM7ReplacePreviewKeyRestrictedDistinction(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b1 := linkPair(t, h)
		chOld := attachLinkedSource(t, b1, "m7-old")
		remoteB1 := a.add(t, b1, b1.admin)
		awaitRemoteChannel(t, a, chOld.ID, true)
		addr := b1.server.Listener.Addr().String()
		b1.stop()

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)

		adminEmpty := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+b2.admin+`"}`)
		if !adminEmpty.KeyValid || adminEmpty.ProbeStatus != model.ReplaceProbeStatusOK || adminEmpty.KeyRestricted {
			t.Fatalf("M7 admin empty preview mismatch: %+v", adminEmpty)
		}
		if len(adminEmpty.MatchedChannels) != 0 {
			t.Fatalf("M7 expected 0 matched channels on empty peer, got %+v", adminEmpty.MatchedChannels)
		}

		secretCh := attachLinkedSource(t, b2, "secret-hidden-acct")
		restrictedKey, err := b2.keys.Create(t.Context(), &model.APIKey{Name: "restricted-no-channels"})
		if err != nil {
			t.Fatal(err)
		}

		raw := a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace-preview", a.admin, `{"key":"`+restrictedKey.Key+`"}`, http.StatusOK)
		if strings.Contains(string(raw), string(secretCh.ID)) || strings.Contains(string(raw), "secret-hidden-acct") {
			t.Fatalf("M7 leaked hidden channel info in restricted preview: %s", raw)
		}
		var env struct {
			Data RemoteIdentityCandidateResp `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		cand := env.Data
		if !cand.KeyValid || cand.ProbeStatus != model.ReplaceProbeStatusOK || !cand.KeyRestricted {
			t.Fatalf("M7 restricted preview mismatch: %+v", cand)
		}
		if len(cand.MatchedChannels) != 0 {
			t.Fatalf("M7 expected 0 matched channels for restricted key, got %+v", cand.MatchedChannels)
		}
		for _, ch := range cand.CleanableChannels {
			if ch.DefaultChecked {
				t.Fatalf("M7 restricted key must never default-check cleanable channels: %+v", ch)
			}
		}
	})
}

type legacyLinkIdentity struct {
	ID            base.MorningID `json:"id"`
	Name          string         `json:"name"`
	Version       string         `json:"version"`
	Target        base.MorningID `json:"target,omitempty"`
	AcceptsShares *bool          `json:"acceptsShares,omitempty"`
}

type captureHeadersTransport struct {
	base    http.RoundTripper
	headers http.Header
}

func (t *captureHeadersTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if resp != nil {
		t.headers = resp.Header.Clone()
	}
	return resp, err
}

// TestR2M1LegacyDialerWireCompatAndKeyRestrictedHeader verifies R2-M1:
//   - Older morning-link/1 dialers decoding X-Morning-Link with json.RejectUnknownMembers(true) (no keyRestricted field)
//     complete real WebSocket upgrades cleanly against HEAD for both admin and restricted keys;
//   - Key visibility restriction is carried separately in X-Morning-Key-Restricted and omitted when key is invalid;
//   - replace-preview still accurately reports keyRestricted=false (admin) vs keyRestricted=true (restricted).
func TestR2M1LegacyDialerWireCompatAndKeyRestrictedHeader(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		bMorning, err := b.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		restrictedKey, err := b.keys.Create(t.Context(), &model.APIKey{Name: "r2-restricted"})
		if err != nil {
			t.Fatal(err)
		}

		dialAsLegacy := func(t *testing.T, key, wantRestrictedHeader string) {
			t.Helper()
			localID := base.NewMorningID()
			payload, err := json.Marshal(legacyLinkIdentity{
				ID:      localID,
				Name:    "Legacy-Peer",
				Version: link.Version,
			})
			if err != nil {
				t.Fatal(err)
			}
			encoded := base64.RawURLEncoding.EncodeToString(payload)
			baseTransport := &http.Transport{MaxResponseHeaderBytes: 16 << 10}
			defer baseTransport.CloseIdleConnections()
			tr := &captureHeadersTransport{base: baseTransport}
			headers := http.Header{
				"Authorization":     {"Bearer " + key},
				link.IdentityHeader: {encoded},
			}
			session, err := tunnel.DialClient(t.Context(), &http.Client{Transport: tr}, b.server.URL+link.Path, headers)
			if err != nil {
				t.Fatalf("legacy WebSocket upgrade failed: %v", err)
			}
			defer func() { _ = session.Close() }()

			rawHeader := tr.headers.Get(link.IdentityHeader)
			rawJSON, err := base64.RawURLEncoding.DecodeString(rawHeader)
			if err != nil {
				t.Fatalf("decode base64 X-Morning-Link: %v", err)
			}
			var decoded legacyLinkIdentity
			if err := json.Unmarshal(rawJSON, &decoded, json.RejectUnknownMembers(true)); err != nil {
				t.Fatalf("legacy strict decode rejected X-Morning-Link (%s): %v", string(rawJSON), err)
			}
			if decoded.ID != bMorning.ID || decoded.AcceptsShares == nil {
				t.Fatalf("unexpected decoded legacy identity: %+v", decoded)
			}
			if got := tr.headers.Get(model.LinkKeyRestrictedHeader); got != wantRestrictedHeader {
				t.Fatalf("X-Morning-Key-Restricted = %q, want %q", got, wantRestrictedHeader)
			}
		}

		t.Run("admin key real upgrade", func(t *testing.T) {
			dialAsLegacy(t, b.admin, "false")
		})
		t.Run("restricted key real upgrade", func(t *testing.T) {
			dialAsLegacy(t, restrictedKey.Key, "true")
		})

		invalidReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, b.server.URL+link.Path, nil)
		if err != nil {
			t.Fatal(err)
		}
		invalidReq.Header.Set("Authorization", "Bearer mk_invalid_key_12345")
		invalidReq.Header.Set(link.IdentityHeader, link.EncodeIdentity(link.Identity{
			ID:      base.NewMorningID(),
			Name:    "Probe",
			Version: link.Version,
		}))
		invalidResp, err := b.server.Client().Do(invalidReq)
		if err != nil {
			t.Fatal(err)
		}
		invalidResp.Body.Close()
		if got := invalidResp.Header.Get(model.LinkKeyRestrictedHeader); got != "" {
			t.Fatalf("invalid key must omit X-Morning-Key-Restricted, got %q", got)
		}

		remoteB := a.add(t, b, b.admin)
		adminCand := postReplacePreview(t, a, remoteB.ID, `{"key":"`+b.admin+`"}`)
		if !adminCand.KeyValid || adminCand.KeyRestricted {
			t.Fatalf("expected admin preview keyValid=true keyRestricted=false, got %+v", adminCand)
		}
		restrictedCand := postReplacePreview(t, a, remoteB.ID, `{"key":"`+restrictedKey.Key+`"}`)
		if !restrictedCand.KeyValid || !restrictedCand.KeyRestricted {
			t.Fatalf("expected restricted preview keyValid=true keyRestricted=true, got %+v", restrictedCand)
		}
	})
}

// TestR2M5RestrictedKeyPartialVisibilityNeverDefaultChecks verifies R2-M5:
//   - Restricted key with partial visibility (1 visible channel matching selfID + 1 hidden channel) reports
//     keyRestricted=true, likelyReplacedBy!=nil, defaultChecked=false, and leaks zero hidden channel info;
//   - Admin key on the same peer reports keyRestricted=false and defaultChecked=true.
func TestR2M5RestrictedKeyPartialVisibilityNeverDefaultChecks(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		hB1 := databasetest.Open(t, h.Backend())
		a := newLinkInstance(t, h)
		b1 := newLinkInstance(t, hB1)
		chOld := attachLinkedSourceWithSelfID(t, b1, hB1, "r2-old-acct", "dc_r2_shared")
		remoteB1 := a.add(t, b1, b1.admin)
		awaitRemoteChannel(t, a, chOld.ID, true)
		addr := b1.server.Listener.Addr().String()
		b1.stop()

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		chVisible := attachLinkedSourceWithSelfID(t, b2, hB2, "r2-new-visible", "dc_r2_shared")
		chHidden := attachLinkedSourceWithSelfID(t, b2, hB2, "secret-hidden-r2", "dc_r2_hidden")

		permsJSON, err := sqltype.EncodeJSON([]base.ChannelPermission{
			{ChannelID: string(chVisible.ID), ReadOnly: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		partialKey, err := b2.keys.Create(t.Context(), &model.APIKey{
			Name:               "r2-partial-key",
			ChannelPermissions: permsJSON,
		})
		if err != nil {
			t.Fatal(err)
		}

		raw := a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB1.ID+"/replace-preview", a.admin, `{"key":"`+partialKey.Key+`"}`, http.StatusOK)
		if strings.Contains(string(raw), string(chHidden.ID)) || strings.Contains(string(raw), "secret-hidden-r2") {
			t.Fatalf("R2-M5 leaked hidden channel details: %s", raw)
		}
		var env struct {
			Data RemoteIdentityCandidateResp `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		cand := env.Data
		if !cand.KeyValid || cand.ProbeStatus != model.ReplaceProbeStatusOK || !cand.KeyRestricted {
			t.Fatalf("R2-M5 unexpected restricted candidate flags: %+v", cand)
		}
		if len(cand.CleanableChannels) != 1 {
			t.Fatalf("R2-M5 expected 1 cleanable channel, got %+v", cand.CleanableChannels)
		}
		clean := cand.CleanableChannels[0]
		if clean.ChannelID != string(chOld.ID) || clean.LikelyReplacedBy == nil || clean.LikelyReplacedBy.ChannelID != string(chVisible.ID) {
			t.Fatalf("R2-M5 expected likelyReplacedBy=%s, got %+v", chVisible.ID, clean)
		}
		if clean.DefaultChecked {
			t.Fatalf("R2-M5 restricted key partial visibility must set defaultChecked=false, got %+v", clean)
		}

		adminCand := postReplacePreview(t, a, remoteB1.ID, `{"key":"`+b2.admin+`"}`)
		if adminCand.KeyRestricted || len(adminCand.CleanableChannels) != 1 || !adminCand.CleanableChannels[0].DefaultChecked {
			t.Fatalf("R2-M5 admin key should still default-check unique replacement: %+v", adminCand)
		}
	})
}

// TestR3M1OnlineDeviceRemovalPublishesChannelRemovedBeforeRemoteUpdated verifies R3-M1:
//   - Removing an online bidirectional remote device with 2 enabled exclusive channels X and Y emits
//     channel.removed(X) and channel.removed(Y) strictly BEFORE any remote.updated frame (no preceding
//     outbound_disconnected or inbound_disconnected), followed by remote.updated(removed);
//   - Normal disconnect (without device removal) still emits remote.updated(outbound_disconnected).
func TestR3M1OnlineDeviceRemovalPublishesChannelRemovedBeforeRemoteUpdated(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		ch1 := attachLinkedSource(t, b, "r3m1-ch1")
		ch2 := attachLinkedSource(t, b, "r3m1-ch2")
		keyOnA, err := a.keys.Create(t.Context(), &model.APIKey{
			Name:          "r3m1-bidir-key",
			AllChannels:   true,
			MorningAccess: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		remoteB := a.add(t, b, b.admin)
		b.add(t, a, keyOnA.Key)
		awaitRemoteChannel(t, a, ch1.ID, true)
		awaitRemoteChannel(t, a, ch2.ID, true)
		awaitLink(t, func() bool {
			r := remoteRow(a.list(t), remoteB.ID)
			return r.OutboundConnected && r.InboundConnected
		})

		a.request(t, http.MethodGet, "/api/v1/channels/"+string(ch2.ID), a.admin, "", http.StatusOK)
		a.request(t, http.MethodGet, "/api/v1/channels/"+string(ch2.ID)+"/directory", a.admin, "", http.StatusOK)
		a.request(t, http.MethodGet, "/api/v1/channels/"+string(ch2.ID)+"/tools", a.admin, "", http.StatusOK)

		prevRaw := a.request(t, http.MethodGet, "/api/v1/remotes/"+remoteB.ID+"/removal-preview", a.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}

		stream := subscribeLinkEvents(t, a, a.admin)
		a.request(t, http.MethodDelete, "/api/v1/remotes/"+remoteB.ID+"?mode=standard&revision="+prevEnv.Data.Revision, a.admin, "", http.StatusOK)

		removedSeen := make(map[string]bool)
		sawFinalRemoved := false
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		for !sawFinalRemoved {
			select {
			case frame := <-stream.frames:
				if frame.Type == "channel.removed" {
					var payload struct {
						ChannelID string `json:"channelID"`
					}
					if err := json.Unmarshal(frame.Data, &payload); err != nil {
						t.Fatalf("unmarshal channel.removed: %v", err)
					}
					removedSeen[payload.ChannelID] = true
					continue
				}
				if frame.Type == "remote.updated" {
					var payload struct {
						RemoteID string `json:"remoteID"`
						Reason   string `json:"reason"`
					}
					if err := json.Unmarshal(frame.Data, &payload); err != nil {
						t.Fatalf("unmarshal remote.updated: %v", err)
					}
					if payload.RemoteID != remoteB.ID {
						continue
					}
					if payload.Reason == "outbound_disconnected" || payload.Reason == "inbound_disconnected" {
						t.Fatalf("R3-M1: unexpected intermediate %q frame during online removal (removedSeen=%v)", payload.Reason, removedSeen)
					}
					if !removedSeen[string(ch1.ID)] || !removedSeen[string(ch2.ID)] {
						t.Fatalf("R3-M1: remote.updated(%s) arrived before all channel.removed frames (seen=%v, want=%s,%s)", payload.Reason, removedSeen, ch1.ID, ch2.ID)
					}
					if payload.Reason == "removed" {
						sawFinalRemoved = true
					}
				}
			case wsErr := <-stream.failures:
				t.Fatalf("ws error during online removal: %v", wsErr)
			case <-deadline.C:
				t.Fatalf("timed out waiting for removal sequence (removedSeen=%v)", removedSeen)
			}
		}

		hC := databasetest.Open(t, h.Backend())
		c := newLinkInstance(t, hC)
		addCRaw, _ := json.Marshal(AddRemoteReq{URL: c.server.URL, Key: c.admin, Alias: new("r3-disc")})
		cRespRaw := a.request(t, http.MethodPost, "/api/v1/remotes", a.admin, string(addCRaw), http.StatusOK)
		var cRespEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(cRespRaw, &cRespEnv); err != nil {
			t.Fatal(err)
		}
		remoteC := cRespEnv.Data
		awaitLink(t, func() bool {
			return remoteRow(a.list(t), remoteC.ID).OutboundConnected
		})

		discStream := subscribeLinkEvents(t, a, a.admin)
		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteC.ID+"/disconnect", a.admin, `{"direction":"outbound"}`, http.StatusOK)

		sawOutboundDisconnected := false
		discTimer := time.NewTimer(3 * time.Second)
		defer discTimer.Stop()
		for !sawOutboundDisconnected {
			select {
			case frame := <-discStream.frames:
				if frame.Type != "remote.updated" {
					continue
				}
				var payload struct {
					RemoteID string `json:"remoteID"`
					Reason   string `json:"reason"`
				}
				if json.Unmarshal(frame.Data, &payload) == nil && payload.RemoteID == remoteC.ID && payload.Reason == "outbound_disconnected" {
					sawOutboundDisconnected = true
				}
			case wsErr := <-discStream.failures:
				t.Fatalf("ws error during normal disconnect: %v", wsErr)
			case <-discTimer.C:
				t.Fatalf("normal disconnect did not emit remote.updated(outbound_disconnected) for %s", remoteC.ID)
			}
		}
	})
}

// TestR4M1StaleRemoval409PreservesConcurrentInboundDisconnectNotifications verifies R4-M1:
//   - While B's RemoveRemoteDevice is paused in its pre-read barrier for a stale revision, A disconnects outbound;
//   - After releasing the barrier, B's DELETE returns 409 Conflict;
//   - B's admin WS still receives both channel.status(online=false) and remote.updated(inbound_disconnected),
//     and A can reconnect cleanly afterward.
func TestR4M1StaleRemoval409PreservesConcurrentInboundDisconnectNotifications(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		hB := databasetest.Open(t, h.Backend())
		var armed atomic.Bool
		entered := make(chan struct{})
		release := make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		cbName := "test:r4m1_stale_remove_barrier"
		if err := hB.Read().Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "mornings" {
				return
			}
			if !slices.Equal(tx.Statement.Selects, []string{"id, local, accessor"}) {
				return
			}
			if armed.CompareAndSwap(true, false) {
				close(entered)
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(releaseOnce)

		a := newLinkInstance(t, h)
		b := newLinkInstance(t, hB)
		aMorning, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ch1 := attachLinkedSource(t, a, "r4m1-ch1")
		ch2 := attachLinkedSource(t, a, "r4m1-ch2")
		remoteB := a.add(t, b, b.admin)
		a.request(t, http.MethodPut, "/api/v1/remotes/"+remoteB.ID+"/shares", a.admin,
			`{"channelPermissions":[{"channelID":"`+string(ch1.ID)+`","readOnly":true}]}`, http.StatusOK)
		awaitRemoteChannel(t, b, ch1.ID, true)

		prev1Raw := b.request(t, http.MethodGet, "/api/v1/remotes/"+string(aMorning.ID)+"/removal-preview", b.admin, "", http.StatusOK)
		var prev1Env struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prev1Raw, &prev1Env); err != nil {
			t.Fatal(err)
		}

		a.request(t, http.MethodPut, "/api/v1/remotes/"+remoteB.ID+"/shares", a.admin,
			`{"channelPermissions":[{"channelID":"`+string(ch1.ID)+`","readOnly":true},{"channelID":"`+string(ch2.ID)+`","readOnly":true}]}`, http.StatusOK)
		awaitRemoteChannel(t, b, ch2.ID, true)
		awaitLink(t, func() bool {
			raw := b.request(t, http.MethodGet, "/api/v1/remotes/"+string(aMorning.ID)+"/removal-preview", b.admin, "", http.StatusOK)
			var env struct {
				Data RemoteRemovalPreviewResp `json:"data"`
			}
			return json.Unmarshal(raw, &env) == nil && env.Data.Revision != prev1Env.Data.Revision
		})

		streamB := subscribeLinkEvents(t, b, b.admin)
		armed.Store(true)

		delStatus := make(chan int, 1)
		go func() {
			req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodDelete,
				b.server.URL+"/api/v1/remotes/"+string(aMorning.ID)+"?mode=standard&revision="+prev1Env.Data.Revision, nil)
			if reqErr != nil {
				delStatus <- 0
				return
			}
			req.Header.Set("Authorization", "Bearer "+b.admin)
			resp, doErr := b.server.Client().Do(req)
			if doErr != nil {
				delStatus <- 0
				return
			}
			_ = resp.Body.Close()
			delStatus <- resp.StatusCode
		}()

		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("RemoveRemoteDevice did not reach pre-read barrier")
		}

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB.ID+"/disconnect", a.admin, `{"direction":"outbound"}`, http.StatusOK)
		awaitLink(t, func() bool {
			return !remoteRow(b.list(t), string(aMorning.ID)).InboundConnected
		})
		time.Sleep(50 * time.Millisecond)

		releaseOnce()
		select {
		case code := <-delStatus:
			if code != http.StatusConflict {
				t.Fatalf("expected 409 Conflict for stale removal preview, got %d", code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for stale DELETE response")
		}

		sawCh1Offline := false
		sawInboundDisconnected := false
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		for !sawCh1Offline || !sawInboundDisconnected {
			select {
			case frame := <-streamB.frames:
				if frame.Type == "channel.status" && frame.Source == "/channels/"+string(ch1.ID) {
					var payload struct {
						Online bool `json:"online"`
					}
					if json.Unmarshal(frame.Data, &payload) == nil && !payload.Online {
						sawCh1Offline = true
					}
				}
				if frame.Type == "remote.updated" {
					var payload struct {
						RemoteID string `json:"remoteID"`
						Reason   string `json:"reason"`
					}
					if json.Unmarshal(frame.Data, &payload) == nil && payload.RemoteID == string(aMorning.ID) && payload.Reason == "inbound_disconnected" {
						sawInboundDisconnected = true
					}
				}
			case wsErr := <-streamB.failures:
				t.Fatalf("ws error on B: %v", wsErr)
			case <-deadline.C:
				t.Fatalf("R4-M1: missed notifications after 409 stale removal (sawCh1Offline=%v, sawInboundDisconnected=%v)", sawCh1Offline, sawInboundDisconnected)
			}
		}

		a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB.ID+"/connect", a.admin, `{"direction":"outbound"}`, http.StatusOK)
		awaitLink(t, func() bool {
			return remoteRow(b.list(t), string(aMorning.ID)).InboundConnected
		})
		awaitRemoteChannel(t, b, ch1.ID, true)
	})
}
