package link

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestR2RemovalDrain(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, _ := newTeardownService(t, h, nil)
		peerID := base.NewMorningID()
		ch1 := base.NewChannelID()
		ch2 := base.NewChannelID()
		peerIdentity := Identity{ID: peerID, Name: "drain-peer", Version: Version}
		peerSessionCh := make(chan *tunnel.Session, 1)
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(IdentityHeader, EncodeIdentity(peerIdentity))
			session, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Errorf("upgrade: %v", err)
				return
			}
			peerSessionCh <- session
		}))
		t.Cleanup(endpoint.Close)
		if _, err := a.Add(t.Context(), endpoint.URL, "secret-key", nil); err != nil {
			t.Fatal(err)
		}
		peerSession := <-peerSessionCh
		initialSyncDone := make(chan struct{})
		var syncOnce sync.Once
		peerServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && r.URL.Path == "/identity" {
				syncOnce.Do(func() { close(initialSyncDone) })
			}
			w.WriteHeader(http.StatusNoContent)
		})}
		peerServeDone := make(chan struct{})
		go func() { defer close(peerServeDone); _ = peerSession.Serve(peerServer) }()
		t.Cleanup(func() { _ = peerServer.Close(); _ = peerSession.Close(); <-peerServeDone })
		select {
		case <-initialSyncDone:
		case <-time.After(3 * time.Second):
			t.Fatal("initial outbound sync did not settle")
		}

		client := &http.Client{Transport: peerSession.Transport(), Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		if err := pushAdvertisement(t.Context(), client, wireSnapshot(t, advertisement{
			ID: ch1, MorningID: peerID, MorningName: peerIdentity.Name, Name: "c1", AccountID: "a1", Type: "fixture", Permission: permissionRead, OwnerTimestamp: time.Now().UTC(), Online: true,
		})); err != nil {
			t.Fatal(err)
		}

		if err := a.RemoveWithOptions(t.Context(), string(peerID), model.RemoteRemovalOptions{Mode: model.RemoveModeStandard, Revision: "stale-rev"}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("expected 409 for stale revision, got %v", err)
		}
		rowAfter409, err := a.get(t.Context(), peerID)
		if err != nil || !rowAfter409.OutboundConnected {
			t.Fatalf("stale 409 must keep live outbound connection: row=%+v err=%v", rowAfter409, err)
		}

		prev, err := a.RemovalPreview(t.Context(), string(peerID))
		if err != nil {
			t.Fatal(err)
		}

		rmPaused, rmRelease := make(chan struct{}), make(chan struct{})
		releaseRm := sync.OnceFunc(func() { close(rmRelease) })
		t.Cleanup(releaseRm)
		var armRm atomic.Bool
		var rmOnce sync.Once
		hook := "test:r2_removal_drain_after_channel_delete"
		if err := h.Write().Callback().Delete().After("gorm:delete").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "channels" && armRm.Load() && armRm.CompareAndSwap(true, false) {
				rmOnce.Do(func() { close(rmPaused) })
				<-rmRelease
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Delete().Remove(hook) })

		armRm.Store(true)
		removeDone := make(chan error, 1)
		go func() {
			removeDone <- a.RemoveWithOptions(t.Context(), string(peerID), model.RemoteRemovalOptions{Mode: model.RemoveModeStandard, Revision: prev.Revision})
		}()

		select {
		case <-rmPaused:
		case <-time.After(3 * time.Second):
			t.Fatal("RemoveWithOptions did not pause inside RemoveRemoteDevice")
		}

		putDone := make(chan error, 1)
		go func() {
			payload := wireSnapshot(t, advertisement{
				ID: ch2, MorningID: peerID, MorningName: peerIdentity.Name, Name: "resurrect", AccountID: "a2", Type: "fixture", Permission: permissionRead, OwnerTimestamp: time.Now().UTC(), Online: true,
			})
			putDone <- pushAdvertisement(context.Background(), client, payload)
		}()

		select {
		case err := <-putDone:
			releaseRm()
			t.Fatalf("in-flight PUT /channels completed (%v) before RemoveWithOptions released peer gate", err)
		case <-time.After(150 * time.Millisecond):
		}

		releaseRm()
		select {
		case err := <-removeDone:
			if err != nil {
				t.Fatalf("RemoveWithOptions failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("RemoveWithOptions hung waiting for drain")
		}
		select {
		case <-putDone:
		case <-time.After(5 * time.Second):
			t.Fatal("in-flight PUT /channels did not exit cleanly")
		}

		for _, id := range []base.ChannelID{ch1, ch2} {
			if _, err := a.store.Channel(t.Context(), string(id)); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("channel %s remained or resurrected after removal: err=%v", id, err)
			}
		}
	})
}
