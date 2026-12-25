package task

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// Saving an Automation binds identity; changing the path cannot hijack a subsequent run.
func TestAutomationAcceptedTargetIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, kind string }{{"file", "document"}, {"outputDir", "directory"}, {"table", "table"}} {
		t.Run(tc.name, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				ctx := t.Context()
				originalPath, movedPath := "/data/report.md", "/data/moved.md"
				if tc.kind == "table" {
					originalPath, movedPath = "/data/items.data", "/data/moved.data"
				}
				if tc.kind == "directory" {
					originalPath, movedPath = "/data/reports", "/data/moved-reports"
				}
				var original model.WorkspaceNode
				if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
					var err error
					original, err = w.CreateNode(originalPath, tc.kind, "original")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				service, _ := originFixture(t, handle, store)
				args := model.AutomationArguments{}
				target := &model.WorkspaceTarget{Path: originalPath}
				switch tc.name {
				case "file":
					args.File = target
				case "outputDir":
					args.OutputDir = target
				case "table":
					args.Table = target
				}
				bound := func(args model.AutomationArguments) *model.WorkspaceTarget {
					switch tc.name {
					case "file":
						return args.File
					case "outputDir":
						return args.OutputDir
					default:
						return args.Table
					}
				}
				pathOf := func(paths model.AutomationArgumentPaths) string {
					switch tc.name {
					case "file":
						return paths.File
					case "outputDir":
						return paths.OutputDir
					default:
						return paths.Table
					}
				}
				row, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("bound"), Action: &model.AutomationAction{Kind: "tool", Tool: "fixture.run", Input: jsontext.Value(`{}`), Arguments: args}})
				if err != nil {
					t.Fatal(err)
				}
				action, err := row.Action.Decode[model.AutomationAction]()
				if err != nil || bound(action.Arguments).Ref == nil || bound(action.Arguments).Ref.NodeID != original.ID {
					t.Fatalf("accepted binding = %+v, %v", action, err)
				}
				if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
					_, err := w.SaveNode(original, original.Content, movedPath)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				input, err := service.actionInput(ctx, row)
				if err != nil || bound(input.Arguments).Ref.NodeID != original.ID || pathOf(input.Paths) != movedPath {
					t.Fatalf("moved invocation = %+v, %v", input, err)
				}
				if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
					node, err := w.Node(*bound(action.Arguments))
					if err != nil {
						return err
					}
					if err = w.DeleteNode(node); err != nil {
						return err
					}
					_, err = w.CreateNode(originalPath, tc.kind, "replacement")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := service.Start(ctx, auth.LocalAdmin, row.ID); !errors.Is(err, ErrTargetMissing) {
					t.Fatalf("deleted binding start = %v", err)
				}
				if err := store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
					node, err := w.Node(model.WorkspaceTarget{Path: originalPath})
					if err == nil && (node.ID == original.ID || node.Content != "replacement") {
						t.Fatalf("replacement changed: %+v", node)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestAutomationAgentReasoningSevenLevels(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		service, _ := originFixture(t, handle, store)
		for _, level := range []string{"", "off", "minimal", "low", "medium", "high", "xhigh", "max"} {
			row, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:   new("agent-" + level),
				Action: &model.AutomationAction{Kind: "agent", Prompt: "hello", Reasoning: level},
			})
			if err != nil {
				t.Fatalf("Create(reasoning=%q): %v", level, err)
			}
			got, err := row.Action.Decode[model.BoundAutomationAction]()
			if err != nil || got.Reasoning != level {
				t.Fatalf("saved reasoning = %q (err=%v), want %q", got.Reasoning, err, level)
			}
		}
		for _, bad := range []string{"ultra", "persistent", "extreme"} {
			if _, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:   new("bad-" + bad),
				Action: &model.AutomationAction{Kind: "agent", Prompt: "hello", Reasoning: bad},
			}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("Create(reasoning=%q) err = %v, want ErrInvalidArgument", bad, err)
			}
		}
	})
}
