package tool

import (
	"context"
)

type callGuardKey struct{}

type pluginCallGuardKey struct{}

// CallGuard rechecks lifecycle and effects through nested host calls.
type CallGuard func(context.Context, string, bool) error

// WithCallGuard narrows every nested host call; a nested function cannot discard its parent's restriction.
func WithCallGuard(ctx context.Context, check CallGuard) context.Context {
	parent, _ := ctx.Value(callGuardKey{}).(CallGuard)
	return context.WithValue(ctx, callGuardKey{}, CallGuard(func(ctx context.Context, name string, readOnly bool) error {
		if parent != nil {
			if err := parent(ctx, name, readOnly); err != nil {
				return err
			}
		}
		return check(ctx, name, readOnly)
	}))
}

// WithPluginCallGuard sets the active plugin permission CallGuard on ctx, replacing any previous
// plugin guard (EnterPlugin computes A ∩ B permission intersection for cross-plugin calls).
func WithPluginCallGuard(ctx context.Context, check CallGuard) context.Context {
	return context.WithValue(ctx, pluginCallGuardKey{}, check)
}

// WithoutPluginCallGuard clears any outer plugin CallGuard from ctx while preserving
// RunPolicy, Chat governance, and non-plugin host CallGuards (used when entering a plugin Hook).
func WithoutPluginCallGuard(ctx context.Context) context.Context {
	return context.WithValue(ctx, pluginCallGuardKey{}, nil)
}

// TriggerOperation is the guarded operation name for starting a saved Automation, distinct from editing one.
const TriggerOperation = "automation.trigger"

// CheckCall enforces host governance (background RunPolicy, Chat governance, plugin guard, and any custom CallGuard).
func CheckCall(ctx context.Context, name string, readOnly bool) error {
	return checkCall(ctx, name, readOnly)
}

// CheckCall enforces host restrictions, including model and Agent operations outside the catalog.
func (c *Catalog) CheckCall(ctx context.Context, name string, readOnly bool) error {
	return checkCall(ctx, name, readOnly)
}

func checkCall(ctx context.Context, name string, readOnly bool) error {
	if err := CheckPolicyOperation(ctx, name, readOnly); err != nil {
		return err
	}
	if err := checkChatGovernance(ctx, name, readOnly); err != nil {
		return err
	}
	if check, ok := ctx.Value(pluginCallGuardKey{}).(CallGuard); ok && check != nil {
		if err := check(ctx, name, readOnly); err != nil {
			return err
		}
	}
	if check, ok := ctx.Value(callGuardKey{}).(CallGuard); ok && check != nil {
		return check(ctx, name, readOnly)
	}
	return nil
}
