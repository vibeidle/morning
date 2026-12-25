package script

import (
	"context"
	"encoding/json/v2"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	morningdb "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// Two writes in one execute that omit requestID must land as two writes, and replaying the same invocation must reuse their IDs.
func TestExecuteWritesDeriveDistinctReplayableRequestIDs(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, catalog, _, _, ctx := fixture(t, h, func(registry *agenttool.Registry, catalog *morningtool.Catalog, a *accounts) {
			if err := registry.Register(morningtool.WorkspaceEntries(a, workspace.New(morningdb.New(h), catalog))...); err != nil {
				t.Fatal(err)
			}
		})
		code := `export default prefix => [
			morning.call("doc.write", {path: "/" + prefix + "-first.md", content: "one"}).requestID,
			morning.call("doc.write", {path: "/" + prefix + "-second.md", content: "two"}).requestID,
		]`
		run := func(ctx context.Context, prefix string) []string {
			t.Helper()
			r, err := s.Run(ctx, runtime.Request{Filename: "fixture.ts", Code: code, Input: []byte(`"` + prefix + `"`)})
			if err != nil {
				t.Fatal(r, err)
			}
			var ids []string
			if err := json.Unmarshal(r.Output, &ids); err != nil || len(ids) != 2 {
				t.Fatal(string(r.Output), err)
			}
			return ids
		}
		origin := model.WithRequestOrigin(ctx, string(base.NewAgentEntryID()), "provider-call-1")
		first := run(origin, "agent")
		if first[0] == first[1] {
			t.Fatalf("two writes in one execute share requestID %s; the second write would be swallowed as a replay", first[0])
		}
		for _, path := range []string{"/agent-first.md", "/agent-second.md"} {
			if _, err := catalog.Call(ctx, "doc.read", "", []byte(`{"path":"`+path+`"}`)); err != nil {
				t.Fatalf("%s was not written: %v", path, err)
			}
		}
		if again := run(origin, "agent"); again[0] != first[0] || again[1] != first[1] {
			t.Fatalf("replaying the same invocation derived new request IDs %v, want %v", again, first)
		}
		plain := run(ctx, "plain")
		other := run(ctx, "other")
		if plain[0] == plain[1] || other[0] == other[1] || plain[0] == other[0] || plain[0] == first[0] {
			t.Fatalf("non-Agent writes collided: %v %v %v", first, plain, other)
		}
	})
}
