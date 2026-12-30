package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	maxPluginCatalogBytes  = 4 << 20
	pluginCatalogTimeout   = 15 * time.Second
	defaultCatalogCacheTTL = 5 * time.Minute
	maxCatalogAuthorRunes  = 256
)

const (
	defaultCatalogPrimaryURL  = "https://mornin.cc/plugins/catalog.json"
	defaultCatalogFallbackURL = "https://raw.githubusercontent.com/vibeidle/morning-plugins/dist/catalog.json"
)

// DefaultCatalogURLs returns the ordered official community plugin catalog URLs.
func DefaultCatalogURLs() []string {
	return []string{defaultCatalogPrimaryURL, defaultCatalogFallbackURL}
}

type catalogCacheEntry struct {
	sourceKey    string
	activeURL    string
	etag         string
	lastModified string
	catalog      model.PluginCatalog
	fetchedAt    time.Time
}

type fetchedCatalogHTTP struct {
	data         []byte
	notModified  bool
	etag         string
	lastModified string
}

type rawCatalogEntry struct {
	Name         string               `json:"name"`
	Repo         string               `json:"repo,omitempty"`
	Spec         string               `json:"spec"`
	Title        string               `json:"title,omitempty"`
	Titles       jsontext.Value       `json:"titles,omitempty"`
	Description  string               `json:"description,omitempty"`
	Descriptions jsontext.Value       `json:"descriptions,omitempty"`
	Icon         jsontext.Value       `json:"icon,omitempty"`
	Author       string               `json:"author,omitempty"`
	Official     bool                 `json:"official,omitempty"`
	Version      string               `json:"version,omitempty"`
	Category     string               `json:"category,omitempty"`
	Keywords     []string             `json:"keywords,omitempty"`
	UpdatedAt    string               `json:"updatedAt,omitempty"`
	Engines      *model.PluginEngines `json:"engines,omitempty"`
	Stars        int                  `json:"stars,omitempty"`
	Changelog    string               `json:"changelog,omitempty"`
}

type rawCatalogDocument struct {
	Version   int               `json:"version"`
	Generated string            `json:"generated,omitempty"`
	Plugins   []rawCatalogEntry `json:"plugins"`
}

func normalizeCatalogSpec(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n \t") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, ".") {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		parsed, err := parseSource(trimmed)
		if err != nil || (parsed.kind != "http" && parsed.kind != "github") {
			return "", false
		}
		if parsed.kind == "github" {
			canonical := canonicalGitHubSpec(parsed, trimmed)
			if strings.ContainsAny(canonical, " \t") {
				return trimmed, true
			}
			return canonical, true
		}
		return trimmed, true
	}
	if strings.Contains(lower, "://") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "npm:") {
		parsed, err := parseSource(trimmed)
		if err != nil || parsed.kind != "npm" {
			return "", false
		}
		return trimmed, true
	}
	parsed, err := parseSource(trimmed)
	if err != nil || parsed.kind != "github" {
		return "", false
	}
	return canonicalGitHubSpec(parsed, trimmed), true
}

func sanitizeCatalogText(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) || utf8.RuneCountInString(trimmed) > maxRunes {
		return ""
	}
	return trimmed
}

