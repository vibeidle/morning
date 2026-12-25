package bot_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	"github.com/vibeidle/morning/internal/morning/service/events"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type recordingSlots struct {
	mu           sync.Mutex
	canceledIDs  []base.TaskID
	activeRunIDs []base.RunID
}

func (r *recordingSlots) CancelBotSlots(ids []base.TaskID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.canceledIDs = append(r.canceledIDs, ids...)
}

func (r *recordingSlots) ActiveRunIDsForAutomations([]base.TaskID) []base.RunID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.activeRunIDs)
}

func (r *recordingSlots) ActiveRunIDsForBot(base.BotID) []base.RunID {
	return nil
}

type staticAccounts struct{}

func (staticAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

func mustEncode(t *testing.T, v any) sqltype.JSON {
	t.Helper()
	raw, err := sqltype.EncodeJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestBotDisableCancelsInFlightRunAndSlots verifies post-commit cancellation of in-flight Runs and debounce slots without deadlock.
func TestBotDisableCancelsInFlightRunAndSlots(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		runStore := workflowdb.New(h)
		if err := runStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, runStore, 4, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()

		slots := &recordingSlots{}
		svc := botservice.New(store, engine, slots, taskservice.ReconcileBotSchedule)

		name := "Support Bot"
		created, err := svc.Create(ctx, model.BotChanges{Name: &name})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if created.Slug != "Support-Bot" || created.SoulPath != "/bots/Support-Bot/SOUL" {
			t.Fatalf("unexpected defaults: %+v", created)
		}

		auto := model.Automation{
			ID:             base.NewTaskID(),
			BotID:          created.ID,
			Subject:        auth.LocalAdmin,
			Name:           "support-auto",
			Trigger:        "manual",
			Events:         sqltype.StringList{},
			SessionRules:   mustEncode(t, []model.SessionRules{}),
			MessageFilters: mustEncode(t, []model.MessageFilter{}),
			Senders:        mustEncode(t, model.SenderSelection{}),
			Action:         mustEncode(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
			Enabled:        true,
			CreatedAt:      sqltype.NormalizeTime(time.Now()),
			UpdatedAt:      sqltype.NormalizeTime(time.Now()),
		}
		if err := store.CreateAutomation(ctx, &auto); err != nil {
			t.Fatal(err)
		}

		started := make(chan struct{})
		runCanceled := make(chan struct{})
		cfgJSON := mustEncode(t, model.RunConfig{Name: "in-flight", Subject: auth.LocalAdmin, BotID: created.ID})
		run, err := engine.ClaimForeground(ctx, func() (execution.Run, error) {
			row, err := store.AdmitImmediate(ctx, model.RunAssignment{
				ID:           base.NewRunID(),
				AutomationID: auto.ID,
				BotID:        string(created.ID),
				Lane:         string(auto.ID),
				Subject:      auth.LocalAdmin,
				OriginKind:   model.RunOriginAPI,
				Config:       cfgJSON,
			}, nil)
			if err != nil {
				return execution.Run{}, err
			}
			return execution.Run{ID: row.ID, AutomationID: string(auto.ID), Config: row.Config, OriginKind: row.OriginKind, MaxParallel: 1}, nil
		}, func(runCtx context.Context, _ execution.Run, _ *workflow.Flow) (workflow.Outcome, error) {
			close(started)
			<-runCtx.Done()
			close(runCanceled)
			return workflow.Outcome{}, errors.ErrCanceled.New("Bot disabled")
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-started

		summary, err := svc.Disable(ctx, created.ID)
		if err != nil {
			t.Fatalf("Disable: %v", err)
		}
		if summary.Bot.Enabled || summary.StopEpoch != 1 || summary.CanceledRuns != 1 {
			t.Fatalf("unexpected disable summary: %+v", summary)
		}
		select {
		case <-runCanceled:
		case <-time.After(3 * time.Second):
			t.Fatal("in-flight run was not canceled by Bot Disable")
		}
		if err := engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		slots.mu.Lock()
		gotSlots := slices.Clone(slots.canceledIDs)
		slots.mu.Unlock()
		if !slices.Contains(gotSlots, auto.ID) {
			t.Fatalf("expected automation %s in canceled slots: %v", auto.ID, gotSlots)
		}
	})
}

// TestProbeP12ExpiredOnceReEnableAndRestartListen verifies Probe P12:
// an enabled once rule expires while its Bot is disabled, Bot is re-enabled (disabling once with scheduleError),
// and a subsequent task.Service.Listen startup succeeds with zero errors.
func TestProbeP12ExpiredOnceReEnableAndRestartListen(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		runStore := workflowdb.New(h)
		if err := runStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, runStore, 4, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()

		svc := botservice.New(store, engine, nil, taskservice.ReconcileBotSchedule)
		name := "P12 Bot"
		bot, err := svc.Create(ctx, model.BotChanges{Name: &name})
		if err != nil {
			t.Fatal(err)
		}

		now := sqltype.NormalizeTime(time.Now())
		pastOnce := now.Add(-10 * time.Minute)
		pastInterval := now.Add(-10 * time.Minute)
		pastCron := now.Add(-10 * time.Minute)

		onceAuto := model.Automation{
			ID:             base.NewTaskID(),
			BotID:          bot.ID,
			Subject:        auth.LocalAdmin,
			Name:           "expired-once",
			Trigger:        "once",
			At:             pastOnce,
			NextRunAt:      pastOnce,
			Events:         sqltype.StringList{},
			SessionRules:   mustEncode(t, []model.SessionRules{}),
			MessageFilters: mustEncode(t, []model.MessageFilter{}),
			Senders:        mustEncode(t, model.SenderSelection{}),
			Action:         mustEncode(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		intervalAuto := model.Automation{
			ID:             base.NewTaskID(),
			BotID:          bot.ID,
			Subject:        auth.LocalAdmin,
			Name:           "expired-interval",
			Trigger:        "interval",
			EverySeconds:   60,
			NextRunAt:      pastInterval,
			Events:         sqltype.StringList{},
			SessionRules:   mustEncode(t, []model.SessionRules{}),
			MessageFilters: mustEncode(t, []model.MessageFilter{}),
			Senders:        mustEncode(t, model.SenderSelection{}),
			Action:         mustEncode(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		cronAuto := model.Automation{
			ID:             base.NewTaskID(),
			BotID:          bot.ID,
			Subject:        auth.LocalAdmin,
			Name:           "expired-cron",
			Trigger:        "cron",
			Cron:           "*/5 * * * *",
			NextRunAt:      pastCron,
			Events:         sqltype.StringList{},
			SessionRules:   mustEncode(t, []model.SessionRules{}),
			MessageFilters: mustEncode(t, []model.MessageFilter{}),
			Senders:        mustEncode(t, model.SenderSelection{}),
			Action:         mustEncode(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		for i := range []model.Automation{onceAuto, intervalAuto, cronAuto} {
			row := []model.Automation{onceAuto, intervalAuto, cronAuto}[i]
			if err := store.CreateAutomation(ctx, &row); err != nil {
				t.Fatal(err)
			}
		}

		if _, err := svc.Disable(ctx, bot.ID); err != nil {
			t.Fatalf("Disable: %v", err)
		}
		enabled, err := svc.Enable(ctx, bot.ID)
		if err != nil {
			t.Fatalf("Enable: %v", err)
		}
		if !enabled.Bot.Enabled || enabled.ExpiredOnceSchedules != 1 {
			t.Fatalf("unexpected enable summary: %+v", enabled)
		}

		gotOnce, err := store.Automation(ctx, onceAuto.ID)
		if err != nil {
			t.Fatal(err)
		}
		wantErr := "Expired while Bot was disabled; no catch-up run was started"
		if gotOnce.Enabled || !gotOnce.NextRunAt.IsZero() || gotOnce.ScheduleError != wantErr {
			t.Fatalf("expired once after enable = {enabled:%v next:%v err:%q}, want {false zero %q}",
				gotOnce.Enabled, gotOnce.NextRunAt, gotOnce.ScheduleError, wantErr)
		}

		gotInterval, err := store.Automation(ctx, intervalAuto.ID)
		if err != nil || !gotInterval.Enabled || !gotInterval.NextRunAt.After(now) {
			t.Fatalf("interval not advanced to future: %+v %v", gotInterval, err)
		}
		gotCron, err := store.Automation(ctx, cronAuto.ID)
		if err != nil || !gotCron.Enabled || !gotCron.NextRunAt.After(now) {
			t.Fatalf("cron not advanced to future: %+v %v", gotCron, err)
		}

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		tasks := taskservice.New(store, staticAccounts{}, nil, engine, runStore, hub, 0)
		defer tasks.Close()
		if err := tasks.Listen(ctx, hub); err != nil {
			t.Fatalf("P12 restart Listen failed: %v", err)
		}
	})
}

func TestBotCreateWithSoulWritesSuffixlessNodeAndRenameKeepsDir(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		svc := botservice.New(store, nil, nil, nil)
		svc.SetWorkspace(ws)

		name := "客户支持"
		soul := "# 客户支持\n\n保持耐心与准确。"
		created, err := svc.Create(ctx, model.BotChanges{Name: &name, Soul: &soul})
		if err != nil {
			t.Fatalf("Create with soul: %v", err)
		}
		if created.Slug != "客户支持" || created.SoulPath != "/bots/客户支持/SOUL" {
			t.Fatalf("created = %+v, want slug=客户支持 soulPath=/bots/客户支持/SOUL", created)
		}

		var gotNode model.WorkspaceNode
		if err := store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
			var err error
			gotNode, err = w.Node(model.WorkspaceTarget{Path: "/bots/客户支持/SOUL"})
			return err
		}); err != nil {
			t.Fatalf("read suffixless SOUL node: %v", err)
		}
		if gotNode.Name != "SOUL" || gotNode.Content != soul {
			t.Fatalf("SOUL node = {name:%q content:%q}, want name=SOUL", gotNode.Name, gotNode.Content)
		}

		renamedName := "VIP 售后"
		updated, err := svc.Update(ctx, created.ID, model.BotChanges{Name: &renamedName})
		if err != nil {
			t.Fatalf("Update name: %v", err)
		}
		if updated.Name != renamedName || updated.Slug != "客户支持" || updated.SoulPath != "/bots/客户支持/SOUL" {
			t.Fatalf("rename drifted dir/soulPath: %+v", updated)
		}
		existsOld, err := store.WorkspacePathExists(ctx, "/bots/客户支持/SOUL")
		if err != nil || !existsOld {
			t.Fatalf("original SOUL node missing after rename: exists=%v err=%v", existsOld, err)
		}
	})
}

type gatedWorkspaceWriter struct {
	inner   botservice.WorkspaceWriter
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (g *gatedWorkspaceWriter) WriteFile(ctx context.Context, in model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error) {
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
	return g.inner.WriteFile(ctx, in)
}

func TestBotCreateConcurrentCollisionDoesNotLeakSoul(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		gated := &gatedWorkspaceWriter{
			inner:   ws,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		svc := botservice.New(store, nil, nil, nil)
		svc.SetWorkspace(gated)

		const prefix = "华东区域客户服务团队企业级业务支持专员一组"
		nameA := prefix + "-A1"
		soulA := "A1 persona only"
		nameB := prefix + "-B2"

		type createOutcome struct {
			bot model.Bot
			err error
		}
		doneA := make(chan createOutcome, 1)
		go func() {
			b, err := svc.Create(ctx, model.BotChanges{Name: &nameA, Soul: &soulA})
			doneA <- createOutcome{bot: b, err: err}
		}()

		select {
		case <-gated.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Bot A WriteFile gate")
		}

		botB, errB := svc.Create(ctx, model.BotChanges{Name: &nameB})
		close(gated.release)
		resA := <-doneA

		if resA.err != nil {
			t.Fatalf("Create Bot A failed: %v", resA.err)
		}
		if errB != nil {
			t.Fatalf("Create Bot B failed: %v", errB)
		}
		if resA.bot.Slug == botB.Slug || resA.bot.SoulPath == botB.SoulPath {
			t.Fatalf("concurrent Bots collided: A=%+v B=%+v", resA.bot, botB)
		}

		var nodeA model.WorkspaceNode
		if err := store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
			var err error
			nodeA, err = w.Node(model.WorkspaceTarget{Path: resA.bot.SoulPath})
			return err
		}); err != nil {
			t.Fatalf("expected Bot A SOUL at %q: %v", resA.bot.SoulPath, err)
		}
		if nodeA.Content != soulA {
			t.Fatalf("Bot A SOUL content = %q, want %q", nodeA.Content, soulA)
		}

		existsB, err := store.WorkspacePathExists(ctx, botB.SoulPath)
		if err != nil {
			t.Fatalf("WorkspacePathExists(%q): %v", botB.SoulPath, err)
		}
		if existsB {
			t.Fatalf("Bot B without soul unexpectedly has SOUL node at %q", botB.SoulPath)
		}
	})
}

func TestBotCreateHidesUncommittedBotDuringSoulWriteAndCustomConflict(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		gated1 := &gatedWorkspaceWriter{
			inner:   ws,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		svc := botservice.New(store, nil, nil, nil)
		svc.SetWorkspace(gated1)

		const prefix = "华南区域客户服务团队企业级业务支持专员一组"
		nameA := prefix + "-A1"
		soulA := "A1 persona only"
		nameB := prefix + "-B2"

		type createOutcome struct {
			bot model.Bot
			err error
		}
		doneA := make(chan createOutcome, 1)
		go func() {
			b, err := svc.Create(ctx, model.BotChanges{Name: &nameA, Soul: &soulA})
			doneA <- createOutcome{bot: b, err: err}
		}()

		select {
		case <-gated1.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Bot A WriteFile gate")
		}

		listedBeforeA, err := svc.List(ctx, nil)
		if err != nil {
			close(gated1.release)
			<-doneA
			t.Fatalf("List while A paused: %v", err)
		}
		if len(listedBeforeA) != 0 {
			close(gated1.release)
			<-doneA
			t.Fatalf("uncommitted Bot A exposed in List before SOUL write completed: %+v", listedBeforeA)
		}

		botB, errB := svc.Create(ctx, model.BotChanges{Name: &nameB})
		if errB != nil {
			close(gated1.release)
			<-doneA
			t.Fatalf("Create Bot B while A paused: %v", errB)
		}
		wantSlugB := string([]rune(prefix)[:20]) + "-2"
		if botB.Slug != wantSlugB {
			close(gated1.release)
			<-doneA
			t.Fatalf("Bot B slug = %q, want %q", botB.Slug, wantSlugB)
		}
		existsB, err := store.WorkspacePathExists(ctx, botB.SoulPath)
		if err != nil || existsB {
			close(gated1.release)
			<-doneA
			t.Fatalf("Bot B soulPath %q should not exist: exists=%v err=%v", botB.SoulPath, existsB, err)
		}

		close(gated1.release)
		resA := <-doneA
		if resA.err != nil {
			t.Fatalf("Create Bot A failed: %v", resA.err)
		}
		if resA.bot.Slug != prefix || resA.bot.SoulPath != "/bots/"+prefix+"/SOUL" {
			t.Fatalf("Bot A = %+v, want slug=%q", resA.bot, prefix)
		}
		var nodeA model.WorkspaceNode
		if err := store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
			var err error
			nodeA, err = w.Node(model.WorkspaceTarget{Path: resA.bot.SoulPath})
			return err
		}); err != nil || nodeA.Content != soulA {
			t.Fatalf("Bot A SOUL read = %q err=%v, want %q", nodeA.Content, err, soulA)
		}
		existsBAfter, err := store.WorkspacePathExists(ctx, botB.SoulPath)
		if err != nil || existsBAfter {
			t.Fatalf("Bot B soulPath %q exists after A completed: exists=%v err=%v", botB.SoulPath, existsBAfter, err)
		}

		const customPath = "/custom/vault/support-soul.md"
		const originalContent = "original"
		seedRes, err := ws.WriteFile(ctx, model.WorkspaceFileWrite{
			Path:        customPath,
			Kind:        "document",
			Content:     originalContent,
			IfNoneMatch: "*",
		})
		if err != nil || seedRes.Committed == nil || !*seedRes.Committed {
			t.Fatalf("seed custom SOUL failed: res=%+v err=%v", seedRes, err)
		}

		gated2 := &gatedWorkspaceWriter{
			inner:   ws,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		svc.SetWorkspace(gated2)
		customName := "Custom Path Bot"
		newSoul := "overwrite attempt"
		customPathVal := customPath

		doneC := make(chan createOutcome, 1)
		go func() {
			b, err := svc.Create(ctx, model.BotChanges{Name: &customName, Soul: &newSoul, SoulPath: &customPathVal})
			doneC <- createOutcome{bot: b, err: err}
		}()

		select {
		case <-gated2.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for custom SOUL WriteFile gate")
		}

		listedDuringCustom, err := svc.List(ctx, nil)
		if err != nil {
			close(gated2.release)
			<-doneC
			t.Fatalf("List during custom SOUL write: %v", err)
		}
		for _, row := range listedDuringCustom {
			if row.Name == customName || row.SoulPath == customPath {
				close(gated2.release)
				<-doneC
				t.Fatalf("uncommitted custom-path Bot exposed in List: %+v", row)
			}
		}

		close(gated2.release)
		resC := <-doneC
		if resC.err == nil {
			t.Fatal("expected key_conflict error for existing custom soulPath")
		}
		listedAfterCustom, err := svc.List(ctx, nil)
		if err != nil {
			t.Fatalf("List after custom conflict: %v", err)
		}
		for _, row := range listedAfterCustom {
			if row.Name == customName || row.SoulPath == customPath {
				t.Fatalf("failed custom-path Bot remained in List: %+v", row)
			}
		}
		var keptNode model.WorkspaceNode
		if err := store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
			var err error
			keptNode, err = w.Node(model.WorkspaceTarget{Path: customPath})
			return err
		}); err != nil || keptNode.Content != originalContent {
			t.Fatalf("custom SOUL node = %q err=%v, want preserved %q", keptNode.Content, err, originalContent)
		}
	})
}

