package http

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// uiLinkedSource adds a switchable UI manifest resource to the linked fixture.
type uiLinkedSource struct {
	linkedSource
	sha *atomic.Pointer[string]
}

func (s uiLinkedSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/resources":
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"code":"ok","data":{"resources":[{"uri":%q,"name":"ui-manifest","mimeType":%q}]}}`, channelclient.UIManifestResourceURI, channelclient.UIManifestMIMEType)
		return
	case r.Method == http.MethodPost && r.URL.Path == "/resources/read":
		var req struct {
			URI string `json:"uri"`
		}
		_ = json.UnmarshalRead(r.Body, &req)
		w.Header().Set("Content-Type", "application/json")
		if req.URI != channelclient.UIManifestResourceURI {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"code":"common.not_found"}`)
			return
		}
		manifestText := fmt.Sprintf(`{"builtinView":"conversation","ui":{"document":"media://%s","sha256":%q,"bridge":1,"title":"Remote board"}}`, base.NewFileID(), *s.sha.Load())
		payload, _ := json.Marshal(channelclient.ResourceReadResult{
			Contents: []channelclient.ResourceContent{{
				URI:      channelclient.UIManifestResourceURI,
				MIMEType: channelclient.UIManifestMIMEType,
				Text:     manifestText,
			}},
		})
		fmt.Fprintf(w, `{"code":"ok","data":%s}`, payload)
		return
	}
	s.linkedSource.ServeHTTP(w, r)
}

func channelDetail(t *testing.T, f *linkInstance, id base.ChannelID) ChannelResp {
	t.Helper()
	var result struct {
		Data ChannelResp `json:"data"`
	}
	if err := json.Unmarshal(f.request(t, "GET", "/api/v1/channels/"+string(id), f.admin, "", 200), &result); err != nil {
		t.Fatal(err)
	}
	return result.Data
}

// A relay and a reader learn the owner's current UI manifest declaration through GET /api/v1/channels/{id} on each detail read.
func TestRemoteChannelUIManifestFollowsTheOwner(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		sha := &atomic.Pointer[string]{}
		first, second := strings.Repeat("1", 64), strings.Repeat("2", 64)
		sha.Store(&first)
		var x model.Channel
		channeltest.Connect(t, a.channels, uiLinkedSource{account: "ui-owner", sha: sha}, func(_ context.Context, v model.Channel) (model.Channel, error) { x = v; return v, nil })
		if got := channelDetail(t, a, x.ID).UIManifest; got == nil || got.UI == nil || got.UI.SHA256 != first || got.BuiltinView != "conversation" || got.UI.Title != "Remote board" {
			t.Fatalf("owner detail: %+v", got)
		}
		addHop(t, b, a, fixtureReadKey(t, a, x.ID).Key)
		awaitRemoteChannel(t, b, x.ID, true)
		addHop(t, c, b, allReadKey(t, b).Key)
		awaitRemoteChannel(t, c, x.ID, true)
		for _, f := range []*linkInstance{b, c} {
			if got := channelDetail(t, f, x.ID).UIManifest; got == nil || got.UI == nil || got.UI.SHA256 != first {
				t.Fatalf("remote detail: %+v", got)
			}
		}
		sha.Store(&second)
		if got := channelDetail(t, c, x.ID).UIManifest; got == nil || got.UI == nil || got.UI.SHA256 != second {
			t.Fatalf("reader kept a stale declaration: %+v", got)
		}
		if got := channelDetail(t, b, x.ID).UIManifest; got == nil || got.UI == nil || got.UI.SHA256 != second {
			t.Fatalf("relay kept a stale declaration: %+v", got)
		}
		for _, row := range listedChannels(t, c, c.admin) {
			if row.ID == string(x.ID) && (row.UIManifest == nil || row.UIManifest.UI == nil || row.UIManifest.UI.SHA256 != second) {
				t.Fatalf("listing does not carry the stored declaration: %+v", row.UIManifest)
			}
		}
	})
}

// Link GET /api/v1/channels/{id} enforces channel-level scope isolation with zero cross-channel metadata leakage.
func TestLinkChannelDetailScopeIsolation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		owner := newLinkInstance(t, h)
		shaX, shaY := strings.Repeat("a", 64), strings.Repeat("b", 64)
		shaXPtr, shaYPtr := &atomic.Pointer[string]{}, &atomic.Pointer[string]{}
		shaXPtr.Store(&shaX)
		shaYPtr.Store(&shaY)

		var x, y model.Channel
		channeltest.Connect(t, owner.channels, uiLinkedSource{account: "scoped-channel-x", sha: shaXPtr}, func(_ context.Context, v model.Channel) (model.Channel, error) { x = v; return v, nil })
		channeltest.Connect(t, owner.channels, uiLinkedSource{account: "secret-channel-y", sha: shaYPtr}, func(_ context.Context, v model.Channel) (model.Channel, error) { y = v; return v, nil })
		owner.request(t, "PUT", "/api/v1/channels/"+string(y.ID), owner.admin, `{"name":"secret-y-name","comment":"secret-y-comment"}`, http.StatusOK)

		handler := owner.api.LinkHandler()
		do := func(principal *auth.Principal, channelID string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/channels/"+channelID, nil)
			if principal != nil {
				req = req.WithContext(auth.WithPrincipal(req.Context(), principal))
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec
		}

		scopedToX := &auth.Principal{
			Kind:               auth.InstanceLink,
			Subject:            "mo_peer_scoped",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(x.ID), ReadOnly: true}},
		}

		allowed := do(scopedToX, string(x.ID))
		if allowed.Code != http.StatusOK {
			t.Fatalf("scoped link GET channel X = %d body=%s, want 200", allowed.Code, allowed.Body.String())
		}
		var detail struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(allowed.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode channel X detail: %v", err)
		}
		if detail.Data.ID != string(x.ID) || detail.Data.AccountID != "scoped-channel-x" || detail.Data.UIManifest == nil || detail.Data.UIManifest.UI == nil || detail.Data.UIManifest.UI.SHA256 != shaX {
			t.Fatalf("channel X detail = %+v", detail.Data)
		}

		deniedY := do(scopedToX, string(y.ID))
		if deniedY.Code != http.StatusForbidden {
			t.Fatalf("scoped link GET channel Y = %d body=%s, want 403", deniedY.Code, deniedY.Body.String())
		}
		deniedBody := deniedY.Body.String()
		for _, leaked := range []string{string(y.ID), "secret-channel-y", "secret-y-name", "secret-y-comment", "Synthetic Alice", shaY, "Remote board"} {
			if strings.Contains(deniedBody, leaked) {
				t.Fatalf("403 response for channel Y leaked %q: %s", leaked, deniedBody)
			}
		}

		emptyScope := &auth.Principal{Kind: auth.InstanceLink, Subject: "mo_peer_empty"}
		if rec := do(emptyScope, string(x.ID)); rec.Code != http.StatusForbidden {
			t.Fatalf("empty-scope link GET channel X = %d body=%s, want 403", rec.Code, rec.Body.String())
		}
		if rec := do(nil, string(x.ID)); rec.Code != http.StatusForbidden {
			t.Fatalf("missing-principal link GET channel X = %d body=%s, want 403", rec.Code, rec.Body.String())
		}
		if rec := do(scopedToX, "invalid-channel-id"); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid channel ID link GET = %d body=%s, want 400", rec.Code, rec.Body.String())
		}
	})
}
