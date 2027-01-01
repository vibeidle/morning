package library

import (
	"fmt"
	"strings"
	"testing"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestLinksPostParseASTFallbackSpaceAndParens(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		writeDoc := func(p, body string) model.LibraryNodeView {
			t.Helper()
			res, err := f.s.WriteFile(f.ctx, model.LibraryFileWrite{
				RequestID:   uuid.NewV7().String(),
				Path:        p,
				IfNoneMatch: "*",
				Content:     body,
			})
			if err != nil || res.Status != "committed" {
				t.Fatalf("WriteFile(%s): %+v %v", p, res, err)
			}
			v, err := f.s.Read(f.ctx, model.LibraryTarget{Path: p})
			if err != nil {
				t.Fatal(err)
			}
			return v
		}

		storedContent := func(id base.LibraryNodeID) string {
			t.Helper()
			var n model.LibraryNode
			if err := h.Read().First(&n, "id = ?", id).Error; err != nil {
				t.Fatal(err)
			}
			return n.Content
		}

		spaceDoc := writeDoc("/collections/Foo Bar/表", "space doc\n")
		spaceParenDoc := writeDoc("/collections/Foo (v2)/表", "space paren doc\n")
		tightParenDoc := writeDoc("/collections/Foo(v2)/表", "tight paren doc\n")
		titleTarget := writeDoc("/doc", "title target\n")
		fullwidthDoc := writeDoc("/collections/客户（v2）/表", "fullwidth paren doc\n")

		content := strings.Join([]string{
			"1. [a](/collections/Foo Bar/表)",
			"2. [a](</collections/Foo Bar/表>)",
			"3. [a](/collections/Foo (v2)/表)",
			"4. [a](/collections/Foo(v2)/表)",
			`5. [a](/doc "title")`,
			"6. [a](/collections/客户（v2）/表)",
			`7. [a](/collections/Foo \(v2\)/表)`,
			"8. [a](/collections/Missing Dir/表)",
			`9. [label \] here](/collections/Foo Bar/表)`,
			"10. [[tag] title](/collections/Foo Bar/表)",
			"11. Inline code: `[a](/collections/Foo Bar/表)`",
			"",
			"```markdown",
			"[a](/collections/Foo Bar/表)",
			"[a](/collections/Foo (v2)/表)",
			"```",
			"",
			"    [a](/collections/Foo Bar/表)",
			"",
			"(see [a](/collections/Foo (v2)/表))",
		}, "\n")

		note := writeDoc("/reports/index", content)
		raw := storedContent(note.Node.ID)
		lines := strings.Split(raw, "\n")

		wantSpaceURI := "morning://files/" + string(spaceDoc.Node.ID)
		wantSpaceParenURI := "morning://files/" + string(spaceParenDoc.Node.ID)
		wantTightParenURI := "morning://files/" + string(tightParenDoc.Node.ID)
		wantTitleURI := "morning://files/" + string(titleTarget.Node.ID)
		wantFullwidthURI := "morning://files/" + string(fullwidthDoc.Node.ID)

		checks := []struct {
			idx  int
			want string
		}{
			{0, fmt.Sprintf("1. [a](%s)", wantSpaceURI)},
			{1, fmt.Sprintf("2. [a](%s)", wantSpaceURI)},
			{2, fmt.Sprintf("3. [a](%s)", wantSpaceParenURI)},
			{3, fmt.Sprintf("4. [a](%s)", wantTightParenURI)},
			{4, fmt.Sprintf(`5. [a](%s "title")`, wantTitleURI)},
			{5, fmt.Sprintf("6. [a](%s)", wantFullwidthURI)},
			{6, fmt.Sprintf("7. [a](%s)", wantSpaceParenURI)},
			{7, "8. [a](/collections/Missing Dir/表)"},
			{8, fmt.Sprintf(`9. [label \] here](%s)`, wantSpaceURI)},
			{9, fmt.Sprintf("10. [[tag] title](%s)", wantSpaceURI)},
			{10, "11. Inline code: `[a](/collections/Foo Bar/表)`"},
			{13, "[a](/collections/Foo Bar/表)"},
			{14, "[a](/collections/Foo (v2)/表)"},
			{17, "    [a](/collections/Foo Bar/表)"},
			{19, fmt.Sprintf("(see [a](%s))", wantSpaceParenURI)},
		}
		for _, tc := range checks {
			if tc.idx >= len(lines) {
				t.Fatalf("missing line %d in stored content:\n%s", tc.idx, raw)
			}
			if lines[tc.idx] != tc.want {
				t.Errorf("line %d:\n got: %q\nwant: %q", tc.idx, lines[tc.idx], tc.want)
			}
		}

		if !strings.Contains(note.Node.Content, "1. [a](/collections/Foo%20Bar/") {
			t.Errorf("displayed line 1 missing escaped path: %s", note.Node.Content)
		}
		if !strings.Contains(note.Node.Content, "2. [a](/collections/Foo%20Bar/") || strings.Contains(note.Node.Content, "<morning://") {
			t.Errorf("displayed line 2 kept angle brackets or bad path: %s", note.Node.Content)
		}
		if !strings.Contains(note.Node.Content, "3. [a](/collections/Foo%20%28v2%29/") {
			t.Errorf("displayed line 3 missing escaped parens: %s", note.Node.Content)
		}
		if !strings.Contains(note.Node.Content, `5. [a](/doc "title")`) {
			t.Errorf("displayed line 5 broke title link: %s", note.Node.Content)
		}
	})
}

