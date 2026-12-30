package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func buildTestTarGz(t *testing.T, prefix string, bundle model.PluginBundle, extraFiles int) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	writeFile := func(name string, data []byte) {
		t.Helper()
		full := name
		if prefix != "" {
			full = prefix + "/" + name
		}
		if err := tw.WriteHeader(&tar.Header{Name: full, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("plugin.json", raw(t, bundle.Manifest))
	for k, v := range bundle.Files {
		writeFile(k, v)
	}
	for i := range extraFiles {
		writeFile(fmt.Sprintf("extra/f%04d.txt", i), []byte("x"))
	}
	if err := errors.Join(tw.Close(), gzw.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildTestZip(t *testing.T, prefix string, bundle model.PluginBundle) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeFile := func(name string, data []byte) {
		t.Helper()
		full := name
		if prefix != "" {
			full = prefix + "/" + name
		}
		w, err := zw.Create(full)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("plugin.json", raw(t, bundle.Manifest))
	for k, v := range bundle.Files {
		writeFile(k, v)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWaveB2ReleaseManifestValidationAndArchiveLimits(t *testing.T) {
	t.Parallel()
	validSRI := ComputeSRI256([]byte("archive-bytes"))

	okJSON := fmt.Sprintf(`{
		"schemaVersion": 1,
		"name": "demo-dist",
		"extraTopField": true,
		"channels": { "latest": "1.0.0", "beta": "2.0.0-beta.1" },
		"versions": [
			{ "version": "2.0.0-beta.1", "extra": 123, "archive": { "url": "https://cdn.example/demo-2.0.0-beta.1.tar.gz", "integrity": %q } },
			{ "version": "1.0.0", "archive": { "url": "./demo-1.0.0.zip", "integrity": %q } }
		]
	}`, validSRI, validSRI)
	m, err := ParseReleaseManifestV1([]byte(okJSON), "https://cdn.example/plugins/manifest.json")
	if err != nil {
		t.Fatalf("ParseReleaseManifestV1 valid failed: %v", err)
	}
	if m.Versions[1].Archive.URL != "https://cdn.example/plugins/demo-1.0.0.zip" {
		t.Fatalf("relative archive url not resolved: %q", m.Versions[1].Archive.URL)
	}

	badChan := fmt.Sprintf(`{"schemaVersion":1,"name":"demo-dist","channels":{"1.0.0":"1.0.0"},"versions":[{"version":"1.0.0","archive":{"url":"https://cdn.example/a.tgz","integrity":%q}}]}`, validSRI)
	if _, err := ParseReleaseManifestV1([]byte(badChan), "https://cdn.example/m.json"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("semver channel name should fail, got %v", err)
	}

	badSRI := `{"schemaVersion":1,"name":"demo-dist","versions":[{"version":"1.0.0","archive":{"url":"https://cdn.example/a.tgz","integrity":"md5-abc"}}]}`
	if _, err := ParseReleaseManifestV1([]byte(badSRI), "https://cdn.example/m.json"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("non-SRI integrity should fail, got %v", err)
	}

	var manyVersions []ReleaseManifestVersion
	for i := range 101 {
		manyVersions = append(manyVersions, ReleaseManifestVersion{
			Version: fmt.Sprintf("1.0.%d", i),
			Archive: ReleaseManifestArchive{URL: "https://cdn.example/a.tgz", Integrity: validSRI},
		})
	}
	manyJSON, _ := json.Marshal(ReleaseManifestV1{SchemaVersion: 1, Name: "demo-dist", Versions: manyVersions})
	if _, err := ParseReleaseManifestV1(manyJSON, "https://cdn.example/m.json"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf(">100 versions should fail, got %v", err)
	}

	b := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "demo-dist",
			Version:     "1.0.0",
			Description: "Demo dist",
			Tools:       map[string]model.PluginTool{"ping": {Description: "Ping", Script: "ping.js", InputSchema: jsontext.Value(`{"type":"object"}`)}},
		},
		Files: map[string][]byte{"ping.js": []byte(`export default () => ({ ok: true })`)},
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"flat-targz", buildTestTarGz(t, "", b, 0)},
		{"nested-targz", buildTestTarGz(t, "demo-dist-1.0.0", b, 0)},
		{"flat-zip", buildTestZip(t, "", b)},
		{"nested-zip", buildTestZip(t, "demo-dist-1.0.0", b)},
	} {
		unpacked, _, err := unpackUniversalArchive(t.Context(), tc.data)
		if err != nil || unpacked.Manifest.Name != "demo-dist" || unpacked.Manifest.Version != "1.0.0" {
			t.Fatalf("unpack %s failed: manifest=%+v err=%v", tc.name, unpacked.Manifest, err)
		}
	}

	tooMany := buildTestTarGz(t, "", b, 2047)
	if _, _, err := unpackUniversalArchive(t.Context(), tooMany); !errors.Is(err, errors.ErrResourceExhausted) {
		t.Fatalf("2049-file archive err = %v, want ErrResourceExhausted", err)
	}
}

func TestWaveB2Probe6HTTPSManifestETag304VersionsSwitchAndSafeAutoUpdate(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(false)

		v1Bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "dist-app",
				Version:     "1.0.0",
				Description: "Dist app v1",
				Permissions: []string{model.PluginPermEventsRead},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"keepKey": { "type": "string" }
					}
				}`),
				Tools: map[string]model.PluginTool{
					"ver": {Description: "Version", Script: "ver.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"ver.js": []byte(`export default () => ({ v: "1.0.0" })`)},
		}
		v2Bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "dist-app",
				Version:     "2.0.0",
				Description: "Dist app v2",
				Permissions: []string{model.PluginPermEventsRead},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"keepKey": { "type": "string" },
						"v2OnlyKey": { "type": "string" }
					}
				}`),
				Tools: map[string]model.PluginTool{
					"ver": {Description: "Version", Script: "ver.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
				},
				Automation: &model.PluginAutomationBundle{
					Bots: []model.PluginBot{{Key: "helper", Name: "Helper Bot", Soul: "bots/helper.md"}},
					Rules: []model.PluginAutomationRule{{
						Key:     "nightly",
						Name:    "Nightly",
						Trigger: "manual",
						Action:  model.PluginAutomationAction{Kind: "tool", Tool: "ver"},
					}},
				},
			},
			Files: map[string][]byte{
				"ver.js":         []byte(`export default () => ({ v: "2.0.0" })`),
				"bots/helper.md": []byte("# Helper Bot\n"),
			},
		}
		betaBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "dist-app",
				Version:     "2.1.0-beta.1",
				Description: "Dist app beta",
				Permissions: []string{model.PluginPermEventsRead, model.PluginPermNet},
				Tools: map[string]model.PluginTool{
					"ver": {Description: "Version", Script: "ver.js", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{"ver.js": []byte(`export default () => ({ v: "2.1.0-beta.1" })`)},
		}

		v1Tar := buildTestTarGz(t, "", v1Bundle, 0)
		v2Zip := buildTestZip(t, "dist-app-2.0.0", v2Bundle)
		betaTar := buildTestTarGz(t, "dist-app-beta", betaBundle, 0)

		var (
			mu            sync.Mutex
			latestVersion = "1.0.0"
			manifestETag  = `"m-etag-1"`
			archiveHits   atomic.Int32
			notModHits    atomic.Int32
		)

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				mu.Lock()
				curLatest := latestVersion
				curETag := manifestETag
				mu.Unlock()
				if r.Header.Get("If-None-Match") == curETag {
					notModHits.Add(1)
					w.Header().Set("ETag", curETag)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", curETag)
				w.Header().Set("Content-Type", "application/json")
				doc := ReleaseManifestV1{
					SchemaVersion: 1,
					Name:          "dist-app",
					Channels: map[string]string{
						"latest": curLatest,
						"beta":   "2.1.0-beta.1",
					},
					Versions: []ReleaseManifestVersion{
						{Version: "2.1.0-beta.1", Changelog: "Beta net", Archive: ReleaseManifestArchive{URL: srv.URL + "/beta.tar.gz", Integrity: ComputeSRI256(betaTar)}},
						{Version: "2.0.0", Changelog: "V2 with bot+rule", Archive: ReleaseManifestArchive{URL: srv.URL + "/v2.zip", Integrity: ComputeSRI256(v2Zip)}},
						{Version: "1.0.0", Changelog: "Initial", Archive: ReleaseManifestArchive{URL: srv.URL + "/v1.tar.gz", Integrity: ComputeSRI256(v1Tar)}},
					},
				}
				encoded, _ := json.Marshal(doc)
				_, _ = w.Write(encoded)
			case "/v1.tar.gz":
				archiveHits.Add(1)
				_, _ = w.Write(v1Tar)
			case "/v2.zip":
				archiveHits.Add(1)
				_, _ = w.Write(v2Zip)
			case "/beta.tar.gz":
				archiveHits.Add(1)
				_, _ = w.Write(betaTar)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources.transport = tr

		manifestURL := srv.URL + "/manifest.json"
		preview, err := f.service.PreviewSource(f.ctx, manifestURL)
		if err != nil {
			t.Fatalf("PreviewSource: %v", err)
		}
		if _, err := f.service.InstallSourceWithOptions(f.ctx, manifestURL, model.PluginInstallSourceOptions{ApprovedDigest: preview.Digest}); err != nil {
			t.Fatalf("InstallSource(latest=1.0.0): %v", err)
		}

		hitsBefore := archiveHits.Load()
		u1, err := f.service.CheckUpdates(f.ctx)
		if err != nil || u1["dist-app"].State != "current" {
			t.Fatalf("check 1 = %+v err=%v", u1, err)
		}
		if archiveHits.Load() != hitsBefore {
			t.Fatalf("current check downloaded archive unnecessarily")
		}
		u2, err := f.service.CheckUpdates(f.ctx)
		if err != nil || u2["dist-app"].State != "current" || notModHits.Load() < 1 {
			t.Fatalf("304 check = %+v notMod=%d err=%v", u2, notModHits.Load(), err)
		}

		mu.Lock()
		latestVersion = "2.0.0"
		manifestETag = `"m-etag-2"`
		mu.Unlock()
		u3, err := f.service.CheckUpdates(f.ctx)
		if err != nil || u3["dist-app"].State != "available" || u3["dist-app"].Revision != "2.0.0" {
			t.Fatalf("available check = %+v err=%v", u3, err)
		}
		hitsAfterAvail := archiveHits.Load()
		notModBefore := notModHits.Load()
		u4, err := f.service.CheckUpdates(f.ctx)
		if err != nil || u4["dist-app"].State != "available" || u4["dist-app"].Revision != "2.0.0" || notModHits.Load() <= notModBefore || archiveHits.Load() != hitsAfterAvail {
			t.Fatalf("304 after available must reuse conclusion without archive fetch: %+v notMod=%d hits=%d", u4, notModHits.Load(), archiveHits.Load())
		}

		vers, err := f.service.ListPluginVersions(f.ctx, "dist-app")
		if err != nil {
			t.Fatalf("ListPluginVersions: %v", err)
		}
		if vers.SourceKind != "http" || vers.Pinned || len(vers.Versions) != 3 || vers.Channels["latest"] != "2.0.0" || vers.Channels["beta"] != "2.1.0-beta.1" {
			t.Fatalf("unexpected ListPluginVersions: %+v", vers)
		}

		sw2Preview, err := f.service.SwitchPluginVersion(f.ctx, "dist-app", model.PluginSwitchVersionOptions{Target: "2.0.0", DryRun: true})
		if err != nil || !sw2Preview.DryRun || sw2Preview.Switched || !sw2Preview.ApprovalRequired || sw2Preview.ToVersion != "2.0.0" {
			t.Fatalf("dryRun switch to 2.0.0: %+v err=%v", sw2Preview, err)
		}
		sw2, err := f.service.SwitchPluginVersion(f.ctx, "dist-app", model.PluginSwitchVersionOptions{Target: "2.0.0", ApprovedDigest: sw2Preview.Digest})
		if err != nil || !sw2.Switched || sw2.SourceSpec != manifestURL+"#2.0.0" {
			t.Fatalf("switch to 2.0.0: %+v err=%v", sw2, err)
		}
		if _, err := f.service.SetConfig(f.ctx, "dist-app", jsontext.Value(`{"keepKey":"a","v2OnlyKey":"b"}`), false); err != nil {
			t.Fatalf("SetConfig v2: %v", err)
		}
		rbDry, err := f.service.SwitchPluginVersion(f.ctx, "dist-app", model.PluginSwitchVersionOptions{Target: "1.0.0", DryRun: true})
		if err != nil {
			t.Fatalf("dryRun rollback to 1.0.0: %v", err)
		}
		if !slices.Contains(rbDry.RemovedAutomations, "nightly") || !slices.Contains(rbDry.RemovedBots, "helper") || !slices.Contains(rbDry.UnknownConfigKeys, "v2OnlyKey") {
			t.Fatalf("expected removedAutomations/removedBots/unknownConfigKeys in dryRun rollback, got %+v", rbDry)
		}

		betaDry, err := f.service.SwitchPluginVersion(f.ctx, "dist-app", model.PluginSwitchVersionOptions{Target: "beta", DryRun: true})
		if err != nil || !slices.Contains(betaDry.AddedPermissions, model.PluginPermNet) || !betaDry.ApprovalRequired || betaDry.SourceSpec != manifestURL+"#beta" {
			t.Fatalf("dryRun switch to beta: %+v err=%v", betaDry, err)
		}

		f.service.SetAutoApprove(true)
		mu.Lock()
		latestVersion = "1.0.0"
		manifestETag = `"m-etag-3"`
		mu.Unlock()
		if _, err := f.service.SwitchPluginVersion(f.ctx, "dist-app", model.PluginSwitchVersionOptions{Target: "latest"}); err != nil {
			t.Fatalf("switch to latest(1.0.0): %v", err)
		}
		autoPolicy := "auto"
		if _, err := f.service.UpdatePluginPreferences(f.ctx, "dist-app", model.PluginPreferencesInput{AutoUpdatePolicy: &autoPolicy}); err != nil {
			t.Fatalf("UpdatePluginPreferences(auto): %v", err)
		}
		mu.Lock()
		latestVersion = "2.0.0"
		manifestETag = `"m-etag-4"`
		mu.Unlock()

		admitted, err := f.service.admitCall(f.ctx, "dist-app", false)
		if err != nil {
			t.Fatalf("admitCall: %v", err)
		}
		if err := f.service.runBackgroundUpdateTick(t.Context()); err != nil {
			admitted.release()
			t.Fatalf("runBackgroundUpdateTick while active: %v", err)
		}
		rowWhileActive, _ := f.store.PluginPackage(f.ctx, "dist-app")
		if rowWhileActive.Source.Revision != "1.0.0" {
			admitted.release()
			t.Fatalf("auto-update must defer while active call exists, got rev=%q", rowWhileActive.Source.Revision)
		}
		admitted.release()

		if err := f.service.runBackgroundUpdateTick(t.Context()); err != nil {
			t.Fatalf("runBackgroundUpdateTick when idle: %v", err)
		}
		rowAfterIdle, _ := f.store.PluginPackage(f.ctx, "dist-app")
		if rowAfterIdle.Source.Revision != "2.0.0" {
			t.Fatalf("expected auto-update to 2.0.0 once idle, got rev=%q", rowAfterIdle.Source.Revision)
		}

		expRes, err := f.service.ExportPackage(f.ctx, "dist-app", "tar.gz")
		if err != nil || expRes.Format != "tar.gz" || !strings.HasSuffix(expRes.Filename, ".tar.gz") || expRes.ArchiveBase64 == "" {
			t.Fatalf("ExportPackage(tar.gz): %+v err=%v", expRes, err)
		}
		rawTgz, err := base64.StdEncoding.DecodeString(expRes.ArchiveBase64)
		if err != nil {
			t.Fatalf("decode ArchiveBase64: %v", err)
		}
		unpackedExp, _, err := unpackUniversalArchive(f.ctx, rawTgz)
		if err != nil || unpackedExp.Manifest.Name != "dist-app" || unpackedExp.Manifest.Version != "2.0.0" {
			t.Fatalf("round-trip exported tar.gz failed: %+v err=%v", unpackedExp.Manifest, err)
		}
	})
}

