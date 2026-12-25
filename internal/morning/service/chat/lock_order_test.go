package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type barrierChatResources struct {
	*ai.Service
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (r *barrierChatResources) ValidateModelRef(ctx context.Context, ref, reasoning string, needs llm.Requirements) error {
	if r.armed.CompareAndSwap(true, false) {
		close(r.entered)
		<-r.release
	}
	return r.Service.ValidateModelRef(ctx, ref, reasoning, needs)
}

func openProdSQLiteForChatLockOrder(t *testing.T) (*db.Store, *database.Handle) {
	t.Helper()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "morning.db")
	cfg.SQLite.Reader = database.PoolConfig{MaxOpen: 4, MaxIdle: 2}
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	store := db.New(h)
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return store, h
}

func enqueueChatConfigPendingAction(t *testing.T, cat *morningtool.Catalog, rawArgs string) base.PendingActionID {
	t.Helper()
	runID := base.NewRunID()
	autoID := base.NewTaskID()
	bgCtx := morningtool.WithAccess(t.Context(), morningtool.Access{
		Subject:      auth.LocalAdmin,
		Management:   true,
		ExecutionID:  string(runID),
		RunID:        runID,
		AutomationID: autoID,
	})
	bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
		RunID:          runID,
		AutomationID:   autoID,
		PermissionMode: model.ChatPermissionStandard,
		IsBackground:   true,
	})
	out, err := cat.Call(bgCtx, "chat.config", "", jsontext.Value(rawArgs))
	if err != nil {
		t.Fatalf("enqueue chat.config: %v", err)
	}
	var enq struct {
		ActionID base.PendingActionID `json:"action_id"`
	}
	if err := json.Unmarshal([]byte(out), &enq); err != nil || enq.ActionID == "" {
		t.Fatalf("unexpected enqueue output %s", out)
	}
	return enq.ActionID
}

