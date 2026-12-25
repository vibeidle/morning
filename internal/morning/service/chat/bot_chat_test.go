package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestBotBoundChatFreezesSoulAcrossTurnsAndBlocksDisabledBot(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var seenInstructions []string
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			seenInstructions = append(seenInstructions, req.Instructions)
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "收到")}, nil
		})
		f.service.settings = turnSettings{`{}`}

		bot := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "customer-support",
			Name:        "客户支持",
			Description: "跟进重点客户交付承诺",
			Enabled:     true,
			SoulPath:    "/bots/customer-support/SOUL",
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories("/bots/customer-support/SOUL"); err != nil {
				return err
			}
			_, err := w.CreateNode("/bots/customer-support/SOUL", "document", "## 原则\n先给结论再给证据。")
			return err
		}); err != nil {
			t.Fatalf("write SOUL: %v", err)
		}

		botIDStr := string(bot.ID)
		sess, err := f.service.CreateSession(ctx, f.subject, "客户问答", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if sess.BotID != botIDStr {
			t.Fatalf("session.BotID = %q, want %q", sess.BotID, botIDStr)
		}
		ref := model.SessionRef{SessionID: sess.ID}

		exec1, err := f.service.Start(ctx, f.subject, ref, model.OutboxContentItem{Type: "text", Content: "第一轮问题"}, nil)
		if err != nil {
			t.Fatalf("Start turn 1: %v", err)
		}
		f.wait(t, exec1)
		if len(seenInstructions) != 1 {
			t.Fatalf("expected 1 model call, got %d", len(seenInstructions))
		}
		for _, want := range []string{"[bound bot context]", "客户支持", "customer-support", "[bot SOUL]", "先给结论再给证据。"} {
			if !strings.Contains(seenInstructions[0], want) {
				t.Fatalf("turn 1 instructions missing %q:\n%s", want, seenInstructions[0])
			}
		}

		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			node, err := w.Node(model.WorkspaceTarget{Path: "/bots/customer-support/SOUL"})
			if err != nil {
				return err
			}
			_, err = w.SaveNode(node, "## 原则\n已修改的新版 SOUL。", "")
			return err
		}); err != nil {
			t.Fatalf("update SOUL: %v", err)
		}

		exec2, err := f.service.Start(ctx, f.subject, ref, model.OutboxContentItem{Type: "text", Content: "第二轮续问"}, nil)
		if err != nil {
			t.Fatalf("Start turn 2: %v", err)
		}
		f.wait(t, exec2)
		if len(seenInstructions) != 2 {
			t.Fatalf("expected 2 model calls, got %d", len(seenInstructions))
		}
		if seenInstructions[1] != seenInstructions[0] {
			t.Fatalf("turn 2 instructions drifted from frozen turn 1 context")
		}

		if _, err := store.DisableBot(ctx, bot.ID, time.Now()); err != nil {
			t.Fatalf("DisableBot: %v", err)
		}
		if _, err := f.service.Start(ctx, f.subject, ref, model.OutboxContentItem{Type: "text", Content: "停用后尝试发言"}, nil); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("Start after disable err = %v, want ErrConflict", err)
		}
	})
}

func TestBotBoundChatWorksGracefullyWhenSoulMissing(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var seen string
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			seen = req.Instructions
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = turnSettings{`{}`}

		bot := model.Bot{
			ID:       base.NewBotID(),
			Slug:     "fresh-bot",
			Name:     "全新 Bot",
			Enabled:  true,
			SoulPath: "/bots/fresh-bot/SOUL",
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		botIDStr := string(bot.ID)
		sess, err := f.service.CreateSession(ctx, f.subject, "", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		exec, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: sess.ID}, model.OutboxContentItem{Type: "text", Content: "你好"}, nil)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		f.wait(t, exec)
		if !strings.Contains(seen, "[bound bot context]") || !strings.Contains(seen, "全新 Bot") {
			t.Fatalf("instructions missing bot context: %s", seen)
		}
		if strings.Contains(seen, "[bot SOUL]") {
			t.Fatalf("missing SOUL should not emit empty [bot SOUL] section: %s", seen)
		}
	})
}

func TestBotBoundChatReadsLegacyDotMDSoulPathFromSuffixlessNode(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var seen string
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			seen = req.Instructions
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = turnSettings{`{}`}

		bot := model.Bot{
			ID:       base.NewBotID(),
			Slug:     "legacy-x",
			Name:     "老路径 Bot",
			Enabled:  true,
			SoulPath: "/bots/legacy-x/SOUL.md",
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatalf("CreateBot: %v", err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories("/bots/legacy-x/SOUL"); err != nil {
				return err
			}
			_, err := w.CreateNode("/bots/legacy-x/SOUL", "document", "## 原则\n老路径回落读取正文。")
			return err
		}); err != nil {
			t.Fatalf("write suffixless SOUL: %v", err)
		}
		botIDStr := string(bot.ID)
		sess, err := f.service.CreateSession(ctx, f.subject, "", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		exec, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: sess.ID}, model.OutboxContentItem{Type: "text", Content: "你好"}, nil)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		f.wait(t, exec)
		if !strings.Contains(seen, "老路径回落读取正文。") {
			t.Fatalf("expected legacy SOUL.md path to read suffixless SOUL node, got:\n%s", seen)
		}
	})
}