type queryGateKey struct{}

func TestBotCreateQueryInterleaveDoesNotLeakSoul(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		svc := botservice.New(store, nil, nil, nil)
		svc.SetWorkspace(ws)

		var once sync.Once
		entered := make(chan struct{})
		release := make(chan struct{})
		const cbName = "test:bot_create_query_interleave"
		if err := h.Read().Callback().Query().After("gorm:after_query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "bots" || tx.Statement.Context == nil {
				return
			}
			if tx.Statement.Context.Value(queryGateKey{}) == nil {
				return
			}
			once.Do(func() {
				close(entered)
				<-release
			})
		}); err != nil {
			t.Fatalf("register gorm query callback: %v", err)
		}
		defer func() { _ = h.Read().Callback().Query().Remove(cbName) }()

		const prefix = "华东区域客户服务团队企业级业务支持专员一组"
		nameA := prefix + "-A1"
		soulA := "A1 persona only"
		nameB := prefix + "-B2"

		type createOutcome struct {
			bot model.Bot
			err error
		}
		ctxA := context.WithValue(ctx, queryGateKey{}, true)
		doneA := make(chan createOutcome, 1)
		go func() {
			b, err := svc.Create(ctxA, model.BotChanges{Name: &nameA, Soul: &soulA})
			doneA <- createOutcome{bot: b, err: err}
		}()

		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Bot A bots-table query gate")
		}

		botB, errB := svc.Create(ctx, model.BotChanges{Name: &nameB})
		close(release)
		resA := <-doneA

		if errB != nil {
			t.Fatalf("Create Bot B failed: %v", errB)
		}
		if resA.err != nil {
			t.Fatalf("Create Bot A failed: %v", resA.err)
		}
		if resA.bot.Slug == botB.Slug || resA.bot.SoulPath == botB.SoulPath {
			t.Fatalf("concurrent Bots collided: A=%+v B=%+v", resA.bot, botB)
		}

		existsB, err := store.WorkspacePathExists(ctx, botB.SoulPath)
		if err != nil {
			t.Fatalf("WorkspacePathExists(%q): %v", botB.SoulPath, err)
		}
		if existsB {
			t.Fatalf("Bot B without soul unexpectedly has SOUL node at %q", botB.SoulPath)
		}

		var nodeA model.WorkspaceNode
		if err := store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
			var err error
			nodeA, err = w.Node(model.WorkspaceTarget{Path: resA.bot.SoulPath})
			return err
		}); err != nil || nodeA.Content != soulA {
			t.Fatalf("Bot A SOUL at %q = %q err=%v, want %q", resA.bot.SoulPath, nodeA.Content, err, soulA)
		}
	})
}
