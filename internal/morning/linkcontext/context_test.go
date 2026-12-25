package linkcontext

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestVisitedBranchesDoNotShareMutableAncestry(t *testing.T) {
	t.Parallel()
	first, second := base.NewMorningID(), base.NewMorningID()
	original := []base.MorningID{first}
	ctx := WithVisited(t.Context(), original)
	original[0] = second
	branch := Visited(ctx)
	if len(branch) != 1 || branch[0] != first {
		t.Fatal("caller mutated trusted ancestry")
	}
	branch[0] = second
	if Visited(ctx)[0] != first {
		t.Fatal("one forwarding branch changed its sibling")
	}
}
