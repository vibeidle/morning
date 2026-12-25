package workspace_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func admin(t *testing.T) context.Context {
	return auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
}
func rid() string { return uuid.NewV7().String() }
func save(t *testing.T, s *workspace.Service, p, content string) model.WorkspaceNodeView {
	t.Helper()
	r, e := s.WriteFile(admin(t), model.WorkspaceFileWrite{RequestID: rid(), Path: p, IfNoneMatch: "*", Content: content})
	if e != nil || r.Status != "committed" {
		t.Fatalf("save %s: %+v %v", p, r, e)
	}
	v, e := s.Read(admin(t), model.WorkspaceTarget{Path: p})
	if e != nil {
		t.Fatal(e)
	}
	return v
}

func TestWorkspaceFreshLibraryAllowsTopLevelObjects(t *testing.T) {
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		entries, err := s.List(admin(t), model.WorkspaceTarget{Path: "/"}, "", 100)
		if err != nil || len(entries) != 0 {
			t.Fatalf("fresh Library: got %v, err %v", entries, err)
		}
		patch := "*** Begin Patch\n*** Request ID: " + rid() + "\n*** Add Directory: /Folder\n*** Add File: /note.md\n+hello\n*** End Patch"
		written, err := s.ApplyPatch(admin(t), patch)
		if err != nil || written.Status != "committed" {
			t.Fatalf("create top-level directory and document: %+v, %v", written, err)
		}
		table, err := s.CreateTable(admin(t), jsontext.Value(`{"path":"/Tasks.data","fields":[{"name":"Name","kind":"text"}]}`), rid())
		if err != nil || table.Status != "committed" {
			t.Fatalf("create top-level table: %+v, %v", table, err)
		}
		entries, err = workspace.New(store, nil).List(admin(t), model.WorkspaceTarget{Path: "/"}, "", 100)
		kinds := make(map[string]string, len(entries))
		for _, entry := range entries {
			kinds[entry.Path] = entry.Node.Kind
		}
		if err != nil || len(entries) != 3 || kinds["/Folder"] != "directory" || kinds["/Tasks.data"] != "table" || kinds["/note.md"] != "document" {
			t.Fatalf("top-level objects after reload: got %v, err %v", kinds, err)
		}
	})
}

func TestWorkspaceTopLevelFolderLifecycle(t *testing.T) {
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		ctx := admin(t)
		patch := func(sections string) {
			t.Helper()
			result, err := s.ApplyPatch(ctx, "*** Begin Patch\n*** Request ID: "+rid()+"\n*** Atomic: patch\n"+sections+"*** End Patch")
			if err != nil || result.Status != "committed" {
				t.Fatalf("%s: %+v %v", sections, result, err)
			}
		}
		read := func(path string) model.WorkspaceNodeView {
			t.Helper()
			result, err := s.Read(ctx, model.WorkspaceTarget{Path: path})
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		move := func(source, parent model.WorkspaceNodeView, destination string) model.WorkspaceNodeView {
			t.Helper()
			binding := model.WorkspaceBinding{NodeID: source.Node.ID, AdmissionPath: source.Path}
			result, err := s.Move(ctx, model.WorkspaceMove{RequestID: rid(), Ref: &binding, IfMatch: source.ETag, ExpectedPath: &source.Path, Destination: destination, DestinationParentID: &parent.Node.ID})
			if err != nil || result.Status != "committed" {
				t.Fatalf("move %s to %s: %+v %v", source.Path, destination, result, err)
			}
			current := read(destination)
			if current.Node.ID != source.Node.ID {
				t.Fatalf("move replaced identity: got %s, want %s", current.Node.ID, source.Node.ID)
			}
			return current
		}
		patch("*** Add Directory: /Inbox\n*** Add Directory: /Archive\n")
		renamed := move(read("/Inbox"), read("/"), "/Notes")
		moved := move(renamed, read("/Archive"), "/Archive/Notes")
		returned := move(moved, read("/"), "/Notes")
		patch("*** Delete Directory: /Notes\n*** If Match: " + returned.ETag + "\n")
		root, err := s.List(ctx, model.WorkspaceTarget{Path: "/"}, "", 100)
		if err != nil || len(root) != 1 || root[0].Path != "/Archive" {
			t.Fatalf("top-level listing after folder lifecycle: %+v %v", root, err)
		}
	})
}

