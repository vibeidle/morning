package db_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestCase8ConcurrentDeleteRemoteChannelAndDirectorySync verifies that DeleteRemoteChannelWithOptions
// and a remote L1 ApplySyncStream serialize on the channels FOR UPDATE lock:
//   - Zero orphaned contacts/groups/group_members/channel_sync_states remain after deletion;
//   - When deletion wins first, remote ApplySyncStream returns ErrDirectorySyncAborted (M10).
func TestCase8ConcurrentDeleteRemoteChannelAndDirectorySync(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}

		peerA := base.NewMorningID()
		chA := base.NewChannelID()
		if _, err := store.SaveRemoteChannelsV2(ctx, peerA, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chA, MorningID: peerA, ChannelType: "fixture", AccountID: "acct-a", Name: "ChanA"},
			MorningName: "PeerA",
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, chA, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteRemoteChannelWithOptions(ctx, chA, model.DeleteRemoteChannelOptions{RequireDetached: true}); err != nil {
			t.Fatalf("DeleteRemoteChannelWithOptions: %v", err)
		}
		prepared, err := store.PrepareSync(ctx, chA, []string{"contacts", "groups", "members"}, func(add func(db.SyncChange) error) (int64, error) {
			if err := add(db.SyncChange{Kind: "contacts", ID: "c1", Contact: model.Contact{ChannelID: chA, ID: "c1", Name: "Alice", DisplayName: "Alice", SortName: "alice"}}); err != nil {
				return 0, err
			}
			return 1, nil
		})
		if err != nil {
			t.Fatalf("PrepareSync: %v", err)
		}
		defer prepared.Close()
		prepared.SetRemoteOrigin(peerA, 1)
		if syncErr := prepared.Apply(ctx); !errors.Is(syncErr, model.ErrDirectorySyncAborted) {
			t.Fatalf("Apply after channel deleted = %v, want ErrDirectorySyncAborted", syncErr)
		}

		peerB := base.NewMorningID()
		chB := base.NewChannelID()
		if _, err := store.SaveRemoteChannelsV2(ctx, peerB, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chB, MorningID: peerB, ChannelType: "fixture", AccountID: "acct-b", Name: "ChanB"},
			MorningName: "PeerB",
		}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, chB, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		preparedB, err := store.PrepareSync(ctx, chB, []string{"contacts", "groups", "members"}, func(add func(db.SyncChange) error) (int64, error) {
			for i := range 20 {
				cid := fmt.Sprintf("c-%02d", i)
				if err := add(db.SyncChange{Kind: "contacts", ID: cid, Contact: model.Contact{ChannelID: chB, ID: cid, Name: cid, DisplayName: cid, SortName: cid}}); err != nil {
					return 0, err
				}
			}
			if err := add(db.SyncChange{Kind: "groups", ID: "g1", CompleteMembers: true, Group: model.Group{ChannelID: chB, ID: "g1", Name: "Team", DisplayName: "Team", SortName: "team"}}); err != nil {
				return 0, err
			}
			if err := add(db.SyncChange{Kind: "members", ID: "c-00", GroupID: "g1", Member: model.GroupMember{ChannelID: chB, GroupID: "g1", ContactID: "c-00", Name: "c-00", DisplayName: "c-00", SortName: "c-00"}}); err != nil {
				return 0, err
			}
			return 1, nil
		})
		if err != nil {
			t.Fatalf("PrepareSync B: %v", err)
		}
		defer preparedB.Close()
		preparedB.SetRemoteOrigin(peerB, 1)

		paused, release := make(chan struct{}), make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseOnce)
		var armed atomic.Bool
		var pauseOnce sync.Once
		hook := "test:case8_sync_delete_race"
		if err := h.Write().Callback().Create().After("gorm:create").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "contacts" && armed.Load() && armed.CompareAndSwap(true, false) {
				pauseOnce.Do(func() { close(paused) })
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Create().Remove(hook) })

		armed.Store(true)
		syncDone := make(chan error, 1)
		go func() {
			syncDone <- preparedB.Apply(ctx)
		}()

		select {
		case <-paused:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for ApplySyncStream to write contacts")
		}

		delDone := make(chan error, 1)
		go func() {
			delDone <- store.DeleteRemoteChannelWithOptions(ctx, chB, model.DeleteRemoteChannelOptions{RequireDetached: true})
		}()

		time.Sleep(100 * time.Millisecond)
		releaseOnce()

		if err := <-syncDone; err != nil {
			t.Fatalf("ApplySyncStream B failed: %v", err)
		}
		if err := <-delDone; err != nil {
			t.Fatalf("DeleteRemoteChannelWithOptions B failed: %v", err)
		}

		var cCount, gCount, mCount, sCount int64
		_ = h.Read().Model(&model.Contact{}).Where("channel_id = ?", chB).Count(&cCount).Error
		_ = h.Read().Model(&model.Group{}).Where("channel_id = ?", chB).Count(&gCount).Error
		_ = h.Read().Model(&model.GroupMember{}).Where("channel_id = ?", chB).Count(&mCount).Error
		_ = h.Read().Model(&model.ChannelSyncState{}).Where("channel_id = ?", chB).Count(&sCount).Error
		if cCount != 0 || gCount != 0 || mCount != 0 || sCount != 0 {
			t.Fatalf("orphaned L1 rows after concurrent sync+delete: contacts=%d groups=%d members=%d sync_states=%d", cCount, gCount, mCount, sCount)
		}
		if _, err := store.MorningByID(ctx, peerB); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected ghost morning %s to be GC'd, got err=%v", peerB, err)
		}
	})
}

