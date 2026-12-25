package task

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

// TestGatekeeperM1RunStartBlockedDuringRestrictedCrossPluginCall verifies M1 path (b):
// A (zero permissions) -> B.create -> run.start(B.write_doc) must be denied, name A missing library.write,
// create no RunAssignment, and never write the target doc; direct B.create -> run.start still succeeds.
func TestGatekeeperM1RunStartBlockedDuringRestrictedCrossPluginCall(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newPluginFixture(t, store, handle)
		ws := workspace.New(store, nil)

		pkgB := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m1-writer-b",
				Version:     "1.0.0",
				Description: "Provider with library.write using run.start",
				Permissions: []string{model.PluginPermLibraryWrite},
				Tools: map[string]model.PluginTool{
					"create": {
						Description: "Start child run to write doc",
						Script:      "create.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"write_doc": {
						Description: "Write doc in child run",
						Script:      "write_doc.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"create.js": []byte(`export default input => {
					try {
						const receipt = morning.call("run.start", {
							function: "m1-writer-b.write_doc",
							input: { path: input.path, content: input.content }
						});
						return { ok: true, receipt };
					} catch (e) {
						return { ok: false, error: String(e) };
					}
				}`),
				"write_doc.js": []byte(`export default input => morning.call("doc.write", {
					path: input.path,
					requestID: morning.context.requestID,
					content: input.content
				})`),
			},
		}
		if _, err := fixture.p.Install(fixture.ctx, pkgB, ""); err != nil {
			t.Fatalf("install m1-writer-b: %v", err)
		}

		pkgA := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "m1-caller-a",
				Version:     "1.0.0",
				Description: "Zero-permission caller",
				Tools: map[string]model.PluginTool{
					"trigger": {
						Description: "Invoke m1-writer-b.create",
						Script:      "trigger.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"trigger.js": []byte(`export default input => morning.call("m1-writer-b.create", input)`),
			},
		}
		if _, err := fixture.p.Install(fixture.ctx, pkgA, ""); err != nil {
			t.Fatalf("install m1-caller-a: %v", err)
		}

		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{
			Subject:     auth.LocalAdmin,
			Management:  true,
			ExecutionID: string(base.NewAgentSessionID()),
		})

		var beforeRuns int64
		if err := handle.Read().Model(&model.RunAssignment{}).Count(&beforeRuns).Error; err != nil {
			t.Fatal(err)
		}

		out, err := fixture.catalog.Call(ctx, "m1-caller-a.trigger", "", jsontext.Value(`{"path":"/notes/m1-escalated.md","content":"ESCALATED"}`))
		if err != nil {
			t.Fatalf("m1-caller-a.trigger unexpected fatal error: %v", err)
		}
		var callRes struct {
			OK      bool              `json:"ok"`
			Error   string            `json:"error"`
			Receipt *model.RunReceipt `json:"receipt"`
		}
		if err := json.Unmarshal([]byte(out), &callRes); err != nil {
			t.Fatalf("unmarshal m1-caller-a.trigger output %q: %v", out, err)
		}
		if callRes.OK || callRes.Receipt != nil {
			t.Fatalf("cross-plugin A->B run.start must be denied, got: %s", out)
		}
		if !strings.Contains(callRes.Error, "m1-caller-a") || !strings.Contains(callRes.Error, model.PluginPermLibraryWrite) {
			t.Fatalf("error must name calling plugin m1-caller-a missing library.write, got: %q", callRes.Error)
		}

		var afterRuns int64
		if err := handle.Read().Model(&model.RunAssignment{}).Count(&afterRuns).Error; err != nil {
			t.Fatal(err)
		}
		if afterRuns != beforeRuns {
			t.Fatalf("denied run.start must not admit RunAssignment: before=%d after=%d", beforeRuns, afterRuns)
		}

		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		if _, err := ws.Read(adminCtx, model.WorkspaceTarget{Path: "/notes/m1-escalated.md"}); err == nil {
			t.Fatalf("escalated doc must not be written")
		} else if wsErr, ok := stderrors.AsType[*model.WorkspaceError](err); !ok || wsErr.Code != "not_found" {
			t.Fatalf("escalated doc must be not_found, got err=%v", err)
		}

		directOut, err := fixture.catalog.Call(ctx, "m1-writer-b.create", "", jsontext.Value(`{"path":"/notes/m1-direct.md","content":"DIRECT_OK"}`))
		if err != nil {
			t.Fatalf("direct m1-writer-b.create: %v", err)
		}
		var directRes struct {
			OK      bool              `json:"ok"`
			Receipt *model.RunReceipt `json:"receipt"`
		}
		if err := json.Unmarshal([]byte(directOut), &directRes); err != nil || !directRes.OK || directRes.Receipt == nil {
			t.Fatalf("direct m1-writer-b.create = %q, err=%v", directOut, err)
		}
		waitAssignment(t, store, directRes.Receipt.RunID, "succeeded")
		doc, err := ws.Read(adminCtx, model.WorkspaceTarget{Path: "/notes/m1-direct.md"})
		if err != nil || doc.Node.Content != "DIRECT_OK" {
			t.Fatalf("direct run.start doc read = %+v, err=%v", doc, err)
		}
	})
}
