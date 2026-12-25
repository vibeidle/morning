package task

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

type directorylessSource struct {
	admissionSource
}

func (directorylessSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "custom-pipe", AccountID: "no-directory", SelfID: "user"}, nil
}

func (directorylessSource) ToolNames() []string {
	return []string{
		channelclient.ToolSessionList,
		channelclient.ToolSessionGet,
		channelclient.ToolMessageList,
		channelclient.ToolMessageGet,
	}
}

func (s directorylessSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.admissionSource.ServeHTTP(w, r)
}

func countIdentityRows(t *testing.T, handle *database.Handle, chID base.ChannelID, sourceID string) int64 {
	t.Helper()
	var n int64
	if err := handle.Read().Model(&model.Identity{}).Where("channel_id = ? AND source_id = ?", chID, sourceID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAdmissionPureInMemoryMatchingZeroLazyMinting(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

		socialMsgs := []channelclient.MessageResp{
			{ID: "casual-1", SessionID: "casual", SenderID: "bystander", SenderName: "Bystander", Type: "text", Content: "chatter", Time: t0},
			{ID: "vip-ban", SessionID: "vip", SenderID: "org/banned", SenderName: "Banned", Type: "text", Content: "blocked", Time: t0.Add(time.Minute)},
			{ID: "vip-new", SessionID: "vip", SenderID: "newcomer", SenderName: "Newcomer", Type: "text", Content: "hello vip", Time: t0.Add(2 * time.Minute)},
			{ID: "vip-self", SessionID: "vip", SenderID: "self", SenderName: "Me", Type: "text", Content: "my note", Time: t0.Add(3 * time.Minute)},
		}
		social := newMessageDelivery(t, store, socialMsgs...)

		bannedDenyURI := strings.ReplaceAll(uri.FormatIdentityURI(string(social.id), model.IdentityKindGroup, "org/banned"), "%2F", "%2f")

		service := windowFixture(t, handle, store, social.channels, nil, nil)
		vipRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Action:       testFunctionAction(),
			Name:         new("VIP Deny-Only"),
			Trigger:      new("message"),
			SessionRules: new([]model.SessionRules{{ChannelID: social.id, SessionIDs: []string{"vip"}}}),
			Senders:      &model.SenderSelection{Deny: []string{bannedDenyURI}},
		})
		if err != nil {
			t.Fatal(err)
		}
		selfRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Action:       testFunctionAction(),
			Name:         new("VIP Self-Only"),
			Trigger:      new("message"),
			SessionRules: new([]model.SessionRules{{ChannelID: social.id, SessionIDs: []string{"vip"}, Self: "only"}}),
		})
		if err != nil {
			t.Fatal(err)
		}
		social.listen(t, service)

		waitByAutomation := func(d messageDelivery, seq int64, autoID base.TaskID, want string) model.EventExecution {
			t.Helper()
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				rows, err := d.outcomes(ctx, seq)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if (row.AutomationID == autoID || (want == "not_recorded" && row.AutomationID == "")) && row.Status == want {
						return row
					}
				}
				time.Sleep(5 * time.Millisecond)
			}
			rows, _ := d.outcomes(ctx, seq)
			t.Fatalf("sequence %d automation %s did not reach %q; rows=%+v", seq, autoID, want, rows)
			return model.EventExecution{}
		}

		seqCasual := social.deliver(t, socialMsgs[0])
		waitByAutomation(social, seqCasual, vipRule.ID, "not_recorded")
		waitByAutomation(social, seqCasual, selfRule.ID, "not_recorded")
		if n := countIdentityRows(t, handle, social.id, "bystander"); n != 0 {
			t.Fatalf("casual group bystander lazily minted %d identity rows", n)
		}

		seqBan := social.deliver(t, socialMsgs[1])
		waitByAutomation(social, seqBan, vipRule.ID, "not_recorded")
		if n := countIdentityRows(t, handle, social.id, "org/banned"); n != 0 {
			t.Fatalf("denied sender lazily minted %d identity rows", n)
		}

		seqNew := social.deliver(t, socialMsgs[2])
		waitByAutomation(social, seqNew, vipRule.ID, "succeeded")
		if n := countIdentityRows(t, handle, social.id, "newcomer"); n != 0 {
			t.Fatalf("matched VIP newcomer must NOT lazily mint into identities, got %d rows", n)
		}
		vipRuns := messageRuns(t, service, vipRule.ID)
		if len(vipRuns) != 1 {
			t.Fatalf("expected 1 VIP run, got %d", len(vipRuns))
		}
		wantNewcomerURI := uri.FormatIdentityURI(string(social.id), model.IdentityKindContact, "newcomer")
		vipCfg := runConfig(t, service, vipRuns[0])
		if vipCfg.Invocation == nil || vipCfg.Invocation.Sender == nil || vipCfg.Invocation.Sender.IdentityURI != wantNewcomerURI {
			t.Fatalf("expected newcomer identityURI %q in invocation sender, got %+v", wantNewcomerURI, vipCfg.Invocation)
		}

		seqSelf := social.deliver(t, socialMsgs[3])
		waitByAutomation(social, seqSelf, selfRule.ID, "succeeded")
		if n := countIdentityRows(t, handle, social.id, "self"); n != 0 {
			t.Fatalf("self message lazily minted %d identity rows", n)
		}
		selfRuns := messageRuns(t, service, selfRule.ID)
		if len(selfRuns) != 1 {
			t.Fatalf("expected 1 self run, got %d", len(selfRuns))
		}
		selfCfg := runConfig(t, service, selfRuns[0])
		if selfCfg.Invocation == nil || selfCfg.Invocation.Sender == nil || selfCfg.Invocation.Sender.IdentityURI != "" {
			t.Fatalf("expected empty sender.identityURI for self, got %+v", selfCfg.Invocation)
		}
		senderJSON, err := json.Marshal(selfCfg.Invocation.Sender)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(senderJSON), "identityURI") {
			t.Fatalf("empty InvocationSender.IdentityURI should be omitted in JSON: %s", senderJSON)
		}
	})
}

