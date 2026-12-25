package http

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestReviewWave2BackendContracts(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB := linkPair(t, h)
		ctx := t.Context()

		selfRaw := nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeA.server.URL+`","key":"`+nodeA.admin+`"}`, http.StatusConflict)
		var selfEnv struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(selfRaw, &selfEnv); err != nil {
			t.Fatalf("decode self-link error: %v", err)
		}
		if selfEnv.Code != "link.self" {
			t.Fatalf("self-link code = %q, want link.self (body=%s)", selfEnv.Code, string(selfRaw))
		}

		stream := subscribeLinkEvents(t, nodeA, nodeA.admin)

		keyB1, err := nodeB.keys.Create(ctx, &model.APIKey{
			Name:          "b-key-1",
			AllChannels:   true,
			MorningAccess: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		keyB2, err := nodeB.keys.Create(ctx, &model.APIKey{
			Name:          "b-key-2",
			AllChannels:   true,
			MorningAccess: true,
		})
		if err != nil {
			t.Fatal(err)
		}

		addRaw := nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeB.server.URL+`","key":"`+keyB1.Key+`"}`, http.StatusOK)
		var addEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(addRaw, &addEnv); err != nil {
			t.Fatalf("decode addRemote: %v", err)
		}
		bID := addEnv.Data.ID

		sawRemoteUpdated := false
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		for !sawRemoteUpdated {
			select {
			case frame := <-stream.frames:
				if frame.Type == "remote.updated" && strings.Contains(frame.Source, bID) {
					sawRemoteUpdated = true
				}
			case err := <-stream.failures:
				t.Fatalf("ws error: %v", err)
			case <-deadline.C:
				t.Fatalf("timed out waiting for remote.updated WS event for %s", bID)
			}
		}

		dupRaw := nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeB.server.URL+`","key":"`+keyB2.Key+`"}`, http.StatusConflict)
		var dupEnv struct {
			Code string `json:"code"`
			Data struct {
				RemoteID   string `json:"remoteID"`
				RemoteName string `json:"remoteName"`
			} `json:"data"`
		}
		if err := json.Unmarshal(dupRaw, &dupEnv); err != nil {
			t.Fatalf("decode duplicate error: %v", err)
		}
		if dupEnv.Code != "link.duplicate" || dupEnv.Data.RemoteID != bID {
			t.Fatalf("duplicate error = %+v, want code=link.duplicate remoteID=%s (body=%s)", dupEnv, bID, string(dupRaw))
		}

		updRaw := nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeB.server.URL+`","key":"`+keyB2.Key+`","updateKey":true}`, http.StatusOK)
		var updEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(updRaw, &updEnv); err != nil {
			t.Fatalf("decode updateKey: %v", err)
		}
		if updEnv.Data.ID != bID || !updEnv.Data.OutboundConnected {
			t.Fatalf("updateKey resp = %+v, want ID=%s outboundConnected=true", updEnv.Data, bID)
		}

		chRemote := base.NewChannelID()
		_, err = nodeA.store.SaveRemoteChannelsV2(ctx, base.MorningID(bID), []model.RemoteChannel{{
			Channel: model.Channel{
				ID:          chRemote,
				MorningID:   base.MorningID(bID),
				ChannelType: "discord",
				AccountID:   "dc-w2",
				SelfID:      "self-w2",
				Name:        "Sales Discord",
				DisplayName: "Sales Discord",
			},
			MorningName: "NodeB",
			Online:      false,
		}}, nil)
		if err != nil {
			t.Fatalf("SaveRemoteChannelsV2: %v", err)
		}
		if err := nodeA.store.SetChannelEnablement(ctx, chRemote, model.ChannelEnablementEnabled); err != nil {
			t.Fatalf("SetChannelEnablement: %v", err)
		}
		if err := nodeA.store.SaveContact(ctx, model.Contact{
			ChannelID:   chRemote,
			ID:          "c-alice",
			Name:        "Alice Offline",
			DisplayName: "Alice Offline",
			SortName:    "alice",
			IsContact:   true,
		}); err != nil {
			t.Fatalf("SaveContact: %v", err)
		}
		contactURI := "morning://channels/" + string(chRemote) + "/contacts/c-alice"
		nodeA.request(t, http.MethodPost, "/api/v1/identities/annotate", nodeA.admin, `{"uris":["`+contactURI+`"],"note":"Important lead"}`, http.StatusOK)

		dirRaw := nodeA.request(t, http.MethodGet, "/api/v1/directory?keyword=Alice", nodeA.admin, "", http.StatusOK)
		if !strings.Contains(string(dirRaw), `"channelOnline":false`) {
			t.Fatalf("directory JSON missing explicit channelOnline:false: %s", string(dirRaw))
		}
		if !strings.Contains(string(dirRaw), `"channelName":"Sales Discord"`) {
			t.Fatalf("directory JSON missing channelName: %s", string(dirRaw))
		}
		detailRaw := nodeA.request(t, http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(contactURI), nodeA.admin, "", http.StatusOK)
		if !strings.Contains(string(detailRaw), `"channelOnline":false`) {
			t.Fatalf("identity detail JSON missing explicit channelOnline:false: %s", string(detailRaw))
		}

		rulesJSON, _ := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: chRemote}})
		actionJSON, _ := sqltype.EncodeJSON(map[string]any{"kind": "agent", "prompt": "hi"})
		emptySenders, _ := sqltype.EncodeJSON(model.SenderSelection{})
		emptyList, _ := sqltype.ParseJSON([]byte(`[]`))
		auto := &model.Automation{
			ID:             base.NewTaskID(),
			Subject:        "admin",
			Name:           "Daily Digest Rule",
			Trigger:        "message",
			Enabled:        true,
			Senders:        emptySenders,
			SessionRules:   rulesJSON,
			MessageFilters: emptyList,
			Action:         actionJSON,
		}
		if err := nodeA.store.CreateAutomation(ctx, auto); err != nil {
			t.Fatalf("CreateAutomation: %v", err)
		}
		prevRaw := nodeA.request(t, http.MethodGet, "/api/v1/remotes/"+bID+"/removal-preview", nodeA.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatalf("decode removal preview: %v", err)
		}
		if prevEnv.Data.Impact.Automations != 1 || len(prevEnv.Data.AffectedAutomations) != 1 || prevEnv.Data.AffectedAutomations[0].Name != "Daily Digest Rule" {
			t.Fatalf("removal preview affectedAutomations = %+v (impact=%+v)", prevEnv.Data.AffectedAutomations, prevEnv.Data.Impact)
		}

		nodeA.request(t, http.MethodDelete, "/api/v1/remotes/"+bID+"?mode=standard&revision="+prevEnv.Data.Revision, nodeA.admin, "", http.StatusOK)
		archRaw := nodeA.request(t, http.MethodGet, "/api/v1/directory?archived=true&keyword=Alice", nodeA.admin, "", http.StatusOK)
		if !strings.Contains(string(archRaw), `"channelName":"Sales Discord"`) {
			t.Fatalf("archived directory JSON missing tombstone channelName: %s", string(archRaw))
		}
		archDetailRaw := nodeA.request(t, http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(contactURI), nodeA.admin, "", http.StatusOK)
		if !strings.Contains(string(archDetailRaw), `"channelName":"Sales Discord"`) {
			t.Fatalf("archived identity detail JSON missing tombstone channelName: %s", string(archDetailRaw))
		}
	})
}

