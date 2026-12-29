package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func buildCustomTarGz(t *testing.T, entries []struct {
	header tar.Header
	body   []byte
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := e.header
		if hdr.Typeflag == 0 || hdr.Typeflag == tar.TypeReg {
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(e.body))
			if hdr.Mode == 0 {
				hdr.Mode = 0o644
			}
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeSkillBundle(name, ver, desc string) model.PluginBundle {
	return model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        name,
			Version:     ver,
			Title:       name + " title",
			Description: desc,
			Skills:      []model.PluginSkill{{ID: "s1", Name: "S1", File: "skills/s1.md"}},
		},
		Files: map[string][]byte{
			"skills/s1.md": []byte("# " + name + " " + ver + "\n"),
		},
	}
}

func TestOpenSourceGrammarCanonicalKeyAndGuardrail(t *testing.T) {
	t.Parallel()
	specLatest, err := parseSource("github:acme/demo#latest")
	if err != nil || specLatest.pinned || specLatest.pinnedTag || specLatest.ref != "latest" {
		t.Fatalf("parse #latest: %+v err=%v", specLatest, err)
	}
	specTag, err := parseSource("github:acme/demo#v1.2.3-RC1+build.4")
	if err != nil || !specTag.pinned || !specTag.pinnedTag || specTag.ref != "v1.2.3-RC1+build.4" {
		t.Fatalf("parse #v1.2.3-RC1+build.4: %+v err=%v", specTag, err)
	}
	specTreeTag, err := parseSource("https://github.com/acme/demo/tree/v2.0.0/plugins/sub")
	if err != nil || !specTreeTag.pinned || !specTreeTag.pinnedTag || specTreeTag.subdir != "plugins/sub" || specTreeTag.tree != "" {
		t.Fatalf("parse tree tag URL: %+v err=%v", specTreeTag, err)
	}

	if !sameCanonicalSource("github:Owner/Repo.git/plugins/a#v1.0.0", "https://github.com/owner/repo/tree/main/plugins/b") {
		t.Fatal("expected GitHub owner/repo canonical match across case, .git, subdir, ref")
	}
	if sameCanonicalSource("github:alice/plugin", "github:bob/plugin") {
		t.Fatal("different GitHub repos must not share canonical source key")
	}
	if !sameCanonicalSource("https://CDN.Example.com/manifest.json?sig=1#latest", "https://cdn.example.com/manifest.json#1.2.3") {
		t.Fatal("expected HTTP canonical match ignoring query and fragment")
	}
	if !sameCanonicalSource("npm:@Acme/Pkg@1.0.0", "npm:@acme/pkg@latest") {
		t.Fatal("expected npm canonical match ignoring case and version")
	}
	if !sameCanonicalSource("", "") {
		t.Fatal("empty source keys must match")
	}
	if sameCanonicalSource("", "github:acme/demo") {
		t.Fatal("empty source must not match remote source")
	}

	if compareSemver("10.0.0", "v9.0.0") <= 0 || compareSemver("v1.0.0", "1.0.0") != 0 {
		t.Fatalf("compareSemver leading v handling failed: 10 vs v9 = %d, v1 vs 1 = %d", compareSemver("10.0.0", "v9.0.0"), compareSemver("v1.0.0", "1.0.0"))
	}

	badResolver := sourceResolver{githubAPI: "http://127.0.0.1:1", githubArchive: "http://127.0.0.1:1"}
	if _, _, err := badResolver.resolve(t.Context(), "github:acme/demo"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("expected guardrail config error when githubWeb is empty in test resolver, got: %v", err)
	}
}

func TestOpenSourceSelectPluginReleaseAssetAndChecksums(t *testing.T) {
	t.Parallel()
	assets := []githubReleaseAsset{
		{Name: "checksums.txt"},
		{Name: "telegram-engine_0.1.0_linux_x86_64.tar.gz"},
		{Name: "telegram-engine_0.1.0_linux_x86-64.tar.gz"},
		{Name: "telegram-engine_0.1.0_linux_aarch64.tar.gz"},
		{Name: "telegram-engine_0.1.0_darwin_arm64.tar.gz"},
		{Name: "telegram-engine_0.1.0_windows_amd64.zip"},
		{Name: "manifest.json"},
		{Name: "sbom.tar.gz"},
		{Name: "morning-plugin-telegram-v0.1.0.tar.gz"},
	}
	got, ok := selectPluginReleaseAsset(assets, "morning-plugin-telegram")
	if !ok || got.Name != "morning-plugin-telegram-v0.1.0.tar.gz" {
		t.Fatalf("selectPluginReleaseAsset = %+v ok=%v", got, ok)
	}

	multi := []githubReleaseAsset{
		{Name: "extra-bundle.zip"},
		{Name: "my-plugin-v1.0.0.zip"},
		{Name: "my-plugin-v1.0.0.tar.gz"},
	}
	gotMulti, ok := selectPluginReleaseAsset(multi, "demo")
	if !ok || gotMulti.Name != "my-plugin-v1.0.0.tar.gz" {
		t.Fatalf("selectPluginReleaseAsset priority = %+v ok=%v", gotMulti, ok)
	}

	onlyBins := []githubReleaseAsset{
		{Name: "engine_linux_x86_64.tar.gz"},
		{Name: "checksums.txt"},
	}
	if _, ok := selectPluginReleaseAsset(onlyBins, "engine"); ok {
		t.Fatal("expected no plugin asset when only platform binaries and checksums exist")
	}

	h1 := strings.Repeat("a", 64)
	h2 := strings.Repeat("b", 64)
	cs, err := parseChecksumsTxt([]byte(h1 + "  *./morning-plugin-telegram-v0.1.0.tar.gz\n" + h2 + "  ./other.zip\n# comment\n"))
	if err != nil || cs["morning-plugin-telegram-v0.1.0.tar.gz"] != h1 || cs["other.zip"] != h2 {
		t.Fatalf("parseChecksumsTxt = %+v err=%v", cs, err)
	}
}

