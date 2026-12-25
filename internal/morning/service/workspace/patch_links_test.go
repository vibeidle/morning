package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"uuid"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestPatchSinglePassLinkResolutionAndSingleSave(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		ch := model.Channel{
			ID:          base.NewChannelID(),
			Name:        "Work",
			ChannelType: "slack",
			AccountID:   "acct_work",
		}
		if err := h.Write().Create(&ch).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{ChannelID: ch.ID, ID: "u_alice", Name: "Alice"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Create(&model.Contact{ChannelID: ch.ID, ID: "u_bob", Name: "Bob"}).Error; err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_alice")
		bobURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_bob")

		writeDoc := func(p, body string) model.WorkspaceNodeView {
			t.Helper()
			res, err := f.s.WriteFile(f.ctx, model.WorkspaceFileWrite{
				RequestID:   uuid.NewV7().String(),
				Path:        p,
				IfNoneMatch: "*",
				Content:     body,
			})
			if err != nil || res.Status != "committed" {
				t.Fatalf("WriteFile(%s): %+v %v", p, res, err)
			}
			v, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: p})
			if err != nil {
				t.Fatal(err)
			}
			return v
		}

		target := writeDoc("/data/target.md", "# Target\n")
		doomed := writeDoc("/data/doomed.md", "temporary\n")
		brokenFormalURI := "morning://files/" + string(doomed.Node.ID)

		existingAtomic := writeDoc("/data/existing-atomic.md", fmt.Sprintf("Old: [gone](%s)\nPLACEHOLDER\n", brokenFormalURI))
		existingNonAtomic := writeDoc("/data/existing-file.md", fmt.Sprintf("Old: [gone](%s)\nPLACEHOLDER\n", brokenFormalURI))
		moveSource := writeDoc("/data/move-src.md", "before move\n")

		delRes, err := f.s.ApplyPatch(f.ctx, fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Delete File: %s\n*** If Match: %s\n*** End Patch\n", uuid.NewV7().String(), doomed.Path, doomed.ETag))
		if err != nil || delRes.Status != "committed" {
			t.Fatalf("delete doomed: %+v %v", delRes, err)
		}

		existingAtomic, err = f.s.Read(f.ctx, model.WorkspaceTarget{Path: existingAtomic.Path})
		if err != nil {
			t.Fatal(err)
		}
		existingNonAtomic, err = f.s.Read(f.ctx, model.WorkspaceTarget{Path: existingNonAtomic.Path})
		if err != nil {
			t.Fatal(err)
		}
		moveSource, err = f.s.Read(f.ctx, model.WorkspaceTarget{Path: moveSource.Path})
		if err != nil {
			t.Fatal(err)
		}

		type counters struct {
			applyTransforms    map[string]int
			finalizeTransforms map[string]int
			applySaves         map[base.WorkspaceNodeID]int
			finalizeSaves      map[base.WorkspaceNodeID]int
			sqlNodeUpdates     map[base.WorkspaceNodeID]int
		}
		newCounters := func() *counters {
			return &counters{
				applyTransforms:    map[string]int{},
				finalizeTransforms: map[string]int{},
				applySaves:         map[base.WorkspaceNodeID]int{},
				finalizeSaves:      map[base.WorkspaceNodeID]int{},
				sqlNodeUpdates:     map[base.WorkspaceNodeID]int{},
			}
		}

		var active *counters
		const cbName = "test_patch_single_save_counter"
		if err := h.Write().Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if active == nil {
				return
			}
			if node, ok := tx.Statement.Dest.(*model.WorkspaceNode); ok && node.Kind == "document" {
				active.sqlNodeUpdates[node.ID]++
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Write().Callback().Update().Remove(cbName); err != nil {
				t.Error(err)
			}
		})

		f.s.observer = &patchWriteObserver{
			onTransform: func(stage, docPath string) {
				if active == nil {
					return
				}
				switch stage {
				case "applySection":
					active.applyTransforms[docPath]++
				case "finalizeDocuments":
					active.finalizeTransforms[docPath]++
				}
			},
			onSaveNode: func(stage string, nodeID base.WorkspaceNodeID) {
				if active == nil {
					return
				}
				switch stage {
				case "applySection":
					active.applySaves[nodeID]++
				case "finalizeDocuments":
					active.finalizeSaves[nodeID]++
				}
			},
		}

		atomicC := newCounters()
		active = atomicC
		atomicPatch := fmt.Sprintf(
			"*** Begin Patch\n"+
				"*** Request ID: %s\n"+
				"*** Atomic: patch\n"+
				"*** Update File: %s\n"+
				"*** If Match: %s\n"+
				"@@\n"+
				"-PLACEHOLDER\n"+
				"+Owners: [Alice](%s) and [Bob](%s). See [Target](/data/target.md) and [A](/data/created-a.md).\n"+
				"*** Add File: /data/created-a.md\n"+
				"+Lead: [Alice](%s), reviewer: [Bob](%s), ref: [Target](/data/target.md), next: [B](/data/created-b.md).\n"+
				"*** Add File: /data/created-b.md\n"+
				"+Reviewer: [Bob](%s), prev: [A](/data/created-a.md).\n"+
				"*** End Patch\n",
			uuid.NewV7().String(),
			existingAtomic.Path, existingAtomic.ETag,
			aliceURI, bobURI,
			aliceURI, bobURI,
			bobURI,
		)
		atomicRes, err := f.s.ApplyPatch(f.ctx, atomicPatch)
		active = nil
		if err != nil || atomicRes.Status != "committed" {
			t.Fatalf("atomic ApplyPatch failed: %+v %v", atomicRes, err)
		}
		if len(atomicC.applyTransforms) != 0 {
			t.Fatalf("atomic patch ran transformLinks in applySection: %+v", atomicC.applyTransforms)
		}
		if len(atomicC.applySaves) != 0 {
			t.Fatalf("atomic patch ran SaveNode in applySection: %+v", atomicC.applySaves)
		}
		for _, p := range []string{"/data/existing-atomic.md", "/data/created-a.md", "/data/created-b.md"} {
			if got := atomicC.finalizeTransforms[p]; got != 1 {
				t.Fatalf("atomic patch finalizeTransforms[%s] = %d, want 1", p, got)
			}
		}
		for _, item := range atomicRes.Items {
			if got := atomicC.finalizeSaves[item.NodeID]; got != 1 {
				t.Fatalf("atomic patch finalizeSaves[%s] = %d, want 1", item.Path, got)
			}
			if got := atomicC.sqlNodeUpdates[item.NodeID]; got != 1 {
				t.Fatalf("atomic patch sqlNodeUpdates[%s] = %d, want 1", item.Path, got)
			}
		}
		afterAtomicExisting, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: existingAtomic.Path})
		if err != nil {
			t.Fatal(err)
		}
		if afterAtomicExisting.Node.Revision != existingAtomic.Node.Revision+1 {
			t.Fatalf("existingAtomic revision jumped from %d to %d, want +1", existingAtomic.Node.Revision, afterAtomicExisting.Node.Revision)
		}
		if afterAtomicExisting.ETag != atomicRes.Items[0].ETag {
			t.Fatalf("existingAtomic ETag mismatch: read=%q receipt=%q", afterAtomicExisting.ETag, atomicRes.Items[0].ETag)
		}
		if !strings.Contains(afterAtomicExisting.Node.Content, brokenFormalURI) || !strings.Contains(afterAtomicExisting.Node.Content, "[A](/data/created-a.md)") || !strings.Contains(afterAtomicExisting.Node.Content, "[Target](/data/target.md)") {
			t.Fatalf("existingAtomic roundtrip content unexpected: %q", afterAtomicExisting.Node.Content)
		}
		var storedExisting, storedA, storedB model.WorkspaceNode
		if err := h.Read().First(&storedExisting, "id = ?", existingAtomic.Node.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Read().First(&storedA, "id = ?", atomicRes.Items[1].NodeID).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Read().First(&storedB, "id = ?", atomicRes.Items[2].NodeID).Error; err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(storedExisting.Content, "morning://files/"+string(storedA.ID)) || !strings.Contains(storedExisting.Content, "morning://files/"+string(target.Node.ID)) {
			t.Fatalf("stored existingAtomic did not canonicalize links: %q", storedExisting.Content)
		}
		if !strings.Contains(storedA.Content, "morning://files/"+string(storedB.ID)) || !strings.Contains(storedB.Content, "morning://files/"+string(storedA.ID)) {
			t.Fatalf("mutual links not canonicalized: A=%q B=%q", storedA.Content, storedB.Content)
		}
		for i, p := range []string{"/data/existing-atomic.md", "/data/created-a.md", "/data/created-b.md"} {
			v, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: p})
			if err != nil {
				t.Fatal(err)
			}
			if v.ETag != atomicRes.Items[i].ETag {
				t.Fatalf("atomic %s ETag mismatch: read=%q receipt=%q", p, v.ETag, atomicRes.Items[i].ETag)
			}
		}
		chainEdit, err := f.s.EditDocument(f.ctx, model.WorkspaceDocumentEdit{
			RequestID: uuid.NewV7().String(),
			Path:      "/data/created-a.md",
			IfMatch:   atomicRes.Items[1].ETag,
			Edits:     []model.WorkspaceTextEdit{{OldText: "Lead:", NewText: "Owner:"}},
		})
		if err != nil || chainEdit.Status != "committed" {
			t.Fatalf("chained EditDocument on created-a failed: %+v %v", chainEdit, err)
		}

		fileC := newCounters()
		active = fileC
		nonAtomicPatch := fmt.Sprintf(
			"*** Begin Patch\n"+
				"*** Request ID: %s\n"+
				"*** Atomic: file\n"+
				"*** Add File: /data/solo-add.md\n"+
				"+Team: [Alice](%s), [Bob](%s), doc: [Target](/data/target.md), self: [Self](/data/solo-add.md).\n"+
				"*** Update File: %s\n"+
				"*** If Match: %s\n"+
				"@@\n"+
				"-PLACEHOLDER\n"+
				"+Updated by [Alice](%s) and [Bob](%s) referencing [Target](/data/target.md).\n"+
				"*** Update File: %s\n"+
				"*** If Match: %s\n"+
				"*** Move to: /data/move-dst.md\n"+
				"@@\n"+
				"-before move\n"+
				"+Moved for [Alice](%s) linking [Self](/data/move-dst.md) and [Target](/data/target.md).\n"+
				"*** End Patch\n",
			uuid.NewV7().String(),
			aliceURI, bobURI,
			existingNonAtomic.Path, existingNonAtomic.ETag,
			aliceURI, bobURI,
			moveSource.Path, moveSource.ETag,
			aliceURI,
		)
		nonAtomicRes, err := f.s.ApplyPatch(f.ctx, nonAtomicPatch)
		active = nil
		if err != nil || nonAtomicRes.Status != "committed" {
			t.Fatalf("non-atomic ApplyPatch failed: %+v %v", nonAtomicRes, err)
		}
		if len(fileC.applyTransforms) != 0 {
			t.Fatalf("non-atomic patch ran transformLinks in applySection: %+v", fileC.applyTransforms)
		}
		if len(fileC.applySaves) != 0 {
			t.Fatalf("non-atomic patch ran SaveNode in applySection: %+v", fileC.applySaves)
		}
		for _, p := range []string{"/data/solo-add.md", "/data/existing-file.md", "/data/move-dst.md"} {
			if got := fileC.finalizeTransforms[p]; got != 1 {
				t.Fatalf("non-atomic patch finalizeTransforms[%s] = %d, want 1", p, got)
			}
		}
		for _, item := range nonAtomicRes.Items {
			if got := fileC.finalizeSaves[item.NodeID]; got != 1 {
				t.Fatalf("non-atomic patch finalizeSaves[%s] = %d, want 1", item.Path, got)
			}
			if got := fileC.sqlNodeUpdates[item.NodeID]; got != 1 {
				t.Fatalf("non-atomic patch sqlNodeUpdates[%s] = %d, want 1", item.Path, got)
			}
		}
		afterNonAtomicExisting, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: existingNonAtomic.Path})
		if err != nil {
			t.Fatal(err)
		}
		if afterNonAtomicExisting.Node.Revision != existingNonAtomic.Node.Revision+1 {
			t.Fatalf("existingNonAtomic revision jumped from %d to %d, want +1", existingNonAtomic.Node.Revision, afterNonAtomicExisting.Node.Revision)
		}
		if !strings.Contains(afterNonAtomicExisting.Node.Content, brokenFormalURI) {
			t.Fatalf("existingNonAtomic lost pre-existing broken formal link: %q", afterNonAtomicExisting.Node.Content)
		}
		afterMoved, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/data/move-dst.md"})
		if err != nil {
			t.Fatal(err)
		}
		if afterMoved.Node.Revision != moveSource.Node.Revision+1 {
			t.Fatalf("move-dst revision jumped from %d to %d, want +1", moveSource.Node.Revision, afterMoved.Node.Revision)
		}
		if afterMoved.ETag != nonAtomicRes.Items[2].ETag {
			t.Fatalf("move-dst ETag mismatch: read=%q receipt=%q", afterMoved.ETag, nonAtomicRes.Items[2].ETag)
		}
		var storedMoved model.WorkspaceNode
		if err := h.Read().First(&storedMoved, "id = ?", moveSource.Node.ID).Error; err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(storedMoved.Content, "morning://files/"+string(moveSource.Node.ID)) {
			t.Fatalf("moved doc did not canonicalize self-link: %q", storedMoved.Content)
		}
		for i, p := range []string{"/data/solo-add.md", "/data/existing-file.md", "/data/move-dst.md"} {
			v, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: p})
			if err != nil {
				t.Fatal(err)
			}
			if v.ETag != nonAtomicRes.Items[i].ETag {
				t.Fatalf("non-atomic %s ETag mismatch: read=%q receipt=%q", p, v.ETag, nonAtomicRes.Items[i].ETag)
			}
		}

		aliceRefs, err := f.s.IdentityReferences(f.ctx, aliceURI, model.Page{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		alicePaths := make([]string, 0, len(aliceRefs))
		for _, ref := range aliceRefs {
			alicePaths = append(alicePaths, ref.Path)
		}
		slices.Sort(alicePaths)
		wantAlice := []string{"/data/created-a.md", "/data/existing-atomic.md", "/data/existing-file.md", "/data/move-dst.md", "/data/solo-add.md"}
		if !slices.Equal(alicePaths, wantAlice) {
			t.Fatalf("Alice identity refs = %v, want %v", alicePaths, wantAlice)
		}

		missingFormalURI := "morning://files/" + string(base.NewWorkspaceNodeID())
		rollbackPatch := fmt.Sprintf(
			"*** Begin Patch\n"+
				"*** Request ID: %s\n"+
				"*** Atomic: patch\n"+
				"*** Add File: /data/should-rollback.md\n"+
				"+[Alice](%s)\n"+
				"*** Update File: %s\n"+
				"*** If Match: %s\n"+
				"@@\n"+
				"+New bad link: [missing](%s)\n"+
				"*** End of File\n"+
				"*** End Patch\n",
			uuid.NewV7().String(),
			aliceURI,
			afterAtomicExisting.Path, afterAtomicExisting.ETag,
			missingFormalURI,
		)
		rbRes, err := f.s.ApplyPatch(f.ctx, rollbackPatch)
		if err != nil {
			t.Fatalf("atomic rollback returned transport err: %v", err)
		}
		if rbRes.Status != "failed" || rbRes.Error == nil || rbRes.Error.Code != "not_found" || rbRes.Items[0].Status != "rolled_back" || rbRes.Items[1].Status != "failed" {
			t.Fatalf("expected atomic rollback on new broken formal link, got %+v", rbRes)
		}
		if _, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: "/data/should-rollback.md"}); err == nil {
			t.Fatalf("rolled-back file /data/should-rollback.md persisted after atomic failure")
		}
		stillAtomicExisting, err := f.s.Read(f.ctx, model.WorkspaceTarget{Path: afterAtomicExisting.Path})
		if err != nil || stillAtomicExisting.ETag != afterAtomicExisting.ETag {
			t.Fatalf("existingAtomic changed despite atomic rollback: %+v %v", stillAtomicExisting, err)
		}
	})
}