// TestReviewWave2M14RemovalRevisionGuardsSharedKeyAndAutomationSwap verifies that stale removal previews
// return 409 when a dedicated key becomes shared or when an affected automation is swapped with another one.
func TestReviewWave2M14RemovalRevisionGuardsSharedKeyAndAutomationSwap(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB, nodeC := linkTriple(t, h)
		ctx := t.Context()

		sharedKey, err := nodeB.keys.Create(ctx, &model.APIKey{
			Name:          "shared-device-key",
			AllChannels:   true,
			MorningAccess: true,
		})
		if err != nil {
			t.Fatal(err)
		}

		addHop(t, nodeA, nodeB, sharedKey.Key)
		morningA, err := nodeA.store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		morningC, err := nodeC.store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		aID := string(morningA.ID)
		cID := string(morningC.ID)

		var prev1 RemoteRemovalPreviewResp
		deadline := time.Now().Add(3 * time.Second)
		for {
			raw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/removal-preview", nodeB.admin, "", http.StatusOK)
			var env struct {
				Data RemoteRemovalPreviewResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil && env.Data.APIKey != nil && env.Data.APIKey.ID == string(sharedKey.ID) && env.Data.APIKey.Dedicated {
				prev1 = env.Data
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for dedicated key preview on B: %s", string(raw))
			}
			time.Sleep(15 * time.Millisecond)
		}

		addHop(t, nodeC, nodeB, sharedKey.Key)
		var prev2 RemoteRemovalPreviewResp
		deadline = time.Now().Add(3 * time.Second)
		for {
			raw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/removal-preview", nodeB.admin, "", http.StatusOK)
			var env struct {
				Data RemoteRemovalPreviewResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil && env.Data.APIKey != nil && !env.Data.APIKey.Dedicated && len(env.Data.APIKey.OtherDevices) == 1 && env.Data.APIKey.OtherDevices[0].ID == cID {
				prev2 = env.Data
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for shared key preview on B: %s", string(raw))
			}
			time.Sleep(15 * time.Millisecond)
		}
		if prev2.Revision == prev1.Revision {
			t.Fatalf("revision did not change when key became shared: %q", prev1.Revision)
		}

		nodeB.request(t, http.MethodDelete, "/api/v1/remotes/"+aID+"?mode=standard&disableAPIKey=true&revision="+prev1.Revision, nodeB.admin, "", http.StatusConflict)
		gotKey, err := nodeB.keys.Get(ctx, sharedKey.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotKey.Status != model.APIKeyStatusActive {
			t.Fatalf("shared key disabled after stale delete: status=%d", gotKey.Status)
		}
		remRaw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID, nodeB.admin, "", http.StatusOK)
		if !strings.Contains(string(remRaw), aID) {
			t.Fatalf("remote A missing after stale delete: %s", string(remRaw))
		}

		chExcl := base.NewChannelID()
		_, err = nodeB.store.SaveRemoteChannelsV2(ctx, base.MorningID(aID), []model.RemoteChannel{{
			Channel: model.Channel{
				ID:          chExcl,
				MorningID:   base.MorningID(aID),
				ChannelType: "discord",
				AccountID:   "dc-m14",
				SelfID:      "self-m14",
				Name:        "Exclusive Discord",
				DisplayName: "Exclusive Discord",
			},
			MorningName: "NodeA",
			Online:      false,
		}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		rulesJSON, _ := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: chExcl}})
		actionJSON, _ := sqltype.EncodeJSON(map[string]any{"kind": "agent", "prompt": "hi"})
		emptySenders, _ := sqltype.EncodeJSON(model.SenderSelection{})
		emptyList, _ := sqltype.ParseJSON([]byte(`[]`))
		auto1 := &model.Automation{
			ID:             base.NewTaskID(),
			Subject:        "admin",
			Name:           "Rule One",
			Trigger:        "message",
			Enabled:        true,
			Senders:        emptySenders,
			SessionRules:   rulesJSON,
			MessageFilters: emptyList,
			Action:         actionJSON,
		}
		if err := nodeB.store.CreateAutomation(ctx, auto1); err != nil {
			t.Fatal(err)
		}
		prevA1Raw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/removal-preview", nodeB.admin, "", http.StatusOK)
		var prevA1Env struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevA1Raw, &prevA1Env); err != nil {
			t.Fatal(err)
		}
		if prevA1Env.Data.Impact.Automations != 1 {
			t.Fatalf("want 1 affected automation, got %+v", prevA1Env.Data.Impact)
		}
		if err := nodeB.store.DeleteAutomation(ctx, auto1.ID); err != nil {
			t.Fatal(err)
		}
		auto2 := &model.Automation{
			ID:             base.NewTaskID(),
			Subject:        "admin",
			Name:           "Rule Two",
			Trigger:        "message",
			Enabled:        true,
			Senders:        emptySenders,
			SessionRules:   rulesJSON,
			MessageFilters: emptyList,
			Action:         actionJSON,
		}
		if err := nodeB.store.CreateAutomation(ctx, auto2); err != nil {
			t.Fatal(err)
		}
		prevA2Raw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/removal-preview", nodeB.admin, "", http.StatusOK)
		var prevA2Env struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevA2Raw, &prevA2Env); err != nil {
			t.Fatal(err)
		}
		if prevA2Env.Data.Impact.Automations != 1 || prevA2Env.Data.Revision == prevA1Env.Data.Revision {
			t.Fatalf("expected equal count with changed revision: before=%+v after=%+v", prevA1Env.Data.Revision, prevA2Env.Data.Revision)
		}
		nodeB.request(t, http.MethodDelete, "/api/v1/remotes/"+aID+"?mode=standard&revision="+prevA1Env.Data.Revision, nodeB.admin, "", http.StatusConflict)
	})
}

