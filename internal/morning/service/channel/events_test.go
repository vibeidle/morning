package channel

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSyncDeltaEventOutcomes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, err := newConnections(1, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, nil, HeartbeatInterval)
		if err != nil {
			t.Fatal(err)
		}
		s.store = store
		defer s.Close()
		info, err := store.SaveInfo(t.Context(), model.Channel{ChannelType: "mock", AccountID: "delta", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil })
		if err != nil {
			t.Fatal(err)
		}
		session := newSyncSession(t)
		setTools := func(cache toolCache) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.tools[info.ID] = cache
			s.bindings[info.ID].ready = true
			s.bindings[info.ID].session = session
		}
		report := func(raw string, want string) {
			t.Helper()
			err := s.WithSession(t.Context(), info.ID, "fixture", func(ctx context.Context, _ model.Channel) error {
				got, err := s.ReportEvent(ctx, base.ChannelEvent{ChannelType: info.ChannelType, AccountID: info.AccountID, Type: "sync.delta", Data: jsontext.Value(raw)})
				if err != nil || string(got) != want {
					t.Fatalf("%s: %s %v, want %s", raw, got, err, want)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		report(`{"seq":1}`, "conflict")
		setTools(toolCache{})
		report(`{"seq":1}`, "rejected")
		if _, err := s.CallTool(t.Context(), model.ToolInvocation{ChannelID: info.ID, Name: channelclient.ToolChannelInfo}, nil); !errors.Is(err, errors.ErrInternal) {
			t.Fatal("missing caller was silently attributed", err)
		}
		principalCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: "system:analyze", Admin: true})
		if _, err := s.CallTool(principalCtx, model.ToolInvocation{ChannelID: info.ID, Name: channelclient.ToolChannelInfo}, nil); errors.Is(err, errors.ErrInternal) {
			t.Fatal("authenticated principal caller should not fail caller identity check", err)
		}
		s.mu.Lock()
		s.bindings[info.ID].client = channelclient.New(session.Transport(), time.Second)
		s.mu.Unlock()
		stale := context.WithValue(t.Context(), internalClientKey{}, channelclient.New(nil, time.Second))
		if _, err := s.CallTool(stale, model.ToolInvocation{ChannelID: info.ID, Name: channelclient.ToolChannelInfo, CallerKind: "internal", CallerID: "directory"}, nil); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("stale typed client switched to a new connection", err)
		}
		setTools(toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}})
		report(`{"seq":1}`, "conflict")
		if err := store.ApplySyncStream(t.Context(), info.ID, db.SyncCommit{Full: true, Seq: 1, Scopes: []string{"contacts", "groups", "members"}}, func() (db.SyncChange, error) { return db.SyncChange{}, io.EOF }); err != nil {
			t.Fatal(err)
		}
		report(`{"seq":2,"contacts":[{"id":"alice","name":"Alice","phones":["001"],"payload":{"n":9007199254740993}}],"groups":[{"id":"g","members":[{"contactID":"alice","nickName":"group name"}]}]}`, "accepted")
		row, err := store.Contact(t.Context(), string(info.ID), "alice")
		if err != nil || row.Name != "Alice" || len(row.Phones) != 1 || row.Phones[0] != "001" {
			t.Fatal(row, err)
		}
		payload, err := row.Payload.Decode[map[string]int64]()
		if err != nil || payload["n"] != 9007199254740993 {
			t.Fatal(payload, err)
		}
		report(`{"seq":2,"contacts":[{"id":"alice","name":"must not overwrite"}]}`, "duplicate")
		report(`{"seq":4}`, "conflict")
		report(`{"seq":0}`, "rejected")
		report(`{"seq":3,"contacts":[{"id":"alice","payload":{"name":"bad\u0000value"}}]}`, "rejected")
		for _, raw := range []string{
			`{"seq":3,"contacts":[{"id":""}]}`,
			`{"seq":3,"contacts":[{"id":"a","name":"bad\u0000name"}]}`,
			`{"seq":3,"groups":[{"id":"g","name":"bad\u0000name"}]}`,
			`{"seq":3,"groups":[{"id":"g","members":[{"contactID":"a","nickName":"bad\u0000name"}]}]}`,
			`{"seq":3,"groups":[{"id":"g","members":[{"contactID":""}]}]}`,
			`{"seq":3,"groups":[{"id":"g","members":[{"contactID":"a"},{"contactID":"a"}]}]}`,
		} {
			report(raw, "rejected")
			state, err := store.SyncState(t.Context(), info.ID)
			if err != nil || state.LastAppliedSeq != 2 {
				t.Fatal("rejected delta changed baseline", state, err)
			}
		}
		report(`{"seq":3,"removedContactIDs":[""]}`, "rejected")
		report(`{"seq":2,"fullSyncRequired":true}`, "accepted")
		report(`{"seq":3,"fullSyncRequired":true}`, "conflict")
		report(`{"seq":3,"contacts":[{"id":"alice","name":""}],"groups":[{"id":"g","members":[]}]}`, "accepted")
		row, err = store.Contact(t.Context(), string(info.ID), "alice")
		if err != nil || row.Name != "" || len(row.Phones) != 0 {
			t.Fatal("zero values not replaced", row, err)
		}
		report(`{"seq":4,"removedContactIDs":["alice"],"removedGroupIDs":["g"]}`, "accepted")
		if _, err := store.Contact(t.Context(), string(info.ID), "alice"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("explicit removal failed", err)
		}
		setTools(toolCache{refreshing: true})
		report(`{"seq":5}`, "conflict")
	})
}