func TestOpenSourceGitHubReleaseDownloadRateLimitAndIntegrity(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b1 := makeSkillBundle("tg-demo", "0.1.0", "Telegram plugin v0.1.0")
		assetBytes := buildTestTarGz(t, "", b1, 0)
		assetDigest := sha256Hex(assetBytes)
		srcArchive := buildTestTarGz(t, "repo-v0.1.0/plugin", b1, 0)

		var (
			apiStatus      atomic.Int32
			checksumStatus atomic.Int32
			badDigest      atomic.Bool
			badAsset       atomic.Bool
			renameHops     atomic.Int32
		)
		apiStatus.Store(http.StatusOK)
		checksumStatus.Store(http.StatusOK)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/old/repo/releases/latest":
				renameHops.Add(1)
				w.Header().Set("Location", "/acme/morning-plugin-telegram/releases/latest")
				w.WriteHeader(http.StatusMovedPermanently)
			case "/acme/morning-plugin-telegram/releases/latest":
				w.Header().Set("Location", "/acme/morning-plugin-telegram/releases/tag/v0.1.0")
				w.WriteHeader(http.StatusFound)
			case "/repos/acme/morning-plugin-telegram/releases/tags/v0.1.0":
				if code := int(apiStatus.Load()); code != http.StatusOK {
					w.WriteHeader(code)
					return
				}
				d := "sha256:" + assetDigest
				if badDigest.Load() {
					d = "sha256:" + strings.Repeat("0", 64)
				}
				_, _ = fmt.Fprintf(w, `{"assets":[{"name":"telegram-engine_0.1.0_linux_x86_64.tar.gz","digest":"sha256:%s"},{"name":"morning-plugin-telegram-v0.1.0.tar.gz","digest":%q},{"name":"checksums.txt"}]}`, strings.Repeat("1", 64), d)
			case "/acme/morning-plugin-telegram/releases/download/v0.1.0/morning-plugin-telegram-v0.1.0.tar.gz":
				w.Header().Set("Location", "/cdn/morning-plugin-telegram-v0.1.0.tar.gz")
				w.WriteHeader(http.StatusFound)
			case "/cdn/morning-plugin-telegram-v0.1.0.tar.gz":
				if badAsset.Load() {
					_, _ = w.Write(buildCustomTarGz(t, []struct {
						header tar.Header
						body   []byte
					}{{header: tar.Header{Name: "not-a-plugin.txt"}, body: []byte("oops")}}))
					return
				}
				_, _ = w.Write(assetBytes)
			case "/acme/morning-plugin-telegram/releases/download/v0.1.0/checksums.txt":
				if code := int(checksumStatus.Load()); code != http.StatusOK {
					w.WriteHeader(code)
					return
				}
				d := assetDigest
				if badDigest.Load() {
					d = strings.Repeat("0", 64)
				}
				_, _ = fmt.Fprintf(w, "%s  *./morning-plugin-telegram-v0.1.0.tar.gz\n%s  telegram-engine_0.1.0_linux_x86_64.tar.gz\n", d, strings.Repeat("2", 64))
			case "/acme/morning-plugin-telegram/tar.gz/refs/tags/v0.1.0":
				_, _ = w.Write(srcArchive)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "github:old/repo"); err != nil {
			t.Fatalf("InstallSource with rename + release asset failed: %v", err)
		}
		if renameHops.Load() != 1 {
			t.Fatalf("expected 1 rename hop, got %d", renameHops.Load())
		}
		row, err := f.store.PluginPackage(f.ctx, "tg-demo")
		if err != nil || row.Source.Revision != "v0.1.0" || row.Source.Spec != "github:old/repo" || row.Source.Integrity != ComputeSRI256(assetBytes) {
			t.Fatalf("unexpected installed source: %+v err=%v", row.Source, err)
		}
		if err := f.service.Uninstall(f.ctx, "tg-demo"); err != nil {
			t.Fatal(err)
		}

		badDigest.Store(true)
		if _, err := f.service.InstallSource(f.ctx, "github:acme/morning-plugin-telegram"); err == nil {
			t.Fatal("expected SHA-256 mismatch to reject release asset")
		}
		badDigest.Store(false)

		badAsset.Store(true)
		apiStatus.Store(http.StatusOK)
		if _, err := f.service.InstallSource(f.ctx, "github:acme/morning-plugin-telegram"); err == nil {
			t.Fatal("expected asset without plugin.json to fail without falling back to source archive")
		}
		badAsset.Store(false)

		apiStatus.Store(http.StatusTooManyRequests)
		checksumStatus.Store(http.StatusOK)
		if _, err := f.service.InstallSource(f.ctx, "github:acme/morning-plugin-telegram"); err != nil {
			t.Fatalf("rate-limited install with checksums.txt must succeed: %v", err)
		}
		if err := f.service.Uninstall(f.ctx, "tg-demo"); err != nil {
			t.Fatal(err)
		}

		checksumStatus.Store(http.StatusInternalServerError)
		if _, err := f.service.InstallSource(f.ctx, "github:acme/morning-plugin-telegram"); err == nil {
			t.Fatal("500 on checksums.txt must fail immediately")
		}

		checksumStatus.Store(http.StatusNotFound)
		if _, err := f.service.InstallSource(f.ctx, "github:acme/morning-plugin-telegram"); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("non-interactive install on 429 + 404 checksums must fail with ErrUnavailable, got: %v", err)
		}

		preview, err := f.service.PreviewSource(f.ctx, "github:acme/morning-plugin-telegram")
		if err != nil || preview.Source == nil || preview.Source.ResolvedFrom != "source_archive_fallback" || preview.Source.Subdir != "" || preview.Source.DiscoveredSubdir != "plugin" {
			t.Fatalf("interactive preview fallback mismatch: %+v err=%v", preview.Source, err)
		}
		if _, err := f.service.InstallSourceWithOptions(f.ctx, "github:acme/morning-plugin-telegram", model.PluginInstallSourceOptions{
			ApprovedDigest: strings.Repeat("f", 64),
		}); !errors.Is(err, errDigestMismatch) {
			t.Fatalf("wrong approvedDigest must fail with errDigestMismatch, got: %v", err)
		}
		if _, err := f.service.InstallSourceWithOptions(f.ctx, "github:acme/morning-plugin-telegram", model.PluginInstallSourceOptions{
			ApprovedDigest: preview.Digest,
		}); err != nil {
			t.Fatalf("confirmed install with matching approvedDigest must succeed: %v", err)
		}
	})
}

