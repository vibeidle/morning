package channel_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type stubPinnedRemotes struct {
	mu      sync.Mutex
	ownerID base.MorningID
	offline bool
	handler func(*http.Request) (*http.Response, error)
}

func (r *stubPinnedRemotes) DeleteRemoteChannel(context.Context, base.ChannelID) error { return nil }
func (r *stubPinnedRemotes) RemoteCatalog() []model.RemoteChannel                      { return nil }
func (r *stubPinnedRemotes) RemoteRequest(_ context.Context, _ base.ChannelID, _ string, req *http.Request) (*http.Response, error) {
	return r.handler(req)
}

func (r *stubPinnedRemotes) RemotePinnedSession(_ context.Context, _ base.ChannelID) (base.MorningID, func(*http.Request) (*http.Response, error), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.offline {
		return "", nil, model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "offline")
	}
	h := r.handler
	return r.ownerID, h, nil
}

func encodeExportStream(t *testing.T, hdr model.DirectoryExportHeader, recs []model.DirectoryExportRecord, complete bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	rawHdr, err := json.Marshal(hdr)
	if err != nil {
		t.Fatal(err)
	}
	buf.Write(rawHdr)
	buf.WriteByte('\n')
	for _, rec := range recs {
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	if complete {
		rawTrailer, err := json.Marshal(model.DirectoryExportRecord{
			Type:     "trailer",
			Count:    int64(len(recs)),
			Complete: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(rawTrailer)
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}

func TestRemoteDirectorySyncM3M4R5R6(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Admin: true})
		store := db.New(h)
		evHub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = evHub.Close() })
		svc, err := channel.New(8, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, evHub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		ownerID := base.NewMorningID()
		chID := base.ChannelID("ch_sync12")
		if _, err := store.SaveRemoteChannelsV2(ctx, ownerID, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chID, MorningID: ownerID, ChannelType: "discord", AccountID: "dc-1", Name: "dc-1"},
			MorningName: "owner-1",
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, chID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}

		remotes := &stubPinnedRemotes{ownerID: ownerID, offline: true}
		svc.SetRemotes(remotes)

		if err := svc.SyncRemoteDirectory(ctx, chID); !errors.Is(err, model.ErrChannelOffline) {
			t.Fatalf("offline sync err = %v, want ErrChannelOffline", err)
		}
		st, err := svc.DirectoryState(ctx, chID)
		if err != nil || st.Status != model.DirectorySyncStatusWaitingOwner {
			t.Fatalf("offline directory state = %+v err=%v, want waiting_owner", st, err)
		}

		remotes.mu.Lock()
		remotes.offline = false
		remotes.handler = func(_ *http.Request) (*http.Response, error) {
			truncated := encodeExportStream(t, model.DirectoryExportHeader{
				Type:           "header",
				OwnerMorningID: ownerID,
				SyncEpoch:      1,
				Seq:            5,
				HasBaseline:    true,
			}, []model.DirectoryExportRecord{
				{Type: "contact", Contact: &model.DirectoryExportContact{ID: "c1", Name: "Partial", DisplayName: "Partial", SortName: "c1"}},
			}, false)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(truncated))}, nil
		}
		remotes.mu.Unlock()

		if err := svc.SyncRemoteDirectory(ctx, chID); err == nil {
			t.Fatal("truncated stream unexpectedly succeeded")
		}
		counts, err := store.ChannelDirectoryCounts(ctx, chID)
		if err != nil || counts.Contacts != 0 {
			t.Fatalf("truncated stream exposed partial contacts: %+v err=%v", counts, err)
		}
		st, err = svc.DirectoryState(ctx, chID)
		if err != nil || st.Status != model.DirectorySyncStatusError || st.Error == "" {
			t.Fatalf("post-truncation state = %+v err=%v, want error", st, err)
		}

		remotes.mu.Lock()
		remotes.handler = func(_ *http.Request) (*http.Response, error) {
			full := encodeExportStream(t, model.DirectoryExportHeader{
				Type:           "header",
				OwnerMorningID: ownerID,
				SyncEpoch:      2,
				Seq:            10,
				HasBaseline:    true,
			}, []model.DirectoryExportRecord{
				{Type: "contact", Contact: &model.DirectoryExportContact{ID: "c1", Name: "Alice v2", DisplayName: "Alice v2", SortName: "c1"}},
				{Type: "group", Group: &model.DirectoryExportGroup{ID: "g1", Name: "Sales", DisplayName: "Sales", SortName: "g1"}},
				{Type: "member", Member: &model.DirectoryExportMember{GroupID: "g1", ContactID: "c1", Name: "Alice v2"}},
			}, true)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(full))}, nil
		}
		remotes.mu.Unlock()

		if err := svc.SyncRemoteDirectory(ctx, chID); err != nil {
			t.Fatalf("valid remote sync failed: %v", err)
		}
		st, err = svc.DirectoryState(ctx, chID)
		if err != nil || st.Status != model.DirectorySyncStatusSynced || st.ContactsCount != 1 || st.GroupsCount != 1 || st.MembersCount != 1 || st.SyncEpoch != 2 || st.Seq != 10 {
			t.Fatalf("synced directory state = %+v err=%v", st, err)
		}

		remotes.mu.Lock()
		remotes.handler = func(_ *http.Request) (*http.Response, error) {
			stale := encodeExportStream(t, model.DirectoryExportHeader{
				Type:           "header",
				OwnerMorningID: ownerID,
				SyncEpoch:      1,
				Seq:            99,
				HasBaseline:    true,
			}, []model.DirectoryExportRecord{
				{Type: "contact", Contact: &model.DirectoryExportContact{ID: "c1", Name: "Stale v1", DisplayName: "Stale v1", SortName: "c1"}},
			}, true)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(stale))}, nil
		}
		remotes.mu.Unlock()

		if err := svc.SyncRemoteDirectory(ctx, chID); err != nil {
			t.Fatalf("stale snapshot should be safely ignored without error: %v", err)
		}
		c1, err := store.LocalContact(ctx, chID, "c1")
		if err != nil || c1.Name != "Alice v2" {
			t.Fatalf("stale snapshot overwrote contact: %+v err=%v", c1, err)
		}
	})
}

