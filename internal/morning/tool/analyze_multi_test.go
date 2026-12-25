package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type spyAnalyzer struct {
	called bool
	lastIn model.AnalyzeMapInput
}

func (s *spyAnalyzer) Map(_ context.Context, in model.AnalyzeMapInput) (model.AnalyzeMapOutput, error) {
	s.called = true
	s.lastIn = in
	return model.AnalyzeMapOutput{Chunks: []model.AnalyzeMapChunkSummary{}, FailedChunks: []model.AnalyzeMapFailedChunk{}}, nil
}

func (s *spyAnalyzer) Summarize(context.Context, string, model.RunOrigin, model.AnalyzeSummarizeInput) (execution.Run, error) {
	return execution.Run{}, nil
}

type mapStubAnalyzeChannels struct {
	channels map[string]model.Channel
}

func (c mapStubAnalyzeChannels) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if ch, ok := c.channels[id]; ok {
		return ch, nil
	}
	return model.Channel{}, errors.ErrNotFound
}

func TestAnalyzeMapMultiSessionPerSessionAuthorization(t *testing.T) {
	t.Parallel()
	chAllowed := base.NewChannelID()
	chDenied := base.NewChannelID()

	accounts := &testAccounts{
		user: auth.Principal{
			Subject:            "key_scoped",
			Kind:               auth.APIKey,
			APIKeyID:           "key_scoped",
			Admin:              false,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chAllowed), ReadOnly: true}},
		},
	}
	analyzer := &spyAnalyzer{}
	channels := mapStubAnalyzeChannels{
		channels: map[string]model.Channel{
			string(chAllowed): {ID: chAllowed, ChannelType: "discord", AccountID: "a"},
			string(chDenied):  {ID: chDenied, ChannelType: "discord", AccountID: "b"},
		},
	}
	entries := AnalyzeEntries(accounts, analyzer, channels)
	op := entryByID(t, entries, "analyze.map")
	ctx := WithAccess(t.Context(), Access{Subject: "key_scoped"})

	inRaw, _ := json.Marshal(map[string]any{
		"sessions": []map[string]any{
			{"channelID": chAllowed, "sessionID": "s1"},
			{"channelID": chDenied, "sessionID": "s2"},
		},
		"start":  "2026-12-10",
		"end":    "2026-12-10",
		"prompt": "test",
	})
	if _, err := op.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(inRaw)); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied when one session in sessions[] is unauthorized, got %v", err)
	}
	if analyzer.called {
		t.Fatal("analyzer.Map must not be called when any session fails authorization")
	}

	accounts.user = auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
	adminCtx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true})
	inAdmin, _ := json.Marshal(map[string]any{
		"sessions": []map[string]any{
			{"channelID": chAllowed, "sessionID": "s1"},
			{"channelID": chDenied, "sessionID": "s2"},
		},
		"start":  "2026-12-10",
		"end":    "2026-12-10",
		"prompt": "test",
		"table":  "/collections/CRM/Test",
	})
	if _, err := op.Execute(adminCtx, agenttool.ResolvedTool{}, jsontext.Value(inAdmin)); err != nil {
		t.Fatalf("admin multi-session analyze.map failed: %v", err)
	}
	if !analyzer.called || len(analyzer.lastIn.Sessions) != 2 {
		t.Fatalf("expected analyzer.Map called with 2 sessions, got called=%v sessions=%+v", analyzer.called, analyzer.lastIn.Sessions)
	}
}

func TestAnalyzeMapRelativeTableReturnsCorrectableError(t *testing.T) {
	t.Parallel()
	ch := base.NewChannelID()
	accounts := &testAccounts{
		user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
	}
	analyzer := &spyAnalyzer{}
	channels := mapStubAnalyzeChannels{
		channels: map[string]model.Channel{
			string(ch): {ID: ch, ChannelType: "discord", AccountID: "a"},
		},
	}
	entries := AnalyzeEntries(accounts, analyzer, channels)
	op := entryByID(t, entries, "analyze.map")
	ctx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true})

	inRaw, _ := json.Marshal(map[string]any{
		"channelID": ch,
		"sessionID": "s1",
		"start":     "2026-12-10",
		"end":       "2026-12-10",
		"prompt":    "test",
		"table":     "tasks.data",
	})
	_, err := op.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(inRaw))
	if err == nil || !agenttool.IsCorrectable(err) {
		t.Fatalf("relative table analyze.map err = %v (Correctable=%v), want Correctable error", err, agenttool.IsCorrectable(err))
	}
	if analyzer.called {
		t.Fatal("analyzer.Map must not be called when table is a relative path")
	}

	inNodeID, _ := json.Marshal(map[string]any{
		"channelID": ch,
		"sessionID": "s1",
		"start":     "2026-12-10",
		"end":       "2026-12-10",
		"prompt":    "test",
		"table":     string(base.NewWorkspaceNodeID()),
	})
	if _, err := op.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(inNodeID)); err != nil {
		t.Fatalf("valid nodeID table analyze.map failed: %v", err)
	}
}
