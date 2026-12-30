package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	api "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestPluginSourceGrammar(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	long := strings.Repeat("x", 2050)
	for _, test := range []struct {
		raw                     string
		kind, name, subdir, ref string
		pinned                  bool
	}{
		{"github:acme/tools/plugins/sample#main", "github", "acme/tools", "plugins/sample", "main", false},
		{"github:acme/tools#feature/plugins", "github", "acme/tools", "", "feature/plugins", false},
		{"https://github.com/acme/tools/tree/feature%2Fplugins/plugins/sample", "github", "acme/tools", "plugins/sample", "feature/plugins", false},
		{"https://github.com/acme/tools", "github", "acme/tools", "", "", false},
		{"github:acme/tools#" + commit, "github", "acme/tools", "", commit, true},
		{"npm:@acme/sample", "npm", "@acme/sample", "", "latest", false},
		{"npm:@acme/sample@next", "npm", "@acme/sample", "", "next", false},
		{"npm:sample@1.2.3-beta.0+build", "npm", "sample", "", "1.2.3-beta.0+build", true},
		{"~/my package", "local", "~/my package", "", "", false},
		{"/" + long, "local", "/" + long, "", "", false},
		{"npm:sample@" + long, "npm", "sample", "", long, false},
		{"github:acme/tools#" + long, "github", "acme/tools", "", long, false},
		{"https://other.example/plugin", "http", "https://other.example/plugin", "", "latest", false},
		{"https://github.com/acme/tools/releases/download/v1.0.0/pkg.tar.gz", "http", "https://github.com/acme/tools/releases/download/v1.0.0/pkg.tar.gz", "", "latest", false},
		{"https://example.com/manifest.json#beta", "http", "https://example.com/manifest.json", "", "beta", false},
		{"https://example.com/manifest.json#1.2.3", "http", "https://example.com/manifest.json", "", "1.2.3", true},
	} {
		spec, err := parseSource(test.raw)
		want := sourceSpec{kind: test.kind, name: test.name, subdir: test.subdir, ref: test.ref, pinned: test.pinned}
		if test.subdir != "" && strings.HasPrefix(test.raw, "https://github.com/") {
			_, want.tree, _ = strings.Cut(test.raw, "/tree/")
		}
		if test.kind == "http" && strings.Contains(test.raw, "#") {
			want.explicitRef = true
		}
		if err != nil || spec != want {
			t.Errorf("%q: %+v %v; want %+v", test.raw, spec, err, want)
		}
	}
	for _, raw := range []string{"npm:sample@^1.2.3", "npm:sample@1.2", "npm:sample@1.x", "npm:sample@1.2.3 - 2.0.0", "npm:sample@*"} {
		if _, err := parseSource(raw); err == nil || !strings.Contains(err.Error(), "semver ranges") {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for _, raw := range []string{"./relative", "ftp://other.example/plugin", "https://user:pass@other.example/plugin", "https://example.com/manifest.json#", "https://example.com/manifest.json#bad space", "github:acme/tools/../escape#main", "https://github.com/acme/tools/tree/main/%2e%2e", "https://github.com/acme/tools/tree/main/" + long} {
		if _, err := parseSource(raw); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("accepted %q: %v", raw, err)
		}
	}
}