func TestRemoteDirectorySyncQueueTimeoutStartsAfterSlotM4(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Admin: true})
		store := db.New(h)
		svc, err := channel.New(8, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })
		svc.SetSyncTimeout(150 * time.Millisecond)

		ownerID := base.NewMorningID()
		chIDs := []base.ChannelID{"ch_s1at12", "ch_s1at23", "ch_s1at34"}
		for _, id := range chIDs {
			if _, err := store.SaveRemoteChannelsV2(ctx, ownerID, []model.RemoteChannel{{
				Channel:     model.Channel{ID: id, MorningID: ownerID, ChannelType: "discord", AccountID: string(id), Name: string(id)},
				MorningName: "owner-m4",
			}}, nil); err != nil {
				t.Fatal(err)
			}
			if err := store.SetChannelEnablement(ctx, id, model.ChannelEnablementEnabled); err != nil {
				t.Fatal(err)
			}
		}

		blockFirstTwo := make(chan struct{})
		started := make(chan base.ChannelID, 3)
		remotes := &stubPinnedRemotes{
			ownerID: ownerID,
			handler: func(req *http.Request) (*http.Response, error) {
				var target base.ChannelID
				for _, id := range chIDs {
					if bytes.Contains([]byte(req.URL.Path), []byte(id)) {
						target = id
						break
					}
				}
				started <- target
				if target != chIDs[2] {
					<-blockFirstTwo
				}
				raw := encodeExportStream(t, model.DirectoryExportHeader{
					Type:           "header",
					OwnerMorningID: ownerID,
					SyncEpoch:      1,
					Seq:            1,
					HasBaseline:    true,
				}, []model.DirectoryExportRecord{
					{Type: "contact", Contact: &model.DirectoryExportContact{ID: "u1", Name: "User", DisplayName: "User", SortName: "u1"}},
				}, true)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw))}, nil
			},
		}
		svc.SetRemotes(remotes)

		var wg sync.WaitGroup
		errs := make([]error, 3)
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = svc.SyncRemoteDirectory(ctx, chIDs[idx])
			}(i)
		}
		<-started
		<-started

		wg.Go(func() {
			errs[2] = svc.SyncRemoteDirectory(ctx, chIDs[2])
		})

		time.Sleep(220 * time.Millisecond)
		stQueued, err := svc.DirectoryState(ctx, chIDs[2])
		if err != nil || stQueued.Status != model.DirectorySyncStatusQueued {
			t.Fatalf("3rd channel state while waiting for slot = %+v err=%v, want queued", stQueued, err)
		}
		close(blockFirstTwo)
		wg.Wait()

		if errs[2] != nil {
			t.Fatalf("3rd channel timed out while waiting in queue (M4 violated): %v", errs[2])
		}
		stDone, err := svc.DirectoryState(ctx, chIDs[2])
		if err != nil || stDone.Status != model.DirectorySyncStatusSynced || stDone.ContactsCount != 1 {
			t.Fatalf("3rd channel final state = %+v err=%v, want synced with 1 contact", stDone, err)
		}
	})
}

