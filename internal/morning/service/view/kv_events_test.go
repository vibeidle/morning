package view_test

import (
	"context"
	"encoding/json/v2"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type recordingKVPublisher struct {
	mu     sync.Mutex
	events []event.Event
}

func (p *recordingKVPublisher) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, ev)
	return event.Accepted, nil
}

func (p *recordingKVPublisher) take() []event.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.events
	p.events = nil
	return out
}

func TestKVPutAndDeleteEmitViewKVChanged(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		svc := view.New(store, nil, "")
		pub := &recordingKVPublisher{}
		svc.SetPublisher(pub)

		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true})
		channelID := base.NewChannelID()
		channelScope := "channel:" + string(channelID)

		if _, err := svc.PutKV(adminCtx, "plugin:local-demo", "layout", `{"tab":1}`, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DeleteKV(adminCtx, "plugin:local-demo", "layout", 1); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PutKV(adminCtx, channelScope, "draft", `"hi"`, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DeleteKV(adminCtx, channelScope, "draft", 0); err != nil {
			t.Fatal(err)
		}

		got := pub.take()
		if len(got) != 4 {
			t.Fatalf("got %d events, want 4", len(got))
		}
		type kvPayload struct {
			Scope    string `json:"scope"`
			Key      string `json:"key"`
			Revision int64  `json:"revision"`
			Deleted  bool   `json:"deleted"`
		}
		check := func(idx int, wantChannel, wantScope, wantKey string, wantRev int64, wantDel bool) {
			t.Helper()
			ev := got[idx]
			if ev.Type != event.ViewKVChanged || ev.ChannelID != wantChannel {
				t.Fatalf("event[%d] envelope = type:%q channel:%q, want type:%q channel:%q", idx, ev.Type, ev.ChannelID, event.ViewKVChanged, wantChannel)
			}
			var p kvPayload
			if err := json.Unmarshal(ev.Data, &p); err != nil {
				t.Fatal(err)
			}
			if p.Scope != wantScope || p.Key != wantKey || p.Revision != wantRev || p.Deleted != wantDel {
				t.Fatalf("event[%d] payload = %+v, want scope=%q key=%q rev=%d del=%v", idx, p, wantScope, wantKey, wantRev, wantDel)
			}
		}
		check(0, "", "plugin:local-demo", "layout", 1, false)
		check(1, "", "plugin:local-demo", "layout", 1, true)
		check(2, string(channelID), channelScope, "draft", 1, false)
		check(3, string(channelID), channelScope, "draft", 1, true)
	})
}

func TestKVPluginViewerKeyAndSharedVisibilityEvents(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		svc := view.New(store, nil, "")
		pub := &recordingKVPublisher{}
		svc.SetPublisher(pub)
		svc.SetPluginVisibility(func(_ context.Context, name string) (string, error) {
			if name == "team-board" {
				return model.PluginVisibilityWorkspace, nil
			}
			return model.PluginVisibilityAdmin, nil
		})

		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true})
		keyACtx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.APIKey, Subject: "key_a", APIKeyID: "key_a", WorkspaceRead: true})

		if _, err := svc.PutKV(keyACtx, "plugin:team-board:u:key_a", "k1", "v1", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PutKV(keyACtx, "plugin:team-board:u:key_b", "k1", "v1", 0); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("cross-key write err = %v, want ErrPermissionDenied", err)
		}
		if _, err := svc.PutKV(keyACtx, "plugin:team-board:shared", "k1", "v1", 0); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("non-admin :shared write err = %v, want ErrPermissionDenied", err)
		}
		if _, err := svc.PutKV(keyACtx, "plugin:admin-tool:u:key_a", "k1", "v1", 0); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("admin-only plugin :u: write err = %v, want ErrPermissionDenied", err)
		}
		if _, err := svc.PutKV(adminCtx, "plugin:team-board:shared", "banner", "hello", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PutKV(adminCtx, "plugin:team-board:u:admin", "theme", "dark", 0); err != nil {
			t.Fatal(err)
		}

		got := pub.take()
		if len(got) != 3 {
			t.Fatalf("got %d events, want 3", len(got))
		}
		if got[0].Visibility != model.PluginVisibilityWorkspace || got[0].ViewerKey != "key_a" {
			t.Fatalf("event[0] = vis:%q key:%q, want workspace/key_a", got[0].Visibility, got[0].ViewerKey)
		}
		if got[1].Visibility != model.PluginVisibilityWorkspace || got[1].ViewerKey != "" {
			t.Fatalf("event[1] = vis:%q key:%q, want workspace/empty", got[1].Visibility, got[1].ViewerKey)
		}
		if got[2].Visibility != model.PluginVisibilityAdmin || got[2].ViewerKey != "admin" {
			t.Fatalf("event[2] = vis:%q key:%q, want admin/admin", got[2].Visibility, got[2].ViewerKey)
		}
	})
}