// TestReviewWave2M9StaleUpdateKeyDoesNotRecreateRemovedDevice verifies that a late updateKey request
// fails with 404 after the target device has been removed and leaves the remote device list empty.
func TestReviewWave2M9StaleUpdateKeyDoesNotRecreateRemovedDevice(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB := linkPair(t, h)
		ctx := t.Context()

		keyB1, err := nodeB.keys.Create(ctx, &model.APIKey{Name: "k1", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		keyB2, err := nodeB.keys.Create(ctx, &model.APIKey{Name: "k2", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}

		bID := addHop(t, nodeA, nodeB, keyB1.Key)
		prevRaw := nodeA.request(t, http.MethodGet, "/api/v1/remotes/"+bID+"/removal-preview", nodeA.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}
		nodeA.request(t, http.MethodDelete, "/api/v1/remotes/"+bID+"?mode=standard&revision="+prevEnv.Data.Revision, nodeA.admin, "", http.StatusOK)

		nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeB.server.URL+`","key":"`+keyB2.Key+`","updateKey":true,"remoteID":"`+bID+`"}`, http.StatusNotFound)
		nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeB.server.URL+`","key":"`+keyB2.Key+`","updateKey":true}`, http.StatusNotFound)

		listRaw := nodeA.request(t, http.MethodGet, "/api/v1/remotes", nodeA.admin, "", http.StatusOK)
		var listEnv struct {
			Data RemotesResp `json:"data"`
		}
		if err := json.Unmarshal(listRaw, &listEnv); err != nil {
			t.Fatal(err)
		}
		for _, item := range listEnv.Data.Items {
			if !item.Local {
				t.Fatalf("unexpected recreated remote after stale UpdateKey: %+v", item)
			}
		}
	})
}

// TestReviewWave2M12DisconnectPreviewHasOtherLiveRoute verifies that hasOtherLiveRoute reflects
// live alternate routes rather than offline persisted peer_channel_offers snapshots.
func TestReviewWave2M12DisconnectPreviewHasOtherLiveRoute(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, hub, nodeC := linkTriple(t, h)
		var x model.Channel
		var narrowed atomic.Bool
		channeltest.Connect(t, nodeA.channels, linkedSource{account: "m12-multi", narrowed: &narrowed}, func(_ context.Context, row model.Channel) (model.Channel, error) {
			x = row
			return row, nil
		})

		addHop(t, hub, nodeA, allReadKey(t, nodeA).Key)
		awaitRemoteChannel(t, hub, x.ID, true)
		hubID := addHop(t, nodeC, hub, allReadKey(t, hub).Key)
		aID := addHop(t, nodeC, nodeA, allReadKey(t, nodeA).Key)
		awaitRemoteChannel(t, nodeC, x.ID, true)

		deadline := time.Now().Add(3 * time.Second)
		for {
			raw := nodeC.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/channels", nodeC.admin, "", http.StatusOK)
			var env struct {
				Data RemoteChannelsResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil {
				for _, item := range env.Data.Items {
					if item.ChannelID == string(x.ID) && len(item.OtherPeers) == 1 && item.HasOtherLiveRoute {
						goto pausedCheck
					}
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for live multi-path offer: %s", string(raw))
			}
			time.Sleep(15 * time.Millisecond)
		}

	pausedCheck:
		nodeC.request(t, http.MethodPost, "/api/v1/remotes/"+hubID+"/disconnect", nodeC.admin, `{"direction":"both"}`, http.StatusOK)
		deadline = time.Now().Add(3 * time.Second)
		for {
			raw := nodeC.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/channels", nodeC.admin, "", http.StatusOK)
			var env struct {
				Data RemoteChannelsResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil {
				for _, item := range env.Data.Items {
					if item.ChannelID == string(x.ID) && len(item.OtherPeers) == 1 && item.LiveOnline && !item.HasOtherLiveRoute {
						return
					}
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected hasOtherLiveRoute=false after pausing hub while otherPeers snapshot remains: %s", string(raw))
			}
			time.Sleep(15 * time.Millisecond)
		}
	})
}

// TestReviewWave2M6InitialChannelAckPublishesRemoteUpdated verifies that initial channel share ACK
// emits a remote.updated WS event with reason peer_state.
func TestReviewWave2M6InitialChannelAckPublishesRemoteUpdated(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB := linkPair(t, h)
		ctx := t.Context()
		var x model.Channel
		var narrowed atomic.Bool
		channeltest.Connect(t, nodeA.channels, linkedSource{account: "m6-ack", narrowed: &narrowed}, func(_ context.Context, row model.Channel) (model.Channel, error) {
			x = row
			return row, nil
		})
		keyB, err := nodeB.keys.Create(ctx, &model.APIKey{
			Name:          "b-share-key",
			AllChannels:   true,
			MorningAccess: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		bID := addHop(t, nodeA, nodeB, keyB.Key)
		stream := subscribeLinkEvents(t, nodeA, nodeA.admin)

		nodeA.request(t, http.MethodPut, "/api/v1/remotes/"+bID+"/shares", nodeA.admin, `{"direction":"outbound","channelPermissions":[{"channelID":"`+string(x.ID)+`","readOnly":false}]}`, http.StatusOK)

		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case frame := <-stream.frames:
				if frame.Type == "remote.updated" && strings.Contains(frame.Source, bID) && strings.Contains(string(frame.Data), `"peer_state"`) {
					remRaw := nodeA.request(t, http.MethodGet, "/api/v1/remotes/"+bID, nodeA.admin, "", http.StatusOK)
					var env struct {
						Data RemoteResp `json:"data"`
					}
					if err := json.Unmarshal(remRaw, &env); err != nil {
						t.Fatal(err)
					}
					if env.Data.SharedChannelStatuses[string(x.ID)] != "accepted" {
						t.Fatalf("sharedChannelStatuses[%s] = %q, want accepted", x.ID, env.Data.SharedChannelStatuses[string(x.ID)])
					}
					return
				}
			case err := <-stream.failures:
				t.Fatalf("ws error: %v", err)
			case <-deadline.C:
				t.Fatalf("timed out waiting for peer_state remote.updated event for %s", bID)
			}
		}
	})
}

