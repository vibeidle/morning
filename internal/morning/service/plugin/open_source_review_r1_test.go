package plugin

import (
	"archive/tar"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func buildTarGzFromBundleAtPrefix(t *testing.T, prefix string, b model.PluginBundle) []byte {
	t.Helper()
	rawManifest, err := json.Marshal(b.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	entries := []struct {
		header tar.Header
		body   []byte
	}{
		{header: tar.Header{Name: prefix + "/plugin.json"}, body: rawManifest},
	}
	for rel, body := range b.Files {
		entries = append(entries, struct {
			header tar.Header
			body   []byte
		}{
			header: tar.Header{Name: prefix + "/" + rel},
			body:   body,
		})
	}
	return buildCustomTarGz(t, entries)
}

func TestReviewR1M1PinnedTagContentChangeRequiresReapproval(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(false)

		b1 := makeSkillBundle("example", "1.0.0", "Example skill")
		b2 := makeSkillBundle("example", "1.0.0", "Example skill")
		b2.Files["skills/s1.md"] = []byte("# example 1.0.0 mutated\n")
		b3 := makeSkillBundle("example", "1.0.0", "Example skill")
		b3.Files["skills/s1.md"] = []byte("# example 1.0.0 third\n")

		var currentArchive atomic.Value
		currentArchive.Store(buildTarGzFromBundleAtPrefix(t, "repo-v1.0.0", b1))

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/org/demo/releases/tags/v1.0.0":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"assets":[]}`))
			case "/org/demo/tar.gz/refs/tags/v1.0.0":
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(currentArchive.Load().([]byte))
			case "/org/demo/releases/latest":
				http.Redirect(w, r, srv.URL+"/org/demo/releases/tag/v1.0.0", http.StatusFound)
			case "/org/demo/releases.atom":
				w.WriteHeader(http.StatusNotFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		f.service.sources = sourceResolver{
			githubAPI:     srv.URL,
			githubArchive: srv.URL,
			githubWeb:     srv.URL,
		}

		preview1, err := f.service.PreviewSource(f.ctx, "github:org/demo#v1.0.0")
		if err != nil {
			t.Fatalf("PreviewSource initial: %v", err)
		}
		if _, err := f.service.InstallSourceWithOptions(f.ctx, "github:org/demo#v1.0.0", model.PluginInstallSourceOptions{
			ApprovedDigest: preview1.Digest,
		}); err != nil {
			t.Fatalf("initial pinned tag install: %v", err)
		}
		row1, err := f.store.PluginPackage(f.ctx, "example")
		if err != nil || !row1.Enabled || row1.Digest != preview1.Digest || row1.ApprovedBy == "" {
			t.Fatalf("initial installed row mismatch: %+v err=%v", row1, err)
		}

		currentArchive.Store(buildTarGzFromBundleAtPrefix(t, "repo-v1.0.0", b2))
		preview2, err := f.service.PreviewSource(f.ctx, "github:org/demo#v1.0.0")
		if err != nil || preview2.Digest == preview1.Digest {
			t.Fatalf("PreviewSource mutated: digest=%q err=%v", preview2.Digest, err)
		}

		if _, err := f.service.InstallSource(f.ctx, "github:org/demo#v1.0.0"); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("expected ErrApprovalRequired on mutated pinned tag reinstall, got: %v", err)
		}
		rowAfterReject, err := f.store.PluginPackage(f.ctx, "example")
		if err != nil || !rowAfterReject.Enabled || rowAfterReject.Digest != preview1.Digest {
			t.Fatalf("original package must remain active after rejected reinstall: %+v err=%v", rowAfterReject, err)
		}

		if _, err := f.service.InstallSourceWithOptions(f.ctx, "github:org/demo#v1.0.0", model.PluginInstallSourceOptions{
			ApprovedDigest: preview1.Digest,
		}); !errors.Is(err, errDigestMismatch) {
			t.Fatalf("replaying old approvedDigest must fail with errDigestMismatch, got: %v", err)
		}

		caps1, err := json.Marshal(ExtractCapabilities(b1, preview1.Digest, scanBundle(b1), nil), json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		staleHostCtx := morningtool.WithHostApprovedPluginTargets(f.ctx, "admin", []model.ApprovedPluginTarget{{
			Name:         "example",
			Digest:       preview1.Digest,
			Capabilities: jsontext.Value(caps1),
		}})
		if _, err := f.service.InstallSource(staleHostCtx, "github:org/demo#v1.0.0"); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("stale host approval token must be rejected with ErrApprovalRequired, got: %v", err)
		}

		swDry, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{
			Target: "v1.0.0",
			DryRun: true,
		})
		if err != nil || !swDry.ApprovalRequired || swDry.Digest != preview2.Digest {
			t.Fatalf("SwitchPluginVersion dryRun on mutated pinned tag mismatch: %+v err=%v", swDry, err)
		}
		if _, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{
			Target: "v1.0.0",
		}); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("SwitchPluginVersion without digest on mutated pinned tag must require approval, got: %v", err)
		}
		if _, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{
			Target:         "v1.0.0",
			ApprovedDigest: preview1.Digest,
		}); !errors.Is(err, errDigestMismatch) {
			t.Fatalf("SwitchPluginVersion with stale digest must fail with errDigestMismatch, got: %v", err)
		}
		swOK, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{
			Target:         "v1.0.0",
			ApprovedDigest: preview2.Digest,
		})
		if err != nil || !swOK.Switched {
			t.Fatalf("SwitchPluginVersion with new digest failed: %+v err=%v", swOK, err)
		}
		row2, err := f.store.PluginPackage(f.ctx, "example")
		if err != nil || !row2.Enabled || row2.Digest != preview2.Digest {
			t.Fatalf("expected updated digest after confirmed switch, got %+v err=%v", row2, err)
		}

		currentArchive.Store(buildTarGzFromBundleAtPrefix(t, "repo-v1.0.0", b3))
		preview3, err := f.service.PreviewSource(f.ctx, "github:org/demo#v1.0.0")
		if err != nil {
			t.Fatalf("PreviewSource third: %v", err)
		}
		if _, err := f.service.InstallSourceWithOptions(f.ctx, "github:org/demo#v1.0.0", model.PluginInstallSourceOptions{
			ApprovedDigest: preview3.Digest,
		}); err != nil {
			t.Fatalf("InstallSourceWithOptions with new digest failed: %v", err)
		}
		row3, err := f.store.PluginPackage(f.ctx, "example")
		if err != nil || !row3.Enabled || row3.Digest != preview3.Digest {
			t.Fatalf("expected third digest installed, got %+v err=%v", row3, err)
		}
	})
}

