package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	maxTreeURL                 = 2048
	maxReleaseManifest         = 1 << 20
	maxArchive                 = 64 << 20
	maxExpanded                = 128 << 20
	maxPackument               = 16 << 20
	maxArchiveFiles            = 2048
	maxReleaseManifestVersions = 100
	maxSourceRedirects         = 5
	sourceTimeout              = time.Minute
	githubAPI                  = "https://api.github.com"
	githubArchive              = "https://codeload.github.com"
	npmRegistry                = "https://registry.npmjs.org"
	githubURLPrefix            = "https://github.com/"
)

var (
	githubOwner           = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	githubRepo            = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	commitSHA             = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	npmName               = regexp.MustCompile(`^(?:@[a-zA-Z0-9._~-]+/)?[a-zA-Z0-9~][a-zA-Z0-9._~-]*$`)
	npmVersion            = regexp.MustCompile(`^(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-(?:0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*))*)?(?:\+[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?$`)
	npmTag                = regexp.MustCompile(`^[a-zA-Z0-9._~!'()-]+$`)
	npmRange              = regexp.MustCompile(`^[vV]?(?:[0-9]+|[xX])(?:\.(?:[0-9]+|[xX])){0,2}(?:-[0-9a-zA-Z.-]+)?$`)
	releaseChannelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// ReleaseManifestArchive describes one downloadable release archive and its SRI integrity hash.
type ReleaseManifestArchive struct {
	URL       string `json:"url"`
	Integrity string `json:"integrity"`
}

// ReleaseManifestVersion describes one published version entry in a Release Manifest v1 document.
type ReleaseManifestVersion struct {
	Version     string                 `json:"version"`
	PublishedAt string                 `json:"publishedAt,omitempty"`
	Engines     *model.PluginEngines   `json:"engines,omitempty"`
	Changelog   string                 `json:"changelog,omitempty"`
	Archive     ReleaseManifestArchive `json:"archive"`
}

// ReleaseManifestV1 is the universal HTTP(S) multi-version plugin distribution manifest schema (SPEC §5.3).
type ReleaseManifestV1 struct {
	SchemaVersion int                      `json:"schemaVersion"`
	Name          string                   `json:"name"`
	Channels      map[string]string        `json:"channels,omitempty"`
	Versions      []ReleaseManifestVersion `json:"versions"`
}

// ComputeSRI256 computes a standard W3C Subresource Integrity sha256-... string for data.
func ComputeSRI256(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
}

// BuildPluginTarGz packs a validated plugin bundle into a deterministic flat .tar.gz archive.
func BuildPluginTarGz(bundle model.PluginBundle) ([]byte, error) {
	return buildExportTarGz(bundle)
}

// BuildPluginZip packs a validated plugin bundle into a deterministic flat .zip archive.
func BuildPluginZip(bundle model.PluginBundle) ([]byte, error) {
	return buildExportZip(bundle)
}

func validSRIFormat(integrity string) bool {
	tokens := strings.Fields(integrity)
	if len(tokens) == 0 {
		return false
	}
	foundValid := false
	for _, token := range tokens {
		algo, b64, ok := strings.Cut(token, "-")
		if !ok || b64 == "" {
			return false
		}
		var wantLen int
		switch algo {
		case "sha256":
			wantLen = sha256.Size
		case "sha384":
			wantLen = sha512.Size384
		case "sha512":
			wantLen = sha512.Size
		default:
			return false
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(decoded) != wantLen {
			return false
		}
		foundValid = true
	}
	return foundValid
}

func resolveManifestArchiveURL(baseURL, rawArchiveURL string) (string, error) {
	trimmed := strings.TrimSpace(rawArchiveURL)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", errors.ErrInvalidArgument.New("Release manifest archive.url is required")
	}
	ref, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.ErrInvalidArgument.New("Invalid release manifest archive.url: " + trimmed)
	}
	var resolved *url.URL
	if ref.IsAbs() {
		resolved = ref
	} else {
		base, bErr := url.Parse(baseURL)
		if bErr != nil {
			return "", errors.ErrInvalidArgument.New("Invalid release manifest base URL")
		}
		resolved = base.ResolveReference(ref)
	}
	if (resolved.Scheme != "http" && resolved.Scheme != "https") || resolved.Host == "" || resolved.User != nil {
		return "", errors.ErrInvalidArgument.New("Release manifest archive.url must be an http(s) URL without userinfo")
	}
	return resolved.String(), nil
}

// ParseReleaseManifestV1 parses and validates a universal HTTP(S) Release Manifest v1 JSON payload.
// Unknown fields are ignored for forward compatibility.
func ParseReleaseManifestV1(data []byte, baseURL string) (ReleaseManifestV1, error) {
	if int64(len(data)) > maxReleaseManifest {
		return ReleaseManifestV1{}, errors.ErrResourceExhausted.New("Release manifest exceeds 1 MiB limit")
	}
	var m ReleaseManifestV1
	if err := json.Unmarshal(data, &m); err != nil {
		return ReleaseManifestV1{}, errors.ErrInvalidArgument.Wrap(err, "Invalid release manifest JSON")
	}
	if m.SchemaVersion != 1 {
		return ReleaseManifestV1{}, errors.ErrInvalidArgument.New("Unsupported release manifest schemaVersion; expected 1")
	}
	if !id.ValidPackageName(m.Name) || strings.Contains(m.Name, "/") || model.ReservedPackageNamespace(m.Name) {
		return ReleaseManifestV1{}, errors.ErrInvalidArgument.New("Invalid package name in release manifest: " + m.Name)
	}
	if len(m.Versions) == 0 || len(m.Versions) > maxReleaseManifestVersions {
		return ReleaseManifestV1{}, errors.ErrInvalidArgument.Newf("Release manifest versions must contain between 1 and %d entries", maxReleaseManifestVersions)
	}
	seenVersions := make(map[string]bool, len(m.Versions))
	for i := range m.Versions {
		v := &m.Versions[i]
		if err := ValidateRemoteVersion(v.Version); err != nil {
			return ReleaseManifestV1{}, err
		}
		if seenVersions[v.Version] {
			return ReleaseManifestV1{}, errors.ErrInvalidArgument.New("Duplicate version in release manifest: " + v.Version)
		}
		seenVersions[v.Version] = true
		resolvedURL, err := resolveManifestArchiveURL(baseURL, v.Archive.URL)
		if err != nil {
			return ReleaseManifestV1{}, err
		}
		v.Archive.URL = resolvedURL
		if !validSRIFormat(v.Archive.Integrity) {
			return ReleaseManifestV1{}, errors.ErrInvalidArgument.New("Release manifest archive.integrity must use standard SRI (sha256-/sha384-/sha512-) for version " + v.Version)
		}
	}
	for ch, targetVer := range m.Channels {
		if !releaseChannelPattern.MatchString(ch) {
			return ReleaseManifestV1{}, errors.ErrInvalidArgument.New("Invalid channel name in release manifest: " + ch)
		}
		if strictSemverPattern.MatchString(ch) {
			return ReleaseManifestV1{}, errors.ErrInvalidArgument.New("Release manifest channel name must not be a SemVer version: " + ch)
		}
		if !seenVersions[targetVer] {
			return ReleaseManifestV1{}, errors.ErrInvalidArgument.Newf("Release manifest channel %q references unknown version %q", ch, targetVer)
		}
	}
	return m, nil
}