func TestReviewM5InflightSyncCannotOverwritePurgedCache(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		for _, tc := range []struct {
			name     string
			usePatch bool
			reenable bool
		}{
			{name: "delete_cache", usePatch: false, reenable: false},
			{name: "patch_purge_cache", usePatch: true, reenable: false},
			{name: "purge_then_reenable_race", usePatch: false, reenable: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				store := db.New(h)
				if err := store.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := store.EnsureMorning(ctx); err != nil {
					t.Fatal(err)
				}
				ownerID := base.NewMorningID()
				chID := base.NewChannelID()
				if _, err := store.SaveRemoteChannelsV2(ctx, ownerID, []model.RemoteChannel{{
					Channel:     model.Channel{ID: chID, MorningID: ownerID, ChannelType: "fixture", AccountID: "acct-m5", Name: "remote-m5"},
					MorningName: "Owner-M5",
					Online:      true,
				}}, nil); err != nil {
					t.Fatal(err)
				}
				if err := store.SetChannelEnablement(ctx, chID, model.ChannelEnablementEnabled); err != nil {
					t.Fatal(err)
				}

				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				remotes := &stubPinnedRemotes{
					ownerID: ownerID,
					handler: func(_ *http.Request) (*http.Response, error) {
						once.Do(func() { close(entered) })
						<-release
						raw := encodeExportStream(t, model.DirectoryExportHeader{
							Type:           "header",
							OwnerMorningID: ownerID,
							SyncEpoch:      1,
							Seq:            1,
							HasBaseline:    true,
						}, []model.DirectoryExportRecord{
							{Type: "contact", Contact: &model.DirectoryExportContact{ID: "c1", Name: "Zombie", DisplayName: "Zombie", SortName: "zombie", IsContact: true}},
						}, true)
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": {"application/x-ndjson"}},
							Body:       io.NopCloser(bytes.NewReader(raw)),
						}, nil
					},
				}

				evHub, err := events.New()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = evHub.Close() })
				svc, err := channel.New(8, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, evHub)
				if err != nil {
					t.Fatal(err)
				}
				svc.SetRemotes(remotes)
				t.Cleanup(func() { _ = svc.Close() })

				errCh := make(chan error, 1)
				go func() {
					errCh <- svc.SyncRemoteDirectory(ctx, chID)
				}()

				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("in-flight sync did not reach pinned request")
				}

				if err := store.SetChannelEnablement(ctx, chID, model.ChannelEnablementDisabled); err != nil {
					t.Fatal(err)
				}
				if tc.usePatch {
					if err := store.PurgeChannelDirectoryCache(ctx, chID, model.ArchiveReasonChannelDisabled); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := svc.PurgeRemoteDirectoryCache(ctx, chID); err != nil {
						t.Fatal(err)
					}
				}
				if tc.reenable {
					if err := store.SetChannelEnablement(ctx, chID, model.ChannelEnablementEnabled); err != nil {
						t.Fatal(err)
					}
				}

				close(release)
				syncErr := <-errCh
				if !errors.Is(syncErr, model.ErrDirectorySyncAborted) {
					t.Fatalf("in-flight sync err = %v, want ErrDirectorySyncAborted", syncErr)
				}

				contacts, err := store.ContactsByIDs(ctx, chID, []string{"c1"})
				if err != nil {
					t.Fatal(err)
				}
				if len(contacts) != 0 {
					t.Fatalf("purged cache must remain empty, got %+v", contacts)
				}
				state, err := store.SyncState(ctx, chID)
				if err != nil && !errors.Is(err, errors.ErrNotFound) {
					t.Fatal(err)
				}
				if state.LastAppliedSeq != 0 {
					t.Fatalf("sync watermark must remain 0 after purge, got %d", state.LastAppliedSeq)
				}
			})
		}
	})
}