func TestGitHubTreeURLSlashRef(t *testing.T) {
	t.Parallel()
	longRef := "release/" + strings.Repeat("a", 120) + "/v2"
	firstDir := strings.Repeat("b", 80)
	longDir := firstDir + "/" + strings.Repeat("c", 80)
	wideSegment := strings.Repeat("d", 90)
	overlongDir := strings.Join([]string{wideSegment, wideSegment, wideSegment}, "/")
	for _, test := range []struct {
		name, path, root, ref string
		queries               []string
	}{
		{"root", "/tree/release/v2", "tools-sha", "release/v2", []string{"release/v2"}},
		{"subdirectory", "/tree/release/v2/plugins/sample", "tools-sha/plugins/sample", "release/v2", []string{"release/v2/plugins/sample", "release/v2/plugins", "release/v2"}},
		{"long-ref-and-subdirectory", "/tree/" + longRef + "/" + longDir, "tools-sha/" + longDir, longRef, []string{longRef + "/" + longDir, longRef + "/" + firstDir, longRef}},
		{"deep-subdirectory", "/tree/release/v2/" + overlongDir, "tools-sha/" + overlongDir, "release/v2", []string{"release/v2/" + overlongDir, "release/v2/" + wideSegment + "/" + wideSegment, "release/v2/" + wideSegment, "release/v2"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			const commits = "/repos/acme/tools/commits/"
			sha := strings.Repeat("a", 40)
			bundle := sourceFixtureBundle("local-sample", "tree")
			archive := sourceFixtureArchive(t, test.root, bundle, nil)
			requests := make(chan string, 10)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request := r.URL.EscapedPath()
				select {
				case requests <- request:
				default:
					t.Error("too many ref requests")
				}
				switch request {
				case commits + strings.ReplaceAll(test.ref, "/", "%2F"):
					fmt.Fprintf(w, `{"sha":%q}`, sha)
				case "/acme/tools/tar.gz/" + sha:
					_, _ = w.Write(archive)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			resolver := sourceResolver{githubAPI: server.URL, githubArchive: server.URL, githubWeb: server.URL}
			installed, source, err := resolver.resolve(t.Context(), "https://github.com/acme/tools"+test.path)
			var got []string
			for len(requests) > 0 {
				got = append(got, <-requests)
			}
			if err != nil || installed.Manifest.Name != bundle.Manifest.Name || source.Revision != sha {
				t.Fatalf("resolve %s: name=%q revision=%q requests=%v err=%v", test.path, installed.Manifest.Name, source.Revision, got, err)
			}
			var want []string
			for _, ref := range test.queries {
				want = append(want, commits+strings.ReplaceAll(ref, "/", "%2F"))
			}
			want = append(want, "/acme/tools/tar.gz/"+sha)
			if !slices.Equal(got, want) {
				t.Fatalf("requests = %v; want %v", got, want)
			}
		})
	}
}

func sourceFixtureBundle(name, version string, permissions ...string) model.PluginBundle {
	bundle := viewBundle()
	bundle.Manifest.Name = name
	bundle.Manifest.Description += strings.Join(permissions, " ")
	bundle.Files["add.js"] = fmt.Appendf(nil, `export default () => ({text:%q})`, version)
	bundle.Files["view.js"] = fmt.Appendf(nil, `document.body.append(%q)`, version)
	return bundle
}

func sourceFixtureArchive(t *testing.T, root string, bundle model.PluginBundle, extra *tar.Header) []byte {
	t.Helper()
	var contents bytes.Buffer
	zip := gzip.NewWriter(&contents)
	archive := tar.NewWriter(zip)
	write := func(name string, body []byte) {
		t.Helper()
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	write(root+"/plugin.json", raw(t, bundle.Manifest))
	for name, body := range bundle.Files {
		write(root+"/"+name, body)
	}
	if extra != nil {
		if err := archive.WriteHeader(extra); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(archive.Close(), zip.Close()); err != nil {
		t.Fatal(err)
	}
	return contents.Bytes()
}

func sourceFixtureDirectory(t *testing.T, directory string, bundle model.PluginBundle) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, "plugin.json"), raw(t, bundle.Manifest), 0600); err != nil {
		t.Fatal(err)
	}
	for name, data := range bundle.Files {
		if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPluginCatalogSourcesAndUpdates(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		oldSHA, newSHA := strings.Repeat("a", 40), strings.Repeat("b", 40)
		deepRoot := strings.TrimSuffix(strings.Repeat(strings.Repeat("d", 90)+"/", 3), "/")
		longRef := strings.Repeat("ref", 700)
		oldBundle := sourceFixtureBundle("local-sample", "git-one", "table.read")
		newBundle := sourceFixtureBundle("local-sample", "git-two", "table.upsert")
		archives := map[string][]byte{
			"/acme/tools/tar.gz/" + oldSHA:  sourceFixtureArchive(t, "tools-sha/plugins/sample", oldBundle, &tar.Header{Name: "tools-sha/other/link", Typeflag: tar.TypeSymlink, Linkname: "fixture"}),
			"/acme/tools/tar.gz/" + newSHA:  sourceFixtureArchive(t, "tools-sha/plugins/sample", newBundle, nil),
			"/acme/pinned/tar.gz/" + oldSHA: sourceFixtureArchive(t, "pinned-sha/"+deepRoot, sourceFixtureBundle("local-pinned", "pinned"), nil),
		}
		for _, bad := range []tar.Header{
			{Name: "tools-sha/../escape"},
			{Name: "/absolute"},
			{Name: "tools-sha/plugins/sample/escape", Typeflag: tar.TypeSymlink, Linkname: "/absolute"},
			{Name: "tools-sha/plugins/sample/escape", Typeflag: tar.TypeLink, Linkname: "../other"},
		} {
			archives[fmt.Sprintf("/acme/bad%d/tar.gz/%s", len(archives), oldSHA)] = sourceFixtureArchive(t, "tools-sha/plugins/sample", oldBundle, &bad)
		}
		var revision atomic.Int32
		var pinnedFetches atomic.Int32
		var wrongManifest atomic.Bool
		var changedContent atomic.Bool
		mismatch := sourceFixtureArchive(t, "tools-sha/plugins/sample", sourceFixtureBundle("local-other", "wrong"), nil)
		changedBundle := sourceFixtureBundle("local-sample", "git-altered", "table.upsert")
		altered := sourceFixtureArchive(t, "tools-sha/plugins/sample", changedBundle, nil)
		github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/acme/tools/commits/main" || r.URL.Path == "/repos/acme/tools/commits/"+longRef {
				sha := oldSHA
				if revision.Load() > 0 {
					sha = newSHA
				}
				fmt.Fprintf(w, `{"sha":%q}`, sha)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/acme/pinned/") {
				pinnedFetches.Add(1)
			}
			archive, ok := archives[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if r.URL.Path == "/acme/tools/tar.gz/"+newSHA {
				switch {
				case wrongManifest.Load():
					archive = mismatch
				case changedContent.Load():
					archive = altered
				}
			}
			_, _ = w.Write(archive)
		}))
		defer github.Close()
		npmOld := sourceFixtureArchive(t, "package", sourceFixtureBundle("local-sample", "npm-one"), nil)
		npmNew := sourceFixtureArchive(t, "package", sourceFixtureBundle("local-sample", "npm-two", "other.permission"), nil)
		npmPinned := sourceFixtureArchive(t, "package", sourceFixtureBundle("local-pinnednpm", "npm-pinned"), nil)
		integrity := func(data []byte) string {
			sum := sha512.Sum512(data)
			return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
		}
		var registryReads atomic.Int32
		npm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/@acme%2Fsample", "/exact", "/bad":
				registryReads.Add(1)
				base := "http://" + r.Host
				first := base + "/old.tgz"
				firstIntegrity := integrity(npmOld)
				if r.URL.Path == "/bad" {
					first = base + "/new.tgz"
				}
				if r.URL.Path == "/exact" {
					first, firstIntegrity = base+"/pinned.tgz", integrity(npmPinned)
				}
				latest := "1.0.0"
				if revision.Load() > 0 {
					latest = "2.0.0"
				}
				fmt.Fprintf(w, `{"dist-tags":{"latest":%q},"versions":{"1.0.0":{"dist":{"tarball":%q,"integrity":%q}},"2.0.0":{"dist":{"tarball":%q,"integrity":%q}}}}`, latest, first, firstIntegrity, base+"/new.tgz", integrity(npmNew))
			case "/old.tgz":
				_, _ = w.Write(npmOld)
			case "/new.tgz":
				_, _ = w.Write(npmNew)
			case "/pinned.tgz":
				_, _ = w.Write(npmPinned)
			default:
				t.Errorf("unexpected npm request: %s", r.URL.EscapedPath())
				http.NotFound(w, r)
			}
		}))
		defer npm.Close()
		f.service.sources = sourceResolver{githubAPI: github.URL, githubArchive: github.URL, githubWeb: github.URL, npmRegistry: npm.URL}
		call := func(name string, args any) string {
			t.Helper()
			out, err := f.catalog.Call(f.ctx, name, "", raw(t, args))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return out
		}
		installSource := func(spec string) {
			t.Helper()
			call("plugin.install", map[string]string{"op": "install", "source": spec})
		}
		check := func() map[string]model.PluginUpdate {
			t.Helper()
			var updates map[string]model.PluginUpdate
			if err := json.Unmarshal([]byte(call("plugin.list", map[string]string{"kind": "updates"})), &updates); err != nil {
				t.Fatal(err)
			}
			return updates
		}
		assertCall := func(name, value string) {
			t.Helper()
			if out := call(name+".add", map[string]string{"text": "input", "requestID": "fixture"}); out != fmt.Sprintf(`{"text":%q}`, value) {
				t.Fatalf("%s ran %s, expected %s", name, out, value)
			}
		}
		find := func(name string) model.PluginSummary {
			t.Helper()
			list, err := f.service.ManagementList(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range list {
				if value.Name == name {
					return value
				}
			}
			t.Fatalf("package %s missing from management list", name)
			return model.PluginSummary{}
		}
		const gitSpec = "github:acme/tools/plugins/sample#main"
		const npmSpec = "npm:@acme/sample"
		longSpec := "github:acme/tools/plugins/sample#" + longRef
		handler := pluginHTTPHandler(t, f, auth.Verifiers{})
		postSource := func(spec string, status int) {
			t.Helper()
			req := httptest.NewRequestWithContext(auth.LocalContext(t.Context()), http.MethodPost, "/api/v1/plugins/install", bytes.NewReader(raw(t, api.PluginInstallSourceReq{Source: spec})))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != status {
				t.Fatalf("dedicated install: want HTTP %d, got %d %s", status, response.Code, response.Body)
			}
		}
		postSource(longSpec, http.StatusOK)
		assertCall("local-sample", "git-one")
		postSource("https://github.com/acme/tools/tree/"+longRef+"/plugins/sample", http.StatusBadRequest)
		installSource(longSpec)
		assertCall("local-sample", "git-one")
		local := t.TempDir()
		sourceFixtureDirectory(t, local, sourceFixtureBundle("local-sample", "local-one"))
		for i, test := range []struct{ spec, wantSpec, resolved, output string }{
			{gitSpec, "acme/tools/plugins/sample#main", oldSHA, "git-one"},
			{npmSpec, npmSpec, "1.0.0", "npm-one"},
			{local, local, "", "local-one"},
		} {
			var validated struct {
				Valid bool   `json:"valid"`
				Name  string `json:"name"`
			}
			out := call("plugin.install", map[string]string{"op": "validate", "source": test.spec})
			if err := json.Unmarshal([]byte(out), &validated); err != nil || !validated.Valid || validated.Name != "local-sample" {
				t.Fatalf("unexpected validate output: %s (%v)", out, err)
			}
			if i > 0 {
				if _, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, map[string]string{"op": "install", "source": test.spec})); !errors.Is(err, errCrossSourceConflict) || errors.Describe(err).Code != "plugin.source_conflict" {
					t.Fatalf("cross-source overwrite %s must fail with 409 plugin.source_conflict, got: %v", test.spec, err)
				}
				call("plugin.control", map[string]string{"op": "uninstall", "name": "local-sample"})
			}
			installSource(test.spec)
			assertCall("local-sample", test.output)
			info := find("local-sample")
			if info.Source == nil || info.Source.Spec != test.wantSpec || info.Source.InstalledAt.IsZero() || info.Source.Revision == "" || test.resolved != "" && info.Source.Revision != test.resolved || test.spec == npmSpec && info.Source.Integrity != integrity(npmOld) {
				t.Fatalf("incorrect source record: %+v", info.Source)
			}
		}
		for _, spec := range []string{"npm:bad", "github:acme/missing#" + oldSHA, "github:acme/bad3/plugins/sample#" + oldSHA, "github:acme/bad4/plugins/sample#" + oldSHA, "github:acme/bad5/plugins/sample#" + oldSHA, "github:acme/bad6/plugins/sample#" + oldSHA} {
			if _, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, map[string]string{"op": "install", "source": spec})); err == nil {
				t.Errorf("unsafe source installed: %s", spec)
			}
			assertCall("local-sample", "local-one")
		}
		if entries, err := os.ReadDir(filepath.Join(f.service.directory, ".tmp")); err != nil || len(entries) != 0 {
			t.Fatalf("failed install left staging files: %v %v", entries, err)
		}
		installSource("npm:exact@1.0.0")
		installSource("github:acme/pinned/" + deepRoot + "#" + oldSHA)
		assertCall("local-pinned", "pinned")
		other := t.TempDir()
		sourceFixtureDirectory(t, other, sourceFixtureBundle("local-tracked", "local-one"))
		installSource(other)
		bundle := sourceFixtureBundle("local-bundle", "bundle")
		call("plugin.install", map[string]any{"op": "install", "bundle": bundle})
		dev := t.TempDir()
		sourceFixtureDirectory(t, dev, sourceFixtureBundle("local-dev", "dev"))
		call("plugin.install", map[string]string{"op": "dev", "directory": dev})
		if find("local-bundle").Source != nil || find("local-dev").Source != nil {
			t.Fatal("bundle or dev mount gained a source")
		}
		npmBefore := registryReads.Load()
		updates := check()
		if len(updates) != 4 || updates["local-pinnednpm"].State != "pinned" || updates["local-pinned"].State != "pinned" || registryReads.Load() != npmBefore || pinnedFetches.Load() != 1 {
			t.Fatalf("pinned or source-less packages were fetched: %+v", updates)
		}
		call("plugin.control", map[string]string{"op": "uninstall", "name": "local-sample"})
		installSource(gitSpec)
		oldDigest := find("local-sample").UI.Digest
		if _, err := f.service.ViewDocument(f.ctx, "local-sample", "main", oldDigest, ""); err != nil {
			t.Fatalf("installed view digest does not open: %q %v", oldDigest, err)
		}
		before := find("local-sample").Source
		watchCtx, stop := context.WithCancel(t.Context())
		ticks, done := make(chan time.Time), make(chan struct{})
		go func() { defer close(done); f.service.watchUpdates(watchCtx, ticks) }()
		defer func() { stop(); <-done }()
		revision.Store(1)
		for range 2 {
			select {
			case ticks <- time.Now():
			case <-time.After(3 * time.Second):
				t.Fatal("periodic checker did not finish")
			}
		}
		stop()
		<-done
		assertCall("local-sample", "git-one")
		if _, err := f.service.ViewDocument(f.ctx, "local-sample", "main", oldDigest, ""); err != nil {
			t.Fatalf("check changed the installed view: %v", err)
		}
		if row := find("local-sample"); row.Source.Revision != oldSHA || row.Update.Revision != newSHA || row.Update.State != "available" || !row.Source.InstalledAt.Equal(before.InstalledAt) {
			t.Fatalf("periodic check must only report new code: %+v %+v", row.Source, row.Update)
		}
		updates = check()
		if updates["local-pinnednpm"].State != "pinned" || updates["local-pinned"].State != "pinned" || registryReads.Load() != npmBefore || pinnedFetches.Load() != 1 {
			t.Fatalf("advanced registry and branch affected pinned installs: %+v", updates)
		}
		if offer := updates["local-sample"]; offer.State != "available" || offer.Revision != newSHA {
			t.Fatalf("offer: %+v", offer)
		}
		apply := func(names ...string) error {
			_, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, map[string]any{"op": "update", "names": names}))
			return err
		}
		for _, name := range []string{"local-bundle", "local-pinned", "local-dev"} {
			if err := apply(name); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("update of untracked or pinned %s: %v", name, err)
			}
		}
		assertUpdateRequestRejected(t, f)
		wrongManifest.Store(true)
		if err := apply("local-sample"); !errors.Is(err, errSourceChanged) || errors.Describe(err).Kind != errors.Conflict {
			t.Fatalf("different manifest did not reject update: %v", err)
		}
		assertCall("local-sample", "git-one")
		wrongManifest.Store(false)
		if err := apply("local-sample"); err != nil {
			t.Fatal(err)
		}
		assertCall("local-sample", "git-two")
		if _, err := f.service.ViewDocument(f.ctx, "local-sample", "main", oldDigest, ""); !errors.Is(err, errViewChanged) {
			t.Fatalf("update left the old view digest servable: %v", err)
		}
		if newDigest := find("local-sample").UI.Digest; newDigest == oldDigest {
			t.Fatal("updated view kept its digest")
		} else if _, err := f.service.ViewDocument(f.ctx, "local-sample", "main", newDigest, ""); err != nil {
			t.Fatal(err)
		}
		if row := find("local-sample"); row.Source.Revision != newSHA || !row.Source.InstalledAt.After(before.InstalledAt) {
			t.Fatalf("source metadata not updated: %+v", row.Source)
		}
		revision.Store(0)
		call("plugin.control", map[string]string{"op": "uninstall", "name": "local-sample"})
		installSource(npmSpec + "@latest")
		revision.Store(1)
		sourceFixtureDirectory(t, other, sourceFixtureBundle("local-tracked", "local-two"))
		updates = check()
		if updates["local-sample"].Revision != "2.0.0" || updates["local-tracked"].State != "available" || updates["local-pinned"].State != "pinned" {
			t.Fatalf("batch offers: %+v", updates)
		}
		if err := apply("local-sample", "local-tracked"); err != nil {
			t.Fatal(err)
		}
		assertCall("local-sample", "npm-two")
		assertCall("local-tracked", "local-two")
		if _, err := f.catalog.Call(f.ctx, "plugin.install", "", raw(t, map[string]any{"op": "install", "bundle": sourceFixtureBundle("local-sample", "bundle")})); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("overwriting installed package with inline bundle must fail with ErrConflict, got %v", err)
		}
		if current := find("local-sample"); current.Source == nil || current.Source.Spec != npmSpec+"@latest" {
			t.Fatalf("rejected bundle overwrite altered source tracking: %+v", current)
		}
	})
}

