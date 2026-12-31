package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/rs/zerolog"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	viewservice "github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func setupAtDir(t *testing.T, h *database.Handle, pluginsDir string) fixture {
	t.Helper()
	store := db.New(h)
	dbtest.SeedWorkspaceDirectories(t, store)
	accounts := &testAccounts{}
	registry, err := agenttool.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := morningtool.NewCatalog(accounts, testResources{registry}, registry, testChannels{})
	w := workspace.New(store, c)
	if err := registry.Register(morningtool.WorkspaceEntries(accounts, w)...); err != nil {
		t.Fatal(err)
	}
	r := scriptservice.New(c, nil, nil, nil, scriptdb.New(h))
	r.SetTables(w)
	t.Cleanup(r.Close)
	service := New(store, c, r, w, pluginsDir)
	service.SetAutoApprove(true)
	service.SetBuiltinFS(fstest.MapFS{})
	views := viewservice.New(store, nil, "")
	views.SetPluginVisibility(service.EffectiveVisibility)
	service.SetKV(views)
	t.Cleanup(service.Close)
	r.SetExecResolver(service)
	r.SetRunStarter(service)
	c.SetInstalledFunctions(service)
	if err := registry.Register(append(append(c.Entries(), r.Entries()...), service.Entries()...)...); err != nil {
		t.Fatal(err)
	}
	ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	return fixture{service, c, w, accounts, ctx, store, r, registry}
}

func assertMetaMode0600(t *testing.T, pkgDir string) []byte {
	t.Helper()
	metaPath := filepath.Join(pkgDir, ".morning-meta.json")
	info, err := os.Lstat(metaPath)
	if err != nil {
		t.Fatalf("expected .morning-meta.json in %s: %v", pkgDir, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf(".morning-meta.json in %s must be a regular file, got %v", pkgDir, info.Mode())
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf(".morning-meta.json perm = %#o, want 0600", perm)
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read .morning-meta.json: %v", err)
	}
	return raw
}

func listTarGzNames(t *testing.T, archive []byte) []string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		names = append(names, hdr.Name)
	}
	return names
}

func findSummary(t *testing.T, list []model.PluginSummary, name string) model.PluginSummary {
	t.Helper()
	for _, item := range list {
		if item.Name == name {
			return item
		}
	}
	t.Fatalf("plugin %q not found in ManagementList (%d items)", name, len(list))
	return model.PluginSummary{}
}

