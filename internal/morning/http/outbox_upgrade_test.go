package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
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
	outboxservice "github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/pkg/database"
)

type onlineTestChannelCaller struct {
	online map[base.ChannelID]bool
}

func (c onlineTestChannelCaller) IsOnline(id base.ChannelID) bool { return c.online[id] }
func (c onlineTestChannelCaller) CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error) {
	return jsontext.Value(`{"messages":[{"id":"m1"}]}`), nil
}

func TestOutboxHTTPUpgradeEditApproveHydrationResolve(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "dc-http-upgrade")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", ch.ID).Update("name", "Work Discord").Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.Group{
			ChannelID: ch.ID,
			ID:        "room/vip@group",
			Name:      "VIP Customers",
		}).Error; err != nil {
			t.Fatal(err)
		}
		bot := &model.Bot{
			ID:      base.NewBotID(),
			Slug:    "concierge",
			Name:    "Concierge Bot",
			Enabled: true,
		}
		if err := store.CreateBot(ctx, bot); err != nil {
			t.Fatal(err)
		}

		outboxSvc := outboxservice.New(store, onlineTestChannelCaller{online: map[base.ChannelID]bool{ch.ID: true}}, 5*time.Second, nil)
		svc := &Service{outbox: outboxSvc, accounts: &stubAccountService{}, callTimeout: 5 * time.Second}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initOutboxRouter(api)

		snapTime := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
		draft, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "VIP reply",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room/vip@group"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "Initial AI draft"}}, Rationale: "ai"}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "auto draft",
			AuthorKind: model.OutboxAuthorRun,
			AuthorID:   string(base.NewRunID()),
			BotID:      string(bot.ID),
			Trigger:    model.OutboxTrigger{ChannelID: string(ch.ID), SessionID: "room/vip@group", MessageID: "msg:42"},
			TriggerSnapshot: &model.OutboxTriggerSnapshot{
				SenderName: "Alice",
				Time:       snapTime,
				Preview:    "When does the order ship?",
			},
			Subject: auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}
		sessionOnlyDraft, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "Session-only trigger",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room/vip@group"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "Follow-up"}}}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "follow up",
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   auth.LocalAdmin,
			Trigger:    model.OutboxTrigger{ChannelID: string(ch.ID), SessionID: "room/vip@group"},
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}

		wantMsgURI := uri.FormatMessageURI(string(ch.ID), "room/vip@group", "msg:42")
		wantSessURI := uri.FormatSessionURI(string(ch.ID), "room/vip@group")

		code, env := callRunAPI(t, router, "GET", "/api/v1/outbox", "")
		if code != 200 {
			t.Fatalf("GET /api/v1/outbox status=%d body=%v", code, env)
		}
		rawData, _ := json.Marshal(env["data"])
		var listResp OutboxListResp
		if err := json.Unmarshal(rawData, &listResp); err != nil {
			t.Fatal(err)
		}
		if len(listResp.Items) != 2 {
			t.Fatalf("list items = %d, want 2", len(listResp.Items))
		}
		var foundMain, foundSess *OutboxTaskResp
		for i := range listResp.Items {
			switch listResp.Items[i].ID {
			case draft.ID:
				foundMain = &listResp.Items[i]
			case sessionOnlyDraft.ID:
				foundSess = &listResp.Items[i]
			}
		}
		if foundMain == nil || foundSess == nil {
			t.Fatalf("missing items in list: %+v", listResp.Items)
		}
		if foundMain.BotID != string(bot.ID) || foundMain.BotName != "Concierge Bot" || foundMain.Revision != 1 || foundMain.TriggerMessageURI != wantMsgURI {
			t.Fatalf("list hydration mismatch: %+v", foundMain)
		}
		if foundMain.TriggerSnapshot == nil || foundMain.TriggerSnapshot.SenderName != "Alice" || foundMain.TriggerSnapshot.Preview != "When does the order ship?" {
			t.Fatalf("triggerSnapshot mismatch: %+v", foundMain.TriggerSnapshot)
		}
		if len(foundMain.Targets) != 1 || foundMain.Targets[0].ChannelName != "Work Discord" || foundMain.Targets[0].ChannelType != "discord" || !foundMain.Targets[0].ChannelOnline || foundMain.Targets[0].SessionName != "VIP Customers" || foundMain.Targets[0].SessionType != "group" {
			t.Fatalf("list target hydration mismatch: %+v", foundMain.Targets)
		}
		if foundSess.TriggerMessageURI != wantSessURI {
			t.Fatalf("session-only triggerMessageURI = %q, want %q", foundSess.TriggerMessageURI, wantSessURI)
		}

		code, env = callRunAPI(t, router, "GET", "/api/v1/outbox/"+draft.ID, "")
		if code != 200 {
			t.Fatalf("GET detail status=%d body=%v", code, env)
		}
		rawDetail, _ := json.Marshal(env["data"])
		var detailResp OutboxTaskResp
		if err := json.Unmarshal(rawDetail, &detailResp); err != nil {
			t.Fatal(err)
		}
		if detailResp.BotName != "Concierge Bot" || detailResp.TriggerMessageURI != wantMsgURI || len(detailResp.Targets) != 1 || detailResp.Targets[0].SessionName != "VIP Customers" || !detailResp.Targets[0].ChannelOnline {
			t.Fatalf("detail hydration mismatch: %+v", detailResp)
		}
		if len(detailResp.Candidates) != 1 || detailResp.Candidates[0].CandidateDigest == "" || detailResp.Candidates[0].EditVersion != 1 {
			t.Fatalf("detail candidate metadata missing: %+v", detailResp.Candidates)
		}

		code, env = callRunAPI(t, router, "POST", "/api/v1/outbox/"+draft.ID+"/candidates", `{"contents":[{"type":"text","content":"User working draft v1"}],"rationale":"edit"}`)
		if code != 200 {
			t.Fatalf("POST candidate status=%d body=%v", code, env)
		}
		rawCand, _ := json.Marshal(env["data"])
		var workCand OutboxCandidateResp
		if err := json.Unmarshal(rawCand, &workCand); err != nil {
			t.Fatal(err)
		}
		if workCand.Position != 1 || workCand.EditVersion != 1 || workCand.CandidateDigest == "" {
			t.Fatalf("unexpected working candidate: %+v", workCand)
		}
		digestV1 := workCand.CandidateDigest

		putV2, _ := json.Marshal(map[string]any{
			"contents":                []map[string]any{{"type": "text", "content": "User working draft v2"}},
			"rationale":               "edit",
			"expectedCandidateDigest": digestV1,
		})
		code, env = callRunAPI(t, router, "PUT", fmt.Sprintf("/api/v1/outbox/%s/candidates/%d", draft.ID, workCand.Position), string(putV2))
		if code != 200 {
			t.Fatalf("PUT candidate v2 status=%d body=%v", code, env)
		}
		rawCand, _ = json.Marshal(env["data"])
		var workCandV2 OutboxCandidateResp
		if err := json.Unmarshal(rawCand, &workCandV2); err != nil {
			t.Fatal(err)
		}
		if workCandV2.EditVersion != 2 || workCandV2.CandidateDigest == digestV1 {
			t.Fatalf("expected editVersion=2 and new digest, got %+v", workCandV2)
		}

		code, env = callRunAPI(t, router, "PUT", fmt.Sprintf("/api/v1/outbox/%s/candidates/%d", draft.ID, workCand.Position), string(putV2))
		if code != 409 {
			t.Fatalf("stale PUT expected 409, got %d body=%v", code, env)
		}

		approveReq, _ := json.Marshal(map[string]any{
			"expectedRevision": 1,
			"requestID":        "req-http-approve-1",
			"candidateIndex":   workCand.Position,
			"candidateDigest":  workCandV2.CandidateDigest,
		})
		code, env = callRunAPI(t, router, "POST", "/api/v1/outbox/"+draft.ID+"/approve", string(approveReq))
		if code != 200 {
			t.Fatalf("POST approve status=%d body=%v", code, env)
		}
		rawApproved, _ := json.Marshal(env["data"])
		var approvedResp OutboxTaskResp
		if err := json.Unmarshal(rawApproved, &approvedResp); err != nil {
			t.Fatal(err)
		}
		if approvedResp.Status != model.OutboxStatusPending || approvedResp.Revision != 2 {
			t.Fatalf("unexpected approved response: %+v", approvedResp)
		}

		code, _ = callRunAPI(t, router, "POST", "/api/v1/outbox/"+draft.ID+"/approve", string(approveReq))
		if code != 200 {
			t.Fatalf("idempotent approve replay expected 200, got %d", code)
		}
		approveMismatch, _ := json.Marshal(map[string]any{
			"expectedRevision": 1,
			"requestID":        "req-http-approve-1",
			"candidateIndex":   0,
			"candidateDigest":  detailResp.Candidates[0].CandidateDigest,
		})
		code, _ = callRunAPI(t, router, "POST", "/api/v1/outbox/"+draft.ID+"/approve", string(approveMismatch))
		if code != 409 {
			t.Fatalf("mismatched approve replay expected 409, got %d", code)
		}

		claimed, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed == nil {
			t.Fatalf("claim target: %+v %v", claimed, err)
		}
		claimed.Status = model.OutboxTargetStatusFailed
		claimed.OutcomeUnknown = true
		claimed.Error = "timeout"
		if _, err := store.FinishOutboxTarget(ctx, *claimed); err != nil {
			t.Fatal(err)
		}
		code, env = callRunAPI(t, router, "POST", "/api/v1/outbox/"+draft.ID+"/retry", "")
		if code != 409 {
			t.Fatalf("retry on outcome_unknown expected 409, got %d body=%v", code, env)
		}
		resolveReq, _ := json.Marshal(map[string]any{
			"action":                 "create_remaining_draft",
			"requestID":              "req-http-resolve-1",
			"selectedContentIndexes": []int{0},
			"note":                   "resend after confirming unsent",
		})
		code, env = callRunAPI(t, router, "POST", "/api/v1/outbox/"+draft.ID+"/resolve", string(resolveReq))
		if code != 200 {
			t.Fatalf("POST resolve status=%d body=%v", code, env)
		}
		rawRes, _ := json.Marshal(env["data"])
		var resolveResp OutboxResolveResp
		if err := json.Unmarshal(rawRes, &resolveResp); err != nil {
			t.Fatal(err)
		}
		if resolveResp.Task.ResolveAction != model.OutboxResolveCreateRemainingDraft || resolveResp.Draft == nil || resolveResp.Draft.Status != model.OutboxStatusDraft {
			t.Fatalf("unexpected resolve response: %+v", resolveResp)
		}
	})
}
