package script

import (
	"context"
	"encoding/json/jsontext"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type spyNotifier struct {
	calls []struct {
		caller string
		in     model.NotificationSendInput
	}
}

func (s *spyNotifier) SendCustom(_ context.Context, caller string, in model.NotificationSendInput) (model.NotificationSendResult, error) {
	s.calls = append(s.calls, struct {
		caller string
		in     model.NotificationSendInput
	}{caller: caller, in: in})
	return model.NotificationSendResult{Sent: true, DedupKey: "custom:" + caller + ":" + in.DedupKey, Dispatched: 1}, nil
}

type fakePluginCaller struct {
	pkg string
}

func (f fakePluginCaller) ResolveExec(context.Context, string, jsontext.Value) (runtime.Operation, error) {
	return runtime.Operation{}, errors.ErrPermissionDenied
}
func (f fakePluginCaller) PluginCallerPackage(context.Context) string { return f.pkg }

func TestMorningNotifySendAccessBoundaries(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		svc, _, _, c, ctx := fixture(t, h)
		spy := &spyNotifier{}
		svc.SetNotifier(spy)

		code := `export default () => morning.notify.send({ title: "SLA alert", summary: "4 tickets overdue", dedupKey: "sla-1", link: "/automations" })`

		if _, err := svc.Run(ctx, runtime.Request{Code: code}); err == nil {
			t.Fatal("ad-hoc execute calling morning.notify.send must be denied")
		}
		if len(spy.calls) != 0 {
			t.Fatalf("spy calls after ad-hoc = %d, want 0", len(spy.calls))
		}

		svc.SetExecResolver(fakePluginCaller{pkg: "sla-plugin"})
		if _, err := svc.RunHook(ctx, runtime.Request{Code: code, Installed: true}, nil); err == nil {
			t.Fatal("hook calling morning.notify.send must be denied")
		}
		if len(spy.calls) != 0 {
			t.Fatalf("spy calls after hook = %d, want 0", len(spy.calls))
		}
		svc.SetExecResolver(nil)

		autoID := base.NewTaskID()
		autoBaseCtx := morningtool.WithAccess(t.Context(), morningtool.Access{
			Subject:      auth.LocalAdmin,
			Management:   true,
			AutomationID: autoID,
			Sessions:     []model.SessionRef{{ChannelID: c.id, SessionID: "material"}},
		})
		stdPolicy := morningtool.RunPolicy{
			IsBackground:   true,
			AutomationID:   autoID,
			PermissionMode: model.ChatPermissionStandard,
		}
		autoCtx := morningtool.WithRunPolicy(autoBaseCtx, stdPolicy)
		res, err := svc.Run(autoCtx, runtime.Request{Code: code, RunOwned: true})
		if err != nil {
			t.Fatalf("admin automation script in standard mode failed: %v", err)
		}
		if len(spy.calls) != 1 || spy.calls[0].caller != "automation."+string(autoID) {
			t.Fatalf("automation spy calls = %+v (output=%s)", spy.calls, res.Output)
		}

		roPolicy := morningtool.RunPolicy{
			IsBackground:   true,
			AutomationID:   autoID,
			PermissionMode: model.ChatPermissionReadOnly,
		}
		roCtx := morningtool.WithRunPolicy(autoBaseCtx, roPolicy)
		if _, err := svc.Run(roCtx, runtime.Request{Code: code, RunOwned: true}); err == nil {
			t.Fatal("automation script in read_only mode calling morning.notify.send must be denied")
		}

		svc.SetExecResolver(fakePluginCaller{pkg: "sla-plugin"})
		noPermCtx := morningtool.WithPluginCallGuard(ctx, func(_ context.Context, op string, _ bool) error {
			if op == "system.notify" {
				return agenttool.Deny("missing notify permission")
			}
			return nil
		})
		if _, err := svc.Run(noPermCtx, runtime.Request{Code: code, Installed: true}); err == nil {
			t.Fatal("plugin without notify permission must be denied")
		}
		withPermCtx := morningtool.WithPluginCallGuard(ctx, func(_ context.Context, _ string, _ bool) error {
			return nil
		})
		if _, err := svc.Run(withPermCtx, runtime.Request{Code: code, Installed: true}); err != nil {
			t.Fatalf("plugin with notify permission failed: %v", err)
		}
		if len(spy.calls) != 2 || spy.calls[1].caller != "plugin.sla-plugin" {
			t.Fatalf("plugin spy calls = %+v", spy.calls)
		}
	})
}
