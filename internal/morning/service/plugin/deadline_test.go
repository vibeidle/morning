package plugin

import (
	"context"
	"encoding/json/jsontext"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type deadlineRuntime struct {
	expire     context.CancelCauseFunc
	writeError error
}

func (r deadlineRuntime) Run(ctx context.Context, _ runtime.Request) (runtime.Result, error) {
	r.expire(context.DeadlineExceeded)
	if r.writeError == nil {
		return runtime.Result{}, context.Cause(ctx)
	}
	return runtime.Result{WriteAttempted: true}, errors.Join(r.writeError, context.Cause(ctx))
}

func TestInstalledWriteDeadline(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		install(t, f, todoBundle())
		args := jsontext.Value(`{"text":"sample"}`)
		snapshot, err := f.service.Accept(f.ctx, "local-todo.add", args)
		if err != nil {
			t.Fatal(err)
		}
		fault := errors.ErrUnavailable.New("storage write failed")
		for _, tc := range []struct {
			name, code string
			writeError error
		}{{"pure", "common.deadline_exceeded", nil}, {"write", "common.internal", fault}} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, expire := context.WithCancelCause(f.ctx)
				defer expire(nil)
				f.service.runtime = deadlineRuntime{expire, tc.writeError}
				result, err := f.service.Run(ctx, snapshot, nil)
				if errors.Describe(err).Code != tc.code || !errors.Is(err, context.DeadlineExceeded) || result.WriteAttempted != (tc.writeError != nil) || tc.writeError != nil && !errors.Is(err, tc.writeError) {
					t.Errorf("installed result: code=%s writeAttempted=%v err=%v", errors.Describe(err).Code, result.WriteAttempted, err)
				}
				ctx, expire = context.WithCancelCause(f.ctx)
				defer expire(nil)
				f.service.runtime = deadlineRuntime{expire, tc.writeError}
				_, err = f.catalog.Call(ctx, "local-todo.add", "", args)
				if errors.Describe(err).Code != tc.code || tc.writeError != nil && !errors.Is(err, tc.writeError) {
					t.Errorf("catalog result: code=%s err=%v", errors.Describe(err).Code, err)
				}
			})
		}
	})
}

type captureDeadlineRuntime struct {
	gotDeadline time.Time
	hasDeadline bool
}

func (r *captureDeadlineRuntime) Run(ctx context.Context, _ runtime.Request) (runtime.Result, error) {
	r.gotDeadline, r.hasDeadline = ctx.Deadline()
	return runtime.Result{Output: jsontext.Value(`{"ok":true}`)}, nil
}

func TestCallViewInjectsDefaultTimeoutWithoutExtendingTighterDeadline(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		bundle := viewBundle()
		bundle.Manifest.UI.Server = &model.PluginUIServer{
			Entry:    "server.js",
			Handlers: map[string]model.PluginUIServerHandler{"check": {ReadOnly: true}},
		}
		bundle.Files["server.js"] = []byte(`export function check() { return {ok: true}; }`)
		install(t, f, bundle)
		capture := &captureDeadlineRuntime{}
		f.service.runtime = capture

		before := time.Now()
		if _, err := f.service.CallView(f.ctx, bundle.Manifest.Name, "check", "", jsontext.Value(`{}`)); err != nil {
			t.Fatal(err)
		}
		if !capture.hasDeadline {
			t.Fatal("CallView did not inject a deadline")
		}
		remaining := capture.gotDeadline.Sub(before)
		if remaining < PluginViewCallTimeout-5*time.Second || remaining > PluginViewCallTimeout+5*time.Second {
			t.Fatalf("CallView deadline = %v, want ~%v", remaining, PluginViewCallTimeout)
		}

		tight, cancel := context.WithTimeout(f.ctx, 5*time.Second)
		defer cancel()
		before = time.Now()
		if _, err := f.service.CallView(tight, bundle.Manifest.Name, "check", "", jsontext.Value(`{}`)); err != nil {
			t.Fatal(err)
		}
		if remaining := capture.gotDeadline.Sub(before); remaining > 6*time.Second {
			t.Fatalf("CallView extended tighter caller deadline to %v", remaining)
		}
	})
}
