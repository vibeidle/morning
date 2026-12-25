package http

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestLinkV2StripPrivateFieldsAndPassthroughPayload(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		owner := newLinkInstance(t, h)
		ch, err := owner.store.SaveInfo(t.Context(), model.Channel{
			RequestedChannelID: "ch_pr1v12",
			ChannelType:        "discord",
			AccountID:          "dc_owner",
			SelfID:             "uid_owner",
			DisplayName:        "Owner Discord",
			Payload:            mustJSON(t, map[string]any{"privileged": true}),
			Finger:             "f1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.store.UpdateChannelNames(t.Context(), ch.ID, model.ChannelChanges{
			Alias:   new("my-secret-alias"),
			Comment: new("private owner note"),
		}); err != nil {
			t.Fatal(err)
		}

		localRaw := owner.request(t, http.MethodGet, "/api/v1/channels/"+string(ch.ID), owner.admin, "", http.StatusOK)
		if !strings.Contains(string(localRaw), "my-secret-alias") || !strings.Contains(string(localRaw), "private owner note") {
			t.Fatalf("local channel resp missing local fields: %s", localRaw)
		}

		req, err := http.NewRequestWithContext(auth.WithPrincipal(t.Context(), auth.NewAPIKeyPrincipal(auth.APIKeyGrant{ID: "key_test", Admin: true})), http.MethodGet, "/api/v1/channels/"+string(ch.ID), nil)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		owner.api.LinkHandler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("link channel status = %d: %s", w.Code, w.Body.String())
		}
		var env struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Data.Alias != "" || env.Data.Comment != "" {
			t.Fatalf("link channel leaked private fields: alias=%q comment=%q", env.Data.Alias, env.Data.Comment)
		}
		if !strings.Contains(string(env.Data.Payload), `"privileged":true`) {
			t.Fatalf("link channel dropped payload: %s", string(env.Data.Payload))
		}
	})
}

