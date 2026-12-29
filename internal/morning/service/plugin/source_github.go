package plugin

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	githubWeb                  = "https://github.com"
	maxHeadRedirects           = 2
	maxRepoScanEntries         = 16384
	maxCollectionPlugins       = 100
	maxCollectionManifestBytes = 256 << 10
	maxChecksumsBytes          = 256 << 10
	maxAtomFeedBytes           = 2 << 20
	maxAtomEntryChangelogBytes = 4 << 10
)

var (
	errCollectionSource = errors.Define(
		"plugin.collection_source",
		errors.Conflict,
		"Repository contains multiple plugins",
		"Specify a plugin subdirectory path to install a single plugin.",
	)
	errCrossSourceConflict = errors.Define(
		"plugin.source_conflict",
		errors.Conflict,
		"Plugin is already installed from a different source",
		"Uninstall the existing plugin first before installing from another source.",
	)
	sha256HexPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

var defaultGitHubAssetHosts = []string{"github.com", "*.githubusercontent.com"}

var platformBinaryTokens = map[string]bool{
	"darwin":  true,
	"macos":   true,
	"osx":     true,
	"linux":   true,
	"windows": true,
	"win32":   true,
	"win64":   true,
	"freebsd": true,
	"openbsd": true,
	"arm64":   true,
	"amd64":   true,
	"x64":     true,
	"386":     true,
	"i386":    true,
	"armv7":   true,
}

var excludedRootDiscoveryDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"dist":         true,
	"build":        true,
	"vendor":       true,
	"docs":         true,
	"scripts":      true,
	"testdata":     true,
	"examples":     true,
	"src":          true,
}

type resolveOptions struct {
	expectedName           string
	disallowBranchFallback bool
	allowSourceFallback    bool
}

type resolvedSource struct {
	bundle           model.PluginBundle
	source           model.PluginSource
	explicitSubdir   string
	discoveredSubdir string
	resolvedFrom     string
	ignored          int
	collection       *model.PluginCollectionPreview
}

type githubReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
}

type atomReleaseEntry struct {
	Tag         string
	PublishedAt string
	Changelog   string
}

func isReleaseSemverTag(ref string) bool {
	return ref != "" && releaseSemverPattern.MatchString(ref)
}

func isStablePluginReleaseTag(tag string) bool {
	if !validGitHubRef(tag) {
		return false
	}
	m := releaseSemverPattern.FindStringSubmatch(tag)
	return m != nil && m[4] == ""
}

func canonicalSourceKey(rawSpec string) string {
	trimmed := strings.TrimSpace(rawSpec)
	if trimmed == "" {
		return ""
	}
	spec, err := parseSource(trimmed)
	if err != nil {
		return trimmed
	}
	switch spec.kind {
	case "github":
		owner, repo, ok := strings.Cut(spec.name, "/")
		if !ok {
			return "github:" + strings.ToLower(spec.name)
		}
		repo = strings.TrimSuffix(strings.ToLower(repo), ".git")
		return "github:" + strings.ToLower(owner) + "/" + repo
	case "http":
		parsed, pErr := url.Parse(spec.name)
		if pErr != nil {
			return spec.name
		}
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		parsed.Fragment = ""
		parsed.RawFragment = ""
		return parsed.String()
	case "npm":
		return "npm:" + strings.ToLower(spec.name)
	case "local":
		if abs, aErr := expandLocalSourcePath(spec.name); aErr == nil {
			return "local:" + normalizePathForCompare(abs)
		}
		return "local:" + spec.name
	default:
		return trimmed
	}
}

func sameCanonicalSource(a, b string) bool {
	return canonicalSourceKey(a) == canonicalSourceKey(b)
}

func (s sourceResolver) effectiveGitHubWeb() (string, error) {
	if s.githubWeb != "" {
		return strings.TrimRight(s.githubWeb, "/"), nil
	}
	if s.githubAPI != "" || s.githubArchive != "" {
		return "", errors.ErrInvalidArgument.New("sourceResolver githubWeb must be configured when githubAPI or githubArchive is overridden")
	}
	return githubWeb, nil
}

func (s sourceResolver) effectiveAssetHosts() []string {
	if len(s.githubAssetHosts) > 0 {
		return s.githubAssetHosts
	}
	return defaultGitHubAssetHosts
}