func TestAdmissionSkipsIdentityForDirectorylessChannel(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
		msg := channelclient.MessageResp{
			ID: "agent-1", SessionID: "workspace-1", SenderID: "assistant", SenderName: "Assistant", Type: "text", Content: "done", Time: t0,
		}
		agentDel := newDelivery(t, store, directorylessSource{admissionSource{messages: []channelclient.MessageResp{msg}}})
		service := windowFixture(t, handle, store, agentDel.channels, nil, nil)
		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Action:       testFunctionAction(),
			Name:         new("Directoryless Agent Channel"),
			Trigger:      new("message"),
			SessionRules: new([]model.SessionRules{{ChannelID: agentDel.id, SessionIDs: []string{"workspace-1"}}}),
		})
		if err != nil {
			t.Fatal(err)
		}
		agentDel.listen(t, service)

		seq := agentDel.deliver(t, msg)
		agentDel.waitOutcome(t, seq, "succeeded")
		if n := countIdentityRows(t, handle, agentDel.id, "assistant"); n != 0 {
			t.Fatalf("directoryless channel minted %d identity rows for assistant", n)
		}
		runs := messageRuns(t, service, rule.ID)
		if len(runs) != 1 {
			t.Fatalf("expected 1 run, got %d", len(runs))
		}
		cfg := runConfig(t, service, runs[0])
		if cfg.Invocation == nil || cfg.Invocation.Sender == nil || cfg.Invocation.Sender.IdentityURI != "" || cfg.Invocation.Sender.SourceID != "assistant" {
			t.Fatalf("unexpected directoryless invocation sender: %+v", cfg.Invocation)
		}
	})
}