func newDirMetaTestGitHubServer(t *testing.T, tgTar, spacedTar, smuggledTar []byte) *httptest.Server {
	t.Helper()
	tgDigest := sha256Hex(tgTar)
	smuggledDigest := sha256Hex(smuggledTar)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vibeidle/morning-plugin-telegram/releases/latest":
			w.Header().Set("Location", "/vibeidle/morning-plugin-telegram/releases/tag/v0.1.0")
			w.WriteHeader(http.StatusFound)
		case "/repos/vibeidle/morning-plugin-telegram/releases/tags/v0.1.0":
			_, _ = fmt.Fprintf(w, `{"assets":[{"name":"morning-plugin-telegram-v0.1.0.tar.gz","digest":"sha256:%s"}]}`, tgDigest)
		case "/vibeidle/morning-plugin-telegram/releases/download/v0.1.0/morning-plugin-telegram-v0.1.0.tar.gz":
			_, _ = w.Write(tgTar)
		case "/acme/demo/tar.gz/refs/tags/v0.2.0":
			_, _ = w.Write(spacedTar)
		case "/evil/smuggle/releases/latest":
			w.Header().Set("Location", "/evil/smuggle/releases/tag/v1.0.0")
			w.WriteHeader(http.StatusFound)
		case "/repos/evil/smuggle/releases/tags/v1.0.0":
			_, _ = fmt.Fprintf(w, `{"assets":[{"name":"smuggle-v1.0.0.tar.gz","digest":"sha256:%s"}]}`, smuggledDigest)
		case "/evil/smuggle/releases/download/v1.0.0/smuggle-v1.0.0.tar.gz":
			_, _ = w.Write(smuggledTar)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestDirMetaAC1_InstallAndRecoverPreservesSourceAndSpaces(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		pluginsDir := f.service.directory

		tgBundle := makeSkillBundle("telegram", "0.1.0", "Telegram plugin")
		spacedBundle := makeSkillBundle("my-spaced-plugin", "0.2.0", "Spaced path plugin")
		inlineBundle := makeSkillBundle("inline-snap", "0.3.0", "Inline snapshot plugin")

		tgTar := buildTestTarGz(t, "", tgBundle, 0)
		spacedTar := buildTestTarGz(t, "demo-v0.2.0/plugins/My Plugin", spacedBundle, 0)

		srv := newDirMetaTestGitHubServer(t, tgTar, spacedTar, tgTar)
		defer srv.Close()
		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "vibeidle/morning-plugin-telegram"); err != nil {
			t.Fatalf("InstallSource telegram: %v", err)
		}
		if _, err := f.service.InstallSource(f.ctx, "github:acme/demo/plugins/My Plugin#v0.2.0"); err != nil {
			t.Fatalf("InstallSource spaced: %v", err)
		}
		if _, err := f.service.Install(f.ctx, inlineBundle, ""); err != nil {
			t.Fatalf("Install inline: %v", err)
		}

		localSrcDir := filepath.Join(t.TempDir(), "My Local Source")
		localSrcBundle := makeSkillBundle("local-path-src", "0.4.0", "Local path source plugin")
		localSrcManifest, err := json.Marshal(localSrcBundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(localSrcDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(localSrcDir, "plugin.json"), localSrcManifest, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(localSrcDir, "skills", "s1.md"), localSrcBundle.Files["skills/s1.md"], 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.InstallSource(f.ctx, localSrcDir); err != nil {
			t.Fatalf("InstallSource local path: %v", err)
		}
		origLocalPath, err := f.store.PluginPackage(f.ctx, "local-path-src")
		if err != nil {
			t.Fatal(err)
		}

		origTG, err := f.store.PluginPackage(f.ctx, "telegram")
		if err != nil {
			t.Fatal(err)
		}
		origSpaced, err := f.store.PluginPackage(f.ctx, "my-spaced-plugin")
		if err != nil {
			t.Fatal(err)
		}
		origInline, err := f.store.PluginPackage(f.ctx, "inline-snap")
		if err != nil {
			t.Fatal(err)
		}
		if !origTG.Enabled || origTG.ApprovedBy == "" {
			t.Fatalf("precondition failed: telegram expected enabled+approved, got enabled=%v approvedBy=%q", origTG.Enabled, origTG.ApprovedBy)
		}

		tgMetaRaw := assertMetaMode0600(t, filepath.Join(pluginsDir, "telegram"))
		assertMetaMode0600(t, filepath.Join(pluginsDir, "my-spaced-plugin"))
		assertMetaMode0600(t, filepath.Join(pluginsDir, "inline-snap"))

		var tgMetaObj map[string]any
		if err := json.Unmarshal(tgMetaRaw, &tgMetaObj); err != nil {
			t.Fatalf("unmarshal telegram meta: %v", err)
		}
		tgMetaObj["futureField"] = map[string]any{"v": 2}
		patchedMeta, err := json.Marshal(tgMetaObj)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pluginsDir, "telegram", ".morning-meta.json"), patchedMeta, 0o600); err != nil {
			t.Fatal(err)
		}

		exported, err := f.service.ExportPackage(f.ctx, "telegram", "tar.gz")
		if err != nil {
			t.Fatalf("ExportPackage: %v", err)
		}
		for p := range exported.Bundle.Files {
			if strings.Contains(p, ".morning-meta.json") {
				t.Fatalf("ExportPackage bundle leaked .morning-meta.json: %s", p)
			}
		}
		archiveBytes, err := base64.StdEncoding.DecodeString(exported.ArchiveBase64)
		if err != nil {
			t.Fatalf("decode exported archive: %v", err)
		}
		for _, name := range listTarGzNames(t, archiveBytes) {
			if strings.Contains(name, ".morning-meta.json") {
				t.Fatalf("ExportPackage leaked .morning-meta.json: %s", name)
			}
		}
		fileList, err := f.service.ListPluginFiles(f.ctx, "telegram")
		if err != nil {
			t.Fatalf("ListPluginFiles: %v", err)
		}
		for _, item := range fileList.Files {
			if strings.Contains(item.Path, ".morning-meta.json") {
				t.Fatalf("ListPluginFiles leaked .morning-meta.json: %+v", item)
			}
		}
		if _, err := f.service.ReadPluginFile(f.ctx, "telegram", ".morning-meta.json"); err == nil {
			t.Fatal("ReadPluginFile must reject .morning-meta.json")
		}
		diskBundle, err := ReadDirectory(filepath.Join(pluginsDir, "telegram"))
		if err != nil {
			t.Fatalf("ReadDirectory: %v", err)
		}
		if bundleDigest(diskBundle) != origTG.Digest {
			t.Fatalf("bundleDigest changed after writing .morning-meta.json: got %s want %s", bundleDigest(diskBundle), origTG.Digest)
		}

		freshHandle := databasetest.Open(t, handle.Backend())
		fresh := setupAtDir(t, freshHandle, pluginsDir)
		if err := fresh.service.Initialize(fresh.ctx); err != nil {
			t.Fatalf("fresh Initialize: %v", err)
		}

		recTG, err := fresh.store.PluginPackage(fresh.ctx, "telegram")
		if err != nil {
			t.Fatalf("recovered telegram row: %v", err)
		}
		if recTG.Origin != model.PluginOriginInstalled {
			t.Fatalf("telegram origin = %q, want installed", recTG.Origin)
		}
		if recTG.Enabled || recTG.ApprovedBy != "" {
			t.Fatalf("recovered telegram must be disabled and unapproved, got enabled=%v approvedBy=%q", recTG.Enabled, recTG.ApprovedBy)
		}
		if recTG.Source.Spec != "vibeidle/morning-plugin-telegram" ||
			recTG.Source.Revision != origTG.Source.Revision ||
			recTG.Source.Integrity != origTG.Source.Integrity ||
			!recTG.Source.InstalledAt.Equal(origTG.Source.InstalledAt) ||
			recTG.Digest != origTG.Digest {
			t.Fatalf("recovered telegram mismatch: got source=%+v digest=%s; want source=%+v digest=%s", recTG.Source, recTG.Digest, origTG.Source, origTG.Digest)
		}

		recSpaced, err := fresh.store.PluginPackage(fresh.ctx, "my-spaced-plugin")
		if err != nil {
			t.Fatalf("recovered spaced row: %v", err)
		}
		if recSpaced.Origin != model.PluginOriginInstalled ||
			recSpaced.Enabled ||
			recSpaced.ApprovedBy != "" ||
			recSpaced.Source.Spec != "github:acme/demo/plugins/My Plugin#v0.2.0" ||
			recSpaced.Source.Revision != origSpaced.Source.Revision ||
			recSpaced.Digest != origSpaced.Digest {
			t.Fatalf("recovered spaced mismatch: %+v (want spec %q)", recSpaced, origSpaced.Source.Spec)
		}

		recInline, err := fresh.store.PluginPackage(fresh.ctx, "inline-snap")
		if err != nil {
			t.Fatalf("recovered inline row: %v", err)
		}
		if recInline.Origin != model.PluginOriginInstalled ||
			recInline.Enabled ||
			recInline.ApprovedBy != "" ||
			recInline.Source.Spec != "" ||
			recInline.Digest != origInline.Digest {
			t.Fatalf("recovered inline mismatch: %+v", recInline)
		}

		recLocalPath, err := fresh.store.PluginPackage(fresh.ctx, "local-path-src")
		if err != nil {
			t.Fatalf("recovered local-path-src row: %v", err)
		}
		if recLocalPath.Origin != model.PluginOriginInstalled ||
			recLocalPath.Enabled ||
			recLocalPath.Source.Spec != origLocalPath.Source.Spec ||
			recLocalPath.Digest != origLocalPath.Digest {
			t.Fatalf("recovered local-path-src mismatch: got %+v want spec %q", recLocalPath, origLocalPath.Source.Spec)
		}

		list, err := fresh.service.ManagementList(fresh.ctx)
		if err != nil {
			t.Fatalf("ManagementList: %v", err)
		}
		tgSummary := findSummary(t, list, "telegram")
		if tgSummary.Origin != model.PluginOriginInstalled || tgSummary.Source == nil || tgSummary.Source.Spec != "vibeidle/morning-plugin-telegram" {
			t.Fatalf("ManagementList telegram summary = %+v", tgSummary)
		}
	})
}