// assertUpdateRequestRejected checks the HTTP shape: package names only; untracked packages and retired tokens fail.
func assertUpdateRequestRejected(t *testing.T, f fixture) {
	t.Helper()
	handler := pluginHTTPHandler(t, f, auth.Verifiers{})
	for _, body := range []string{`{"names":["local-bundle"]}`, `{"names":[]}`, `{"updates":[{"name":"local-sample","confirm":"` + strings.Repeat("a", 64) + `"}]}`} {
		req := httptest.NewRequestWithContext(auth.LocalContext(t.Context()), http.MethodPost, "/api/v1/plugins/update", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s: got HTTP %d: %s; want 400", body, response.Code, response.Body)
		}
	}
}

func pluginHTTPHandler(t *testing.T, f fixture, verifiers auth.Verifiers) http.Handler {
	t.Helper()
	const timeout = time.Second
	channels, err := channel.New(4, channel.ToolConfig{Timeout: timeout, TimeoutMax: 3 * time.Second}, f.store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := channels.Close(); err != nil {
			t.Error(err)
		}
	})
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "source-fixture"}, "", verifiers)
	if err != nil {
		t.Fatal(err)
	}
	cfg := baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 5, WriteTimeoutSeconds: 10, IdleTimeoutSeconds: 5, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1 << 20}
	server, err := api.New(api.Deps{Config: cfg, Logs: logs, Auth: authentication, Channels: channels, CallTimeout: timeout, Catalog: f.catalog, Plugins: f.service})
	if err != nil {
		t.Fatal(err)
	}
	return server.Handler()
}

func TestDevMountAndPreviewOverHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		handler := pluginHTTPHandler(t, f, auth.Verifiers{Bearer: func(ctx context.Context, token string) (*auth.Principal, error) {
			if token != "fixture-admin-key" && token != "fixture-reader-key" {
				return nil, errors.ErrUnauthenticated
			}
			return f.accounts.Get(ctx, token)
		}})
		directory := t.TempDir()
		sourceFixtureDirectory(t, directory, sourceFixtureBundle("local-dev", "initial"))
		call := func(key, name string, args any, status int, contains string) {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/call", bytes.NewReader(raw(t, api.CallFunctionReq{Name: name, Args: raw(t, args)})))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != status || !strings.Contains(response.Body.String(), contains) {
				t.Fatalf("%s: %d %s", name, response.Code, response.Body)
			}
		}
		dev := map[string]string{"op": "dev", "directory": directory}
		call("fixture-reader-key", "plugin.install", dev, 403, "")
		call("fixture-admin-key", "plugin.install", dev, 200, "local-dev")
		sourceFixtureDirectory(t, directory, sourceFixtureBundle("local-dev", "changed"))
		call("fixture-admin-key", "local-dev.add", map[string]string{"text": "fixture", "requestID": "test"}, 200, "changed")
	})
}

