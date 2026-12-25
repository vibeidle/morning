package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestWaveCContentSixSourcesRelationsM11AndInstanceLink(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, business *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ch1, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "wc-ch1", DisplayName: "Discord 1"})
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "wc-ch2", DisplayName: "Feishu 2"})
		if err != nil {
			t.Fatal(err)
		}
		chHidden, err := store.SaveInfo(ctx, model.Channel{ChannelType: "slack", AccountID: "wc-hidden", DisplayName: "Secret Slack"})
		if err != nil {
			t.Fatal(err)
		}

		for _, c := range []model.Contact{
			{ChannelID: ch1.ID, ID: "alice", Name: "Alice", IsContact: true},
			{ChannelID: ch2.ID, ID: "alice-fs", Name: "Alice Feishu", IsContact: true},
			{ChannelID: ch1.ID, ID: "charlie", Name: "Charlie", IsContact: true},
			{ChannelID: chHidden.ID, ID: "bob-hidden", Name: "Secret Bob", IsContact: true},
		} {
			if err := store.SaveContact(ctx, c); err != nil {
				t.Fatal(err)
			}
		}

		aliceURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "alice")
		aliceFsURI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "alice-fs")
		charlieURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "charlie")
		hiddenBobURI := uri.FormatIdentityURI(string(chHidden.ID), model.IdentityKindContact, "bob-hidden")

		seedBackup := func(chID base.ChannelID, contactID, sessID string, msgs []model.Message) {
			t.Helper()
			dir := filepath.Join(home, "backup", string(chID), "db")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := database.DefaultConfig(database.SQLite)
			cfg.SQLite.Path = filepath.Join(dir, "backup.db")
			h, err := database.Open(ctx, cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			if err := db.InitBackup(ctx, h); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Second)
			if err := db.SaveBackupSession(ctx, h, model.Session{
				ID:              sessID,
				ChannelID:       chID,
				ContactID:       contactID,
				Name:            contactID,
				LastMessageTime: now,
			}, now); err != nil {
				t.Fatal(err)
			}
			for _, m := range msgs {
				if err := db.SaveBackupEvent(ctx, h, m, false); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.Close(); err != nil {
				t.Fatal(err)
			}
		}

		now := time.Now().UTC().Truncate(time.Second)
		sharedFileID := string(base.NewFileID())
		mediaCh1, _ := sqltype.ParseJSON([]byte(fmt.Sprintf(`[{"type":"file","url":"media://%s.pdf/spec-v1.pdf?w=10","name":"SpecV1.pdf","mimeType":"application/pdf","size":1024}]`, sharedFileID)))
		mediaCh2, _ := sqltype.ParseJSON([]byte(fmt.Sprintf(`[{"type":"file","url":"media://%s.pdf/spec-v2.pdf?w=20","name":"SpecV2.pdf","mimeType":"application/pdf","size":1024}]`, sharedFileID)))
		mediaSpacesEmpty, _ := sqltype.ParseJSON([]byte(`[ ]`))
		mediaNull, _ := sqltype.ParseJSON([]byte(`null`))
		mediaEmpty, _ := sqltype.ParseJSON([]byte(`[]`))
		mediaPublic, _ := sqltype.ParseJSON([]byte(`[{"type":"image","url":"https://cdn.example.com/chart.png","name":"Chart.png","mimeType":"image/png","size":2048}]`))

		seedBackup(ch1.ID, "alice", "sess_alice_1", []model.Message{
			{ID: "m_null", ChannelID: ch1.ID, SessionID: "sess_alice_1", SenderID: "alice", Time: now.Add(-6 * time.Minute), Type: "text", Content: "no media", Media: mediaNull, Mentions: mediaEmpty},
			{ID: "m_spaces", ChannelID: ch1.ID, SessionID: "sess_alice_1", SenderID: "alice", Time: now.Add(-5 * time.Minute), Type: "text", Content: "space empty media", Media: mediaSpacesEmpty, Mentions: mediaEmpty},
			{ID: "m_file1", ChannelID: ch1.ID, SessionID: "sess_alice_1", SenderID: "alice", Time: now.Add(-4 * time.Minute), Type: "file", Content: "older shared", Media: mediaCh1, Mentions: mediaEmpty},
			{ID: "m_pub", ChannelID: ch1.ID, SessionID: "sess_alice_1", SenderID: "alice", Time: now.Add(-3 * time.Minute), Type: "image", Content: "chart", Media: mediaPublic, Mentions: mediaEmpty},
		})
		seedBackup(ch2.ID, "alice-fs", "sess_alice_2", []model.Message{
			{ID: "m_file2", ChannelID: ch2.ID, SessionID: "sess_alice_2", SenderID: "alice-fs", Time: now.Add(-2 * time.Minute), Type: "file", Content: "newer shared", Media: mediaCh2, Mentions: mediaEmpty},
		})

		chSvc, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chSvc.Close() })
		if err := chSvc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}

		wfHandle := business
		if business.Backend() == database.SQLite {
			wfCfg := database.DefaultConfig(database.SQLite)
			wfCfg.SQLite.Path = filepath.Join(t.TempDir(), "workflow.db")
			wfHandle, err = database.Open(ctx, wfCfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = wfHandle.Close() })
		}
		runStore := workflowdb.New(wfHandle)
		if err := runStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, runStore, 2, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		execSvc := execution.New(store, runStore, engine, nil)

		ws := workspace.New(store, nil)
		ws.SetRedactionKey([]byte("wave-c-http-redaction"))
		entSvc := entityservice.New(store)
		if err := entSvc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		entSvc.SetChannelReader(chSvc)
		entSvc.SetWorkspaceContentReader(ws)
		entSvc.SetRunLivenessReader(execSvc)
		ws.SetSessionExpander(entSvc.ExpandAuthorizedSessionURIs)

		if _, err := entSvc.LinkPerson(ctx, []string{aliceURI, aliceFsURI}, "Alice Unified"); err != nil {
			t.Fatal(err)
		}

		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true})
		if _, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{
			Path:        "/notes/alice-plan.md",
			Content:     "Roadmap for [Alice](" + aliceURI + ").\n",
			IfNoneMatch: "*",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.CreateTable(adminCtx, jsontext.Value(`{
			"path": "/tables/Deals.data",
			"fields": [
				{"name": "Deal", "kind": "text", "primary": true},
				{"name": "Contact", "kind": "identity"}
			]
		}`), ""); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Insert(adminCtx, jsontext.Value(`"/tables/Deals.data"`), jsontext.Value(fmt.Sprintf(`{"rows":[{"Deal":"Enterprise Deal","Contact":%q}]}`, aliceFsURI)), ""); err != nil {
			t.Fatal(err)
		}

		if err := store.CreateChatSession(ctx, model.ChatSession{
			ID:              "chat_alice",
			Name:            "Alice Briefing",
			LastMessageTime: now.Add(-1 * time.Minute),
			Content:         "Latest briefing",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.AppendChatMessage(ctx, model.ChatMessage{
			SessionID: "chat_alice",
			ID:        "cm_1",
			SenderID:  "user",
			Time:      now.Add(-1 * time.Minute),
			Content:   "Review @[Alice](" + aliceURI + ")",
			Status:    model.MessageStatusSucceeded,
		}); err != nil {
			t.Fatal(err)
		}

		liveRunID := base.NewRunID()
		deadRunID := base.NewRunID()
		runCfg, _ := sqltype.EncodeJSON(model.RunConfig{
			Name:     "Alice Weekly Digest",
			Sessions: []model.SessionRef{{ChannelID: ch1.ID, SessionID: "sess_alice_1"}},
		})
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{ID: liveRunID, Lane: "lane-live", OriginKind: model.RunOriginAPI, Config: runCfg}, nil); err != nil {
			t.Fatal(err)
		}
		if err := runStore.CreateRun(ctx, workflowmodel.Run{ID: liveRunID, OriginKind: model.RunOriginAPI, Title: "Alice Weekly Digest", Status: "running", Config: runCfg, StartedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := runStore.FinishRun(ctx, liveRunID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SettleAssignment(ctx, liveRunID, "succeeded", "", now, "", true); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{ID: deadRunID, Lane: "lane-dead", OriginKind: model.RunOriginAPI, Config: runCfg}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.SettleAssignment(ctx, deadRunID, "succeeded", "", now, "", true); err != nil {
			t.Fatal(err)
		}

		sendersExplicit, _ := sqltype.EncodeJSON(model.SenderSelection{Allow: []string{aliceURI}})
		emptyRules, _ := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: ch1.ID, Labels: []string{"VIP"}}})
		explicitRules, _ := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: ch2.ID, SessionIDs: []string{"sess_alice_2"}}})
		emptySenders, _ := sqltype.EncodeJSON(model.SenderSelection{})
		emptyList, _ := sqltype.ParseJSON([]byte(`[]`))
		if err := store.CreateAutomation(ctx, &model.Automation{
			ID:             base.NewTaskID(),
			Subject:        auth.LocalAdmin,
			Name:           "Explicit Sender Rule",
			Trigger:        "message",
			Enabled:        true,
			Senders:        sendersExplicit,
			SessionRules:   emptyList,
			MessageFilters: emptyList,
			CreatedAt:      now,
			UpdatedAt:      now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAutomation(ctx, &model.Automation{
			ID:             base.NewTaskID(),
			Subject:        auth.LocalAdmin,
			Name:           "Explicit Session Rule",
			Trigger:        "message",
			Enabled:        true,
			Senders:        emptySenders,
			SessionRules:   explicitRules,
			MessageFilters: emptyList,
			CreatedAt:      now,
			UpdatedAt:      now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAutomation(ctx, &model.Automation{
			ID:             base.NewTaskID(),
			Subject:        auth.LocalAdmin,
			Name:           "Wildcard Label Rule Must Not Match",
			Trigger:        "message",
			Enabled:        true,
			Senders:        emptySenders,
			SessionRules:   emptyRules,
			MessageFilters: emptyList,
			CreatedAt:      now,
			UpdatedAt:      now,
		}); err != nil {
			t.Fatal(err)
		}

		s := &Service{entities: entSvc, channels: chSvc, workspace: ws}
		principals := map[string]*auth.Principal{
			"admin": {Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true},
			"nonadmin": {
				Kind:               auth.APIKey,
				APIKeyID:           "key_nonadmin",
				Subject:            "key-nonadmin",
				WorkspaceRead:      true,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			},
			"instlink": {
				Kind:               auth.InstanceLink,
				Subject:            "link-remote",
				WorkspaceRead:      true,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			},
		}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			if p := principals[c.GetHeader("X-Test-Principal")]; p != nil {
				c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), p))
			}
			c.Next()
		})
		api := router.Group("/api/v1")
		api.GET("/directory", s.requireEntities, s.handleDirectory)
		api.GET("/identities/detail", s.requireEntities, s.handleIdentityDetail)
		api.GET("/identities/content", s.requireEntities, s.handleIdentityContent)
		api.GET("/identities/relations", s.requireEntities, s.handleIdentityRelations)
		adminAPI := api.Group("", s.requireAdmin)
		s.initIdentityRouter(adminAPI)
		s.initPersonRouter(adminAPI)

		call := func(who, method, path, body string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("X-Test-Principal", who)
			if body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s %s: status %d (%s), want %d", who, method, path, w.Code, w.Body.String(), want)
			}
			return w.Body.Bytes()
		}

		for _, ep := range []string{
			"/api/v1/identities/content?uri=" + url.QueryEscape(aliceURI),
			"/api/v1/identities/relations?uri=" + url.QueryEscape(aliceURI),
		} {
			call("instlink", http.MethodGet, ep, "", http.StatusForbidden)
		}
		call("instlink", http.MethodPost, "/api/v1/identities/relations", `{}`, http.StatusForbidden)

		var contentWrap struct {
			Data IdentityContentResp `json:"data"`
		}
		rawAll := call("admin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&scope=all", "", http.StatusOK)
		if err := json.Unmarshal(rawAll, &contentWrap); err != nil {
			t.Fatal(err)
		}
		cAll := contentWrap.Data
		if cAll.Counts.Document != 1 || cAll.Counts.TableRow != 1 || cAll.Counts.Chat != 1 || cAll.Counts.Run != 1 || cAll.Counts.Automation != 2 || cAll.Counts.File != 2 || cAll.Counts.All != 8 {
			t.Fatalf("admin content counts = %+v, want doc=1 row=1 chat=1 run=1 auto=2 file=2 all=8", cAll.Counts)
		}
		var sharedFileItem *IdentityContentItemResp
		for i := range cAll.Items {
			if cAll.Items[i].Kind == "file" && cAll.Items[i].ResourceKey == "media://"+sharedFileID {
				sharedFileItem = &cAll.Items[i]
			}
		}
		if sharedFileItem == nil {
			t.Fatalf("deduplicated cross-channel shared file missing: %+v", cAll.Items)
		}
		wantVia := []string{aliceURI, aliceFsURI}
		slices.Sort(wantVia)
		if !slices.Equal(sharedFileItem.ViaAccountURIs, wantVia) || sharedFileItem.FileName != "SpecV2.pdf" {
			t.Fatalf("shared file dedup/latest = %+v, want via=%v fileName=SpecV2.pdf", sharedFileItem, wantVia)
		}

		var fileV1Wrap, fileV2Wrap struct {
			Data IdentityContentResp `json:"data"`
		}
		if err := json.Unmarshal(call("admin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&scope=all&kind=file&keyword=SpecV1", "", http.StatusOK), &fileV1Wrap); err != nil {
			t.Fatal(err)
		}
		if len(fileV1Wrap.Data.Items) != 1 || fileV1Wrap.Data.Items[0].FileName != "SpecV1.pdf" ||
			fileV1Wrap.Data.Items[0].SourceMessageURI != uri.FormatMessageURI(string(ch1.ID), "sess_alice_1", "m_file1") ||
			!slices.Equal(fileV1Wrap.Data.Items[0].ViaAccountURIs, []string{aliceURI}) {
			t.Fatalf("M3 keyword=SpecV1 file items = %+v, want 1 item from ch1 m_file1 via [%s]", fileV1Wrap.Data.Items, aliceURI)
		}
		if err := json.Unmarshal(call("admin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&scope=all&kind=file&keyword=SpecV2", "", http.StatusOK), &fileV2Wrap); err != nil {
			t.Fatal(err)
		}
		if len(fileV2Wrap.Data.Items) != 1 || fileV2Wrap.Data.Items[0].FileName != "SpecV2.pdf" ||
			fileV2Wrap.Data.Items[0].SourceMessageURI != uri.FormatMessageURI(string(ch2.ID), "sess_alice_2", "m_file2") ||
			!slices.Equal(fileV2Wrap.Data.Items[0].ViaAccountURIs, []string{aliceFsURI}) {
			t.Fatalf("M3 keyword=SpecV2 file items = %+v, want 1 item from ch2 m_file2 via [%s]", fileV2Wrap.Data.Items, aliceFsURI)
		}

		if err := store.AppendChatMessage(ctx, model.ChatMessage{
			SessionID: "chat_alice",
			ID:        "cm_unrelated",
			SenderID:  "user",
			Time:      now,
			Content:   "unrelated newer text",
			Status:    model.MessageStatusSucceeded,
		}); err != nil {
			t.Fatal(err)
		}
		var chatAfterUnrelated struct {
			Data IdentityContentResp `json:"data"`
		}
		if err := json.Unmarshal(call("admin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&scope=all&kind=chat", "", http.StatusOK), &chatAfterUnrelated); err != nil {
			t.Fatal(err)
		}
		if len(chatAfterUnrelated.Data.Items) != 1 || !chatAfterUnrelated.Data.Items[0].UpdatedAt.UTC().Equal(now.Add(-1*time.Minute)) {
			t.Fatalf("M4 unrelated chat message must not advance updatedAt: got %+v want %v", chatAfterUnrelated.Data.Items, now.Add(-1*time.Minute))
		}
		mentionAt2 := now.Add(10 * time.Second)
		if err := store.AppendChatMessage(ctx, model.ChatMessage{
			SessionID: "chat_alice",
			ID:        "cm_second_mention",
			SenderID:  "user",
			Time:      mentionAt2,
			Content:   "follow up @[Alice FS](" + aliceFsURI + ")",
			Status:    model.MessageStatusSucceeded,
		}); err != nil {
			t.Fatal(err)
		}
		var chatAfterSecondMention struct {
			Data IdentityContentResp `json:"data"`
		}
		if err := json.Unmarshal(call("admin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&scope=all&kind=chat", "", http.StatusOK), &chatAfterSecondMention); err != nil {
			t.Fatal(err)
		}
		if len(chatAfterSecondMention.Data.Items) != 1 ||
			!chatAfterSecondMention.Data.Items[0].UpdatedAt.UTC().Equal(mentionAt2) ||
			!slices.Equal(chatAfterSecondMention.Data.Items[0].ViaAccountURIs, wantVia) {
			t.Fatalf("M4 second visible mention must advance updatedAt to %v and merge via=%v: got %+v", mentionAt2, wantVia, chatAfterSecondMention.Data.Items)
		}

		var scopedWrap struct {
			Data IdentityContentResp `json:"data"`
		}
		rawScoped := call("admin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&scope=account", "", http.StatusOK)
		if err := json.Unmarshal(rawScoped, &scopedWrap); err != nil {
			t.Fatal(err)
		}
		if scopedWrap.Data.UnscopedCount != 8 || scopedWrap.Data.Counts.TableRow != 0 || scopedWrap.Data.Counts.Automation != 1 || scopedWrap.Data.Counts.All != 6 {
			t.Fatalf("scope=account content = %+v (want unscopedCount=8, all=6, table_row=0, auto=1)", scopedWrap.Data)
		}

		var page1Wrap, page2Wrap struct {
			Data IdentityContentResp `json:"data"`
		}
		if err := json.Unmarshal(call("admin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&limit=3", "", http.StatusOK), &page1Wrap); err != nil {
			t.Fatal(err)
		}
		if len(page1Wrap.Data.Items) != 3 || !page1Wrap.Data.HasMoreAfter || page1Wrap.Data.AfterCursor == "" {
			t.Fatalf("page1 = %+v", page1Wrap.Data)
		}
		if err := json.Unmarshal(call("admin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&limit=3&after="+url.QueryEscape(page1Wrap.Data.AfterCursor), "", http.StatusOK), &page2Wrap); err != nil {
			t.Fatal(err)
		}
		if len(page2Wrap.Data.Items) != 3 {
			t.Fatalf("page2 len = %d, want 3", len(page2Wrap.Data.Items))
		}
		call("nonadmin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI)+"&limit=3&after="+url.QueryEscape(page1Wrap.Data.AfterCursor), "", http.StatusBadRequest)

		relACBody := fmt.Sprintf(`{"sourceURI":%q,"targetURI":%q,"category":"custom","forwardLabel":"导师","reverseLabel":"学员","note":"Admin Secret Rel Note"}`, aliceURI, charlieURI)
		var createdAC struct {
			Data EntityRelationResp `json:"data"`
		}
		if err := json.Unmarshal(call("admin", http.MethodPost, "/api/v1/identities/relations", relACBody, http.StatusOK), &createdAC); err != nil {
			t.Fatal(err)
		}
		call("admin", http.MethodPost, "/api/v1/identities/relations", relACBody, http.StatusConflict)
		samePersonBody := fmt.Sprintf(`{"sourceURI":%q,"targetURI":%q,"category":"colleague"}`, aliceURI, aliceFsURI)
		call("admin", http.MethodPost, "/api/v1/identities/relations", samePersonBody, http.StatusBadRequest)

		captureNonAdmin := func() map[string][]byte {
			t.Helper()
			return map[string][]byte{
				"detail":    call("nonadmin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(aliceURI), "", http.StatusOK),
				"relations": call("nonadmin", http.MethodGet, "/api/v1/identities/relations?uri="+url.QueryEscape(aliceURI), "", http.StatusOK),
				"content":   call("nonadmin", http.MethodGet, "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI), "", http.StatusOK),
				"directory": call("nonadmin", http.MethodGet, "/api/v1/directory?keyword=alice", "", http.StatusOK),
			}
		}
		baseline := captureNonAdmin()
		if strings.Contains(string(baseline["relations"]), "Admin Secret Rel Note") {
			t.Fatalf("non-admin relations leaked admin note: %s", baseline["relations"])
		}
		var detailWrap struct {
			Data IdentityDetailResp `json:"data"`
		}
		if err := json.Unmarshal(baseline["detail"], &detailWrap); err != nil {
			t.Fatal(err)
		}
		if detailWrap.Data.Stats == nil || detailWrap.Data.Stats.RelationCount != 1 {
			t.Fatalf("non-admin detail Stats.RelationCount = %+v, want 1", detailWrap.Data.Stats)
		}

		if _, err := entSvc.UpdateNote(ctx, aliceURI, "Top Secret Admin Note 1"); err != nil {
			t.Fatal(err)
		}
		if _, err := entSvc.LinkPerson(ctx, []string{charlieURI, hiddenBobURI}, "Hidden Merged Charlie"); err != nil {
			t.Fatal(err)
		}
		relABBody := fmt.Sprintf(`{"sourceURI":%q,"targetURI":%q,"category":"custom","forwardLabel":"导师","reverseLabel":"学员","note":"Hidden Edge"}`, aliceURI, hiddenBobURI)
		var createdAB struct {
			Data EntityRelationResp `json:"data"`
		}
		if err := json.Unmarshal(call("admin", http.MethodPost, "/api/v1/identities/relations", relABBody, http.StatusOK), &createdAB); err != nil {
			t.Fatal(err)
		}

		afterHidden := captureNonAdmin()
		for k, wantBytes := range baseline {
			if !bytes.Equal(afterHidden[k], wantBytes) {
				t.Fatalf("M11 byte-level equivalence violated on %s after hidden note/merge/relation:\nbefore: %s\nafter:  %s", k, wantBytes, afterHidden[k])
			}
		}

		if err := entSvc.UnlinkPerson(ctx, hiddenBobURI); err != nil {
			t.Fatal(err)
		}
		if _, err := entSvc.UpdateNote(ctx, aliceURI, ""); err != nil {
			t.Fatal(err)
		}
		afterUnlink := captureNonAdmin()
		for k, wantBytes := range baseline {
			if !bytes.Equal(afterUnlink[k], wantBytes) {
				t.Fatalf("M11 byte-level equivalence violated on %s after unlink/clear note:\nbefore: %s\nafter:  %s", k, wantBytes, afterUnlink[k])
			}
		}

		if err := entSvc.UnlinkPerson(ctx, aliceFsURI); err != nil {
			t.Fatal(err)
		}
		if _, err := entSvc.LinkPerson(ctx, []string{aliceURI, charlieURI}, "Merged AC"); err != nil {
			t.Fatal(err)
		}
		for _, sc := range []string{"all", "account"} {
			var relWrap struct {
				Data IdentityRelationsResp `json:"data"`
			}
			raw := call("admin", http.MethodGet, "/api/v1/identities/relations?uri="+url.QueryEscape(aliceURI)+"&scope="+sc, "", http.StatusOK)
			if err := json.Unmarshal(raw, &relWrap); err != nil {
				t.Fatal(err)
			}
			for _, item := range relWrap.Data.Items {
				if item.Peer.IdentityURI == charlieURI {
					t.Fatalf("merged self-loop A<->C must be hidden in scope=%s: %+v", sc, relWrap.Data.Items)
				}
			}
		}
		if err := entSvc.UnlinkPerson(ctx, charlieURI); err != nil {
			t.Fatal(err)
		}
		var restoredWrap struct {
			Data IdentityRelationsResp `json:"data"`
		}
		if err := json.Unmarshal(call("admin", http.MethodGet, "/api/v1/identities/relations?uri="+url.QueryEscape(aliceURI), "", http.StatusOK), &restoredWrap); err != nil {
			t.Fatal(err)
		}
		foundAC := false
		for _, item := range restoredWrap.Data.Items {
			if item.Peer.IdentityURI == charlieURI && item.Label == "导师" && item.ReverseLabel == "学员" {
				foundAC = true
			}
		}
		if !foundAC {
			t.Fatalf("unlinking self-loop must restore relation A->C: %+v", restoredWrap.Data.Items)
		}

		call("admin", http.MethodDelete, "/api/v1/identities/relations/"+createdAC.Data.ID, "", http.StatusOK)
		call("admin", http.MethodDelete, "/api/v1/identities/relations/"+createdAC.Data.ID, "", http.StatusNotFound)
	})
}