func (m ReleaseManifestV1) selectVersion(ref string, pinned, explicitRef bool) (ReleaseManifestVersion, error) {
	target := ref
	if !pinned {
		if chVer, ok := m.Channels[ref]; ok {
			target = chVer
		} else if ref == "latest" && !explicitRef && len(m.Versions) > 0 {
			target = m.Versions[0].Version
		} else {
			return ReleaseManifestVersion{}, errors.ErrNotFound.New("Release channel not found in manifest: " + ref)
		}
	}
	for _, v := range m.Versions {
		if v.Version == target {
			return v, nil
		}
	}
	return ReleaseManifestVersion{}, errors.ErrNotFound.New("Release version not found in manifest: " + target)
}

type sourceSpec struct {
	kind, name, subdir, ref, tree string
	pinned                        bool
	pinnedTag                     bool
	explicitRef                   bool
}

func validGitHubRef(ref string) bool {
	return validPath(ref) && !strings.Contains(ref, "..") && !strings.ContainsAny(ref, " #?~^:*[")
}

func parseGitHubShorthand(raw string, allowPrefixedSubdir bool) (sourceSpec, bool) {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") || strings.HasPrefix(raw, ".") || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "~") || strings.HasPrefix(raw, "@") {
		return sourceSpec{}, false
	}
	if !allowPrefixedSubdir && strings.ContainsAny(raw, " \t:") {
		return sourceSpec{}, false
	}
	repo, ref, explicit := strings.Cut(raw, "#")
	if explicit && ref == "" {
		return sourceSpec{}, false
	}
	var subdir string
	parts := strings.SplitN(repo, "/", 3)
	if len(parts) == 3 {
		repo, subdir = strings.Join(parts[:2], "/"), parts[2]
		if subdir == "" {
			return sourceSpec{}, false
		}
	}
	validSubdir := subdir == "" || validPath(subdir)
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !githubOwner.MatchString(owner) || !githubRepo.MatchString(name) || name == "." || name == ".." ||
		!validSubdir || (ref != "" && !validGitHubRef(ref)) {
		return sourceSpec{}, false
	}
	isTag := isReleaseSemverTag(ref)
	return sourceSpec{kind: "github", name: repo, subdir: subdir, ref: ref, pinned: commitSHA.MatchString(ref) || isTag, pinnedTag: isTag}, true
}

// IsBareGitHubSource reports whether raw matches the canonical unprefixed GitHub owner/repo[/subdir][#ref] syntax.
func IsBareGitHubSource(raw string) bool {
	_, ok := parseGitHubShorthand(raw, false)
	return ok
}

func roundTripsGitHubSpec(candidate, repo, subdir, ref string) bool {
	parsed, err := parseSource(candidate)
	return err == nil &&
		parsed.kind == "github" &&
		parsed.tree == "" &&
		parsed.name == repo &&
		parsed.subdir == subdir &&
		parsed.ref == ref
}

func escapeGitHubTreePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func buildGitHubTreeURL(repo, subdir, ref string) string {
	escaped := escapeGitHubTreePath(ref)
	if subdir != "" {
		escaped += "/" + escapeGitHubTreePath(subdir)
	}
	return "https://github.com/" + repo + "/tree/" + escaped
}

func formatCanonicalGitHubSpecWithFallback(repo, subdir, ref, fallbackRaw string) string {
	out := repo
	if subdir != "" {
		out += "/" + subdir
	}
	if ref != "" {
		out += "#" + ref
	}
	if IsBareGitHubSource(out) && roundTripsGitHubSpec(out, repo, subdir, ref) {
		return out
	}
	prefixed := "github:" + out
	if roundTripsGitHubSpec(prefixed, repo, subdir, ref) {
		return prefixed
	}
	if fallbackRaw != "" {
		return fallbackRaw
	}
	if ref != "" {
		return buildGitHubTreeURL(repo, subdir, ref)
	}
	return prefixed
}

func formatCanonicalGitHubSpec(repo, subdir, ref string) string {
	return formatCanonicalGitHubSpecWithFallback(repo, subdir, ref, "")
}

func canonicalGitHubSpec(spec sourceSpec, raw string) string {
	if spec.kind != "github" || spec.tree != "" {
		return raw
	}
	return formatCanonicalGitHubSpecWithFallback(spec.name, spec.subdir, spec.ref, raw)
}