func TestReviewR1M2SilentRevisionAdvanceAtomicSnapshot(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		t.Run("release_path_does_not_clobber_concurrent_pin", func(t *testing.T) {
			f := setup(t, handle)
			f.service.SetAutoApprove(true)

			b := makeSkillBundle("example", "1.0.0", "Subdir plugin")
			archiveBytes := buildTarGzFromBundleAtPrefix(t, "repo/plugin", b)

			var latestTag atomic.Value
			latestTag.Store("v1.0.0")

			v2Entered := make(chan struct{})
			v2Release := make(chan struct{})
			var v2Once sync.Once

			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/org/demo/releases/latest":
					http.Redirect(w, r, srv.URL+"/org/demo/releases/tag/"+latestTag.Load().(string), http.StatusFound)
				case "/org/demo/tar.gz/refs/tags/v1.0.0":
					w.Header().Set("Content-Type", "application/gzip")
					_, _ = w.Write(archiveBytes)
				case "/org/demo/tar.gz/refs/tags/v2.0.0":
					v2Once.Do(func() {
						close(v2Entered)
						<-v2Release
					})
					w.Header().Set("Content-Type", "application/gzip")
					_, _ = w.Write(archiveBytes)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			f.service.sources = sourceResolver{
				githubAPI:     srv.URL,
				githubArchive: srv.URL,
				githubWeb:     srv.URL,
			}

			if _, err := f.service.InstallSource(f.ctx, "github:org/demo/plugin"); err != nil {
				t.Fatalf("InstallSource: %v", err)
			}
			latestTag.Store("v2.0.0")

			checkDone := make(chan error, 1)
			go func() {
				_, err := f.service.CheckUpdates(f.ctx)
				checkDone <- err
			}()

			<-v2Entered
			if _, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{Target: "v1.0.0"}); err != nil {
				close(v2Release)
				t.Fatalf("concurrent SwitchPluginVersion pin failed: %v", err)
			}
			close(v2Release)
			if err := <-checkDone; err != nil {
				t.Fatalf("CheckUpdates returned error: %v", err)
			}

			row, err := f.store.PluginPackage(f.ctx, "example")
			if err != nil {
				t.Fatalf("reload row: %v", err)
			}
			if row.Source.Spec != "github:org/demo/plugin#v1.0.0" || row.Source.Revision != "v1.0.0" {
				t.Fatalf("stale CheckUpdates clobbered pinned row: spec=%q rev=%q", row.Source.Spec, row.Source.Revision)
			}
			if st := f.service.updateState(row); st.State != "pinned" || st.Current != "v1.0.0" {
				t.Fatalf("expected pinned updateState after skipped stale cache write, got %+v", st)
			}
		})

		t.Run("branch_path_does_not_clobber_concurrent_pin", func(t *testing.T) {
			f := setup(t, handle)
			f.service.SetAutoApprove(true)

			b := makeSkillBundle("branch-sub", "1.0.0", "Subdir plugin")
			archiveBytes := buildTarGzFromBundleAtPrefix(t, "repo/plugin", b)
			sha1 := strings.Repeat("1", 40)
			sha2 := strings.Repeat("2", 40)

			var headSHA atomic.Value
			headSHA.Store(sha1)

			sha2Entered := make(chan struct{})
			sha2Release := make(chan struct{})
			var sha2Once sync.Once

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/repos/org/demo/commits/main":
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"sha":%q}`, headSHA.Load().(string))
				case r.URL.Path == "/repos/org/demo/commits" && r.URL.Query().Get("path") == "plugin":
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `[{"sha":%q}]`, headSHA.Load().(string))
				case r.URL.Path == "/org/demo/tar.gz/"+sha1:
					w.Header().Set("Content-Type", "application/gzip")
					_, _ = w.Write(archiveBytes)
				case r.URL.Path == "/org/demo/tar.gz/"+sha2:
					sha2Once.Do(func() {
						close(sha2Entered)
						<-sha2Release
					})
					w.Header().Set("Content-Type", "application/gzip")
					_, _ = w.Write(archiveBytes)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			f.service.sources = sourceResolver{
				githubAPI:     srv.URL,
				githubArchive: srv.URL,
				githubWeb:     srv.URL,
			}

			if _, err := f.service.InstallSource(f.ctx, "github:org/demo/plugin#main"); err != nil {
				t.Fatalf("InstallSource branch: %v", err)
			}
			headSHA.Store(sha2)

			checkDone := make(chan error, 1)
			go func() {
				_, err := f.service.CheckUpdates(f.ctx)
				checkDone <- err
			}()

			<-sha2Entered
			if _, err := f.service.SwitchPluginVersion(f.ctx, "branch-sub", model.PluginSwitchVersionOptions{Target: sha1}); err != nil {
				close(sha2Release)
				t.Fatalf("concurrent SwitchPluginVersion pin SHA failed: %v", err)
			}
			close(sha2Release)
			if err := <-checkDone; err != nil {
				t.Fatalf("CheckUpdates branch returned error: %v", err)
			}

			row, err := f.store.PluginPackage(f.ctx, "branch-sub")
			if err != nil {
				t.Fatalf("reload row: %v", err)
			}
			wantSpec := "github:org/demo/plugin#" + sha1
			if row.Source.Spec != wantSpec || row.Source.Revision != sha1 {
				t.Fatalf("stale branch CheckUpdates clobbered pinned row: spec=%q rev=%q", row.Source.Spec, row.Source.Revision)
			}

			var matched bool
			if err := f.store.WorkspaceWrite(f.ctx, func(tx *db.WorkspaceTx) error {
				var txErr error
				matched, txErr = tx.UpdatePluginSourceRevisionIfMatch("branch-sub", "wrong-epoch", wantSpec, sha1, row.Digest, sha2)
				return txErr
			}); err != nil || matched {
				t.Fatalf("UpdatePluginSourceRevisionIfMatch with wrong epoch: matched=%v err=%v", matched, err)
			}
		})
	})
}

func TestReviewR1M3MalformedChecksumsBlocksRateLimitSourceFallback(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b := makeSkillBundle("example", "1.0.0", "Rate limit checksum test")
		sourceTar := buildTarGzFromBundleAtPrefix(t, "repo-v1.0.0/plugin", b)
		validHash := strings.Repeat("a", 64)

		cases := []struct {
			name      string
			status    int
			checksums string
			wantOK    bool
		}{
			{
				name:      "429_malformed_only",
				status:    http.StatusTooManyRequests,
				checksums: "invalid  example.tar.gz\n",
				wantOK:    false,
			},
			{
				name:      "403_mixed_valid_and_malformed_target",
				status:    http.StatusForbidden,
				checksums: validHash + "  engine-linux-amd64.tar.gz\nnot-a-hex  example.tar.gz\n",
				wantOK:    false,
			},
			{
				name:      "429_comments_only",
				status:    http.StatusTooManyRequests,
				checksums: "# only comments\n   \n",
				wantOK:    false,
			},
			{
				name:      "429_valid_platform_only_falls_back_to_source",
				status:    http.StatusTooManyRequests,
				checksums: validHash + "  engine-linux-amd64.tar.gz\n" + validHash + "  engine-darwin-arm64.tar.gz\n",
				wantOK:    true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var srv *httptest.Server
				srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/org/demo/releases/latest":
						http.Redirect(w, r, srv.URL+"/org/demo/releases/tag/v1.0.0", http.StatusFound)
					case "/repos/org/demo/releases/tags/v1.0.0":
						w.WriteHeader(tc.status)
					case "/org/demo/releases/download/v1.0.0/checksums.txt":
						w.Header().Set("Content-Type", "text/plain")
						_, _ = w.Write([]byte(tc.checksums))
					case "/org/demo/tar.gz/refs/tags/v1.0.0":
						w.Header().Set("Content-Type", "application/gzip")
						_, _ = w.Write(sourceTar)
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				f.service.sources = sourceResolver{
					githubAPI:     srv.URL,
					githubArchive: srv.URL,
					githubWeb:     srv.URL,
				}

				_, err := f.service.InstallSource(f.ctx, "github:org/demo")
				if tc.wantOK {
					if err != nil {
						t.Fatalf("expected valid platform-only checksums.txt to fall back to source archive, got: %v", err)
					}
					_ = f.service.Uninstall(f.ctx, "example")
				} else {
					if !errors.Is(err, errors.ErrInvalidArgument) {
						t.Fatalf("expected ErrInvalidArgument for malformed checksums.txt, got: %v", err)
					}
				}
			})
		}
	})
}

func TestReviewR1M4CollectionFullDuplicateAndExpectedNameBeforeTruncation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		entries := make([]struct {
			header tar.Header
			body   []byte
		}, 0, 204)
		for i := range 102 {
			subdir := fmt.Sprintf("plugins/p%03d", i)
			name := fmt.Sprintf("pkg-%03d", i)
			if i == 0 || i == 100 {
				name = "example"
			}
			if i == 101 {
				name = "tail-unique"
			}
			b := makeSkillBundle(name, "1.0.0", "Collection plugin "+subdir)
			rawManifest, err := json.Marshal(b.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			entries = append(entries,
				struct {
					header tar.Header
					body   []byte
				}{header: tar.Header{Name: "repo/" + subdir + "/plugin.json"}, body: rawManifest},
				struct {
					header tar.Header
					body   []byte
				}{header: tar.Header{Name: "repo/" + subdir + "/skills/s1.md"}, body: b.Files["skills/s1.md"]},
			)
		}
		archiveBytes := buildCustomTarGz(t, entries)

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/org/demo/releases/latest":
				http.Redirect(w, r, srv.URL+"/org/demo/releases/tag/v1.0.0", http.StatusFound)
			case "/repos/org/demo/releases/tags/v1.0.0":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"assets":[]}`))
			case "/org/demo/tar.gz/refs/tags/v1.0.0":
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		f.service.sources = sourceResolver{
			githubAPI:     srv.URL,
			githubArchive: srv.URL,
			githubWeb:     srv.URL,
		}

		resolved, err := f.service.ResolveSource(f.ctx, "github:org/demo", "")
		if err != nil {
			t.Fatalf("ResolveSource: %v", err)
		}
		if resolved.Kind != "collection" || resolved.Collection == nil {
			t.Fatalf("expected collection result, got %+v", resolved)
		}
		if !resolved.Collection.Truncated || len(resolved.Collection.Items) != maxCollectionPlugins {
			t.Fatalf("expected truncated=true and len=100, got truncated=%v len=%d", resolved.Collection.Truncated, len(resolved.Collection.Items))
		}
		if resolved.Collection.Items[0].Name != "example" || !resolved.Collection.Items[0].DuplicateName {
			t.Fatalf("first item colliding with item 101 must be marked duplicateName=true, got %+v", resolved.Collection.Items[0])
		}

		if _, err := f.service.PreviewSourceForPlugin(f.ctx, "github:org/demo", "example"); !errors.Is(err, errSourceChanged) {
			t.Fatalf("expected errSourceChanged for duplicate expectedName across truncation boundary, got: %v", err)
		}

		tailPreview, err := f.service.PreviewSourceForPlugin(f.ctx, "github:org/demo", "tail-unique")
		if err != nil {
			t.Fatalf("expected unique expectedName at item 102 to match, got: %v", err)
		}
		if tailPreview.Name != "tail-unique" || tailPreview.Source == nil || tailPreview.Source.DiscoveredSubdir != "plugins/p101" {
			t.Fatalf("unexpected tail-unique preview: %+v", tailPreview)
		}
	})
}