// TestReviewWave2M14ConcurrentConnectAndRemoveSerializeOnKey verifies that a concurrent inbound
// connection using the same API key cannot end up connected while that key is disabled by removal.
func TestReviewWave2M14ConcurrentConnectAndRemoveSerializeOnKey(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		hB := databasetest.Open(t, h.Backend())
		atBarrier := make(chan struct{})
		releaseBarrier := make(chan struct{})
		var armed atomic.Bool
		var barrierOnce sync.Once
		cbName := "test:m14_key_disable_barrier"
		if err := hB.Write().Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if armed.Load() && tx.Statement != nil && tx.Statement.Table == "apikeys" {
				barrierOnce.Do(func() {
					close(atBarrier)
					<-releaseBarrier
				})
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = hB.Write().Callback().Update().Remove(cbName)
		})

		nodeA := newLinkInstance(t, h)
		nodeB := newLinkInstance(t, hB)
		nodeC := newLinkInstance(t, databasetest.Open(t, h.Backend()))
		ctx := t.Context()

		keyK, err := nodeB.keys.Create(ctx, &model.APIKey{
			Name:          "race-key",
			AllChannels:   true,
			MorningAccess: true,
		})
		if err != nil {
			t.Fatal(err)
		}

		addHop(t, nodeA, nodeB, keyK.Key)
		morningA, err := nodeA.store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		aID := string(morningA.ID)

		var prev1 RemoteRemovalPreviewResp
		deadline := time.Now().Add(3 * time.Second)
		for {
			raw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/removal-preview", nodeB.admin, "", http.StatusOK)
			var env struct {
				Data RemoteRemovalPreviewResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil && env.Data.APIKey != nil && env.Data.APIKey.Dedicated {
				prev1 = env.Data
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for preview: %s", string(raw))
			}
			time.Sleep(15 * time.Millisecond)
		}

		armed.Store(true)
		delStatus := make(chan int, 1)
		go func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, nodeB.server.URL+"/api/v1/remotes/"+aID+"?mode=standard&disableAPIKey=true&revision="+prev1.Revision, nil)
			req.Header.Set("Authorization", "Bearer "+nodeB.admin)
			resp, reqErr := http.DefaultClient.Do(req)
			if reqErr != nil {
				delStatus <- 0
				return
			}
			_ = resp.Body.Close()
			delStatus <- resp.StatusCode
		}()

		select {
		case <-atBarrier:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for RemoveRemoteDevice barrier before api_keys update")
		}

		cDone := make(chan int, 1)
		go func() {
			body := `{"url":"` + nodeB.server.URL + `","key":"` + keyK.Key + `"}`
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, nodeC.server.URL+"/api/v1/remotes", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+nodeC.admin)
			req.Header.Set("Content-Type", "application/json")
			resp, reqErr := http.DefaultClient.Do(req)
			if reqErr != nil {
				cDone <- 0
				return
			}
			_ = resp.Body.Close()
			cDone <- resp.StatusCode
		}()

		time.Sleep(120 * time.Millisecond)
		select {
		case earlyStatus := <-cDone:
			t.Fatalf("peer C POST completed before B released key-disable barrier: status=%d", earlyStatus)
		default:
		}
		close(releaseBarrier)

		gotDel := <-delStatus
		gotC := <-cDone
		if gotDel != http.StatusOK && gotDel != http.StatusConflict {
			t.Fatalf("unexpected DELETE status %d", gotDel)
		}

		gotKey, err := nodeB.keys.Get(ctx, keyK.ID)
		if err != nil {
			t.Fatal(err)
		}
		listRaw := nodeB.request(t, http.MethodGet, "/api/v1/remotes", nodeB.admin, "", http.StatusOK)
		var listEnv struct {
			Data RemotesResp `json:"data"`
		}
		if err := json.Unmarshal(listRaw, &listEnv); err != nil {
			t.Fatal(err)
		}
		morningC, err := nodeC.store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cConnected := false
		for _, item := range listEnv.Data.Items {
			if item.ID == string(morningC.ID) && item.Accessor == string(keyK.ID) {
				cConnected = true
			}
		}
		cListRaw := nodeC.request(t, http.MethodGet, "/api/v1/remotes", nodeC.admin, "", http.StatusOK)
		var cListEnv struct {
			Data RemotesResp `json:"data"`
		}
		if err := json.Unmarshal(cListRaw, &cListEnv); err != nil {
			t.Fatal(err)
		}
		cDirectRows := 0
		for _, item := range cListEnv.Data.Items {
			if !item.Local {
				cDirectRows++
			}
		}
		if gotDel == http.StatusOK {
			if gotC == http.StatusOK {
				t.Fatalf("peer C POST returned 200 even though B disabled key %s", keyK.ID)
			}
			if cDirectRows != 0 {
				t.Fatalf("peer C persisted %d failed remote rows after B disabled key: %s", cDirectRows, string(cListRaw))
			}
			if cConnected {
				t.Fatalf("peer B persisted C with disabled key %s", keyK.ID)
			}
			if gotKey.Status != model.APIKeyStatusDisabled {
				t.Fatalf("expected key %s disabled after 200 DELETE, got status=%d", keyK.ID, gotKey.Status)
			}
		} else if gotKey.Status != model.APIKeyStatusActive {
			t.Fatalf("key %s disabled despite 409 DELETE: status=%d", keyK.ID, gotKey.Status)
		}
	})
}