func TestLinkV2EndToEndOffersEnablementDisconnectRemovalSharesClaimsAndAPIKeyLinks(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, hA *database.Handle) {
		hB := databasetest.Open(t, hA.Backend())
		nodeA := newLinkInstance(t, hA)
		nodeB := newLinkInstance(t, hB)

		keyB, err := nodeB.keys.Create(t.Context(), &model.APIKey{
			Name:          "for-nodeA",
			AllChannels:   true,
			MorningAccess: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		regRaw := nodeB.request(t, http.MethodPost, "/api/channel", nodeB.admin, `{"protocolVersion":1,"finger":"fg-b","channelType":"discord","accountID":"dc_b1","selfID":"uid_b1","displayName":"B Discord","avatarURL":"","payload":{"privileged":true},"requestedChannelID":"ch_b1wx92"}`, http.StatusOK)
		var regEnv struct {
			Data RegistrationResp `json:"data"`
		}
		if err := json.Unmarshal(regRaw, &regEnv); err != nil {
			t.Fatal(err)
		}
		if regEnv.Data.ChannelID != "ch_b1wx92" {
			t.Fatalf("registered channelID = %q, want ch_b1wx92", regEnv.Data.ChannelID)
		}
		if err := nodeB.store.SetChannelToolsSnapshot(t.Context(), "ch_b1wx92", []model.ChannelToolSnapshot{{Name: "channel.info", ReadOnly: true}}); err != nil {
			t.Fatal(err)
		}

		addRaw := nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeB.server.URL+`","key":"`+keyB.Key+`"}`, http.StatusOK)
		var addEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(addRaw, &addEnv); err != nil {
			t.Fatal(err)
		}
		bID := addEnv.Data.ID
		if addEnv.Data.PeerAcceptsShares == nil || !*addEnv.Data.PeerAcceptsShares {
			t.Fatalf("PeerAcceptsShares = %v, want true", addEnv.Data.PeerAcceptsShares)
		}

		listRaw := nodeA.request(t, http.MethodGet, "/api/v1/remotes", nodeA.admin, "", http.StatusOK)
		var listEnv struct {
			Data RemotesResp `json:"data"`
		}
		if err := json.Unmarshal(listRaw, &listEnv); err != nil {
			t.Fatal(err)
		}
		if len(listEnv.Data.Items) != 1 || listEnv.Data.Items[0].ID != bID || listEnv.Data.Items[0].Local {
			t.Fatalf("remotes list = %+v, want only remote B", listEnv.Data.Items)
		}

		deadline := time.Now().Add(3 * time.Second)
		var offers []RemoteChannelOfferResp
		for time.Now().Before(deadline) {
			raw := nodeA.request(t, http.MethodGet, "/api/v1/remotes/"+bID+"/channels", nodeA.admin, "", http.StatusOK)
			var env struct {
				Data RemoteChannelsResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil && len(env.Data.Items) == 1 {
				offers = env.Data.Items
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(offers) != 1 || offers[0].ChannelID != "ch_b1wx92" || offers[0].EnablementState != model.ChannelEnablementUndecided {
			t.Fatalf("peer offers = %+v, want ch_b1wx92 undecided", offers)
		}

		chsBefore := nodeA.request(t, http.MethodGet, "/api/v1/channels", nodeA.admin, "", http.StatusOK)
		if strings.Contains(string(chsBefore), "ch_b1wx92") {
			t.Fatalf("undecided remote channel leaked into GET /api/v1/channels: %s", chsBefore)
		}

		nodeA.request(t, http.MethodPatch, "/api/v1/remotes/"+bID+"/channels", nodeA.admin, `{"updates":[{"channelID":"ch_b1wx92","state":"enabled"}]}`, http.StatusOK)

		chRaw := nodeA.request(t, http.MethodGet, "/api/v1/channels/ch_b1wx92", nodeA.admin, "", http.StatusOK)
		var chEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(chRaw, &chEnv); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(chEnv.Data.Payload), `"privileged":true`) || chEnv.Data.Source == nil || chEnv.Data.Source.OwnerMorningID != bID || chEnv.Data.EffectivePermission != "read_write" || chEnv.Data.OwnershipState != "confirmed" {
			t.Fatalf("enriched ChannelResp = %+v", chEnv.Data)
		}

		keysRaw := nodeB.request(t, http.MethodGet, "/api/v1/apikeys/"+string(keyB.ID), nodeB.admin, "", http.StatusOK)
		var keyEnv struct {
			Data APIKeyResp `json:"data"`
		}
		if err := json.Unmarshal(keysRaw, &keyEnv); err != nil {
			t.Fatal(err)
		}
		if len(keyEnv.Data.LinkedDevices) != 1 {
			t.Fatalf("APIKeyResp.LinkedDevices = %+v, want 1", keyEnv.Data.LinkedDevices)
		}
		aID := keyEnv.Data.LinkedDevices[0].ID

		accessRaw := nodeB.request(t, http.MethodGet, "/api/v1/channels/ch_b1wx92/access", nodeB.admin, "", http.StatusOK)
		if !strings.Contains(string(accessRaw), aID) {
			t.Fatalf("channel access missing linked device %s: %s", aID, accessRaw)
		}

		nodeB.request(t, http.MethodPost, "/api/v1/remotes/"+aID+"/allow-shares", nodeB.admin, `{"allow":false}`, http.StatusOK)
		updatedKeyB, err := nodeB.keys.Get(t.Context(), keyB.ID)
		if err != nil || updatedKeyB.MorningAccess {
			t.Fatalf("MorningAccess after allow-shares=false = %v, %v", updatedKeyB.MorningAccess, err)
		}

		nodeB.request(t, http.MethodPost, "/api/v1/remotes/"+aID+"/disconnect", nodeB.admin, `{"direction":"inbound"}`, http.StatusOK)
		aMorning, _ := nodeA.store.Morning(t.Context())
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, nodeB.server.URL+link.Path, nil)
		req.Header.Set("Authorization", "Bearer "+keyB.Key)
		req.Header.Set(link.IdentityHeader, link.EncodeIdentity(link.Identity{ID: aMorning.ID, Name: aMorning.Name, Version: link.Version}))
		resp, err := nodeB.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusLocked || resp.Header.Get(link.ReasonHeader) != link.ReasonPeerPaused {
			t.Fatalf("paused inbound status=%d reason=%q, want 423 / peer_paused", resp.StatusCode, resp.Header.Get(link.ReasonHeader))
		}
		nodeB.request(t, http.MethodPost, "/api/v1/remotes/"+aID+"/connect", nodeB.admin, `{"direction":"inbound"}`, http.StatusOK)

		prevRaw := nodeA.request(t, http.MethodGet, "/api/v1/remotes/"+bID+"/removal-preview", nodeA.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}
		if len(prevEnv.Data.ExclusiveChannels) != 1 || prevEnv.Data.ExclusiveChannels[0].ChannelID != "ch_b1wx92" || prevEnv.Data.Revision == "" {
			t.Fatalf("removal preview = %+v", prevEnv.Data)
		}
		nodeA.request(t, http.MethodDelete, "/api/v1/remotes/"+bID+"?mode=standard&revision="+prevEnv.Data.Revision, nodeA.admin, "", http.StatusOK)

		listAfter := nodeA.request(t, http.MethodGet, "/api/v1/remotes", nodeA.admin, "", http.StatusOK)
		if err := json.Unmarshal(listAfter, &listEnv); err != nil || len(listEnv.Data.Items) != 0 {
			t.Fatalf("remotes after removal = %+v, err=%v", listEnv.Data.Items, err)
		}
		if _, err := nodeA.store.ChannelTombstone(t.Context(), "ch_b1wx92"); err != nil {
			t.Fatalf("expected tombstone after one-step removal: %v", err)
		}
	})
}

