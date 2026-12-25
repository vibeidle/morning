package agent

import (
	"context"
	"encoding/json/jsontext"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type cancelModelFunc func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f cancelModelFunc) Generate(ctx context.Context, r llm.Request, e func(llm.Event) error) (llm.Response, error) {
	return f(ctx, r, e)
}

func TestCancelRespectsParentAndWriteTimeout(t *testing.T) {
	t.Parallel()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "cancel.db")
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	store := agentdb.New(h)
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := NewService(store)
	t.Cleanup(s.Close)

	entered := make(chan struct{})
	handle, err := s.Start(t.Context(), Call{
		CheckpointHost: jsontext.Value(`{"host":"test"}`),
		Model: cancelModelFunc(func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			close(entered)
			<-ctx.Done()
			return llm.Response{}, ctx.Err()
		}),
		Request: Request{
			MaxSteps:       4,
			TimeoutSeconds: 10,
			Model: llm.Request{
				Instructions: "system",
				Messages:     []llm.Message{llm.TextMessage(llm.RoleUser, "cancel")},
				Model:        llm.ResolvedModel{Protocol: "openai-responses", ForwardID: "test", Info: llm.ModelInfo{ContextWindow: 32000}},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-entered

	tx := h.Write().Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	rolledBack := false
	rollback := func() {
		if !rolledBack {
			rolledBack = true
			_ = tx.Rollback().Error
		}
	}
	t.Cleanup(rollback)

	parentCtx, parentCancel := context.WithCancel(t.Context())
	parentErrCh := make(chan error, 1)
	go func() {
		parentErrCh <- s.Cancel(parentCtx, handle.SessionID)
	}()
	time.AfterFunc(40*time.Millisecond, parentCancel)
	select {
	case err := <-parentErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Cancel with canceled parent = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		rollback()
		t.Fatal("Cancel did not promptly honor parent context cancellation")
	}
	if !s.Active(handle.SessionID) {
		t.Fatal("session should remain active after failed cancel persistence")
	}

	s.cancelWriteTimeout = 80 * time.Millisecond
	unboundedCtx := t.Context()
	if _, ok := unboundedCtx.Deadline(); ok {
		t.Fatal("expected parent context without deadline")
	}
	unboundedErrCh := make(chan error, 1)
	go func() {
		unboundedErrCh <- s.Cancel(unboundedCtx, handle.SessionID)
	}()
	select {
	case err := <-unboundedErrCh:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Cancel with unbounded parent = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(500 * time.Millisecond):
		rollback()
		<-unboundedErrCh
		t.Fatal("Cancel with unbounded parent blocked past write timeout while holding service lock")
	}
	if !s.Active(handle.SessionID) {
		t.Fatal("session should remain active after timed-out cancel persistence")
	}

	rollback()
	s.cancelWriteTimeout = 0
	if err := s.Cancel(t.Context(), handle.SessionID); err != nil {
		t.Fatalf("Cancel after DB lock release = %v", err)
	}
	if err := s.Wait(t.Context(), handle); err != nil {
		t.Fatal(err)
	}
}
