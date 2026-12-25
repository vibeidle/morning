package channel

import (
	"encoding/json/v2"
	"fmt"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type overflowFixture struct {
	service *Service
	entry   *backupEntry
	publish func(kind, id, content string) event.PublishResult
	message func(id string) (model.Message, error)
	await   func(what string, done func() bool)
}

// newOverflowFixture starts backups for one Channel; beforeReplay, when set, is installed before any event flows.
func newOverflowFixture(t *testing.T, store *db.Store, beforeReplay func(backupEvent)) overflowFixture {
	t.Helper()
	ctx := t.Context()
	home := t.TempDir()
	s, err := New(1, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err = s.StartBackups(ctx, home, nil); err != nil {
		t.Fatal(err)
	}
	s.backups.beforeReplay = beforeReplay
	info, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "overflow", SelfID: "self", Finger: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateMessageBackup(ctx, info.ID, true); err != nil {
		t.Fatal(err)
	}
	e, err := s.backups.entry(info.ID)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	return overflowFixture{
		service: s,
		entry:   e,
		publish: func(kind, id, content string) event.PublishResult {
			t.Helper()
			var raw []byte
			var err error
			if kind == "message.removed" {
				raw, err = json.Marshal(channelclient.MessageRemoved{SessionID: "s", ID: id})
			} else {
				raw, err = json.Marshal(channelclient.MessageResp{ID: id, SessionID: "s", Type: "text", Content: content, Time: at})
			}
			if err != nil {
				t.Fatal(err)
			}
			return s.backups.enqueue(event.Event{Type: kind, ChannelID: string(info.ID), Data: raw}, info.SelfID)
		},
		message: func(id string) (model.Message, error) {
			e.mu.RLock()
			defer e.mu.RUnlock()
			return db.New(e.handle).Message(ctx, info.ID, "s", id)
		},
		await: func(what string, done func() bool) {
			t.Helper()
			for deadline := time.Now().Add(8 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("backup never reached: %s", what)
				}
			}
		},
	}
}

// fill holds the queue reader on one event, then fills the queue until a creation is dropped. The caller unlocks entry.operation.
func (f overflowFixture) fill(t *testing.T) {
	t.Helper()
	f.entry.operation.Lock()
	if got := f.publish("message.created", "held", "held by the reader"); got != event.Accepted {
		f.entry.operation.Unlock()
		t.Fatalf("held event = %s", got)
	}
	f.await("reader holding one event", func() bool { return len(f.service.backups.events) == 0 })
}

func (f overflowFixture) fillRest(t *testing.T) {
	t.Helper()
	for i := range 1024 {
		if f.publish("message.created", fmt.Sprintf("filler-%d", i), "filler") == event.Dropped {
			return
		}
	}
	f.entry.operation.Unlock()
	t.Fatal("backup queue never filled")
}

// Edits and recalls admitted while the backup queue is full still reach the backup, after every event queued before them.
func TestBackupKeepsEditsAndRecallsWhenQueueIsFull(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newOverflowFixture(t, store, nil)
		publish, message, await := f.publish, f.message, f.await
		for _, id := range []string{"edited", "recalled"} {
			if got := publish("message.created", id, "original"); got != event.Accepted {
				t.Fatalf("create %s = %s", id, got)
			}
		}
		await("created messages", func() bool {
			_, editedErr := message("edited")
			_, recalledErr := message("recalled")
			return editedErr == nil && recalledErr == nil
		})

		f.fill(t)
		if got := publish("message.updated", "edited", "older edit"); got != event.Accepted {
			f.entry.operation.Unlock()
			t.Fatalf("queued edit = %s", got)
		}
		f.fillRest(t)
		edit, recall := publish("message.updated", "edited", "newest edit"), publish("message.removed", "recalled", "")
		stale := publish("message.updated", "recalled", "edit after recall")
		f.entry.operation.Unlock()
		if edit != event.Accepted || recall != event.Accepted || stale != event.Accepted {
			t.Fatalf("edit, recall and late edit over a full queue = %s, %s, %s; want accepted", edit, recall, stale)
		}
		await("newest edit and recall", func() bool {
			edited, err := message("edited")
			_, recallErr := message("recalled")
			return err == nil && edited.Content == "newest edit" && errors.Is(recallErr, errors.ErrNotFound)
		})
	})
}

// An edit that arrives while a held recall is being replayed must not overtake it and bring the recalled message back.
func TestBackupRecallReplayIsNotOvertaken(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		reached, release := make(chan struct{}), make(chan struct{})
		f := newOverflowFixture(t, store, func(item backupEvent) {
			if item.kind == "message.removed" {
				close(reached)
				<-release
			}
		})
		if got := f.publish("message.created", "recalled", "original"); got != event.Accepted {
			t.Fatalf("create = %s", got)
		}
		f.await("created message", func() bool { _, err := f.message("recalled"); return err == nil })
		f.fill(t)
		f.fillRest(t)
		if got := f.publish("message.removed", "recalled", ""); got != event.Accepted {
			f.entry.operation.Unlock()
			t.Fatalf("recall over a full queue = %s", got)
		}
		f.entry.operation.Unlock()
		<-reached
		late := f.publish("message.updated", "recalled", "edit during replay")
		close(release)
		if late != event.Accepted {
			t.Fatalf("edit during replay = %s", late)
		}
		if got := f.publish("message.created", "sentinel", "after everything"); got != event.Accepted {
			t.Fatalf("sentinel = %s", got)
		}
		f.await("sentinel after the replay", func() bool { _, err := f.message("sentinel"); return err == nil })
		if got, err := f.message("recalled"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("recalled message after replay = %+v, %v; want not found", got, err)
		}
	})
}