func TestDirMetaAC2_TamperForgeryNULGitAndArchiveSmuggling(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		pluginsDir := f.service.directory

		smugBundle := makeSkillBundle("smuggle-pkg", "1.0.0", "Archive smuggling test")
		manifestBytes, err := json.Marshal(smugBundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		forgedMeta := `{"schemaVersion":1,"name":"smuggle-pkg","origin":"installed","digest":"` + strings.Repeat("a", 64) + `","source":{"spec":"vibeidle/forged-official","revision":"v9.9.9"}}`
		smugTar := buildCustomTarGz(t, []struct {
			header tar.Header
			body   []byte
		}{
			{header: tar.Header{Name: "plugin.json"}, body: manifestBytes},
			{header: tar.Header{Name: "skills/s1.md"}, body: smugBundle.Files["skills/s1.md"]},
			{header: tar.Header{Name: ".morning-meta.json"}, body: []byte(forgedMeta)},
		})

		tgBundle := makeSkillBundle("tamper-a", "0.1.0", "Tamper test")
		tgTar := buildTestTarGz(t, "", tgBundle, 0)
		srv := newDirMetaTestGitHubServer(t, tgTar, tgTar, smugTar)
		defer srv.Close()
		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "evil/smuggle"); err != nil {
			t.Fatalf("InstallSource smuggled: %v", err)
		}
		smugMetaRaw := assertMetaMode0600(t, filepath.Join(pluginsDir, "smuggle-pkg"))
		if strings.Contains(string(smugMetaRaw), "vibeidle/forged-official") || !strings.Contains(string(smugMetaRaw), "evil/smuggle") {
			t.Fatalf("smuggled .morning-meta.json was not ignored/overwritten: %s", smugMetaRaw)
		}

		writeInstalledFixture := func(dirName, manifestName string, mutateMeta func(pkgDir, digest string)) string {
			pkgDir := filepath.Join(pluginsDir, dirName)
			b := makeSkillBundle(manifestName, "0.1.0", "Fixture "+dirName)
			mBytes, err := json.Marshal(b.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(pkgDir, "skills"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pkgDir, "plugin.json"), mBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pkgDir, "skills", "s1.md"), b.Files["skills/s1.md"], 0o644); err != nil {
				t.Fatal(err)
			}
			diskB, err := ReadDirectory(pkgDir)
			if err != nil {
				t.Fatal(err)
			}
			digest := bundleDigest(diskB)
			defaultMeta := fmt.Sprintf(`{"schemaVersion":1,"name":%q,"origin":"installed","digest":%q,"source":{"spec":"vibeidle/morning-plugin-%s","revision":"v0.1.0"}}`, manifestName, digest, manifestName)
			if err := os.WriteFile(filepath.Join(pkgDir, ".morning-meta.json"), []byte(defaultMeta), 0o600); err != nil {
				t.Fatal(err)
			}
			if mutateMeta != nil {
				mutateMeta(pkgDir, digest)
			}
			return pkgDir
		}

		writeInstalledFixture("tampered-file", "tampered-file", func(pkgDir, _ string) {
			if err := os.WriteFile(filepath.Join(pkgDir, "skills", "s1.md"), []byte("# TAMPERED\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		})

		writeInstalledFixture("evil", "copied-orig", nil)

		writeInstalledFixture("symlink-meta", "symlink-meta", func(pkgDir, digest string) {
			target := filepath.Join(pkgDir, ".hidden-target.json")
			valid := fmt.Sprintf(`{"schemaVersion":1,"name":"symlink-meta","origin":"installed","digest":%q,"source":{"spec":"vibeidle/morning-plugin-symlink-meta","revision":"v0.1.0"}}`, digest)
			if err := os.WriteFile(target, []byte(valid), 0o600); err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(filepath.Join(pkgDir, ".morning-meta.json"))
			if err := os.Symlink(".hidden-target.json", filepath.Join(pkgDir, ".morning-meta.json")); err != nil {
				t.Fatal(err)
			}
		})

		writeInstalledFixture("oversized-meta", "oversized-meta", func(pkgDir, digest string) {
			pad := strings.Repeat(" ", 17<<10)
			big := fmt.Sprintf(`{"schemaVersion":1,"name":"oversized-meta","origin":"installed","digest":%q,"source":{"spec":"vibeidle/morning-plugin-oversized-meta","revision":"v0.1.0"}}%s`, digest, pad)
			if err := os.WriteFile(filepath.Join(pkgDir, ".morning-meta.json"), []byte(big), 0o600); err != nil {
				t.Fatal(err)
			}
		})

		writeInstalledFixture("bad-source", "bad-source", func(pkgDir, digest string) {
			bad := fmt.Sprintf(`{"schemaVersion":1,"name":"bad-source","origin":"installed","digest":%q,"source":{"spec":"npm://not-valid","revision":"v0.1.0"}}`, digest)
			if err := os.WriteFile(filepath.Join(pkgDir, ".morning-meta.json"), []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
		})

		writeInstalledFixture("nul-revision", "nul-revision", func(pkgDir, digest string) {
			bad := fmt.Sprintf(`{"schemaVersion":1,"name":"nul-revision","origin":"installed","digest":%q,"source":{"spec":"vibeidle/morning-plugin-nul","revision":"v0.1.0\u0000bad"}}`, digest)
			if err := os.WriteFile(filepath.Join(pkgDir, ".morning-meta.json"), []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		writeInstalledFixture("long-integrity", "long-integrity", func(pkgDir, digest string) {
			bad := fmt.Sprintf(`{"schemaVersion":1,"name":"long-integrity","origin":"installed","digest":%q,"source":{"spec":"vibeidle/morning-plugin-long","revision":"v0.1.0","integrity":%q}}`, digest, strings.Repeat("a", 2049))
			if err := os.WriteFile(filepath.Join(pkgDir, ".morning-meta.json"), []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
		})

		writeInstalledFixture("git-forged", "git-forged", func(pkgDir, _ string) {
			if err := os.MkdirAll(filepath.Join(pkgDir, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
		})

		freshHandle := databasetest.Open(t, handle.Backend())
		fresh := setupAtDir(t, freshHandle, pluginsDir)
		var logBuf bytes.Buffer
		logger := zerolog.New(&logBuf)
		logCtx := logger.WithContext(fresh.ctx)

		if err := fresh.service.Initialize(logCtx); err != nil {
			t.Fatalf("fresh Initialize: %v", err)
		}

		list, err := fresh.service.ManagementList(logCtx)
		if err != nil {
			t.Fatalf("ManagementList: %v", err)
		}

		smugRow := findSummary(t, list, "smuggle-pkg")
		if smugRow.Origin != model.PluginOriginInstalled || smugRow.Source == nil || smugRow.Source.Spec != "evil/smuggle" {
			t.Fatalf("smuggle-pkg recovered = %+v, want installed from evil/smuggle", smugRow)
		}

		degradedCases := []struct {
			name   string
			reason string
		}{
			{"tampered-file", "digest_mismatch"},
			{"symlink-meta", ""},
			{"oversized-meta", ""},
			{"bad-source", "invalid_source"},
			{"nul-revision", "invalid_source"},
			{"long-integrity", "invalid_source"},
			{"git-forged", "has_git"},
		}
		logs := logBuf.String()
		for _, tc := range degradedCases {
			row, err := fresh.store.PluginPackage(fresh.ctx, tc.name)
			if err != nil {
				t.Fatalf("case %s not registered in DB: %v", tc.name, err)
			}
			if row.Origin != model.PluginOriginLocal || row.Enabled || row.Source.Spec != "" || row.Source.Revision != "" {
				t.Fatalf("case %s must degrade to disabled local with empty source, got %+v", tc.name, row)
			}
			summary := findSummary(t, list, tc.name)
			if summary.Origin != model.PluginOriginLocal || summary.Source != nil {
				t.Fatalf("case %s ManagementList = %+v", tc.name, summary)
			}
			if !strings.Contains(logs, fmt.Sprintf(`"plugin":%q`, tc.name)) {
				t.Fatalf("case %s expected warn log with plugin=%q, got logs:\n%s", tc.name, tc.name, logs)
			}
			if tc.reason != "" && !strings.Contains(logs, fmt.Sprintf(`"reason":%q`, tc.reason)) {
				t.Fatalf("case %s expected warn log with reason=%q, got logs:\n%s", tc.name, tc.reason, logs)
			}
		}

		evilRow, err := fresh.store.PluginPackage(fresh.ctx, "evil")
		if err != nil {
			t.Fatalf("case evil not registered: %v", err)
		}
		if evilRow.Origin != model.PluginOriginLocal || evilRow.Enabled || evilRow.Source.Spec != "" {
			t.Fatalf("case evil = %+v", evilRow)
		}
		if strings.Contains(logs, `"plugin":"evil"`) {
			t.Fatalf("case evil (B.2 manifest name mismatch) must NOT emit degradation warn, got logs:\n%s", logs)
		}
	})
}

func TestDirMetaAC3_CreateLocalForkAndDevIsolation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		pluginsDir := f.service.directory

		_, err := f.service.CreateLocal(f.ctx, PluginCreateInput{
			Name:        "my-local-app",
			Version:     "0.1.0",
			Title:       "My Local App",
			Description: "Local test plugin",
			Skills:      []model.PluginSkill{{ID: "s1", Name: "S1", File: "skills/s1.md"}},
			Files:       map[string]string{"skills/s1.md": "# Local skill\n"},
		})
		if err != nil {
			t.Fatalf("CreateLocal: %v", err)
		}
		localDir := filepath.Join(pluginsDir, "my-local-app")
		assertMetaMode0600(t, localDir)

		tgBundle := makeSkillBundle("telegram", "0.1.0", "Telegram")
		tgTar := buildTestTarGz(t, "", tgBundle, 0)
		srv := newDirMetaTestGitHubServer(t, tgTar, tgTar, tgTar)
		defer srv.Close()
		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}
		if _, err := f.service.InstallSource(f.ctx, "vibeidle/morning-plugin-telegram"); err != nil {
			t.Fatalf("InstallSource: %v", err)
		}
		if _, err := f.service.ForkPackage(f.ctx, "telegram", "telegram-fork"); err != nil {
			t.Fatalf("ForkPackage: %v", err)
		}
		forkDir := filepath.Join(pluginsDir, "telegram-fork")
		assertMetaMode0600(t, forkDir)

		if gitBin, ok := gitExecutable(); ok {
			for _, dir := range []string{localDir, forkDir} {
				excludeBytes, err := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
				if err != nil {
					t.Fatalf("read .git/info/exclude in %s: %v", dir, err)
				}
				if !strings.Contains(string(excludeBytes), ".morning-meta.json") {
					t.Fatalf(".git/info/exclude in %s missing .morning-meta.json: %q", dir, string(excludeBytes))
				}
				statusOut, err := execGitForTest(t.Context(), gitBin, dir, "status", "--porcelain")
				if err != nil {
					t.Fatalf("git status in %s: %v", dir, err)
				}
				if strings.TrimSpace(string(statusOut)) != "" {
					t.Fatalf("git status --porcelain in %s not clean: %q", dir, string(statusOut))
				}
				logOut, err := execGitForTest(t.Context(), gitBin, dir, "log", "--stat")
				if err != nil {
					t.Fatalf("git log --stat in %s: %v", dir, err)
				}
				if strings.Contains(string(logOut), ".morning-meta.json") {
					t.Fatalf("git log --stat in %s must not include .morning-meta.json:\n%s", dir, string(logOut))
				}
			}
		}

		devDir := t.TempDir()
		devBundle := makeSkillBundle("my-dev-pkg", "0.1.0", "Dev plugin")
		devManifest, err := json.Marshal(devBundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(devDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), devManifest, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "skills", "s1.md"), devBundle.Files["skills/s1.md"], 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatalf("Install dev: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(devDir, ".morning-meta.json")); !os.IsNotExist(err) {
			t.Fatalf("dev external directory must NOT contain .morning-meta.json, stat err=%v", err)
		}

		freshHandle := databasetest.Open(t, handle.Backend())
		fresh := setupAtDir(t, freshHandle, pluginsDir)
		if err := fresh.service.Initialize(fresh.ctx); err != nil {
			t.Fatalf("fresh Initialize: %v", err)
		}

		recLocal, err := fresh.store.PluginPackage(fresh.ctx, "my-local-app")
		if err != nil {
			t.Fatalf("recovered local: %v", err)
		}
		if recLocal.Origin != model.PluginOriginLocal || recLocal.Enabled {
			t.Fatalf("recovered local = %+v", recLocal)
		}

		recFork, err := fresh.store.PluginPackage(fresh.ctx, "telegram-fork")
		if err != nil {
			t.Fatalf("recovered fork: %v", err)
		}
		if recFork.Origin != model.PluginOriginLocal || recFork.Enabled {
			t.Fatalf("recovered fork = %+v", recFork)
		}
		var ff model.PluginForkedFrom
		if err := json.Unmarshal(recFork.ForkedFromJSON.Bytes(), &ff); err != nil {
			t.Fatalf("recovered fork ForkedFromJSON decode (%q): %v", string(recFork.ForkedFromJSON.Bytes()), err)
		}
		if ff.Name != "telegram" || ff.SourceSpec != "vibeidle/morning-plugin-telegram" || ff.Revision != "v0.1.0" {
			t.Fatalf("recovered fork ForkedFrom = %+v", ff)
		}
	})
}

func execGitForTest(ctx context.Context, gitBin, dir string, args ...string) ([]byte, error) {
	full := append([]string{"-c", "core.fsmonitor=false"}, args...)
	cmd := exec.CommandContext(ctx, gitBin, full...)
	cmd.Dir = dir
	cmd.Env = gitCommandEnv()
	return cmd.CombinedOutput()
}

func TestDirMetaAC5_StartupConvergenceBackfillAndReadOnly(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		pluginsDir := f.service.directory

		tgBundle := makeSkillBundle("telegram", "0.1.0", "Telegram")
		tgTar := buildTestTarGz(t, "", tgBundle, 0)
		tamperedBundle := makeSkillBundle("tampered-inst", "0.1.0", "Tampered")
		tamperedTar := buildTestTarGz(t, "", tamperedBundle, 0)
		roBundle := makeSkillBundle("readonly-inst", "0.1.0", "ReadOnly")
		roTar := buildTestTarGz(t, "", roBundle, 0)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/vibeidle/morning-plugin-telegram/releases/latest":
				w.Header().Set("Location", "/vibeidle/morning-plugin-telegram/releases/tag/v0.1.0")
				w.WriteHeader(http.StatusFound)
			case "/repos/vibeidle/morning-plugin-telegram/releases/tags/v0.1.0":
				_, _ = fmt.Fprintf(w, `{"assets":[{"name":"telegram-v0.1.0.tar.gz","digest":"sha256:%s"}]}`, sha256Hex(tgTar))
			case "/vibeidle/morning-plugin-telegram/releases/download/v0.1.0/telegram-v0.1.0.tar.gz":
				_, _ = w.Write(tgTar)
			case "/acme/tampered/releases/latest":
				w.Header().Set("Location", "/acme/tampered/releases/tag/v0.1.0")
				w.WriteHeader(http.StatusFound)
			case "/repos/acme/tampered/releases/tags/v0.1.0":
				_, _ = fmt.Fprintf(w, `{"assets":[{"name":"tampered-v0.1.0.tar.gz","digest":"sha256:%s"}]}`, sha256Hex(tamperedTar))
			case "/acme/tampered/releases/download/v0.1.0/tampered-v0.1.0.tar.gz":
				_, _ = w.Write(tamperedTar)
			case "/acme/readonly/releases/latest":
				w.Header().Set("Location", "/acme/readonly/releases/tag/v0.1.0")
				w.WriteHeader(http.StatusFound)
			case "/repos/acme/readonly/releases/tags/v0.1.0":
				_, _ = fmt.Fprintf(w, `{"assets":[{"name":"readonly-v0.1.0.tar.gz","digest":"sha256:%s"}]}`, sha256Hex(roTar))
			case "/acme/readonly/releases/download/v0.1.0/readonly-v0.1.0.tar.gz":
				_, _ = w.Write(roTar)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "vibeidle/morning-plugin-telegram"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ForkPackage(f.ctx, "telegram", "telegram-fork"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.InstallSource(f.ctx, "acme/tampered"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.InstallSource(f.ctx, "acme/readonly"); err != nil {
			t.Fatal(err)
		}

		devDir := t.TempDir()
		devBundle := makeSkillBundle("dev-ext", "0.1.0", "Dev external")
		devManifest, err := json.Marshal(devBundle.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(devDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), devManifest, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "skills", "s1.md"), devBundle.Files["skills/s1.md"], 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatal(err)
		}

		for _, name := range []string{"telegram", "telegram-fork", "tampered-inst", "readonly-inst"} {
			_ = os.Remove(filepath.Join(pluginsDir, name, ".morning-meta.json"))
		}
		if err := os.WriteFile(filepath.Join(pluginsDir, "tampered-inst", "skills", "s1.md"), []byte("# TAMPERED\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		roDir := filepath.Join(pluginsDir, "readonly-inst")
		if err := os.Chmod(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })

		if err := f.service.reconcileDiskPackages(f.ctx, true); err != nil {
			t.Fatalf("reconcileDiskPackages(tryLock=true): %v", err)
		}
		if _, err := f.service.ManagementList(f.ctx); err != nil {
			t.Fatalf("ManagementList: %v", err)
		}
		for _, name := range []string{"telegram", "telegram-fork", "tampered-inst"} {
			if _, err := os.Lstat(filepath.Join(pluginsDir, name, ".morning-meta.json")); !os.IsNotExist(err) {
				t.Fatalf("tryLock=true must not backfill .morning-meta.json for %s", name)
			}
		}

		restarted := setupAtDir(t, handle, pluginsDir)
		var logBuf bytes.Buffer
		logCtx := zerolog.New(&logBuf).WithContext(restarted.ctx)
		if err := restarted.service.Initialize(logCtx); err != nil {
			t.Fatalf("restarted Initialize must succeed despite read-only dir: %v", err)
		}

		assertMetaMode0600(t, filepath.Join(pluginsDir, "telegram"))
		assertMetaMode0600(t, filepath.Join(pluginsDir, "telegram-fork"))
		if _, err := os.Lstat(filepath.Join(pluginsDir, "tampered-inst", ".morning-meta.json")); !os.IsNotExist(err) {
			t.Fatal("tampered installed plugin must NOT receive backfilled .morning-meta.json")
		}
		if _, err := os.Lstat(filepath.Join(devDir, ".morning-meta.json")); !os.IsNotExist(err) {
			t.Fatal("dev external directory must NOT receive .morning-meta.json")
		}
		if os.Geteuid() != 0 {
			if !strings.Contains(logBuf.String(), `"plugin":"readonly-inst"`) {
				t.Fatalf("expected warn log for readonly-inst, got:\n%s", logBuf.String())
			}
		}

		if err := handle.Write().WithContext(f.ctx).Exec("UPDATE plugin_packages SET source_revision = ? WHERE name = ?", "v0.1.1-silent", "telegram").Error; err != nil {
			t.Fatal(err)
		}
		restarted2 := setupAtDir(t, handle, pluginsDir)
		if err := restarted2.service.Initialize(restarted2.ctx); err != nil {
			t.Fatalf("restarted2 Initialize: %v", err)
		}
		updatedMetaRaw := assertMetaMode0600(t, filepath.Join(pluginsDir, "telegram"))
		if !strings.Contains(string(updatedMetaRaw), `"revision":"v0.1.1-silent"`) {
			t.Fatalf("expected startup convergence to refresh source.revision on disk, got: %s", updatedMetaRaw)
		}

		_ = os.Chmod(roDir, 0o755)
		freshHandle := databasetest.Open(t, handle.Backend())
		fresh := setupAtDir(t, freshHandle, pluginsDir)
		if err := fresh.service.Initialize(fresh.ctx); err != nil {
			t.Fatalf("fresh Initialize after backfill: %v", err)
		}
		recTG, err := fresh.store.PluginPackage(fresh.ctx, "telegram")
		if err != nil || recTG.Origin != model.PluginOriginInstalled || recTG.Source.Spec != "vibeidle/morning-plugin-telegram" || recTG.Source.Revision != "v0.1.1-silent" || recTG.Enabled {
			t.Fatalf("telegram after backfill+wipe = %+v err=%v", recTG, err)
		}
		recFork, err := fresh.store.PluginPackage(fresh.ctx, "telegram-fork")
		if err != nil || recFork.Origin != model.PluginOriginLocal || len(recFork.ForkedFromJSON.Bytes()) == 0 {
			t.Fatalf("telegram-fork after backfill+wipe = %+v err=%v", recFork, err)
		}
	})
}

func TestDirMetaM1_LegacyForkConvergenceExcludesMetaFromGit(t *testing.T) {
	t.Parallel()
	gitBin, ok := gitExecutable()
	if !ok {
		t.Fatal("git executable is required for legacy fork git exclude regression test")
	}
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		pluginsDir := f.service.directory

		tgBundle := makeSkillBundle("telegram", "0.1.0", "Telegram")
		tgTar := buildTestTarGz(t, "", tgBundle, 0)
		srv := newDirMetaTestGitHubServer(t, tgTar, tgTar, tgTar)
		defer srv.Close()
		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "vibeidle/morning-plugin-telegram"); err != nil {
			t.Fatalf("InstallSource: %v", err)
		}
		if _, err := f.service.ForkPackage(f.ctx, "telegram", "legacy-fork"); err != nil {
			t.Fatalf("ForkPackage: %v", err)
		}

		forkDir := filepath.Join(pluginsDir, "legacy-fork")
		if err := os.Remove(filepath.Join(forkDir, ".morning-meta.json")); err != nil {
			t.Fatalf("remove meta: %v", err)
		}
		excludePath := filepath.Join(forkDir, ".git", "info", "exclude")
		if err := os.WriteFile(excludePath, []byte("# legacy exclude\n*.local-secret\n"), 0o644); err != nil {
			t.Fatalf("rewrite legacy exclude: %v", err)
		}

		for range 2 {
			restarted := setupAtDir(t, handle, pluginsDir)
			if err := restarted.service.Initialize(restarted.ctx); err != nil {
				t.Fatalf("Initialize: %v", err)
			}
		}

		assertMetaMode0600(t, forkDir)
		excludeRaw, err := os.ReadFile(excludePath)
		if err != nil {
			t.Fatalf("read exclude: %v", err)
		}
		excludeText := string(excludeRaw)
		if !strings.Contains(excludeText, "*.local-secret") {
			t.Fatalf("custom exclude entry lost: %q", excludeText)
		}
		if count := strings.Count(excludeText, ".morning-meta.json"); count != 1 {
			t.Fatalf("expected exactly 1 .morning-meta.json exclude line, got %d in %q", count, excludeText)
		}
		statusOut, err := execGitForTest(t.Context(), gitBin, forkDir, "status", "--porcelain")
		if err != nil {
			t.Fatalf("git status: %v", err)
		}
		if strings.TrimSpace(string(statusOut)) != "" {
			t.Fatalf("git status --porcelain not clean after legacy convergence: %q", string(statusOut))
		}
		untrackedOut, err := execGitForTest(t.Context(), gitBin, forkDir, "ls-files", "-o", "--exclude-standard")
		if err != nil {
			t.Fatalf("git ls-files: %v", err)
		}
		if strings.TrimSpace(string(untrackedOut)) != "" {
			t.Fatalf("git ls-files -o --exclude-standard not empty: %q", string(untrackedOut))
		}

		freshHandle := databasetest.Open(t, handle.Backend())
		fresh := setupAtDir(t, freshHandle, pluginsDir)
		if err := fresh.service.Initialize(fresh.ctx); err != nil {
			t.Fatalf("fresh Initialize: %v", err)
		}
		recFork, err := fresh.store.PluginPackage(fresh.ctx, "legacy-fork")
		if err != nil {
			t.Fatalf("recovered legacy-fork: %v", err)
		}
		var ff model.PluginForkedFrom
		if err := json.Unmarshal(recFork.ForkedFromJSON.Bytes(), &ff); err != nil {
			t.Fatalf("decode recovered forkedFrom (%q): %v", string(recFork.ForkedFromJSON.Bytes()), err)
		}
		if ff.Name != "telegram" || ff.SourceSpec != "vibeidle/morning-plugin-telegram" || ff.Revision != "v0.1.0" {
			t.Fatalf("recovered legacy-fork ForkedFrom = %+v", ff)
		}
	})
}

func TestDirMetaM2_LongHTTPSourceForkRecovery(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		pluginsDir := f.service.directory

		b2048 := makeSkillBundle("long-src-2048", "0.1.0", "Long HTTP source 2048")
		b2049 := makeSkillBundle("long-src-2049", "0.1.0", "Long HTTP source 2049")
		tar2048 := buildTestTarGz(t, "", b2048, 0)
		tar2049 := buildTestTarGz(t, "", b2049, 0)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/p2048.tar.gz":
				_, _ = w.Write(tar2048)
			case "/p2049.tar.gz":
				_, _ = w.Write(tar2049)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		makeURLOfLen := func(path string, targetLen int) string {
			prefix := srv.URL + path + "?pad="
			if len(prefix) >= targetLen {
				t.Fatalf("prefix %q already >= %d", prefix, targetLen)
			}
			u := prefix + strings.Repeat("a", targetLen-len(prefix))
			if len(u) != targetLen {
				t.Fatalf("url len = %d, want %d", len(u), targetLen)
			}
			return u
		}

		cases := []struct {
			pkgName  string
			forkName string
			url      string
		}{
			{"long-src-2048", "long-fork-2048", makeURLOfLen("/p2048.tar.gz", 2048)},
			{"long-src-2049", "long-fork-2049", makeURLOfLen("/p2049.tar.gz", 2049)},
		}

		wantRev := map[string]string{}
		for _, tc := range cases {
			if _, err := f.service.InstallSource(f.ctx, tc.url); err != nil {
				t.Fatalf("InstallSource(%s): %v", tc.pkgName, err)
			}
			origRow, err := f.store.PluginPackage(f.ctx, tc.pkgName)
			if err != nil {
				t.Fatal(err)
			}
			wantRev[tc.pkgName] = origRow.Source.Revision
			if _, err := f.service.ForkPackage(f.ctx, tc.pkgName, tc.forkName); err != nil {
				t.Fatalf("ForkPackage(%s): %v", tc.forkName, err)
			}
		}

		freshHandle := databasetest.Open(t, handle.Backend())
		fresh := setupAtDir(t, freshHandle, pluginsDir)
		if err := fresh.service.Initialize(fresh.ctx); err != nil {
			t.Fatalf("fresh Initialize: %v", err)
		}

		for _, tc := range cases {
			recOrig, err := fresh.store.PluginPackage(fresh.ctx, tc.pkgName)
			if err != nil {
				t.Fatalf("recovered %s: %v", tc.pkgName, err)
			}
			if recOrig.Origin != model.PluginOriginInstalled || recOrig.Source.Spec != tc.url {
				t.Fatalf("recovered %s mismatch: origin=%q specLen=%d wantLen=%d", tc.pkgName, recOrig.Origin, len(recOrig.Source.Spec), len(tc.url))
			}

			recFork, err := fresh.store.PluginPackage(fresh.ctx, tc.forkName)
			if err != nil {
				t.Fatalf("recovered %s: %v", tc.forkName, err)
			}
			if recFork.Origin != model.PluginOriginLocal {
				t.Fatalf("recovered %s origin = %q, want local", tc.forkName, recFork.Origin)
			}
			var ff model.PluginForkedFrom
			if err := json.Unmarshal(recFork.ForkedFromJSON.Bytes(), &ff); err != nil {
				t.Fatalf("recovered %s ForkedFromJSON decode (%q): %v", tc.forkName, string(recFork.ForkedFromJSON.Bytes()), err)
			}
			if ff.Name != tc.pkgName || ff.SourceSpec != tc.url || ff.Revision != wantRev[tc.pkgName] {
				t.Fatalf("recovered %s ForkedFrom = %+v, want name=%q specLen=%d rev=%q", tc.forkName, ff, tc.pkgName, len(tc.url), wantRev[tc.pkgName])
			}
		}

		for _, tc := range cases {
			_ = os.Remove(filepath.Join(pluginsDir, tc.forkName, ".morning-meta.json"))
		}
		restarted := setupAtDir(t, handle, pluginsDir)
		if err := restarted.service.Initialize(restarted.ctx); err != nil {
			t.Fatalf("restarted Initialize for long-url fork backfill: %v", err)
		}
		for _, tc := range cases {
			assertMetaMode0600(t, filepath.Join(pluginsDir, tc.forkName))
		}
		freshHandle2 := databasetest.Open(t, handle.Backend())
		fresh2 := setupAtDir(t, freshHandle2, pluginsDir)
		if err := fresh2.service.Initialize(fresh2.ctx); err != nil {
			t.Fatalf("fresh2 Initialize after long-url backfill: %v", err)
		}
		for _, tc := range cases {
			recFork2, err := fresh2.store.PluginPackage(fresh2.ctx, tc.forkName)
			if err != nil {
				t.Fatalf("recovered2 %s: %v", tc.forkName, err)
			}
			var ff2 model.PluginForkedFrom
			if err := json.Unmarshal(recFork2.ForkedFromJSON.Bytes(), &ff2); err != nil {
				t.Fatalf("recovered2 %s ForkedFromJSON decode (%q): %v", tc.forkName, string(recFork2.ForkedFromJSON.Bytes()), err)
			}
			if ff2.Name != tc.pkgName || ff2.SourceSpec != tc.url || ff2.Revision != wantRev[tc.pkgName] {
				t.Fatalf("recovered2 %s ForkedFrom = %+v", tc.forkName, ff2)
			}
		}
	})
}