func parseSource(raw string) (sourceSpec, error) {
	invalid := func() (sourceSpec, error) {
		return sourceSpec{}, errors.ErrInvalidArgument.New("Use owner/repo[/subdir][#ref], github:owner/repo[/subdir][#ref], a GitHub repository URL, an http(s) URL, npm:name[@version|@tag], or an absolute server directory")
	}
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
		return invalid()
	}
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "~/") {
		return sourceSpec{kind: "local", name: raw}, nil
	}
	if value, ok := strings.CutPrefix(raw, "npm:"); ok {
		name, ref, explicit := strings.Cut(strings.TrimPrefix(value, "@"), "@")
		if strings.HasPrefix(value, "@") {
			name = "@" + name
		}
		if !npmName.MatchString(name) || len(name) > 214 {
			return invalid()
		}
		pinned := npmVersion.MatchString(ref)
		if explicit && !pinned && (!npmTag.MatchString(ref) || npmRange.MatchString(ref)) {
			return sourceSpec{}, errors.ErrInvalidArgument.New("npm requires an exact version or a dist-tag; semver ranges are not supported")
		}
		return sourceSpec{kind: "npm", name: name, ref: cmp.Or(ref, "latest"), pinned: pinned}, nil
	}
	if after, ok := strings.CutPrefix(raw, "github:"); ok {
		spec, valid := parseGitHubShorthand(after, true)
		if !valid {
			return invalid()
		}
		return spec, nil
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		parsed, err := url.Parse(raw)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
			return invalid()
		}
		if parsed.Scheme == "https" && parsed.Host == "github.com" && parsed.RawQuery == "" && parsed.Fragment == "" {
			trimmedPath := strings.TrimSuffix(strings.TrimPrefix(parsed.EscapedPath(), "/"), "/")
			parts := strings.SplitN(trimmedPath, "/", 5)
			if len(parts) == 2 || (len(parts) >= 4 && parts[2] == "tree") {
				repo := strings.Join(parts[:2], "/")
				var ref, subdir, tree string
				if len(parts) >= 4 {
					ref, err = url.PathUnescape(parts[3])
					if err != nil || ref == "" {
						return invalid()
					}
				}
				if len(parts) == 5 {
					subdir, err = url.PathUnescape(parts[4])
					if err != nil {
						return invalid()
					}
					if !commitSHA.MatchString(ref) && !isReleaseSemverTag(ref) && subdir != "" {
						if len(raw) > maxTreeURL {
							return invalid()
						}
						tree = parts[3] + "/" + parts[4]
					}
				}
				validSubdir := subdir == "" || validPath(subdir)
				owner, name, ok := strings.Cut(repo, "/")
				if !ok || !githubOwner.MatchString(owner) || !githubRepo.MatchString(name) || name == "." || name == ".." ||
					!validSubdir || ref != "" && !validGitHubRef(ref) {
					return invalid()
				}
				isTag := isReleaseSemverTag(ref)
				return sourceSpec{kind: "github", name: repo, subdir: subdir, ref: ref, tree: tree, pinned: commitSHA.MatchString(ref) || isTag, pinnedTag: isTag}, nil
			}
		}

		frag := parsed.Fragment
		hasFrag := strings.Contains(raw, "#")
		if hasFrag && frag == "" {
			return invalid()
		}
		baseURLCopy := *parsed
		baseURLCopy.Fragment = ""
		baseURLCopy.RawFragment = ""
		baseURLStr := baseURLCopy.String()

		ref := "latest"
		pinned := false
		if hasFrag {
			if strictSemverPattern.MatchString(frag) {
				ref = frag
				pinned = true
			} else if releaseChannelPattern.MatchString(frag) {
				ref = frag
			} else {
				return invalid()
			}
		}
		return sourceSpec{kind: "http", name: baseURLStr, ref: ref, pinned: pinned, explicitRef: hasFrag}, nil
	}
	if spec, ok := parseGitHubShorthand(raw, false); ok {
		return spec, nil
	}
	return invalid()
}

type sourceResolver struct {
	githubAPI, githubArchive, githubWeb, npmRegistry string
	githubAssetHosts                                 []string
	transport                                        http.RoundTripper
}

func (s sourceResolver) httpTransport() http.RoundTripper {
	if s.transport != nil {
		return s.transport
	}
	return newPluginHTTPTransport()
}

func (s sourceResolver) resolve(ctx context.Context, raw string) (model.PluginBundle, model.PluginSource, error) {
	return s.resolveWithOptionsSingle(ctx, raw, resolveOptions{})
}

func (s sourceResolver) resolveWithOptionsSingle(ctx context.Context, raw string, opts resolveOptions) (model.PluginBundle, model.PluginSource, error) {
	res, err := s.resolveWithOptions(ctx, raw, opts)
	if err != nil {
		return model.PluginBundle{}, model.PluginSource{}, err
	}
	if res.collection != nil {
		return model.PluginBundle{}, model.PluginSource{}, formatCollectionSourceError(res.collection)
	}
	return res.bundle, res.source, nil
}