func TestWorkspacePatchPartialAndReplay(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		files := make([]model.WorkspaceNodeView, 5)
		for i := range files {
			files[i] = save(t, s, fmt.Sprintf("/data/%d.md", i), "Title  \r\nold\nend\r")
		}
		id := rid()
		raw := "*** Begin Patch\n*** Request ID: " + id + "\n"
		for i, f := range files {
			chunk := "@@\n Title\n-old\n+new\n"
			if i == 2 {
				chunk += "@@\n-missing\n+oops\n"
			}
			raw += fmt.Sprintf("*** Update File: %s\n*** If Match: %s\n%s", f.Path, f.ETag, chunk)
		}
		raw += "*** End Patch\n"
		result, e := s.ApplyPatch(admin(t), raw)
		if e != nil || result.Status != "partial" || result.Committed != nil {
			t.Fatalf("partial facts lost: %+v %v", result, e)
		}
		for i, f := range files {
			fresh := workspace.New(store, nil)
			v, e := fresh.Read(admin(t), model.WorkspaceTarget{Path: f.Path})
			if e != nil {
				t.Fatal(e)
			}
			want := "Title  \r\nnew\r\nend\r"
			status := "applied"
			if i == 2 {
				want = f.Node.Content
				status = "failed"
			}
			if v.Node.Content != want || result.Items[i].Status != status {
				t.Fatalf("section %d: content %q status %s", i, v.Node.Content, result.Items[i].Status)
			}
		}
		replay, e := s.ApplyPatch(admin(t), raw)
		if e != nil || replay.Status != "partial" || replay.Items[0].ETag != result.Items[0].ETag {
			t.Fatalf("replay changed commit: %+v %v", replay, e)
		}
	})
}
func TestWorkspacePatchAtomicModes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		for _, mode := range []string{"file", "patch"} {
			p := "/data/" + mode + ".md"
			raw := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Atomic: %s\n*** Add File: %s\n+created\n*** Update File: /data/missing.md\n*** If Match: missing\n@@\n-old\n+new\n*** End Patch\n", rid(), mode, p)
			r, e := s.ApplyPatch(admin(t), raw)
			if e != nil {
				t.Fatal(e)
			}
			_, readErr := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: p})
			if mode == "file" {
				if r.Status != "partial" || readErr != nil || r.Items[0].Status != "applied" {
					t.Fatalf("file facts %+v %v", r, readErr)
				}
			} else {
				if r.Status != "failed" || readErr == nil || r.Items[0].Status != "rolled_back" {
					t.Fatalf("patch rollback %+v %v", r, readErr)
				}
			}
		}
	})
}

func TestWorkspaceReceiptFailureRollsBackContent(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		doc := save(t, s, "/data/receipt.md", "before\n")
		fail := true
		if e := h.Write().Callback().Update().Before("gorm:update").Register("workspace_receipt_failure", func(tx *gorm.DB) {
			if fail && tx.Statement.Table == "workspace_receipts" {
				tx.AddError(fmt.Errorf("synthetic receipt storage failure"))
			}
		}); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			if e := h.Write().Callback().Update().Remove("workspace_receipt_failure"); e != nil {
				t.Error(e)
			}
		})
		id := rid()
		patch := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Update File: %s\n*** If Match: %s\n@@\n-before\n+after\n*** End Patch\n", id, doc.Path, doc.ETag)
		r, e := s.ApplyPatch(admin(t), patch)
		if e == nil {
			t.Fatalf("storage failure hidden: %+v", r)
		}
		fresh, e := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: doc.Path})
		if e != nil || fresh.Node.Content != "before\n" {
			t.Fatalf("content committed without receipt: %+v %v", fresh, e)
		}
		fail = false
		resumed, e := s.ApplyPatch(admin(t), patch)
		if e != nil || resumed.Status != "committed" {
			t.Fatalf("unfinished receipt did not resume: %+v %v", resumed, e)
		}
		replay, e := s.ApplyPatch(admin(t), patch)
		if e != nil || replay.Items[0].ETag != resumed.Items[0].ETag {
			t.Fatalf("replay reapplied: %+v %v", replay, e)
		}
	})
}

