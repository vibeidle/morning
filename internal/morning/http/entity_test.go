package http

import (
	json "encoding/json/v2"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
)

func TestIdentityDetailAndNotePersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channel, err := store.EnsureChannel(ctx, "test", "identity-http")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID:  channel.ID,
			ID:         "org/alice",
			Name:       "Alice_100%",
			AvatarURL:  "https://example.invalid/alice.png",
			Company:    "Acme",
			Department: "Platform",
			Job:        "PM",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{
			ChannelID:    channel.ID,
			ID:           "grp1",
			Name:         "Core Team",
			AvatarURL:    "https://example.invalid/core.png",
			Announcement: "Release freeze Friday\nSecond line",
		}, nil); err != nil {
			t.Fatal(err)
		}
		s := &Service{entities: entityservice.New(store)}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}))
			c.Next()
		})
		api := router.Group("/api/v1")
		api.GET("/identities/detail", s.requireEntities, s.handleIdentityDetail)
		s.initIdentityRouter(api)

		rawCall := func(method, path, body string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			if body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body.String(), want)
			}
			return w.Body.Bytes()
		}

		aliceURI := uri.FormatIdentityURI(string(channel.ID), model.IdentityKindContact, "org/alice")
		groupURI := uri.FormatIdentityURI(string(channel.ID), model.IdentityKindGroup, "grp1")

		aliceRaw := rawCall("GET", "/api/v1/identities/detail?uri="+url.QueryEscape(aliceURI), "", 200)
		var alice struct {
			Data IdentityDetailResp `json:"data"`
		}
		if err := json.Unmarshal(aliceRaw, &alice); err != nil {
			t.Fatal(err)
		}
		if alice.Data.IdentityURI != aliceURI || alice.Data.ChannelID != string(channel.ID) || alice.Data.SourceID != "org/alice" || alice.Data.Kind != "contact" || alice.Data.Name != "Alice_100%" || alice.Data.AvatarURL != "https://example.invalid/alice.png" || alice.Data.Summary != "Acme · Platform · PM" {
			t.Fatalf("alice detail = %+v", alice.Data)
		}

		groupRaw := rawCall("GET", "/api/v1/identities/detail?uri="+url.QueryEscape(groupURI), "", 200)
		if !strings.Contains(string(groupRaw), `"kind":"group"`) || !strings.Contains(string(groupRaw), `"summary":"Release freeze Friday"`) {
			t.Fatalf("group detail = %s", string(groupRaw))
		}

		noteBody, _ := json.Marshal(map[string]any{"uri": aliceURI, "note": "Updated summary"})
		updatedRaw := rawCall("PUT", "/api/v1/identities/note", string(noteBody), 200)
		if !strings.Contains(string(updatedRaw), `"note":"Updated summary"`) || !strings.Contains(string(updatedRaw), `"noteSource":"human"`) {
			t.Fatalf("PUT note response = %s", string(updatedRaw))
		}

		nullNoteBody, _ := json.Marshal(map[string]any{"uri": aliceURI, "note": nil})
		rawCall("PUT", "/api/v1/identities/note", string(nullNoteBody), 400)

		clearBody, _ := json.Marshal(map[string]any{"uri": aliceURI, "note": ""})
		clearedRaw := rawCall("PUT", "/api/v1/identities/note", string(clearBody), 200)
		if strings.Contains(string(clearedRaw), `"note":`) {
			t.Fatalf("cleared note should be omitted, got %s", string(clearedRaw))
		}

		rawCall("GET", "/api/v1/identities/detail?uri=not-a-uri", "", 400)
		rawCall("GET", "/api/v1/identities/detail", "", 400)
	})
}

func TestIdentityAnnotateAndLabelsHTTP(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		channel, err := store.EnsureChannel(ctx, "discord", "label-http")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: channel.ID, ID: "sales1@group", Name: "Sales Group 1"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: channel.ID, ID: "sales2@group", Name: "Sales Group 2"}, nil); err != nil {
			t.Fatal(err)
		}
		g1URI := uri.FormatIdentityURI(string(channel.ID), model.IdentityKindGroup, "sales1@group")
		g2URI := uri.FormatIdentityURI(string(channel.ID), model.IdentityKindGroup, "sales2@group")

		entSvc := entityservice.New(store)
		notified := 0
		entSvc.OnLabelsChanged(func() { notified++ })

		s := &Service{entities: entSvc}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}))
			c.Next()
		})
		api := router.Group("/api/v1")
		s.initIdentityRouter(api)
		api.GET("/directory", s.requireEntities, s.handleDirectory)

		call := func(method, path, body string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			if body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body.String(), want)
			}
			return w.Body.Bytes()
		}

		noteReq, _ := json.Marshal(map[string]any{"uri": g1URI, "note": "Keep this note"})
		call("POST", "/api/v1/identities/annotate", string(noteReq), 200)
		if notified != 0 {
			t.Fatalf("note-only annotate should not trigger label observer, got %d", notified)
		}

		batchReq, _ := json.Marshal(map[string]any{"uris": []string{g1URI, g2URI}, "addLabels": []string{" 售前 ", "重点"}})
		batchRaw := call("POST", "/api/v1/identities/annotate", string(batchReq), 200)
		var batchResp struct {
			Data AnnotateIdentitiesResp `json:"data"`
		}
		if err := json.Unmarshal(batchRaw, &batchResp); err != nil {
			t.Fatal(err)
		}
		if len(batchResp.Data.Items) != 2 || batchResp.Data.Items[0].Note != "Keep this note" || len(batchResp.Data.Items[0].Labels) != 2 {
			t.Fatalf("unexpected batch annotate response: %+v", batchResp.Data)
		}
		if notified != 1 {
			t.Fatalf("expected label observer to fire once, got %d", notified)
		}

		rmReq, _ := json.Marshal(map[string]any{"uri": g2URI, "removeLabels": []string{"重点"}})
		call("POST", "/api/v1/identities/annotate", string(rmReq), 200)

		labelsRaw := call("GET", "/api/v1/identities/labels", "", 200)
		var labelsResp struct {
			Data IdentityLabelsResp `json:"data"`
		}
		if err := json.Unmarshal(labelsRaw, &labelsResp); err != nil {
			t.Fatal(err)
		}
		if len(labelsResp.Data.Items) != 2 || labelsResp.Data.Items[0].Label != "售前" || labelsResp.Data.Items[0].Count != 2 || labelsResp.Data.Items[1].Label != "重点" || labelsResp.Data.Items[1].Count != 1 {
			t.Fatalf("unexpected labels response: %+v", labelsResp.Data)
		}

		dirRaw := call("GET", "/api/v1/directory?labels="+url.QueryEscape("售前")+"&labels="+url.QueryEscape("重点"), "", 200)
		var dirResp struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(dirRaw, &dirResp); err != nil {
			t.Fatal(err)
		}
		if len(dirResp.Data.Items) != 1 || dirResp.Data.Items[0].IdentityURI != g1URI || len(dirResp.Data.Items[0].Labels) != 2 {
			t.Fatalf("unexpected filtered directory response: %+v", dirResp.Data)
		}

		bothReq, _ := json.Marshal(map[string]any{"uri": g1URI, "uris": []string{g2URI}, "addLabels": []string{"a"}})
		call("POST", "/api/v1/identities/annotate", string(bothReq), 400)
		noopReq, _ := json.Marshal(map[string]any{"uri": g1URI})
		call("POST", "/api/v1/identities/annotate", string(noopReq), 400)
	})
}