func hostMatchesPattern(hostname, pattern string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	p := strings.ToLower(strings.TrimSpace(pattern))
	if h == "" || p == "" {
		return false
	}
	if suffix, ok := strings.CutPrefix(p, "*."); ok {
		return strings.HasSuffix(h, "."+suffix) && len(h) > len(suffix)+1
	}
	return h == p
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func (s sourceResolver) headNoRedirect(ctx context.Context, webBase, ownerRepo string) (latestTag, effectiveRepo string, noRelease bool, err error) {
	webOrigin, err := url.Parse(webBase)
	if err != nil || (webOrigin.Scheme != "http" && webOrigin.Scheme != "https") || webOrigin.Host == "" || webOrigin.User != nil {
		return "", ownerRepo, false, errors.ErrInvalidArgument.New("Invalid GitHub web origin")
	}
	client := http.Client{
		Transport: s.httpTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	curRepo := ownerRepo
	for hops := 0; hops <= maxHeadRedirects; hops++ {
		target := webBase + "/" + curRepo + "/releases/latest"
		req, rErr := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
		if rErr != nil {
			return "", curRepo, false, errors.ErrInvalidArgument.Wrap(rErr, "Invalid GitHub releases/latest URL")
		}
		req.Header.Set("Accept-Encoding", "identity")
		resp, doErr := client.Do(req)
		if doErr != nil {
			return "", curRepo, false, errors.ErrUnavailable.Wrap(doErr, "Cannot probe GitHub latest release")
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound {
			return "", curRepo, true, nil
		}
		if isRedirectStatus(resp.StatusCode) {
			locRaw := strings.TrimSpace(resp.Header.Get("Location"))
			if locRaw == "" {
				return "", curRepo, false, errors.ErrUnavailable.New("GitHub redirect missing Location header")
			}
			loc, lErr := req.URL.Parse(locRaw)
			if lErr != nil || loc.User != nil || loc.Scheme != webOrigin.Scheme || !strings.EqualFold(loc.Host, webOrigin.Host) {
				return "", curRepo, false, errors.ErrUnavailable.New("GitHub latest release redirected to disallowed host")
			}
			trimmedPath := strings.Trim(loc.EscapedPath(), "/")
			parts := strings.Split(trimmedPath, "/")
			if len(parts) < 3 || !githubOwner.MatchString(parts[0]) || !githubRepo.MatchString(parts[1]) || parts[2] != "releases" {
				return "", curRepo, false, errors.ErrUnavailable.New("Unexpected GitHub latest release redirect target")
			}
			nextRepo := parts[0] + "/" + parts[1]
			if len(parts) == 3 {
				return "", nextRepo, true, nil
			}
			if len(parts) == 4 && parts[3] == "latest" {
				if hops == maxHeadRedirects {
					return "", curRepo, false, errors.ErrUnavailable.New("Too many GitHub repository rename redirects")
				}
				curRepo = nextRepo
				continue
			}
			if len(parts) >= 5 && parts[3] == "tag" {
				rest := strings.Join(parts[4:], "/")
				tag, uErr := url.PathUnescape(rest)
				if uErr != nil || tag == "" || strings.ContainsAny(tag, "\x00\r\n") {
					return "", nextRepo, false, errors.ErrUnavailable.New("Invalid GitHub release tag in redirect target")
				}
				return tag, nextRepo, false, nil
			}
			return "", curRepo, false, errors.ErrUnavailable.New("Unexpected GitHub latest release redirect path")
		}
		status := sourceHTTPStatus(resp.StatusCode)
		return "", curRepo, false, errors.ErrUnavailable.Wrap(status, status.Error())
	}
	return "", curRepo, false, errors.ErrUnavailable.New("Too many GitHub repository rename redirects")
}

func (s sourceResolver) getGitHubAsset(ctx context.Context, downloadURL string, limit int64) ([]byte, error) {
	webBase, err := s.effectiveGitHubWeb()
	if err != nil {
		return nil, err
	}
	webOrigin, err := url.Parse(webBase)
	if err != nil || (webOrigin.Scheme != "http" && webOrigin.Scheme != "https") || webOrigin.Host == "" || webOrigin.User != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid GitHub web origin")
	}
	parsedFirst, err := url.Parse(downloadURL)
	if err != nil || parsedFirst.User != nil || parsedFirst.Scheme != webOrigin.Scheme || !strings.EqualFold(parsedFirst.Host, webOrigin.Host) {
		return nil, errors.ErrInvalidArgument.New("GitHub asset URL must match the configured GitHub web origin")
	}
	assetHosts := s.effectiveAssetHosts()
	allowedRedirect := func(target *url.URL) bool {
		if target == nil || target.Host == "" || target.User != nil {
			return false
		}
		if target.Scheme == webOrigin.Scheme && strings.EqualFold(target.Host, webOrigin.Host) {
			return true
		}
		if target.Scheme != "https" {
			return false
		}
		hostname := target.Hostname()
		for _, pattern := range assetHosts {
			if hostMatchesPattern(hostname, pattern) {
				return true
			}
		}
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid GitHub asset URL")
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity")
	client := http.Client{
		Transport: s.httpTransport(),
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if len(via) > maxSourceRedirects {
				return errors.ErrUnavailable.New("Too many GitHub asset redirects")
			}
			if !allowedRedirect(nextReq.URL) {
				return errors.ErrInvalidArgument.New("GitHub asset redirect target is not allowed")
			}
			stripCrossHostRedirectCredentials(nextReq, via)
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errors.ErrInvalidArgument) || errors.Is(err, errors.ErrUnavailable) {
			return nil, err
		}
		return nil, errors.ErrUnavailable.Wrap(err, "Cannot fetch GitHub release asset")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		status := sourceHTTPStatus(resp.StatusCode)
		return nil, errors.ErrUnavailable.Wrap(status, status.Error())
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, errors.ErrUnavailable.Wrap(err, "Cannot read GitHub release asset")
	}
	if int64(len(data)) > limit {
		return nil, errors.ErrResourceExhausted.New("GitHub release asset exceeds its size limit")
	}
	return data, nil
}

func (s sourceResolver) detectGitHubLatestPluginRelease(ctx context.Context, ownerRepo string) (tag, effectiveRepo string, noPluginRelease bool, err error) {
	webBase, err := s.effectiveGitHubWeb()
	if err != nil {
		return "", ownerRepo, false, err
	}
	latestTag, effRepo, noRel, err := s.headNoRedirect(ctx, webBase, ownerRepo)
	if err != nil {
		return "", effRepo, false, err
	}
	if noRel {
		return "", effRepo, true, nil
	}
	if isStablePluginReleaseTag(latestTag) {
		return latestTag, effRepo, false, nil
	}

	atomData, atomErr := s.getSource(ctx, webBase, webBase+"/"+effRepo+"/releases.atom", "application/atom+xml, application/xml, text/xml", maxAtomFeedBytes)
	if atomErr == nil {
		entries, _, pErr := parseGitHubReleasesAtom(atomData)
		if pErr == nil {
			var stableTags []string
			for _, e := range entries {
				if isStablePluginReleaseTag(e.Tag) {
					stableTags = append(stableTags, e.Tag)
				}
			}
			if len(stableTags) > 0 {
				slices.SortFunc(stableTags, compareSemverDesc)
				return stableTags[0], effRepo, false, nil
			}
		}
	} else if !errors.Is(atomErr, sourceHTTPStatus(http.StatusNotFound)) {
		return "", effRepo, false, atomErr
	}

	api := cmp.Or(s.githubAPI, githubAPI)
	apiData, apiErr := s.getSource(ctx, api, api+"/repos/"+effRepo+"/releases?per_page=50", "application/vnd.github+json", maxPackument)
	if apiErr != nil {
		if errors.Is(apiErr, sourceHTTPStatus(http.StatusNotFound)) {
			return "", effRepo, true, nil
		}
		return "", effRepo, false, apiErr
	}
	var releases []struct {
		TagName    string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.Unmarshal(apiData, &releases); err != nil {
		return "", effRepo, false, errors.ErrInvalidArgument.Wrap(err, "Invalid GitHub releases response")
	}
	var stableTags []string
	for _, rel := range releases {
		if rel.Draft || rel.Prerelease || !isStablePluginReleaseTag(rel.TagName) {
			continue
		}
		stableTags = append(stableTags, rel.TagName)
	}
	if len(stableTags) > 0 {
		slices.SortFunc(stableTags, compareSemverDesc)
		return stableTags[0], effRepo, false, nil
	}
	return "", effRepo, true, nil
}

func assetArchiveExtension(lowerName string) (string, int, bool) {
	switch {
	case strings.HasSuffix(lowerName, ".tar.gz"):
		return ".tar.gz", 0, true
	case strings.HasSuffix(lowerName, ".tgz"):
		return ".tgz", 0, true
	case strings.HasSuffix(lowerName, ".zip"):
		return ".zip", 1, true
	case strings.HasSuffix(lowerName, ".morning-plugin.json"):
		return ".morning-plugin.json", 2, true
	default:
		return "", 0, false
	}
}

func isExcludedAssetMetadata(lowerName string) bool {
	for _, token := range []string{"checksum", "sha256", "sha512", "manifest", "sbom"} {
		if strings.Contains(lowerName, token) {
			return true
		}
	}
	for _, suffix := range []string{".txt", ".sig", ".asc", ".pem"} {
		if strings.HasSuffix(lowerName, suffix) {
			return true
		}
	}
	return false
}

func isPlatformBinaryBase(lowerBase string) bool {
	for _, multi := range []string{"x86_64", "x86-64", "aarch64"} {
		if strings.Contains(lowerBase, multi) {
			return true
		}
	}
	tokens := strings.FieldsFunc(lowerBase, func(r rune) bool {
		return r == '.' || r == '_' || r == '-'
	})
	for _, tok := range tokens {
		if platformBinaryTokens[tok] {
			return true
		}
	}
	return false
}

func selectPluginReleaseAsset(assets []githubReleaseAsset, repoName string) (githubReleaseAsset, bool) {
	type candidate struct {
		asset   githubReleaseAsset
		hasHint bool
		extRank int
	}
	lowerRepo := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(repoName), ".git"))
	var candidates []candidate
	for _, asset := range assets {
		name := strings.TrimSpace(asset.Name)
		if name == "" || strings.ContainsAny(name, "/\\\x00\r\n") {
			continue
		}
		lower := strings.ToLower(name)
		if isExcludedAssetMetadata(lower) {
			continue
		}
		ext, rank, ok := assetArchiveExtension(lower)
		if !ok {
			continue
		}
		base := strings.TrimSuffix(lower, ext)
		if isPlatformBinaryBase(base) {
			continue
		}
		hasHint := strings.Contains(base, "plugin") || (lowerRepo != "" && strings.Contains(base, lowerRepo))
		candidates = append(candidates, candidate{asset: asset, hasHint: hasHint, extRank: rank})
	}
	if len(candidates) == 0 {
		return githubReleaseAsset{}, false
	}
	if len(candidates) == 1 {
		return candidates[0].asset, true
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if a.hasHint != b.hasHint {
			if a.hasHint {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.extRank, b.extRank); c != 0 {
			return c
		}
		return cmp.Compare(a.asset.Name, b.asset.Name)
	})
	return candidates[0].asset, true
}

func parseChecksumsTxt(data []byte) (map[string]string, error) {
	out := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		idx := strings.IndexAny(trimmed, " \t")
		if idx <= 0 {
			return nil, errors.ErrInvalidArgument.New("Malformed checksums.txt entry")
		}
		digest := trimmed[:idx]
		if !sha256HexPattern.MatchString(digest) {
			return nil, errors.ErrInvalidArgument.New("Malformed checksums.txt digest")
		}
		rest := strings.TrimLeft(trimmed[idx:], " \t")
		rest = strings.TrimPrefix(rest, "*")
		rest = strings.TrimPrefix(rest, "./")
		rest = strings.TrimSpace(rest)
		if rest == "" || strings.ContainsAny(rest, "/\\\x00\r\n") {
			return nil, errors.ErrInvalidArgument.New("Malformed checksums.txt filename")
		}
		out[rest] = strings.ToLower(digest)
	}
	if len(out) == 0 {
		return nil, errors.ErrInvalidArgument.New("Empty or malformed checksums.txt")
	}
	return out, nil
}