// TestReviewWave2M9LateUpdateKeyOnInboundOnlyReconnectFails verifies that after removing a
// bidirectional peer without disabling its key, an automatic inbound reconnect leaves url=""
// and a stale updateKey request fails with 404 without restoring the deleted outbound URL.
func TestReviewWave2M9LateUpdateKeyOnInboundOnlyReconnectFails(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB := linkPair(t, h)
		ctx := t.Context()

		keyB1, err := nodeB.keys.Create(ctx, &model.APIKey{Name: "b1", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		keyB2, err := nodeB.keys.Create(ctx, &model.APIKey{Name: "b2", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		keyA1, err := nodeA.keys.Create(ctx, &model.APIKey{Name: "a1", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}

		bID := addHop(t, nodeA, nodeB, keyB1.Key)
		addHop(t, nodeB, nodeA, keyA1.Key)

		prevRaw := nodeA.request(t, http.MethodGet, "/api/v1/remotes/"+bID+"/removal-preview", nodeA.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}
		nodeA.request(t, http.MethodDelete, "/api/v1/remotes/"+bID+"?mode=standard&disableAPIKey=false&revision="+prevEnv.Data.Revision, nodeA.admin, "", http.StatusOK)

		deadline := time.Now().Add(5 * time.Second)
		for {
			raw := nodeA.request(t, http.MethodGet, "/api/v1/remotes", nodeA.admin, "", http.StatusOK)
			var env struct {
				Data RemotesResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil {
				for _, item := range env.Data.Items {
					if item.ID == bID && item.InboundConnected && !item.OutboundConnected && item.URL == "" {
						goto sendStaleUpdate
					}
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for B to reconnect inbound to A: %s", string(raw))
			}
			time.Sleep(25 * time.Millisecond)
		}

	sendStaleUpdate:
		nodeA.request(t, http.MethodPost, "/api/v1/remotes", nodeA.admin, `{"url":"`+nodeB.server.URL+`","key":"`+keyB2.Key+`","updateKey":true,"remoteID":"`+bID+`"}`, http.StatusNotFound)
		afterRaw := nodeA.request(t, http.MethodGet, "/api/v1/remotes/"+bID, nodeA.admin, "", http.StatusOK)
		var afterEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(afterRaw, &afterEnv); err != nil {
			t.Fatal(err)
		}
		if !afterEnv.Data.InboundConnected || afterEnv.Data.OutboundConnected || afterEnv.Data.URL != "" {
			t.Fatalf("expected inbound-only empty URL after stale UpdateKey, got %+v", afterEnv.Data)
		}
	})
}

// TestReviewWave2M14FailedInboundUpgradeRollsBackExistingRow verifies that when a reverse
// inbound tunnel upgrade fails for an existing outbound-only peer, its previous name, empty
// accessor, and direct_link are restored so removal preview does not bind or disable the key,
// while a brand-new peer leaves zero rows.
func TestReviewWave2M14FailedInboundUpgradeRollsBackExistingRow(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB := linkPair(t, h)
		ctx := t.Context()

		keyA, err := nodeA.keys.Create(ctx, &model.APIKey{Name: "a-out", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		keyK, err := nodeB.keys.Create(ctx, &model.APIKey{Name: "b-reverse-key", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}

		aID := addHop(t, nodeB, nodeA, keyA.Key)
		beforeRaw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID, nodeB.admin, "", http.StatusOK)
		var beforeEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(beforeRaw, &beforeEnv); err != nil {
			t.Fatal(err)
		}
		if beforeEnv.Data.Accessor != "" || !beforeEnv.Data.OutboundConnected {
			t.Fatalf("expected outbound-only empty accessor before reverse attempt, got %+v", beforeEnv.Data)
		}

		morningA, err := nodeA.store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = nodeB.links.Accept(
			ctx,
			link.EncodeIdentity(link.Identity{ID: morningA.ID, Name: "FailedReverseName", Version: link.Version}),
			keyK.Key,
			func() (*tunnel.Session, error) { return nil, errors.ErrUnavailable },
		)
		if !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("expected ErrUnavailable from failed upgrade, got %v", err)
		}

		afterRaw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID, nodeB.admin, "", http.StatusOK)
		var afterEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(afterRaw, &afterEnv); err != nil {
			t.Fatal(err)
		}
		if afterEnv.Data.Accessor != "" || afterEnv.Data.KeyMode != "none" || afterEnv.Data.Name != beforeEnv.Data.Name || !afterEnv.Data.OutboundConnected || afterEnv.Data.URL != nodeA.server.URL {
			t.Fatalf("existing row mutated after failed reverse upgrade: before=%+v after=%+v", beforeEnv.Data, afterEnv.Data)
		}

		prevRaw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/removal-preview", nodeB.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}
		if prevEnv.Data.APIKey != nil {
			t.Fatalf("removal preview bound failed key: %+v", prevEnv.Data.APIKey)
		}

		nodeB.request(t, http.MethodDelete, "/api/v1/remotes/"+aID+"?mode=standard&disableAPIKey=true&revision="+prevEnv.Data.Revision, nodeB.admin, "", http.StatusOK)
		gotKey, err := nodeB.keys.Get(ctx, keyK.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotKey.Status != model.APIKeyStatusActive {
			t.Fatalf("unused key K disabled after removing peer A: status=%d", gotKey.Status)
		}

		freshID := base.NewMorningID()
		err = nodeB.links.Accept(
			ctx,
			link.EncodeIdentity(link.Identity{ID: freshID, Name: "FreshFailed", Version: link.Version}),
			keyK.Key,
			func() (*tunnel.Session, error) { return nil, errors.ErrUnavailable },
		)
		if !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("expected ErrUnavailable for fresh peer failed upgrade, got %v", err)
		}
		listRaw := nodeB.request(t, http.MethodGet, "/api/v1/remotes", nodeB.admin, "", http.StatusOK)
		if strings.Contains(string(listRaw), string(freshID)) {
			t.Fatalf("fresh peer row persisted after failed upgrade: %s", string(listRaw))
		}
	})
}

// TestReviewWave2M14IndirectRollbackPreservesConcurrentOutboundLink verifies that rolling back
// a failed inbound upgrade on an indirect owner row keeps direct_link=true when a concurrent
// outbound POST /api/v1/remotes succeeded, and restores direct_link=false when no outbound link exists.
func TestReviewWave2M14IndirectRollbackPreservesConcurrentOutboundLink(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB, nodeC := linkTriple(t, h)
		ctx := t.Context()

		var chA model.Channel
		var narrowed atomic.Bool
		channeltest.Connect(t, nodeA.channels, linkedSource{account: "m14-indirect", narrowed: &narrowed}, func(_ context.Context, row model.Channel) (model.Channel, error) {
			chA = row
			return row, nil
		})
		addHop(t, nodeB, nodeA, allReadKey(t, nodeA).Key)
		awaitRemoteChannel(t, nodeB, chA.ID, true)
		addHop(t, nodeC, nodeB, allReadKey(t, nodeB).Key)
		awaitRemoteChannel(t, nodeC, chA.ID, true)

		morningA, err := nodeA.store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		aID := string(morningA.ID)
		indirectRow, err := nodeC.store.MorningByID(ctx, morningA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if indirectRow.DirectLink || indirectRow.URL != "" || indirectRow.Accessor != "" {
			t.Fatalf("expected indirect row before test, got %+v", indirectRow)
		}

		keyC, err := nodeC.keys.Create(ctx, &model.APIKey{Name: "c-rev-key", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}

		err = nodeC.links.Accept(
			ctx,
			link.EncodeIdentity(link.Identity{ID: morningA.ID, Name: morningA.Name, Version: link.Version}),
			keyC.Key,
			func() (*tunnel.Session, error) { return nil, errors.ErrUnavailable },
		)
		if !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("expected ErrUnavailable for indirect failed upgrade, got %v", err)
		}
		stillIndirect, err := nodeC.store.MorningByID(ctx, morningA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stillIndirect.DirectLink || stillIndirect.Accessor != "" {
			t.Fatalf("expected indirect row restored to direct_link=false accessor='', got %+v", stillIndirect)
		}
		nodeC.request(t, http.MethodGet, "/api/v1/remotes/"+aID, nodeC.admin, "", http.StatusNotFound)

		upgradeEntered := make(chan struct{})
		releaseUpgrade := make(chan struct{})
		acceptDone := make(chan error, 1)
		go func() {
			acceptDone <- nodeC.links.Accept(
				ctx,
				link.EncodeIdentity(link.Identity{ID: morningA.ID, Name: "TransientInboundName", Version: link.Version}),
				keyC.Key,
				func() (*tunnel.Session, error) {
					close(upgradeEntered)
					<-releaseUpgrade
					return nil, errors.ErrUnavailable
				},
			)
		}()

		select {
		case <-upgradeEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for inbound upgrade pause")
		}

		keyA, err := nodeA.keys.Create(ctx, &model.APIKey{Name: "a-direct-key", AllChannels: true, MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		addHop(t, nodeC, nodeA, keyA.Key)

		close(releaseUpgrade)
		if acceptErr := <-acceptDone; !errors.Is(acceptErr, errors.ErrUnavailable) {
			t.Fatalf("expected ErrUnavailable from paused upgrade, got %v", acceptErr)
		}

		listRaw := nodeC.request(t, http.MethodGet, "/api/v1/remotes", nodeC.admin, "", http.StatusOK)
		if !strings.Contains(string(listRaw), aID) {
			t.Fatalf("direct peer A disappeared from C remotes list after inbound rollback: %s", string(listRaw))
		}
		detailRaw := nodeC.request(t, http.MethodGet, "/api/v1/remotes/"+aID, nodeC.admin, "", http.StatusOK)
		var detailEnv struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(detailRaw, &detailEnv); err != nil {
			t.Fatal(err)
		}
		if !detailEnv.Data.OutboundConnected || detailEnv.Data.URL != nodeA.server.URL || detailEnv.Data.Accessor != "" || detailEnv.Data.KeyMode != "none" {
			t.Fatalf("unexpected C detail for A after rollback: %+v", detailEnv.Data)
		}

		prevRaw := nodeC.request(t, http.MethodGet, "/api/v1/remotes/"+aID+"/removal-preview", nodeC.admin, "", http.StatusOK)
		var prevEnv struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(prevRaw, &prevEnv); err != nil {
			t.Fatal(err)
		}
		if prevEnv.Data.APIKey != nil {
			t.Fatalf("removal preview should not include failed inbound key: %+v", prevEnv.Data.APIKey)
		}
	})
}

type liveIdentitySource struct {
	account string
	msgTime time.Time
}

func (s liveIdentitySource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "discord", AccountID: s.account, DisplayName: "Remote Social"}, nil
}

func (s liveIdentitySource) ToolNames() []string {
	return []string{"session.list", "session.get", "message.list", "message.get"}
}

func (s liveIdentitySource) ToolSpecs() []channelclient.ToolSpec {
	specs := make([]channelclient.ToolSpec, 0, 4)
	for _, name := range s.ToolNames() {
		spec, _ := channelclient.StandardTool(name)
		specs = append(specs, spec)
	}
	return specs
}

func (s liveIdentitySource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	callName, _ := channeltest.Call(r)
	ts := s.msgTime.UTC().Format(time.RFC3339)
	var data string
	switch callName {
	case "session.list":
		data = fmt.Sprintf(`{"items":[{"id":"dm-alice","name":"Alice Lin","contactID":"u-alice","lastMessageTime":%q}],"pagination":{"has_more_before":false,"has_more_after":false}}`, ts)
	case "session.get":
		data = fmt.Sprintf(`{"id":"dm-alice","name":"Alice Lin","contactID":"u-alice","lastMessageTime":%q}`, ts)
	case "message.list":
		data = fmt.Sprintf(`{"items":[{"id":"m1","sessionID":"dm-alice","senderID":"u-alice","senderName":"Alice Lin","time":%q,"type":"text","content":"hello from remote"},{"id":"m2","sessionID":"dm-alice","senderID":"u-alice","senderName":"Alice Lin","time":%q,"type":"text","content":"second remote message"}],"pagination":{"has_more_before":false,"has_more_after":false}}`, ts, ts)
	case "message.get":
		data = fmt.Sprintf(`{"id":"m1","sessionID":"dm-alice","senderID":"u-alice","senderName":"Alice Lin","time":%q,"type":"text","content":"hello from remote"}`, ts)
	default:
		http.Error(w, "Unexpected tool", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
}

func TestReviewWave2E2EOnlineRemoteEntityCoverage(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB := linkPair(t, h)
		ctx := t.Context()

		var ch model.Channel
		channeltest.Connect(t, nodeA.channels, liveIdentitySource{
			account: "remote-social-1",
			msgTime: time.Now().UTC().Add(-10 * time.Minute),
		}, func(_ context.Context, v model.Channel) (model.Channel, error) {
			ch = v
			return v, nil
		})
		if err := nodeA.store.SaveContact(ctx, model.Contact{
			ChannelID:   ch.ID,
			ID:          "u-alice",
			Name:        "Alice Lin",
			DisplayName: "Alice Lin",
			SortName:    "alice",
			IsContact:   true,
		}); err != nil {
			t.Fatal(err)
		}

		ka := fixtureReadKey(t, nodeA, ch.ID)
		addHop(t, nodeB, nodeA, ka.Key)
		awaitRemoteChannel(t, nodeB, ch.ID, true)
		awaitLink(t, func() bool {
			raw := nodeB.request(t, http.MethodGet, "/api/v1/channels/"+string(ch.ID)+"/directory", nodeB.admin, "", http.StatusOK)
			var env struct {
				Data DirectoryStateResp `json:"data"`
			}
			return json.Unmarshal(raw, &env) == nil && env.Data.Status == model.DirectorySyncStatusSynced && env.Data.ContactsCount == 1
		})

		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u-alice")
		detailRaw := nodeB.request(t, http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(aliceURI)+"&scope=account", nodeB.admin, "", http.StatusOK)
		var detailEnv struct {
			Data IdentityDetailResp `json:"data"`
		}
		if err := json.Unmarshal(detailRaw, &detailEnv); err != nil {
			t.Fatalf("decode identity detail: %v", err)
		}
		if !detailEnv.Data.ChannelOnline {
			t.Fatalf("expected channelOnline=true for live remote channel, got %+v", detailEnv.Data)
		}
		if slices.Contains(detailEnv.Data.Coverage.UnavailableChannels, string(ch.ID)) {
			t.Fatalf("online remote channel must not appear in unavailableChannels: %+v", detailEnv.Data.Coverage)
		}
		if !slices.Contains(detailEnv.Data.Coverage.LiveChannels, string(ch.ID)) {
			t.Fatalf("online remote channel should appear in liveChannels: %+v", detailEnv.Data.Coverage)
		}
		if !detailEnv.Data.Stats.MessageCount30dPending && (detailEnv.Data.Stats.MessageCount30d == nil || *detailEnv.Data.Stats.MessageCount30d != 2) {
			t.Fatalf("expected live 30d message count = 2 (or pending), got %+v (coverage=%+v)", detailEnv.Data.Stats, detailEnv.Data.Coverage)
		}

		statsRaw := nodeB.request(t, http.MethodGet, "/api/v1/identities/stats?uri="+url.QueryEscape(aliceURI)+"&scope=account", nodeB.admin, "", http.StatusOK)
		var statsEnv struct {
			Data IdentityStatsResp `json:"data"`
		}
		if err := json.Unmarshal(statsRaw, &statsEnv); err != nil {
			t.Fatalf("decode identity stats: %v", err)
		}
		if slices.Contains(statsEnv.Data.Coverage.UnavailableChannels, string(ch.ID)) || !slices.Contains(statsEnv.Data.Coverage.LiveChannels, string(ch.ID)) {
			t.Fatalf("unexpected remote stats coverage: %+v", statsEnv.Data.Coverage)
		}
		if statsEnv.Data.MessageCount30d == nil || *statsEnv.Data.MessageCount30d != 2 {
			t.Fatalf("expected live 30d stats count = 2, got %+v (coverage=%+v)", statsEnv.Data, statsEnv.Data.Coverage)
		}

		sessRaw := nodeB.request(t, http.MethodGet, "/api/v1/identities/sessions?uri="+url.QueryEscape(aliceURI)+"&scope=account", nodeB.admin, "", http.StatusOK)
		var sessEnv struct {
			Data IdentitySessionsResp `json:"data"`
		}
		if err := json.Unmarshal(sessRaw, &sessEnv); err != nil {
			t.Fatalf("decode identity sessions: %v", err)
		}
		if len(sessEnv.Data.Items) != 1 || sessEnv.Data.Items[0].SessionID != "dm-alice" {
			t.Fatalf("expected 1 remote live session dm-alice, got %+v", sessEnv.Data.Items)
		}
		if slices.Contains(sessEnv.Data.Coverage.UnavailableChannels, string(ch.ID)) || !slices.Contains(sessEnv.Data.Coverage.LiveChannels, string(ch.ID)) {
			t.Fatalf("unexpected remote sessions coverage: %+v", sessEnv.Data.Coverage)
		}

		msgRaw := nodeB.request(t, http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(aliceURI)+"&scope=account", nodeB.admin, "", http.StatusOK)
		var msgEnv struct {
			Data IdentityMessagesResp `json:"data"`
		}
		if err := json.Unmarshal(msgRaw, &msgEnv); err != nil {
			t.Fatalf("decode identity messages: %v", err)
		}
		if len(msgEnv.Data.Items) != 2 {
			t.Fatalf("expected 2 remote live messages, got %+v", msgEnv.Data.Items)
		}
		if slices.Contains(msgEnv.Data.Coverage.UnavailableChannels, string(ch.ID)) || !slices.Contains(msgEnv.Data.Coverage.LiveChannels, string(ch.ID)) {
			t.Fatalf("unexpected remote messages coverage: %+v", msgEnv.Data.Coverage)
		}
	})
}

func TestReviewWave2F1UnseenCountExcludesEnabled(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		nodeA, nodeB, nodeC := linkTriple(t, h)
		ch := attachLinkedSource(t, nodeA, "f1-auto-enable-source")
		keyA := fixtureReadKey(t, nodeA, ch.ID)

		refB := addHop(t, nodeB, nodeA, keyA.Key)
		awaitRemoteChannel(t, nodeB, ch.ID, true)
		awaitLink(t, func() bool {
			raw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+refB, nodeB.admin, "", http.StatusOK)
			var env struct {
				Data RemoteResp `json:"data"`
			}
			return json.Unmarshal(raw, &env) == nil && env.Data.OfferedCount == 1 && env.Data.EnabledCount == 1
		})
		bDetailRaw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+refB, nodeB.admin, "", http.StatusOK)
		var bDetail struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(bDetailRaw, &bDetail); err != nil {
			t.Fatal(err)
		}
		if bDetail.Data.UnseenCount != 0 {
			t.Fatalf("auto-enabled peer B unseenCount = %d, want 0 (offered=%d enabled=%d)", bDetail.Data.UnseenCount, bDetail.Data.OfferedCount, bDetail.Data.EnabledCount)
		}
		bOffersRaw := nodeB.request(t, http.MethodGet, "/api/v1/remotes/"+refB+"/channels", nodeB.admin, "", http.StatusOK)
		var bOffers struct {
			Data RemoteChannelsResp `json:"data"`
		}
		if err := json.Unmarshal(bOffersRaw, &bOffers); err != nil {
			t.Fatal(err)
		}
		if len(bOffers.Data.Items) != 1 || !bOffers.Data.Items[0].Seen || bOffers.Data.Items[0].EnablementState != model.ChannelEnablementEnabled {
			t.Fatalf("expected auto-enabled offer to be seen=true enabled, got %+v", bOffers.Data.Items)
		}

		cAddRaw := nodeC.request(t, http.MethodPost, "/api/v1/remotes", nodeC.admin, `{"url":"`+nodeA.server.URL+`","key":"`+keyA.Key+`"}`, http.StatusOK)
		var cAdded struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(cAddRaw, &cAdded); err != nil {
			t.Fatal(err)
		}
		refC := cAdded.Data.ID
		awaitLink(t, func() bool {
			raw := nodeC.request(t, http.MethodGet, "/api/v1/remotes/"+refC, nodeC.admin, "", http.StatusOK)
			var env struct {
				Data RemoteResp `json:"data"`
			}
			return json.Unmarshal(raw, &env) == nil && env.Data.OfferedCount == 1
		})
		cBeforeRaw := nodeC.request(t, http.MethodGet, "/api/v1/remotes/"+refC, nodeC.admin, "", http.StatusOK)
		var cBefore struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(cBeforeRaw, &cBefore); err != nil {
			t.Fatal(err)
		}
		if cBefore.Data.EnabledCount != 0 || cBefore.Data.UnseenCount != 1 {
			t.Fatalf("ask-policy peer C before enable = offered:%d enabled:%d unseen:%d, want 1/0/1", cBefore.Data.OfferedCount, cBefore.Data.EnabledCount, cBefore.Data.UnseenCount)
		}

		nodeC.request(t, http.MethodPatch, "/api/v1/remotes/"+refC+"/channels", nodeC.admin, `{"newChannelPolicy":"enable"}`, http.StatusOK)
		cAfterRaw := nodeC.request(t, http.MethodGet, "/api/v1/remotes/"+refC, nodeC.admin, "", http.StatusOK)
		var cAfter struct {
			Data RemoteResp `json:"data"`
		}
		if err := json.Unmarshal(cAfterRaw, &cAfter); err != nil {
			t.Fatal(err)
		}
		if cAfter.Data.EnabledCount != 1 || cAfter.Data.UnseenCount != 0 {
			t.Fatalf("peer C after switching policy to enable = offered:%d enabled:%d unseen:%d, want 1/1/0", cAfter.Data.OfferedCount, cAfter.Data.EnabledCount, cAfter.Data.UnseenCount)
		}
	})
}