func TestWaveB2GitHubSubdirSameDigestSilentRefresh(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		sha1 := strings.Repeat("1", 40)
		sha2 := strings.Repeat("2", 40)
		bundle := sourceFixtureBundle("sub-pkg", "v1")
		archive1 := sourceFixtureArchive(t, "repo-1/plugins/sub", bundle, nil)
		archive2 := sourceFixtureArchive(t, "repo-2/plugins/sub", bundle, nil)

		var curSHA atomic.Value
		curSHA.Store(sha1)
		var subdirQueryHits atomic.Int32

		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sha := curSHA.Load().(string)
			switch r.URL.Path {
			case "/repos/acme/mono/commits":
				if r.URL.Query().Get("path") == "plugins/sub" && r.URL.Query().Get("per_page") == "1" {
					subdirQueryHits.Add(1)
					fmt.Fprintf(w, `[{"sha":%q}]`, sha)
					return
				}
				http.NotFound(w, r)
			case "/repos/acme/mono/commits/main":
				fmt.Fprintf(w, `{"sha":%q}`, sha)
			case "/acme/mono/tar.gz/" + sha1:
				_, _ = w.Write(archive1)
			case "/acme/mono/tar.gz/" + sha2:
				_, _ = w.Write(archive2)
			default:
				http.NotFound(w, r)
			}
		}))
		defer gh.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: gh.URL, githubArchive: gh.URL, githubWeb: gh.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "github:acme/mono/plugins/sub#main"); err != nil {
			t.Fatalf("InstallSource github subdir: %v", err)
		}
		curSHA.Store(sha2)
		updates, err := f.service.CheckUpdates(f.ctx)
		if err != nil {
			t.Fatalf("CheckUpdates github subdir: %v", err)
		}
		if subdirQueryHits.Load() < 1 {
			t.Fatal("expected /commits?per_page=1&sha=main&path=plugins/sub query")
		}
		if updates["sub-pkg"].State != "current" || updates["sub-pkg"].Current != sha2 {
			t.Fatalf("same-digest subdir update must silently refresh revision and return current, got %+v", updates["sub-pkg"])
		}
		row, err := f.store.PluginPackage(f.ctx, "sub-pkg")
		if err != nil || row.Source.Revision != sha2 {
			t.Fatalf("DB source_revision not silently refreshed to sha2: %+v err=%v", row.Source, err)
		}
	})
}