func TestWorkspaceInterruptedFileResume(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		a := save(t, s, "/data/first.md", "first\n")
		b := save(t, s, "/data/second.md", "second\n")
		fail := true
		if e := h.Write().Callback().Update().Before("gorm:update").Register("workspace_interrupt_second", func(tx *gorm.DB) {
			node, ok := tx.Statement.Dest.(*model.WorkspaceNode)
			if ok && fail && node.ID == b.Node.ID {
				tx.AddError(fmt.Errorf("synthetic interruption after first section"))
			}
		}); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			if e := h.Write().Callback().Update().Remove("workspace_interrupt_second"); e != nil {
				t.Error(e)
			}
		})
		id := rid()
		patch := fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Update File: %s\n*** If Match: %s\n@@\n+once\n*** End of File\n*** Update File: %s\n*** If Match: %s\n@@\n+once\n*** End of File\n*** End Patch\n", id, a.Path, a.ETag, b.Path, b.ETag)
		atomicPatch := strings.Replace(patch, id, rid()+"\n*** Atomic: patch", 1)
		failed, err := s.ApplyPatch(admin(t), atomicPatch)
		if err != nil || failed.Status != "failed" || failed.Error == nil || failed.Error.Code != "storage_error" || len(failed.Items) != 2 || failed.Items[0].Status != "rolled_back" || failed.Items[1].Status != "failed" {
			t.Fatalf("whole-patch storage failure not recorded: %+v %v", failed, err)
		}
		partial, e := s.ApplyPatch(admin(t), patch)
		if e == nil || partial.Status != "in_progress" || partial.Committed != nil || len(partial.Items) != 2 || partial.Items[0].Status != "applied" || partial.Items[1].Status != "not_executed" {
			t.Fatalf("lost durable section facts: %+v %v", partial, e)
		}
		firstETag := partial.Items[0].ETag
		fail = false
		resumed, e := workspace.New(store, nil).ApplyPatch(admin(t), patch)
		if e != nil || resumed.Status != "committed" || resumed.Items[0].ETag != firstETag {
			t.Fatalf("resume reexecuted applied section: %+v %v", resumed, e)
		}
		for _, v := range []model.WorkspaceNodeView{a, b} {
			current, e := s.Read(admin(t), model.WorkspaceTarget{Path: v.Path})
			if e != nil || current.Node.Content != v.Node.Content+"once\n" {
				t.Fatalf("append duplicated: %+v %v", current, e)
			}
		}
	})
}

func TestWorkspaceRejectedFileReplay(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		addCheck := "ALTER TABLE search_fragments ADD CONSTRAINT accept_text CHECK (text NOT LIKE '%reviewreject%')"
		dropCheck := "ALTER TABLE search_fragments DROP CONSTRAINT accept_text"
		if handle.Backend() == database.SQLite {
			addCheck = "ALTER TABLE search_fragments ADD COLUMN guarded INTEGER CHECK (text NOT LIKE '%reviewreject%')"
			dropCheck = "ALTER TABLE search_fragments DROP COLUMN guarded"
		}
		if err := handle.Write().Exec(addCheck).Error; err != nil {
			t.Fatal(err)
		}
		ctx := admin(t)
		service := workspace.New(store, nil)
		first := save(t, service, "/data/first.md", "before A\n")
		second := save(t, service, "/data/second.md", "before B\n")
		const envelope = "*** Begin Patch\n*** Request ID: %s\n%s*** End Patch\n"
		const appendFile = "*** Update File: %s\n*** If Match: %s\n@@\n+%s\n*** End of File\n"
		id := rid()
		rejected := fmt.Sprintf(appendFile, second.Path, second.ETag, "reviewreject")
		patch := fmt.Sprintf(envelope, id, fmt.Sprintf(appendFile, first.Path, first.ETag, "once")+rejected)
		checkPartial := func(result model.WorkspaceWriteResult, err error) {
			t.Helper()
			if err != nil || !result.Persisted || result.RequestID != id || result.Status != "partial" || result.Committed != nil || len(result.Items) != 2 ||
				result.Items[0].Status != "applied" || result.Items[1].Status != "failed" || result.Items[1].Error == nil || result.Items[1].Error.Code != "storage_error" {
				t.Errorf("want durable partial receipt with second section rejected: %+v, %v", result, err)
			}
		}
		checkPartial(service.ApplyPatch(ctx, patch))
		fresh := workspace.New(store, nil)
		checkPartial(fresh.Receipt(ctx, id))
		checkPartial(fresh.ApplyPatch(ctx, patch))
		checkContent := func(location, want string) {
			t.Helper()
			current, err := fresh.Read(ctx, model.WorkspaceTarget{Path: location})
			if err != nil || current.Node.Content != want {
				t.Errorf("%s: got %q, want %q: %v", location, current.Node.Content, want, err)
			}
		}
		checkContent(second.Path, "before B\n")
		if err := handle.Write().Exec(dropCheck).Error; err != nil {
			t.Fatal(err)
		}
		checkPartial(fresh.ApplyPatch(ctx, patch))
		checkContent(first.Path, "before A\nonce\n")
		checkContent(second.Path, "before B\n")
		corrected, err := fresh.ApplyPatch(ctx, fmt.Sprintf(envelope, rid(), rejected))
		if err != nil || corrected.Status != "committed" {
			t.Fatalf("correcting only the rejected section under a new ID: %+v, %v", corrected, err)
		}
		checkContent(second.Path, "before B\nreviewreject\n")
	})
}

