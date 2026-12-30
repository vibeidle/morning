package task

import (
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestActionExecutionContextEnforcesPermissionCeiling(t *testing.T) {
	t.Parallel()
	catalog := morningtool.NewCatalog(nil, nil, nil, nil)
	run := execution.Run{ID: base.NewRunID()}

	t.Run("standard_ceiling_blocks_privileged_allows_library", func(t *testing.T) {
		ctx := actionExecutionContext(t.Context(), run, model.RunConfig{
			Subject:        auth.LocalAdmin,
			PermissionMode: model.ChatPermissionStandard,
		})
		if got := morningtool.PermissionModeFrom(ctx); got != model.ChatPermissionStandard {
			t.Fatalf("PermissionModeFrom(ctx) = %q, want %q", got, model.ChatPermissionStandard)
		}
		for _, allowed := range []struct {
			name     string
			readOnly bool
		}{
			{"message.read", true},
			{"doc.write", false},
			{"table.upsert", false},
			{"analyze.map", false},
			{"analyze.reduce", true},
			{"call", false},
			{"execute", false},
		} {
			if err := catalog.CheckCall(ctx, allowed.name, allowed.readOnly); err != nil {
				t.Errorf("standard ceiling unexpectedly blocked %s: %v", allowed.name, err)
			}
		}
		for _, blocked := range []string{
			"outbox.send",
			"outbox.act",
			"automation.save",
			morningtool.TriggerOperation,
			"system.set",
			"model.provider",
			"channel.ch_1.send_email",
			"acme.deploy",
		} {
			err := catalog.CheckCall(ctx, blocked, false)
			if !errors.Is(err, errors.ErrPermissionDenied) || !agenttool.IsCorrectable(err) {
				t.Errorf("standard ceiling did not block %s with Correctable ErrPermissionDenied: err=%v correctable=%v", blocked, err, agenttool.IsCorrectable(err))
			}
		}
	})

	t.Run("unconstrained_scheduled_automation_untouched", func(t *testing.T) {
		ctx := actionExecutionContext(t.Context(), run, model.RunConfig{
			Subject: auth.LocalAdmin,
		})
		for _, op := range []string{"outbox.send", "automation.save", "system.set"} {
			if err := catalog.CheckCall(ctx, op, false); err != nil {
				t.Errorf("unconstrained Run unexpectedly blocked %s: %v", op, err)
			}
		}
	})
}