func TestReviewR1M5SlashBranchTreeCollectionPreservesFullBranch(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b0 := makeSkillBundle("p000", "1.0.0", "First plugin")
		b1 := makeSkillBundle("p001", "1.0.0", "Second plugin")
		m0, _ := json.Marshal(b0.Manifest)
		m1, _ := json.Marshal(b1.Manifest)
		archiveBytes := buildCustomTarGz(t, []struct {
			header tar.Header
			body   []byte
		}{
			{header: tar.Header{Name: "repo/plugins/p000/plugin.json"}, body: m0},
			{header: tar.Header{Name: "repo/plugins/p000/skills/s1.md"}, body: b0.Files["skills/s1.md"]},
			{header: tar.Header{Name: "repo/plugins/p001/plugin.json"}, body: m1},
			{header: tar.Header{Name: "repo/plugins/p001/skills/s1.md"}, body: b1.Files["skills/s1.md"]},
		})
		sha := strings.Repeat("c", 40)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/repos/org/demo/commits/feature%2Fone":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"sha":%q}`, sha)
			case "/org/demo/tar.gz/" + sha:
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		f.service.sources = sourceResolver{
			githubAPI:     srv.URL,
			githubArchive: srv.URL,
			githubWeb:     srv.URL,
		}

		resolved, err := f.service.ResolveSource(f.ctx, "https://github.com/org/demo/tree/feature/one", "")
		if err != nil || resolved.Kind != "collection" || resolved.Collection == nil || len(resolved.Collection.Items) != 2 {
			t.Fatalf("ResolveSource slash branch collection failed: %+v err=%v", resolved, err)
		}
		gotSpec := resolved.Collection.Items[1].Spec
		if gotSpec != "github:org/demo/plugins/p001#feature/one" {
			t.Fatalf("collection item spec = %q, want github:org/demo/plugins/p001#feature/one", gotSpec)
		}
		preview, err := f.service.PreviewSource(f.ctx, gotSpec)
		if err != nil || preview.Name != "p001" || preview.Source == nil || preview.Source.Subdir != "plugins/p001" {
			t.Fatalf("PreviewSource on collection item spec failed: %+v err=%v", preview, err)
		}
		if _, err := f.service.InstallSource(f.ctx, gotSpec); err != nil {
			t.Fatalf("InstallSource on collection item spec failed: %v", err)
		}
	})
}

