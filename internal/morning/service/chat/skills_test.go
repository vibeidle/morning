package chat

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
)

func TestBotChatSoulSkillsFrozenDedupAndShortenedBodyReinjected(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()

		var (
			mu         sync.Mutex
			requests   []llm.Request
			pauseOnIdx = -1
			enteredCh  chan struct{}
			releaseCh  chan struct{}
		)

		fixture := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			idx := len(requests)
			requests = append(requests, req)
			shouldPause := idx == pauseOnIdx
			ent := enteredCh
			rel := releaseCh
			mu.Unlock()
			if shouldPause && ent != nil && rel != nil {
				close(ent)
				<-rel
			}
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})

		settings := setting.New(store)
		aiSvc := ai.New(store, settings, fixture.service.tools, nil)
		key := "test-key"
		if _, err := aiSvc.CreateProvider(ctx, "fixture", model.ProviderInput{
			Name:    "fixture",
			Preset:  "custom-responses",
			BaseURL: "http://127.0.0.1:1/v1",
			APIKey:  &key,
			Weight:  1,
			Models:  []llm.ModelConfig{{ID: "test-model", ContextWindow: 16000, ToolCalling: new(true)}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := settings.Set(ctx, "default_model_id", "test-model", "fixture"); err != nil {
			t.Fatal(err)
		}
		for _, sk := range []model.Skill{
			{ID: "soul-skill", Name: "Soul Skill", Content: "SOUL_SKILL_BODY"},
			{ID: "turn-skill", Name: "Turn Skill", Content: "TURN_SKILL_BODY"},
			{ID: "review", Name: "Review", Content: "审核回复并记录。\n附上操作时间。"},
			{ID: "keep", Name: "Keep", Content: "KEEP_SKILL_BODY"},
			{ID: "tail-review", Name: "Tail Review", Content: "末段检查规范。\n附上校验码。"},
		} {
			s := sk
			if err := aiSvc.CreateSkill(ctx, &s); err != nil {
				t.Fatal(err)
			}
		}
		fixture.service.settings = settings
		fixture.service.resources = aiSvc

		bot := model.Bot{
			ID:       base.NewBotID(),
			Slug:     "reviewer-bot",
			Name:     "审查员",
			Enabled:  true,
			SoulPath: "/bots/reviewer-bot/SOUL",
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories(bot.SoulPath); err != nil {
				return err
			}
			_, err := w.CreateNode(bot.SoulPath, "document", "总是遵循 /soul-skill 、 /review 、 /keep 与 /tail-review。")
			return err
		}); err != nil {
			t.Fatal(err)
		}

		botIDStr := string(bot.ID)
		sess, err := fixture.service.CreateSession(ctx, auth.LocalAdmin, "Bot Skill Chat", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatal(err)
		}
		ref := model.SessionRef{SessionID: sess.ID}

		exec1, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "请使用 /soul-skill 和 /turn-skill",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		fixture.wait(t, exec1)

		mu.Lock()
		req1 := requests[0]
		mu.Unlock()
		frozenInst := req1.Instructions
		for _, wantSection := range []string{
			"\n\n## Skill: Soul Skill (soul-skill)\nSOUL_SKILL_BODY",
			"\n\n## Skill: Review (review)\n审核回复并记录。\n附上操作时间。",
			"\n\n## Skill: Keep (keep)\nKEEP_SKILL_BODY",
			"\n\n## Skill: Tail Review (tail-review)\n末段检查规范。\n附上校验码。",
		} {
			if strings.Count(frozenInst, wantSection) != 1 {
				t.Fatalf("frozen instructions missing exact section %q:\n%s", wantSection, frozenInst)
			}
		}
		turn1Msg := req1.Messages[len(req1.Messages)-1].Text()
		if !strings.Contains(turn1Msg, invokedSkillsHeading) || !strings.Contains(turn1Msg, "TURN_SKILL_BODY") {
			t.Fatalf("turn 1 missing non-frozen turn-skill:\n%s", turn1Msg)
		}
		if strings.Contains(turn1Msg, "SOUL_SKILL_BODY") {
			t.Fatalf("turn 1 must deduplicate already-frozen soul-skill:\n%s", turn1Msg)
		}

		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			node, err := w.Node(model.WorkspaceTarget{Path: bot.SoulPath})
			if err != nil {
				return err
			}
			_, err = w.SaveNode(node, "新版 SOUL，不再含旧技能", "")
			return err
		}); err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		pauseOnIdx = len(requests)
		enteredCh = make(chan struct{})
		releaseCh = make(chan struct{})
		mu.Unlock()
		exec2, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "第二轮开始",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-enteredCh
		if _, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "追加消息 /soul-skill 和 /turn-skill",
		}, nil); err != nil {
			t.Fatalf("steer Start failed: %v", err)
		}
		close(releaseCh)
		fixture.wait(t, exec2)

		mu.Lock()
		if len(requests) != 3 {
			mu.Unlock()
			t.Fatalf("expected 3 model calls so far, got %d", len(requests))
		}
		req2Init, req2Steer := requests[1], requests[2]
		mu.Unlock()
		if req2Init.Instructions != frozenInst || req2Steer.Instructions != frozenInst {
			t.Fatalf("frozen instructions drifted after SOUL edit")
		}
		steerText := req2Steer.Messages[len(req2Steer.Messages)-1].Text()
		if strings.Contains(steerText, "SOUL_SKILL_BODY") {
			t.Fatalf("steer turn must not re-inject unchanged frozen soul-skill:\n%s", steerText)
		}
		if !strings.Contains(steerText, invokedSkillsHeading) || !strings.Contains(steerText, "TURN_SKILL_BODY") {
			t.Fatalf("steer turn missing non-frozen turn-skill:\n%s", steerText)
		}

		shortReview := "审核回复并记录。"
		if _, err := aiSvc.UpdateSkill(ctx, "review", nil, nil, &shortReview, nil); err != nil {
			t.Fatalf("UpdateSkill(review): %v", err)
		}
		shortTail := "末段检查规范。"
		if _, err := aiSvc.UpdateSkill(ctx, "tail-review", nil, nil, &shortTail, nil); err != nil {
			t.Fatalf("UpdateSkill(tail-review): %v", err)
		}

		mu.Lock()
		pauseOnIdx = -1
		mu.Unlock()
		exec3, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "普通发送 /review /keep /tail-review",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		fixture.wait(t, exec3)

		mu.Lock()
		req3 := requests[len(requests)-1]
		mu.Unlock()
		if req3.Instructions != frozenInst {
			t.Fatalf("frozen instructions must stay unchanged after UpdateSkill")
		}
		turn3Msg := req3.Messages[len(req3.Messages)-1].Text()
		if !strings.Contains(turn3Msg, invokedSkillsHeading) || !strings.Contains(turn3Msg, shortReview) || !strings.Contains(turn3Msg, shortTail) {
			t.Fatalf("ordinary send after shortening middle and tail skills must inject both new bodies:\n%s", turn3Msg)
		}
		if strings.Contains(turn3Msg, "附上操作时间") || strings.Contains(turn3Msg, "附上校验码") || strings.Contains(turn3Msg, "KEEP_SKILL_BODY") {
			t.Fatalf("ordinary send must not include old bodies or unchanged keep:\n%s", turn3Msg)
		}

		mu.Lock()
		pauseOnIdx = len(requests)
		enteredCh = make(chan struct{})
		releaseCh = make(chan struct{})
		mu.Unlock()
		exec4, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "等待追加",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-enteredCh
		if _, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "追加 /review /keep /tail-review",
		}, nil); err != nil {
			t.Fatalf("steer after shortening skills failed: %v", err)
		}
		close(releaseCh)
		fixture.wait(t, exec4)

		mu.Lock()
		req4Steer := requests[len(requests)-1]
		mu.Unlock()
		if req4Steer.Instructions != frozenInst {
			t.Fatalf("steer frozen instructions must stay unchanged")
		}
		steer4Text := req4Steer.Messages[len(req4Steer.Messages)-1].Text()
		if !strings.Contains(steer4Text, invokedSkillsHeading) || !strings.Contains(steer4Text, shortReview) || !strings.Contains(steer4Text, shortTail) {
			t.Fatalf("steer send after shortening middle and tail skills must inject both new bodies:\n%s", steer4Text)
		}
		if strings.Contains(steer4Text, "附上操作时间") || strings.Contains(steer4Text, "附上校验码") || strings.Contains(steer4Text, "KEEP_SKILL_BODY") {
			t.Fatalf("steer send must not include old bodies or unchanged keep:\n%s", steer4Text)
		}
	})
}