func TestBareGitHubCanonicalSourceSpecAndStrictRejection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw       string
		kind      string
		name      string
		subdir    string
		ref       string
		pinned    bool
		pinnedTag bool
	}{
		{"vibeidle/morning-plugin-telegram", "github", "vibeidle/morning-plugin-telegram", "", "", false, false},
		{"vibeidle/morning-plugins/plugins/weather", "github", "vibeidle/morning-plugins", "plugins/weather", "", false, false},
		{"vibeidle/morning-plugin-telegram#v0.0.1", "github", "vibeidle/morning-plugin-telegram", "", "v0.0.1", true, true},
		{"vibeidle/morning-plugin-telegram#main", "github", "vibeidle/morning-plugin-telegram", "", "main", false, false},
		{"vibeidle/morning-plugins/plugins/p001#feature/one", "github", "vibeidle/morning-plugins", "plugins/p001", "feature/one", false, false},
		{"github:vibeidle/morning-plugin-telegram#v0.0.1", "github", "vibeidle/morning-plugin-telegram", "", "v0.0.1", true, true},
		{"https://github.com/vibeidle/morning-plugin-telegram", "github", "vibeidle/morning-plugin-telegram", "", "", false, false},
		{"npm:demo", "npm", "demo", "", "latest", false, false},
		{"npm:@scope/demo@1.2.3", "npm", "@scope/demo", "", "1.2.3", true, false},
	} {
		spec, err := parseSource(tc.raw)
		if err != nil {
			t.Errorf("parseSource(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if spec.kind != tc.kind || spec.name != tc.name || spec.subdir != tc.subdir || spec.ref != tc.ref || spec.pinned != tc.pinned || spec.pinnedTag != tc.pinnedTag {
			t.Errorf("parseSource(%q) = %+v, want kind=%q name=%q subdir=%q ref=%q pinned=%v pinnedTag=%v", tc.raw, spec, tc.kind, tc.name, tc.subdir, tc.ref, tc.pinned, tc.pinnedTag)
		}
	}

	for _, bad := range []string{
		"npm://foo",
		"npm://@scope/foo",
		"@scope/pkg",
		"@scope/pkg@1.0.0",
		"pkg",
		"./rel",
		"../rel",
		"owner/repo/",
		"owner/repo#",
		"owner/.",
		"owner/..",
		"owner/repo/../escape",
		"owner/repo with space",
		"owner//repo",
		"ftp:owner/repo",
	} {
		if spec, err := parseSource(bad); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("parseSource(%q) = %+v, %v; want ErrInvalidArgument", bad, spec, err)
		}
	}

	if !sameCanonicalSource("vibeidle/morning-plugin-telegram", "github:VibeIdle/morning-plugin-telegram.git#v0.1.0") {
		t.Fatal("bare owner/repo and github: prefixed spec must share canonical source")
	}
	if !sameCanonicalSource("vibeidle/morning-plugin-telegram/plugins/a", "https://github.com/vibeidle/morning-plugin-telegram/tree/main/plugins/b") {
		t.Fatal("bare owner/repo and https://github.com URL must share canonical source")
	}

	for _, tc := range []struct {
		raw  string
		want string
		ok   bool
	}{
		{"vibeidle/morning-plugin-telegram", "vibeidle/morning-plugin-telegram", true},
		{"github:vibeidle/morning-plugin-telegram", "vibeidle/morning-plugin-telegram", true},
		{"github:vibeidle/morning-plugins/plugins/weather#v1.0.0", "vibeidle/morning-plugins/plugins/weather#v1.0.0", true},
		{"https://github.com/vibeidle/morning-plugin-telegram", "vibeidle/morning-plugin-telegram", true},
		{"https://cdn.example.com/plugins/demo/manifest.json", "https://cdn.example.com/plugins/demo/manifest.json", true},
		{"npm:@scope/demo@1.0.0", "npm:@scope/demo@1.0.0", true},
		{"npm://foo", "", false},
		{"npm://@scope/foo", "", false},
		{"@scope/pkg", "", false},
		{"pkg", "", false},
		{"./rel", "", false},
		{"../rel", "", false},
	} {
		got, ok := normalizeCatalogSpec(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("normalizeCatalogSpec(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}

	if got := buildCollectionItemSpec("org/suite", "plugins/weather", ""); got != "org/suite/plugins/weather" {
		t.Fatalf("buildCollectionItemSpec bare = %q, want org/suite/plugins/weather", got)
	}
	if got := buildCollectionItemSpec("org/suite", "plugins/weather", "v1.2.0"); got != "org/suite/plugins/weather#v1.2.0" {
		t.Fatalf("buildCollectionItemSpec ref = %q, want org/suite/plugins/weather#v1.2.0", got)
	}

	baseGH := sourceSpec{kind: "github", name: "acme/ver"}
	if got, err := buildSwitchTargetSpec(baseGH, "v0.1.0"); err != nil || got != "acme/ver#v0.1.0" {
		t.Fatalf("buildSwitchTargetSpec pin = (%q, %v), want acme/ver#v0.1.0", got, err)
	}
	if got, err := buildSwitchTargetSpec(baseGH, "develop"); err != nil || got != "acme/ver#develop" {
		t.Fatalf("buildSwitchTargetSpec branch = (%q, %v), want acme/ver#develop", got, err)
	}
	if got, err := buildSwitchTargetSpec(baseGH, "latest"); err != nil || got != "acme/ver" {
		t.Fatalf("buildSwitchTargetSpec latest = (%q, %v), want acme/ver", got, err)
	}
}

func TestGitHubSubdirSpacesAndResolvedTreeCanonicalRoundTrip(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		f.service.SetAutoApprove(true)

		sha := strings.Repeat("a", 40)
		spaceBundle := makeSkillBundle("space-demo", "1.0.0", "Spaced subdir plugin")
		spaceArchive := sourceFixtureArchive(t, "repo/plugins/My Plugin", spaceBundle, nil)
		hashBundle := makeSkillBundle("hash-sub-demo", "1.0.0", "Hash subdir plugin")
		hashArchive := sourceFixtureArchive(t, "repo/plugins/C# Tools", hashBundle, nil)
		subBundle := makeSkillBundle("tree-sub-demo", "1.0.0", "Tree subdir plugin")
		subArchive := sourceFixtureArchive(t, "repo/plugins/sub", subBundle, nil)
		var demoArchive atomic.Pointer[[]byte]
		demoArchive.Store(&spaceArchive)

		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/repos/acme/demo/commits/main", "/repos/acme/demo/commits/release%2Fv2":
				_, _ = fmt.Fprintf(w, `{"sha":%q}`, sha)
			case "/repos/acme/demo/releases":
				_, _ = w.Write([]byte(`[{"tag_name":"v1.0.0","published_at":"2026-12-24T00:00:00Z","body":"v1.0.0","draft":false}]`))
			case "/acme/demo/releases/latest":
				w.Header().Set("Location", "/acme/demo/releases/tag/v1.0.0")
				w.WriteHeader(http.StatusFound)
			case "/acme/demo/releases.atom":
				w.WriteHeader(http.StatusNotFound)
			case "/acme/demo/tar.gz/" + sha:
				if r.Header.Get("X-Which") == "sub" {
					_, _ = w.Write(subArchive)
					return
				}
				_, _ = w.Write(*demoArchive.Load())
			case "/acme/demo/tar.gz/refs/tags/v1.0.0":
				_, _ = w.Write(*demoArchive.Load())
			case "/acme/subdemo/releases/latest", "/acme/subdemo/releases.atom":
				w.WriteHeader(http.StatusNotFound)
			case "/repos/acme/subdemo/releases":
				_, _ = w.Write([]byte(`[]`))
			case "/repos/acme/subdemo/commits/main", "/repos/acme/subdemo/commits/release%2Fv2":
				_, _ = fmt.Fprintf(w, `{"sha":%q}`, sha)
			case "/acme/subdemo/tar.gz/" + sha:
				_, _ = w.Write(subArchive)
			default:
				http.NotFound(w, r)
			}
		}))
		defer gh.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: gh.URL, githubArchive: gh.URL, githubWeb: gh.URL, transport: tr}

		prefixedSpace := "github:acme/demo/plugins/My Plugin#" + sha
		if _, err := f.service.InstallSource(f.ctx, prefixedSpace); err != nil {
			t.Fatalf("InstallSource legacy github: with space subdir failed: %v", err)
		}
		rowPrefixed, err := f.store.PluginPackage(f.ctx, "space-demo")
		if err != nil || rowPrefixed.Source.Spec != prefixedSpace {
			t.Fatalf("persisted space subdir spec = %q (err=%v), want %q", rowPrefixed.Source.Spec, err, prefixedSpace)
		}
		versPrefixed, err := f.service.ListPluginVersions(f.ctx, "space-demo")
		if err != nil || !versPrefixed.Pinned || versPrefixed.SourceSpec != prefixedSpace {
			t.Fatalf("ListPluginVersions for space subdir failed: %+v err=%v", versPrefixed, err)
		}
		swSpace, err := f.service.SwitchPluginVersion(f.ctx, "space-demo", model.PluginSwitchVersionOptions{Target: "v1.0.0", DryRun: true})
		if err != nil || swSpace.SourceSpec != "github:acme/demo/plugins/My Plugin#v1.0.0" {
			t.Fatalf("SwitchPluginVersion dryRun for space subdir = %+v err=%v", swSpace, err)
		}
		if _, err := parseSource(swSpace.SourceSpec); err != nil {
			t.Fatalf("SwitchPluginVersion emitted unparseable spec %q: %v", swSpace.SourceSpec, err)
		}
		if err := f.service.Uninstall(f.ctx, "space-demo"); err != nil {
			t.Fatal(err)
		}

		encodedSpaceURL := "https://github.com/acme/demo/tree/" + sha + "/plugins/My%20Plugin"
		if _, err := f.service.InstallSource(f.ctx, encodedSpaceURL); err != nil {
			t.Fatalf("InstallSource percent-encoded space URL failed: %v", err)
		}
		rowEncoded, err := f.store.PluginPackage(f.ctx, "space-demo")
		if err != nil || rowEncoded.Source.Spec != prefixedSpace {
			t.Fatalf("persisted encoded space URL spec = %q (err=%v), want %q", rowEncoded.Source.Spec, err, prefixedSpace)
		}
		if _, err := f.service.ListPluginVersions(f.ctx, "space-demo"); err != nil {
			t.Fatalf("ListPluginVersions after percent-encoded space URL install failed: %v", err)
		}
		catEncoded, ok := normalizeCatalogSpec(encodedSpaceURL)
		if !ok || catEncoded != encodedSpaceURL {
			t.Fatalf("normalizeCatalogSpec(%q) = (%q, %v), want preserved encoded URL", encodedSpaceURL, catEncoded, ok)
		}
		if _, err := parseSource(catEncoded); err != nil {
			t.Fatalf("normalizeCatalogSpec emitted unparseable spec %q: %v", catEncoded, err)
		}
		unresolvedTree := "https://github.com/acme/subdemo/tree/release/v2/plugins/sub"
		catTree, ok := normalizeCatalogSpec(unresolvedTree)
		if !ok || catTree != unresolvedTree {
			t.Fatalf("normalizeCatalogSpec must preserve unresolved tree URL: got (%q, %v)", catTree, ok)
		}

		if _, err := f.service.InstallSource(f.ctx, "https://github.com/acme/subdemo/tree/main/plugins/sub"); err != nil {
			t.Fatalf("InstallSource tree/main/plugins/sub failed: %v", err)
		}
		rowMain, err := f.store.PluginPackage(f.ctx, "tree-sub-demo")
		if err != nil || rowMain.Source.Spec != "acme/subdemo/plugins/sub#main" {
			t.Fatalf("tree/main/plugins/sub persisted spec = %q (err=%v), want acme/subdemo/plugins/sub#main", rowMain.Source.Spec, err)
		}
		versMain, err := f.service.ListPluginVersions(f.ctx, "tree-sub-demo")
		if err != nil || versMain.Tracking != "main" || versMain.Pinned {
			t.Fatalf("ListPluginVersions after tree/main/plugins/sub = %+v err=%v", versMain, err)
		}
		if err := f.service.Uninstall(f.ctx, "tree-sub-demo"); err != nil {
			t.Fatal(err)
		}

		if _, err := f.service.InstallSource(f.ctx, "https://github.com/acme/subdemo/tree/release/v2/plugins/sub"); err != nil {
			t.Fatalf("InstallSource tree/release/v2/plugins/sub failed: %v", err)
		}
		rowSlash, err := f.store.PluginPackage(f.ctx, "tree-sub-demo")
		if err != nil || rowSlash.Source.Spec != "acme/subdemo/plugins/sub#release/v2" {
			t.Fatalf("tree/release/v2/plugins/sub persisted spec = %q (err=%v), want acme/subdemo/plugins/sub#release/v2", rowSlash.Source.Spec, err)
		}
		versSlash, err := f.service.ListPluginVersions(f.ctx, "tree-sub-demo")
		if err != nil || versSlash.Tracking != "release/v2" || versSlash.Pinned {
			t.Fatalf("ListPluginVersions after tree/release/v2/plugins/sub = %+v err=%v", versSlash, err)
		}

		demoArchive.Store(&hashArchive)
		hashTreeURL := "https://github.com/acme/demo/tree/main/plugins/C%23%20Tools"
		if _, err := f.service.InstallSource(f.ctx, hashTreeURL); err != nil {
			t.Fatalf("InstallSource hash subdir tree URL failed: %v", err)
		}
		rowHash, err := f.store.PluginPackage(f.ctx, "hash-sub-demo")
		if err != nil || rowHash.Source.Spec != hashTreeURL {
			t.Fatalf("hash subdir tree URL persisted spec = %q (err=%v), want %q", rowHash.Source.Spec, err, hashTreeURL)
		}
		parsedHash, err := parseSource(rowHash.Source.Spec)
		if err != nil || parsedHash.name != "acme/demo" || parsedHash.subdir != "plugins/C# Tools" || parsedHash.ref != "main" {
			t.Fatalf("stored hash subdir spec did not round-trip: %+v err=%v", parsedHash, err)
		}
		versHash, err := f.service.ListPluginVersions(f.ctx, "hash-sub-demo")
		if err != nil || versHash.Tracking != "main" || versHash.Pinned {
			t.Fatalf("ListPluginVersions after hash subdir tree URL = %+v err=%v", versHash, err)
		}
		swHash, err := f.service.SwitchPluginVersion(f.ctx, "hash-sub-demo", model.PluginSwitchVersionOptions{Target: "v1.0.0", DryRun: true})
		if err != nil || swHash.SourceSpec != "https://github.com/acme/demo/tree/v1.0.0/plugins/C%23%20Tools" {
			t.Fatalf("SwitchPluginVersion dryRun for hash subdir = %+v err=%v", swHash, err)
		}
		parsedSwHash, err := parseSource(swHash.SourceSpec)
		if err != nil || parsedSwHash.name != "acme/demo" || parsedSwHash.subdir != "plugins/C# Tools" || parsedSwHash.ref != "v1.0.0" {
			t.Fatalf("SwitchPluginVersion hash subdir spec did not round-trip: %+v err=%v", parsedSwHash, err)
		}
	})
}