// TestWaveB2AutoUpdateDefersCallStartedDuringDownload verifies that automatic updates
// never cancel a plugin call that starts while the candidate archive is being downloaded,
// while manual ApplyUpdates retains its cancellation semantics.
func TestWaveB2AutoUpdateDefersCallStartedDuringDownload(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		v1Bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "auto-race",
				Version:     "1.0.0",
				Description: "Auto update concurrency plugin v1",
				Permissions: []string{model.PluginPermNet},
				Tools: map[string]model.PluginTool{
					"wait": {Description: "Fetch barrier", Script: "wait.js", InputSchema: jsontext.Value(`{"type":"object"}`)},
				},
			},
			Files: map[string][]byte{
				"wait.js": []byte(`export default input => morning.http.fetch(input.url)`),
			},
		}
		v2Bundle := v1Bundle
		v2Bundle.Manifest.Version = "2.0.0"
		v1Tar := buildTestTarGz(t, "", v1Bundle, 0)
		v2Tar := buildTestTarGz(t, "", v2Bundle, 0)

		var (
			mu          sync.Mutex
			latestVer   = "1.0.0"
			v2Fetches   atomic.Int32
			dlPaused    = make(chan struct{})
			dlRelease   = make(chan struct{})
			toolArrived = make(chan struct{})
			toolRelease = make(chan struct{})
			toolOnce    sync.Once
		)

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				mu.Lock()
				cur := latestVer
				mu.Unlock()
				doc := ReleaseManifestV1{
					SchemaVersion: 1,
					Name:          "auto-race",
					Channels:      map[string]string{"latest": cur},
					Versions: []ReleaseManifestVersion{
						{Version: "2.0.0", Archive: ReleaseManifestArchive{URL: srv.URL + "/v2.tar.gz", Integrity: ComputeSRI256(v2Tar)}},
						{Version: "1.0.0", Archive: ReleaseManifestArchive{URL: srv.URL + "/v1.tar.gz", Integrity: ComputeSRI256(v1Tar)}},
					},
				}
				enc, _ := json.Marshal(doc)
				_, _ = w.Write(enc)
			case "/v1.tar.gz":
				_, _ = w.Write(v1Tar)
			case "/v2.tar.gz":
				if v2Fetches.Add(1) == 2 {
					close(dlPaused)
					<-dlRelease
				}
				_, _ = w.Write(v2Tar)
			case "/tool-barrier":
				toolOnce.Do(func() { close(toolArrived) })
				select {
				case <-toolRelease:
					_, _ = w.Write([]byte("tool-done"))
				case <-r.Context().Done():
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources.transport = tr
		f.service.httpFetchTransport = tr

		if _, err := f.service.InstallSource(f.ctx, srv.URL+"/manifest.json"); err != nil {
			t.Fatalf("install v1: %v", err)
		}
		autoPolicy := "auto"
		if _, err := f.service.UpdatePluginPreferences(f.ctx, "auto-race", model.PluginPreferencesInput{AutoUpdatePolicy: &autoPolicy}); err != nil {
			t.Fatalf("set auto policy: %v", err)
		}
		mu.Lock()
		latestVer = "2.0.0"
		mu.Unlock()

		tickDone := make(chan error, 1)
		go func() {
			tickDone <- f.service.runBackgroundUpdateTick(t.Context())
		}()

		<-dlPaused

		toolDone := make(chan error, 1)
		go func() {
			snap, err := f.service.Accept(f.ctx, "auto-race.wait", raw(t, map[string]any{"url": srv.URL + "/tool-barrier"}))
			if err != nil {
				toolDone <- err
				return
			}
			_, err = f.service.Run(f.ctx, snap, nil)
			toolDone <- err
		}()

		<-toolArrived
		close(dlRelease)

		if err := <-tickDone; err != nil {
			t.Fatalf("runBackgroundUpdateTick err: %v", err)
		}
		rowDeferred, err := f.store.PluginPackage(f.ctx, "auto-race")
		if err != nil || rowDeferred.Source.Revision != "1.0.0" {
			t.Fatalf("auto-update must defer and keep 1.0.0 while in-flight call runs, got rev=%q err=%v", rowDeferred.Source.Revision, err)
		}

		close(toolRelease)
		if err := <-toolDone; err != nil {
			t.Fatalf("in-flight tool must complete without being canceled by auto-update, got err=%v", err)
		}

		if err := f.service.runBackgroundUpdateTick(t.Context()); err != nil {
			t.Fatalf("second idle runBackgroundUpdateTick err: %v", err)
		}
		rowUpdated, err := f.store.PluginPackage(f.ctx, "auto-race")
		if err != nil || rowUpdated.Source.Revision != "2.0.0" {
			t.Fatalf("idle auto-update should apply 2.0.0, got rev=%q err=%v", rowUpdated.Source.Revision, err)
		}
	})
}

