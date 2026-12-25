package http

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestReviewM9LocalRecoveryConflictAndReassignID(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)
		reqID := "ch_a3k9m2"

		inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f1","channelType":"fixture","accountID":"acct-1","selfID":"uid_alice","displayName":"Alice","avatarURL":"","requestedChannelID":"`+reqID+`"}`,
			http.StatusOK)

		inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f2","channelType":"fixture","accountID":"acct-1-new","selfID":"uid_alice","displayName":"Alice Updated","avatarURL":"","requestedChannelID":"`+reqID+`"}`,
			http.StatusOK)

		inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f3","channelType":"fixture","accountID":"acct-2","selfID":"uid_bob","displayName":"Bob Intruder","avatarURL":"","requestedChannelID":"`+reqID+`"}`,
			http.StatusConflict)

		chBefore, err := inst.store.Channel(t.Context(), reqID)
		if err != nil {
			t.Fatal(err)
		}
		if chBefore.SelfID != "uid_alice" || chBefore.DisplayName != "Alice Updated" {
			t.Fatalf("conflicting registration modified existing channel: %+v", chBefore)
		}

		if err := inst.store.SaveContact(t.Context(), model.Contact{ChannelID: base.ChannelID(reqID), ID: "c1", Name: "Client", DisplayName: "Client", SortName: "client"}); err != nil {
			t.Fatal(err)
		}
		uri := "morning://channels/" + reqID + "/contacts/c1"
		if _, err := inst.store.UpsertIdentityNote(t.Context(), uri, "keep on old id", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}

		rawReassigned := inst.request(t, http.MethodPost, "/api/v1/channels/"+reqID+"/reassign-id", inst.admin, "", http.StatusOK)
		var env struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(rawReassigned, &env); err != nil {
			t.Fatal(err)
		}
		newID := env.Data.ID
		if newID == reqID || len(newID) <= len(reqID) {
			t.Fatalf("expected longer reassigned ID, got %q (old %q)", newID, reqID)
		}
		ident, err := inst.store.Identity(t.Context(), uri)
		if err != nil || ident.Note != "keep on old id" {
			t.Fatalf("historical note must remain on old ID: ident=%+v err=%v", ident, err)
		}
	})
}

func TestReviewM10DeviceIdentityReplacePreviewSeparateAndNoGhostPath(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		ch1 := attachLinkedSource(t, b, "reinstall-acct")
		keyB := allReadKey(t, b)
		remoteB := a.add(t, b, keyB.Key)
		awaitRemoteChannel(t, a, ch1.ID, true)
		addr := b.server.Listener.Addr().String()
		b.stop()

		hB2 := databasetest.Open(t, h.Backend())
		b2 := newLinkInstance(t, hB2)
		b2.stop()
		b2.start(t, addr)
		keyB2 := allReadKey(t, b2)
		raw409 := a.request(t, http.MethodPost, "/api/v1/remotes", a.admin, `{"url":"`+b2.server.URL+`","key":"`+keyB2.Key+`"}`, http.StatusConflict)
		var errEnv struct {
			Data struct {
				Candidate model.RemoteIdentityCandidate `json:"candidate"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw409, &errEnv); err != nil {
			t.Fatal(err)
		}
		if errEnv.Data.Candidate.PreviousMorningID != base.MorningID(remoteB.ID) || len(errEnv.Data.Candidate.MatchedChannels) != 0 {
			t.Fatalf("empty replacement device must report 0 matchedChannels: %+v", errEnv.Data.Candidate)
		}

		rawRep := a.request(t, http.MethodPost, "/api/v1/remotes/"+remoteB.ID+"/replace", a.admin, `{"key":"`+keyB2.Key+`","mode":"replace","expectedMorningID":"`+string(errEnv.Data.Candidate.NewMorningID)+`"}`, http.StatusOK)
		var repEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(rawRep, &repEnv); err != nil {
			t.Fatal(err)
		}
		b2ID := repEnv.Data.ID

		var chB2 model.Channel
		_ = channeltest.Connect(t, b2.channels, linkedSource{account: "reinstall-acct"}, func(_ context.Context, row model.Channel) (model.Channel, error) {
			chB2 = row
			return row, nil
		})
		awaitRemoteChannel(t, a, chB2.ID, true)

		rawPrev := a.request(t, http.MethodGet, "/api/v1/remotes/"+b2ID+"/removal-preview", a.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(rawPrev, &prevEnv); err != nil {
			t.Fatal(err)
		}
		if len(prevEnv.Data.ExclusiveChannels) != 1 || len(prevEnv.Data.MultiPathChannels) != 0 {
			t.Fatalf("replaced old device polluted multi-path preview: excl=%+v multi=%+v", prevEnv.Data.ExclusiveChannels, prevEnv.Data.MultiPathChannels)
		}

		addr2 := b2.server.Listener.Addr().String()
		b2.stop()
		hB3 := databasetest.Open(t, h.Backend())
		b3 := newLinkInstance(t, hB3)
		b3.stop()
		b3.start(t, addr2)
		keyB3 := allReadKey(t, b3)
		b3Morning, err := b3.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rawSep := a.request(t, http.MethodPost, "/api/v1/remotes/"+b2ID+"/replace", a.admin, `{"key":"`+keyB3.Key+`","mode":"keep_separate","expectedMorningID":"`+string(b3Morning.ID)+`"}`, http.StatusOK)
		var sepEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(rawSep, &sepEnv); err != nil {
			t.Fatal(err)
		}
		b3ID := sepEnv.Data.ID

		list := a.list(t)
		oldRow := remoteRow(list, b2ID)
		newRow := remoteRow(list, b3ID)
		if oldRow.ID == "" || !oldRow.OutboundPaused || oldRow.OutboundConnected || oldRow.URL != "" {
			t.Fatalf("keep_separate must retain old device as disconnected: %+v", oldRow)
		}
		if newRow.ID == "" || !newRow.OutboundConnected {
			t.Fatalf("keep_separate must connect new separate device: %+v", newRow)
		}
	})
}

func TestReviewAPIKeyEmptyNameAutoGenerated(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)
		raw := inst.request(t, http.MethodPost, "/api/v1/apikeys", inst.admin, `{"name":"","morningAccess":true}`, http.StatusCreated)
		var env struct {
			Data struct {
				Name string `json:"name"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(env.Data.Name, "Device Link ") {
			t.Fatalf("expected auto-generated default name, got %q", env.Data.Name)
		}
	})
}
