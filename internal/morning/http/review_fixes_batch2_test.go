package http

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestReviewM2StaleRemovalPreservesLiveConnection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		ch1 := attachLinkedSource(t, b, "ch-1")
		remote := a.add(t, b, allReadKey(t, b).Key)
		awaitRemoteChannel(t, a, ch1.ID, true)

		rawPrev := a.request(t, http.MethodGet, "/api/v1/remotes/"+remote.ID+"/removal-preview", a.admin, "", http.StatusOK)
		var prevEnvelope struct {
			Data RemoteRemovalPreviewResp `json:"data"`
		}
		if err := json.Unmarshal(rawPrev, &prevEnvelope); err != nil {
			t.Fatal(err)
		}
		staleRev := prevEnvelope.Data.Revision

		ch2 := attachLinkedSource(t, b, "ch-2")
		awaitRemoteChannel(t, a, ch2.ID, true)
		awaitLink(t, func() bool {
			raw := a.request(t, http.MethodGet, "/api/v1/remotes/"+remote.ID+"/removal-preview", a.admin, "", http.StatusOK)
			var p struct {
				Data RemoteRemovalPreviewResp `json:"data"`
			}
			_ = json.Unmarshal(raw, &p)
			return p.Data.Revision != staleRev
		})

		a.request(t, http.MethodDelete, "/api/v1/remotes/"+remote.ID+"?mode=standard&revision="+staleRev, a.admin, "", http.StatusConflict)

		row := remoteRow(a.list(t), remote.ID)
		if !row.OutboundConnected || !row.Enabled {
			t.Fatalf("stale 409 removal tore down live connection: %+v", row)
		}
		a.request(t, http.MethodGet, remotePathForTest(ch1.ID, "sessions"), a.admin, "", http.StatusOK)
	})
}

func TestReviewM7DirectoryBaselineWaitAndIncrementalPropagation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		origin, hub, consumer := linkTriple(t, h)
		ch := attachLinkedSource(t, origin, "m7-acct")

		addHop(t, hub, origin, allReadKey(t, origin).Key)
		awaitRemoteChannel(t, hub, ch.ID, true)
		addHop(t, consumer, hub, allReadKey(t, hub).Key)
		awaitRemoteChannel(t, consumer, ch.ID, true)

		awaitLink(t, func() bool {
			raw := consumer.request(t, http.MethodGet, "/api/v1/channels/"+string(ch.ID)+"/directory", consumer.admin, "", http.StatusOK)
			var env struct {
				Data DirectoryStateResp `json:"data"`
			}
			_ = json.Unmarshal(raw, &env)
			return env.Data.Status == model.DirectorySyncStatusWaitingOwner
		})

		applyOrigin := func(seq int64, full bool, name string) {
			t.Helper()
			sent := false
			err := origin.store.ApplySyncStream(t.Context(), ch.ID, db.SyncCommit{
				Full:        full,
				PreviousSeq: seq - 1,
				Seq:         seq,
				Scopes:      []string{"contacts", "groups", "members"},
				Count:       1,
			}, func() (db.SyncChange, error) {
				if sent {
					return db.SyncChange{}, io.EOF
				}
				sent = true
				return db.SyncChange{
					Kind:    "contacts",
					ID:      "c1",
					Contact: model.Contact{ChannelID: ch.ID, ID: "c1", Name: name, DisplayName: name, SortName: "c1", IsContact: true},
				}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			origin.links.NotifyDirectoryUpdated(ch.ID)
		}

		applyOrigin(1, true, "Alice-V1")

		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			raw := consumer.request(t, http.MethodGet, "/api/v1/directory?keyword=Alice-V1", consumer.admin, "", http.StatusOK)
			var env struct {
				Data DirectoryResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil && len(env.Data.Items) == 1 && env.Data.Items[0].Name == "Alice-V1" {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		raw1 := consumer.request(t, http.MethodGet, "/api/v1/directory?keyword=Alice-V1", consumer.admin, "", http.StatusOK)
		var env1 struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(raw1, &env1); err != nil || len(env1.Data.Items) != 1 {
			t.Fatalf("consumer did not automatically sync after Hub received baseline: %s", raw1)
		}

		applyOrigin(2, false, "Alice-V2-Renamed")

		deadline = time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			raw := consumer.request(t, http.MethodGet, "/api/v1/directory?keyword=Alice-V2-Renamed", consumer.admin, "", http.StatusOK)
			var env struct {
				Data DirectoryResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err == nil && len(env.Data.Items) == 1 && env.Data.Items[0].Name == "Alice-V2-Renamed" {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		raw2 := consumer.request(t, http.MethodGet, "/api/v1/directory?keyword=Alice-V2-Renamed", consumer.admin, "", http.StatusOK)
		var env2 struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(raw2, &env2); err != nil || len(env2.Data.Items) != 1 {
			t.Fatalf("consumer did not receive incremental rename through Hub: %s", raw2)
		}
	})
}

func TestReviewM12PerChannelShareAckAndPendingShareRequest(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, h)
		chAccept := attachLinkedSource(t, a, "share-accept")
		chPending := attachLinkedSource(t, a, "share-pending")
		chRefused := attachLinkedSource(t, a, "share-refused")

		otherOwner := base.NewMorningID()
		if _, err := b.store.SaveRemoteChannelsV2(t.Context(), otherOwner, []model.RemoteChannel{
			{
				Channel:     model.Channel{ID: chPending.ID, MorningID: otherOwner, ChannelType: chPending.ChannelType, AccountID: "other-acct", Name: "existing-pending"},
				MorningName: "Other-Device",
			},
			{
				Channel:     model.Channel{ID: chRefused.ID, MorningID: otherOwner, ChannelType: "different-type", AccountID: "other-type-acct", Name: "existing-refused"},
				MorningName: "Other-Device",
			},
		}, nil); err != nil {
			t.Fatal(err)
		}

		noShareKey, err := b.keys.Create(t.Context(), &model.APIKey{Name: "dedicated-no-share", MorningAccess: false})
		if err != nil {
			t.Fatal(err)
		}
		ab := a.add(t, b, noShareKey.Key)
		shareChannels(t, a, ab.ID, chAccept.ID, chPending.ID, chRefused.ID)

		localA, err := a.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		awaitLink(t, func() bool {
			row := remoteRow(b.list(t), string(localA.ID))
			return row.PendingShareRequest != nil && row.PendingShareRequest.Count == 3
		})
		pendingRow := remoteRow(b.list(t), string(localA.ID))
		if pendingRow.PendingShareRequest == nil || pendingRow.PendingShareRequest.Count != 3 || len(pendingRow.PendingShareRequest.Channels) != 3 {
			t.Fatalf("expected 3 pending share channels on B, got %+v", pendingRow.PendingShareRequest)
		}

		b.request(t, http.MethodPost, "/api/v1/remotes/"+string(localA.ID)+"/allow-shares", b.admin, `{"allow":false}`, http.StatusOK)
		afterDismiss := remoteRow(b.list(t), string(localA.ID))
		if afterDismiss.PendingShareRequest != nil {
			t.Fatalf("expected pending share request cleared after dismiss, got %+v", afterDismiss.PendingShareRequest)
		}

		b.request(t, http.MethodPost, "/api/v1/remotes/"+string(localA.ID)+"/allow-shares", b.admin, `{"allow":true}`, http.StatusOK)

		awaitLink(t, func() bool {
			row := remoteRow(a.list(t), ab.ID)
			return row.SharedChannelStatuses[string(chAccept.ID)] == model.LinkChannelStatusAccepted &&
				row.SharedChannelStatuses[string(chPending.ID)] == model.LinkChannelStatusPending &&
				row.SharedChannelStatuses[string(chRefused.ID)] == model.LinkChannelStatusRefused
		})
	})
}

