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

func TestChatLegacySkillIDsConfigIgnoredAndExternalSkillExpansion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var mu sync.Mutex
		var requests []llm.Request
		fixture := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			requests = append(requests, req)
			mu.Unlock()
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})

		settings := setting.New(store)
		if err := settings.Set(ctx, "chat", `{"skillIDs":["nonexistent-legacy-skill"],"maxSteps":4}`, "legacy fixture"); err != nil {
			t.Fatal(err)
		}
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
		if err := aiSvc.CreateSkill(ctx, &model.Skill{ID: "bare-guide", Name: "Bare", Content: "BARE_SKILL_BODY"}); err != nil {
			t.Fatal(err)
		}
		if err := aiSvc.CreateSkill(ctx, &model.Skill{ID: "disabled-guide", Name: "Disabled", Content: "DISABLED_BODY", Disabled: true}); err != nil {
			t.Fatal(err)
		}

		chID := base.NewChannelID()
		chTriage := base.SkillID("channel." + string(chID) + ".triage")
		aiSvc.SetExternalSkills(
			func(context.Context) ([]model.Skill, error) {
				return []model.Skill{
					{ID: "acme.triage", Name: "Acme Triage", Content: "PLUGIN_SKILL_BODY", Source: model.SkillSourcePlugin, Origin: "acme", OriginID: "acme", ReadOnly: true},
				}, nil
			},
			func(context.Context) ([]model.Skill, error) {
				return []model.Skill{
					{ID: chTriage, Name: "Channel Triage", Content: "CHANNEL_SKILL_BODY", Source: model.SkillSourceChannel, Origin: "Discord", OriginID: string(chID), ReadOnly: true},
				}, nil
			},
		)

		fixture.service.settings = settings
		fixture.service.resources = aiSvc

		cfg, err := fixture.service.Config(ctx)
		if err != nil || cfg.MaxSteps != 4 {
			t.Fatalf("Config with legacy skillIDs = %+v, %v", cfg, err)
		}
		exec1, err := fixture.service.Start(ctx, auth.LocalAdmin, model.SessionRef{}, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "Run /bare-guide, /acme.triage. and /" + string(chTriage) + " with /disabled-guide and /unknown-skill",
		}, nil)
		if err != nil {
			t.Fatalf("Start with legacy skillIDs failed: %v", err)
		}
		fixture.wait(t, exec1)
		mu.Lock()
		if len(requests) != 1 {
			mu.Unlock()
			t.Fatalf("requests = %d, want 1", len(requests))
		}
		firstPrompt := requests[0].Instructions
		firstUser := requests[0].Messages[len(requests[0].Messages)-1].Text()
		mu.Unlock()

		for _, body := range []string{"BARE_SKILL_BODY", "PLUGIN_SKILL_BODY", "CHANNEL_SKILL_BODY"} {
			if !strings.Contains(firstUser, body) {
				t.Fatalf("turn context missing %s:\n%s", body, firstUser)
			}
			if strings.Contains(firstPrompt, body) {
				t.Fatalf("skill body %s leaked into frozen instructions", body)
			}
		}
		if strings.Contains(firstUser, "DISABLED_BODY") {
			t.Fatalf("disabled skill expanded into turn context:\n%s", firstUser)
		}
		if !strings.Contains(firstUser, "[invoked skills for this turn]") {
			t.Fatalf("turn context missing skill delimiter:\n%s", firstUser)
		}

		exec2, err := fixture.service.Start(ctx, auth.LocalAdmin, model.SessionRef{SessionID: exec1.SessionID}, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "Check https://example.com/bare-guide and /bare-guide/report",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		fixture.wait(t, exec2)
		mu.Lock()
		if len(requests) != 2 {
			mu.Unlock()
			t.Fatalf("requests = %d, want 2", len(requests))
		}
		secondPrompt := requests[1].Instructions
		secondUser := requests[1].Messages[len(requests[1].Messages)-1].Text()
		mu.Unlock()

		if secondPrompt != firstPrompt {
			t.Fatal("frozen instructions mutated between turns")
		}
		if strings.Contains(secondUser, "[invoked skills for this turn]") || strings.Contains(secondUser, "BARE_SKILL_BODY") {
			t.Fatalf("URL or library path falsely triggered skill expansion:\n%s", secondUser)
		}
	})
}