func TestReviewR1M6SourceArchiveFallbackSwitchAndUpdateDigestConfirmation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(false)

		b1 := makeSkillBundle("example", "1.0.0", "Example v1")
		b2 := makeSkillBundle("example", "2.0.0", "Example v2")
		tar1 := buildTarGzFromBundleAtPrefix(t, "repo-v1.0.0", b1)
		tar2 := buildTarGzFromBundleAtPrefix(t, "repo-v2.0.0", b2)

		var latestTag atomic.Value
		latestTag.Store("v1.0.0")
		var rateLimit atomic.Bool

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/org/demo/releases/latest":
				http.Redirect(w, r, srv.URL+"/org/demo/releases/tag/"+latestTag.Load().(string), http.StatusFound)
			case "/repos/org/demo/releases/tags/v1.0.0", "/repos/org/demo/releases/tags/v2.0.0":
				if rateLimit.Load() {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"assets":[]}`))
			case "/org/demo/releases/download/v1.0.0/checksums.txt", "/org/demo/releases/download/v2.0.0/checksums.txt":
				w.WriteHeader(http.StatusNotFound)
			case "/org/demo/tar.gz/refs/tags/v1.0.0":
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(tar1)
			case "/org/demo/tar.gz/refs/tags/v2.0.0":
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(tar2)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		f.service.sources = sourceResolver{
			githubAPI:     srv.URL,
			githubArchive: srv.URL,
			githubWeb:     srv.URL,
		}

		p1, err := f.service.PreviewSource(f.ctx, "github:org/demo")
		if err != nil {
			t.Fatalf("PreviewSource v1: %v", err)
		}
		if _, err := f.service.InstallSourceWithOptions(f.ctx, "github:org/demo", model.PluginInstallSourceOptions{
			ApprovedDigest: p1.Digest,
		}); err != nil {
			t.Fatalf("InstallSource v1: %v", err)
		}

		rateLimit.Store(true)
		latestTag.Store("v2.0.0")

		swPreview, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{
			Target: "v1.0.0",
			DryRun: true,
		})
		if err != nil || swPreview.Preview == nil || swPreview.Preview.Source == nil || swPreview.Preview.Source.ResolvedFrom != "source_archive_fallback" {
			t.Fatalf("SwitchPluginVersion dryRun fallback mismatch: %+v err=%v", swPreview, err)
		}
		if _, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{
			Target: "v1.0.0",
		}); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("SwitchPluginVersion without approvedDigest under 429+404 must fail with ErrUnavailable, got: %v", err)
		}
		if _, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{
			Target:         "v1.0.0",
			ApprovedDigest: strings.Repeat("f", 64),
		}); !errors.Is(err, errDigestMismatch) {
			t.Fatalf("SwitchPluginVersion with wrong digest must fail with errDigestMismatch, got: %v", err)
		}

		if err := f.service.ApplyUpdates(f.ctx, []string{"example"}); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("ApplyUpdates without approvedDigests under 429+404 must fail with ErrUnavailable, got: %v", err)
		}
		p2, err := f.service.PreviewSourceForPlugin(f.ctx, "github:org/demo", "example")
		if err != nil || p2.Source == nil || p2.Source.ResolvedFrom != "source_archive_fallback" {
			t.Fatalf("PreviewSourceForPlugin v2 fallback mismatch: %+v err=%v", p2, err)
		}
		if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{"example"}, map[string]string{
			"example": strings.Repeat("0", 64),
		}); !errors.Is(err, errDigestMismatch) {
			t.Fatalf("ApplyUpdatesWithApprovals wrong digest must fail with errDigestMismatch, got: %v", err)
		}
		if err := f.service.ApplyUpdatesWithApprovals(f.ctx, []string{"example"}, map[string]string{
			"example": p2.Digest,
		}); err != nil {
			t.Fatalf("ApplyUpdatesWithApprovals matching digest failed: %v", err)
		}
		row2, err := f.store.PluginPackage(f.ctx, "example")
		if err != nil || row2.Source.Revision != "v2.0.0" {
			t.Fatalf("expected updated revision v2.0.0, got %+v err=%v", row2, err)
		}

		swPin, err := f.service.SwitchPluginVersion(f.ctx, "example", model.PluginSwitchVersionOptions{
			Target:         "v1.0.0",
			ApprovedDigest: swPreview.Digest,
		})
		if err != nil || !swPin.Switched || swPin.SourceSpec != "github:org/demo#v1.0.0" {
			t.Fatalf("SwitchPluginVersion with confirmed fallback digest failed: %+v err=%v", swPin, err)
		}
	})
}

func TestReviewR1M7ListPluginVersionsPreservesTrackingOnTransient503(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b1 := makeSkillBundle("example", "1.0.0", "Example v1")
		tar1 := buildTarGzFromBundleAtPrefix(t, "repo-v1.0.0", b1)
		var fail503 atomic.Bool
		var defaultBranchHits atomic.Int32

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/org/demo/releases/latest":
				if fail503.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				http.Redirect(w, r, srv.URL+"/org/demo/releases/tag/v1.0.0", http.StatusFound)
			case "/repos/org/demo/releases/tags/v1.0.0":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"assets":[]}`))
			case "/org/demo/tar.gz/refs/tags/v1.0.0":
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(tar1)
			case "/repos/org/demo":
				defaultBranchHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"default_branch":"main"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		f.service.sources = sourceResolver{
			githubAPI:     srv.URL,
			githubArchive: srv.URL,
			githubWeb:     srv.URL,
		}

		if _, err := f.service.InstallSource(f.ctx, "github:org/demo"); err != nil {
			t.Fatalf("InstallSource: %v", err)
		}

		fail503.Store(true)
		versions, err := f.service.ListPluginVersions(f.ctx, "example")
		if err != nil {
			t.Fatalf("ListPluginVersions must preserve known state on transient 503, got error: %v", err)
		}
		if versions.CurrentRev != "v1.0.0" || versions.Tracking != "latest" || versions.Pinned {
			t.Fatalf("preserved version state mismatch: %+v", versions)
		}
		if len(versions.Channels) != 0 || len(versions.Versions) != 0 {
			t.Fatalf("must not fabricate channels or versions on 503: channels=%+v versions=%+v", versions.Channels, versions.Versions)
		}
		if !strings.Contains(versions.ProbeError, "503") {
			t.Fatalf("expected ProbeError mentioning 503, got %q", versions.ProbeError)
		}

		if _, err := f.service.PreviewSource(f.ctx, "github:org/demo"); err == nil {
			t.Fatal("PreviewSource must fail on 503")
		}
		if updates, err := f.service.CheckUpdates(f.ctx); err != nil || updates["example"].State != "error" {
			t.Fatalf("CheckUpdates must report error state on 503, got %+v err=%v", updates["example"], err)
		}
		if err := f.service.ApplyUpdates(f.ctx, []string{"example"}); err == nil {
			t.Fatal("ApplyUpdates must fail on 503")
		}
		if defaultBranchHits.Load() != 0 {
			t.Fatalf("must never fall back to default branch on 503, got %d default-branch requests", defaultBranchHits.Load())
		}
	})
}

