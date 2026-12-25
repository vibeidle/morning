package task

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestWave5HundredGroupNonMatchFloodAndForegroundPreemption verifies Path 6 under 100-group burst load:
//  1. 100 groups emit a burst of non-matching messages -> ZERO physical not_matched rows in event_executions.
//  2. While background capacity is saturated (MaxConcurrent=2, background slot occupied), a manual foreground
//     analysis Run immediately claims the reserved foreground slot and completes without blocking.
func TestWave5HundredGroupNonMatchFloodAndForegroundPreemption(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "stress-100-ch")
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 2, 4, func(err error) { t.Errorf("engine error: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)

		chans := &probeChannels{}
		svc := New(store, stabilityAccounts{}, chans, eng, wfStore, &recordingPublisher{}, 30)
		runner := &watermarkScriptRunner{}
		svc.SetScriptRunner(runner)
		if err := store.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}

		for i := range 5 {
			if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:         new(fmt.Sprintf("VIP Watcher %d", i)),
				Trigger:      new("message"),
				SessionRules: new([]model.SessionRules{{ChannelID: chID, SessionIDs: []string{fmt.Sprintf("vip_%d", i)}}}),
				Action:       &model.AutomationAction{Kind: "script", Code: "export default () => ({ ok: true })"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		fgRule, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:    new("Foreground Analysis"),
			Trigger: new("manual"),
			Action:  &model.AutomationAction{Kind: "script", Code: "export default () => ({ analysis: true })"},
		})
		if err != nil {
			t.Fatal(err)
		}

		bgEntered := make(chan struct{})
		bgRelease := make(chan struct{})
		blockerCfg, _ := sqltype.ParseJSON([]byte(`{}`))
		blocker, err := eng.StartWithOptions(ctx, execution.Run{MaxParallel: 1, OriginKind: model.RunOriginMessage, Config: blockerCfg}, workflow.StartOptions{Background: true}, func(workCtx context.Context, _ execution.Run, _ *workflow.Flow) (workflow.Outcome, error) {
			close(bgEntered)
			select {
			case <-bgRelease:
			case <-workCtx.Done():
			}
			return workflow.Outcome{Status: "succeeded"}, nil
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-bgEntered
		defer func() {
			close(bgRelease)
			_ = eng.Wait(ctx, blocker.ID)
		}()

		floodStart := time.Now()
		now := sqltype.NormalizeTime(time.Now())
		for g := range 100 {
			for m := range 2 {
				ev := model.EventLog{
					ChannelID: chID,
					SessionID: fmt.Sprintf("noise_group_%03d", g),
					Type:      model.MessageCreated,
					MessageID: fmt.Sprintf("msg_%03d_%d", g, m),
					SenderID:  "member_a",
					Time:      now,
				}
				if err := store.AppendEvent(ctx, &ev); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := svc.scanEvents(ctx); err != nil {
			t.Fatalf("scanEvents on 100-group flood: %v", err)
		}
		floodElapsed := time.Since(floodStart)

		var execRows int64
		if err := h.Read().Model(&model.EventExecution{}).Count(&execRows).Error; err != nil {
			t.Fatal(err)
		}
		if execRows != 0 {
			t.Fatalf("expected ZERO physical event_executions rows after 100-group non-match flood, got %d", execRows)
		}

		fgStart := time.Now()
		fgRun, err := svc.Start(ctx, auth.LocalAdmin, fgRule.ID)
		if err != nil || fgRun.ID == "" {
			t.Fatalf("foreground Start failed while background busy: run=%+v err=%v", fgRun, err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := eng.Wait(waitCtx, fgRun.ID); err != nil {
			t.Fatalf("foreground Run blocked by background work: %v", err)
		}
		fgElapsed := time.Since(fgStart)
		saved, err := wfStore.Run(ctx, fgRun.ID)
		if err != nil || saved.Status != "succeeded" {
			t.Fatalf("expected foreground analysis Run succeeded, got %+v (err=%v)", saved, err)
		}
		t.Logf("100-group flood (200 miss msgs, 0 event_executions rows) elapsed=%v; foreground preemption elapsed=%v", floodElapsed, fgElapsed)
	})
}