// TestChatConfigAtomicApprovalConcurrentProviderUpdateNoDeadlock verifies M8:
// while an atomic chat.config approval holds SQLite's single writer connection and calls ValidateModelRef,
// a concurrent provider update holding ai.mu converges without AB-BA deadlock, and validation never consumes weighted routing turns.
func TestChatConfigAtomicApprovalConcurrentProviderUpdateNoDeadlock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, h := openProdSQLiteForChatLockOrder(t)
	settings := setting.New(store)
	accounts := &compactionAccounts{active: true}
	reg, err := tool.NewRegistry(tool.Builtins(&tool.HTTP{}))
	if err != nil {
		t.Fatal(err)
	}
	aiSvc := ai.New(store, settings, reg, nil)
	key := "test-key"
	for _, p := range []struct {
		id     string
		weight int64
	}{
		{"p1", 1},
		{"p2", 3},
	} {
		if _, err := aiSvc.CreateProvider(ctx, p.id, model.ProviderInput{
			Name:    p.id,
			Preset:  "openai",
			BaseURL: "https://api.openai.com/v1",
			APIKey:  &key,
			Weight:  p.weight,
			Models: []llm.ModelConfig{{
				ID:            "shared-model",
				ContextWindow: 128000,
				ToolCalling:   new(true),
				Thinking:      new(false),
			}},
		}); err != nil {
			t.Fatalf("CreateProvider %s: %v", p.id, err)
		}
	}

	barrier := &barrierChatResources{
		Service: aiSvc,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	barrier.armed.Store(true)
	chatSvc := New(store, settings, accounts, barrier, nil, nil, reg, nil, nil)
	if err := reg.Register(morningtool.ChatEntries(accounts, chatSvc)...); err != nil {
		t.Fatal(err)
	}
	cat := morningtool.NewCatalog(accounts, aiSvc, reg, nil)
	pa := pendingaction.New(store, accounts, cat, nil)
	cat.SetPendingActionEnqueuer(pa)

	actionID := enqueueChatConfigPendingAction(t, cat, `{"modelID":"shared-model","reasoning":"high"}`)

	updateReached := make(chan struct{})
	var updateSignaled atomic.Bool
	if err := h.Write().Callback().Update().Before("gorm:begin_transaction").Register("test:m8_provider_update_barrier", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Model.(*model.ModelProvider); ok && updateSignaled.CompareAndSwap(false, true) {
			close(updateReached)
		}
	}); err != nil {
		t.Fatal(err)
	}

	releaseOnce := atomic.Bool{}
	releaseBarrier := func() {
		if releaseOnce.CompareAndSwap(false, true) {
			close(barrier.release)
		}
	}
	defer releaseBarrier()

	type approveResult struct {
		row model.PendingAction
		err error
	}
	approveDone := make(chan approveResult, 1)
	go func() {
		row, decErr := pa.Decide(ctx, auth.LocalAdmin, actionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m8-approve-1",
		})
		approveDone <- approveResult{row: row, err: decErr}
	}()

	select {
	case <-barrier.entered:
	case <-time.After(5 * time.Second):
		releaseBarrier()
		t.Fatal("chat.config approval did not enter ValidateModelRef inside WriteTx")
	}
	if inUse := h.Stats().Writer.InUse; inUse != 1 {
		releaseBarrier()
		t.Fatalf("expected SQLite writer connection held by WriteTx, got InUse=%d", inUse)
	}
	waitBefore := h.Stats().Writer.WaitCount

	providerLocked := make(chan struct{})
	providerDone := make(chan error, 1)
	go func() {
		providerDone <- aiSvc.WithAtomicApprovalLock(ctx, func(lockedCtx context.Context) error {
			close(providerLocked)
			_, uErr := aiSvc.UpdateProvider(lockedCtx, "p1", model.ProviderUpdate{Name: new("p1-updated")})
			return uErr
		})
	}()

	select {
	case <-providerLocked:
	case <-time.After(5 * time.Second):
		releaseBarrier()
		t.Fatal("provider update did not acquire ai.mu")
	}
	select {
	case <-updateReached:
	case <-time.After(5 * time.Second):
		releaseBarrier()
		<-approveDone
		<-providerDone
		t.Fatal("provider update did not reach SQLite writer boundary")
	}
	waitDeadline := time.Now().Add(2 * time.Second)
	for h.Stats().Writer.WaitCount <= waitBefore && time.Now().Before(waitDeadline) {
		time.Sleep(time.Millisecond)
	}
	if h.Stats().Writer.WaitCount <= waitBefore {
		releaseBarrier()
		<-approveDone
		<-providerDone
		t.Fatalf("expected UpdateProvider to block on SQLite writer connection, WaitCount=%d before=%d", h.Stats().Writer.WaitCount, waitBefore)
	}

	releaseBarrier()

	select {
	case res := <-approveDone:
		if res.err != nil || res.row.State != model.PendingActionStateSucceeded {
			t.Fatalf("chat.config approval = (state:%q err:%v), want succeeded", res.row.State, res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AB-BA deadlock: chat.config approval stalled after release")
	}
	select {
	case err := <-providerDone:
		if err != nil {
			t.Fatalf("concurrent UpdateProvider failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AB-BA deadlock: UpdateProvider stalled after release")
	}

	cfg, err := chatSvc.Config(ctx)
	if err != nil || cfg.ModelID != "shared-model" || cfg.Reasoning != "high" {
		t.Fatalf("persisted chat config = (%+v, %v), want modelID=shared-model reasoning=high", cfg, err)
	}
	p1, err := aiSvc.Provider(ctx, "p1")
	if err != nil || p1.Name != "p1-updated" {
		t.Fatalf("persisted provider p1 = (%+v, %v), want name=p1-updated", p1, err)
	}

	counts := map[string]int{}
	for range 40 {
		if _, err := chatSvc.UpdateConfig(ctx, auth.LocalAdmin, model.ChatChanges{
			ModelID:   new("shared-model"),
			Reasoning: new("high"),
		}); err != nil {
			t.Fatalf("UpdateConfig validation failed: %v", err)
		}
		picked, err := aiSvc.SelectModel(ctx, "shared-model", llm.Requirements{Kind: llm.KindLLM, Tools: true})
		if err != nil {
			t.Fatalf("SelectModel failed: %v", err)
		}
		counts[picked.ProviderID]++
	}
	if counts["p1"] != 10 || counts["p2"] != 30 {
		t.Fatalf("chat.config validation perturbed weighted selection: %v, want p1:10 p2:30", counts)
	}

	if _, err := chatSvc.UpdateConfig(ctx, auth.LocalAdmin, model.ChatChanges{
		Reasoning: new("ultra"),
	}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("UpdateConfig invalid reasoning err = %v, want ErrInvalidArgument", err)
	}
}