func verifySHA256Hex(data []byte, wantHex string) bool {
	if !sha256HexPattern.MatchString(wantHex) {
		return false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == strings.ToLower(wantHex)
}

func verifyGitHubAssetDigest(data []byte, digestField string) error {
	hexDigest, ok := strings.CutPrefix(strings.TrimSpace(digestField), "sha256:")
	if !ok || !sha256HexPattern.MatchString(hexDigest) {
		return errors.ErrInvalidArgument.New("Unsupported or invalid GitHub release asset digest format")
	}
	if !verifySHA256Hex(data, hexDigest) {
		return errors.ErrInvalidArgument.New("Downloaded GitHub release asset does not match asset digest")
	}
	return nil
}

func findChecksumAsset(assets []githubReleaseAsset) (string, bool) {
	for _, want := range []string{"checksums.txt", "SHA256SUMS"} {
		for _, a := range assets {
			if a.Name == want {
				return a.Name, true
			}
		}
	}
	return "", false
}

func (s sourceResolver) resolveGitHubTag(ctx context.Context, spec sourceSpec, effRepo, tag string, opts resolveOptions) (resolvedSource, error) {
	archive := cmp.Or(s.githubArchive, githubArchive)
	if spec.subdir != "" {
		data, err := s.getSource(ctx, archive, archive+"/"+effRepo+"/tar.gz/refs/tags/"+url.PathEscape(tag), "application/gzip", maxArchive)
		if err != nil {
			return resolvedSource{}, err
		}
		bundle, ignored, err := archiveBundle(ctx, data, true, spec.subdir)
		if err != nil {
			return resolvedSource{}, err
		}
		if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
			return resolvedSource{}, err
		}
		return resolvedSource{
			bundle:         bundle,
			source:         model.PluginSource{Revision: tag},
			explicitSubdir: spec.subdir,
			resolvedFrom:   "source_archive",
			ignored:        ignored,
		}, nil
	}

	webBase, err := s.effectiveGitHubWeb()
	if err != nil {
		return resolvedSource{}, err
	}
	api := cmp.Or(s.githubAPI, githubAPI)
	_, repoName, _ := strings.Cut(effRepo, "/")
	resolvedFrom := "source_archive"

	relData, relErr := s.getSource(ctx, api, api+"/repos/"+effRepo+"/releases/tags/"+url.PathEscape(tag), "application/vnd.github+json", maxPackument)
	if relErr == nil {
		var rel struct {
			Assets []githubReleaseAsset `json:"assets"`
		}
		if err := json.Unmarshal(relData, &rel); err != nil {
			return resolvedSource{}, errors.ErrInvalidArgument.Wrap(err, "Invalid GitHub release metadata")
		}
		if asset, ok := selectPluginReleaseAsset(rel.Assets, repoName); ok {
			downloadURL := webBase + "/" + effRepo + "/releases/download/" + url.PathEscape(tag) + "/" + url.PathEscape(asset.Name)
			archiveData, err := s.getGitHubAsset(ctx, downloadURL, maxArchive)
			if err != nil {
				return resolvedSource{}, err
			}
			if strings.TrimSpace(asset.Digest) != "" {
				if err := verifyGitHubAssetDigest(archiveData, asset.Digest); err != nil {
					return resolvedSource{}, err
				}
			} else if checksumName, hasChecksums := findChecksumAsset(rel.Assets); hasChecksums {
				checksumURL := webBase + "/" + effRepo + "/releases/download/" + url.PathEscape(tag) + "/" + url.PathEscape(checksumName)
				csData, csErr := s.getGitHubAsset(ctx, checksumURL, maxChecksumsBytes)
				if csErr != nil {
					if !errors.Is(csErr, sourceHTTPStatus(http.StatusNotFound)) {
						return resolvedSource{}, csErr
					}
				} else {
					checksums, parseErr := parseChecksumsTxt(csData)
					if parseErr != nil {
						return resolvedSource{}, parseErr
					}
					if wantHex, listed := checksums[asset.Name]; listed && !verifySHA256Hex(archiveData, wantHex) {
						return resolvedSource{}, errors.ErrInvalidArgument.New("Downloaded GitHub release asset does not match checksums.txt")
					}
				}
			}
			bundle, ignored, err := unpackUniversalArchive(ctx, archiveData)
			if err != nil {
				return resolvedSource{}, err
			}
			if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
				return resolvedSource{}, err
			}
			if err := verifySinglePluginTagVersion(bundle.Manifest.Version, tag); err != nil {
				return resolvedSource{}, err
			}
			return resolvedSource{
				bundle:       bundle,
				source:       model.PluginSource{Revision: tag, Integrity: ComputeSRI256(archiveData)},
				resolvedFrom: "release_asset",
				ignored:      ignored,
			}, nil
		}
	} else if errors.Is(relErr, sourceHTTPStatus(http.StatusForbidden)) || errors.Is(relErr, sourceHTTPStatus(http.StatusTooManyRequests)) {
		checksumURL := webBase + "/" + effRepo + "/releases/download/" + url.PathEscape(tag) + "/checksums.txt"
		csData, csErr := s.getGitHubAsset(ctx, checksumURL, maxChecksumsBytes)
		if csErr == nil {
			checksums, parseErr := parseChecksumsTxt(csData)
			if parseErr != nil {
				return resolvedSource{}, parseErr
			}
			assets := make([]githubReleaseAsset, 0, len(checksums))
			for _, name := range slices.Sorted(maps.Keys(checksums)) {
				assets = append(assets, githubReleaseAsset{Name: name})
			}
			if asset, ok := selectPluginReleaseAsset(assets, repoName); ok {
				downloadURL := webBase + "/" + effRepo + "/releases/download/" + url.PathEscape(tag) + "/" + url.PathEscape(asset.Name)
				archiveData, err := s.getGitHubAsset(ctx, downloadURL, maxArchive)
				if err != nil {
					return resolvedSource{}, err
				}
				if !verifySHA256Hex(archiveData, checksums[asset.Name]) {
					return resolvedSource{}, errors.ErrInvalidArgument.New("Downloaded GitHub release asset does not match checksums.txt")
				}
				bundle, ignored, err := unpackUniversalArchive(ctx, archiveData)
				if err != nil {
					return resolvedSource{}, err
				}
				if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
					return resolvedSource{}, err
				}
				if err := verifySinglePluginTagVersion(bundle.Manifest.Version, tag); err != nil {
					return resolvedSource{}, err
				}
				return resolvedSource{
					bundle:       bundle,
					source:       model.PluginSource{Revision: tag, Integrity: ComputeSRI256(archiveData)},
					resolvedFrom: "release_asset",
					ignored:      ignored,
				}, nil
			}
		} else if errors.Is(csErr, sourceHTTPStatus(http.StatusNotFound)) {
			if !opts.allowSourceFallback {
				return resolvedSource{}, errors.ErrUnavailable.New("GitHub API rate limit exceeded and release has no checksums.txt; retry later")
			}
			resolvedFrom = "source_archive_fallback"
		} else {
			return resolvedSource{}, csErr
		}
	} else if !errors.Is(relErr, sourceHTTPStatus(http.StatusNotFound)) {
		return resolvedSource{}, relErr
	}

	data, err := s.getSource(ctx, archive, archive+"/"+effRepo+"/tar.gz/refs/tags/"+url.PathEscape(tag), "application/gzip", maxArchive)
	if err != nil {
		return resolvedSource{}, err
	}
	res, multiPlugin, err := discoverAndExtractGitHubArchive(ctx, data, spec, effRepo, tag, resolvedFrom, opts)
	if err != nil {
		return resolvedSource{}, err
	}
	if res.collection != nil {
		return res, nil
	}
	if err := ValidateRemoteVersion(res.bundle.Manifest.Version); err != nil {
		return resolvedSource{}, err
	}
	if !multiPlugin {
		if err := verifySinglePluginTagVersion(res.bundle.Manifest.Version, tag); err != nil {
			return resolvedSource{}, err
		}
	}
	return res, nil
}