func TestReviewR1M9LocalizedTextRuneCountLimit(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b700 := makeSkillBundle("rune-ok", "1.0.0", "ASCII desc")
		b700.Manifest.Titles = map[string]string{"zh-Hans": strings.Repeat("名", 700)}
		b700.Manifest.Descriptions = map[string]string{"zh-Hans": strings.Repeat("中", 700)}
		if _, err := f.service.PreviewBundle(f.ctx, b700); err != nil {
			t.Fatalf("700 CJK runes must pass PreviewBundle, got: %v", err)
		}

		b2048 := makeSkillBundle("rune-max", "1.0.0", "ASCII desc")
		b2048.Manifest.Titles = map[string]string{"zh-Hans": strings.Repeat("名", 2048)}
		b2048.Manifest.Descriptions = map[string]string{"zh-Hans": strings.Repeat("中", 2048)}
		if _, err := f.service.PreviewBundle(f.ctx, b2048); err != nil {
			t.Fatalf("2048 CJK runes must pass PreviewBundle, got: %v", err)
		}

		b2049Desc := makeSkillBundle("rune-over-desc", "1.0.0", "ASCII desc")
		b2049Desc.Manifest.Descriptions = map[string]string{"zh-Hans": strings.Repeat("中", 2049)}
		if _, err := f.service.PreviewBundle(f.ctx, b2049Desc); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("2049 CJK runes in descriptions must fail, got: %v", err)
		}

		b2049Title := makeSkillBundle("rune-over-title", "1.0.0", "ASCII desc")
		b2049Title.Manifest.Titles = map[string]string{"zh-Hans": strings.Repeat("名", 2049)}
		if _, err := f.service.PreviewBundle(f.ctx, b2049Title); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("2049 CJK runes in titles must fail, got: %v", err)
		}

		bNul := makeSkillBundle("rune-nul", "1.0.0", "ASCII desc")
		bNul.Manifest.Descriptions = map[string]string{"zh-Hans": "中文\x00坏字节"}
		if _, err := f.service.PreviewBundle(f.ctx, bNul); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("NUL byte must fail, got: %v", err)
		}

		b33 := makeSkillBundle("rune-33", "1.0.0", "ASCII desc")
		b33.Manifest.Descriptions = map[string]string{}
		for i := range 33 {
			b33.Manifest.Descriptions[fmt.Sprintf("l%02d", i)] = "ok"
		}
		if _, err := f.service.PreviewBundle(f.ctx, b33); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("33rd localized entry must fail, got: %v", err)
		}
	})
}