func TestLinksFallbackPreflightDetectsForwardDependency(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		for _, dir := range []string{"/reports", "/collections", "/collections/Foo Bar"} {
			res, err := f.s.ApplyPatch(f.ctx, fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Add Directory: %s\n*** End Patch\n", uuid.NewV7().String(), dir))
			if err != nil || res.Status != "committed" {
				t.Fatalf("mkdir %s: %+v %v", dir, res, err)
			}
		}

		patch := strings.Join([]string{
			"*** Begin Patch",
			"*** Request ID: " + uuid.NewV7().String(),
			"*** Atomic: file",
			"*** Add File: /reports/summary",
			"+See [table](/collections/Foo Bar/表)",
			"*** Add File: /collections/Foo Bar/表",
			"+hello",
			"*** End Patch",
			"",
		}, "\n")
		res, err := f.s.ApplyPatch(f.ctx, patch)
		if err == nil && res.Status == "committed" {
			t.Fatalf("expected requires_atomic_patch preflight failure, got committed: %+v", res)
		}
		failure := business(err)
		if failure == nil {
			failure = res.Error
		}
		if failure == nil || failure.Code != "requires_atomic_patch" {
			t.Fatalf("expected requires_atomic_patch error, got err=%v res=%+v", err, res)
		}
	})
}

func TestLinksBindAmpersandFilesAndSpacesToExactNodes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		writeDoc := func(p, body string) model.LibraryNodeView {
			t.Helper()
			res, err := f.s.WriteFile(f.ctx, model.LibraryFileWrite{
				RequestID:   uuid.NewV7().String(),
				Path:        p,
				IfNoneMatch: "*",
				Content:     body,
			})
			if err != nil || res.Status != "committed" {
				t.Fatalf("WriteFile(%s): %+v %v", p, res, err)
			}
			v, err := f.s.Read(f.ctx, model.LibraryTarget{Path: p})
			if err != nil {
				t.Fatal(err)
			}
			return v
		}

		storedContent := func(id base.LibraryNodeID) string {
			t.Helper()
			var content string
			if err := store.LibrarySnapshot(f.ctx, func(tx *db.LibraryTx) error {
				node, err := tx.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: id}})
				if err != nil {
					return err
				}
				content = node.Content
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return content
		}

		docAmp := writeDoc("/R&D.md", "amp target")
		docSpace := writeDoc("/R&D 计划.md", "space amp target")
		docEntity := writeDoc("/R&amp;D.md", "literal entity target")

		const body = "[内联](/R&D.md) [空格](/R&D 计划.md) [引用][k] [转义](/R&amp;D.md)\n\n[k]: /R&D.md\n"
		note := writeDoc("/index.md", body)
		raw := storedContent(note.Node.ID)

		wantAmpURI := "morning://files/" + string(docAmp.Node.ID)
		wantSpaceURI := "morning://files/" + string(docSpace.Node.ID)
		wrongEntityURI := "morning://files/" + string(docEntity.Node.ID)

		if strings.Contains(raw, wrongEntityURI) {
			t.Fatalf("ampersand links misbound to /R&amp;D.md (%s):\n%s", wrongEntityURI, raw)
		}
		wantStored := fmt.Sprintf("[内联](%s) [空格](%s) [引用][k] [转义](%s)\n\n[k]: %s\n", wantAmpURI, wantSpaceURI, wantAmpURI, wantAmpURI)
		if raw != wantStored {
			t.Fatalf("stored content mismatch:\ngot:\n%s\nwant:\n%s", raw, wantStored)
		}
		if !strings.Contains(note.Node.Content, "[内联](/R&D.md)") || !strings.Contains(note.Node.Content, "[空格](/R&D%20%E8%AE%A1%E5%88%92.md)") {
			t.Fatalf("displayed content mismatch:\n%s", note.Node.Content)
		}
	})
}