func (s sourceResolver) resolveWithOptions(ctx context.Context, raw string, opts resolveOptions) (resolvedSource, error) {
	spec, err := parseSource(raw)
	if err != nil {
		return resolvedSource{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	out := resolvedSource{source: model.PluginSource{Spec: raw}}
	switch spec.kind {
	case "http":
		out.bundle, out.source.Revision, out.source.Integrity, out.ignored, err = s.httpSource(ctx, spec)
		if err == nil {
			err = ValidateRemoteVersion(out.bundle.Manifest.Version)
		}
	case "github":
		var ghRes resolvedSource
		ghRes, err = s.githubWithOptions(ctx, spec, raw, opts)
		if err == nil {
			canonical := cmp.Or(ghRes.source.Spec, canonicalGitHubSpec(spec, raw))
			ghRes.source.Spec = canonical
			if ghRes.collection != nil && ghRes.collection.Source.Spec == "" {
				ghRes.collection.Source.Spec = canonical
			}
			out = ghRes
		}
	case "npm":
		out.bundle, out.source.Revision, out.source.Integrity, out.ignored, err = s.npm(ctx, spec)
		if err == nil {
			err = ValidateRemoteVersion(out.bundle.Manifest.Version)
		}
	case "local":
		directory := spec.name
		if relative, ok := strings.CutPrefix(directory, "~/"); ok {
			home, homeErr := os.UserHomeDir()
			if homeErr != nil {
				return out, homeErr
			}
			directory = filepath.Join(home, relative)
		}
		out.bundle, out.ignored, err = ReadDirectoryWithStats(directory)
		if err != nil {
			err = errors.ErrInvalidArgument.Wrap(err, "Cannot read server package directory")
		} else {
			out.source.Revision = bundleDigest(out.bundle)
		}
	}
	return out, err
}

type sourceHTTPStatus int

func (status sourceHTTPStatus) Error() string {
	return fmt.Sprintf("Plugin source returned HTTP %d", status)
}

type conditionalResponse struct {
	data         []byte
	status       int
	etag         string
	lastModified string
}

func (s sourceResolver) fetchConditional(ctx context.Context, endpoint, address, accept string, limit int64, etag, lastModified string) (conditionalResponse, error) {
	var origin *url.URL
	if endpoint != "" {
		var err error
		origin, err = url.Parse(endpoint)
		if err != nil {
			return conditionalResponse{}, err
		}
	}
	allowed := func(target *url.URL) bool {
		if (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" || target.User != nil {
			return false
		}
		if origin != nil {
			return target.Scheme == origin.Scheme && target.Host == origin.Host
		}
		return true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil || !allowed(req.URL) {
		return conditionalResponse{}, errors.ErrInvalidArgument.New("Plugin source URL must be a valid http(s) URL without userinfo")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("Accept-Encoding", "identity")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}
	client := http.Client{
		Transport: s.httpTransport(),
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if !allowed(nextReq.URL) || len(via) > maxSourceRedirects {
				return http.ErrUseLastResponse
			}
			stripCrossHostRedirectCredentials(nextReq, via)
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return conditionalResponse{}, errors.ErrUnavailable.Wrap(err, "Cannot fetch plugin source")
	}
	defer resp.Body.Close()

	res := conditionalResponse{
		status:       resp.StatusCode,
		etag:         resp.Header.Get("ETag"),
		lastModified: resp.Header.Get("Last-Modified"),
	}
	if resp.StatusCode == http.StatusNotModified {
		return res, nil
	}
	if resp.StatusCode != http.StatusOK {
		status := sourceHTTPStatus(resp.StatusCode)
		return res, errors.ErrUnavailable.Wrap(status, status.Error())
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return res, errors.ErrUnavailable.Wrap(err, "Cannot read plugin source")
	}
	if int64(len(data)) > limit {
		return res, errors.ErrResourceExhausted.New("Plugin source download exceeds its size limit")
	}
	res.data = data
	return res, nil
}

func (s sourceResolver) getSource(ctx context.Context, endpoint, address, accept string, limit int64) ([]byte, error) {
	res, err := s.fetchConditional(ctx, endpoint, address, accept, limit, "", "")
	if err != nil {
		return nil, err
	}
	return res.data, nil
}

func (s sourceResolver) fetchReleaseManifestCandidate(ctx context.Context, address string) ([]byte, bool, error) {
	allowed := func(target *url.URL) bool {
		return (target.Scheme == "http" || target.Scheme == "https") && target.Host != "" && target.User == nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil || !allowed(req.URL) {
		return nil, false, errors.ErrInvalidArgument.New("Plugin source URL must be a valid http(s) URL without userinfo")
	}
	req.Header.Set("Accept", "application/json, application/gzip, application/zip, application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity")
	client := http.Client{
		Transport: s.httpTransport(),
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if !allowed(nextReq.URL) || len(via) > maxSourceRedirects {
				return http.ErrUseLastResponse
			}
			stripCrossHostRedirectCredentials(nextReq, via)
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, errors.ErrUnavailable.Wrap(err, "Cannot fetch plugin source")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		status := sourceHTTPStatus(resp.StatusCode)
		return nil, false, errors.ErrUnavailable.Wrap(status, status.Error())
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseManifest+1))
	if err != nil {
		return nil, false, errors.ErrUnavailable.Wrap(err, "Cannot read plugin source")
	}
	if int64(len(data)) > maxReleaseManifest {
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, true, nil
		}
		if !bytes.Contains(trimmed, []byte(`"schemaVersion"`)) || !bytes.Contains(trimmed, []byte(`"versions"`)) {
			return nil, true, nil
		}
		return nil, false, errors.ErrResourceExhausted.New("Plugin release manifest exceeds its size limit")
	}
	if !isReleaseManifestPayload(data) {
		return nil, true, nil
	}
	return data, false, nil
}

func isReleaseManifestPayload(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var probe struct {
		SchemaVersion jsontext.Value `json:"schemaVersion"`
		Versions      jsontext.Value `json:"versions"`
	}
	if json.Unmarshal(trimmed, &probe) != nil {
		return false
	}
	return len(probe.SchemaVersion) > 0 || len(probe.Versions) > 0
}

func (s sourceResolver) httpSource(ctx context.Context, spec sourceSpec) (model.PluginBundle, string, string, int, error) {
	var bundle model.PluginBundle
	data, err := s.getSource(ctx, "", spec.name, "application/json, application/gzip, application/zip, application/octet-stream", maxArchive)
	if err != nil {
		return bundle, "", "", 0, err
	}
	if isReleaseManifestPayload(data) {
		manifest, err := ParseReleaseManifestV1(data, spec.name)
		if err != nil {
			return bundle, "", "", 0, err
		}
		entry, err := manifest.selectVersion(spec.ref, spec.pinned, spec.explicitRef)
		if err != nil {
			return bundle, "", "", 0, err
		}
		archiveData, err := s.getSource(ctx, "", entry.Archive.URL, "application/gzip, application/zip, application/octet-stream", maxArchive)
		if err != nil {
			return bundle, "", "", 0, err
		}
		if !validIntegrity(archiveData, entry.Archive.Integrity) {
			return bundle, "", "", 0, errors.ErrInvalidArgument.New("Downloaded plugin archive does not match release manifest integrity")
		}
		bundle, ignored, err := unpackUniversalArchive(ctx, archiveData)
		if err != nil {
			return bundle, "", "", ignored, err
		}
		if bundle.Manifest.Name != manifest.Name {
			return bundle, "", "", ignored, errors.ErrConflict.Newf("Unpacked plugin.json name %q does not match release manifest name %q", bundle.Manifest.Name, manifest.Name)
		}
		if bundle.Manifest.Version != entry.Version {
			return bundle, "", "", ignored, errors.ErrConflict.Newf("Unpacked plugin.json version %q does not match release manifest version %q", bundle.Manifest.Version, entry.Version)
		}
		if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
			return bundle, "", "", ignored, err
		}
		return bundle, entry.Version, entry.Archive.Integrity, ignored, nil
	}
	if spec.explicitRef {
		return bundle, "", "", 0, errors.ErrInvalidArgument.New("Direct archive or bundle URL does not support #version or #channel fragments")
	}
	bundle, ignored, err := unpackUniversalArchive(ctx, data)
	if err != nil {
		return bundle, "", "", ignored, err
	}
	if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
		return bundle, "", "", ignored, err
	}
	return bundle, bundle.Manifest.Version, ComputeSRI256(data), ignored, nil
}