func TestReviewM14OfflineConnectionStateAndHistoryReadable(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		origin, hub, consumer := linkTriple(t, h)
		if err := origin.channels.StartBackups(t.Context(), origin.home, nil); err != nil {
			t.Fatal(err)
		}
		var chBacked model.Channel
		srcBacked := channeltest.Connect(t, origin.channels, linkedSource{account: "backed-off"}, func(_ context.Context, row model.Channel) (model.Channel, error) {
			chBacked = row
			return row, nil
		})
		origin.request(t, http.MethodPut, "/api/v1/channels/"+string(chBacked.ID), origin.admin, `{"messageBackupEnabled":true}`, http.StatusOK)
		var chUnbacked model.Channel
		srcUnbacked := channeltest.Connect(t, origin.channels, linkedSource{account: "unbacked-off"}, func(_ context.Context, row model.Channel) (model.Channel, error) {
			chUnbacked = row
			return row, nil
		})

		hubToOrigin := addHop(t, hub, origin, allReadKey(t, origin).Key)
		awaitRemoteChannel(t, hub, chBacked.ID, true)
		awaitRemoteChannel(t, hub, chUnbacked.ID, true)
		consumerToHub := addHop(t, consumer, hub, allReadKey(t, hub).Key)
		awaitRemoteChannel(t, consumer, chBacked.ID, true)

		if err := srcBacked.Close(); err != nil {
			t.Fatal(err)
		}
		if err := srcUnbacked.Close(); err != nil {
			t.Fatal(err)
		}

		getChannel := func(inst *linkInstance, id base.ChannelID) ChannelResp {
			t.Helper()
			raw := inst.request(t, http.MethodGet, "/api/v1/channels/"+string(id), inst.admin, "", http.StatusOK)
			var env struct {
				Data ChannelResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				t.Fatal(err)
			}
			return env.Data
		}

		awaitLink(t, func() bool {
			c := getChannel(hub, chBacked.ID)
			return !c.Online && c.Source != nil && c.Source.ConnectionState == "channel_offline" && c.HasOwnerBackup && c.HistoryReadable && c.Source.HistoryReadable
		})
		awaitLink(t, func() bool {
			c := getChannel(hub, chUnbacked.ID)
			return !c.Online && c.Source != nil && c.Source.ConnectionState == "channel_offline" && !c.HistoryReadable && !c.Source.HistoryReadable
		})

		hub.request(t, http.MethodPost, "/api/v1/remotes/"+hubToOrigin+"/disconnect", hub.admin, "", http.StatusOK)

		awaitLink(t, func() bool {
			c := getChannel(consumer, chBacked.ID)
			return !c.Online && c.Source != nil && c.Source.ConnectionState == "owner_offline" && !c.HistoryReadable && !c.Source.HistoryReadable
		})

		consumer.request(t, http.MethodPost, "/api/v1/remotes/"+consumerToHub+"/disconnect", consumer.admin, "", http.StatusOK)
		awaitLink(t, func() bool {
			c := getChannel(consumer, chBacked.ID)
			return !c.Online && c.Source != nil && c.Source.ConnectionState == "disconnected" && !c.HistoryReadable && !c.Source.HistoryReadable
		})
	})
}