func TestInfoMerge(t *testing.T) {
	t.Parallel()
	original := model.Channel{ID: base.NewChannelID(), ChannelType: "mock", AccountID: "fixed", SelfID: "self", Name: "owner", Alias: "alias", DisplayName: "before", AvatarURL: "avatar", Comment: "note"}
	var source channelclient.InfoResp
	if err := json.Unmarshal([]byte(`{"displayName":"","payload":{"n":9007199254740993},"channelType":"evil","accountID":"evil"}`), &source); err != nil {
		t.Fatal(err)
	}
	got, err := withInfo(original, source)
	if err != nil || got.ID != original.ID || got.AccountID != "fixed" || got.ChannelType != "mock" || got.DisplayName != "" || got.Name != "owner" || got.Alias != "alias" || got.SelfID != "self" || got.AvatarURL != "avatar" || got.Comment != "note" {
		t.Fatal(got, err)
	}
	payload, err := got.Payload.Decode[map[string]int64]()
	if err != nil || payload["n"] != 9007199254740993 {
		t.Fatal(payload, err)
	}
}

func TestChannelUpdatedPersistsAndPublishes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, err := newConnections(1, ToolConfig{Timeout: time.Second}, nil, HeartbeatInterval)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.store = store
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		s.events = hub
		sub, err := hub.Subscribe(event.ChannelUpdated, "update-test")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Stop()
		info, err := store.SaveInfo(t.Context(), model.Channel{ChannelType: "mock", AccountID: "updated", Name: "owner", Alias: "alias", DisplayName: "before", SelfID: "self", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil })
		if err != nil {
			t.Fatal(err)
		}
		raw := jsontext.Value(`{"displayName":"","avatarURL":"after","channelType":"evil","accountID":"evil","payload":{"n":9007199254740993}}`)
		err = s.WithSession(t.Context(), info.ID, "fixture", func(ctx context.Context, _ model.Channel) error {
			result, err := s.ReportEvent(ctx, base.ChannelEvent{ChannelType: info.ChannelType, AccountID: info.AccountID, Type: event.ChannelUpdated, Data: raw})
			if err == nil && result != event.Accepted {
				t.Fatalf("unexpected notification %s", result)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		persisted, err := store.Channel(t.Context(), string(info.ID))
		if err != nil || persisted.DisplayName != "" || persisted.Name != "updated" || persisted.AvatarURL != "after" || persisted.SelfID != "self" || persisted.ChannelType != "mock" || persisted.AccountID != "updated" || string(persisted.Payload.Bytes()) != `{"n":9007199254740993}` {
			t.Fatal(persisted, err)
		}
		select {
		case got := <-sub.Events():
			if got.ChannelID != string(info.ID) || string(got.Data) != string(raw) {
				t.Fatal(got)
			}
		case <-time.After(time.Second):
			t.Fatal("channel.updated was not published")
		}
		var updates sync.WaitGroup
		for _, patch := range []string{`{"displayName":"concurrent"}`, `{"selfID":"updated-self"}`} {
			updates.Go(func() {
				err := s.WithSession(t.Context(), info.ID, "fixture", func(ctx context.Context, _ model.Channel) error {
					_, err := s.ReportEvent(ctx, base.ChannelEvent{ChannelType: info.ChannelType, AccountID: info.AccountID, Type: event.ChannelUpdated, Data: jsontext.Value(patch)})
					return err
				})
				if err != nil {
					t.Error(err)
				}
			})
		}
		updates.Wait()
		persisted, err = store.Channel(t.Context(), string(info.ID))
		if err != nil || persisted.DisplayName != "concurrent" || persisted.Name != "updated" || persisted.SelfID != "updated-self" || persisted.AvatarURL != "after" {
			t.Fatal("concurrent partial updates lost fields", persisted, err)
		}
	})
}