func sanitizeCatalogLocalizedMap(raw jsontext.Value) map[string]string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil
	}
	out := make(map[string]string, min(len(fields), maxLocalizedEntries))
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		key := strings.TrimSpace(k)
		if key == "" || strings.ContainsRune(key, 0) {
			continue
		}
		var val string
		if err := json.Unmarshal(fields[k], &val); err != nil {
			continue
		}
		cleanVal := sanitizeCatalogText(val, maxLocalizedTextRunes)
		if cleanVal == "" {
			continue
		}
		out[key] = cleanVal
		if len(out) >= maxLocalizedEntries {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeCatalogIcon(raw jsontext.Value) *model.PluginIcon {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var icon model.PluginIcon
	if err := json.Unmarshal(trimmed, &icon); err != nil {
		return nil
	}
	if err := validateIcon(&icon); err != nil {
		return nil
	}
	return icon.Normalized()
}

// ParsePluginCatalog validates and filters raw catalog JSON into a safe model.PluginCatalog.
// Entries with invalid names or non-github/non-npm specs (such as arbitrary URLs or local paths) are rejected.
// Malformed optional metadata fields such as icon or localized maps degrade gracefully without dropping the entry.
func ParsePluginCatalog(data []byte) (model.PluginCatalog, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return model.PluginCatalog{Version: 1, Plugins: []model.PluginCatalogEntry{}}, nil
	}
	var raw rawCatalogDocument
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return model.PluginCatalog{}, errors.ErrInvalidArgument.Wrap(err, "Invalid plugin catalog JSON")
	}
	if raw.Version != 1 {
		return model.PluginCatalog{}, errors.ErrInvalidArgument.New("Unsupported plugin catalog version; expected 1")
	}
	seen := make(map[string]bool, len(raw.Plugins))
	out := make([]model.PluginCatalogEntry, 0, len(raw.Plugins))
	for _, entry := range raw.Plugins {
		name := strings.TrimSpace(entry.Name)
		if !id.ValidPackageName(name) || strings.Contains(name, "/") || seen[name] {
			continue
		}
		normSpec, ok := normalizeCatalogSpec(entry.Spec)
		if !ok {
			continue
		}
		seen[name] = true
		stars := max(entry.Stars, 0)
		var keywords []string
		if len(entry.Keywords) > 0 {
			seenKw := make(map[string]bool, len(entry.Keywords))
			for _, kw := range entry.Keywords {
				trimmedKw := strings.TrimSpace(kw)
				if trimmedKw == "" || seenKw[trimmedKw] {
					continue
				}
				seenKw[trimmedKw] = true
				keywords = append(keywords, trimmedKw)
				if len(keywords) >= 10 {
					break
				}
			}
		}
		var engines *model.PluginEngines
		if entry.Engines != nil && strings.TrimSpace(entry.Engines.Morning) != "" {
			engines = &model.PluginEngines{Morning: strings.TrimSpace(entry.Engines.Morning)}
		}
		out = append(out, model.PluginCatalogEntry{
			Name:         name,
			Repo:         strings.TrimSpace(entry.Repo),
			Spec:         normSpec,
			Title:        sanitizeCatalogText(entry.Title, maxLocalizedTextRunes),
			Titles:       sanitizeCatalogLocalizedMap(entry.Titles),
			Description:  strings.TrimSpace(entry.Description),
			Descriptions: sanitizeCatalogLocalizedMap(entry.Descriptions),
			Icon:         sanitizeCatalogIcon(entry.Icon),
			Author:       sanitizeCatalogText(entry.Author, maxCatalogAuthorRunes),
			Official:     entry.Official,
			Version:      strings.TrimSpace(entry.Version),
			Category:     strings.ToLower(strings.TrimSpace(entry.Category)),
			Keywords:     keywords,
			UpdatedAt:    strings.TrimSpace(entry.UpdatedAt),
			Engines:      engines,
			Stars:        stars,
			Changelog:    strings.TrimSpace(entry.Changelog),
		})
	}
	return model.PluginCatalog{
		Version:   1,
		Generated: strings.TrimSpace(raw.Generated),
		Plugins:   out,
	}, nil
}

func clonePluginCatalog(cat model.PluginCatalog) model.PluginCatalog {
	cloned := model.PluginCatalog{
		Version:   cat.Version,
		Generated: cat.Generated,
		Disabled:  cat.Disabled,
		Plugins:   make([]model.PluginCatalogEntry, len(cat.Plugins)),
	}
	for i, entry := range cat.Plugins {
		c := entry
		c.Titles = maps.Clone(entry.Titles)
		c.Descriptions = maps.Clone(entry.Descriptions)
		c.Keywords = slices.Clone(entry.Keywords)
		if entry.Icon != nil {
			iconCopy := *entry.Icon
			c.Icon = &iconCopy
		}
		if entry.Engines != nil {
			engCopy := *entry.Engines
			c.Engines = &engCopy
		}
		cloned.Plugins[i] = c
	}
	return cloned
}

func isCatalogDisabled(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "off", "false", "0", "none", "disabled":
		return true
	default:
		return false
	}
}