func TestChatSteerExpandsSkillsButSystemWakeDoesNot(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()

		var (
			mu       sync.Mutex
			requests []llm.Request
			entered1 = make(chan struct{})
			resume1  = make(chan struct{})
			release1 = sync.OnceFunc(func() { close(resume1) })
			entered2 = make(chan struct{})
			resume2  = make(chan struct{})
			release2 = sync.OnceFunc(func() { close(resume2) })
		)
		t.Cleanup(release1)
		t.Cleanup(release2)

		fixture := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			idx := len(requests)
			requests = append(requests, req)
			mu.Unlock()
			switch idx {
			case 0:
				close(entered1)
				<-resume1
			case 2:
				close(entered2)
				<-resume2
			}
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})

		settings := setting.New(store)
		if err := settings.Set(ctx, "chat", `{"skillIDs":["broken-id"],"maxSteps":4}`, "fixture"); err != nil {
			t.Fatal(err)
		}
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
		if err := aiSvc.CreateSkill(ctx, &model.Skill{ID: "bare-guide", Name: "Bare", Content: "BARE_SKILL_BODY"}); err != nil {
			t.Fatal(err)
		}
		if err := aiSvc.CreateSkill(ctx, &model.Skill{ID: "disabled-guide", Name: "Disabled", Content: "DISABLED_BODY", Disabled: true}); err != nil {
			t.Fatal(err)
		}
		fixture.service.settings = settings
		fixture.service.resources = aiSvc

		run1, err := fixture.service.Start(ctx, auth.LocalAdmin, fixture.ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "first request",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-entered1

		rawSteerText := "use /bare-guide now and /disabled-guide"
		steerMedia := []base.Media{{Type: "image", URL: "media://" + string(base.NewFileID()), Name: "chart.png"}}
		steerExec, err := fixture.service.Start(ctx, auth.LocalAdmin, fixture.ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: rawSteerText,
			Media:   steerMedia,
		}, nil)
		if err != nil {
			t.Fatalf("supplementary Start failed: %v", err)
		}
		release1()
		fixture.wait(t, run1)

		mu.Lock()
		if len(requests) != 2 {
			mu.Unlock()
			t.Fatalf("turn 1 requests = %d, want 2", len(requests))
		}
		firstPrompt := requests[0].Instructions
		secondPrompt := requests[1].Instructions
		steerMsg := requests[1].Messages[len(requests[1].Messages)-1]
		mu.Unlock()

		steerText := steerMsg.Text()
		if !strings.Contains(steerText, rawSteerText) {
			t.Fatalf("steer model message lost raw text:\n%s", steerText)
		}
		if !strings.Contains(steerText, "[invoked skills for this turn]") || !strings.Contains(steerText, "BARE_SKILL_BODY") {
			t.Fatalf("supplementary user message did not expand /bare-guide:\n%s", steerText)
		}
		if strings.Contains(steerText, "DISABLED_BODY") {
			t.Fatalf("disabled skill leaked into steer message:\n%s", steerText)
		}
		hasMedia := false
		for _, p := range steerMsg.Parts {
			if p.Media != nil && p.Media.Media.URL == steerMedia[0].URL {
				hasMedia = true
			}
		}
		if !hasMedia {
			t.Fatalf("steer message lost media attachment: %+v", steerMsg.Parts)
		}
		if strings.Contains(firstPrompt, "BARE_SKILL_BODY") || secondPrompt != firstPrompt {
			t.Fatalf("frozen instructions mutated or polluted with skill body")
		}

		saved, err := store.ChatMessage(ctx, fixture.ref.SessionID, steerExec.InputMessageID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Content != rawSteerText {
			t.Fatalf("stored steer chat_messages.content = %q, want raw %q", saved.Content, rawSteerText)
		}
		session, err := store.ChatSession(ctx, fixture.ref.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(session.FrozenContext, "BARE_SKILL_BODY") {
			t.Fatalf("frozen_context polluted with skill body: %s", session.FrozenContext)
		}

		run2, err := fixture.service.Start(ctx, auth.LocalAdmin, fixture.ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "second request",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-entered2

		active := fixture.service.activeTurn(fixture.ref)
		if active == nil {
			t.Fatal("expected active turn for system wake")
		}
		_, accepted, err := fixture.service.steerTurn(ctx, active, systemSender, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "System wake: run finished for /bare-guide",
		}, string(base.NewBuiltinMessageID()))
		if err != nil || !accepted {
			t.Fatalf("system wake steerTurn = accepted:%v err:%v", accepted, err)
		}
		release2()
		fixture.wait(t, run2)

		mu.Lock()
		if len(requests) != 4 {
			mu.Unlock()
			t.Fatalf("total requests after wake = %d, want 4", len(requests))
		}
		wakeMsg := requests[3].Messages[len(requests[3].Messages)-1].Text()
		mu.Unlock()

		if !strings.Contains(wakeMsg, "System wake: run finished for /bare-guide") {
			t.Fatalf("system wake text missing from next request:\n%s", wakeMsg)
		}
		if strings.Contains(wakeMsg, "BARE_SKILL_BODY") || strings.Contains(wakeMsg, "[invoked skills for this turn]") {
			t.Fatalf("system wake falsely expanded /bare-guide:\n%s", wakeMsg)
		}
	})
}
