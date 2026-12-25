package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

type staticOrphanProvider struct {
	reasons map[string]string
}

func (p staticOrphanProvider) Agent() string        { return "claude" }
func (p staticOrphanProvider) WatchPaths() []string { return nil }
func (p staticOrphanProvider) Discover(context.Context) (scan.DiscoveryResult, error) {
	return scan.DiscoveryResult{
		Groups:        []scan.Group{{Key: "s1", OwnerID: "claude:s1"}},
		OrphanReasons: p.reasons,
	}, nil
}
func (p staticOrphanProvider) DiscoverPlaceholder(context.Context, scan.Group) *store.SessionPlaceholder {
	return nil
}
func (p staticOrphanProvider) ResolveFiles(context.Context, []string) ([]scan.Group, error) {
	return nil, nil
}
func (p staticOrphanProvider) ResolveOwner(context.Context, string) (scan.Group, bool, error) {
	return scan.Group{}, false, nil
}
func (p staticOrphanProvider) ParseGroup(context.Context, scan.Group, *scan.ParseContext) (scan.ParseResult, error) {
	return scan.ParseResult{Unchanged: true}, nil
}
func (p staticOrphanProvider) EvictGroup(string) {}

func TestDiagnosticsIncludesProviderOrphans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	local, err := store.Open(ctx, t.TempDir(), "test-scope", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = local.Close() }()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := local.CommitBatch(ctx, []*store.SessionWrite{{
		OwnerID:         "claude:s1",
		NativeID:        "s1",
		LastMessageTime: at,
		Payload:         []byte(`{"agent":"claude","nativeSessionID":"s1"}`),
		Messages: []store.MessageWrite{{
			ID:         "m1",
			SourceTime: at,
			Type:       "text",
		}},
		Subsessions: []store.SubsessionWrite{{
			ID:           "child-a",
			NativeID:     "child-a",
			OrphanReason: "link_key_missing",
		}},
		Sources: []store.SourceFile{{
			LogicalID:      "s1",
			Path:           "/tmp/s1.jsonl",
			Format:         "jsonl",
			Generation:     1,
			SkippedRecords: 2,
		}},
	}}, false); err != nil {
		t.Fatalf("commit projection: %v", err)
	}
	prov := staticOrphanProvider{reasons: map[string]string{
		"child-b": "parent_missing",
		"child-c": "parent_missing",
	}}
	scheduler := scan.NewScheduler(local, []scan.Provider{prov}, nil, nil, scan.RealClock{}, zerolog.Nop())
	if err := scheduler.Poll(ctx, scan.ModeActive); err != nil {
		t.Fatalf("poll: %v", err)
	}
	status := (&server{store: local, scanner: scheduler}).status(ctx)
	if status.Diagnostics.Orphans == nil || *status.Diagnostics.Orphans != 3 {
		t.Fatalf("orphans = %v, want 3 (1 persisted + 2 provider)", status.Diagnostics.Orphans)
	}
	if status.Diagnostics.SkippedRecords == nil || *status.Diagnostics.SkippedRecords != 2 {
		t.Fatalf("skippedRecords = %v, want 2", status.Diagnostics.SkippedRecords)
	}
	reasons := status.Diagnostics.OrphanReasons
	if reasons["link_key_missing"] != 1 || reasons["provider:claude:parent_missing"] != 2 {
		t.Fatalf("orphan reasons = %+v, want distinct persisted and provider sources", reasons)
	}
}
