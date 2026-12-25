package chat

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
)

const secretPlaintext = "sk-secret-plain-7731"

// tablesContaining lists every table, except the credential's own storage, whose rows contain needle.
func tablesContaining(t *testing.T, h *database.Handle, needle string, storage string) []string {
	t.Helper()
	tables, err := h.Read().Migrator().GetTables()
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, table := range tables {
		if table == storage {
			continue
		}
		var rows []map[string]any
		if err := h.Read().Table(table).Find(&rows).Error; err != nil {
			t.Fatal(table, err)
		}
		for _, row := range rows {
			if strings.Contains(fmt.Sprint(row), needle) {
				found = append(found, table)
				break
			}
		}
	}
	return found
}

// TestQuestionSecretStoresCredentialOutsideConversation pins AC-5: a secret answer goes straight to the provider key;
// agent entries, projections and every later model request see only the stored receipt.
func TestQuestionSecretStoresCredentialOutsideConversation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		const ask = `{"questions":[{"id":"key","header":"API key","question":"Paste the provider key","type":"secret","target":{"kind":"modelProviderAPIKey","providerID":"p1"}}]}`
		var calls atomic.Int32
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if calls.Add(1) == 1 {
				return toolCallsResponse(llm.ToolCall{ID: "secret", Name: "ask_user", Arguments: jsontext.Value(ask)}), nil
			}
			stored := false
			for _, m := range req.Messages {
				if strings.Contains(m.Text(), secretPlaintext) {
					t.Errorf("model context received the secret: %+v", m)
				}
				if m.ToolCallID == "secret" && strings.Contains(m.Text(), `"secret":"stored"`) {
					stored = true
				}
			}
			if !stored {
				t.Error("model did not receive the stored receipt")
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Key saved.")}, nil
		})
		providers := ai.New(store, setting.New(store), f.service.tools, nil)
		old := "old-key"
		if _, err := providers.CreateProvider(t.Context(), "p1", model.ProviderInput{Name: "p1", Preset: "custom-responses", BaseURL: "http://127.0.0.1:1/v1", APIKey: &old, Weight: 1, Models: []llm.ModelConfig{{ID: "fixture-model", ContextWindow: 16000}}}); err != nil {
			t.Fatal(err)
		}
		f.service.SetCredentials(providers)
		f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":4}`}
		run := f.send(t, "Set my provider key")
		f.wait(t, run)
		qs, err := f.service.Questions(t.Context(), f.subject, f.ref.SessionID)
		if err != nil || len(qs) != 1 || qs[0].Status != "pending" || qs[0].Questions[0].Type != "secret" {
			t.Fatalf("pending secret question: %+v %v", qs, err)
		}
		q, err := f.service.Answer(t.Context(), f.subject, f.ref.SessionID, qs[0].ID, []model.QuestionAnswer{{QuestionID: "key", Text: secretPlaintext}})
		if err != nil || q.Status != "answered" || len(q.Answers) != 1 || q.Answers[0].Secret != model.QuestionSecretStored || q.Answers[0].Text != "" {
			t.Fatalf("answer projection: %+v %v", q, err)
		}
		row, err := f.agents.Store().Entry(t.Context(), q.ID)
		if err != nil {
			t.Fatal(err)
		}
		d, err := row.Deferred.Decode[agentmodel.Deferred]()
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.Wait(t.Context(), run.AgentSessionID, d.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		provider, err := providers.Provider(t.Context(), "p1")
		if err != nil || provider.APIKey != secretPlaintext {
			t.Fatalf("provider key not stored: %q %v", provider.APIKey, err)
		}
		if calls.Load() != 2 {
			t.Fatalf("model calls = %d, want question then continuation", calls.Load())
		}
		if leaked := tablesContaining(t, h, secretPlaintext, provider.TableName()); len(leaked) != 0 {
			t.Fatalf("secret plaintext persisted outside its target: %v", leaked)
		}
	})
}
