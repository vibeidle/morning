package workspace_test

import (
	stderrors "errors"
	"fmt"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

// Each oversized-result shape is its own top-level test: every case writes a
// 4 MiB document, and the integration budget applies per top-level test.
func TestWorkspaceResultBudgetBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	resultBudgetBeforeAnyWrite(t, "result")
}

func TestWorkspaceDisplayBudgetBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	resultBudgetBeforeAnyWrite(t, "display")
}

func TestWorkspaceMoveDisplayBudgetBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	resultBudgetBeforeAnyWrite(t, "move_display")
}

func TestWorkspaceMoveNewDisplayBudgetBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	resultBudgetBeforeAnyWrite(t, "move_new_display")
}

func resultBudgetBeforeAnyWrite(t *testing.T, kind string) {
	t.Helper()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		size, addition := (4<<20)-1, "exceeds"
		if kind == "display" {
			target := save(t, s, "/data/"+strings.Repeat("long", 50)+".md", "target\n")
			size, addition = (4<<20)-80, "[target](morning://files/"+string(target.Node.ID)+")"
		}
		p := "/data/" + kind + ".md"
		ending, move := "\n", ""
		if kind == "move_display" {
			size, addition = (4<<20)-80, "ok"
			ending = "\n[self](" + p + ")\n"
			move = "*** Move to: /data/" + strings.Repeat("moved", 40) + ".md\n"
		}
		if kind == "move_new_display" {
			size, addition = (4<<20)-18, "[self](new.md)"
			move = "*** Move to: /data/new.md\n"
		}
		big := save(t, s, p, strings.Repeat("x", size-len(ending))+ending)
		absent := "/data/absent-" + kind + ".md"
		raw := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Add File: %s\n+first\n*** Update File: %s\n*** If Match: %s\n%s@@\n+%s\n*** End of File\n*** End Patch\n", rid(), absent, big.Path, big.ETag, move, addition)
		r, e := s.ApplyPatch(admin(t), raw)
		if failure, ok := stderrors.AsType[*model.WorkspaceError](e); !ok || failure.Code != "limit_exceeded" {
			t.Errorf("expected preflight rejection, got status=%s", r.Status)
		}
		for _, item := range r.Items {
			if item.Status == "applied" || item.Status == "unchanged" {
				t.Errorf("section committed despite static budget failure: %+v", item)
			}
		}
		current, readErr := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: big.Path})
		if readErr != nil || current.ETag != big.ETag {
			t.Fatalf("large document changed: %s %v", current.ETag, readErr)
		}
		if _, readErr := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: absent}); readErr == nil {
			t.Fatalf("oversized result committed earlier section: status=%s item0=%s callErr=%v", r.Status, r.Items[0].Status, e)
		}
	})
}

func TestReviewMovedRelativeTargetBudget(t *testing.T) {
	t.Parallel()
	movedRelativeTargetBudget(t, "update")
}

func TestReviewMovedRelativeTargetBudgetMoveOnly(t *testing.T) {
	t.Parallel()
	movedRelativeTargetBudget(t, "move_only")
}

func movedRelativeTargetBudget(t *testing.T, mode string) {
	t.Helper()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		dir := "/data/" + strings.Repeat("long", 45) + mode
		r, err := s.ApplyPatch(admin(t), "*** Begin Patch\n*** Request ID: "+rid()+"\n*** Add Directory: "+dir+"\n*** End Patch\n")
		if err != nil || r.Status != "committed" {
			t.Fatalf("create target directory: %+v %v", r, err)
		}
		save(t, s, dir+"/target.md", "target\n")
		content := strings.Repeat("x", (4<<20)-61) + "\n"
		chunk := "@@\n+[target](target.md)\n*** End of File\n"
		if mode == "move_only" {
			content += "[target](target.md)\n"
			chunk = ""
		}
		big := save(t, s, "/data/"+mode+".md", content)
		raw := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Add File: /data/first.md\n+first\n*** Update File: %s\n*** If Match: %s\n*** Move to: %s/source.md\n%s*** End Patch\n", rid(), big.Path, big.ETag, dir, chunk)
		r, err = s.ApplyPatch(admin(t), raw)
		if failure, ok := stderrors.AsType[*model.WorkspaceError](err); !ok || failure.Code != "limit_exceeded" {
			t.Errorf("expected zero-write preflight limit_exceeded, got status=%s error=%v", r.Status, err)
		}
		for _, item := range r.Items {
			if item.Status == "applied" || item.Status == "unchanged" {
				t.Errorf("section committed despite static budget failure: %+v", item)
			}
		}
		current, readErr := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: big.Path})
		if readErr != nil || current.ETag != big.ETag {
			t.Fatalf("large document changed: %v", readErr)
		}
		if _, readErr := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: "/data/first.md"}); readErr != nil {
			if failure, ok := stderrors.AsType[*model.WorkspaceError](readErr); !ok || failure.Code != "not_found" {
				t.Fatalf("read first section: %v", readErr)
			}
		} else {
			t.Fatalf("computable moved-relative display overflow committed first section: status=%s", r.Status)
		}
	})
}