// SetDefaultCatalogURLs configures the ordered fallback catalog URLs used when MORNING_PLUGIN_CATALOG is unset.
func (s *Service) SetDefaultCatalogURLs(urls []string) {
	cleaned := make([]string, 0, len(urls))
	for _, raw := range urls {
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	s.catalogMu.Lock()
	s.defaultCatalogURLs = cleaned
	s.catalogGen++
	s.catalogCache = nil
	s.catalogMu.Unlock()
}

// SetCatalogSource configures the community plugin catalog URL, local JSON path, or "off".
// Typically populated from MORNING_PLUGIN_CATALOG via conf.Config.PluginCatalog.
func (s *Service) SetCatalogSource(source string) {
	s.catalogMu.Lock()
	s.catalogSource = strings.TrimSpace(source)
	s.catalogGen++
	s.catalogCache = nil
	s.catalogMu.Unlock()
}

func (s *Service) catalogConfig() (string, []string, uint64) {
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()
	return s.catalogSource, slices.Clone(s.defaultCatalogURLs), s.catalogGen
}

func (s *Service) effectiveCatalogCacheTTL() time.Duration {
	if s.catalogCacheTTL > 0 {
		return s.catalogCacheTTL
	}
	return defaultCatalogCacheTTL
}

// ListCommunityCatalog fetches and validates the lightweight morning-plugin community directory.
// Controlled by conf.Config.PluginCatalog / MORNING_PLUGIN_CATALOG (set to "off" to disable without network access, or a custom URL / local JSON file).
func (s *Service) ListCommunityCatalog(ctx context.Context) (model.PluginCatalog, error) {
	if _, err := s.manager(ctx); err != nil {
		return model.PluginCatalog{}, err
	}
	source, defaults, gen := s.catalogConfig()
	if source != "" && isCatalogDisabled(source) {
		return model.PluginCatalog{Version: 1, Disabled: true, Plugins: []model.PluginCatalogEntry{}}, nil
	}
	if source == "" {
		if len(defaults) == 0 {
			return model.PluginCatalog{Version: 1, Plugins: []model.PluginCatalogEntry{}}, nil
		}
		return s.fetchCachedCatalogURLs(ctx, "default:"+strings.Join(defaults, "\x00"), defaults, gen, true)
	}
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		return s.fetchCachedCatalogURLs(ctx, "custom:"+source, []string{source}, gen, false)
	}
	path := source
	if trimmed, ok := strings.CutPrefix(source, "file://"); ok {
		path = trimmed
	}
	if !filepath.IsAbs(path) {
		return model.PluginCatalog{}, errors.ErrInvalidArgument.New("MORNING_PLUGIN_CATALOG must be an http(s) URL, absolute file path, or \"off\"")
	}
	data, err := readCatalogFile(path)
	if err != nil {
		return model.PluginCatalog{}, err
	}
	return ParsePluginCatalog(data)
}

func (s *Service) freshCachedCatalog(sourceKey string, gen uint64) (model.PluginCatalog, bool) {
	now := s.now()
	ttl := s.effectiveCatalogCacheTTL()
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()
	if s.catalogGen != gen || s.catalogCache == nil || s.catalogCache.sourceKey != sourceKey {
		return model.PluginCatalog{}, false
	}
	if now.Sub(s.catalogCache.fetchedAt) >= ttl {
		return model.PluginCatalog{}, false
	}
	return clonePluginCatalog(s.catalogCache.catalog), true
}

