package workspace_test

import (
	"fmt"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWorkspaceFormalFileLinkSchemeCase(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service := workspace.New(store, nil)
		target := save(t, service, "/data/target.md", "target\n")
		suffix := "://files/" + string(target.Node.ID)
		for _, tc := range []struct{ name, scheme string }{{"lower", "morning"}, {"mixed", "MoRnInG"}} {
			t.Run(tc.name, func(t *testing.T) {
				read := save(t, service, "/data/"+tc.name+".md", "[source]("+tc.scheme+suffix+")\n")
				if read.Node.Content != "[source](/data/target.md)\n" || len(read.Links) != 1 || read.Links[0].Input != "morning"+suffix || read.Links[0].Reference != "morning"+suffix {
					t.Fatalf("read %s link: content=%q links=%+v", tc.scheme, read.Node.Content, read.Links)
				}
			})
		}
	})
}

func TestWorkspaceSelfHrefIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := workspace.New(store, nil)
		for _, mode := range []string{"add", "move"} {
			t.Run(mode, func(t *testing.T) {
				p, destination := "/data/self.md", "/data/moved-self.md"
				if mode == "move" {
					p, destination = "/data/move-self.md", "/data/moved-move-self.md"
				}
				raw := "*** Begin Patch\n*** Request ID: " + rid() + "\n*** Add File: " + p + "\n+[self](" + p + ")\n*** End Patch\n"
				if mode == "move" {
					old := save(t, s, "/data/before.md", "before\n")
					raw = fmt.Sprintf("*** Begin Patch\n*** Request ID: %s\n*** Update File: %s\n*** If Match: %s\n*** Move to: %s\n@@\n-before\n+[self](%s)\n*** End Patch\n", rid(), old.Path, old.ETag, p, p)
				}
				r, e := s.ApplyPatch(admin(t), raw)
				if e != nil || r.Status != "committed" {
					t.Fatalf("create: %+v %v", r, e)
				}
				before, e := s.Read(admin(t), model.WorkspaceTarget{Path: p})
				if e != nil {
					t.Fatal(e)
				}
				if r.Items[0].ETag != before.ETag {
					t.Fatalf("create receipt guard differs from display: %s != %s", r.Items[0].ETag, before.ETag)
				}
				r, e = s.Move(admin(t), model.WorkspaceMove{RequestID: rid(), Path: before.Path, IfMatch: before.ETag, Destination: destination})
				if e != nil || r.Status != "committed" {
					t.Fatalf("move: %+v %v", r, e)
				}
				save(t, s, p, "unrelated\n")
				after, e := workspace.New(store, nil).Read(admin(t), model.WorkspaceTarget{Path: destination})
				if e != nil {
					t.Fatal(e)
				}
				if r.Items[0].ETag != after.ETag {
					t.Errorf("move receipt guard differs from display: %s != %s", r.Items[0].ETag, after.ETag)
				}
				if after.Node.Content != "[self]("+destination+")\n" {
					t.Fatalf("committed self href redirected: got %q; want stable self identity at /data/moved-self.md", after.Node.Content)
				}
			})
		}
	})
}