func TestWorkspaceRequestWindowAndConcurrentReplay(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		id := rid()
		request := model.WorkspaceFileWrite{RequestID: id, Path: "/data/once.md", IfNoneMatch: "*", Content: "once\n"}
		results := make(chan model.WorkspaceWriteResult, 2)
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { r, e := s.WriteFile(admin(t), request); results <- r; errs <- e })
		}
		wg.Wait()
		close(results)
		close(errs)
		for e := range errs {
			if e != nil {
				t.Fatal(e)
			}
		}
		etag := ""
		for r := range results {
			if r.Status != "committed" {
				t.Fatalf("concurrent replay: %+v", r)
			}
			if etag != "" && etag != r.Items[0].ETag {
				t.Fatal("replay produced another revision")
			}
			etag = r.Items[0].ETag
		}
		request.Content = "different"
		if _, e := s.WriteFile(admin(t), request); e == nil {
			t.Fatal("same request ID accepted different semantics")
		}
		for _, skew := range []time.Duration{-8 * 24 * time.Hour, 5*time.Minute + time.Second} {
			old := uuid.NewV7()
			ms := uint64(time.Now().Add(skew).UnixMilli())
			for i := 5; i >= 0; i-- {
				old[i] = byte(ms)
				ms >>= 8
			}
			request.RequestID = old.String()
			request.Path = fmt.Sprintf("/data/expired-%d.md", skew)
			if _, e := s.WriteFile(admin(t), request); e == nil {
				t.Fatal("request outside admission window executed")
			}
			if _, e := s.Read(admin(t), model.WorkspaceTarget{Path: request.Path}); e == nil {
				t.Fatal("request outside admission window created content")
			}
		}
	})
}

func TestWorkspaceDirectoryFinalEmptiness(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		raw := "*** Begin Patch\n*** Request ID: " + rid() + "\n*** Atomic: patch\n*** Add Directory: /data/remove\n*** Add File: /data/remove/child.md\n+child\n*** End Patch\n"
		r, e := s.ApplyPatch(admin(t), raw)
		if e != nil || r.Status != "committed" {
			t.Fatalf("create directory: %+v %v", r, e)
		}
		dir, e := s.Read(admin(t), model.WorkspaceTarget{Path: "/data/remove"})
		if e != nil {
			t.Fatal(e)
		}
		child, e := s.Read(admin(t), model.WorkspaceTarget{Path: "/data/remove/child.md"})
		if e != nil {
			t.Fatal(e)
		}
		raw = fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Atomic: patch\n*** Delete File: %s\n*** If Match: %s\n*** Delete Directory: %s\n*** If Match: %s\n*** End Patch\n", rid(), child.Path, child.ETag, dir.Path, dir.ETag)
		r, e = s.ApplyPatch(admin(t), raw)
		if e != nil || r.Status != "committed" {
			t.Fatalf("own child deletion invalidated admitted directory guard: %+v %v", r, e)
		}
		if _, e := s.Read(admin(t), model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: dir.Node.ID, AdmissionPath: dir.Path}}); e == nil {
			t.Fatal("directory survived final empty deletion")
		}
	})
}

func TestWorkspaceFiveFileContextVariants(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		for _, variant := range []string{"whitespace", "deletion", "ambiguous"} {
			docs := make([]model.WorkspaceNodeView, 5)
			for i := range docs {
				body := "Context  \r\nold\nend\r"
				if i == 2 && variant == "deletion" {
					body = "Context  \r\nold \nend\r"
				}
				if i == 2 && variant == "ambiguous" {
					body = "Context\nold\nContext\nold\n"
				}
				docs[i] = save(t, s, fmt.Sprintf("/data/%s%d.md", variant, i), body)
			}
			raw := "*** Begin Patch\n*** Request ID: " + rid() + "\n"
			for _, doc := range docs {
				raw += fmt.Sprintf("*** Update File: %s\n*** If Match: %s\n@@\n Context\n-old\n+new\n", doc.Path, doc.ETag)
			}
			raw += "*** End Patch\n"
			r, e := s.ApplyPatch(admin(t), raw)
			if e != nil {
				t.Fatal(e)
			}
			wantStatus := "partial"
			if variant == "whitespace" {
				wantStatus = "committed"
			}
			if r.Status != wantStatus {
				t.Fatalf("%s outcome %+v", variant, r)
			}
			for i, doc := range docs {
				v, e := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: doc.Path})
				if e != nil {
					t.Fatal(e)
				}
				want := "Context  \r\nnew\r\nend\r"
				status := "applied"
				if i == 2 && variant != "whitespace" {
					want = doc.Node.Content
					status = "failed"
				}
				if v.Node.Content != want || r.Items[i].Status != status {
					t.Fatalf("%s section %d: %q %+v", variant, i, v.Node.Content, r.Items[i])
				}
			}
		}
	})
}