func verifySinglePluginTagVersion(manifestVersion, tag string) error {
	tagVer := strings.TrimPrefix(tag, "v")
	if manifestVersion != tagVer {
		return errors.ErrConflict.Newf("Unpacked plugin.json version %q does not match GitHub release tag %q", manifestVersion, tag)
	}
	return nil
}

type discoveredManifestEntry struct {
	data     []byte
	tooLarge bool
}

func isAutoDiscoveryCandidateManifest(relPath string) (subdir string, tier int, ok bool) {
	if relPath == "plugin.json" {
		return "", 1, true
	}
	if relPath == "plugin/plugin.json" {
		return "plugin", 2, true
	}
	if !strings.HasSuffix(relPath, "/plugin.json") {
		return "", 0, false
	}
	sub := strings.TrimSuffix(relPath, "/plugin.json")
	if scan.IsIgnoredPackagePath(sub) || scan.IsIgnoredPackagePath(relPath) {
		return "", 0, false
	}
	parts := strings.Split(sub, "/")
	if len(parts) == 2 && (parts[0] == "plugins" || parts[0] == "packages") {
		if parts[1] == "testdata" || parts[1] == "examples" {
			return "", 0, false
		}
		return sub, 3, true
	}
	if len(parts) == 1 {
		if excludedRootDiscoveryDirs[parts[0]] {
			return "", 0, false
		}
		return sub, 4, true
	}
	return "", 0, false
}