// TestWaveB2GitHubSlashBranchAndReleasePinning verifies slash branch + subdir and standard tree URLs
// as well as GitHub Releases dryRun & switch pinning to 40-char SHAs while explicit branch tracking remains unpinned.
func TestWaveB2GitHubSlashBranchAndReleasePinning(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		sha1 := strings.Repeat("a", 40)
		sha2 := strings.Repeat("b", 40)
		shaMain := strings.Repeat("c", 40)

		b1 := sourceFixtureBundle("tree-pkg", "v1")
		b1.Manifest.Version = "1.0.0"
		b2 := sourceFixtureBundle("tree-pkg", "v2")
		b2.Manifest.Version = "2.0.0"
		bMain := sourceFixtureBundle("tree-pkg", "v3")
		bMain.Manifest.Version = "3.0.0"

		arch1 := sourceFixtureArchive(t, "repo-1/plugins/sub", b1, nil)
		arch2 := sourceFixtureArchive(t, "repo-2/plugins/sub", b2, nil)
		archMain := sourceFixtureArchive(t, "repo-3/plugins/sub", bMain, nil)

		var (
			releaseHead     atomic.Value
			pathHits        atomic.Int32
			failNextRelease atomic.Bool
		)
		releaseHead.Store(sha1)

		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			head := releaseHead.Load().(string)
			switch r.URL.Path {
			case "/repos/acme/tree/commits":
				if r.URL.Query().Get("path") == "plugins/sub" && r.URL.Query().Get("per_page") == "1" {
					pathHits.Add(1)
					switch r.URL.Query().Get("sha") {
					case "release/v2":
						fmt.Fprintf(w, `[{"sha":%q}]`, head)
						return
					case "main":
						fmt.Fprintf(w, `[{"sha":%q}]`, shaMain)
						return
					}
				}
				http.NotFound(w, r)
			case "/repos/acme/tree/commits/release/v2":
				fmt.Fprintf(w, `{"sha":%q}`, head)
			case "/repos/acme/tree/commits/2.0.0":
				fmt.Fprintf(w, `{"sha":%q}`, sha2)
			case "/repos/acme/tree/commits/main":
				fmt.Fprintf(w, `{"sha":%q}`, shaMain)
			case "/repos/acme/tree/releases":
				if failNextRelease.Swap(false) {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`[{"tag_name":"2.0.0","published_at":"2026-12-24T00:00:00Z","body":"Release 2.0.0","draft":false}]`))
			case "/acme/tree/tar.gz/refs/tags/2.0.0":
				if failNextRelease.Swap(false) {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write(arch2)
			case "/acme/tree/tar.gz/" + sha1:
				_, _ = w.Write(arch1)
			case "/acme/tree/tar.gz/" + sha2:
				_, _ = w.Write(arch2)
			case "/acme/tree/tar.gz/" + shaMain:
				_, _ = w.Write(archMain)
			default:
				http.NotFound(w, r)
			}
		}))
		defer gh.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources = sourceResolver{githubAPI: gh.URL, githubArchive: gh.URL, githubWeb: gh.URL, transport: tr}

		if _, err := f.service.InstallSource(f.ctx, "https://github.com/acme/tree/tree/release/v2/plugins/sub"); err != nil {
			t.Fatalf("install slash-branch tree URL: %v", err)
		}
		rowFirstInstall, err := f.store.PluginPackage(f.ctx, "tree-pkg")
		if err != nil || rowFirstInstall.Source.Spec != "acme/tree/plugins/sub#release/v2" {
			t.Fatalf("first install of slash-branch tree URL must persist canonical spec: got %q err=%v", rowFirstInstall.Source.Spec, err)
		}
		releaseHead.Store(sha2)
		uSlash, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uSlash["tree-pkg"].State != "available" || uSlash["tree-pkg"].Revision != sha2 || pathHits.Load() < 1 {
			t.Fatalf("slash-branch tree CheckUpdates failed: %+v pathHits=%d err=%v", uSlash["tree-pkg"], pathHits.Load(), err)
		}

		versBefore, err := f.service.ListPluginVersions(f.ctx, "tree-pkg")
		if err != nil || len(versBefore.Versions) != 1 || versBefore.Versions[0].Version != "2.0.0" || versBefore.Pinned || versBefore.Tracking != "release/v2" {
			t.Fatalf("ListPluginVersions before switch: %+v err=%v", versBefore, err)
		}
		wantPinnedSpec := "acme/tree/plugins/sub#2.0.0"
		dryRes, err := f.service.SwitchPluginVersion(f.ctx, "tree-pkg", model.PluginSwitchVersionOptions{Target: "2.0.0", DryRun: true})
		if err != nil || dryRes.SourceSpec != wantPinnedSpec || dryRes.Revision != "2.0.0" {
			t.Fatalf("dryRun GitHub Release switch must preview readable tag pin: got %+v want spec %q err=%v", dryRes, wantPinnedSpec, err)
		}
		failNextRelease.Store(true)
		if _, err := f.service.SwitchPluginVersion(f.ctx, "tree-pkg", model.PluginSwitchVersionOptions{Target: "2.0.0", ApprovedDigest: dryRes.Digest}); err == nil {
			t.Fatal("expected SwitchPluginVersion to fail when release archive returns transient 503")
		}
		if pkgAfterFail, err := f.store.PluginPackage(f.ctx, "tree-pkg"); err != nil || pkgAfterFail.Source.Revision != sha1 {
			t.Fatalf("transient 503 must preserve existing installation: got %+v err=%v", pkgAfterFail.Source, err)
		}
		swRes, err := f.service.SwitchPluginVersion(f.ctx, "tree-pkg", model.PluginSwitchVersionOptions{Target: "2.0.0", ApprovedDigest: dryRes.Digest})
		if err != nil || !swRes.Switched || swRes.SourceSpec != wantPinnedSpec || swRes.Revision != "2.0.0" {
			t.Fatalf("GitHub Release switch must persist readable tag pin: got %+v want spec %q err=%v", swRes, wantPinnedSpec, err)
		}
		versPinned, err := f.service.ListPluginVersions(f.ctx, "tree-pkg")
		if err != nil || !versPinned.Pinned || versPinned.SourceSpec != wantPinnedSpec {
			t.Fatalf("ListPluginVersions after release switch must report pinned=true: %+v err=%v", versPinned, err)
		}

		swBranch, err := f.service.SwitchPluginVersion(f.ctx, "tree-pkg", model.PluginSwitchVersionOptions{Target: "main"})
		if err != nil || !swBranch.Switched || swBranch.SourceSpec != "acme/tree/plugins/sub#main" {
			t.Fatalf("explicit branch switch failed: %+v err=%v", swBranch, err)
		}
		versTracked, err := f.service.ListPluginVersions(f.ctx, "tree-pkg")
		if err != nil || versTracked.Pinned {
			t.Fatalf("ListPluginVersions after branch switch must report pinned=false: %+v err=%v", versTracked, err)
		}

		if err := f.service.Uninstall(f.ctx, "tree-pkg"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.InstallSource(f.ctx, "https://github.com/acme/tree/tree/main/plugins/sub"); err != nil {
			t.Fatalf("install standard non-slash tree URL: %v", err)
		}
		hitsBefore := pathHits.Load()
		uStd, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uStd["tree-pkg"].State != "current" || pathHits.Load() <= hitsBefore {
			t.Fatalf("standard non-slash tree URL CheckUpdates must query path commits: %+v hits=%d->%d err=%v", uStd["tree-pkg"], hitsBefore, pathHits.Load(), err)
		}
	})
}

