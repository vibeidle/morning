package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestWebSocketAdminOnlyPluginAndKVEvents(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := newLinkInstance(t, h)
		readableChannel, err := f.store.EnsureChannel(t.Context(), "mock", "ws-readable")
		if err != nil {
			t.Fatal(err)
		}
		otherChannel, err := f.store.EnsureChannel(t.Context(), "mock", "ws-other")
		if err != nil {
			t.Fatal(err)
		}
		adminKey, err := f.keys.Create(t.Context(), &model.APIKey{Name: "ws-admin", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		readerKey := fixtureReadKey(t, f, readableChannel.ID)

		adminStream := subscribeLinkEvents(t, f, adminKey.Key)
		readerStream := subscribeLinkEvents(t, f, readerKey.Key)

		published := []event.Event{
			{Type: event.PluginChanged, Data: jsontext.Value(`{"name":"local-demo","enabled":true}`)},
			{Type: event.PluginViewEvent, Data: jsontext.Value(`{"plugin":"local-demo","event":"status","data":{"ok":true}}`)},
			{Type: event.PluginConfigChanged, Data: jsontext.Value(`{"name":"local-demo"}`)},
			{Type: event.ViewKVChanged, Data: jsontext.Value(`{"scope":"plugin:local-demo","key":"k","revision":1}`)},
			{Type: event.ViewKVChanged, Data: jsontext.Value(`{"scope":"admin","key":"k","revision":1}`)},
			{ChannelID: string(otherChannel.ID), Type: event.ViewKVChanged, Data: jsontext.Value(`{"scope":"channel:` + string(otherChannel.ID) + `","key":"k","revision":1}`)},
			{ChannelID: string(readableChannel.ID), Type: event.ViewKVChanged, Data: jsontext.Value(`{"scope":"channel:` + string(readableChannel.ID) + `","key":"k","revision":1}`)},
		}
		for _, ev := range published {
			if _, err := f.events.Publish(t.Context(), ev); err != nil {
				t.Fatal(err)
			}
		}

		readerStream.expect(t, readableChannel.ID, event.ViewKVChanged, `{"scope":"channel:`+string(readableChannel.ID)+`","key":"k","revision":1}`)

		for i, want := range published {
			select {
			case got := <-adminStream.frames:
				if got.Type != want.Type {
					t.Fatalf("admin event[%d] type = %q, want %q", i, got.Type, want.Type)
				}
			case err := <-adminStream.failures:
				t.Fatalf("admin stream failed: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatalf("timed out waiting for admin event[%d] (%s)", i, want.Type)
			}
		}

		select {
		case leaked := <-readerStream.frames:
			t.Fatalf("unexpected event leaked to non-admin reader: %+v", leaked)
		case <-time.After(100 * time.Millisecond):
		}
	})
}

func TestWebSocketNonAdminThreeGatesAndViewerKeyIsolation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := newLinkInstance(t, h)
		adminKey, err := f.keys.Create(t.Context(), &model.APIKey{Name: "sse-admin", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		wsKeyA, err := f.keys.Create(t.Context(), &model.APIKey{Name: "sse-ws-a", WorkspaceRead: true})
		if err != nil {
			t.Fatal(err)
		}
		wsKeyB, err := f.keys.Create(t.Context(), &model.APIKey{Name: "sse-ws-b", WorkspaceRead: true})
		if err != nil {
			t.Fatal(err)
		}

		rawEv, err := json.Marshal(event.Event{
			Type:       event.ViewKVChanged,
			Visibility: model.PluginVisibilityWorkspace,
			ViewerKey:  string(wsKeyA.ID),
			Data:       jsontext.Value(`{"scope":"plugin:board:u:` + string(wsKeyA.ID) + `","key":"k","revision":1}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawEv), "Visibility") || strings.Contains(string(rawEv), "ViewerKey") || strings.Contains(string(rawEv), "visibility") || strings.Contains(string(rawEv), "viewerKey") {
			t.Fatalf("internal Event fields leaked in JSON: %s", rawEv)
		}

		adminStream := subscribeLinkEvents(t, f, adminKey.Key)
		streamA := subscribeLinkEvents(t, f, wsKeyA.Key)
		streamB := subscribeLinkEvents(t, f, wsKeyB.Key)

		evUserA := event.Event{
			Type:       event.ViewKVChanged,
			Visibility: model.PluginVisibilityWorkspace,
			ViewerKey:  string(wsKeyA.ID),
			Data:       jsontext.Value(`{"scope":"plugin:board:u:` + string(wsKeyA.ID) + `","key":"draft","revision":1}`),
		}
		evUserB := event.Event{
			Type:       event.ViewKVChanged,
			Visibility: model.PluginVisibilityWorkspace,
			ViewerKey:  string(wsKeyB.ID),
			Data:       jsontext.Value(`{"scope":"plugin:board:u:` + string(wsKeyB.ID) + `","key":"secret-b","revision":1}`),
		}
		evUserAdmin := event.Event{
			Type:       event.ViewKVChanged,
			Visibility: model.PluginVisibilityAdmin,
			ViewerKey:  "admin",
			Data:       jsontext.Value(`{"scope":"plugin:board:u:admin","key":"admin-pref","revision":1}`),
		}
		evSharedWorkspace := event.Event{
			Type:       event.ViewKVChanged,
			Visibility: model.PluginVisibilityWorkspace,
			Data:       jsontext.Value(`{"scope":"plugin:board:shared","key":"banner","revision":1}`),
		}
		evSharedAdmin := event.Event{
			Type:       event.ViewKVChanged,
			Visibility: model.PluginVisibilityAdmin,
			Data:       jsontext.Value(`{"scope":"plugin:admin-tool:shared","key":"internal","revision":1}`),
		}
		evPluginChanged := event.Event{
			Type:       event.PluginChanged,
			Visibility: model.PluginVisibilityWorkspace,
			Data:       jsontext.Value(`{"name":"board","enabled":true,"digest":"abc","sourceSessionID":"chat_sess_secret"}`),
		}
		evPluginConfig := event.Event{
			Type:       event.PluginConfigChanged,
			Visibility: model.PluginVisibilityWorkspace,
			Data:       jsontext.Value(`{"name":"board"}`),
		}
		evViewEvent := event.Event{
			Type:       event.PluginViewEvent,
			Visibility: model.PluginVisibilityWorkspace,
			Data:       jsontext.Value(`{"plugin":"board","event":"ping","data":{}}`),
		}

		for _, ev := range []event.Event{evUserA, evUserB, evUserAdmin, evSharedWorkspace, evSharedAdmin, evPluginChanged, evPluginConfig, evViewEvent} {
			if _, err := f.events.Publish(t.Context(), ev); err != nil {
				t.Fatal(err)
			}
		}

		nextFrame := func(t *testing.T, label string, s *eventStream) events.CloudEvent {
			t.Helper()
			select {
			case got := <-s.frames:
				return got
			case err := <-s.failures:
				t.Fatalf("%s stream failed: %v", label, err)
			case <-time.After(3 * time.Second):
				t.Fatalf("timed out waiting for frame on %s", label)
			}
			return events.CloudEvent{}
		}
		expectNone := func(t *testing.T, label string, s *eventStream) {
			t.Helper()
			select {
			case leaked := <-s.frames:
				t.Fatalf("%s received unexpected event: %+v (data=%s)", label, leaked, string(leaked.Data))
			case <-time.After(120 * time.Millisecond):
			}
		}

		a1 := nextFrame(t, "wsKeyA[0]", streamA)
		if a1.Type != event.ViewKVChanged || a1.Source != "/plugins/board" || !strings.Contains(string(a1.Data), `"key":"draft"`) {
			t.Fatalf("wsKeyA[0] = %+v data=%s", a1, string(a1.Data))
		}
		a2 := nextFrame(t, "wsKeyA[1]", streamA)
		if a2.Type != event.ViewKVChanged || !strings.Contains(string(a2.Data), `"key":"banner"`) {
			t.Fatalf("wsKeyA[1] = %+v data=%s", a2, string(a2.Data))
		}
		a3 := nextFrame(t, "wsKeyA[2]", streamA)
		if a3.Type != event.PluginChanged || strings.Contains(string(a3.Data), "sourceSessionID") || strings.Contains(string(a3.Data), "chat_sess_secret") {
			t.Fatalf("wsKeyA[2] leaked sourceSessionID: %+v data=%s", a3, string(a3.Data))
		}
		a4 := nextFrame(t, "wsKeyA[3]", streamA)
		if a4.Type != event.PluginConfigChanged {
			t.Fatalf("wsKeyA[3] = %+v", a4)
		}
		expectNone(t, "wsKeyA", streamA)

		b1 := nextFrame(t, "wsKeyB[0]", streamB)
		if b1.Type != event.ViewKVChanged || !strings.Contains(string(b1.Data), `"key":"secret-b"`) {
			t.Fatalf("wsKeyB[0] = %+v data=%s", b1, string(b1.Data))
		}
		b2 := nextFrame(t, "wsKeyB[1]", streamB)
		if b2.Type != event.ViewKVChanged || !strings.Contains(string(b2.Data), `"key":"banner"`) {
			t.Fatalf("wsKeyB[1] = %+v data=%s", b2, string(b2.Data))
		}
		b3 := nextFrame(t, "wsKeyB[2]", streamB)
		if b3.Type != event.PluginChanged || strings.Contains(string(b3.Data), "sourceSessionID") {
			t.Fatalf("wsKeyB[2] leaked sourceSessionID: %+v data=%s", b3, string(b3.Data))
		}
		b4 := nextFrame(t, "wsKeyB[3]", streamB)
		if b4.Type != event.PluginConfigChanged {
			t.Fatalf("wsKeyB[3] = %+v", b4)
		}
		expectNone(t, "wsKeyB", streamB)

		ad1 := nextFrame(t, "admin[0]", adminStream)
		if ad1.Type != event.ViewKVChanged || !strings.Contains(string(ad1.Data), `"key":"admin-pref"`) {
			t.Fatalf("admin[0] = %+v data=%s", ad1, string(ad1.Data))
		}
		ad2 := nextFrame(t, "admin[1]", adminStream)
		if ad2.Type != event.ViewKVChanged || !strings.Contains(string(ad2.Data), `"key":"banner"`) {
			t.Fatalf("admin[1] = %+v data=%s", ad2, string(ad2.Data))
		}
		ad3 := nextFrame(t, "admin[2]", adminStream)
		if ad3.Type != event.ViewKVChanged || !strings.Contains(string(ad3.Data), `"key":"internal"`) {
			t.Fatalf("admin[2] = %+v data=%s", ad3, string(ad3.Data))
		}
		ad4 := nextFrame(t, "admin[3]", adminStream)
		if ad4.Type != event.PluginChanged || !strings.Contains(string(ad4.Data), `"sourceSessionID":"chat_sess_secret"`) {
			t.Fatalf("admin[3] expected sourceSessionID preserved: %+v data=%s", ad4, string(ad4.Data))
		}
		ad5 := nextFrame(t, "admin[4]", adminStream)
		if ad5.Type != event.PluginConfigChanged {
			t.Fatalf("admin[4] = %+v", ad5)
		}
		ad6 := nextFrame(t, "admin[5]", adminStream)
		if ad6.Type != event.PluginViewEvent {
			t.Fatalf("admin[5] = %+v", ad6)
		}
		expectNone(t, "admin", adminStream)
	})
}