func scanGitHubArchiveCandidates(ctx context.Context, data []byte) ([]string, map[string]discoveredManifestEntry, error) {
	gzr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, nil, errors.ErrInvalidArgument.Wrap(err, "Invalid gzip plugin archive")
	}
	defer gzr.Close()
	expanded := &io.LimitedReader{R: gzr, N: maxExpanded + 1}
	archive := tar.NewReader(expanded)
	root := ""
	entryCount := 0
	byTier := [5][]string{}
	manifests := map[string]discoveredManifestEntry{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		entry, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, errors.ErrInvalidArgument.Wrap(err, "Invalid or oversized plugin archive")
		}
		if entry.Typeflag == tar.TypeXGlobalHeader || entry.Typeflag == tar.TypeXHeader {
			continue
		}
		entryCount++
		if entryCount > maxRepoScanEntries {
			return nil, nil, errors.ErrResourceExhausted.Newf("Repository archive exceeds %d entry auto-discovery limit; specify an explicit plugin subdirectory", maxRepoScanEntries)
		}
		name := entry.Name
		if entry.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00\r\n") || len(name) >= 2 && name[1] == ':' {
			return nil, nil, errors.ErrInvalidArgument.New("Unsafe plugin archive entry: " + name)
		}
		top, relPath, nested := strings.Cut(name, "/")
		if root == "" {
			root = top
		}
		if top != root || (!nested && entry.Typeflag != tar.TypeDir) {
			return nil, nil, errors.ErrInvalidArgument.New("Unexpected plugin archive root: " + top)
		}
		if entry.Typeflag != tar.TypeReg {
			continue
		}
		subdir, tier, ok := isAutoDiscoveryCandidateManifest(relPath)
		if !ok {
			continue
		}
		if _, dup := manifests[subdir]; dup {
			continue
		}
		byTier[tier] = append(byTier[tier], subdir)
		if entry.Size > maxCollectionManifestBytes {
			manifests[subdir] = discoveredManifestEntry{tooLarge: true}
			continue
		}
		if entry.Size < 0 || entry.Size > expanded.N {
			return nil, nil, errors.ErrResourceExhausted.New("Invalid or oversized plugin archive")
		}
		buf := make([]byte, entry.Size)
		if _, err := io.ReadFull(archive, buf); err != nil {
			return nil, nil, errors.ErrInvalidArgument.Wrap(err, "Incomplete plugin archive file")
		}
		manifests[subdir] = discoveredManifestEntry{data: buf}
	}
	if _, err := io.Copy(io.Discard, expanded); err != nil || expanded.N == 0 {
		return nil, nil, errors.ErrInvalidArgument.New("Invalid or oversized gzip plugin archive")
	}
	for tier := 1; tier <= 4; tier++ {
		if len(byTier[tier]) > 0 {
			slices.Sort(byTier[tier])
			return byTier[tier], manifests, nil
		}
	}
	return nil, manifests, nil
}