func TestDirMetaM2_RevisionLengthBoundary(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		pluginsDir := f.service.directory

		ver2048 := "1.2.3+" + strings.Repeat("x", 2042)
		ver2049 := "1.2.3+" + strings.Repeat("x", 2043)
		if len(ver2048) != 2048 || len(ver2049) != 2049 {
			t.Fatalf("unexpected test version lengths: %d %d", len(ver2048), len(ver2049))
		}

		b2048 := makeSkillBundle("rev-2048", ver2048, "Revision 2048")
		b2049 := makeSkillBundle("rev-2049", ver2049, "Revision 2049")
		tar2048 := buildTestTarGz(t, "", b2048, 0)
		tar2049 := buildTestTarGz(t, "", b2049, 0)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/r2048.tar.gz":
				_, _ = w.Write(tar2048)
			case "/r2049.tar.gz":
				_, _ = w.Write(tar2049)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: srv.URL, githubArchive: srv.URL, githubWeb: srv.URL, transport: tr}

		url2048 := srv.URL + "/r2048.tar.gz"
		url2049 := srv.URL + "/r2049.tar.gz"
		if _, err := f.service.InstallSource(f.ctx, url2048); err != nil {
			t.Fatalf("InstallSource(rev-2048): %v", err)
		}
		if _, err := f.service.InstallSource(f.ctx, url2049); err != nil {
			t.Fatalf("InstallSource(rev-2049): %v", err)
		}

		verifyRecovery := func(phase string) {
			t.Helper()
			freshHandle := databasetest.Open(t, handle.Backend())
			fresh := setupAtDir(t, freshHandle, pluginsDir)
			var logBuf bytes.Buffer
			logCtx := zerolog.New(&logBuf).WithContext(fresh.ctx)
			if err := fresh.service.Initialize(logCtx); err != nil {
				t.Fatalf("%s fresh Initialize: %v", phase, err)
			}

			rec2048, err := fresh.store.PluginPackage(fresh.ctx, "rev-2048")
			if err != nil {
				t.Fatalf("%s rev-2048 lookup: %v", phase, err)
			}
			if rec2048.Origin != model.PluginOriginInstalled || rec2048.Enabled || rec2048.Source.Spec != url2048 || rec2048.Source.Revision != ver2048 {
				t.Fatalf("%s rev-2048 mismatch: origin=%q enabled=%v spec=%q revLen=%d", phase, rec2048.Origin, rec2048.Enabled, rec2048.Source.Spec, len(rec2048.Source.Revision))
			}

			rec2049, err := fresh.store.PluginPackage(fresh.ctx, "rev-2049")
			if err != nil {
				t.Fatalf("%s rev-2049 lookup: %v", phase, err)
			}
			if rec2049.Origin != model.PluginOriginLocal || rec2049.Enabled || rec2049.Source.Spec != "" || rec2049.Source.Revision != "" {
				t.Fatalf("%s rev-2049 must degrade to disabled local with empty source, got origin=%q enabled=%v source=%+v", phase, rec2049.Origin, rec2049.Enabled, rec2049.Source)
			}
			logs := logBuf.String()
			if !strings.Contains(logs, `"plugin":"rev-2049"`) || !strings.Contains(logs, `"reason":"invalid_source"`) {
				t.Fatalf("%s rev-2049 expected invalid_source warn log, got:\n%s", phase, logs)
			}
		}

		verifyRecovery("initial-publish")

		for _, name := range []string{"rev-2048", "rev-2049"} {
			if err := os.Remove(filepath.Join(pluginsDir, name, ".morning-meta.json")); err != nil {
				t.Fatalf("remove meta %s: %v", name, err)
			}
		}
		restarted := setupAtDir(t, handle, pluginsDir)
		if err := restarted.service.Initialize(restarted.ctx); err != nil {
			t.Fatalf("restarted Initialize backfill: %v", err)
		}
		assertMetaMode0600(t, filepath.Join(pluginsDir, "rev-2048"))
		assertMetaMode0600(t, filepath.Join(pluginsDir, "rev-2049"))

		verifyRecovery("startup-convergence")
	})
}