// TestCase8ConcurrentDeleteAndSaveRemoteChannelsV2 verifies strict mornings (ID ASC) -> channels (ID ASC)
// lock ordering under heavy concurrency: zero deadlocks and zero ownerless channels.
func TestCase8ConcurrentDeleteAndSaveRemoteChannelsV2(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}

		owner1 := base.NewMorningID()
		owner2 := base.NewMorningID()
		ch1 := base.NewChannelID()
		ch2 := base.NewChannelID()

		const rounds = 20
		var wg sync.WaitGroup
		errCh := make(chan error, rounds*4)

		for r := range rounds {
			wg.Add(3)
			go func(round int) {
				defer wg.Done()
				_, err := store.SaveRemoteChannelsV2(ctx, owner1, []model.RemoteChannel{
					{Channel: model.Channel{ID: ch2, MorningID: owner2, ChannelType: "fixture", AccountID: "a2", Name: fmt.Sprintf("ch2-%d", round)}, MorningName: "Owner2"},
					{Channel: model.Channel{ID: ch1, MorningID: owner1, ChannelType: "fixture", AccountID: "a1", Name: fmt.Sprintf("ch1-%d", round)}, MorningName: "Owner1"},
				}, nil)
				if err != nil {
					errCh <- fmt.Errorf("SaveRemoteChannelsV2 round %d: %w", round, err)
				}
			}(r)
			go func(round int) {
				defer wg.Done()
				if err := store.DeleteRemoteChannelWithOptions(ctx, ch1, model.DeleteRemoteChannelOptions{}); err != nil && !errors.Is(err, errors.ErrConflict) {
					errCh <- fmt.Errorf("Delete ch1 round %d: %w", round, err)
				}
			}(r)
			go func(round int) {
				defer wg.Done()
				if err := store.DeleteRemoteChannelWithOptions(ctx, ch2, model.DeleteRemoteChannelOptions{}); err != nil && !errors.Is(err, errors.ErrConflict) {
					errCh <- fmt.Errorf("Delete ch2 round %d: %w", round, err)
				}
			}(r)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}

		var orphanCount int64
		if err := h.Read().Raw("SELECT COUNT(*) FROM channels c WHERE NOT EXISTS (SELECT 1 FROM mornings m WHERE m.id = c.morning_id)").Scan(&orphanCount).Error; err != nil {
			t.Fatal(err)
		}
		if orphanCount != 0 {
			t.Fatalf("found %d ownerless channels after concurrent SaveRemoteChannelsV2 + DeleteRemoteChannel", orphanCount)
		}
	})
}

// TestCase8ConcurrentRemoveRemoteDeviceAndInboundSaveRemote verifies unified
// api_keys (ID ASC) -> mornings (ID ASC) -> channels (ID ASC) lock order (S6):
// concurrent RemoveRemoteDevice and inbound SaveRemote sharing an API key never deadlock.
func TestCase8ConcurrentRemoveRemoteDeviceAndInboundSaveRemote(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}

		for round := range 15 {
			keyID := base.NewAPIKeyID()
			if err := h.Write().Create(&model.APIKey{
				ID:            keyID,
				Name:          fmt.Sprintf("shared-key-%d", round),
				Key:           fmt.Sprintf("synthetic-key-%d-%s", round, keyID),
				Status:        model.APIKeyStatusActive,
				AllChannels:   true,
				MorningAccess: true,
			}).Error; err != nil {
				t.Fatal(err)
			}

			peerA := base.NewMorningID()
			peerB := base.NewMorningID()
			if err := store.SaveRemote(ctx, model.Morning{ID: peerA, Name: "PeerA", Accessor: keyID, DirectLink: true}, false); err != nil {
				t.Fatal(err)
			}
			chA := base.NewChannelID()
			if _, err := store.SaveRemoteChannelsV2(ctx, peerA, []model.RemoteChannel{{
				Channel:     model.Channel{ID: chA, MorningID: peerA, ChannelType: "fixture", AccountID: "acct", Name: "A"},
				MorningName: "PeerA",
			}}, nil); err != nil {
				t.Fatal(err)
			}

			var wg sync.WaitGroup
			errCh := make(chan error, 2)
			wg.Add(2)
			go func() {
				defer wg.Done()
				if err := store.RemoveRemoteDevice(ctx, peerA, model.RemoteRemovalOptions{
					Mode:          model.RemoveModeStandard,
					DisableAPIKey: true,
				}); err != nil {
					errCh <- fmt.Errorf("round %d RemoveRemoteDevice: %w", round, err)
				}
			}()
			go func() {
				defer wg.Done()
				err := store.SaveRemote(ctx, model.Morning{ID: peerB, Name: "PeerB", Accessor: keyID, DirectLink: true}, false)
				if err != nil && !errors.Is(err, errors.ErrUnauthenticated) {
					errCh <- fmt.Errorf("round %d SaveRemote: %w", round, err)
				}
			}()
			wg.Wait()
			close(errCh)
			for err := range errCh {
				t.Fatal(err)
			}
		}
	})
}