func TestWorkspaceGuardsAndAdmissionBudgets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s := workspace.New(store, nil)
		doc := save(t, s, "/data/guard.md", "old\nother paragraph\n")
		edit, e := s.WriteFile(admin(t), model.WorkspaceFileWrite{RequestID: rid(), Path: doc.Path, IfMatch: doc.ETag, Content: "old\nUI changed paragraph\n"})
		if e != nil || edit.Status != "committed" {
			t.Fatalf("UI save %+v %v", edit, e)
		}
		r, e := s.ApplyPatch(admin(t), fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Update File: %s\n*** If Match: %s\n@@\n-old\n+agent\n*** End Patch\n", rid(), doc.Path, doc.ETag))
		if e != nil || r.Status != "failed" || r.Items[0].Error.Code != "etag_conflict" {
			t.Fatalf("implicit rebase: %+v %v", r, e)
		}
		fresh, e := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: doc.Path})
		if e != nil || fresh.Node.Content != "old\nUI changed paragraph\n" {
			t.Fatalf("stale write visible: %+v %v", fresh, e)
		}
		other := save(t, s, "/data/other.md", "other\n")
		moved, e := s.Move(admin(t), model.WorkspaceMove{RequestID: rid(), Path: other.Path, IfMatch: other.ETag, Destination: doc.Path})
		if e != nil || moved.Status != "failed" || moved.Error.Code != "key_conflict" {
			t.Fatalf("move overwrote: %+v %v", moved, e)
		}
		added, e := s.WriteFile(admin(t), model.WorkspaceFileWrite{RequestID: rid(), Path: doc.Path, IfNoneMatch: "*", Content: "overwrite"})
		if e != nil || added.Status != "failed" {
			t.Fatalf("add overwrote: %+v %v", added, e)
		}
		if _, e := s.ApplyPatch(admin(t), "*** Begin Patch\n*** Request ID: "+rid()+"\n*** Delete Directory: /\n*** If Match: root\n*** End Patch"); e == nil || !strings.Contains(e.Error(), "permission_denied") {
			t.Fatalf("Library root mutation: %v", e)
		}
		replay, e := s.WriteFile(admin(t), model.WorkspaceFileWrite{RequestID: edit.RequestID, Path: doc.Path, IfMatch: doc.ETag, Content: "old\nUI changed paragraph\n"})
		if e != nil || replay.Status != "committed" {
			t.Fatalf("replay failed: %+v %v", replay, e)
		}
	})
}

func TestWorkspaceSemanticPatchReplay(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		patch := "*** Begin Patch\n*** Request ID: " + rid() + "\n*** Add File: /data/semantic.md\n+once\n*** End Patch\n"
		first, e := s.ApplyPatch(admin(t), patch)
		if e != nil || first.Status != "committed" {
			t.Fatalf("first: %+v %v", first, e)
		}
		explicit := strings.Replace(patch, "*** Add File:", "*** Atomic: file\n*** Add File:", 1)
		replay, e := s.ApplyPatch(admin(t), strings.ReplaceAll(explicit, "\n", "\r\n"))
		if e != nil || replay.Status != "committed" || replay.Items[0].ETag != first.Items[0].ETag {
			t.Fatalf("same semantic patch conflicted: %+v %v", replay, e)
		}
		removed, e := s.ApplyPatch(admin(t), fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Delete File: /data/semantic.md\n*** If Match: %s\n*** End Patch\n", rid(), first.Items[0].ETag))
		if e != nil || removed.Status != "committed" {
			t.Fatalf("delete %+v %v", removed, e)
		}
		replay, e = s.ApplyPatch(admin(t), patch)
		if e != nil || !replay.CurrentResourceMissing || replay.Items[0].ETag != first.Items[0].ETag {
			t.Fatalf("deleted replay lost original facts: %+v %v", replay, e)
		}

	})
}