func TestOpenSourceBackgroundUpdateCachingAndNoBranchDowngrade(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b1 := makeSkillBundle("cache-pkg", "0.1.0", "v0.1.0")
		b2 := makeSkillBundle("cache-pkg", "0.2.0", "v0.2.0")
		bBad := makeSkillBundle("cache-pkg", "9.9.9", "mismatched version")
		tar1 := buildTestTarGz(t, "", b1, 0)
		tar2 := buildTestTarGz(t, "", b2, 0)
		tarBad := buildTestTarGz(t, "", bBad, 0)

		var (
			latestMode atomic.Value
			headHits   atomic.Int32
			apiHits    atomic.Int32
			dlHits     atomic.Int32
		)
		latestMode.Store("v0.1.0")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mode := latestMode.Load().(string)
			switch r.URL.Path {
			case "/acme/cache/releases/latest":
				headHits.Add(1)
				switch mode {
				case "none":
					w.Header().Set("Location", "/acme/cache/releases")
					w.WriteHeader(http.StatusFound)
				case "429":
					w.WriteHeader(http.StatusTooManyRequests)
				default:
					w.Header().Set("Location", "/acme/cache/releases/tag/"+mode)
					w.WriteHeader(http.StatusFound)
				}
			case "/repos/acme/cache/releases/tags/v0.1.0":
				apiHits.Add(1)
				_, _ = fmt.Fprintf(w, `{"assets":[{"name":"cache-pkg-v0.1.0.tar.gz","digest":"sha256:%s"}]}`, sha256Hex(tar1))
			case "/repos/acme/cache/releases/tags/v0.2.0":
				apiHits.Add(1)
				_, _ = fmt.Fprintf(w, `{"assets":[{"name":"cache-pkg-v0.2.0.tar.gz","digest":"sha256:%s"}]}`, sha256Hex(tar2))
			case "/repos/acme/cache/releases/tags/v0.3.0":
				apiHits.Add(1)
				_, _ = fmt.Fprintf(w, `{"assets":[{"name":"cache-pkg-v0.3.0.tar.gz","digest":"sha256:%s"}]}`, sha256Hex(tarBad))
			case "/acme/cache/releases/download/v0.1.0/cache-pkg-v0.1.0.tar.gz":
				dlHits.Add(1)
				_, _ = w.Write(tar1)
			case "/acme/cache/releases/download/v0.2.0/cache-pkg-v0.2.0.tar.gz":
				dlHits.Add(1)
				_, _ = w.Write(tar2)
			case "/acme/cache/releases/download/v0.3.0/cache-pkg-v0.3.0.tar.gz":
				dlHits.Add(1)
				_, _ = w.Write(tarBad)
			case "/repos/acme/cache":
				t.Error("must never query default_branch for release-installed plugin")
				_, _ = w.Write([]byte(`{"default_branch":"main"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "github:acme/cache"); err != nil {
			t.Fatalf("install v0.1.0: %v", err)
		}

		apiBefore, dlBefore := apiHits.Load(), dlHits.Load()
		u1, err := f.service.checkUpdates(f.ctx, false)
		if err != nil || u1["cache-pkg"].State != "current" || apiHits.Load() != apiBefore || dlHits.Load() != dlBefore {
			t.Fatalf("Condition A failed: %+v api=%d->%d dl=%d->%d err=%v", u1["cache-pkg"], apiBefore, apiHits.Load(), dlBefore, dlHits.Load(), err)
		}

		latestMode.Store("v0.2.0")
		u2, err := f.service.checkUpdates(f.ctx, false)
		if err != nil || u2["cache-pkg"].State != "available" || u2["cache-pkg"].Revision != "v0.2.0" {
			t.Fatalf("expected available v0.2.0, got %+v err=%v", u2["cache-pkg"], err)
		}
		apiAfterV2, dlAfterV2 := apiHits.Load(), dlHits.Load()
		u2Cached, err := f.service.checkUpdates(f.ctx, false)
		if err != nil || u2Cached["cache-pkg"].State != "available" || apiHits.Load() != apiAfterV2 || dlHits.Load() != dlAfterV2 {
			t.Fatalf("Condition B background cache failed: %+v api=%d->%d dl=%d->%d", u2Cached["cache-pkg"], apiAfterV2, apiHits.Load(), dlAfterV2, dlHits.Load())
		}
		u2Manual, err := f.service.CheckUpdates(f.ctx)
		if err != nil || u2Manual["cache-pkg"].State != "available" || dlHits.Load() <= dlAfterV2 {
			t.Fatalf("manual CheckUpdates must bypass Condition B cache: %+v dl=%d->%d", u2Manual["cache-pkg"], dlAfterV2, dlHits.Load())
		}

		latestMode.Store("v0.3.0")
		u3, err := f.service.checkUpdates(f.ctx, false)
		if err != nil || u3["cache-pkg"].State != "error" {
			t.Fatalf("expected deterministic error on mismatched version tag, got %+v err=%v", u3["cache-pkg"], err)
		}
		dlAfterV3 := dlHits.Load()
		u3Cached, err := f.service.checkUpdates(f.ctx, false)
		if err != nil || u3Cached["cache-pkg"].State != "error" || dlHits.Load() != dlAfterV3 {
			t.Fatalf("Condition C failedTag cache failed: %+v dl=%d->%d", u3Cached["cache-pkg"], dlAfterV3, dlHits.Load())
		}
		if _, err := f.service.CheckUpdates(f.ctx); err != nil || dlHits.Load() <= dlAfterV3 {
			t.Fatalf("manual CheckUpdates must bypass Condition C cache: dl=%d->%d err=%v", dlAfterV3, dlHits.Load(), err)
		}

		latestMode.Store("none")
		uNone, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uNone["cache-pkg"].State != "error" {
			t.Fatalf("deleted release must error without branch downgrade: %+v err=%v", uNone["cache-pkg"], err)
		}
		if err := f.service.ApplyUpdates(f.ctx, []string{"cache-pkg"}); err == nil {
			t.Fatal("ApplyUpdates must fail when release disappears instead of falling back to branch")
		}
		latestMode.Store("429")
		if err := f.service.ApplyUpdates(f.ctx, []string{"cache-pkg"}); err == nil {
			t.Fatal("ApplyUpdates must fail on 429 without falling back to branch")
		}
	})
}

func TestOpenSourceAutoDiscoveryCollectionAndSilentAdvance(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		pluginA := makeSkillBundle("alpha", "0.3.1", "Alpha plugin")
		pluginB := makeSkillBundle("beta", "1.4.0", "Beta plugin")
		pluginDup1 := makeSkillBundle("dup-pkg", "1.0.0", "Dup 1")
		pluginDup2 := makeSkillBundle("dup-pkg", "1.0.0", "Dup 2")
		legacy := makeSkillBundle("legacy", "1.0.0", "Legacy plugin")
		legacyV2 := makeSkillBundle("legacy", "2.0.0", "Legacy plugin v2")

		collectionTar := func(extraFile []byte) []byte {
			return buildCustomTarGz(t, []struct {
				header tar.Header
				body   []byte
			}{
				{header: tar.Header{Name: "repo-v2/README.md"}, body: extraFile},
				{header: tar.Header{Name: "repo-v2/outside-link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}},
				{header: tar.Header{Name: "repo-v2/plugins/a/plugin.json"}, body: raw(t, pluginA.Manifest)},
				{header: tar.Header{Name: "repo-v2/plugins/a/skills/s1.md"}, body: pluginA.Files["skills/s1.md"]},
				{header: tar.Header{Name: "repo-v2/plugins/b/plugin.json"}, body: raw(t, pluginB.Manifest)},
				{header: tar.Header{Name: "repo-v2/plugins/b/skills/s1.md"}, body: pluginB.Files["skills/s1.md"]},
				{header: tar.Header{Name: "repo-v2/plugins/broken/plugin.json"}, body: []byte(`{bad json`)},
				{header: tar.Header{Name: "repo-v2/plugins/dup1/plugin.json"}, body: raw(t, pluginDup1.Manifest)},
				{header: tar.Header{Name: "repo-v2/plugins/dup1/skills/s1.md"}, body: pluginDup1.Files["skills/s1.md"]},
				{header: tar.Header{Name: "repo-v2/plugins/dup2/plugin.json"}, body: raw(t, pluginDup2.Manifest)},
				{header: tar.Header{Name: "repo-v2/plugins/dup2/skills/s1.md"}, body: pluginDup2.Files["skills/s1.md"]},
			})
		}

		evolveV1Tar := buildCustomTarGz(t, []struct {
			header tar.Header
			body   []byte
		}{
			{header: tar.Header{Name: "ev-1/plugins/morning/plugin.json"}, body: raw(t, legacy.Manifest)},
			{header: tar.Header{Name: "ev-1/plugins/morning/skills/s1.md"}, body: legacy.Files["skills/s1.md"]},
		})
		evolveV2Tar := buildCustomTarGz(t, []struct {
			header tar.Header
			body   []byte
		}{
			{header: tar.Header{Name: "ev-2/plugins/morning/plugin.json"}, body: raw(t, legacyV2.Manifest)},
			{header: tar.Header{Name: "ev-2/plugins/morning/skills/s1.md"}, body: legacyV2.Files["skills/s1.md"]},
			{header: tar.Header{Name: "ev-2/plugins/second/plugin.json"}, body: raw(t, pluginB.Manifest)},
			{header: tar.Header{Name: "ev-2/plugins/second/skills/s1.md"}, body: pluginB.Files["skills/s1.md"]},
		})

		var (
			colTag    atomic.Value
			evolveTag atomic.Value
		)
		colTag.Store("v2.0.0")
		evolveTag.Store("v1.0.0")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/org/plugins/releases/latest":
				w.Header().Set("Location", "/org/plugins/releases/tag/"+colTag.Load().(string))
				w.WriteHeader(http.StatusFound)
			case "/org/plugins/tar.gz/refs/tags/v2.0.0":
				_, _ = w.Write(collectionTar([]byte("v2.0.0")))
			case "/org/plugins/tar.gz/refs/tags/v2.1.0":
				_, _ = w.Write(collectionTar([]byte("v2.1.0 non-plugin change")))
			case "/org/evolve/releases/latest":
				w.Header().Set("Location", "/org/evolve/releases/tag/"+evolveTag.Load().(string))
				w.WriteHeader(http.StatusFound)
			case "/org/evolve/tar.gz/refs/tags/v1.0.0":
				_, _ = w.Write(evolveV1Tar)
			case "/org/evolve/tar.gz/refs/tags/v2.0.0":
				_, _ = w.Write(evolveV2Tar)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		resolved, err := f.service.ResolveSource(f.ctx, "github:org/plugins", "")
		if err != nil || resolved.Kind != "collection" || resolved.Collection == nil || len(resolved.Collection.Items) != 5 {
			t.Fatalf("ResolveSource collection failed: %+v err=%v", resolved, err)
		}
		var sawBroken, sawDup int
		for _, item := range resolved.Collection.Items {
			if item.Subdir == "plugins/broken" && item.InvalidError != "" {
				sawBroken++
			}
			if item.DuplicateName {
				sawDup++
			}
		}
		if sawBroken != 1 || sawDup != 2 {
			t.Fatalf("expected 1 broken and 2 duplicate items, got broken=%d dup=%d items=%+v", sawBroken, sawDup, resolved.Collection.Items)
		}
		if _, err := f.service.PreviewSource(f.ctx, "github:org/plugins"); !errors.Is(err, errCollectionSource) || !strings.Contains(errors.Describe(err).Detail, "morning plugin install github:org/plugins/plugins/a") {
			t.Fatalf("PreviewSource on collection must return 409 plugin.collection_source with CLI command, got: %v", err)
		}

		if _, err := f.service.InstallSource(f.ctx, "github:org/plugins/plugins/a"); err != nil {
			t.Fatalf("install collection plugin with independent semver 0.3.1 under tag v2.0.0 failed: %v", err)
		}
		colTag.Store("v2.1.0")
		uCol, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uCol["alpha"].State != "current" || uCol["alpha"].Current != "v2.1.0" {
			t.Fatalf("unchanged collection plugin on new tag must silently advance revision: %+v err=%v", uCol["alpha"], err)
		}

		if _, err := f.service.InstallSource(f.ctx, "github:org/evolve"); err != nil {
			t.Fatalf("install legacy plugins/morning single-hit failed: %v", err)
		}
		evolveTag.Store("v2.0.0")
		prevUpd, err := f.service.PreviewSourceForPlugin(f.ctx, "github:org/evolve", "legacy")
		if err != nil || prevUpd.Name != "legacy" || prevUpd.Version != "2.0.0" {
			t.Fatalf("PreviewSourceForPlugin after single->collection evolution failed: %+v err=%v", prevUpd, err)
		}
		uEv, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uEv["legacy"].State != "available" || uEv["legacy"].Revision != "v2.0.0" {
			t.Fatalf("CheckUpdates after single->collection evolution failed: %+v err=%v", uEv["legacy"], err)
		}
		if err := f.service.ApplyUpdates(f.ctx, []string{"legacy"}); err != nil {
			t.Fatalf("ApplyUpdates after single->collection evolution failed: %v", err)
		}
		rowEv, err := f.store.PluginPackage(f.ctx, "legacy")
		if err != nil || rowEv.Source.Revision != "v2.0.0" || rowEv.Source.Spec != "github:org/evolve" {
			t.Fatalf("legacy plugin after update: %+v err=%v", rowEv.Source, err)
		}
	})
}

func TestOpenSourceVersionsAtomFallbackAndTrackingStateMachine(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b1 := makeSkillBundle("ver-pkg", "0.1.0", "v0.1.0")
		b2 := makeSkillBundle("ver-pkg", "0.2.0", "v0.2.0")
		bDev := makeSkillBundle("ver-pkg", "0.3.0", "dev")
		tar1 := buildTestTarGz(t, "repo", b1, 0)
		tar2 := buildTestTarGz(t, "repo", b2, 0)
		tarDev := buildTestTarGz(t, "repo", bDev, 0)
		shaDev := strings.Repeat("d", 40)

		atomEntries := `<entry><link rel="alternate" href="https://github.com/acme/ver/releases/tag/engine/v0.9.0"/><updated>2026-12-28T00:00:00Z</updated><content type="html">&lt;p&gt;Engine&lt;/p&gt;</content></entry>` +
			`<entry><link rel="alternate" href="https://github.com/acme/ver/releases/tag/engine-latest"/><updated>2026-12-27T00:00:00Z</updated><content type="html">&lt;p&gt;Pointer&lt;/p&gt;</content></entry>` +
			`<entry><link rel="alternate" href="https://github.com/acme/ver/releases/tag/v0.2.0-beta.1"/><updated>2026-12-26T00:00:00Z</updated><content type="html">&lt;p&gt;Beta&lt;/p&gt;</content></entry>` +
			`<entry><link rel="alternate" href="https://github.com/acme/ver/releases/tag/v0.2.0"/><updated>2026-12-25T00:00:00Z</updated><content type="html">&lt;ul&gt;&lt;li&gt;First&lt;/li&gt;&lt;li&gt;Second&lt;/li&gt;&lt;/ul&gt;</content></entry>`
		for i := range 6 {
			atomEntries += fmt.Sprintf(`<entry><link rel="alternate" href="https://github.com/acme/ver/releases/tag/engine/v0.1.%d"/><updated>2026-12-20T00:00:00Z</updated><content type="html">Engine</content></entry>`, i)
		}
		atomFeed := `<?xml version="1.0" encoding="UTF-8"?><feed xmlns="http://www.w3.org/2005/Atom">` + atomEntries + `</feed>`

		var apiReleasesHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/acme/ver/releases/latest":
				w.Header().Set("Location", "/acme/ver/releases/tag/engine/v0.9.0")
				w.WriteHeader(http.StatusFound)
			case "/acme/ver/releases.atom":
				_, _ = w.Write([]byte(atomFeed))
			case "/repos/acme/ver/releases":
				apiReleasesHits.Add(1)
				_, _ = w.Write([]byte(`[
					{"tag_name":"engine/v0.9.0","published_at":"2026-12-28T00:00:00Z","draft":false,"prerelease":false},
					{"tag_name":"v0.2.0","published_at":"2026-12-25T00:00:00Z","body":"Release 0.2.0","draft":false,"prerelease":false},
					{"tag_name":"v0.1.0","published_at":"2026-12-20T00:00:00Z","body":"Release 0.1.0","draft":false,"prerelease":false}
				]`))
			case "/repos/acme/ver/commits/develop":
				_, _ = fmt.Fprintf(w, `{"sha":%q}`, shaDev)
			case "/acme/ver/tar.gz/refs/tags/v0.1.0":
				_, _ = w.Write(tar1)
			case "/acme/ver/tar.gz/refs/tags/v0.2.0":
				_, _ = w.Write(tar2)
			case "/acme/ver/tar.gz/" + shaDev:
				_, _ = w.Write(tarDev)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "github:acme/ver"); err != nil {
			t.Fatalf("install with engine/v0.9.0 as Latest must fallback to Atom v0.2.0: %v", err)
		}
		row, _ := f.store.PluginPackage(f.ctx, "ver-pkg")
		if row.Source.Revision != "v0.2.0" {
			t.Fatalf("expected revision v0.2.0, got %q", row.Source.Revision)
		}

		vTracking, err := f.service.ListPluginVersions(f.ctx, "ver-pkg")
		if err != nil || vTracking.Tracking != "latest" || vTracking.Pinned || vTracking.Channels["latest"] != "v0.2.0" {
			t.Fatalf("tracking state mismatch: %+v err=%v", vTracking, err)
		}
		if apiReleasesHits.Load() < 1 {
			t.Fatal("expected window fill from /releases?per_page=50 when Atom had 10 entries with filtered non-plugin tags")
		}
		var gotTags []string
		for _, v := range vTracking.Versions {
			gotTags = append(gotTags, v.Version)
			if v.Version == "v0.2.0" && (!v.Current || !strings.Contains(v.Changelog, "- First\n- Second")) {
				t.Fatalf("v0.2.0 entry mismatch: %+v", v)
			}
		}
		if !slices.Equal(gotTags, []string{"v0.2.0", "v0.2.0-beta.1", "v0.1.0"}) {
			t.Fatalf("filtered sorted tags = %v", gotTags)
		}

		swPin, err := f.service.SwitchPluginVersion(f.ctx, "ver-pkg", model.PluginSwitchVersionOptions{Target: "v0.1.0"})
		if err != nil || !swPin.Switched || swPin.SourceSpec != "github:acme/ver#v0.1.0" || swPin.Revision != "v0.1.0" {
			t.Fatalf("switch to v0.1.0 failed: %+v err=%v", swPin, err)
		}
		vPinned, err := f.service.ListPluginVersions(f.ctx, "ver-pkg")
		if err != nil || !vPinned.Pinned || vPinned.Tracking != "" || vPinned.Channels["latest"] != "v0.2.0" {
			t.Fatalf("pinned state must keep channels[latest]: %+v err=%v", vPinned, err)
		}

		swDev, err := f.service.SwitchPluginVersion(f.ctx, "ver-pkg", model.PluginSwitchVersionOptions{Target: "develop"})
		if err != nil || swDev.SourceSpec != "github:acme/ver#develop" {
			t.Fatalf("switch to develop failed: %+v err=%v", swDev, err)
		}
		vDev, err := f.service.ListPluginVersions(f.ctx, "ver-pkg")
		if err != nil || vDev.Pinned || vDev.Tracking != "develop" || vDev.Channels["develop"] != shaDev || vDev.Channels["latest"] != "v0.2.0" {
			t.Fatalf("explicit branch tracking mismatch: %+v err=%v", vDev, err)
		}

		swLatest, err := f.service.SwitchPluginVersion(f.ctx, "ver-pkg", model.PluginSwitchVersionOptions{Target: "latest"})
		if err != nil || swLatest.SourceSpec != "github:acme/ver" || swLatest.Revision != "v0.2.0" {
			t.Fatalf("switch back to latest must return bare spec: %+v err=%v", swLatest, err)
		}
	})
}

func TestOpenSourceCrossSourceConflictAndDevPreviewCompat(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		dirA := t.TempDir()
		dirB := t.TempDir()
		if err := createDirAndWriteBundle(t, dirA, makeSkillBundle("conflict-pkg", "1.0.0", "From A")); err != nil {
			t.Fatal(err)
		}
		if err := createDirAndWriteBundle(t, dirB, makeSkillBundle("conflict-pkg", "1.0.0", "From B")); err != nil {
			t.Fatal(err)
		}

		if _, err := f.service.InstallSource(f.ctx, dirA); err != nil {
			t.Fatalf("install from dirA: %v", err)
		}
		prevB, err := f.service.PreviewSource(f.ctx, dirB)
		if err != nil || prevB.Conflict == nil || prevB.Conflict.SameSource || !prevB.Conflict.OverwriteBlocked || prevB.Conflict.ExistingSourceSpec != dirA {
			t.Fatalf("cross-source preview conflict mismatch: %+v err=%v", prevB.Conflict, err)
		}
		if _, err := f.service.InstallSource(f.ctx, dirB); !errors.Is(err, errCrossSourceConflict) {
			t.Fatalf("cross-source install must fail with errCrossSourceConflict, got: %v", err)
		}
		if _, err := f.service.AssessPluginToolApproval(f.ctx, "plugin.install", raw(t, map[string]any{"op": "install", "source": dirB})); !errors.Is(err, errCrossSourceConflict) {
			t.Fatalf("AssessPluginToolApproval must pre-check cross-source conflict, got: %v", err)
		}
		if err := f.service.Uninstall(f.ctx, "conflict-pkg"); err != nil {
			t.Fatal(err)
		}

		devDir := filepath.Join(t.TempDir(), "dev-plug")
		if err := createDirAndWriteBundle(t, devDir, makeSkillBundle("dev-compat", "1.0.0", "Dev plugin")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatal(err)
		}
		prevDevSame, err := f.service.PreviewSource(f.ctx, devDir)
		if err != nil || prevDevSame.Conflict == nil || !prevDevSame.Conflict.SameSource || prevDevSame.Conflict.OverwriteBlocked {
			t.Fatalf("same dev directory preview must report SameSource=true: %+v err=%v", prevDevSame.Conflict, err)
		}
		prevInline, err := f.service.PreviewBundle(f.ctx, makeSkillBundle("dev-compat", "1.0.0", "Inline"))
		if err != nil || prevInline.Conflict == nil || prevInline.Conflict.SameSource {
			t.Fatalf("inline bundle preview against dev plugin must report SameSource=false: %+v err=%v", prevInline.Conflict, err)
		}
	})
}

func createDirAndWriteBundle(t *testing.T, dir string, b model.PluginBundle) error {
	t.Helper()
	if err := writePackageFile(filepath.Join(dir, "plugin.json"), raw(t, b.Manifest)); err != nil {
		return err
	}
	for name, data := range b.Files {
		if err := writePackageFile(filepath.Join(dir, filepath.FromSlash(name)), data); err != nil {
			return err
		}
	}
	return nil
}

func TestOpenSourceI18nMetadataAndLocalizedReadmes(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:         "i18n-demo",
				Version:      "1.0.0",
				Title:        "Telegram",
				Titles:       map[string]string{"zh-Hans": "电报"},
				Description:  "English description",
				Descriptions: map[string]string{"zh-Hans": "中文简介"},
				Skills:       []model.PluginSkill{{ID: "s1", Name: "S1", File: "skills/s1.md"}},
			},
			Files: map[string][]byte{
				"skills/s1.md":    []byte("# Skill\n"),
				"README.md":       []byte("# English README\n"),
				"README.zh-CN.md": []byte("# 中文 README\n"),
				"README.ja.md":    []byte("# 日本語 README\n"),
				"README.dev.md":   []byte("# Ignored non-locale\n"),
				"README.old.md":   []byte("# Ignored non-locale\n"),
				"CHANGELOG.md":    []byte("# Changelog\n"),
			},
		}

		caseCollide := b
		caseCollide.Files = map[string][]byte{
			"skills/s1.md":    []byte("# Skill\n"),
			"README.zh-CN.md": []byte("# 中文 README\n"),
			"README.zh-cn.md": []byte("# Duplicate case should lose\n"),
		}
		if got := caseCollide.LocalizedReadmePaths(); !slices.Equal(got, []string{"README.zh-CN.md"}) {
			t.Fatalf("case collision must pick lexicographical first, got %v", got)
		}

		badNul := b
		badNul.Manifest.Titles = map[string]string{"zh-Hans": "bad\x00title"}
		if err := Validate(badNul); err == nil {
			t.Fatal("expected NUL byte in titles to fail Validate")
		}
		badUTF8 := b
		badUTF8.Files = map[string][]byte{
			"skills/s1.md":    []byte("# Skill\n"),
			"README.zh-CN.md": {0xff, 0xfe},
		}
		if err := Validate(badUTF8); err == nil {
			t.Fatal("expected invalid UTF-8 in localized README to fail Validate")
		}

		preview, err := f.service.PreviewBundle(f.ctx, b)
		if err != nil {
			t.Fatalf("PreviewBundle: %v", err)
		}
		if preview.Titles["zh-Hans"] != "电报" || preview.Descriptions["zh-Hans"] != "中文简介" {
			t.Fatalf("preview i18n metadata mismatch: titles=%+v descriptions=%+v", preview.Titles, preview.Descriptions)
		}
		if len(preview.Readmes) != 2 || preview.Readmes["zh-CN"] != "# 中文 README\n" || preview.Readmes["ja"] != "# 日本語 README\n" {
			t.Fatalf("preview localized readmes mismatch: %+v", preview.Readmes)
		}

		if _, err := f.service.Install(f.ctx, b, ""); err != nil {
			t.Fatalf("Install i18n-demo: %v", err)
		}
		if got := b.EffectiveDocs(); !slices.Equal(got, []string{"README.md", "CHANGELOG.md"}) {
			t.Fatalf("EffectiveDocs must remain unchanged, got %v", got)
		}
		docs, err := f.service.Documents(f.ctx, "i18n-demo")
		if err != nil || len(docs) != 3 {
			t.Fatalf("Documents must remain unchanged (plugin.json + README.md + CHANGELOG.md), got %d err=%v", len(docs), err)
		}
		displayDocs, err := f.service.DisplayDocuments(f.ctx, "i18n-demo")
		if err != nil || len(displayDocs) != 5 {
			t.Fatalf("DisplayDocuments must include localized READMEs, got %d err=%v", len(displayDocs), err)
		}
		list, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		idx := slices.IndexFunc(list, func(item model.PluginSummary) bool { return item.Name == "i18n-demo" })
		if idx < 0 || list[idx].Titles["zh-Hans"] != "电报" || list[idx].Descriptions["zh-Hans"] != "中文简介" || !slices.Equal(list[idx].Documents, []string{"README.md", "CHANGELOG.md"}) {
			t.Fatalf("ManagementList i18n summary mismatch: %+v", list[idx])
		}
	})
}
