package task

import (
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPreviewHistoryFullCoverageAndReadOnlyInvariants(t *testing.T) {
	t.Parallel()

	t.Run("scans >200 events without 200 cap, computes baseline/proposed/overlap/directUnresolved, zero writes and zero RPCs", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			ch, err := store.EnsureChannel(ctx, "test", "Ops Support Channel")
			if err != nil {
				t.Fatal(err)
			}

			chans := &filterTestChannels{sessionDecl: true}
			targets := model.NewSessionTargets()
			epoch, seq := targets.BeginObservation(ch.ID)
			targets.Observe(ch.ID, "grp-a", "g_a", "", true, epoch, seq)
			epoch2, seq2 := targets.BeginObservation(ch.ID)
			targets.Observe(ch.ID, "grp-b", "g_b", "", true, epoch2, seq2)
			epoch3, seq3 := targets.BeginObservation(ch.ID)
			targets.Observe(ch.ID, "dm-known", "", "c_1", true, epoch3, seq3)

			svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			svc.SetSessionTargets(targets)

			now := time.Now().UTC().Truncate(time.Second)
			var evs []*model.EventLog
			idx := 0
			addEv := func(sessionID, sessionName, senderID, senderName string, mention bool) {
				idx++
				ts := now.Add(-time.Duration(300-idx) * time.Minute)
				evs = append(evs, &model.EventLog{
					ChannelID:     ch.ID,
					Type:          model.MessageCreated,
					SessionID:     sessionID,
					SessionName:   sessionName,
					MessageID:     fmt.Sprintf("msg_%03d", idx),
					SenderID:      senderID,
					SenderName:    senderName,
					IsMentionSelf: mention,
					Time:          ts,
					AdmittedAt:    ts,
				})
			}
			for range 5 {
				addEv("grp-a", "Group A", "u1", "Alice", true)
			}
			for range 10 {
				addEv("grp-a", "Group A", "u2", "Bob", false)
			}
			for range 20 {
				addEv("grp-b", "Group B", "u3", "Charlie", false)
			}
			for range 3 {
				addEv("dm-known", "Alice DM", "u1", "Alice", false)
			}
			addEv("sess-unknown", "Unknown Session", "u4", "Dave", true)
			for range 3 {
				addEv("sess-unknown", "Unknown Session", "u4", "Dave", false)
			}
			for range 218 {
				addEv("grp-noise", "Noise Group", "u9", "Noise", false)
			}
			if err := store.AppendEventBatch(ctx, evs); err != nil {
				t.Fatal(err)
			}

			r1, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new("R1 Triage"),
				Trigger:        new("message"),
				SessionRules:   &[]model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"grp-a"}}},
				MessageFilters: &[]model.MessageFilter{{MentionSelf: true}},
				Action:         &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			})
			if err != nil {
				t.Fatal(err)
			}
			r2, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("R2 Digest"),
				Trigger:      new("message"),
				SessionRules: &[]model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"grp-b"}}},
				Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			})
			if err != nil {
				t.Fatal(err)
			}

			var dbWrites int
			cbName := "test:preview_history_zero_writes"
			countW := func(_ *gorm.DB) { dbWrites++ }
			_ = h.Write().Callback().Create().Before("gorm:create").Register(cbName, countW)
			_ = h.Write().Callback().Update().Before("gorm:update").Register(cbName, countW)
			_ = h.Write().Callback().Delete().Before("gorm:delete").Register(cbName, countW)
			t.Cleanup(func() {
				_ = h.Write().Callback().Create().Remove(cbName)
				_ = h.Write().Callback().Update().Remove(cbName)
				_ = h.Write().Callback().Delete().Remove(cbName)
			})

			res, err := svc.PreviewHistory(ctx, auth.LocalAdmin, model.AutomationHistoryPreviewInput{
				AutomationID:   r1.ID,
				Trigger:        "message",
				SessionRules:   []model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"grp-a", "grp-b"}}},
				MessageFilters: []model.MessageFilter{},
				LookbackHours:  168,
				ScanLimit:      500,
			})
			if err != nil {
				t.Fatal(err)
			}
			if res.ScannedCount != 260 || res.Truncated {
				t.Fatalf("ScannedCount=%d Truncated=%v, want 260 and false", res.ScannedCount, res.Truncated)
			}
			if res.Counts.Baseline != 5 || res.Counts.Proposed != 35 || res.Counts.Added != 30 || res.Counts.Removed != 0 || res.Counts.Unchanged != 5 || res.Counts.Overlapped != 20 {
				t.Fatalf("Counts = %+v, want baseline=5 proposed=35 added=30 removed=0 unchanged=5 overlapped=20", res.Counts)
			}
			if res.OldestTime == nil || res.NewestTime == nil || !res.OldestTime.Before(*res.NewestTime) {
				t.Fatalf("expected valid OldestTime < NewestTime, got %v .. %v", res.OldestTime, res.NewestTime)
			}
			if len(res.BySession) != 2 || res.BySession[0].SessionID != "grp-b" || res.BySession[0].Added != 20 || res.BySession[0].ChannelName != ch.Name {
				t.Fatalf("BySession = %+v, want grp-b (+20) first", res.BySession)
			}
			if len(res.Samples.Added) != 20 || len(res.Samples.Overlapped) != 20 {
				t.Fatalf("Samples lens added=%d overlapped=%d, want 20/20", len(res.Samples.Added), len(res.Samples.Overlapped))
			}
			s0 := res.Samples.Overlapped[0]
			if s0.Sequence == 0 || s0.EventID == "" || s0.MessageID == "" || s0.ChannelName != ch.Name || s0.SessionName != "Group B" || s0.SenderName != "Charlie" {
				t.Fatalf("sample metadata incomplete: %+v", s0)
			}
			if len(s0.OverlappingAutomations) != 1 || s0.OverlappingAutomations[0].ID != r2.ID || s0.OverlappingAutomations[0].Name != "R2 Digest" {
				t.Fatalf("sample overlappingAutomations = %+v, want [%s]", s0.OverlappingAutomations, r2.ID)
			}

			truncRes, err := svc.PreviewHistory(ctx, auth.LocalAdmin, model.AutomationHistoryPreviewInput{
				Trigger:      "message",
				SessionRules: []model.SessionRules{{ChannelID: ch.ID}},
				ScanLimit:    100,
			})
			if err != nil {
				t.Fatal(err)
			}
			if truncRes.ScannedCount != 100 || !truncRes.Truncated {
				t.Fatalf("truncRes ScannedCount=%d Truncated=%v, want 100 and true", truncRes.ScannedCount, truncRes.Truncated)
			}

			directRes, err := svc.PreviewHistory(ctx, auth.LocalAdmin, model.AutomationHistoryPreviewInput{
				Trigger:      "message",
				SessionRules: []model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"dm-known", "sess-unknown"}}},
				MessageFilters: []model.MessageFilter{
					{DirectOnly: true},
					{MentionSelf: true},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if directRes.Counts.Proposed != 4 || directRes.DirectUnresolvedCount != 3 {
				t.Fatalf("directRes proposed=%d directUnresolved=%d, want 4 and 3", directRes.Counts.Proposed, directRes.DirectUnresolvedCount)
			}

			if dbWrites != 0 {
				t.Fatalf("PreviewHistory performed %d DB writes, want 0", dbWrites)
			}
			if chans.getMessageCnt.Load() != 0 || chans.getSessionCnt.Load() != 0 {
				t.Fatalf("PreviewHistory issued RPCs: GetMessage=%d GetSessionReadOnly=%d, want 0/0", chans.getMessageCnt.Load(), chans.getSessionCnt.Load())
			}
		})
	})

	t.Run("M4 boundaries: create mode, disabled rule edit diff, disabled bot, plugin-managed ErrPermissionDenied, directUnresolvedCount exactness", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			ch, err := store.EnsureChannel(ctx, "test", "preview-m4")
			if err != nil {
				t.Fatal(err)
			}
			bot := &model.Bot{ID: base.NewBotID(), Name: "Disabled Bot", Enabled: false}
			if err := store.CreateBot(ctx, bot); err != nil {
				t.Fatal(err)
			}
			if _, err := store.UpdateBot(ctx, bot.ID, map[string]any{"enabled": false}); err != nil {
				t.Fatal(err)
			}

			targets := model.NewSessionTargets()
			epoch, seq := targets.BeginObservation(ch.ID)
			targets.Observe(ch.ID, "dm-1", "", "c1", true, epoch, seq)

			chans := &filterTestChannels{sessionDecl: true}
			svc := windowFixture(t, h, store, chans, nil, &recordingPublisher{})
			svc.SetSessionTargets(targets)

			now := time.Now().UTC().Truncate(time.Second)
			evs := []*model.EventLog{
				{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "dm-1", SessionName: "DM 1", MessageID: "m1", SenderID: "u1", Time: now.Add(-5 * time.Minute), AdmittedAt: now.Add(-5 * time.Minute)},
				{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "unk-1", SessionName: "Unknown 1", MessageID: "m2", SenderID: "u2", IsMentionSelf: true, Time: now.Add(-4 * time.Minute), AdmittedAt: now.Add(-4 * time.Minute)},
				{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "unk-1", SessionName: "Unknown 1", MessageID: "m3", SenderID: "u2", IsMentionSelf: false, Time: now.Add(-3 * time.Minute), AdmittedAt: now.Add(-3 * time.Minute)},
				{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "unk-1", SessionName: "Unknown 1", MessageID: "m4", SenderID: "u2", IsMentionSelf: false, Time: now.Add(-2 * time.Minute), AdmittedAt: now.Add(-2 * time.Minute)},
				{ChannelID: ch.ID, Type: model.MessageCreated, SessionID: "out-of-scope", SessionName: "Out", MessageID: "m5", SenderID: "u3", Time: now.Add(-1 * time.Minute), AdmittedAt: now.Add(-1 * time.Minute)},
			}
			if err := store.AppendEventBatch(ctx, evs); err != nil {
				t.Fatal(err)
			}

			createRes, err := svc.PreviewHistory(ctx, auth.LocalAdmin, model.AutomationHistoryPreviewInput{
				BotID:        bot.ID,
				Trigger:      "message",
				SessionRules: []model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"dm-1", "unk-1"}}},
				MessageFilters: []model.MessageFilter{
					{DirectOnly: true, Contains: []string{"refund"}},
					{MentionSelf: true, Contains: []string{"refund"}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !createRes.BotDisabled || !createRes.HasContentFilters || !createRes.EvaluatedAsEnabled {
				t.Fatalf("unexpected flags: %+v", createRes)
			}
			if createRes.Counts.Baseline != 0 || createRes.Counts.Proposed != 2 || createRes.Counts.Added != 2 || createRes.DirectUnresolvedCount != 2 {
				t.Fatalf("createRes counts=%+v directUnresolved=%d, want proposed=2 added=2 directUnresolved=2", createRes.Counts, createRes.DirectUnresolvedCount)
			}

			disabledRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("Disabled Rule"),
				Trigger:      new("message"),
				Enabled:      new(false),
				SessionRules: &[]model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"dm-1"}}},
				Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			})
			if err != nil {
				t.Fatal(err)
			}
			editRes, err := svc.PreviewHistory(ctx, auth.LocalAdmin, model.AutomationHistoryPreviewInput{
				AutomationID: disabledRule.ID,
				Trigger:      "message",
				SessionRules: []model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"dm-1", "unk-1"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if editRes.BaselineEnabled {
				t.Fatal("expected BaselineEnabled=false for disabled rule")
			}
			if editRes.Counts.Baseline != 1 || editRes.Counts.Proposed != 4 || editRes.Counts.Added != 3 || editRes.Counts.Unchanged != 1 {
				t.Fatalf("disabled rule edit diff counts = %+v, want baseline=1 proposed=4 added=3 unchanged=1", editRes.Counts)
			}

			pluginRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new("Plugin Managed"),
				Trigger:      new("message"),
				SessionRules: &[]model.SessionRules{{ChannelID: ch.ID}},
				Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateAutomation(ctx, pluginRule.ID, map[string]any{"owner_plugin": "demo-plugin"}); err != nil {
				t.Fatal(err)
			}
			_, err = svc.PreviewHistory(ctx, auth.LocalAdmin, model.AutomationHistoryPreviewInput{
				AutomationID: pluginRule.ID,
				Trigger:      "message",
				SessionRules: []model.SessionRules{{ChannelID: ch.ID}},
			})
			if !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("plugin-managed preview err = %v, want ErrPermissionDenied", err)
			}

			if chans.getMessageCnt.Load() != 0 || chans.getSessionCnt.Load() != 0 {
				t.Fatalf("PreviewHistory issued RPCs: GetMessage=%d GetSessionReadOnly=%d", chans.getMessageCnt.Load(), chans.getSessionCnt.Load())
			}
		})
	})
}
