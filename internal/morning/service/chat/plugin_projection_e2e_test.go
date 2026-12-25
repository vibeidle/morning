package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync/atomic"
	"testing"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestProjectCallCardCompactPluginOutputAndCleanTitleText(t *testing.T) {
	t.Parallel()

	bigFindings := make([]map[string]any, 0, 200)
	for i := range 200 {
		bigFindings = append(bigFindings, map[string]any{
			"severity": "note",
			"category": "network",
			"file":     "index.html",
			"line":     i + 1,
			"snippet":  strings.Repeat("x", 250),
			"message":  "synthetic finding to exceed 32 KiB output budget",
		})
	}
	rawOut, err := json.Marshal(map[string]any{
		"findings":     bigFindings,
		"dirPath":      "/Users/secret/.morning/plugins/huge-app",
		"package":      "huge-app",
		"epoch":        "ep-99",
		"digest":       strings.Repeat("a", 64),
		"title":        "Huge App",
		"pageID":       "main",
		"pageURL":      "/plugins/huge-app/main",
		"origin":       "local",
		"needsConfig":  true,
		"changedFiles": []string{"index.html", "style.css"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rawOut) <= maxProjectedCardOutput {
		t.Fatalf("fixture output must exceed 32 KiB, got %d bytes", len(rawOut))
	}

	for _, toolName := range []string{"plugin.create", "plugin.edit", "plugin.fork"} {
		card, ok := projectCallCard(
			model.Submessage{ID: "sub-1", Step: "1", Status: model.MessageStatusSucceeded},
			model.SubmessageData{
				CallID:    "call-1",
				Name:      toolName,
				Arguments: jsontext.Value(`{"files":{"index.html":"` + strings.Repeat("a", 5000) + `"}}`),
				Output:    string(rawOut),
			},
		)
		if !ok {
			t.Fatalf("expected projectCallCard to project %s", toolName)
		}
		if card.Arguments != nil || card.OutputTruncated {
			t.Fatalf("%s card must clear Arguments and never truncate compact output: %+v", toolName, card)
		}
		if strings.Contains(card.Output, "dirPath") || strings.Contains(card.Output, "findings") {
			t.Fatalf("%s compact output leaked dirPath/findings: %s", toolName, card.Output)
		}
		var compact map[string]any
		if err := json.Unmarshal([]byte(card.Output), &compact); err != nil {
			t.Fatalf("%s compact output invalid JSON: %v (%s)", toolName, err, card.Output)
		}
		if compact["package"] != "huge-app" || compact["pageID"] != "main" || compact["pageURL"] != "/plugins/huge-app/main" || compact["changedFiles"] != float64(2) {
			t.Fatalf("%s unexpected compact payload: %+v", toolName, compact)
		}
	}

	title := autoSessionTitle(model.ChatMessage{
		Content: "请修改 @[weekly-board](morning://plugins/weekly-board) 的图表样式",
	})
	if strings.Contains(title, "morning://") || !strings.Contains(title, "@weekly-board") {
		t.Fatalf("P1 autoSessionTitle must format plugin mentions cleanly, got %q", title)
	}
}

func TestProjectDeferredStateRecomputesCallCardsAfterApproval(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var step atomic.Int32
		createArgs, err := json.Marshal(map[string]any{
			"name": "plugin.create",
			"args": map[string]any{
				"name":        "approved-app",
				"title":       "Approved App",
				"permissions": []string{model.PluginPermLibraryRead},
				"visibility":  model.PluginVisibilityWorkspace,
				"ui": map[string]any{
					"pages": []map[string]any{
						{"id": "main", "title": "Approved Main", "entry": "index.html"},
					},
				},
				"files": map[string]string{
					"index.html": "<!doctype html><html><body><h1>Approved</h1></body></html>",
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(llm.ToolCall{
					ID:        "tc_create_approved",
					Name:      "call",
					Arguments: jsontext.Value(createArgs),
				}), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Created approved-app.")}, nil
			}
		})
		packages, catalog := installChatRuntime(t, f, h, t.TempDir())
		if err := f.service.tools.Register(packages.Entries()...); err != nil {
			t.Fatal(err)
		}
		packages.SetAutoApprove(false)
		catalog.SetPluginApprovalAssessor(packages)
		catalog.SetChatSessionGrantChecker(f.service)
		catalog.SetApprovalSecretStore(store)
		f.service.settings = turnSettings{`{"permissionMode":"standard","maxSteps":8,"timeoutSeconds":10}`}

		turn := f.send(t, "Create a workspace plugin")
		f.wait(t, turn)

		pausedMsg, err := store.ChatMessage(t.Context(), f.ref.SessionID, turn.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		if pausedMsg.Status != model.MessageStatusAwaitingInput {
			t.Fatalf("expected paused awaiting_input turn for workspace plugin.create, got %q", pausedMsg.Status)
		}

		approvals, err := f.service.Approvals(t.Context(), auth.LocalAdmin, f.ref.SessionID)
		if err != nil || len(approvals) != 1 {
			t.Fatalf("expected 1 pending approval, got %+v err=%v", approvals, err)
		}
		if _, err := f.service.DecideApproval(t.Context(), auth.LocalAdmin, f.ref.SessionID, approvals[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "req-approve-create-1",
		}); err != nil {
			t.Fatalf("DecideApproval(approve_once): %v", err)
		}
		row1, err := f.agents.Store().Entry(t.Context(), approvals[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		d1, err := row1.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			t.Fatal(err)
		}
		if d1.ResumeEntryID != "" {
			if err := f.service.Wait(t.Context(), turn.AgentSessionID, d1.ResumeEntryID); err != nil {
				t.Fatal(err)
			}
		}

		updatedMsg, err := store.ChatMessage(t.Context(), f.ref.SessionID, turn.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		if updatedMsg.Status != model.MessageStatusSucceeded {
			t.Fatalf("expected original turn status succeeded after approval, got %q", updatedMsg.Status)
		}
		data, err := updatedMsg.Payload.Decode[model.BuiltinMessageData]()
		if err != nil {
			t.Fatal(err)
		}
		if len(data.CallCards) != 1 || data.CallCards[0].Name != "plugin.create" {
			t.Fatalf("M1: expected plugin.create callCard on original V2 message payload after approval, got %+v", data.CallCards)
		}
		if !strings.Contains(data.CallCards[0].Output, `"package":"approved-app"`) || !strings.Contains(data.CallCards[0].Output, `"pageURL":"/plugins/approved-app/main"`) {
			t.Fatalf("M1: unexpected compact callCard output: %s", data.CallCards[0].Output)
		}
		if len(data.CallCards[0].Arguments) != 0 || data.CallCards[0].OutputTruncated {
			t.Fatalf("M1: plugin.create callCard must clear Arguments and never truncate: %+v", data.CallCards[0])
		}
	})
}
