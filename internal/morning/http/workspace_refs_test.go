package http

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestIdentityAvatarAndBatchRefsEndpoints(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		chA := model.Channel{ID: base.NewChannelID(), Name: "Channel A", ChannelType: "discord", AccountID: "a"}
		chB := model.Channel{ID: base.NewChannelID(), Name: "Channel B", ChannelType: "discord", AccountID: "b"}
		if err := h.Write().Create(&chA).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&chB).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{
			ChannelID: chA.ID,
			ID:        "alice",
			Name:      "Alice",
			AvatarURL: "https://cdn.example.invalid/alice.png",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{
			ChannelID: chA.ID,
			ID:        "no_avatar",
			Name:      "No Avatar",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{
			ChannelID: chB.ID,
			ID:        "bob",
			Name:      "Bob Secret",
			AvatarURL: "https://cdn.example.invalid/bob.png",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Group{
			ChannelID: chA.ID,
			ID:        "g_eng",
			Name:      "Eng Chat",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Group{
			ChannelID: chB.ID,
			ID:        "g_secret",
			Name:      "Secret Room",
		}).Error; err != nil {
			t.Fatal(err)
		}
		for _, unsafe := range []struct {
			id  string
			url string
		}{
			{id: "avatar_js", url: "javascript:alert(1)"},
			{id: "avatar_file", url: "file:///etc/passwd"},
			{id: "avatar_data", url: "data:image/svg+xml,<svg/>"},
			{id: "avatar_bad_media", url: "media://../secret.png"},
		} {
			if err := h.Write().Create(&model.Contact{
				ChannelID: chA.ID,
				ID:        unsafe.id,
				Name:      unsafe.id,
				AvatarURL: unsafe.url,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}

		channels, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 3 * time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})

		ws := workspace.New(store, nil)
		ws.SetRedactionKey([]byte("batch1-http-refs-test-key-32byte"))
		principals := map[string]*auth.Principal{
			"admin-key": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"cha-key": auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
				ID:                 "key_cha",
				WorkspaceRead:      true,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chA.ID), ReadOnly: true}},
			}),
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "batch1-refs"}, "", auth.Verifiers{
			Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
				if p, ok := principals[token]; ok {
					return p, nil
				}
				return nil, errors.ErrUnauthenticated
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		svc := &Service{
			engine:      gin.New(),
			auth:        authentication,
			accounts:    entityRefAccountsStub{},
			keys:        entityRefKeysStub{},
			jwt:         entityRefJWTStub{},
			channels:    channels,
			entities:    entityservice.New(store),
			workspace:   ws,
			callTimeout: 5 * time.Second,
		}
		svc.initAPIRouter()

		aliceURI := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "alice")
		noAvatarURI := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "no_avatar")
		bobURI := uri.FormatIdentityURI(string(chB.ID), model.IdentityKindContact, "bob")
		msgA := uri.FormatMessageURI(string(chA.ID), "g_eng", "m1")
		sessA := uri.FormatSessionURI(string(chA.ID), "g_eng")
		sessB := uri.FormatSessionURI(string(chB.ID), "g_secret")
		msgB := uri.FormatMessageURI(string(chB.ID), "g_secret", "m_secret")

		docReq := httptest.NewRequest(http.MethodPut, "/api/v1/workspace/files", strings.NewReader(`{"path":"/notes/RefDoc.md","ifNoneMatch":"*","content":"Hi [Alice](`+aliceURI+`)"}`))
		docReq.Header.Set("Authorization", "Bearer admin-key")
		docReq.Header.Set("Content-Type", "application/json")
		docRec := httptest.NewRecorder()
		svc.engine.ServeHTTP(docRec, docReq)
		if docRec.Code != http.StatusOK {
			t.Fatalf("write doc: %d %s", docRec.Code, docRec.Body.String())
		}
		var docWrite struct {
			Data WorkspaceWriteResp `json:"data"`
		}
		if err := json.Unmarshal(docRec.Body.Bytes(), &docWrite); err != nil {
			t.Fatal(err)
		}
		docNodeID := docWrite.Data.Items[0].NodeID

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/identities/avatar?uri="+url.QueryEscape(aliceURI), nil)
		req.Header.Set("Authorization", "Bearer cha-key")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://cdn.example.invalid/alice.png" || rec.Header().Get("Cache-Control") != "private, max-age=300" {
			t.Fatalf("authorized avatar: code=%d loc=%q cc=%q body=%s", rec.Code, rec.Header().Get("Location"), rec.Header().Get("Cache-Control"), rec.Body.String())
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/identities/avatar?uri="+url.QueryEscape(bobURI), nil)
		req.Header.Set("Authorization", "Bearer cha-key")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("unauthorized avatar: code=%d, want 404", rec.Code)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/identities/avatar?uri="+url.QueryEscape(noAvatarURI), nil)
		req.Header.Set("Authorization", "Bearer cha-key")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing avatar: code=%d, want 404", rec.Code)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/identities/avatar?uri=not-a-uri", nil)
		req.Header.Set("Authorization", "Bearer cha-key")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("invalid avatar URI: code=%d, want 404", rec.Code)
		}

		for _, unsafeID := range []string{"avatar_js", "avatar_file", "avatar_data", "avatar_bad_media"} {
			unsafeURI := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, unsafeID)
			rec = httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodGet, "/api/v1/identities/avatar?uri="+url.QueryEscape(unsafeURI), nil)
			req.Header.Set("Authorization", "Bearer cha-key")
			svc.engine.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("unsafe avatar %s: code=%d loc=%q, want 404", unsafeID, rec.Code, rec.Header().Get("Location"))
			}
		}

		refsBody, _ := json.Marshal(ResolveRefsReq{
			URIs: []string{aliceURI, bobURI, msgA, sessB, msgB, "morning://files/" + docNodeID},
		})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/refs", strings.NewReader(string(refsBody)))
		req.Header.Set("Authorization", "Bearer cha-key")
		req.Header.Set("Content-Type", "application/json")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/refs: %d %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "Bob Secret") || strings.Contains(rec.Body.String(), "Secret Room") || strings.Contains(rec.Body.String(), "g_secret") || strings.Contains(rec.Body.String(), "bob.png") {
			t.Fatalf("POST /api/v1/refs leaked secret: %s", rec.Body.String())
		}
		var refsResp struct {
			Data WorkspaceRefsResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &refsResp); err != nil {
			t.Fatal(err)
		}
		if refsResp.Data.Identities[aliceURI].Name != "Alice" || refsResp.Data.Identities[aliceURI].AvatarURL != "https://cdn.example.invalid/alice.png" || refsResp.Data.Sessions[sessA].Name != "Eng Chat" || refsResp.Data.Files[docNodeID].Path != "/notes/RefDoc.md" || refsResp.Data.Files[docNodeID].Kind != "document" {
			t.Fatalf("unexpected POST /api/v1/refs data: %+v", refsResp.Data)
		}
		if _, leaked := refsResp.Data.Identities[bobURI]; leaked {
			t.Fatalf("POST /api/v1/refs leaked chB identity: %+v", refsResp.Data.Identities)
		}
		if _, leaked := refsResp.Data.Sessions[sessB]; leaked {
			t.Fatalf("POST /api/v1/refs leaked chB session: %+v", refsResp.Data.Sessions)
		}

		adminRefsBody, _ := json.Marshal(ResolveRefsReq{URIs: []string{sessB, msgB}})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/refs", strings.NewReader(string(adminRefsBody)))
		req.Header.Set("Authorization", "Bearer admin-key")
		req.Header.Set("Content-Type", "application/json")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin POST /api/v1/refs: %d %s", rec.Code, rec.Body.String())
		}
		var adminRefsResp struct {
			Data WorkspaceRefsResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &adminRefsResp); err != nil {
			t.Fatal(err)
		}
		if adminRefsResp.Data.Sessions[sessB].Name != "Secret Room" {
			t.Fatalf("admin POST /api/v1/refs should resolve chB session: %+v", adminRefsResp.Data.Sessions)
		}

		tooMany := make([]string, 201)
		for i := range tooMany {
			tooMany[i] = aliceURI
		}
		overBody, _ := json.Marshal(ResolveRefsReq{URIs: tooMany})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/refs", strings.NewReader(string(overBody)))
		req.Header.Set("Authorization", "Bearer cha-key")
		req.Header.Set("Content-Type", "application/json")
		svc.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/v1/refs (>200): code=%d, want 400", rec.Code)
		}

		listRec := httptest.NewRecorder()
		listReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/files/list?path=/notes", nil)
		listReq.Header.Set("Authorization", "Bearer cha-key")
		svc.engine.ServeHTTP(listRec, listReq)
		if listRec.Code != http.StatusOK {
			t.Fatalf("files/list: %d %s", listRec.Code, listRec.Body.String())
		}
		if strings.Contains(listRec.Body.String(), `"links"`) || strings.Contains(listRec.Body.String(), `"refs"`) {
			t.Fatalf("files/list must omit child links and refs: %s", listRec.Body.String())
		}
		readRec := httptest.NewRecorder()
		readReq := httptest.NewRequest(http.MethodGet, "/api/v1/workspace/files?path=/notes/RefDoc.md", nil)
		readReq.Header.Set("Authorization", "Bearer cha-key")
		svc.engine.ServeHTTP(readRec, readReq)
		if readRec.Code != http.StatusOK {
			t.Fatalf("files read: %d %s", readRec.Code, readRec.Body.String())
		}
		var docRead struct {
			Data WorkspaceNodeResp `json:"data"`
		}
		if err := json.Unmarshal(readRec.Body.Bytes(), &docRead); err != nil {
			t.Fatal(err)
		}
		if docRead.Data.Refs == nil || docRead.Data.Refs.Identities[aliceURI].Name != "Alice" || docRead.Data.Refs.Identities[aliceURI].AvatarURL != "https://cdn.example.invalid/alice.png" {
			t.Fatalf("doc read missing refs or avatarURL: %+v", docRead.Data.Refs)
		}
	})
}