func (s sourceResolver) githubWithOptions(ctx context.Context, spec sourceSpec, raw string, opts resolveOptions) (resolvedSource, error) {
	if _, err := s.effectiveGitHubWeb(); err != nil {
		return resolvedSource{}, err
	}
	if spec.pinnedTag {
		return s.resolveGitHubTag(ctx, spec, spec.name, spec.ref, opts)
	}
	if spec.pinned {
		sha := strings.ToLower(spec.ref)
		return s.resolveGitHubCommitArchive(ctx, spec, spec.name, sha, spec.subdir, opts)
	}

	effRepo := spec.name
	ref, subdir := spec.ref, spec.subdir
	if ref == "" || ref == "latest" {
		tag, nextRepo, noPluginRel, err := s.detectGitHubLatestPluginRelease(ctx, spec.name)
		if err != nil {
			return resolvedSource{}, err
		}
		effRepo = nextRepo
		if !noPluginRel {
			return s.resolveGitHubTag(ctx, spec, effRepo, tag, opts)
		}
		if ref == "latest" {
			return resolvedSource{}, errors.ErrNotFound.New("No plugin release found for GitHub repository: " + spec.name)
		}
		if opts.disallowBranchFallback {
			return resolvedSource{}, errors.ErrNotFound.New("No plugin release found for GitHub repository; refusing to fall back to default branch: " + spec.name)
		}
		ref = ""
	}

	api := cmp.Or(s.githubAPI, githubAPI)
	repo := api + "/repos/" + effRepo
	if ref == "" {
		branch, err := s.fetchGitHubDefaultBranch(ctx, api, repo)
		if err != nil {
			return resolvedSource{}, err
		}
		ref = branch
	}
	sha, resolvedRef, resolvedSubdir, err := s.resolveGitHubRef(ctx, api, repo, spec.tree, ref, subdir)
	if err != nil {
		return resolvedSource{}, err
	}
	if spec.tree != "" && resolvedSubdir != "" && !validPath(resolvedSubdir) {
		return resolvedSource{}, errors.ErrInvalidArgument.New("Invalid package directory in GitHub tree URL")
	}
	wasTree := spec.tree != ""
	if spec.ref != "" && resolvedRef != "" {
		spec.ref = resolvedRef
	}
	res, err := s.resolveGitHubCommitArchive(ctx, spec, effRepo, strings.ToLower(sha), resolvedSubdir, opts)
	if err != nil {
		return resolvedSource{}, err
	}
	if wasTree {
		canonical := formatCanonicalGitHubSpecWithFallback(spec.name, resolvedSubdir, spec.ref, raw)
		res.source.Spec = canonical
		if res.collection != nil {
			res.collection.Source.Spec = canonical
		}
	}
	return res, nil
}

func (s sourceResolver) fetchGitHubDefaultBranch(ctx context.Context, api, repo string) (string, error) {
	var metadata struct {
		Branch string `json:"default_branch"`
	}
	data, err := s.getSource(ctx, api, repo, "application/vnd.github+json", 1<<20)
	if err != nil {
		return "", err
	}
	if json.Unmarshal(data, &metadata) != nil || metadata.Branch == "" {
		return "", errors.ErrInvalidArgument.New("GitHub returned no default branch")
	}
	return metadata.Branch, nil
}

func (s sourceResolver) resolveGitHubCommitArchive(ctx context.Context, spec sourceSpec, effRepo, sha, explicitSubdir string, opts resolveOptions) (resolvedSource, error) {
	archive := cmp.Or(s.githubArchive, githubArchive)
	data, err := s.getSource(ctx, archive, archive+"/"+effRepo+"/tar.gz/"+sha, "application/gzip", maxArchive)
	if err != nil {
		return resolvedSource{}, err
	}
	if explicitSubdir != "" {
		bundle, ignored, err := archiveBundle(ctx, data, true, explicitSubdir)
		if err != nil {
			return resolvedSource{}, err
		}
		if err := ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
			return resolvedSource{}, err
		}
		return resolvedSource{
			bundle:         bundle,
			source:         model.PluginSource{Revision: sha},
			explicitSubdir: explicitSubdir,
			resolvedFrom:   "source_archive",
			ignored:        ignored,
		}, nil
	}
	res, _, err := discoverAndExtractGitHubArchive(ctx, data, spec, effRepo, sha, "source_archive", opts)
	if err != nil {
		return resolvedSource{}, err
	}
	if res.collection != nil {
		return res, nil
	}
	if err := ValidateRemoteVersion(res.bundle.Manifest.Version); err != nil {
		return resolvedSource{}, err
	}
	return res, nil
}

func (s sourceResolver) resolveGitHubRef(ctx context.Context, api, repo, tree, ref, subdir string) (string, string, string, error) {
	commit := func(ref string) (string, error) {
		var metadata struct {
			SHA string `json:"sha"`
		}
		data, err := s.getSource(ctx, api, repo+"/commits/"+url.PathEscape(ref), "application/vnd.github+json", maxPackument)
		if err != nil {
			return "", err
		}
		if json.Unmarshal(data, &metadata) != nil || !commitSHA.MatchString(metadata.SHA) {
			return "", errors.ErrInvalidArgument.New("GitHub returned no commit SHA")
		}
		return metadata.SHA, nil
	}
	for prefix := tree; strings.Contains(prefix, "/"); {
		candidate, _ := url.PathUnescape(prefix)
		if validGitHubRef(candidate) {
			sha, err := commit(candidate)
			if err == nil {
				suffix, _ := url.PathUnescape(strings.TrimPrefix(tree[len(prefix):], "/"))
				return sha, candidate, suffix, nil
			}
			if !errors.Is(err, sourceHTTPStatus(http.StatusNotFound)) {
				return "", "", "", err
			}
		}
		prefix, _, _ = strings.CutLast(prefix, "/")
	}
	sha, err := commit(ref)
	return sha, ref, subdir, err
}