func buildCollectionItemSpec(effRepo, subdir, ref string) string {
	itemSpec := "github:" + effRepo + "/" + subdir
	if ref != "" {
		itemSpec += "#" + ref
	}
	return itemSpec
}

func buildPluginCollectionPreview(spec sourceSpec, effRepo, revision, resolvedFrom string, candidates []string, manifests map[string]discoveredManifestEntry) (model.PluginCollectionPreview, []model.PluginCollectionItemPreview) {
	allItems := make([]model.PluginCollectionItemPreview, 0, len(candidates))
	nameCounts := map[string]int{}
	for _, subdir := range candidates {
		item := model.PluginCollectionItemPreview{
			Subdir: subdir,
			Spec:   buildCollectionItemSpec(effRepo, subdir, spec.ref),
		}
		entry := manifests[subdir]
		if entry.tooLarge {
			item.InvalidError = "plugin.json exceeds 256 KiB limit"
			allItems = append(allItems, item)
			continue
		}
		var manifest model.PluginManifest
		if err := decodeManifest(entry.data, &manifest); err != nil {
			report := errors.Describe(err)
			item.InvalidError = cmp.Or(report.Detail, report.Message)
			allItems = append(allItems, item)
			continue
		}
		if err := ValidateRemoteVersion(manifest.Version); err != nil {
			report := errors.Describe(err)
			item.InvalidError = cmp.Or(report.Detail, report.Message)
			allItems = append(allItems, item)
			continue
		}
		if err := validateContributions(manifest); err != nil {
			report := errors.Describe(err)
			item.InvalidError = cmp.Or(report.Detail, report.Message)
			allItems = append(allItems, item)
			continue
		}
		if err := validateHookDeclarations(manifest.Hooks); err != nil {
			report := errors.Describe(err)
			item.InvalidError = cmp.Or(report.Detail, report.Message)
			allItems = append(allItems, item)
			continue
		}
		if err := validateConfig(manifest); err != nil {
			report := errors.Describe(err)
			item.InvalidError = cmp.Or(report.Detail, report.Message)
			allItems = append(allItems, item)
			continue
		}
		item.Name = manifest.Name
		item.Version = manifest.Version
		item.Title = manifest.DisplayTitle()
		item.Titles = maps.Clone(manifest.Titles)
		item.Description = manifest.Description
		item.Descriptions = maps.Clone(manifest.Descriptions)
		item.Icon = manifest.Icon.Normalized()
		item.Permissions = manifest.SortedPermissions()
		item.RiskLevel = manifest.RiskLevel()
		item.Capabilities = manifest.Capabilities()
		if manifest.Engines != nil && strings.TrimSpace(manifest.Engines.Morning) != "" {
			item.Engines = &model.PluginEngines{Morning: strings.TrimSpace(manifest.Engines.Morning)}
		}
		nameCounts[item.Name]++
		allItems = append(allItems, item)
	}
	for i := range allItems {
		if allItems[i].InvalidError == "" && allItems[i].Name != "" && nameCounts[allItems[i].Name] > 1 {
			allItems[i].DuplicateName = true
		}
	}
	truncated := len(allItems) > maxCollectionPlugins
	displayItems := allItems
	if truncated {
		displayItems = allItems[:maxCollectionPlugins]
	}
	return model.PluginCollectionPreview{
		Source: model.PluginPreviewSource{
			Revision:     revision,
			ResolvedFrom: resolvedFrom,
		},
		Items:     displayItems,
		Truncated: truncated,
	}, allItems
}

