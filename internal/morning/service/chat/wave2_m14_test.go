package chat

import (
	"context"
	"encoding/json/v2"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/pkg/database"
)

type captureApprovalPublisher struct {
	mu     sync.Mutex
	events []event.Event
}

func (p *captureApprovalPublisher) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	p.mu.Lock()
	p.events = append(p.events, ev)
	p.mu.Unlock()
	var res event.PublishResult
	return res, nil
}

func (p *captureApprovalPublisher) Subscribe(string, string) (*event.Subscription, error) {
	return nil, nil
}

func (p *captureApprovalPublisher) reset() {
	p.mu.Lock()
	p.events = nil
	p.mu.Unlock()
}

func (p *captureApprovalPublisher) snapshot() []event.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]event.Event, len(p.events))
	copy(out, p.events)
	return out
}

// TestWave2M14SupersedeAndCancelEmitAdminApprovalWSEvents verifies M14 (Chat side):
//  1. Superseding a pending Chat 4A approval card via a new user message emits chat.approval.updated with origin and state=superseded.
//  2. Canceling a pending Chat 4A approval card via CancelSession emits chat.approval.updated with origin and state=canceled.
func TestWave2M14SupersedeAndCancelEmitAdminApprovalWSEvents(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(channelCatalogCall("m14-1", chID, "react", `{"op":"add","emoji":"one"}`)), nil
			case 2:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Superseded reply.")}, nil
			case 3:
				return toolCallsResponse(channelCatalogCall("m14-2", chID, "react", `{"op":"add","emoji":"two"}`)), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
			}
		}, nil)

		pub := &captureApprovalPublisher{}
		env.f.service.events = pub

		run1 := env.f.send(t, "First turn")
		env.f.wait(t, run1)
		pub.reset()

		run2 := env.f.send(t, "New message superseding card")
		env.f.wait(t, run2)

		assertApprovalEvent := func(label, wantState string) {
			t.Helper()
			for _, ev := range pub.snapshot() {
				if ev.Type != event.ChatApprovalUpdated {
					continue
				}
				if ev.ChatSessionID == "" || ev.ChannelID != "" {
					t.Fatalf("%s: expected admin-only chat event (chatSessionID!=empty, channelID==empty), got %+v", label, ev)
				}
				var payload struct {
					State  string `json:"state"`
					Origin string `json:"origin"`
				}
				if err := json.Unmarshal(ev.Data, &payload); err == nil && payload.State == wantState && payload.Origin != "" {
					return
				}
			}
			t.Fatalf("M14 violation (%s): missing chat.approval.updated event with state=%q and non-empty origin; got %+v", label, wantState, pub.snapshot())
		}
		assertApprovalEvent("supersede", "superseded")

		run3 := env.f.send(t, "Third turn for cancel")
		env.f.wait(t, run3)
		pub.reset()

		canceled, err := env.f.service.CancelSession(ctx, auth.LocalAdmin, env.f.ref)
		if err != nil || !canceled {
			t.Fatalf("CancelSession = (%v, %v), want (true, nil)", canceled, err)
		}
		assertApprovalEvent("cancel", "canceled")
	})
}