func mustJSON(t *testing.T, v any) sqltype.JSON {
	t.Helper()
	out, err := sqltype.EncodeJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestLinkV2ReplaceIdentityAndClaimsHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, hA *database.Handle) {
		hB1 := databasetest.Open(t, hA.Backend())
		hB2 := databasetest.Open(t, hA.Backend())
		nodeA := newLinkInstance(t, hA)
		nodeB1 := newLinkInstance(t, hB1)

		addRaw := nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeB1.server.URL+`","key":"`+nodeB1.admin+`"}`, http.StatusOK)
		var addEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(addRaw, &addEnv); err != nil {
			t.Fatal(err)
		}
		b1ID := addEnv.Data.ID
		b1URL := nodeB1.server.URL
		addr := nodeB1.server.Listener.Addr().String()

		nodeB1.stop()
		nodeB2 := newLinkInstance(t, hB2)
		nodeB2.stop()
		nodeB2.start(t, addr)
		b2Morning, err := nodeB2.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		conflictRaw := nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+b1URL+`","key":"`+nodeB2.admin+`"}`, http.StatusConflict)
		if !strings.Contains(string(conflictRaw), string(b2Morning.ID)) {
			t.Fatalf("expected candidate morningID %s in 409 body: %s", b2Morning.ID, conflictRaw)
		}

		repRaw := nodeA.request(t, http.MethodPost, "/api/v1/remotes/"+b1ID+"/replace", nodeA.admin, `{"key":"`+nodeB2.admin+`","expectedMorningID":"`+string(b2Morning.ID)+`"}`, http.StatusOK)
		var repEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(repRaw, &repEnv); err != nil {
			t.Fatal(err)
		}
		if repEnv.Data.ID != string(b2Morning.ID) || !repEnv.Data.OutboundConnected {
			t.Fatalf("replace resp = %+v, want id=%s connected", repEnv.Data, b2Morning.ID)
		}

		_, err = nodeA.store.SaveRemoteChannelsV2(t.Context(), b2Morning.ID, []model.RemoteChannel{{
			Channel:     model.Channel{ID: "ch_c1a1m2", MorningID: b2Morning.ID, ChannelType: "discord", AccountID: "a1", SelfID: "dc_same", Name: "Sales"},
			MorningName: "B2",
		}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		otherOwner := nodeB1.store
		b1Morning, _ := otherOwner.Morning(t.Context())
		_, err = nodeA.store.SaveRemoteChannelsV2(t.Context(), b1Morning.ID, []model.RemoteChannel{{
			Channel:     model.Channel{ID: "ch_c1a1m2", MorningID: b1Morning.ID, ChannelType: "discord", AccountID: "a2", SelfID: "dc_same", Name: "SalesOld"},
			MorningName: "B1",
		}}, nil)
		if err != nil {
			t.Fatal(err)
		}

		claimsRaw := nodeA.request(t, http.MethodGet, "/api/v1/channel-claims", nodeA.admin, "", http.StatusOK)
		var claimsEnv struct {
			Data ChannelOwnershipClaimsResp `json:"data"`
		}
		if err := json.Unmarshal(claimsRaw, &claimsEnv); err != nil {
			t.Fatal(err)
		}
		if len(claimsEnv.Data.Items) != 1 || claimsEnv.Data.Items[0].ChannelID != "ch_c1a1m2" {
			t.Fatalf("claims = %+v", claimsEnv.Data.Items)
		}
		cl := claimsEnv.Data.Items[0]

		resRaw := nodeA.request(t, http.MethodPost, "/api/v1/channel-claims/"+cl.ID+"/resolve", nodeA.admin, `{"action":"take_over","revision":1}`, http.StatusOK)
		if !strings.Contains(string(resRaw), `"status":"resolved"`) {
			t.Fatalf("resolve resp = %s", resRaw)
		}
		ch, err := nodeA.store.Channel(t.Context(), "ch_c1a1m2")
		if err != nil || ch.MorningID != b1Morning.ID {
			t.Fatalf("channel after take_over = %+v, %v; want owner %s", ch, err, b1Morning.ID)
		}
	})
}
