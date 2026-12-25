package tool

import (
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"reflect"
	"testing"
	"uuid"

	"gorm.io/gorm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWorkspaceStorageFailureRemainsFatal(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		registry, err := agenttool.NewRegistry(WorkspaceEntries(accounts, workspace.New(store, nil)))
		if err != nil {
			t.Fatal(err)
		}
		catalog := NewCatalog(accounts, catalogResources{registry}, registry, nil)
		ctx := WithAccess(t.Context(), Access{Subject: accounts.user.Subject, Management: true})
		if err := handle.Write().Model(&model.SearchGeneration{}).Where("id = 1").Update("analyzer", "obsolete").Error; err != nil {
			t.Fatal(err)
		}
		_, err = catalog.Call(ctx, "doc.search", "", []byte(`{"q":"example","kinds":["document"]}`))
		if err == nil || errors.Describe(err).Kind != errors.Internal || agenttool.IsCorrectable(err) {
			t.Fatalf("index rebuild classified as user input: %v", err)
		}
		fault := stderrors.New("synthetic workspace read fault")
		queries := handle.Read().Callback().Query()
		if err := queries.Before("gorm:query").Register("test:workspace-fault", func(tx *gorm.DB) {
			if tx.Statement.Table == "workspace_nodes" {
				_ = tx.AddError(fault)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := queries.Remove("test:workspace-fault"); err != nil {
				t.Error(err)
			}
		})
		_, err = catalog.Call(ctx, "doc.read", "", []byte(`{"path":"/data"}`))
		if !stderrors.Is(err, fault) || errors.Describe(err).Kind != errors.Internal || agenttool.IsCorrectable(err) {
			t.Fatalf("storage failure: %v", err)
		}
	})
}

func TestWorkspaceHostPrincipal(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		accounts := &testAccounts{user: auth.Principal{Subject: "workspace-key", Kind: auth.APIKey, APIKeyID: "workspace-key", Admin: true}}
		domain := workspace.New(store, nil)
		registry, err := agenttool.NewRegistry(append(WorkspaceEntries(accounts, domain), SystemEntries(accounts, SystemServices{Workspace: domain})...))
		if err != nil {
			t.Fatal(err)
		}
		catalog := NewCatalog(accounts, catalogResources{registry}, registry, nil)
		for _, host := range []string{"management", "ordinary", "runtime"} {
			t.Run(host, func(t *testing.T) {
				ctx := WithAccess(t.Context(), Access{Subject: accounts.user.Subject, Management: host == "management"})
				if host == "runtime" {
					var err error
					ctx, _, err = catalog.RuntimeContext(ctx)
					if err != nil {
						t.Fatal(err)
					}
				}
				out, err := catalog.Call(ctx, "doc.read", "", []byte(`{"path":"/data"}`))
				var view workspaceNodeView
				if err != nil || json.Unmarshal([]byte(out), &view) != nil || view.Path != "/data" {
					t.Fatalf("current admin host denied workspace read: output=%s error=%v", out, err)
				}
				p := "/data/" + host + ".md"
				requestID := uuid.NewV7().String()
				input := fmt.Appendf(nil, `{"path":%q,"content":"host write\n","requestID":%q}`, p, requestID)
				out, err = catalog.Call(ctx, "doc.write", "", input)
				var receipt model.WorkspaceWriteResult
				if err != nil || json.Unmarshal([]byte(out), &receipt) != nil || receipt.Status != "committed" || receipt.RequestID != requestID {
					t.Fatalf("admin host patch: %s %v", out, err)
				}
				lookup, err := catalog.Call(ctx, "system.audit", "", fmt.Appendf(nil, `{"kind":"receipt","id":%q}`, requestID))
				var original model.WorkspaceWriteResult
				if err != nil || json.Unmarshal([]byte(lookup), &original) != nil || !reflect.DeepEqual(original, receipt) {
					t.Fatalf("lookup did not return the original patch receipt: %s %v", lookup, err)
				}
				fresh, err := workspace.New(store, nil).Read(auth.WithPrincipal(t.Context(), &accounts.user), model.WorkspaceTarget{Path: p})
				if err != nil || fresh.Node.Content != "host write\n" {
					t.Fatalf("host patch not persisted: %+v %v", fresh, err)
				}
				accounts.user.Admin = false
				accounts.user.AllChannels = true
				accounts.user.MorningAccess = true
				accounts.user.WorkspaceRead = false
				for _, call := range []struct {
					name  string
					input []byte
				}{{"doc.read", []byte(`{"path":"/data"}`)}, {"doc.search", []byte(`{"q":"host"}`)}, {"doc.write", input}, {"table.query", []byte(`{"table":"/data/private.data"}`)}, {"table.upsert", []byte(`{"table":"/data/private.data","rows":[{}]}`)}} {
					resolved, err := registry.Resolve(call.name, call.name, "", "", nil)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := registry.Execute(ctx, resolved, call.input, host == "management", false); !errors.Is(err, errors.ErrPermissionDenied) {
						t.Fatalf("revoked principal accepted %s: %v", call.name, err)
					}
				}
				accounts.user.WorkspaceRead = true
				for _, call := range []struct {
					name  string
					input []byte
				}{{"doc.write", input}, {"table.upsert", []byte(`{"table":"/data/private.data","rows":[{}]}`)}} {
					resolved, err := registry.Resolve(call.name, call.name, "", "", nil)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := registry.Execute(ctx, resolved, call.input, host == "management", false); !errors.Is(err, errors.ErrPermissionDenied) {
						t.Fatalf("read-only workspace principal accepted write %s: %v", call.name, err)
					}
				}
				accounts.user.Admin = true
			})
		}
		ctx := WithAccess(auth.WithPrincipal(t.Context(), &accounts.user), Access{Management: true})
		raw := []byte(`{"path":"/data/entity.md","content":"forbidden"}`)
		for _, call := range []struct {
			name  string
			input []byte
		}{{"doc.read", []byte(`{"path":"/data"}`)}, {"doc.write", raw}, {"table.query", []byte(`{"table":"/data/private.data"}`)}, {"table.batch", []byte(`{"items":[{"kind":"check","table":"/data/private.data"}]}`)}} {
			if _, err := catalog.Call(ctx, call.name, "", call.input); !errors.Is(err, errors.ErrUnauthenticated) {
				t.Fatalf("empty subject accepted %s: %v", call.name, err)
			}
		}
		if _, err := domain.Read(auth.WithPrincipal(t.Context(), &accounts.user), model.WorkspaceTarget{Path: "/data/entity.md"}); err == nil {
			t.Fatal("empty subject wrote workspace content")
		}
	})
}