type m5OnlineSessionSource struct {
	account      string
	sessionID    string
	contactID    string
	sessionCalls atomic.Int64
}

func (s *m5OnlineSessionSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{
		ChannelType: "discord",
		AccountID:   s.account,
		DisplayName: "M5 Live",
		SelfID:      "self_m5",
	}, nil
}

func (s *m5OnlineSessionSource) ToolNames() []string {
	return []string{channelclient.ToolSessionList}
}

func (s *m5OnlineSessionSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, _ := channeltest.Call(r)
	switch name {
	case channelclient.ToolSessionList:
		s.sessionCalls.Add(1)
		data, _ := json.Marshal(channelclient.SessionPage{
			Items: []channelclient.SessionResp{
				{ID: s.sessionID, ContactID: s.contactID, Name: "Alice Live DM", LastMessageTime: time.Now().UTC()},
			},
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"code":"ok","data":%s}`, data)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"common.not_found","message":"not found"}`))
	}
}

func TestWaveCM5LegacyReferencesBackupOnlyVsContentOnlineFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}

		chSvc, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chSvc.Close() })
		chSvc.SetSessionTargets(model.NewSessionTargets())
		if err := chSvc.StartBackups(ctx, t.TempDir(), nil); err != nil {
			t.Fatal(err)
		}

		src := &m5OnlineSessionSource{
			account:   "m5-live-unbacked",
			sessionID: "ses_alice_live",
			contactID: "alice",
		}
		channeltest.Connect(t, chSvc, src, nil)
		channels, err := chSvc.ListChannels(ctx, model.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var chID base.ChannelID
		for _, ch := range channels {
			if ch.AccountID == src.account {
				chID = ch.ID
				break
			}
		}
		if chID == "" || !chSvc.IsOnline(chID) {
			t.Fatalf("expected connected online channel for %s, got id=%q", src.account, chID)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chID, ID: "alice", Name: "Alice", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "alice")
		sessURI := uri.FormatSessionURI(string(chID), src.sessionID)

		ws := workspace.New(store, nil)
		ws.SetRedactionKey([]byte("m5-http-redaction"))
		entSvc := entityservice.New(store)
		if err := entSvc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		entSvc.SetChannelReader(chSvc)
		entSvc.SetWorkspaceContentReader(ws)
		ws.SetSessionExpander(entSvc.ExpandAuthorizedSessionURIs)

		admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}
		reader := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_m5_reader",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
		})
		adminCtx := auth.WithPrincipal(ctx, admin)
		if _, err := ws.WriteFile(adminCtx, model.WorkspaceFileWrite{
			Path:        "/notes/session-only.md",
			Content:     "Session-only note for [Live DM](" + sessURI + ").\n",
			IfNoneMatch: "*",
		}); err != nil {
			t.Fatal(err)
		}

		srv := &Service{entities: entSvc, workspace: ws, channels: chSvc}
		gin.SetMode(gin.TestMode)
		router := gin.New()
		router.Use(func(c *gin.Context) {
			switch c.GetHeader("X-Test-Principal") {
			case "admin":
				c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), admin))
			case "reader":
				c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), reader))
			}
			c.Next()
		})
		router.GET("/api/v1/identities/references", srv.handleIdentityReferences)
		router.GET("/api/v1/identities/content", srv.handleIdentityContent)

		call := func(who, target string) []byte {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set("X-Test-Principal", who)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s as %s = %d, body=%s", target, who, rec.Code, rec.Body.String())
			}
			return rec.Body.Bytes()
		}

		rawRefs := call("reader", "/api/v1/identities/references?uri="+url.QueryEscape(aliceURI))
		var refsWrap struct {
			Data IdentityReferencesResp `json:"data"`
		}
		if err := json.Unmarshal(rawRefs, &refsWrap); err != nil {
			t.Fatal(err)
		}
		if len(refsWrap.Data.Items) != 0 {
			t.Fatalf("legacy /identities/references must not expand unbacked online sessions, got %+v", refsWrap.Data.Items)
		}
		if got := src.sessionCalls.Load(); got != 0 {
			t.Fatalf("legacy /identities/references must issue 0 online session calls, got %d", got)
		}

		rawContent := call("reader", "/api/v1/identities/content?uri="+url.QueryEscape(aliceURI))
		var contentWrap struct {
			Data IdentityContentResp `json:"data"`
		}
		if err := json.Unmarshal(rawContent, &contentWrap); err != nil {
			t.Fatal(err)
		}
		if got := src.sessionCalls.Load(); got == 0 {
			t.Fatalf("/identities/content must fall back to online session resolution for unbacked online channel")
		}
		if contentWrap.Data.Counts.Document != 1 || len(contentWrap.Data.Items) != 1 || contentWrap.Data.Items[0].Path != "/notes/session-only.md" {
			t.Fatalf("/identities/content expected session-only doc recalled, got %+v", contentWrap.Data)
		}
		if !slices.Contains(contentWrap.Data.Coverage.UnbackedChannels, string(chID)) {
			t.Fatalf("/identities/content must disclose unbacked channel %s in coverage, got %+v", chID, contentWrap.Data.Coverage)
		}
		if len(contentWrap.Data.Coverage.UnknownSessionBindings) != 0 {
			t.Fatalf("/identities/content expected empty unknownSessionBindings after complete online resolution, got %+v", contentWrap.Data.Coverage)
		}
	})
}