func formatCollectionSourceError(collection *model.PluginCollectionPreview) error {
	var b strings.Builder
	b.WriteString("Repository contains multiple plugins. Install one explicitly:")
	for _, item := range collection.Items {
		b.WriteString("\n  - ")
		if item.InvalidError != "" {
			fmt.Fprintf(&b, "%s (invalid: %s)", item.Subdir, item.InvalidError)
			continue
		}
		if item.DuplicateName {
			fmt.Fprintf(&b, "%s (%s, duplicate name): morning plugin install %s", item.Name, item.Subdir, item.Spec)
			continue
		}
		desc := strings.TrimSpace(item.Description)
		if desc != "" {
			fmt.Fprintf(&b, "%s: %s -> morning plugin install %s", item.Name, desc, item.Spec)
		} else {
			fmt.Fprintf(&b, "%s -> morning plugin install %s", item.Name, item.Spec)
		}
	}
	if collection.Truncated {
		fmt.Fprintf(&b, "\n  (showing first %d plugins)", maxCollectionPlugins)
	}
	return errCollectionSource.New(b.String())
}

func discoverAndExtractGitHubArchive(ctx context.Context, data []byte, spec sourceSpec, effRepo, revision, resolvedFrom string, opts resolveOptions) (resolvedSource, bool, error) {
	candidates, manifests, err := scanGitHubArchiveCandidates(ctx, data)
	if err != nil {
		return resolvedSource{}, false, err
	}
	if len(candidates) == 0 {
		return resolvedSource{}, false, errors.ErrInvalidArgument.New("No plugin.json found in repository archive")
	}
	if len(candidates) == 1 {
		subdir := candidates[0]
		bundle, ignored, err := archiveBundle(ctx, data, true, subdir)
		if err != nil {
			return resolvedSource{}, false, err
		}
		return resolvedSource{
			bundle:           bundle,
			source:           model.PluginSource{Revision: revision},
			discoveredSubdir: subdir,
			resolvedFrom:     resolvedFrom,
			ignored:          ignored,
		}, false, nil
	}

	collection, allItems := buildPluginCollectionPreview(spec, effRepo, revision, resolvedFrom, candidates, manifests)
	if opts.expectedName != "" {
		var matches []model.PluginCollectionItemPreview
		for _, item := range allItems {
			if item.InvalidError == "" && item.Name == opts.expectedName {
				matches = append(matches, item)
			}
		}
		if len(matches) == 1 {
			subdir := matches[0].Subdir
			bundle, ignored, err := archiveBundle(ctx, data, true, subdir)
			if err != nil {
				return resolvedSource{}, true, err
			}
			return resolvedSource{
				bundle:           bundle,
				source:           model.PluginSource{Revision: revision},
				discoveredSubdir: subdir,
				resolvedFrom:     resolvedFrom,
				ignored:          ignored,
			}, true, nil
		}
		return resolvedSource{}, true, errSourceChanged
	}

	return resolvedSource{
		source:       model.PluginSource{Revision: revision},
		resolvedFrom: resolvedFrom,
		collection:   &collection,
	}, true, nil
}