func (s *Service) fetchCachedCatalogURLs(ctx context.Context, sourceKey string, urls []string, gen uint64, rejectEmptyBody bool) (model.PluginCatalog, error) {
	if cached, ok := s.freshCachedCatalog(sourceKey, gen); ok {
		return cached, nil
	}
	if err := ctx.Err(); err != nil {
		return model.PluginCatalog{}, err
	}
	flightKey := fmt.Sprintf("%d:%s", gen, sourceKey)
	ch := s.catalogFlights.DoChan(flightKey, func() (any, error) {
		if cached, ok := s.freshCachedCatalog(sourceKey, gen); ok {
			return cached, nil
		}
		var prev *catalogCacheEntry
		s.catalogMu.Lock()
		if s.catalogGen == gen && s.catalogCache != nil && s.catalogCache.sourceKey == sourceKey {
			copied := *s.catalogCache
			prev = &copied
		}
		s.catalogMu.Unlock()

		flightCtx := context.WithoutCancel(ctx)
		var lastErr error
		for _, candidateURL := range urls {
			etag := ""
			lastMod := ""
			if prev != nil && prev.activeURL == candidateURL {
				etag = prev.etag
				lastMod = prev.lastModified
			}
			fetched, err := fetchCatalogHTTPConditional(flightCtx, candidateURL, etag, lastMod)
			if err != nil {
				lastErr = err
				continue
			}
			if fetched.notModified {
				if prev == nil || prev.activeURL != candidateURL {
					lastErr = errors.ErrUnavailable.New("Community plugin catalog returned HTTP 304 without cached entry")
					continue
				}
				updated := &catalogCacheEntry{
					sourceKey:    sourceKey,
					activeURL:    candidateURL,
					etag:         cmp.Or(fetched.etag, prev.etag),
					lastModified: cmp.Or(fetched.lastModified, prev.lastModified),
					catalog:      prev.catalog,
					fetchedAt:    s.now(),
				}
				s.catalogMu.Lock()
				if s.catalogGen == gen {
					s.catalogCache = updated
				}
				s.catalogMu.Unlock()
				return prev.catalog, nil
			}
			if rejectEmptyBody && len(bytes.TrimSpace(fetched.data)) == 0 {
				lastErr = errors.ErrUnavailable.New("Community plugin catalog returned empty response body")
				continue
			}
			parsed, err := ParsePluginCatalog(fetched.data)
			if err != nil {
				lastErr = err
				continue
			}
			entry := &catalogCacheEntry{
				sourceKey:    sourceKey,
				activeURL:    candidateURL,
				etag:         fetched.etag,
				lastModified: fetched.lastModified,
				catalog:      parsed,
				fetchedAt:    s.now(),
			}
			s.catalogMu.Lock()
			if s.catalogGen == gen {
				s.catalogCache = entry
			}
			s.catalogMu.Unlock()
			return parsed, nil
		}
		return nil, lastErr
	})

	select {
	case <-ctx.Done():
		return model.PluginCatalog{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return model.PluginCatalog{}, res.Err
		}
		return clonePluginCatalog(res.Val.(model.PluginCatalog)), nil
	}
}

func readCatalogFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.ErrUnavailable.Wrap(err, "Cannot read plugin catalog file")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPluginCatalogBytes+1))
	if err != nil {
		return nil, errors.ErrUnavailable.Wrap(err, "Cannot read plugin catalog file")
	}
	if int64(len(data)) > maxPluginCatalogBytes {
		return nil, errors.ErrResourceExhausted.New("Plugin catalog exceeds size limit")
	}
	return data, nil
}

func fetchCatalogHTTP(ctx context.Context, rawURL string) ([]byte, error) {
	res, err := fetchCatalogHTTPConditional(ctx, rawURL, "", "")
	if err != nil {
		return nil, err
	}
	return res.data, nil
}

func fetchCatalogHTTPConditional(ctx context.Context, rawURL, etag, lastModified string) (fetchedCatalogHTTP, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return fetchedCatalogHTTP{}, errors.ErrInvalidArgument.New("Invalid MORNING_PLUGIN_CATALOG URL")
	}
	reqCtx, cancel := context.WithTimeout(ctx, pluginCatalogTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fetchedCatalogHTTP{}, errors.ErrInvalidArgument.Wrap(err, "Invalid catalog request")
	}
	req.Header.Set("Accept", "application/json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}
	client := http.Client{
		Transport: newPluginHTTPTransport(),
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 5 || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.User != nil {
				return http.ErrUseLastResponse
			}
			stripCrossHostRedirectCredentials(r, via)
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return fetchedCatalogHTTP{}, errors.ErrUnavailable.Wrap(err, "Cannot fetch community plugin catalog")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && (etag != "" || lastModified != "") {
		return fetchedCatalogHTTP{
			notModified:  true,
			etag:         strings.TrimSpace(resp.Header.Get("ETag")),
			lastModified: strings.TrimSpace(resp.Header.Get("Last-Modified")),
		}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return fetchedCatalogHTTP{}, errors.ErrUnavailable.Newf("Community plugin catalog returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPluginCatalogBytes+1))
	if err != nil {
		return fetchedCatalogHTTP{}, errors.ErrUnavailable.Wrap(err, "Cannot read community plugin catalog")
	}
	if int64(len(data)) > maxPluginCatalogBytes {
		return fetchedCatalogHTTP{}, errors.ErrResourceExhausted.New("Community plugin catalog exceeds size limit")
	}
	return fetchedCatalogHTTP{
		data:         data,
		etag:         strings.TrimSpace(resp.Header.Get("ETag")),
		lastModified: strings.TrimSpace(resp.Header.Get("Last-Modified")),
	}, nil
}
