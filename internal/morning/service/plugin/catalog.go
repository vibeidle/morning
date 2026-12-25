package plugin

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	maxPluginCatalogBytes = 4 << 20
	pluginCatalogTimeout  = 15 * time.Second
)

type rawCatalogDocument struct {
	Version   int                        `json:"version"`
	Generated string                     `json:"generated,omitempty"`
	Plugins   []model.PluginCatalogEntry `json:"plugins"`
}

func normalizeCatalogSpec(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n \t") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "~/") {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		parsed, err := parseSource(trimmed)
		if err != nil || (parsed.kind != "http" && parsed.kind != "github") {
			return "", false
		}
		return trimmed, true
	}
	if strings.Contains(lower, "://") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "github:") {
		parsed, err := parseSource(trimmed)
		if err != nil || parsed.kind != "github" {
			return "", false
		}
		return trimmed, true
	}
	candidate := trimmed
	if !strings.HasPrefix(trimmed, "npm:") {
		if strings.Contains(trimmed, ":") {
			return "", false
		}
		candidate = "npm:" + trimmed
	}
	parsed, err := parseSource(candidate)
	if err != nil || parsed.kind != "npm" {
		return "", false
	}
	return candidate, true
}

// ParsePluginCatalog validates and filters raw catalog JSON into a safe model.PluginCatalog.
// Entries with invalid names or non-github/non-npm specs (such as arbitrary URLs or local paths) are rejected.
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
			Name:        name,
			Repo:        strings.TrimSpace(entry.Repo),
			Spec:        normSpec,
			Description: strings.TrimSpace(entry.Description),
			Version:     strings.TrimSpace(entry.Version),
			Category:    strings.TrimSpace(entry.Category),
			Keywords:    keywords,
			UpdatedAt:   strings.TrimSpace(entry.UpdatedAt),
			Engines:     engines,
			Stars:       stars,
			Changelog:   strings.TrimSpace(entry.Changelog),
		})
	}
	return model.PluginCatalog{
		Version:   1,
		Generated: strings.TrimSpace(raw.Generated),
		Plugins:   out,
	}, nil
}

func isCatalogDisabled(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "off", "false", "0", "none", "disabled":
		return true
	default:
		return false
	}
}

// SetCatalogSource configures the community plugin catalog URL, local JSON path, or "off".
// Typically populated from MORNING_PLUGIN_CATALOG via conf.Config.PluginCatalog.
func (s *Service) SetCatalogSource(source string) {
	s.mu.Lock()
	s.catalogSource = strings.TrimSpace(source)
	s.mu.Unlock()
}

func (s *Service) configuredCatalogSource() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.catalogSource
}

// ListCommunityCatalog fetches and validates the lightweight morning-plugin community directory.
// Controlled by conf.Config.PluginCatalog / MORNING_PLUGIN_CATALOG (set to "off" to disable without network access, or a custom URL / local JSON file).
func (s *Service) ListCommunityCatalog(ctx context.Context) (model.PluginCatalog, error) {
	if _, err := s.manager(ctx); err != nil {
		return model.PluginCatalog{}, err
	}
	source := s.configuredCatalogSource()
	if source != "" && isCatalogDisabled(source) {
		return model.PluginCatalog{Version: 1, Disabled: true, Plugins: []model.PluginCatalogEntry{}}, nil
	}
	if source == "" {
		return model.PluginCatalog{Version: 1, Plugins: []model.PluginCatalogEntry{}}, nil
	}
	var data []byte
	var err error
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		data, err = fetchCatalogHTTP(ctx, source)
	} else {
		path := source
		if trimmed, ok := strings.CutPrefix(source, "file://"); ok {
			path = trimmed
		}
		if !filepath.IsAbs(path) {
			return model.PluginCatalog{}, errors.ErrInvalidArgument.New("MORNING_PLUGIN_CATALOG must be an http(s) URL, absolute file path, or \"off\"")
		}
		data, err = readCatalogFile(path)
	}
	if err != nil {
		return model.PluginCatalog{}, err
	}
	return ParsePluginCatalog(data)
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
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid MORNING_PLUGIN_CATALOG URL")
	}
	reqCtx, cancel := context.WithTimeout(ctx, pluginCatalogTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid catalog request")
	}
	req.Header.Set("Accept", "application/json")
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
		return nil, errors.ErrUnavailable.Wrap(err, "Cannot fetch community plugin catalog")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.ErrUnavailable.Newf("Community plugin catalog returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPluginCatalogBytes+1))
	if err != nil {
		return nil, errors.ErrUnavailable.Wrap(err, "Cannot read community plugin catalog")
	}
	if int64(len(data)) > maxPluginCatalogBytes {
		return nil, errors.ErrResourceExhausted.New("Community plugin catalog exceeds size limit")
	}
	return data, nil
}