func (s sourceResolver) resolveGitHubHeadCommitConditional(ctx context.Context, spec sourceSpec, cachedBranch, etag, lastModified string) (sha, resolvedBranch, resolvedSubdir string, notModified bool, nextETag, nextLM string, err error) {
	api := cmp.Or(s.githubAPI, githubAPI)
	repo := api + "/repos/" + spec.name
	ref, subdir := spec.ref, spec.subdir
	if ref == "" {
		if cachedBranch != "" {
			ref = cachedBranch
		} else {
			branch, bErr := s.fetchGitHubDefaultBranch(ctx, api, repo)
			if bErr != nil {
				return "", "", "", false, "", "", bErr
			}
			ref = branch
		}
	}
	var resolvedTreeSHA string
	if spec.tree != "" {
		var rErr error
		resolvedTreeSHA, ref, subdir, rErr = s.resolveGitHubRef(ctx, api, repo, spec.tree, ref, subdir)
		if rErr != nil {
			return "", "", "", false, "", "", rErr
		}
		if subdir != "" && !validPath(subdir) {
			return "", "", "", false, "", "", errors.ErrInvalidArgument.New("Invalid package directory in GitHub tree URL")
		}
	}
	resolvedBranch = ref
	if subdir != "" {
		q := url.Values{"per_page": {"1"}, "sha": {ref}, "path": {subdir}}
		res, cErr := s.fetchConditional(ctx, api, repo+"/commits?"+q.Encode(), "application/vnd.github+json", maxPackument, etag, lastModified)
		if cErr == nil {
			if res.status == http.StatusNotModified {
				return "", resolvedBranch, subdir, true, cmp.Or(res.etag, etag), cmp.Or(res.lastModified, lastModified), nil
			}
			var commits []struct {
				SHA string `json:"sha"`
			}
			if json.Unmarshal(res.data, &commits) == nil && len(commits) > 0 && commitSHA.MatchString(commits[0].SHA) {
				return strings.ToLower(commits[0].SHA), resolvedBranch, subdir, false, res.etag, res.lastModified, nil
			}
		} else if !errors.Is(cErr, sourceHTTPStatus(http.StatusNotFound)) {
			return "", resolvedBranch, "", false, "", "", cErr
		}
	}
	if resolvedTreeSHA != "" {
		return strings.ToLower(resolvedTreeSHA), resolvedBranch, subdir, false, "", "", nil
	}
	res, cErr := s.fetchConditional(ctx, api, repo+"/commits/"+url.PathEscape(ref), "application/vnd.github+json", maxPackument, etag, lastModified)
	if cErr != nil {
		return "", resolvedBranch, "", false, "", "", cErr
	}
	if res.status == http.StatusNotModified {
		return "", resolvedBranch, subdir, true, cmp.Or(res.etag, etag), cmp.Or(res.lastModified, lastModified), nil
	}
	var metadata struct {
		SHA string `json:"sha"`
	}
	if json.Unmarshal(res.data, &metadata) != nil || !commitSHA.MatchString(metadata.SHA) {
		return "", resolvedBranch, "", false, "", "", errors.ErrInvalidArgument.New("GitHub returned no commit SHA")
	}
	return strings.ToLower(metadata.SHA), resolvedBranch, subdir, false, res.etag, res.lastModified, nil
}