func TestR3TakeoverWhileSyncing(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		store := db.New(h)
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		local, err := store.EnsureMorning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ownerID := base.NewMorningID()
		chID := base.NewChannelID()
		if err := store.SaveRemote(ctx, model.Morning{ID: ownerID, Name: "Owner-R3", DirectLink: true, Enabled: true, URL: "http://owner-r3.local"}, true); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveRemoteChannelsV2(ctx, ownerID, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chID, MorningID: ownerID, ChannelType: "fixture", AccountID: "acct-r3", SelfID: "uid_r3", Name: "remote-r3"},
			MorningName: "Owner-R3",
			Online:      true,
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, chID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		remotes := &stubPinnedRemotes{
			ownerID: ownerID,
			handler: func(_ *http.Request) (*http.Response, error) {
				once.Do(func() { close(entered) })
				<-release
				raw := encodeExportStream(t, model.DirectoryExportHeader{
					Type:           "header",
					OwnerMorningID: ownerID,
					SyncEpoch:      1,
					Seq:            1,
					HasBaseline:    true,
				}, []model.DirectoryExportRecord{
					{Type: "contact", Contact: &model.DirectoryExportContact{ID: "c1", Name: "Zombie", DisplayName: "Zombie", SortName: "zombie", IsContact: true}},
				}, true)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/x-ndjson"}},
					Body:       io.NopCloser(bytes.NewReader(raw)),
				}, nil
			},
		}

		evHub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = evHub.Close() })
		svc, err := channel.New(8, channel.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, evHub)
		if err != nil {
			t.Fatal(err)
		}
		svc.SetRemotes(remotes)
		t.Cleanup(func() { _ = svc.Close() })

		errCh := make(chan error, 1)
		go func() {
			errCh <- svc.SyncRemoteDirectory(ctx, chID)
		}()

		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("in-flight remote sync did not reach pinned export")
		}

		_, regErr := store.SaveInfo(ctx, model.Channel{
			RequestedChannelID: chID,
			ChannelType:        "fixture",
			AccountID:          "acct-r3-local",
			SelfID:             "uid_r3",
			DisplayName:        "Moved Local",
			Finger:             "f-r3-local",
		})
		if !errors.Is(regErr, model.ErrChannelOwnershipClaimPending) {
			t.Fatalf("expected moved_to_local claim pending, got %v", regErr)
		}
		claims, err := store.ListOwnershipClaims(ctx, model.ClaimStatusPending)
		if err != nil || len(claims) != 1 || claims[0].Kind != model.ClaimKindMovedToLocal {
			t.Fatalf("expected 1 moved_to_local claim, got %+v err=%v", claims, err)
		}
		if _, err := store.ResolveOwnershipClaim(ctx, claims[0].ID, model.ClaimActionTakeOver, claims[0].Revision); err != nil {
			t.Fatal(err)
		}
		svc.TriggerRemoteDirectorySync(chID, true)

		close(release)
		syncErr := <-errCh
		if !errors.Is(syncErr, model.ErrDirectorySyncAborted) {
			t.Fatalf("stale pre-takeover sync err = %v, want ErrDirectorySyncAborted", syncErr)
		}

		chAfter, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatal(err)
		}
		if chAfter.MorningID != local.ID || !chAfter.DirectoryReconcileRequired {
			t.Fatalf("channel after aborted stale sync must stay owned by local with reconcile=true: %+v", chAfter)
		}
		var exportedBefore []model.DirectoryExportRecord
		hdrBefore, err := store.ExportChannelDirectory(ctx, chID, func(rec model.DirectoryExportRecord) error {
			exportedBefore = append(exportedBefore, rec)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if hdrBefore.HasBaseline || len(exportedBefore) != 0 {
			t.Fatalf("stale pre-takeover sync leaked exportable baseline: hdr=%+v records=%+v", hdrBefore, exportedBefore)
		}

		emitted := false
		if err := store.ApplySyncStream(ctx, chID, db.SyncCommit{
			Seq: 1, PreviousSeq: 0, Full: true, Count: 1, Scopes: []string{"contacts"},
		}, func() (db.SyncChange, error) {
			if emitted {
				return db.SyncChange{}, io.EOF
			}
			emitted = true
			return db.SyncChange{
				Kind: "contacts", ID: "c2",
				Contact: model.Contact{ChannelID: chID, ID: "c2", Name: "FreshLocal", DisplayName: "FreshLocal", SortName: "freshlocal", IsContact: true},
			}, nil
		}); err != nil {
			t.Fatal(err)
		}
		var exportedAfter []model.DirectoryExportRecord
		hdrAfter, err := store.ExportChannelDirectory(ctx, chID, func(rec model.DirectoryExportRecord) error {
			exportedAfter = append(exportedAfter, rec)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !hdrAfter.HasBaseline || hdrAfter.OwnerMorningID != local.ID || hdrAfter.SyncEpoch != 1 || hdrAfter.Seq != 1 || len(exportedAfter) != 1 || exportedAfter[0].Contact == nil || exportedAfter[0].Contact.ID != "c2" {
			t.Fatalf("expected fresh local baseline export: hdr=%+v records=%+v", hdrAfter, exportedAfter)
		}
	})
}
