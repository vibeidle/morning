package tool

import (
	"context"
	"encoding/json/jsontext"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type testAccounts struct{ user auth.Principal }

func (a *testAccounts) Get(context.Context, string) (*auth.Principal, error) { return &a.user, nil }

// TestManagementRequiresScopeAndCurrentIdentity rejects API keys and ordinary execution contexts for administrative tools.
func TestManagementRequiresScopeAndCurrentIdentity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
	op := entry(accounts, managementTool("system.set", "system", "settings", "settings", false, `{"type":"object"}`), func(context.Context, Access, struct{}) (any, error) { return "updated", nil })
	execute := func(management bool) (string, error) {
		t.Helper()
		return op.Execute(WithAccess(ctx, Access{Subject: accounts.user.Subject, Management: management}), agenttool.ResolvedTool{}, []byte(`{}`))
	}
	if result, err := execute(true); err != nil || result != `"updated"` {
		t.Fatalf("active admin result = %q, err=%v", result, err)
	}
	if _, err := execute(false); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("non-management execution was accepted: %v", err)
	}
	accounts.user.Kind = auth.APIKey
	if _, err := execute(true); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("API key reached administrative tool: %v", err)
	}

}

// TestEntityAccessRequiresInjectedPermissions verifies this contract: External management tool authorization comes only from injected permissions: missing implementations deny access, and only current admins execute.
func TestEntityAccessRequiresInjectedPermissions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		tasks := &taskTestTasks{}
		create := agenttool.Entry{}
		for _, entry := range AutomationEntries(taskTestAccounts{}, tasks, nil) {
			if entry.Definition.ID == "automation.save" {
				create = entry
			}
		}
		raw := jsontext.Value(`{"op":"create","name":"entity task","action":{"kind":"tool","tool":"fixture.run","input":{}}}`)
		external := Access{Management: true, ExecutionID: "entity-session"}
		if _, err := create.Execute(WithAccess(ctx, external), agenttool.ResolvedTool{}, raw); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("empty subject tool ran without principal: %v", err)
		}
		if tasks.created != 0 {
			t.Fatalf("unauthorized empty subject created a task: %v", tasks.created)
		}
		if _, err := create.Execute(WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true}), agenttool.ResolvedTool{}, jsontext.Value(`{"op":"create","name":"admin task"}`)); err != nil {
			t.Fatal(err)
		}
		if tasks.created != 1 {
			t.Fatal("administrator did not create Automation")
		}

	})
}

// A management Chat entered with a scoped key must not use non-management read tools to escape its Channel grant.
func TestAPIKeyToolReadScope(t *testing.T) {
	t.Parallel()
	allowed, denied := base.NewChannelID(), base.NewChannelID()
	accounts := &testAccounts{user: auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(allowed), ReadOnly: true}}}}
	ctx := WithAccess(t.Context(), Access{Subject: "key", Management: true})
	channels := &operationTools{}
	read := entry(accounts, agenttool.ToolDefinition{ID: "read_session"}, func(ctx context.Context, a Access, in model.SessionRef) (any, error) {
		return "read", a.session(ctx, channels, in)
	})
	for _, tc := range []struct {
		id   base.ChannelID
		all  bool
		want error
	}{{allowed, false, nil}, {denied, false, errors.ErrPermissionDenied}, {denied, true, nil}} {
		accounts.user.AllChannels = tc.all
		raw := jsontext.Value(`{"channelID":"` + string(tc.id) + `","sessionID":"session"}`)
		if _, err := read.Execute(ctx, agenttool.ResolvedTool{}, raw); !errors.Is(err, tc.want) {
			t.Fatalf("session %s: %v want %v", tc.id, err, tc.want)
		}
	}
	for _, entry := range EntityEntries(accounts, nil) {
		if entry.Definition.ID != "directory.search" && entry.Definition.ID != "identity.get" {
			continue
		}
		if _, err := entry.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("identity/directory read %s: %v", entry.Definition.ID, err)
		}
	}
}

type failedIdentity struct{}

func (failedIdentity) Get(context.Context, string) (*auth.Principal, error) {
	return nil, errors.ErrNotFound.New("Identity was removed")
}

type failedReference struct{}

func (failedReference) ResolveChannel(context.Context, string, *auth.Principal) (model.Channel, error) {
	return model.Channel{}, errors.ErrNotFound.New("Channel reference is unavailable; use channel.list")
}

func TestEntryClassifiesOnlyKnownNoEffectFailures(t *testing.T) {
	t.Parallel()
	admin := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
	for _, tc := range []struct {
		name        string
		accounts    Accounts
		raw         string
		readOnly    bool
		invokeErr   error
		correctable bool
		effects     int
	}{
		{"identity-not-found", failedIdentity{}, `{"channelID":"missing"}`, true, nil, false, 0},
		{"reference-on-write", WithChannelResolver(admin, failedReference{}), `{"channelID":"missing"}`, false, nil, true, 0},
		{"decode-on-write", admin, `{"unexpected":true}`, false, nil, true, 0},
		{"read-not-found", admin, `{}`, true, errors.ErrNotFound, true, 0},
		{"read-permission", admin, `{}`, true, errors.ErrPermissionDenied, false, 0},
		{"read-internal", admin, `{}`, true, errors.ErrInternal, false, 0},
		{"read-canceled", admin, `{}`, true, context.Canceled, false, 0},
		{"write-uncertain", admin, `{}`, false, errors.ErrUpstream, false, 1},
		{"write-not-found", admin, `{}`, false, errors.ErrNotFound, false, 1},
		{"write-success", admin, `{}`, false, nil, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ledger []string
			op := entry(tc.accounts, managementTool("fixture", "system", "Fixture", "Fixture", tc.readOnly, `{"type":"object"}`), func(_ context.Context, _ Access, _ model.SessionRef) (any, error) {
				if !tc.readOnly {
					ledger = append(ledger, "effect")
				}
				return "done", tc.invokeErr
			})
			_, err := op.Execute(WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true}), agenttool.ResolvedTool{}, jsontext.Value(tc.raw))
			if agenttool.IsCorrectable(err) != tc.correctable || len(ledger) != tc.effects {
				t.Fatalf("classification=%v err=%v ledger=%v", agenttool.IsCorrectable(err), err, ledger)
			}
			if tc.name == "identity-not-found" && !errors.Is(err, errors.ErrNotFound) {
				t.Fatal("identity error changed", err)
			}
		})
	}
}