func TestReportEventRejectsSystemNames(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, err := newConnections(1, ToolConfig{Timeout: time.Second}, nil, HeartbeatInterval)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.store = store
		info, err := store.SaveInfo(t.Context(), model.Channel{ChannelType: "mock", AccountID: "reserved", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil })
		if err != nil {
			t.Fatal(err)
		}
		err = s.WithSession(t.Context(), info.ID, "fixture", func(ctx context.Context, _ model.Channel) error {
			reserved := append(event.ReservedSystemEvents(), "plugin.spoof.test")
			if len(reserved) == 0 {
				t.Fatal("ReservedSystemEvents returned empty list")
			}
			for _, name := range reserved {
				got, err := s.ReportEventBatch(ctx, []base.ChannelEvent{{ChannelType: info.ChannelType, AccountID: info.AccountID, Type: name, Data: jsontext.Value(`{}`)}})
				if err != nil || len(got) != 1 || got[0].Notification != event.Rejected || got[0].Reason == "" {
					t.Errorf("reserved %s = (%+v, %v), want rejected with reason", name, got, err)
				}
			}
			got, err := s.ReportEvent(ctx, base.ChannelEvent{ChannelType: info.ChannelType, AccountID: info.AccountID, Type: "custom.notice", Data: jsontext.Value(`{}`)})
			if err == nil && got == event.Rejected {
				t.Errorf("custom.notice unexpectedly rejected")
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestReportEventInvalidTimeDetail(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, err := newConnections(1, ToolConfig{Timeout: time.Second}, nil, HeartbeatInterval)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.store = store
		info, err := store.SaveInfo(t.Context(), model.Channel{ChannelType: "mock", AccountID: "bad-time", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil })
		if err != nil {
			t.Fatal(err)
		}
		future := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		err = s.WithSession(t.Context(), info.ID, "fixture", func(ctx context.Context, _ model.Channel) error {
			got, err := s.ReportEventBatch(ctx, []base.ChannelEvent{{
				ChannelType: info.ChannelType,
				AccountID:   info.AccountID,
				Type:        "custom.notice",
				Time:        &future,
				Data:        jsontext.Value(`{}`),
			}})
			if err != nil || len(got) != 1 {
				t.Fatalf("expected per-item rejection without batch error, got (%+v, %v)", got, err)
			}
			const want = "time must have a year between 1 and 9999"
			if got[0].Notification != event.Rejected || got[0].Reason != want {
				t.Fatalf("ReportEventBatch[0] = %+v, want rejected with reason %q", got[0], want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestReportEventBatchAdmissionRateAndPartialResults(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s, err := newConnections(4, ToolConfig{Timeout: time.Second}, nil, HeartbeatInterval)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.store = store

		fixed := time.Now()
		s.SetEventBatchLimit(1, 2, func() time.Time { return fixed })

		register := func(account string) model.Channel {
			t.Helper()
			info, err := store.SaveInfo(t.Context(), model.Channel{ChannelType: "mock", AccountID: account, Finger: "fixture-" + account})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.register(t.Context(), info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
				t.Fatal(err)
			}
			return info
		}
		first := register("batch-1")
		second := register("batch-2")

		if got, err := s.ReportEventBatch(t.Context(), nil); got != nil || !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("empty batch = (%v, %v), want (nil, ErrInvalidArgument)", got, err)
		}
		tooMany := make([]base.ChannelEvent, maxEventBatchSize+1)
		if got, err := s.ReportEventBatch(t.Context(), tooMany); got != nil || !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("oversized batch = (%v, %v), want (nil, ErrInvalidArgument)", got, err)
		}
		if got, err := s.ReportEventBatch(t.Context(), []base.ChannelEvent{{Type: "custom.a", Data: jsontext.Value(`{}`)}}); got != nil || !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("unbound batch = (%v, %v), want (nil, ErrUnauthenticated)", got, err)
		}

		err = s.WithSession(t.Context(), first.ID, first.Finger, func(ctx context.Context, _ model.Channel) error {
			partial, err := s.ReportEventBatch(ctx, []base.ChannelEvent{
				{Type: "custom.ok", Data: jsontext.Value(`{}`)},
				{ChannelType: "other", AccountID: first.AccountID, Type: "custom.spoof", Data: jsontext.Value(`{}`)},
			})
			if !errors.Is(err, errors.ErrPermissionDenied) || len(partial) != 1 {
				t.Fatalf("identity override = (%v, %v), want 1 partial result + ErrPermissionDenied", partial, err)
			}
			okRes, err := s.ReportEventBatch(ctx, []base.ChannelEvent{{Type: "custom.ok", Data: jsontext.Value(`{}`)}})
			if err != nil || len(okRes) != 1 {
				t.Fatalf("second batch = (%v, %v), want 1 result", okRes, err)
			}
			if got, err := s.ReportEventBatch(ctx, []base.ChannelEvent{{Type: "custom.over", Data: jsontext.Value(`{}`)}}); got != nil || !errors.Is(err, errors.ErrResourceExhausted) {
				t.Fatalf("rate-limited batch = (%v, %v), want (nil, ErrResourceExhausted)", got, err)
			}
			if _, rpcErr := s.handleStdioEventsReport(ctx, jsontext.Value(`{"events":[{"type":"custom.over","data":{}}]}`)); rpcErr == nil {
				t.Fatal("stdio rate-limited batch unexpectedly succeeded")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		err = s.WithSession(t.Context(), second.ID, second.Finger, func(ctx context.Context, _ model.Channel) error {
			res, err := s.ReportEventBatch(ctx, []base.ChannelEvent{{Type: "custom.second", Data: jsontext.Value(`{}`)}})
			if err != nil || len(res) != 1 {
				t.Fatalf("second Channel batch = (%v, %v), want 1 result", res, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		fixed = fixed.Add(time.Second)
		err = s.WithSession(t.Context(), first.ID, first.Finger, func(ctx context.Context, _ model.Channel) error {
			res, err := s.ReportEventBatch(ctx, []base.ChannelEvent{{Type: "custom.refilled", Data: jsontext.Value(`{}`)}})
			if err != nil || len(res) != 1 {
				t.Fatalf("refilled batch = (%v, %v), want 1 result", res, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestReportEventBatchSegmentsOnChannelUpdatedRefreshesSelfID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, MessageValue)

		s, err := New(2, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		info, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "seg-acct", SelfID: "old-self", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.register(ctx, info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
			t.Fatal(err)
		}

		at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		batch := []base.ChannelEvent{
			{Type: "message.created", Time: &at, Data: jsontext.Value(`{"id":"m1","sessionID":"room","senderID":"new-self","type":"text","content":"before update"}`)},
			{Type: event.ChannelUpdated, Time: &at, Data: jsontext.Value(`{"selfID":"new-self"}`)},
			{Type: "message.created", Time: &at, Data: jsontext.Value(`{"id":"m2","sessionID":"room","senderID":"new-self","type":"text","content":"after update"}`)},
			{Type: "slack.custom_notice", Time: &at, Data: jsontext.Value(`{"k":1}`)},
		}
		var results []model.EventReportResult
		err = s.WithSession(ctx, info.ID, "fixture", func(bound context.Context, _ model.Channel) error {
			var rErr error
			results, rErr = s.ReportEventBatch(bound, batch)
			return rErr
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 4 {
			t.Fatalf("results = %v, want 4", results)
		}
		rows, err := store.ListEventAdmissions(ctx, info.ID, model.Page{Limit: 10})
		if err != nil || len(rows) != 4 {
			t.Fatalf("event_log rows = %+v (err=%v), want 4", rows, err)
		}
		if rows[0].MessageID != "m1" || rows[0].IsSelf {
			t.Fatalf("m1 before channel.updated had IsSelf=%v, want false", rows[0].IsSelf)
		}
		if rows[1].Type != event.ChannelUpdated {
			t.Fatalf("rows[1].Type = %q, want %q", rows[1].Type, event.ChannelUpdated)
		}
		if rows[2].MessageID != "m2" || !rows[2].IsSelf {
			t.Fatalf("m2 after channel.updated had IsSelf=%v, want true", rows[2].IsSelf)
		}
		if rows[3].Type != "slack.custom_notice" || rows[3].EventID == "" {
			t.Fatalf("rows[3] = %+v", rows[3])
		}
		known := hub.KnownEventTypes()
		hasCustom := false
		for _, k := range known {
			if k == "slack.custom_notice" {
				hasCustom = true
			}
		}
		if !hasCustom {
			t.Fatalf("KnownEventTypes %v missing slack.custom_notice", known)
		}
	})
}

func TestReportEventBatchPerItemRejectionAndStdioUnknownFields(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, MessageValue)

		s, err := New(2, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		info, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "per-item", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.register(ctx, info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
			t.Fatal(err)
		}

		err = s.WithSession(ctx, info.ID, "fixture", func(bound context.Context, _ model.Channel) error {
			res, err := s.ReportEventBatch(bound, []base.ChannelEvent{
				{Type: "custom.first", Data: jsontext.Value(`{"n":1}`)},
				{Type: "bad name", Data: jsontext.Value(`{"n":2}`)},
				{Type: "custom.third", Data: jsontext.Value(`{"n":3}`)},
			})
			if err != nil {
				t.Fatalf("batch 1 unexpected error: %v", err)
			}
			if len(res) != 3 || res[0].Notification != event.Accepted || res[1].Notification != event.Rejected || res[1].Reason == "" || res[2].Notification != event.Accepted {
				t.Fatalf("batch 1 results = %+v", res)
			}

			res, err = s.ReportEventBatch(bound, []base.ChannelEvent{
				{Type: "message.created", Data: jsontext.Value(`{"id":"m1","sessionID":"room","type":"text","content":"ok1"}`)},
				{Type: "message.created", Data: jsontext.Value(`{"id":"m2","type":"text","content":"missing sessionID"}`)},
				{Type: "message.created", Data: jsontext.Value(`{"id":"m3","sessionID":"room","type":"text","content":"ok3"}`)},
			})
			if err != nil {
				t.Fatalf("batch 2 unexpected error: %v", err)
			}
			if len(res) != 3 || res[0].Notification != event.Accepted || res[1].Notification != event.Rejected || res[1].Reason == "" || res[2].Notification != event.Accepted {
				t.Fatalf("batch 2 results = %+v", res)
			}

			stdioOut, rpcErr := s.handleStdioEventsReport(bound, jsontext.Value(`{"futureBatchField":true,"events":[{"type":"custom.stdio_ok","futureField":123,"data":{"ok":true}}]}`))
			if rpcErr != nil {
				t.Fatalf("stdio unknown fields rejected: %v", rpcErr)
			}
			if stdioOut == nil {
				t.Fatal("stdio output is nil")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		rows, err := store.ListEventAdmissions(ctx, info.ID, model.Page{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 5 {
			t.Fatalf("committed rows = %d, want 5 (%+v)", len(rows), rows)
		}
		wantTypes := []string{"custom.first", "custom.third", "message.created", "message.created", "custom.stdio_ok"}
		for i, want := range wantTypes {
			if rows[i].Type != want {
				t.Fatalf("rows[%d].Type = %q, want %q", i, rows[i].Type, want)
			}
		}
		if rows[2].MessageID != "m1" || rows[3].MessageID != "m3" {
			t.Fatalf("committed message IDs = (%q, %q), want (m1, m3)", rows[2].MessageID, rows[3].MessageID)
		}
	})
}

func TestReportEventMessageCreatedFillsEnvelopeTimeFromDataTime(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, MessageValue)

		sub, err := hub.Subscribe("message.created", "m11-test")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Stop()

		s, err := New(2, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		info, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "m11", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.register(ctx, info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
			t.Fatal(err)
		}

		wantTime := time.Date(2026, 12, 24, 10, 20, 30, 0, time.UTC)
		err = s.WithSession(ctx, info.ID, "fixture", func(bound context.Context, _ model.Channel) error {
			res, err := s.ReportEventBatch(bound, []base.ChannelEvent{{
				Type: "message.created",
				Data: jsontext.Value(`{"id":"m-time","sessionID":"room","type":"text","content":"hello","time":"2026-12-24T10:20:30Z"}`),
			}})
			if err != nil || len(res) != 1 || res[0].Notification != event.Accepted {
				t.Fatalf("ReportEventBatch = (%+v, %v)", res, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		select {
		case got := <-sub.Events():
			if !got.Time.Equal(wantTime) {
				t.Fatalf("live event.Time = %v, want %v", got.Time, wantTime)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for message.created live event")
		}

		rows, err := store.ListEventAdmissions(ctx, info.ID, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows = (%+v, %v)", rows, err)
		}
		if !rows[0].Time.Equal(wantTime) {
			t.Fatalf("event_log.Time = %v, want %v", rows[0].Time, wantTime)
		}
	})
}

func TestReportEventBatchRejectsClosedStandardAndInvalidNames(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, MessageValue)

		s, err := New(2, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		info, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "m3-closed", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.register(ctx, info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
			t.Fatal(err)
		}

		rejectedNames := []string{
			"message.create",
			"contact.foo",
			"group.updated",
			"session.updated",
			"submessage.updated",
			"channel.status",
			"webhook.test",
			"directory.updated",
			"Slack.事件",
		}
		batch := make([]base.ChannelEvent, 0, len(rejectedNames)+1)
		for _, name := range rejectedNames {
			batch = append(batch, base.ChannelEvent{Type: name, Data: jsontext.Value(`{}`)})
		}
		batch = append(batch, base.ChannelEvent{Type: "slack.database.changed", Data: jsontext.Value(`{"ok":true}`)})

		err = s.WithSession(ctx, info.ID, "fixture", func(bound context.Context, _ model.Channel) error {
			res, err := s.ReportEventBatch(bound, batch)
			if err != nil {
				t.Fatalf("unexpected batch error: %v", err)
			}
			if len(res) != len(batch) {
				t.Fatalf("len(res) = %d, want %d", len(res), len(batch))
			}
			for i, name := range rejectedNames {
				if res[i].Notification != event.Rejected || res[i].Reason == "" {
					t.Errorf("%s result = %+v, want rejected with reason", name, res[i])
				}
			}
			last := res[len(res)-1]
			if last.Notification != event.Accepted {
				t.Errorf("valid sibling slack.database.changed = %+v, want accepted", last)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		rows, err := store.ListEventAdmissions(ctx, info.ID, model.Page{Limit: 20})
		if err != nil || len(rows) != 1 || rows[0].Type != "slack.database.changed" {
			t.Fatalf("event_log rows = %+v (err=%v), want only slack.database.changed", rows, err)
		}
	})
}

// TestStdioEventsReportRejectsMalformedAndUnstorableItemsIndividually verifies M2 and M3 over stdio JSON-RPC.
func TestStdioEventsReportRejectsMalformedAndUnstorableItemsIndividually(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, MessageValue)

		s, err := New(2, ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		info, err := store.SaveInfo(ctx, model.Channel{
			ChannelType: "mock",
			AccountID:   "stdio-m23",
			DisplayName: "stdio_orig",
			SelfID:      "stdio_self",
			Finger:      "fixture",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.register(ctx, info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name   string
			middle string
		}{
			{"bad_time", `{"type":"rpa.bad_time","time":"yesterday","data":{}}`},
			{"bad_type", `{"type":77,"data":{}}`},
			{"nul_data", `{"type":"rpa.nul","data":{"note":"a\u0000b"}}`},
			{"overflow_number", `{"type":"rpa.big","data":{"n":1e200000}}`},
			{"channel_updated_nul_note", `{"type":"channel.updated","data":{"displayName":"stdio_changed","note":"a\u0000b"}}`},
			{"channel_updated_nul_self", `{"type":"channel.updated","data":{"displayName":"stdio_changed","selfID":"bad\u0000id"}}`},
		}

		err = s.WithSession(ctx, info.ID, "fixture", func(bound context.Context, _ model.Channel) error {
			for _, tc := range cases {
				params := jsontext.Value(`{"events":[` +
					`{"type":"custom.first","data":{"case":"` + tc.name + `"}},` +
					tc.middle + `,` +
					`{"type":"custom.last","data":{"case":"` + tc.name + `"}}` +
					`]}`)
				out, rpcErr := s.handleStdioEventsReport(bound, params)
				if rpcErr != nil {
					t.Fatalf("%s: unexpected rpc error: %v", tc.name, rpcErr)
				}
				rawOut, marshalErr := json.Marshal(out)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				var parsed struct {
					Events []struct {
						Notification string `json:"notification"`
						Reason       string `json:"reason"`
					} `json:"events"`
				}
				if err := json.Unmarshal(rawOut, &parsed); err != nil {
					t.Fatal(err)
				}
				if len(parsed.Events) != 3 {
					t.Fatalf("%s: len=%d (%+v), want 3", tc.name, len(parsed.Events), parsed.Events)
				}
				if parsed.Events[0].Notification != string(event.Accepted) || parsed.Events[1].Notification != string(event.Rejected) || parsed.Events[1].Reason == "" || parsed.Events[2].Notification != string(event.Accepted) {
					t.Fatalf("%s: results=%+v, want [accepted, rejected+reason, accepted]", tc.name, parsed.Events)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		persisted, err := store.Channel(ctx, string(info.ID))
		if err != nil {
			t.Fatal(err)
		}
		if persisted.DisplayName != "stdio_orig" || persisted.SelfID != "stdio_self" {
			t.Fatalf("stdio rejected channel.updated mutated channel info: %+v", persisted)
		}

		rows, err := store.ListEventAdmissions(ctx, info.ID, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != len(cases)*2 {
			t.Fatalf("event_log rows = %d, want %d", len(rows), len(cases)*2)
		}
	})
}

// TestChannelOfflineDebounceReconnectCloseStartupAndSpoofRejection verifies Deliverable 1:
// channel.offline fires once per sustained outage, cancels on quick reconnect or Close, fires on startup for unconnected local channels, and rejects channel spoofing.
func TestChannelOfflineDebounceReconnectCloseStartupAndSpoofRejection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, MessageValue)

		sub, err := hub.Subscribe(event.ChannelOffline, "offline-test")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Stop()

		s, err := New(4, ToolConfig{Timeout: time.Second}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		s.SetOfflineThreshold(60 * time.Millisecond)

		info, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "offline-ch", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.register(ctx, info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
			t.Fatal(err)
		}

		err = s.WithSession(ctx, info.ID, "fixture", func(bound context.Context, _ model.Channel) error {
			res, rErr := s.ReportEventBatch(bound, []base.ChannelEvent{{Type: event.ChannelOffline, Data: jsontext.Value(`{"since":"2026-12-25T00:00:00Z"}`)}})
			if rErr != nil || len(res) != 1 || res[0].Notification != event.Rejected || res[0].Reason == "" {
				t.Fatalf("spoofed channel.offline = (%+v, %v), want rejected with reason", res, rErr)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		setOnline := func(online bool) {
			s.mu.Lock()
			b := s.bindings[info.ID]
			if b != nil && b.online != online {
				b.online = online
				s.publishStatus(b, online)
			}
			s.mu.Unlock()
		}

		setOnline(true)
		setOnline(false)
		time.Sleep(15 * time.Millisecond)
		setOnline(true)
		select {
		case got := <-sub.Events():
			t.Fatalf("quick reconnect emitted unexpected channel.offline: %+v", got)
		case <-time.After(110 * time.Millisecond):
		}

		setOnline(false)
		var first event.Event
		select {
		case first = <-sub.Events():
		case <-time.After(time.Second):
			t.Fatal("expected channel.offline after sustained outage")
		}
		if first.ChannelID != string(info.ID) || !first.Durable {
			t.Fatalf("first channel.offline = %+v, want durable event for %s", first, info.ID)
		}
		var payload struct {
			Since time.Time `json:"since"`
		}
		if err := json.Unmarshal(first.Data, &payload); err != nil || payload.Since.IsZero() {
			t.Fatalf("channel.offline payload = %s (err=%v), want valid RFC3339 since", first.Data, err)
		}
		select {
		case dup := <-sub.Events():
			t.Fatalf("channel.offline repeated during same outage: %+v", dup)
		case <-time.After(120 * time.Millisecond):
		}

		rows, err := store.ListEventAdmissions(ctx, info.ID, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 || rows[0].Type != event.ChannelOffline {
			t.Fatalf("event_log rows = %+v (err=%v), want 1 channel.offline", rows, err)
		}

		setOnline(true)
		setOnline(false)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-sub.Events():
			t.Fatalf("graceful Close emitted unexpected channel.offline: %+v", got)
		case <-time.After(120 * time.Millisecond):
		}

		s2, err := New(4, ToolConfig{Timeout: time.Second}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer s2.Close()
		s2.SetOfflineThreshold(50 * time.Millisecond)
		if err := s2.Start(ctx); err != nil {
			t.Fatal(err)
		}
		s2.StartOfflineMonitoring(ctx)
		select {
		case startupEv := <-sub.Events():
			if startupEv.ChannelID != string(info.ID) || startupEv.Type != event.ChannelOffline {
				t.Fatalf("startup channel.offline = %+v, want channel %s", startupEv, info.ID)
			}
		case <-time.After(time.Second):
			t.Fatal("expected startup channel.offline for unconnected local channel")
		}
	})
}

// TestDirectoryUpdatedBatched5000ContactsNoLoopAndSpoofRejection verifies Deliverable 2:
// 5,000 contacts synced in one batch emit exactly 1 directory.updated with accurate counts, no sync loop, no event_log persistence, and reject channel spoofing.
func TestDirectoryUpdatedBatched5000ContactsNoLoopAndSpoofRejection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		hub.SetAdmission(store, MessageValue)

		sub, err := hub.Subscribe(event.DirectoryUpdated, "dir-test")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Stop()

		s, err := New(2, ToolConfig{Timeout: 5 * time.Second}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		info, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "dir-5k", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.register(ctx, info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
			t.Fatal(err)
		}

		err = s.WithSession(ctx, info.ID, "fixture", func(bound context.Context, _ model.Channel) error {
			res, rErr := s.ReportEventBatch(bound, []base.ChannelEvent{{Type: event.DirectoryUpdated, Data: jsontext.Value(`{"full":true,"contacts":1,"groups":0}`)}})
			if rErr != nil || len(res) != 1 || res[0].Notification != event.Rejected || res[0].Reason == "" {
				t.Fatalf("spoofed directory.updated = (%+v, %v), want rejected with reason", res, rErr)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		session := newSyncSession(t)
		s.mu.Lock()
		s.tools[info.ID] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
		s.bindings[info.ID].ready = true
		s.bindings[info.ID].session = session
		s.mu.Unlock()

		if err := store.ApplySyncStream(ctx, info.ID, db.SyncCommit{Full: true, Seq: 1, Scopes: []string{"contacts", "groups", "members"}}, func() (db.SyncChange, error) { return db.SyncChange{}, io.EOF }); err != nil {
			t.Fatal(err)
		}

		const batchSize = 5000
		contacts := make([]model.Contact, batchSize)
		for i := range batchSize {
			contacts[i] = model.Contact{ID: "c_" + string(rune('a'+(i%26))) + "_" + time.Duration(i).String(), Name: "User"}
		}
		wake := make(chan struct{}, 1)
		s.syncMu.Lock()
		s.wake[string(info.ID)] = wake
		s.syncMu.Unlock()

		err = s.WithSession(ctx, info.ID, "fixture", func(bound context.Context, _ model.Channel) error {
			return s.applySyncDelta(bound, string(info.ID), model.SyncDelta{
				Seq:      2,
				Contacts: contacts,
				Groups:   []model.Group{{ID: "g_1", Name: "Group 1"}},
			})
		})
		if err != nil {
			t.Fatalf("applySyncDelta 5000 contacts: %v", err)
		}

		var got event.Event
		select {
		case got = <-sub.Events():
		case <-time.After(time.Second):
			t.Fatal("expected directory.updated after 5000-contact delta")
		}
		if got.ChannelID != string(info.ID) || got.Durable {
			t.Fatalf("directory.updated = %+v, want non-durable event for %s", got, info.ID)
		}
		var body struct {
			Full     bool `json:"full"`
			Contacts int  `json:"contacts"`
			Groups   int  `json:"groups"`
		}
		if err := json.Unmarshal(got.Data, &body); err != nil {
			t.Fatal(err)
		}
		if body.Full || body.Contacts != batchSize || body.Groups != 1 {
			t.Fatalf("directory.updated payload = %+v, want {full:false, contacts:5000, groups:1}", body)
		}
		select {
		case extra := <-sub.Events():
			t.Fatalf("unexpected second directory.updated: %+v", extra)
		case <-time.After(80 * time.Millisecond):
		}
		select {
		case <-wake:
			t.Fatal("directory.updated must not re-trigger sync wake")
		default:
		}

		rows, err := store.ListEventAdmissions(ctx, info.ID, model.Page{Limit: 10})
		if err != nil || len(rows) != 0 {
			t.Fatalf("directory.updated must not persist to event_log, got %+v (%v)", rows, err)
		}
	})
}

// TestFullSyncDirectoryUpdatedIncludesPrunedContactsAndGroups verifies M2:
// Full sync directory.updated counts include absence-pruned contacts and groups (excluding group members).
func TestFullSyncDirectoryUpdatedIncludesPrunedContactsAndGroups(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		sub, err := hub.Subscribe(event.DirectoryUpdated, "dir-prune-test")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Stop()

		s, err := New(2, ToolConfig{Timeout: 5 * time.Second}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		info, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "dir-prune", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.register(ctx, info, func(context.Context, model.Channel) (model.Channel, error) { return info, nil }); err != nil {
			t.Fatal(err)
		}

		var round atomic.Int32
		sseServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			switch round.Add(1) {
			case 1:
				_, _ = io.WriteString(w, "id: 1\nevent: sync.header\ndata: {\"seq\":1}\n\n")
				_, _ = io.WriteString(w, "id: 2\nevent: sync.contact\ndata: {\"id\":\"c1\",\"name\":\"Alice\"}\n\n")
				_, _ = io.WriteString(w, "id: 3\nevent: sync.group\ndata: {\"id\":\"g1\",\"name\":\"Team\",\"members\":[{\"contactID\":\"c1\",\"nickName\":\"Ali\"}]}\n\n")
				_, _ = io.WriteString(w, "id: 4\nevent: sync.trailer\ndata: {\"seq\":1,\"contacts\":1,\"groups\":1,\"memberRefs\":1}\n\n")
				_, _ = io.WriteString(w, "id: 5\nevent: done\ndata: {}\n\n")
			case 2:
				_, _ = io.WriteString(w, "id: 1\nevent: sync.header\ndata: {\"seq\":2}\n\n")
				_, _ = io.WriteString(w, "id: 2\nevent: sync.group\ndata: {\"id\":\"g1\",\"name\":\"Team\",\"members\":[]}\n\n")
				_, _ = io.WriteString(w, "id: 3\nevent: sync.trailer\ndata: {\"seq\":2,\"contacts\":0,\"groups\":1,\"memberRefs\":0}\n\n")
				_, _ = io.WriteString(w, "id: 4\nevent: done\ndata: {}\n\n")
			default:
				_, _ = io.WriteString(w, "id: 1\nevent: sync.header\ndata: {\"seq\":3}\n\n")
				_, _ = io.WriteString(w, "id: 2\nevent: sync.trailer\ndata: {\"seq\":3,\"contacts\":0,\"groups\":0,\"memberRefs\":0}\n\n")
				_, _ = io.WriteString(w, "id: 3\nevent: done\ndata: {}\n\n")
			}
		}))
		defer sseServer.Close()

		session := newSyncSession(t)
		origURL := sseServer.URL
		client := channelclient.New(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = "http"
			clone.URL.Host = origURL[len("http://"):]
			return http.DefaultTransport.RoundTrip(clone)
		}), 5*time.Second)

		s.mu.Lock()
		s.tools[info.ID] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: channelclient.ToolSyncPull}}}}
		s.bindings[info.ID].ready = true
		s.bindings[info.ID].session = session
		s.bindings[info.ID].client = client
		s.mu.Unlock()

		readBody := func() (bool, int, int) {
			t.Helper()
			select {
			case ev := <-sub.Events():
				var body struct {
					Full     bool `json:"full"`
					Contacts int  `json:"contacts"`
					Groups   int  `json:"groups"`
				}
				if err := json.Unmarshal(ev.Data, &body); err != nil {
					t.Fatal(err)
				}
				return body.Full, body.Contacts, body.Groups
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for directory.updated")
				return false, 0, 0
			}
		}

		if _, err := s.Sync(ctx, string(info.ID), true); err != nil {
			t.Fatalf("round 1 Sync: %v", err)
		}
		full, contacts, groups := readBody()
		if !full || contacts != 1 || groups != 1 {
			t.Fatalf("round 1 directory.updated = {full:%v contacts:%d groups:%d}, want {true, 1, 1}", full, contacts, groups)
		}

		if _, err := s.Sync(ctx, string(info.ID), true); err != nil {
			t.Fatalf("round 2 Sync: %v", err)
		}
		if _, err := store.Contact(ctx, string(info.ID), "c1"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("round 2 contact c1 err = %v, want ErrNotFound", err)
		}
		full, contacts, groups = readBody()
		if !full || contacts != 1 || groups != 1 {
			t.Fatalf("round 2 directory.updated = {full:%v contacts:%d groups:%d}, want {true, 1, 1}", full, contacts, groups)
		}

		if _, err := s.Sync(ctx, string(info.ID), true); err != nil {
			t.Fatalf("round 3 Sync: %v", err)
		}
		if _, err := store.Group(ctx, string(info.ID), "g1"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("round 3 group g1 err = %v, want ErrNotFound", err)
		}
		full, contacts, groups = readBody()
		if !full || contacts != 0 || groups != 1 {
			t.Fatalf("round 3 directory.updated = {full:%v contacts:%d groups:%d}, want {true, 0, 1}", full, contacts, groups)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
