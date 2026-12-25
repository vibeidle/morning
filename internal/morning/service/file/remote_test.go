package file

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestFileQueryDeduplication(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		id := base.NewFileID()
		q := model.FileQuery{ID: rand.Text(), Visited: []base.MorningID{base.NewMorningID()}, Deadline: time.Now().Add(time.Second), Refs: []string{"media://" + string(id)}}
		check := func(found bool, reason string) {
			t.Helper()
			result, err := s.QueryFiles(t.Context(), q)
			if err != nil || len(result) != 1 || result[0].Found != found || result[0].Error != reason {
				t.Fatalf("query = %+v %v", result, err)
			}
		}
		check(false, model.FileErrorNotFound)
		if _, err := s.Upload(t.Context(), &model.File{ID: id, Name: "synthetic.txt"}, strings.NewReader("synthetic")); err != nil {
			t.Fatal(err)
		}
		check(false, model.FileErrorNotFound)
		q.ID = rand.Text()
		check(true, "")
		q.ID = rand.Text()
		q.Visited = append(q.Visited, s.instanceID)
		check(false, model.FileErrorNotFound)
		q.ID = rand.Text()
		q.Visited = q.Visited[:1]
		q.Deadline = time.Now().Add(-time.Second)
		check(false, model.FileErrorOffline)
		q.Refs = []string{"https://example.test/not-a-file-id"}
		if _, err := s.QueryFiles(t.Context(), q); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("non-FileID query: %v", err)
		}
	})
}

func TestFileDiscoveryInheritsByteRequestAncestry(t *testing.T) {
	t.Parallel()
	local, previous := base.NewMorningID(), base.NewMorningID()
	s := &Service{instanceID: local}
	ctx := linkcontext.WithVisited(t.Context(), []base.MorningID{previous, local})
	query, cancel := s.queryContext(ctx)
	defer cancel()
	q, ok := query.Value(fileQueryKey{}).(model.FileQuery)
	if !ok || len(q.Visited) != 2 || q.Visited[0] != previous || q.Visited[1] != local || q.ID == "" || q.Deadline.IsZero() {
		t.Fatalf("byte discovery lost ancestry: %+v", q)
	}
}