// TestWaveB2Archive503RetryAndFiveRedirects verifies that failed archive downloads do not poison
// the ETag cache with 304 error reuse and that source & catalog HTTP clients allow 5 redirects and reject 6.
func TestWaveB2Archive503RetryAndFiveRedirects(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		v1 := sourceFixtureBundle("retry-pkg", "v1")
		v1.Manifest.Version = "1.0.0"
		v2 := sourceFixtureBundle("retry-pkg", "v2")
		v2.Manifest.Version = "2.0.0"
		v1Tar := buildTestTarGz(t, "", v1, 0)
		v2Tar := buildTestTarGz(t, "", v2, 0)

		var (
			mu            sync.Mutex
			latestVersion = "1.0.0"
			etag          = `"et-1"`
			v2Calls       atomic.Int32
			notModHits    atomic.Int32
		)

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				mu.Lock()
				cur := latestVersion
				curETag := etag
				mu.Unlock()
				if r.Header.Get("If-None-Match") == curETag {
					notModHits.Add(1)
					w.Header().Set("ETag", curETag)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", curETag)
				doc := ReleaseManifestV1{
					SchemaVersion: 1,
					Name:          "retry-pkg",
					Channels:      map[string]string{"latest": cur},
					Versions: []ReleaseManifestVersion{
						{Version: "2.0.0", Archive: ReleaseManifestArchive{URL: srv.URL + "/v2.tar.gz", Integrity: ComputeSRI256(v2Tar)}},
						{Version: "1.0.0", Archive: ReleaseManifestArchive{URL: srv.URL + "/v1.tar.gz", Integrity: ComputeSRI256(v1Tar)}},
					},
				}
				enc, _ := json.Marshal(doc)
				_, _ = w.Write(enc)
			case "/v1.tar.gz":
				_, _ = w.Write(v1Tar)
			case "/v2.tar.gz":
				if v2Calls.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write(v2Tar)
			case "/r0":
				http.Redirect(w, r, "/r1", http.StatusFound)
			case "/r1":
				http.Redirect(w, r, "/r2", http.StatusFound)
			case "/r2":
				http.Redirect(w, r, "/r3", http.StatusFound)
			case "/r3":
				http.Redirect(w, r, "/r4", http.StatusFound)
			case "/r4":
				http.Redirect(w, r, "/r5", http.StatusFound)
			case "/r5":
				http.Redirect(w, r, "/r6", http.StatusFound)
			case "/r6":
				_, _ = w.Write([]byte(`{"version":1,"plugins":[]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.sources.transport = tr

		if _, err := f.service.InstallSource(f.ctx, srv.URL+"/manifest.json"); err != nil {
			t.Fatalf("install v1: %v", err)
		}
		if u, err := f.service.CheckUpdates(f.ctx); err != nil || u["retry-pkg"].State != "current" {
			t.Fatalf("initial check: %+v err=%v", u, err)
		}

		mu.Lock()
		latestVersion = "2.0.0"
		etag = `"et-2"`
		mu.Unlock()

		uErr, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uErr["retry-pkg"].State != "error" {
			t.Fatalf("first check after 503 should report error, got %+v err=%v", uErr["retry-pkg"], err)
		}
		uRecover, err := f.service.CheckUpdates(f.ctx)
		if err != nil || uRecover["retry-pkg"].State != "available" || uRecover["retry-pkg"].Revision != "2.0.0" {
			t.Fatalf("second check after archive recovery must succeed without 304 error reuse, got %+v err=%v", uRecover["retry-pkg"], err)
		}
		v2AfterRecover := v2Calls.Load()
		notModBefore := notModHits.Load()
		u304, err := f.service.CheckUpdates(f.ctx)
		if err != nil || u304["retry-pkg"].State != "available" || u304["retry-pkg"].Revision != "2.0.0" || notModHits.Load() <= notModBefore || v2Calls.Load() != v2AfterRecover {
			t.Fatalf("third check after validated available must hit 304 with zero archive downloads: %+v notMod=%d v2Calls=%d err=%v", u304["retry-pkg"], notModHits.Load(), v2Calls.Load(), err)
		}

		if data, err := f.service.sources.getSource(t.Context(), "", srv.URL+"/r1", "application/json", 1<<20); err != nil || !strings.Contains(string(data), `"plugins":[]`) {
			t.Fatalf("source getSource 5 redirects should succeed: data=%q err=%v", string(data), err)
		}
		if _, err := f.service.sources.getSource(t.Context(), "", srv.URL+"/r0", "application/json", 1<<20); err == nil {
			t.Fatal("source getSource 6 redirects must fail")
		}
		if data, err := fetchCatalogHTTP(t.Context(), srv.URL+"/r1"); err != nil || !strings.Contains(string(data), `"plugins":[]`) {
			t.Fatalf("catalog fetchCatalogHTTP 5 redirects should succeed: data=%q err=%v", string(data), err)
		}
		if _, err := fetchCatalogHTTP(t.Context(), srv.URL+"/r0"); err == nil {
			t.Fatal("catalog fetchCatalogHTTP 6 redirects must fail")
		}
	})
}