func TestKVPatchPartialSuccessCoalescedEventAndViewerKeyIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		svc := view.New(store, nil, "")
		pub := &recordingKVPublisher{}
		svc.SetPublisher(pub)
		svc.SetPluginVisibility(func(_ context.Context, name string) (string, error) {
			if name == "team-board" {
				return model.PluginVisibilityWorkspace, nil
			}
			return model.PluginVisibilityAdmin, nil
		})

		keyACtx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.APIKey, Subject: "key_a", APIKeyID: "key_a", WorkspaceRead: true})
		scopeA := "plugin:team-board:u:key_a"

		if _, err := svc.PutKV(keyACtx, scopeA, "k1", "v1", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PutKV(keyACtx, scopeA, "k2", "v1", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PutKV(keyACtx, scopeA, "k3", "v1", 0); err != nil {
			t.Fatal(err)
		}
		pub.take()

		results, err := svc.PatchKV(keyACtx, scopeA, []model.KVPatchOp{
			{Op: "set", Key: "k1", Value: "v2", ExpectedRevision: 1},
			{Op: "set", Key: "k2", Value: "stale", ExpectedRevision: 99},
			{Op: "set", Key: "k4", Value: "new", ExpectedRevision: 0},
			{Op: "delete", Key: "k3", ExpectedRevision: 1},
		})
		if err != nil {
			t.Fatalf("PatchKV error: %v", err)
		}
		if len(results) != 4 {
			t.Fatalf("len(results) = %d, want 4", len(results))
		}
		if !results[0].OK || results[0].Version != 2 {
			t.Fatalf("results[0] = %+v, want ok version=2", results[0])
		}
		if results[1].OK || !results[1].Conflict || results[1].Current == nil || results[1].Current.Revision != 1 {
			t.Fatalf("results[1] = %+v, want conflict with current rev=1", results[1])
		}
		if !results[2].OK || results[2].Version != 1 {
			t.Fatalf("results[2] = %+v, want ok version=1", results[2])
		}
		if !results[3].OK || results[3].Version != 1 {
			t.Fatalf("results[3] = %+v, want ok deleted rev=1", results[3])
		}

		got := pub.take()
		if len(got) != 1 {
			t.Fatalf("got %d events, want 1 coalesced batch event", len(got))
		}
		if got[0].Type != event.ViewKVChanged || got[0].ViewerKey != "key_a" || got[0].Visibility != model.PluginVisibilityWorkspace {
			t.Fatalf("event envelope = type:%q viewerKey:%q vis:%q", got[0].Type, got[0].ViewerKey, got[0].Visibility)
		}
		var payload struct {
			Scope string   `json:"scope"`
			Keys  []string `json:"keys"`
		}
		if err := json.Unmarshal(got[0].Data, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Scope != scopeA || len(payload.Keys) != 3 || payload.Keys[0] != "k1" || payload.Keys[1] != "k4" || payload.Keys[2] != "k3" {
			t.Fatalf("payload = %+v, want scope=%q keys=[k1 k4 k3]", payload, scopeA)
		}

		tooMany := make([]model.KVPatchOp, model.KVMaxBatchOps+1)
		for i := range tooMany {
			tooMany[i] = model.KVPatchOp{Op: "set", Key: "x", Value: "y"}
		}
		if _, err := svc.PatchKV(keyACtx, scopeA, tooMany); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("201 ops err = %v, want ErrInvalidArgument", err)
		}
	})
}

func TestKVListPrefixPaginationAndScopeQuota(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		svc := view.New(store, nil, "")
		svc.SetMaxScopeBytes(100)
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true})
		scope := "plugin:quota-test"

		ops := []model.KVPatchOp{
			{Op: "set", Key: "wm:a", Value: "1"},
			{Op: "set", Key: "wm:b", Value: "2"},
			{Op: "set", Key: "wm:c", Value: "3"},
			{Op: "set", Key: "other:1", Value: "4"},
			{Op: "set", Key: "WM:upper", Value: "5"},
		}
		res, err := svc.PatchKV(adminCtx, scope, ops)
		if err != nil {
			t.Fatal(err)
		}
		for i, item := range res {
			if !item.OK {
				t.Fatalf("seed op %d failed: %+v", i, item)
			}
		}

		page1, err := svc.ListKVPage(adminCtx, scope, model.KVListOptions{Prefix: "wm:", Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(page1.Items) != 2 || page1.Items[0].Key != "wm:a" || page1.Items[1].Key != "wm:b" || !page1.Truncated || page1.NextCursor != "wm:b" {
			t.Fatalf("page1 = %+v, want [wm:a wm:b] truncated nextCursor=wm:b", page1)
		}

		page2, err := svc.ListKVPage(adminCtx, scope, model.KVListOptions{Prefix: "wm:", Limit: 2, Cursor: page1.NextCursor})
		if err != nil {
			t.Fatal(err)
		}
		if len(page2.Items) != 1 || page2.Items[0].Key != "wm:c" || page2.Truncated || page2.NextCursor != "" {
			t.Fatalf("page2 = %+v, want [wm:c] final page", page2)
		}

		if _, err := svc.PutKV(adminCtx, scope, "huge", "01234567890123456789012345678901234567890123456789012345678901234567890123456789", 0); !errors.Is(err, errors.ErrResourceExhausted) {
			t.Fatalf("PutKV over quota err = %v, want ErrResourceExhausted", err)
		}

		batchQuota, err := svc.PatchKV(adminCtx, scope, []model.KVPatchOp{
			{Op: "set", Key: "ok1", Value: "x"},
			{Op: "set", Key: "huge", Value: "01234567890123456789012345678901234567890123456789012345678901234567890123456789"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !batchQuota[0].OK || batchQuota[1].OK || batchQuota[1].Error == "" {
			t.Fatalf("batchQuota = %+v, want first ok and second quota error", batchQuota)
		}
	})
}
