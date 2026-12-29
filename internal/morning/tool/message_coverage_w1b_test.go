package tool

import (
	"context"
	"encoding/json/v2"
	"testing"
	"testing/synctest"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

type slowMaterialSource struct {
	submessageSource
	t0 time.Time
}

func (s *slowMaterialSource) ListMessages(ctx context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	if q.Before == "END" {
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return model.MessagePage{}, ctx.Err()
		}
		return model.MessagePage{
			Items: []model.Message{{
				ChannelID: s.channel.ID,
				SessionID: "room",
				ID:        "m_latest",
				Type:      base.MessageTypeText,
				Content:   "kept before 60s timeout",
				Time:      s.t0.Add(30 * time.Minute),
			}},
			Pagination: base.Pagination{
				HasMoreBefore: true,
				BeforeCursor:  "slow_page",
			},
		}, nil
	}
	timer := time.NewTimer(120 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return model.MessagePage{}, ctx.Err()
	}
	return model.MessagePage{}, nil
}

func TestMessageRead60sToolTimeoutReturnsPartialMessagesAndCoverage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		src := &slowMaterialSource{
			channel: model.Channel{ID: chID, Name: "SlowTG"},
			t0:      t0,
		}
		accounts := &testAccounts{user: auth.Principal{
			Subject:            "key",
			Kind:               auth.APIKey,
			APIKeyID:           "key",
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
		}}
		op := entryByID(t, MessageEntries(accounts, src), "message.read")

		ctx60, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		ctx := WithAccess(ctx60, Access{
			Subject:  "key",
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "room"}},
		})

		in := []byte(`{"channelID":"` + string(chID) + `","sessionID":"room","start":"2026-12-01T10:00:00Z","end":"2026-12-01T11:00:00Z"}`)
		output, err := op.Execute(ctx, agenttool.ResolvedTool{}, in)
		if err != nil {
			t.Fatalf("message.read should return partial material before 60s timeout, got err=%v", err)
		}
		if ctx60.Err() != nil {
			t.Fatalf("parent 60s tool ctx expired before partial return: %v", ctx60.Err())
		}
		var resp struct {
			Status      string               `json:"status"`
			Messages    []model.MessageInput `json:"messages"`
			Limitations []string             `json:"limitations"`
			Coverage    *model.RangeCoverage `json:"coverage"`
		}
		if err := json.Unmarshal([]byte(output), &resp); err != nil {
			t.Fatalf("unmarshal message.read output: %v (%s)", err, output)
		}
		if resp.Status != "read" || len(resp.Messages) != 1 || resp.Messages[0].ID != "m_latest" {
			t.Fatalf("expected retained message m_latest, got %+v", resp)
		}
		if resp.Coverage == nil || resp.Coverage.Complete || resp.Coverage.Reason != "budget_exhausted" || resp.Coverage.ActualStart != t0.Add(30*time.Minute).Format(time.RFC3339Nano) {
			t.Fatalf("expected incomplete coverage with actualStart and reason=budget_exhausted, got %+v", resp.Coverage)
		}
		if len(resp.Limitations) == 0 {
			t.Fatalf("expected non-empty limitations on partial message.read, got %+v", resp)
		}
	})
}