func (s sourceResolver) npm(ctx context.Context, spec sourceSpec) (model.PluginBundle, string, string, int, error) {
	var bundle model.PluginBundle
	registry := cmp.Or(s.npmRegistry, npmRegistry)
	address := registry + "/" + url.PathEscape(spec.name)
	data, err := s.getSource(ctx, registry, address, "application/vnd.npm.install-v1+json", maxPackument)
	if err != nil {
		return bundle, "", "", 0, err
	}
	var metadata struct {
		Tags     map[string]string `json:"dist-tags"`
		Versions map[string]struct {
			Dist struct {
				Tarball   string `json:"tarball"`
				Integrity string `json:"integrity"`
			} `json:"dist"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return bundle, "", "", 0, errors.ErrInvalidArgument.Wrap(err, "Invalid npm registry metadata")
	}
	version := spec.ref
	if !spec.pinned {
		version = metadata.Tags[version]
	}
	entry, ok := metadata.Versions[version]
	if !ok || !npmVersion.MatchString(version) {
		return bundle, "", "", 0, errors.ErrNotFound.New("npm package version or dist-tag not found")
	}
	dist := entry.Dist
	data, err = s.getSource(ctx, registry, dist.Tarball, "application/octet-stream", maxArchive)
	if err != nil {
		return bundle, "", "", 0, err
	}
	if !validIntegrity(data, dist.Integrity) {
		return bundle, "", "", 0, errors.ErrInvalidArgument.New("npm tarball does not match dist.integrity")
	}
	bundle, ignored, err := archiveBundle(ctx, data, false, "")
	return bundle, version, dist.Integrity, ignored, err
}

func validIntegrity(data []byte, integrity string) bool {
	for _, algorithm := range []string{"sha512", "sha384", "sha256"} {
		var sum []byte
		for entry := range strings.FieldsSeq(integrity) {
			encoded, ok := strings.CutPrefix(entry, algorithm+"-")
			if !ok {
				continue
			}
			if sum == nil {
				switch algorithm {
				case "sha512":
					digest := sha512.Sum512(data)
					sum = digest[:]
				case "sha384":
					digest := sha512.Sum384(data)
					sum = digest[:]
				case "sha256":
					digest := sha256.Sum256(data)
					sum = digest[:]
				}
			}
			if encoded == base64.StdEncoding.EncodeToString(sum) {
				return true
			}
		}
		if sum != nil {
			return false
		}
	}
	return false
}

// unpackUniversalArchive detects .tar.gz, .zip, or .morning-plugin.json by magic bytes/content
// and safely unpacks flat or single-top-level-directory archives with maxArchiveFiles=2048 enforcement.
func unpackUniversalArchive(ctx context.Context, data []byte) (model.PluginBundle, int, error) {
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		return unpackFlexibleTarGz(ctx, data)
	}
	if len(data) >= 4 && data[0] == 'P' && data[1] == 'K' && (data[2] == 0x03 && data[3] == 0x04 || data[2] == 0x05 && data[3] == 0x06) {
		return unpackFlexibleZip(ctx, data)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var bundle model.PluginBundle
		if err := json.Unmarshal(trimmed, &bundle, json.RejectUnknownMembers(true)); err != nil {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.Wrap(err, "Invalid .morning-plugin.json bundle")
		}
		if bundle.Files == nil {
			bundle.Files = map[string][]byte{}
		}
		if len(bundle.Files)+1 > maxArchiveFiles {
			return model.PluginBundle{}, 0, errors.ErrResourceExhausted.Newf("Plugin archive exceeds %d file limit", maxArchiveFiles)
		}
		return bundle, 0, nil
	}
	return model.PluginBundle{}, 0, errors.ErrInvalidArgument.New("Unsupported plugin archive format; expected .tar.gz, .zip, or .morning-plugin.json")
}

func validateArchiveEntryPath(raw string) (string, error) {
	name := strings.TrimPrefix(raw, "./")
	name = strings.TrimSuffix(name, "/")
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00\r\n") || len(name) >= 2 && name[1] == ':' {
		return "", errors.ErrInvalidArgument.New("Unsafe plugin archive entry: " + raw)
	}
	return name, nil
}

func finalizeFlexibleFiles(rawFiles map[string][]byte, ignored int) (model.PluginBundle, int, error) {
	bundle := model.PluginBundle{Files: map[string][]byte{}}
	if len(rawFiles) == 0 {
		return bundle, ignored, errors.ErrInvalidArgument.New("Plugin archive is empty")
	}
	stripPrefix := ""
	if _, flatManifest := rawFiles["plugin.json"]; !flatManifest {
		commonTop := ""
		singleTop := true
		for name := range rawFiles {
			top, rest, nested := strings.Cut(name, "/")
			if !nested || rest == "" {
				singleTop = false
				break
			}
			if commonTop == "" {
				commonTop = top
			} else if commonTop != top {
				singleTop = false
				break
			}
		}
		if singleTop && commonTop != "" {
			if _, ok := rawFiles[commonTop+"/plugin.json"]; ok {
				stripPrefix = commonTop + "/"
			}
		}
	}
	var manifestBytes []byte
	var totalSize int64
	for fullPath, data := range rawFiles {
		rel := fullPath
		if stripPrefix != "" {
			var ok bool
			rel, ok = strings.CutPrefix(fullPath, stripPrefix)
			if !ok {
				continue
			}
		}
		if scan.IsIgnoredPackagePath(rel) {
			ignored++
			continue
		}
		if !validPath(rel) {
			return bundle, ignored, errors.ErrInvalidArgument.New("Invalid package file path: " + rel)
		}
		totalSize += int64(len(data))
		if totalSize > model.MaxPluginBundleBytes {
			return bundle, ignored, errors.ErrResourceExhausted.New("Package exceeds 32 MiB")
		}
		if rel == "plugin.json" {
			if manifestBytes != nil {
				return bundle, ignored, errors.ErrInvalidArgument.New("Duplicate plugin archive file: plugin.json")
			}
			manifestBytes = data
		} else {
			if _, dup := bundle.Files[rel]; dup {
				return bundle, ignored, errors.ErrInvalidArgument.New("Duplicate plugin archive file: " + rel)
			}
			bundle.Files[rel] = data
		}
	}
	if err := decodeManifest(manifestBytes, &bundle.Manifest); err != nil {
		return bundle, ignored, err
	}
	bundle.ManifestRaw = slices.Clone(manifestBytes)
	return bundle, ignored, nil
}

func unpackFlexibleTarGz(ctx context.Context, data []byte) (model.PluginBundle, int, error) {
	gzr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return model.PluginBundle{}, 0, errors.ErrInvalidArgument.Wrap(err, "Invalid gzip plugin archive")
	}
	defer gzr.Close()
	expanded := &io.LimitedReader{R: gzr, N: maxExpanded + 1}
	tr := tar.NewReader(expanded)
	rawFiles := map[string][]byte{}
	fileCount := 0
	for {
		if err := ctx.Err(); err != nil {
			return model.PluginBundle{}, 0, err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.Wrap(err, "Invalid or oversized plugin tar.gz archive")
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			if hdr.Name != "." && hdr.Name != "./" {
				if _, err := validateArchiveEntryPath(hdr.Name); err != nil {
					return model.PluginBundle{}, 0, err
				}
			}
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.New("Unsafe plugin archive entry: " + hdr.Name)
		}
		name, err := validateArchiveEntryPath(hdr.Name)
		if err != nil {
			return model.PluginBundle{}, 0, err
		}
		fileCount++
		if fileCount > maxArchiveFiles {
			return model.PluginBundle{}, 0, errors.ErrResourceExhausted.Newf("Plugin archive exceeds %d file limit", maxArchiveFiles)
		}
		if hdr.Size < 0 || hdr.Size > expanded.N || hdr.Size > model.MaxPluginBundleBytes {
			return model.PluginBundle{}, 0, errors.ErrResourceExhausted.New("Package exceeds 32 MiB or its archive size limit")
		}
		if _, dup := rawFiles[name]; dup {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.New("Duplicate plugin archive file: " + name)
		}
		buf := make([]byte, hdr.Size)
		if _, err := io.ReadFull(tr, buf); err != nil {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.Wrap(err, "Incomplete plugin archive file")
		}
		rawFiles[name] = buf
	}
	if _, err := io.Copy(io.Discard, expanded); err != nil || expanded.N == 0 {
		return model.PluginBundle{}, 0, errors.ErrResourceExhausted.New("Invalid or oversized gzip plugin archive")
	}
	return finalizeFlexibleFiles(rawFiles, 0)
}

func unpackFlexibleZip(ctx context.Context, data []byte) (model.PluginBundle, int, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return model.PluginBundle{}, 0, errors.ErrInvalidArgument.Wrap(err, "Invalid zip plugin archive")
	}
	rawFiles := map[string][]byte{}
	fileCount := 0
	var expandedTotal int64
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return model.PluginBundle{}, 0, err
		}
		if f.FileInfo().IsDir() {
			if f.Name != "." && f.Name != "./" {
				if _, err := validateArchiveEntryPath(f.Name); err != nil {
					return model.PluginBundle{}, 0, err
				}
			}
			continue
		}
		if f.Mode()&fs.ModeSymlink != 0 || !f.Mode().IsRegular() && f.Mode() != 0 {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.New("Unsafe plugin archive entry: " + f.Name)
		}
		name, err := validateArchiveEntryPath(f.Name)
		if err != nil {
			return model.PluginBundle{}, 0, err
		}
		if strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store" {
			continue
		}
		fileCount++
		if fileCount > maxArchiveFiles {
			return model.PluginBundle{}, 0, errors.ErrResourceExhausted.Newf("Plugin archive exceeds %d file limit", maxArchiveFiles)
		}
		if _, dup := rawFiles[name]; dup {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.New("Duplicate plugin archive file: " + name)
		}
		rc, err := f.Open()
		if err != nil {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.Wrap(err, "Cannot open zip entry")
		}
		remaining := maxExpanded - expandedTotal
		if remaining < 0 {
			rc.Close()
			return model.PluginBundle{}, 0, errors.ErrResourceExhausted.New("Plugin archive exceeds 128 MiB decompressed limit")
		}
		content, readErr := io.ReadAll(io.LimitReader(rc, remaining+1))
		closeErr := rc.Close()
		if readErr != nil || closeErr != nil {
			return model.PluginBundle{}, 0, errors.ErrInvalidArgument.Wrap(cmp.Or(readErr, closeErr), "Cannot read zip entry")
		}
		expandedTotal += int64(len(content))
		if expandedTotal > maxExpanded {
			return model.PluginBundle{}, 0, errors.ErrResourceExhausted.New("Plugin archive exceeds 128 MiB decompressed limit")
		}
		rawFiles[name] = content
	}
	return finalizeFlexibleFiles(rawFiles, 0)
}

func archiveBundle(ctx context.Context, data []byte, github bool, subdir string) (model.PluginBundle, int, error) {
	bundle := model.PluginBundle{Files: map[string][]byte{}}
	gzr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return bundle, 0, errors.ErrInvalidArgument.Wrap(err, "Invalid gzip plugin archive")
	}
	defer gzr.Close()
	expanded := &io.LimitedReader{R: gzr, N: maxExpanded + 1}
	archive := tar.NewReader(expanded)
	root := "package"
	if github {
		root = ""
	}
	var manifest []byte
	var size int64
	ignored := 0
	fileCount := 0
	for {
		if err := ctx.Err(); err != nil {
			return bundle, ignored, err
		}
		entry, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return bundle, ignored, errors.ErrInvalidArgument.Wrap(err, "Invalid or oversized plugin archive")
		}
		if entry.Typeflag == tar.TypeXGlobalHeader || entry.Typeflag == tar.TypeXHeader {
			continue
		}
		name := entry.Name
		if entry.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00\r\n") ||
			len(name) >= 2 && name[1] == ':' {
			return bundle, ignored, errors.ErrInvalidArgument.New("Unsafe plugin archive entry: " + name)
		}
		top, relPath, nested := strings.Cut(name, "/")
		if root == "" {
			root = top
		}
		if top != root || !nested && entry.Typeflag != tar.TypeDir {
			return bundle, ignored, errors.ErrInvalidArgument.New("Unexpected plugin archive root: " + top)
		}
		if entry.Typeflag == tar.TypeDir {
			continue
		}
		if subdir != "" {
			if relPath == subdir {
				return bundle, ignored, errors.ErrInvalidArgument.New("Package root must be a directory")
			}
			var selected bool
			relPath, selected = strings.CutPrefix(relPath, subdir+"/")
			if !selected {
				continue
			}
		}
		if entry.Typeflag != tar.TypeReg {
			return bundle, ignored, errors.ErrInvalidArgument.New("Unsafe plugin archive entry: " + name)
		}
		if scan.IsIgnoredPackagePath(relPath) {
			ignored++
			continue
		}
		if !validPath(relPath) {
			return bundle, ignored, errors.ErrInvalidArgument.New("Invalid package file path: " + relPath)
		}
		fileCount++
		if fileCount > maxArchiveFiles {
			return bundle, ignored, errors.ErrResourceExhausted.Newf("Plugin archive exceeds %d file limit", maxArchiveFiles)
		}
		size += entry.Size
		if entry.Size < 0 || size > model.MaxPluginBundleBytes || entry.Size > expanded.N {
			return bundle, ignored, errors.ErrResourceExhausted.New("Package exceeds 32 MiB or its archive size limit")
		}
		if _, duplicate := bundle.Files[relPath]; duplicate || relPath == "plugin.json" && manifest != nil {
			return bundle, ignored, errors.ErrInvalidArgument.New("Duplicate plugin archive file: " + relPath)
		}
		contents := make([]byte, entry.Size)
		if _, err := io.ReadFull(archive, contents); err != nil {
			return bundle, ignored, errors.ErrInvalidArgument.Wrap(err, "Incomplete plugin archive file")
		}
		if relPath == "plugin.json" {
			manifest = contents
		} else {
			bundle.Files[relPath] = contents
		}
	}
	if _, err := io.Copy(io.Discard, expanded); err != nil || expanded.N == 0 {
		return bundle, ignored, errors.ErrInvalidArgument.New("Invalid or oversized gzip plugin archive")
	}
	if err := decodeManifest(manifest, &bundle.Manifest); err != nil {
		return bundle, ignored, err
	}
	bundle.ManifestRaw = slices.Clone(manifest)
	return bundle, ignored, nil
}