func TestReviewR1M10RejectHiddenSymlinkInsideSelectedDir(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b := makeSkillBundle("example", "1.0.0", "Symlink check")
		rawManifest, err := json.Marshal(b.Manifest)
		if err != nil {
			t.Fatal(err)
		}

		rootSymlinkTar := buildCustomTarGz(t, []struct {
			header tar.Header
			body   []byte
		}{
			{header: tar.Header{Name: "repo/plugin.json"}, body: rawManifest},
			{header: tar.Header{Name: "repo/skills/s1.md"}, body: b.Files["skills/s1.md"]},
			{header: tar.Header{Name: "repo/.hidden", Typeflag: tar.TypeSymlink, Linkname: "skills/s1.md"}},
		})
		subSymlinkTar := buildCustomTarGz(t, []struct {
			header tar.Header
			body   []byte
		}{
			{header: tar.Header{Name: "repo/plugin/plugin.json"}, body: rawManifest},
			{header: tar.Header{Name: "repo/plugin/skills/s1.md"}, body: b.Files["skills/s1.md"]},
			{header: tar.Header{Name: "repo/plugin/.hidden", Typeflag: tar.TypeSymlink, Linkname: "skills/s1.md"}},
		})
		outsideSymlinkTar := buildCustomTarGz(t, []struct {
			header tar.Header
			body   []byte
		}{
			{header: tar.Header{Name: "repo/.outside", Typeflag: tar.TypeSymlink, Linkname: "plugin/skills/s1.md"}},
			{header: tar.Header{Name: "repo/plugin/plugin.json"}, body: rawManifest},
			{header: tar.Header{Name: "repo/plugin/skills/s1.md"}, body: b.Files["skills/s1.md"]},
		})

		cases := []struct {
			name    string
			spec    string
			archive []byte
			wantOK  bool
		}{
			{name: "root_hidden_symlink_rejected", spec: "github:org/demo", archive: rootSymlinkTar, wantOK: false},
			{name: "autodiscovered_subdir_hidden_symlink_rejected", spec: "github:org/demo", archive: subSymlinkTar, wantOK: false},
			{name: "explicit_subdir_hidden_symlink_rejected", spec: "github:org/demo/plugin", archive: subSymlinkTar, wantOK: false},
			{name: "outside_selected_subdir_symlink_ignored", spec: "github:org/demo", archive: outsideSymlinkTar, wantOK: true},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var srv *httptest.Server
				srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/org/demo/releases/latest":
						http.Redirect(w, r, srv.URL+"/org/demo/releases/tag/v1.0.0", http.StatusFound)
					case "/repos/org/demo/releases/tags/v1.0.0":
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"assets":[]}`))
					case "/org/demo/tar.gz/refs/tags/v1.0.0":
						w.Header().Set("Content-Type", "application/gzip")
						_, _ = w.Write(tc.archive)
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				f.service.sources = sourceResolver{
					githubAPI:     srv.URL,
					githubArchive: srv.URL,
					githubWeb:     srv.URL,
				}

				_, err := f.service.PreviewSource(f.ctx, tc.spec)
				if tc.wantOK {
					if err != nil {
						t.Fatalf("expected outside symlink to be ignored, got: %v", err)
					}
				} else if !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatalf("expected ErrInvalidArgument for hidden symlink inside selected dir, got: %v", err)
				}
			})
		}
	})
}
