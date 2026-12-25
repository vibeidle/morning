package file

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// answeringChannels models online Channels where one positive answer wins discovery, like a proxy fallback that returns 200.
type answeringChannels struct {
	ChannelFiles
	mu     sync.Mutex
	answer base.ChannelID
	bodies map[base.ChannelID]string
}

func (c *answeringChannels) answerWith(id base.ChannelID) {
	c.mu.Lock()
	c.answer = id
	c.mu.Unlock()
}

func (c *answeringChannels) DiscoverFiles(_ context.Context, refs []mediaref.Reference, hint base.ChannelID) ([]model.FileOwner, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]model.FileOwner, len(refs))
	for i := range out {
		switch {
		case hint != "" && c.bodies[hint] != "":
			out[i].ChannelID = hint
		case c.answer != "":
			out[i].ChannelID = c.answer
		default:
			out[i].Error = model.FileErrorNotFound
		}
	}
	return out, nil
}

func (c *answeringChannels) OpenFile(_ context.Context, id base.ChannelID, _ mediaref.Reference) (*http.Response, error) {
	c.mu.Lock()
	body, ok := c.bodies[id]
	c.mu.Unlock()
	if !ok {
		return nil, errors.ErrNotFound
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1, Header: http.Header{}}, nil
}

func (c *answeringChannels) ResolveFiles(_ context.Context, _ base.ChannelID, refs []mediaref.Reference) ([]model.FileAddress, error) {
	out := make([]model.FileAddress, len(refs))
	for i, ref := range refs {
		out[i] = model.FileAddress{Ref: ref.String(), URL: "/files/" + ref.FilePath()}
	}
	return out, nil
}

func (c *answeringChannels) LocalFile(context.Context, string) (string, int64, string, error) {
	return "", 0, "", nil
}

func (c *answeringChannels) GetFile(ctx context.Context, id base.ChannelID, _ string, ref mediaref.Reference, _ http.Header) (*http.Response, error) {
	return c.OpenFile(ctx, id, ref)
}

// neighbourLinks holds every file on one linked instance; a search that already visited it cannot reach it.
type neighbourLinks struct{ holder base.MorningID }

func (l neighbourLinks) DiscoverFiles(_ context.Context, q model.FileQuery) ([]model.FileLocation, error) {
	out := make([]model.FileLocation, len(q.Refs))
	for i := range out {
		if slices.Contains(q.Visited, l.holder) {
			out[i].Error = model.FileErrorNotFound
		} else {
			out[i] = model.FileLocation{Found: true, InstanceID: l.holder}
		}
	}
	return out, nil
}

func (neighbourLinks) GetFile(context.Context, base.MorningID, string, mediaref.Reference, http.Header) (*http.Response, error) {
	return nil, errors.ErrUnavailable
}

// A lookup that inherited link ancestry skipped part of the graph, so its miss must not hide a file held elsewhere.
func TestPartialLookupMissIsNotCached(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		holder := base.NewMorningID()
		s.SetLinks(neighbourLinks{holder: holder})
		raw := "media://" + string(base.NewFileID())
		partial := linkcontext.WithVisited(t.Context(), []base.MorningID{base.NewMorningID(), holder})
		if _, err := s.Lookup(partial, raw, ""); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("partial search should not reach the skipped holder: %v", err)
		}
		row, err := s.Lookup(t.Context(), raw, "")
		if err != nil || row.RemoteID != holder {
			t.Fatalf("full lookup after a partial miss = %+v %v; a partial miss entered the negative cache", row, err)
		}
	})
}

// Discovery answers locate a file for one read; the first answering Channel never becomes its permanent owner.
func TestDiscoveredOwnerIsNotPersisted(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		fallback, owner := base.NewChannelID(), base.NewChannelID()
		channels := &answeringChannels{answer: fallback, bodies: map[base.ChannelID]string{fallback: "fallback page", owner: "owner bytes"}}
		s.SetResolver(channels, "", 0)
		id := base.NewFileID()
		raw := "media://" + string(id) + ".png"
		row, err := s.Lookup(t.Context(), raw, "")
		if err != nil || row.ChannelID != fallback {
			t.Fatalf("broadcast lookup = %+v %v", row, err)
		}
		if _, err := s.ResolveWithOptions(t.Context(), []string{raw}, model.ResolveOptions{OwnerHint: fallback}); err != nil {
			t.Fatal(err)
		}
		if persisted, err := store.File(t.Context(), id); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("a discovery answer became permanent ownership: %+v %v", persisted, err)
		}
		channels.answerWith(owner)
		response, err := s.Open(t.Context(), raw, "")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if string(body) != "owner bytes" {
			t.Fatalf("later read kept an earlier answer: %q", body)
		}
	})
}

// The Channel that delivered a message is its references' source, so a positive answer from it is recorded as ownership.
func TestSourceChannelOwnershipIsRegistered(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		fallback, source := base.NewChannelID(), base.NewChannelID()
		channels := &answeringChannels{answer: fallback, bodies: map[base.ChannelID]string{fallback: "fallback page", source: "source bytes"}}
		s.SetResolver(channels, "", 0)
		id := base.NewFileID()
		raw := "media://" + string(id)
		response, err := s.Open(t.Context(), raw, source)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		persisted, err := store.File(t.Context(), id)
		if err != nil || persisted.ChannelID != source {
			t.Fatalf("source ownership = %+v %v", persisted, err)
		}
		row, err := s.Lookup(t.Context(), raw, "")
		if err != nil || row.ChannelID != source {
			t.Fatalf("registered owner was rediscovered: %+v %v", row, err)
		}
	})
}

// fallbackSource declares no file.resolve and answers every file path, like a web app whose router falls back to its index page.
type fallbackSource struct{}

func (fallbackSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "fixture", AccountID: "path-fallback"}, nil
}

func (fallbackSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, "<html>index</html>")
	}
}

// A HEAD 200 from the inbound source only locates the file for that read; the source that confirms it through file.resolve owns it.
func TestHeadProbeFromSourceIsNotOwnership(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		s, channels := recordService(t, store)
		holder := &recordSource{id: string(base.NewFileID()), data: "the real bytes"}
		channeltest.Connect(t, channels, fallbackSource{}, nil)
		channeltest.Connect(t, channels, holder, nil)
		rows, err := channels.ListChannels(ctx, model.Page{Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]base.ChannelID{}
		for _, row := range rows {
			ids[row.AccountID] = row.ID
		}
		raw := "media://" + holder.id

		located, err := s.Lookup(ctx, raw, ids["path-fallback"])
		if err != nil || located.ChannelID != ids["path-fallback"] || !located.Located {
			t.Fatalf("probe answer = %+v, %v; want a located answer from the inbound source", located, err)
		}
		if stored, err := s.db.File(ctx, base.FileID(holder.id)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("HEAD-only answer persisted owner %+v, %v", stored, err)
		}

		response, err := s.Open(ctx, raw, ids[holder.id])
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || string(body) != holder.data {
			t.Fatalf("read after the holder confirmed the file = %q, %v", body, err)
		}
		if stored, err := s.db.File(ctx, base.FileID(holder.id)); err != nil || stored.ChannelID != ids[holder.id] {
			t.Fatalf("owner after confirmation = %+v, %v; want %s", stored, err, ids[holder.id])
		}
	})
}