type atomFeedXML struct {
	Entries []atomEntryXML `xml:"entry"`
}

type atomEntryXML struct {
	Links   []atomLinkXML `xml:"link"`
	Updated string        `xml:"updated"`
	Content string        `xml:"content"`
}

type atomLinkXML struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

func extractTagFromReleaseURL(rawHref string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(rawHref))
	if err != nil {
		return "", false
	}
	trimmed := strings.Trim(parsed.EscapedPath(), "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) < 5 || parts[2] != "releases" || parts[3] != "tag" {
		return "", false
	}
	rest := strings.Join(parts[4:], "/")
	tag, uErr := url.PathUnescape(rest)
	if uErr != nil || tag == "" || strings.ContainsAny(tag, "\x00\r\n") {
		return "", false
	}
	return tag, true
}

func htmlToPlainText(rawHTML string, maxBytes int) string {
	trimmed := strings.TrimSpace(rawHTML)
	if trimmed == "" {
		return ""
	}
	z := html.NewTokenizer(strings.NewReader(trimmed))
	var b strings.Builder
	skipDepth := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			tn, _ := z.TagName()
			tag := strings.ToLower(string(tn))
			if tag == "script" || tag == "style" {
				if tt == html.StartTagToken {
					skipDepth++
				}
				continue
			}
			if skipDepth > 0 {
				continue
			}
			switch tag {
			case "br", "hr":
				b.WriteByte('\n')
			case "li":
				if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
					b.WriteByte('\n')
				}
				b.WriteString("- ")
			case "p", "div", "h1", "h2", "h3", "h4", "h5", "h6", "pre", "blockquote", "tr":
				if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
					b.WriteByte('\n')
				}
			}
		case html.EndTagToken:
			tn, _ := z.TagName()
			tag := strings.ToLower(string(tn))
			if tag == "script" || tag == "style" {
				if skipDepth > 0 {
					skipDepth--
				}
				continue
			}
			if skipDepth > 0 {
				continue
			}
			switch tag {
			case "p", "div", "h1", "h2", "h3", "h4", "h5", "h6", "li", "pre", "blockquote", "tr", "ul", "ol":
				if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
					b.WriteByte('\n')
				}
			}
		case html.TextToken:
			if skipDepth > 0 {
				continue
			}
			b.Write(z.Text())
		}
	}
	lines := strings.Split(b.String(), "\n")
	out := make([]string, 0, len(lines))
	prevBlank := false
	for _, line := range lines {
		cleaned := strings.TrimSpace(line)
		if cleaned == "" {
			if len(out) > 0 && !prevBlank {
				out = append(out, "")
				prevBlank = true
			}
			continue
		}
		out = append(out, cleaned)
		prevBlank = false
	}
	result := strings.TrimSpace(strings.Join(out, "\n"))
	if maxBytes > 0 && len(result) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(result[cut]) {
			cut--
		}
		result = strings.TrimSpace(result[:cut])
	}
	return result
}

func parseGitHubReleasesAtom(data []byte) (entries []atomReleaseEntry, totalEntries int, err error) {
	var feed atomFeedXML
	if err := xml.Unmarshal(data, &feed); err != nil {
		return nil, 0, errors.ErrInvalidArgument.Wrap(err, "Invalid GitHub releases.atom feed")
	}
	totalEntries = len(feed.Entries)
	for _, entry := range feed.Entries {
		tag := ""
		for _, link := range entry.Links {
			if link.Href == "" {
				continue
			}
			if t, ok := extractTagFromReleaseURL(link.Href); ok {
				tag = t
				break
			}
		}
		if tag == "" {
			continue
		}
		entries = append(entries, atomReleaseEntry{
			Tag:         tag,
			PublishedAt: strings.TrimSpace(entry.Updated),
			Changelog:   htmlToPlainText(entry.Content, maxAtomEntryChangelogBytes),
		})
	}
	return entries, totalEntries, nil
}