func TestBotChatSameNameSameBodyDifferentSkillIDNotDeduplicated(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()

		var (
			mu         sync.Mutex
			requests   []llm.Request
			pauseOnIdx = -1
			enteredCh  chan struct{}
			releaseCh  chan struct{}
		)

		fixture := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			idx := len(requests)
			requests = append(requests, req)
			shouldPause := idx == pauseOnIdx
			ent := enteredCh
			rel := releaseCh
			mu.Unlock()
			if shouldPause && ent != nil && rel != nil {
				close(ent)
				<-rel
			}
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})

		settings := setting.New(store)
		aiSvc := ai.New(store, settings, fixture.service.tools, nil)
		key := "test-key"
		if _, err := aiSvc.CreateProvider(ctx, "fixture", model.ProviderInput{
			Name:    "fixture",
			Preset:  "custom-responses",
			BaseURL: "http://127.0.0.1:1/v1",
			APIKey:  &key,
			Weight:  1,
			Models:  []llm.ModelConfig{{ID: "test-model", ContextWindow: 16000, ToolCalling: new(true)}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := settings.Set(ctx, "default_model_id", "test-model", "fixture"); err != nil {
			t.Fatal(err)
		}
		sharedBody := "IDENTICAL_SHARED_SKILL_BODY"
		for _, id := range []base.SkillID{"soul-same", "turn-same"} {
			s := model.Skill{ID: id, Name: "Shared Skill", Content: sharedBody}
			if err := aiSvc.CreateSkill(ctx, &s); err != nil {
				t.Fatal(err)
			}
		}
		fixture.service.settings = settings
		fixture.service.resources = aiSvc

		bot := model.Bot{
			ID:       base.NewBotID(),
			Slug:     "same-body-bot",
			Name:     "同名技能测试员",
			Enabled:  true,
			SoulPath: "/bots/same-body-bot/SOUL",
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories(bot.SoulPath); err != nil {
				return err
			}
			_, err := w.CreateNode(bot.SoulPath, "document", "仅引用 /soul-same。")
			return err
		}); err != nil {
			t.Fatal(err)
		}

		botIDStr := string(bot.ID)
		sess, err := fixture.service.CreateSession(ctx, auth.LocalAdmin, "Same Body Chat", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatal(err)
		}
		ref := model.SessionRef{SessionID: sess.ID}

		exec1, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "普通发送 /turn-same",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		fixture.wait(t, exec1)

		mu.Lock()
		req1 := requests[0]
		mu.Unlock()
		if !strings.Contains(req1.Instructions, "\n\n## Skill: Shared Skill (soul-same)\n"+sharedBody) {
			t.Fatalf("frozen instructions missing soul-same section with ID:\n%s", req1.Instructions)
		}
		if strings.Contains(req1.Instructions, "(turn-same)") {
			t.Fatalf("frozen instructions must not contain turn-same:\n%s", req1.Instructions)
		}
		turn1Msg := req1.Messages[len(req1.Messages)-1].Text()
		if !strings.Contains(turn1Msg, invokedSkillsHeading) || !strings.Contains(turn1Msg, sharedBody) {
			t.Fatalf("ordinary send must inject distinct skill ID /turn-same even with identical name and body:\n%s", turn1Msg)
		}

		mu.Lock()
		pauseOnIdx = len(requests)
		enteredCh = make(chan struct{})
		releaseCh = make(chan struct{})
		mu.Unlock()
		exec2, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "等待追加同名同正文不同ID技能",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-enteredCh
		if _, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "追加 /turn-same",
		}, nil); err != nil {
			t.Fatalf("steer /turn-same failed: %v", err)
		}
		close(releaseCh)
		fixture.wait(t, exec2)

		mu.Lock()
		req2Steer := requests[len(requests)-1]
		mu.Unlock()
		steer2Msg := req2Steer.Messages[len(req2Steer.Messages)-1].Text()
		if !strings.Contains(steer2Msg, invokedSkillsHeading) || !strings.Contains(steer2Msg, sharedBody) {
			t.Fatalf("steer send must inject distinct skill ID /turn-same even with identical name and body:\n%s", steer2Msg)
		}

		mu.Lock()
		pauseOnIdx = -1
		mu.Unlock()
		exec3, err := fixture.service.Start(ctx, auth.LocalAdmin, ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "再次点名已冻结的 /soul-same",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		fixture.wait(t, exec3)

		mu.Lock()
		req3 := requests[len(requests)-1]
		mu.Unlock()
		turn3Msg := req3.Messages[len(req3.Messages)-1].Text()
		if strings.Contains(turn3Msg, sharedBody) {
			t.Fatalf("already-frozen /soul-same must still be deduplicated:\n%s", turn3Msg)
		}
	})
}
