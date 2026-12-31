package plugin

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	maxPluginReadMatches = 200
	maxPluginReadLines   = 1000
)

var slugNonAlnumPattern = regexp.MustCompile(`[^a-z0-9]+`)

var forbiddenManifestPatchKeys = map[string]bool{
	"name":                       true,
	"origin":                     true,
	"approvedBy":                 true,
	"approved_by":                true,
	"forkedFrom":                 true,
	"forked_from_json":           true,
	"approvedCapabilities":       true,
	"approved_capabilities_json": true,
	"acceptedMounts":             true,
	"accepted_mounts_json":       true,
	"pinnedPages":                true,
	"pinned_pages_json":          true,
	"secretKeys":                 true,
	"secret_keys_json":           true,
	"autoUpdatePolicy":           true,
	"auto_update_policy":         true,
	"visibilityOverride":         true,
	"visibility_override":        true,
	"builtin":                    true,
	"source":                     true,
	"devDirectory":               true,
	"dev_directory":              true,
	"enabled":                    true,
	"epoch":                      true,
	"digest":                     true,
	"poolNodeID":                 true,
	"pool_node_id":               true,
}

// PluginReadInput specifies parameters for plugin.read.
type PluginReadInput struct {
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
	StartLine int    `json:"startLine,omitempty"`
	EndLine   int    `json:"endLine,omitempty"`
	Search    string `json:"search,omitempty"`
}

// PluginReadFileEntry summarizes one non-ignored file in a package.
type PluginReadFileEntry struct {
	Path  string `json:"path"`
	Lines int    `json:"lines"`
	Bytes int    `json:"bytes"`
}

// PluginReadFileSlice returns a numbered line range from one package file.
type PluginReadFileSlice struct {
	Path       string `json:"path"`
	StartLine  int    `json:"startLine"`
	EndLine    int    `json:"endLine"`
	TotalLines int    `json:"totalLines"`
	Content    string `json:"content"`
}

// PluginReadSearchMatch identifies one matched line inside a package.
type PluginReadSearchMatch struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// PluginReadResult is returned by plugin.read.
type PluginReadResult struct {
	Name            string                  `json:"name"`
	Origin          string                  `json:"origin"`
	Digest          string                  `json:"digest"`
	UIDigest        string                  `json:"uiDigest,omitempty"`
	NeedsConfig     bool                    `json:"needsConfig"`
	MissingConfig   []string                `json:"missingConfig,omitempty"`
	CanUndo         bool                    `json:"canUndo,omitempty"`
	Manifest        model.PluginManifest    `json:"manifest"`
	EffectiveConfig jsontext.Value          `json:"effectiveConfig,omitempty"`
	Files           []PluginReadFileEntry   `json:"files"`
	File            *PluginReadFileSlice    `json:"file,omitempty"`
	Matches         []PluginReadSearchMatch `json:"matches,omitempty"`
}

// PluginCreateInput specifies parameters for plugin.create (v6 schema).
type PluginCreateInput struct {
	Name              string                        `json:"name,omitempty"`
	Version           string                        `json:"version,omitempty"`
	Title             string                        `json:"title"`
	Description       string                        `json:"description,omitempty"`
	Icon              *model.PluginIcon             `json:"icon,omitempty"`
	Author            string                        `json:"author,omitempty"`
	Homepage          string                        `json:"homepage,omitempty"`
	Repository        string                        `json:"repository,omitempty"`
	License           string                        `json:"license,omitempty"`
	Keywords          []string                      `json:"keywords,omitempty"`
	Docs              []string                      `json:"docs,omitempty"`
	Permissions       []string                      `json:"permissions,omitempty"`
	Visibility        string                        `json:"visibility,omitempty"`
	Tools             map[string]model.PluginTool   `json:"tools,omitempty"`
	Skills            []model.PluginSkill           `json:"skills,omitempty"`
	Hooks             map[string]model.PluginHook   `json:"hooks,omitempty"`
	Automation        *model.PluginAutomationBundle `json:"automation,omitempty"`
	UI                *model.PluginUI               `json:"ui,omitempty"`
	Files             map[string]string             `json:"files"`
	Templates         []string                      `json:"templates,omitempty"`
	ConfigSchema      jsontext.Value                `json:"configSchema,omitempty"`
	Config            jsontext.Value                `json:"config,omitempty"`
	InitialReadTables []string                      `json:"initialReadTables,omitempty"`
}

// PluginCreateResult is returned by plugin.create.
type PluginCreateResult struct {
	Package     string         `json:"package"`
	Epoch       string         `json:"epoch,omitempty"`
	Title       string         `json:"title,omitempty"`
	Origin      string         `json:"origin"`
	Digest      string         `json:"digest"`
	UIDigest    string         `json:"uiDigest,omitempty"`
	PageID      string         `json:"pageID,omitempty"`
	PageURL     string         `json:"pageURL,omitempty"`
	DirPath     string         `json:"dirPath"`
	NeedsConfig bool           `json:"needsConfig"`
	Findings    []scan.Finding `json:"findings,omitempty"`
}

// PluginEditOp represents one atomic mutation in plugin.edit.
type PluginEditOp struct {
	Op      string         `json:"op"`
	Path    string         `json:"path,omitempty"`
	OldText string         `json:"oldText,omitempty"`
	NewText string         `json:"newText,omitempty"`
	Content string         `json:"content,omitempty"`
	Patch   jsontext.Value `json:"patch,omitempty"`
}

// PluginEditInput specifies parameters for plugin.edit.
type PluginEditInput struct {
	Name          string         `json:"name"`
	IfMatchDigest string         `json:"ifMatchDigest"`
	Summary       string         `json:"summary,omitempty"`
	Ops           []PluginEditOp `json:"ops"`
}

// PluginEditResult is returned by plugin.edit.
type PluginEditResult struct {
	Name             string                         `json:"name"`
	Title            string                         `json:"title,omitempty"`
	PageID           string                         `json:"pageID,omitempty"`
	PageURL          string                         `json:"pageURL,omitempty"`
	Digest           string                         `json:"digest"`
	UIDigest         string                         `json:"uiDigest,omitempty"`
	CSSOnly          bool                           `json:"cssOnly,omitempty"`
	ChangedFiles     []string                       `json:"changedFiles,omitempty"`
	TableSchemaDrift []model.PluginTableSchemaDrift `json:"tableSchemaDrift,omitempty"`
	NeedsConfig      bool                           `json:"needsConfig"`
	Findings         []scan.Finding                 `json:"findings,omitempty"`
}

func primaryStandalonePage(pkgName string, m model.PluginManifest) (string, string) {
	if m.UI == nil || len(m.UI.Pages) == 0 {
		return "", ""
	}
	chosen := m.UI.Pages[0]
	for _, p := range m.UI.Pages {
		if p.Replaces == "" {
			chosen = p
			break
		}
	}
	return chosen.ID, fmt.Sprintf("/plugins/%s/%s", pkgName, chosen.ID)
}

func (s *Service) acquirePackageLock(ctx context.Context, name string) (func(), error) {
	s.mu.Lock()
	if s.packageLocks == nil {
		s.packageLocks = map[string]chan struct{}{}
	}
	ch := s.packageLocks[name]
	if ch == nil {
		ch = make(chan struct{}, 1)
		s.packageLocks[name] = ch
	}
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Service) validateViewBundle(ctx context.Context, b model.PluginBundle) (uiPackageSnapshot, map[string]*pluginview.PreparedDocument, error) {
	if !b.Manifest.UI.HasViews() {
		return uiPackageSnapshot{}, nil, nil
	}
	snap, err := uiSnapshot(b)
	if err != nil {
		return uiPackageSnapshot{}, nil, err
	}
	buildFn := s.viewBundleFn
	if buildFn == nil {
		buildFn = pluginview.BundleWeb
	}
	docs := make(map[string]*pluginview.PreparedDocument)
	for _, page := range b.Manifest.UI.Pages {
		if page.Entry == "" {
			continue
		}
		doc, err := buildFn(ctx, pluginview.Snapshot{Entry: page.Entry, Files: snap.files})
		if err != nil {
			return uiPackageSnapshot{}, nil, errors.ErrInvalidArgument.Wrap(err, "Cannot build page view "+page.ID)
		}
		docs[page.ID] = doc
	}
	for _, panel := range b.Manifest.UI.Panels {
		if panel.Entry == "" {
			continue
		}
		doc, err := buildFn(ctx, pluginview.Snapshot{Entry: panel.Entry, Files: snap.files})
		if err != nil {
			return uiPackageSnapshot{}, nil, errors.ErrInvalidArgument.Wrap(err, "Cannot build panel view "+panel.ID)
		}
		docs[panel.ID] = doc
	}
	return snap, docs, nil
}

func (s *Service) isPureUIChange(ctx context.Context, oldBundle, newBundle model.PluginBundle) (bool, bool) {
	if oldBundle.Manifest.HasPermission(model.PluginPermExec) || newBundle.Manifest.HasPermission(model.PluginPermExec) {
		return false, false
	}
	oldSig, oldErr := nonUIManifestSignature(oldBundle.Manifest)
	newSig, newErr := nonUIManifestSignature(newBundle.Manifest)
	if oldErr != nil || newErr != nil || !bytes.Equal(oldSig, newSig) {
		return false, false
	}
	oldDeps, err := backendDependencyFiles(ctx, oldBundle)
	if err != nil {
		return false, false
	}
	newDeps, err := backendDependencyFiles(ctx, newBundle)
	if err != nil {
		return false, false
	}
	combinedDeps := make(map[string]bool, len(oldDeps)+len(newDeps))
	for k := range oldDeps {
		combinedDeps[k] = true
	}
	for k := range newDeps {
		combinedDeps[k] = true
	}
	uiFiles := uiOnlyFilesSet(newBundle, combinedDeps)
	for k := range uiOnlyFilesSet(oldBundle, combinedDeps) {
		uiFiles[k] = true
	}
	changed := map[string]bool{}
	for p, data := range newBundle.Files {
		if prev, ok := oldBundle.Files[p]; !ok || !bytes.Equal(prev, data) {
			changed[p] = true
		}
	}
	for p := range oldBundle.Files {
		if _, ok := newBundle.Files[p]; !ok {
			changed[p] = true
		}
	}
	for p := range changed {
		if combinedDeps[p] || !uiFiles[p] {
			return false, false
		}
	}
	oldManifestBytes, _ := marshalManifestForDisk(oldBundle.Manifest)
	newManifestBytes, _ := marshalManifestForDisk(newBundle.Manifest)
	cssOnly := bytes.Equal(oldManifestBytes, newManifestBytes) && len(changed) > 0
	if cssOnly {
		for p := range changed {
			if strings.ToLower(path.Ext(p)) != ".css" {
				cssOnly = false
				break
			}
		}
	}
	return true, cssOnly
}

func slugifyPluginTitle(title string) string {
	trimmed := strings.TrimSpace(title)
	lower := strings.ToLower(trimmed)
	slug := slugNonAlnumPattern.ReplaceAllString(lower, "-")
	slug = strings.Trim(slug, "-")
	if len(slug) > 48 {
		slug = strings.TrimRight(slug[:48], "-")
	}
	if slug == "" || !id.ValidPackageName(slug) || model.ReservedPackageNamespace(slug) {
		sum := sha256.Sum256([]byte(trimmed))
		slug = "app-" + hex.EncodeToString(sum[:])[:12]
	}
	return slug
}

func mergedSensitiveKeys(row model.PluginPackage, diskSchema jsontext.Value) map[string]bool {
	keys := decodeSecretKeys(row.SecretKeysJSON)
	if persisted, err := row.Manifest.Decode[model.PluginManifest](); err == nil {
		for k := range sensitiveConfigKeys(persisted.ConfigSchema) {
			keys[k] = true
		}
	}
	for k := range sensitiveConfigKeys(diskSchema) {
		keys[k] = true
	}
	return keys
}

func scrubManifestSecrets(m model.PluginManifest, sensitive map[string]bool) model.PluginManifest {
	if len(sensitive) == 0 {
		return m
	}
	out := m
	if len(bytes.TrimSpace(out.Config)) > 0 {
		if cfgMap, err := decodeConfigObject(out.Config); err == nil {
			changed := false
			for k := range sensitive {
				if _, ok := cfgMap[k]; ok {
					delete(cfgMap, k)
					changed = true
				}
			}
			if changed {
				if len(cfgMap) == 0 {
					out.Config = nil
				} else if encoded, encErr := marshalConfigMap(cfgMap); encErr == nil {
					out.Config = encoded
				}
			}
		}
	}
	if len(bytes.TrimSpace(out.ConfigSchema)) > 0 {
		var schemaDoc map[string]any
		if json.Unmarshal(out.ConfigSchema, &schemaDoc) == nil {
			if props, ok := schemaDoc["properties"].(map[string]any); ok {
				changed := false
				for k := range sensitive {
					if propMap, ok := props[k].(map[string]any); ok {
						if _, hasDef := propMap["default"]; hasDef {
							delete(propMap, "default")
							changed = true
						}
					}
				}
				if changed {
					if encoded, encErr := json.Marshal(schemaDoc, json.Deterministic(true)); encErr == nil {
						out.ConfigSchema = jsontext.Value(encoded)
					}
				}
			}
		}
	}
	return out
}

func scrubUserConfigMap(raw sqltype.JSON, dropKeys map[string]bool) sqltype.JSON {
	if len(bytes.TrimSpace(raw.Bytes())) == 0 || len(dropKeys) == 0 {
		return raw
	}
	overrides, err := decodeConfigObject(raw.Bytes())
	if err != nil || len(overrides) == 0 {
		return raw
	}
	changed := false
	for k := range dropKeys {
		if _, ok := overrides[k]; ok {
			delete(overrides, k)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	if len(overrides) == 0 {
		return sqltype.JSON{}
	}
	encoded, err := marshalConfigMap(overrides)
	if err != nil {
		return sqltype.JSON{}
	}
	parsed, err := sqltype.ParseJSON(encoded)
	if err != nil {
		return sqltype.JSON{}
	}
	return parsed
}

func buildForkCandidate(srcRow model.PluginPackage, srcBundle model.PluginBundle, newName string) (model.PluginBundle, sqltype.JSON) {
	sensitive := mergedSensitiveKeys(srcRow, srcBundle.Manifest.ConfigSchema)
	forkedFiles := make(map[string][]byte, len(srcBundle.Files))
	for p, data := range srcBundle.Files {
		if !scan.IsIgnoredPackagePath(p) {
			forkedFiles[p] = slices.Clone(data)
		}
	}
	forkedManifest := scrubManifestSecrets(srcBundle.Manifest, sensitive)
	forkedManifest.Name = newName
	forkedManifest.Version = "0.1.0-local"
	forkedBundle := model.PluginBundle{Manifest: forkedManifest, Files: forkedFiles}

	dropKeys := maps.Clone(sensitive)
	if dropKeys == nil {
		dropKeys = map[string]bool{}
	}
	if persisted, err := srcRow.Manifest.Decode[model.PluginManifest](); err == nil {
		if specs, sErr := parseConfigBindingSpecs(persisted.ConfigSchema); sErr == nil {
			for k := range specs {
				dropKeys[k] = true
			}
		}
	}
	if specs, sErr := parseConfigBindingSpecs(forkedManifest.ConfigSchema); sErr == nil {
		for k := range specs {
			dropKeys[k] = true
		}
	}
	sanitizedUserConfig := scrubUserConfigMap(srcRow.UserConfig, dropKeys)
	return forkedBundle, sanitizedUserConfig
}

func countTextLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	n := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}

func formatNumberedLines(data []byte, startLine, endLine int) (string, int, int, int) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	total := len(lines)
	if total == 0 {
		return "", 1, 0, 0
	}
	if startLine <= 0 {
		startLine = 1
	}
	if startLine > total {
		startLine = total
	}
	if endLine <= 0 || endLine > total {
		endLine = min(total, startLine+maxPluginReadLines-1)
	}
	if endLine < startLine {
		endLine = startLine
	}
	if endLine-startLine+1 > maxPluginReadLines {
		endLine = startLine + maxPluginReadLines - 1
	}
	var buf strings.Builder
	for i := startLine; i <= endLine; i++ {
		if i > startLine {
			buf.WriteByte('\n')
		}
		fmt.Fprintf(&buf, "%d: %s", i, lines[i-1])
	}
	return buf.String(), startLine, endLine, total
}

func (s *Service) resolveInitialReadTables(ctx context.Context, rawTables []string, baseSchema jsontext.Value) (jsontext.Value, map[string]jsontext.Value, error) {
	if len(rawTables) == 0 {
		return baseSchema, nil, nil
	}
	type resolvedTable struct {
		nodeID base.WorkspaceNodeID
		title  string
	}
	resolved := make([]resolvedTable, 0, len(rawTables))
	err := s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		for _, item := range rawTables {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				return errors.ErrInvalidArgument.New("initialReadTables entry must be non-empty")
			}
			var target model.WorkspaceTarget
			if strings.HasPrefix(trimmed, "/") {
				target = model.WorkspaceTarget{Path: trimmed}
			} else {
				nodeID := base.WorkspaceNodeID(trimmed)
				if nodeID.Validate() != nil {
					return errors.ErrInvalidArgument.New("Invalid initialReadTables entry: " + trimmed)
				}
				target = model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: nodeID}}
			}
			node, err := tx.Node(target)
			if err != nil {
				return errors.ErrInvalidArgument.Wrap(missingTarget(err), "initialReadTables table not found: "+trimmed)
			}
			if node.Kind != "table" {
				return errors.ErrInvalidArgument.New("initialReadTables target is not a table: " + trimmed)
			}
			title := node.Name
			if defRow, defErr := tx.Definition(node.ID); defErr == nil {
				if def, dErr := defRow.Definition.Decode[model.TableDefinition](); dErr == nil && def.Name != "" {
					title = def.Name
				}
			}
			resolved = append(resolved, resolvedTable{nodeID: node.ID, title: title})
		}
		return nil
	})
	if err != nil {
		return baseSchema, nil, err
	}

	schemaDoc := map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
	var required []string
	if len(bytes.TrimSpace(baseSchema)) > 0 {
		if err := json.Unmarshal(baseSchema, &schemaDoc); err != nil {
			return baseSchema, nil, errors.ErrInvalidArgument.Wrap(err, "Invalid configSchema")
		}
		if schemaDoc["type"] == nil {
			schemaDoc["type"] = "object"
		}
		if reqRaw, ok := schemaDoc["required"].([]any); ok {
			for _, r := range reqRaw {
				if s, ok := r.(string); ok {
					required = append(required, s)
				}
			}
		}
	}
	props, ok := schemaDoc["properties"].(map[string]any)
	if !ok || props == nil {
		props = map[string]any{}
		schemaDoc["properties"] = props
	}

	existingTableKeys := []string{}
	specs, err := parseConfigBindingSpecs(baseSchema)
	if err != nil {
		return baseSchema, nil, err
	}
	for _, k := range slices.Sorted(maps.Keys(specs)) {
		if specs[k].Kind == bindingFormatTable {
			existingTableKeys = append(existingTableKeys, k)
		}
	}

	overrides := map[string]jsontext.Value{}
	usedKeys := map[string]bool{}
	nextSynth := 1
	for i, tbl := range resolved {
		var key string
		if i < len(existingTableKeys) {
			key = existingTableKeys[i]
		} else {
			for {
				candidate := "sourceTable"
				if nextSynth > 1 {
					candidate = fmt.Sprintf("sourceTable%d", nextSynth)
				}
				nextSynth++
				if _, exists := props[candidate]; !exists && !usedKeys[candidate] {
					key = candidate
					break
				}
			}
			props[key] = map[string]any{
				"type":             "object",
				"title":            cmp.Or(tbl.title, key),
				"format":           bindingFormatTable,
				"x-morning-public": true,
			}
			if !slices.Contains(required, key) {
				required = append(required, key)
			}
		}
		usedKeys[key] = true
		valBytes, err := json.Marshal(tableBindingValue{Table: string(tbl.nodeID)}, json.Deterministic(true))
		if err != nil {
			return baseSchema, nil, err
		}
		overrides[key] = jsontext.Value(valBytes)
	}
	if len(required) > 0 {
		schemaDoc["required"] = required
	}
	encodedSchema, err := json.Marshal(schemaDoc, json.Deterministic(true))
	if err != nil {
		return baseSchema, nil, err
	}
	return jsontext.Value(encodedSchema), overrides, nil
}

func (s *Service) buildCreateCandidate(ctx context.Context, in PluginCreateInput) (model.PluginBundle, map[string]jsontext.Value, error) {
	if strings.TrimSpace(in.Title) == "" {
		return model.PluginBundle{}, nil, errors.ErrInvalidArgument.New("title is required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = slugifyPluginTitle(in.Title)
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginBundle{}, nil, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	if err := s.reservedPackage(name); err != nil {
		return model.PluginBundle{}, nil, err
	}
	if len(in.Files) == 0 {
		return model.PluginBundle{}, nil, errors.ErrInvalidArgument.New("files must be non-empty")
	}
	files := make(map[string][]byte, len(in.Files))
	for p, content := range in.Files {
		if !validPath(p) || p == "plugin.json" {
			return model.PluginBundle{}, nil, errors.ErrInvalidArgument.New("Invalid package file path: " + p)
		}
		if scan.IsIgnoredPackagePath(p) {
			return model.PluginBundle{}, nil, errors.ErrInvalidArgument.New("Ignored package path is forbidden: " + p)
		}
		if !utf8.ValidString(content) {
			return model.PluginBundle{}, nil, errors.ErrInvalidArgument.New("Package file must be valid UTF-8: " + p)
		}
		files[p] = []byte(content)
	}
	var uiCopy *model.PluginUI
	if in.UI != nil {
		rawUI, err := json.Marshal(in.UI)
		if err != nil {
			return model.PluginBundle{}, nil, err
		}
		var cloned model.PluginUI
		if err := json.Unmarshal(rawUI, &cloned); err != nil {
			return model.PluginBundle{}, nil, err
		}
		if in.Icon != nil && len(cloned.Pages) > 0 && cloned.Pages[0].Icon == nil {
			cloned.Pages[0].Icon = in.Icon
		}
		uiCopy = &cloned
	}
	configSchema, suggestedOverrides, err := s.resolveInitialReadTables(ctx, in.InitialReadTables, in.ConfigSchema)
	if err != nil {
		return model.PluginBundle{}, nil, err
	}
	version := strings.TrimSpace(in.Version)
	if err := ValidateOptionalVersion(version); err != nil {
		return model.PluginBundle{}, nil, err
	}
	hasBackend := len(in.Tools) > 0 || len(in.Hooks) > 0 || (uiCopy != nil && uiCopy.Server != nil) ||
		(in.Automation != nil && (len(in.Automation.Bots) > 0 || len(in.Automation.Rules) > 0))
	visibility := strings.TrimSpace(in.Visibility)
	if visibility == "" && len(in.Permissions) == 0 && !hasBackend {
		visibility = model.PluginVisibilityAdmin
	}
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		desc = strings.TrimSpace(in.Title)
	}
	manifest := model.PluginManifest{
		Name:         name,
		Version:      version,
		Title:        strings.TrimSpace(in.Title),
		Description:  desc,
		Icon:         in.Icon,
		Author:       strings.TrimSpace(in.Author),
		Homepage:     strings.TrimSpace(in.Homepage),
		Repository:   strings.TrimSpace(in.Repository),
		License:      strings.TrimSpace(in.License),
		Keywords:     slices.Clone(in.Keywords),
		Docs:         slices.Clone(in.Docs),
		Permissions:  slices.Clone(in.Permissions),
		Visibility:   visibility,
		Tools:        maps.Clone(in.Tools),
		Skills:       slices.Clone(in.Skills),
		Hooks:        maps.Clone(in.Hooks),
		Automation:   in.Automation,
		UI:           uiCopy,
		Templates:    slices.Clone(in.Templates),
		ConfigSchema: configSchema,
		Config:       slices.Clone(in.Config),
	}
	bundle := model.PluginBundle{Manifest: manifest, Files: files}
	return bundle, suggestedOverrides, nil
}

// ReadPackage implements plugin.read for reading manifest, file tree, line slices, search matches, and redacted config.
func (s *Service) ReadPackage(ctx context.Context, in PluginReadInput) (PluginReadResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return PluginReadResult{}, err
	}
	if !id.ValidPackageName(in.Name) || strings.Contains(in.Name, "/") {
		return PluginReadResult{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + in.Name)
	}
	if in.Path != "" {
		if in.Path != "plugin.json" {
			if !validPath(in.Path) {
				return PluginReadResult{}, errors.ErrInvalidArgument.New("Invalid file path: " + in.Path)
			}
			if scan.IsIgnoredPackagePath(in.Path) {
				return PluginReadResult{}, errors.ErrInvalidArgument.New("Ignored file path cannot be read: " + in.Path)
			}
		}
	}
	row, err := s.packageRow(ctx, in.Name)
	if err != nil {
		return PluginReadResult{}, err
	}
	b, digest, err := s.readBundleWithDigest(row)
	if err != nil {
		return PluginReadResult{}, err
	}
	sensitive := mergedSensitiveKeys(row, b.Manifest.ConfigSchema)
	scrubbedManifest := scrubManifestSecrets(b.Manifest, sensitive)
	manifestBytes, err := marshalManifestForDisk(scrubbedManifest)
	if err != nil {
		return PluginReadResult{}, err
	}
	fileEntries := make([]PluginReadFileEntry, 0, len(b.Files)+1)
	fileEntries = append(fileEntries, PluginReadFileEntry{
		Path:  "plugin.json",
		Lines: countTextLines(manifestBytes),
		Bytes: len(manifestBytes),
	})
	sortedPaths := slices.Sorted(maps.Keys(b.Files))
	for _, p := range sortedPaths {
		if scan.IsIgnoredPackagePath(p) {
			continue
		}
		data := b.Files[p]
		fileEntries = append(fileEntries, PluginReadFileEntry{
			Path:  p,
			Lines: countTextLines(data),
			Bytes: len(data),
		})
	}

	var sliceOut *PluginReadFileSlice
	if in.Path != "" {
		var data []byte
		if in.Path == "plugin.json" {
			data = manifestBytes
		} else {
			var ok bool
			data, ok = b.Files[in.Path]
			if !ok {
				return PluginReadResult{}, errors.ErrNotFound.New("Package file not found: " + in.Path)
			}
		}
		if !utf8.Valid(data) {
			return PluginReadResult{}, errors.ErrInvalidArgument.New("File is not UTF-8 text: " + in.Path)
		}
		content, start, end, total := formatNumberedLines(data, in.StartLine, in.EndLine)
		sliceOut = &PluginReadFileSlice{
			Path:       in.Path,
			StartLine:  start,
			EndLine:    end,
			TotalLines: total,
			Content:    content,
		}
	}

	var matches []PluginReadSearchMatch
	if in.Search != "" {
		re, reErr := regexp.Compile(in.Search)
		searchOne := func(filePath string, data []byte) {
			if !utf8.Valid(data) || len(matches) >= maxPluginReadMatches {
				return
			}
			text := strings.ReplaceAll(string(data), "\r\n", "\n")
			for idx, line := range strings.Split(text, "\n") {
				if len(matches) >= maxPluginReadMatches {
					return
				}
				matched := false
				if reErr == nil {
					matched = re.MatchString(line)
				} else {
					matched = strings.Contains(line, in.Search)
				}
				if matched {
					matches = append(matches, PluginReadSearchMatch{
						File: filePath,
						Line: idx + 1,
						Text: line,
					})
				}
			}
		}
		searchOne("plugin.json", manifestBytes)
		for _, p := range sortedPaths {
			if scan.IsIgnoredPackagePath(p) {
				continue
			}
			searchOne(p, b.Files[p])
		}
	}

	var uiDigest string
	if b.Manifest.UI.HasViews() {
		if snap, snapErr := uiSnapshot(b); snapErr == nil {
			uiDigest = snap.digest
		}
	}
	needsConfig, missing := s.evaluateConfigState(ctx, row, scrubbedManifest)
	var effectiveMasked jsontext.Value
	if scrubbedManifest.Configurable() {
		if cfgView, cfgErr := s.buildPluginConfigView(ctx, row, scrubbedManifest); cfgErr == nil {
			effectiveMasked = cfgView.Config
		}
	}
	canUndo := false
	if row.EffectiveOrigin() == model.PluginOriginLocal {
		canUndo = gitCanUndo(ctx, s.packageDirectory(row))
	}
	return PluginReadResult{
		Name:            row.Name,
		Origin:          row.EffectiveOrigin(),
		Digest:          digest,
		UIDigest:        uiDigest,
		NeedsConfig:     needsConfig,
		MissingConfig:   missing,
		CanUndo:         canUndo,
		Manifest:        scrubbedManifest,
		EffectiveConfig: effectiveMasked,
		Files:           fileEntries,
		File:            sliceOut,
		Matches:         matches,
	}, nil
}

// CreateLocal implements plugin.create with atomic .tmp write, DB registration, template creation, and optional git init.
func (s *Service) CreateLocal(ctx context.Context, in PluginCreateInput) (PluginCreateResult, error) {
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return PluginCreateResult{}, err
	}
	if !access.Management {
		return PluginCreateResult{}, errors.ErrPermissionDenied
	}
	if err := checkPluginWriteCaller(ctx, access); err != nil {
		return PluginCreateResult{}, err
	}
	bundle, suggestedOverrides, err := s.buildCreateCandidate(ctx, in)
	if err != nil {
		return PluginCreateResult{}, agenttool.Correctable(err)
	}
	if err := s.ValidatePackage(ctx, bundle); err != nil {
		return PluginCreateResult{}, agenttool.Correctable(err)
	}
	uiSnap, builtDocs, err := s.validateViewBundle(ctx, bundle)
	if err != nil {
		return PluginCreateResult{}, agenttool.Correctable(err)
	}
	digest := bundleDigest(bundle)
	scanRes := scanBundle(bundle)
	caps := ExtractCapabilities(bundle, digest, scanRes, nil)
	capsBytes, err := json.Marshal(caps, json.Deterministic(true))
	if err != nil {
		return PluginCreateResult{}, err
	}
	hostApproval, hasHostApproval := morningtool.HostPluginApprovalFrom(ctx)
	approver := ""
	if hasHostApproval {
		if !hostApproval.Matches(bundle.Manifest.Name, digest, jsontext.Value(capsBytes)) {
			return PluginCreateResult{}, ErrApprovalRequired
		}
		approver = hostApproval.Approver
	} else if !s.autoApproveEnabled() && RequiresCapabilityApproval(caps) {
		return PluginCreateResult{}, ErrApprovalRequired
	}
	if approver == "" {
		if morningtool.IsAutoZeroPrivilegePluginApproval(ctx) {
			approver = "auto:zero-privilege"
		} else if p := auth.FromContext(ctx); p != nil && p.Subject != "" {
			approver = p.Subject
		} else {
			approver = auth.LocalAdmin
		}
	}

	var published *model.PluginChanged
	var publishedVis string
	var publishedAt time.Time
	defer func() {
		if published != nil {
			s.publishChanged(ctx, *published, publishedVis, publishedAt)
		}
	}()

	s.transitions.Lock()
	defer s.transitions.Unlock()
	if err := s.recoverPackages(ctx); err != nil {
		return PluginCreateResult{}, err
	}
	if _, lookupErr := s.store.PluginPackage(ctx, bundle.Manifest.Name); lookupErr == nil {
		return PluginCreateResult{}, errors.ErrConflict.Newf("Plugin %q already exists", bundle.Manifest.Name)
	} else if !errors.Is(lookupErr, errors.ErrNotFound) {
		return PluginCreateResult{}, lookupErr
	}
	targetDir := filepath.Join(s.directory, bundle.Manifest.Name)
	if _, statErr := os.Lstat(targetDir); statErr == nil {
		return PluginCreateResult{}, localConflictError(bundle.Manifest.Name)
	} else if !os.IsNotExist(statErr) {
		return PluginCreateResult{}, statErr
	}

	metadata, err := sqltype.EncodeJSON(bundle.Manifest)
	if err != nil {
		return PluginCreateResult{}, err
	}
	capsJSON, err := sqltype.EncodeJSON(caps)
	if err != nil {
		return PluginCreateResult{}, err
	}
	var userConfigJSON sqltype.JSON
	if len(suggestedOverrides) > 0 {
		rawOverrides, err := marshalConfigMap(suggestedOverrides)
		if err != nil {
			return PluginCreateResult{}, err
		}
		userConfigJSON, err = sqltype.ParseJSON(rawOverrides)
		if err != nil {
			return PluginCreateResult{}, err
		}
	}
	now := sqltype.NormalizeTime(time.Now())
	row := model.PluginPackage{
		Name:                     bundle.Manifest.Name,
		Epoch:                    uuid.NewV7().String(),
		Enabled:                  true,
		Origin:                   model.PluginOriginLocal,
		ApprovedBy:               approver,
		ApprovedCapabilitiesJSON: capsJSON,
		Manifest:                 metadata,
		UserConfig:               userConfigJSON,
		Digest:                   digest,
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	stage, err := s.stageWithApproval(row, bundle, true, true)
	if err != nil {
		return PluginCreateResult{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			os.RemoveAll(stage)
		}
	}()
	if err := s.publishFiles(stage, row.Name); err != nil {
		cleanup = false
		return PluginCreateResult{}, err
	}
	if err := s.savePackageWithSideEffects(ctx, row, bundle, true, true, false); err != nil {
		rollback := s.restoreFiles(stage, row.Name)
		cleanup = rollback == nil
		return PluginCreateResult{}, errors.Join(err, rollback)
	}
	if err := os.Remove(filepath.Join(stage, "metadata.ready.json")); err != nil {
		cleanup = false
		return PluginCreateResult{}, err
	}

	if err := gitInitAndCommit(ctx, targetDir, bundle, "Create plugin "+bundle.Manifest.Name); err != nil {
		_ = os.RemoveAll(filepath.Join(targetDir, ".git"))
		s.RecordLog(row.Name, model.PluginLogEntry{
			Source:  "host",
			Level:   "warn",
			Frame:   "git",
			Message: "Skipped local git initialization: " + err.Error(),
		})
	}

	sig, sigOK := statDirectory(targetDir, s.statMeta)
	entry := buildCachedBundle(row, targetDir, bundle, digest, sig, sigOK, s.nowTime())
	s.mu.Lock()
	if s.bundles == nil {
		s.bundles = map[string]*cachedBundle{}
	}
	s.bundles[row.Name] = entry
	s.cacheGen++
	s.mu.Unlock()
	if uiSnap.digest != "" {
		s.recordLastGoodUI(row.Name, bundle, uiSnap, builtDocs)
	}
	s.touchWatchedPackage(row.Name, sig, digest)

	needsConfig, _ := s.evaluateConfigState(ctx, row, bundle.Manifest)
	pageID, pageURL := primaryStandalonePage(bundle.Manifest.Name, bundle.Manifest)
	published = &model.PluginChanged{
		Name:            row.Name,
		Enabled:         row.Enabled,
		Digest:          row.Digest,
		UIDigest:        uiSnap.digest,
		SourceSessionID: access.ChatSessionID,
	}
	publishedVis = row.EffectiveVisibility(bundle.Manifest)
	publishedAt = now

	return PluginCreateResult{
		Package:     row.Name,
		Epoch:       row.Epoch,
		Title:       cmp.Or(bundle.Manifest.Title, row.Name),
		Origin:      model.PluginOriginLocal,
		Digest:      digest,
		UIDigest:    uiSnap.digest,
		PageID:      pageID,
		PageURL:     pageURL,
		DirPath:     targetDir,
		NeedsConfig: needsConfig,
		Findings:    scanRes.Findings,
	}, nil
}

func applyEditOpsInMemory(oldBundle model.PluginBundle, ops []PluginEditOp) (model.PluginBundle, []string, error) {
	if len(ops) == 0 {
		return model.PluginBundle{}, nil, errors.ErrInvalidArgument.New("ops must be non-empty")
	}
	candidate := model.PluginBundle{
		Manifest: oldBundle.Manifest,
		Files:    make(map[string][]byte, len(oldBundle.Files)),
	}
	for k, v := range oldBundle.Files {
		candidate.Files[k] = slices.Clone(v)
	}
	changedSet := map[string]bool{}
	for idx, op := range ops {
		switch op.Op {
		case "replace":
			if !validPath(op.Path) || op.Path == "plugin.json" {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: invalid path %q (use patchManifest for plugin.json)", idx, op.Path)
			}
			if scan.IsIgnoredPackagePath(op.Path) {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: ignored path is forbidden: %s", idx, op.Path)
			}
			if op.OldText == "" {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: oldText must be non-empty", idx)
			}
			raw, ok := candidate.Files[op.Path]
			if !ok {
				return model.PluginBundle{}, nil, errors.ErrNotFound.Newf("ops[%d]: file not found: %s", idx, op.Path)
			}
			if !utf8.Valid(raw) || !utf8.ValidString(op.NewText) {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: file must be valid UTF-8: %s", idx, op.Path)
			}
			content := string(raw)
			count := strings.Count(content, op.OldText)
			if count == 0 {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: oldText not found in %s", idx, op.Path)
			}
			if count > 1 {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: oldText matched %d times in %s (must be unique)", idx, count, op.Path)
			}
			candidate.Files[op.Path] = []byte(strings.Replace(content, op.OldText, op.NewText, 1))
			changedSet[op.Path] = true
		case "putFile":
			if !validPath(op.Path) || op.Path == "plugin.json" {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: invalid path %q (use patchManifest for plugin.json)", idx, op.Path)
			}
			if scan.IsIgnoredPackagePath(op.Path) {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: ignored path is forbidden: %s", idx, op.Path)
			}
			if !utf8.ValidString(op.Content) {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: content must be valid UTF-8", idx)
			}
			candidate.Files[op.Path] = []byte(op.Content)
			changedSet[op.Path] = true
		case "deleteFile":
			if !validPath(op.Path) || op.Path == "plugin.json" {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: invalid path %q", idx, op.Path)
			}
			if scan.IsIgnoredPackagePath(op.Path) {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: ignored path is forbidden: %s", idx, op.Path)
			}
			if _, ok := candidate.Files[op.Path]; !ok {
				return model.PluginBundle{}, nil, errors.ErrNotFound.Newf("ops[%d]: file not found: %s", idx, op.Path)
			}
			delete(candidate.Files, op.Path)
			changedSet[op.Path] = true
		case "patchManifest":
			if len(bytes.TrimSpace(op.Patch)) == 0 || !op.Patch.IsValid() || op.Patch.Kind() != '{' {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: patchManifest requires a JSON object", idx)
			}
			var patchMap map[string]jsontext.Value
			if err := json.Unmarshal(op.Patch, &patchMap); err != nil {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Wrap(err, "Invalid patchManifest object")
			}
			for key := range patchMap {
				if forbiddenManifestPatchKeys[key] {
					return model.PluginBundle{}, nil, errors.ErrPermissionDenied.Newf("ops[%d]: manifest field %q is host-managed and cannot be patched", idx, key)
				}
			}
			curRaw, err := marshalManifestForDisk(candidate.Manifest)
			if err != nil {
				return model.PluginBundle{}, nil, err
			}
			var baseMap map[string]jsontext.Value
			if err := json.Unmarshal(curRaw, &baseMap); err != nil {
				return model.PluginBundle{}, nil, err
			}
			for key, val := range patchMap {
				if bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
					delete(baseMap, key)
				} else {
					baseMap[key] = val
				}
			}
			mergedRaw, err := json.Marshal(baseMap, json.Deterministic(true))
			if err != nil {
				return model.PluginBundle{}, nil, err
			}
			var nextManifest model.PluginManifest
			if err := decodeManifest(mergedRaw, &nextManifest); err != nil {
				return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Wrap(err, "Patched manifest is invalid")
			}
			if nextManifest.Name != oldBundle.Manifest.Name {
				return model.PluginBundle{}, nil, errors.ErrPermissionDenied.New("Cannot change plugin name")
			}
			candidate.Manifest = nextManifest
			changedSet["plugin.json"] = true
		default:
			return model.PluginBundle{}, nil, errors.ErrInvalidArgument.Newf("ops[%d]: unsupported op %q", idx, op.Op)
		}
	}
	return candidate, slices.Sorted(maps.Keys(changedSet)), nil
}

func (s *Service) writeBundleInPlaceAtomic(targetDir string, oldBundle, newBundle model.PluginBundle) error {
	tmpRoot := filepath.Join(s.directory, ".tmp")
	if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(tmpRoot, newBundle.Manifest.Name+"-edit-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)

	manifestBytes, err := marshalManifestForDisk(newBundle.Manifest)
	if err != nil {
		return err
	}
	oldManifestBytes, err := marshalManifestForDisk(oldBundle.Manifest)
	if err != nil {
		return err
	}

	toWrite := []string{}
	for _, p := range slices.Sorted(maps.Keys(newBundle.Files)) {
		if prev, ok := oldBundle.Files[p]; !ok || !bytes.Equal(prev, newBundle.Files[p]) {
			if err := writePackageFile(filepath.Join(stageDir, filepath.FromSlash(p)), newBundle.Files[p]); err != nil {
				return err
			}
			toWrite = append(toWrite, p)
		}
	}
	manifestChanged := !bytes.Equal(oldManifestBytes, manifestBytes)
	if manifestChanged {
		if err := writePackageFile(filepath.Join(stageDir, "plugin.json"), manifestBytes); err != nil {
			return err
		}
	}
	toDelete := []string{}
	for _, p := range slices.Sorted(maps.Keys(oldBundle.Files)) {
		if _, ok := newBundle.Files[p]; !ok {
			toDelete = append(toDelete, p)
		}
	}

	appliedWrites := []string{}
	appliedDeletes := []string{}
	rollback := func() error {
		var rErr error
		for _, p := range appliedWrites {
			dst := filepath.Join(targetDir, filepath.FromSlash(p))
			if prev, existed := oldBundle.Files[p]; existed {
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					rErr = errors.Join(rErr, err)
					continue
				}
				if err := os.WriteFile(dst, prev, 0o644); err != nil {
					rErr = errors.Join(rErr, err)
				}
			} else if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				rErr = errors.Join(rErr, err)
			}
		}
		for _, p := range appliedDeletes {
			dst := filepath.Join(targetDir, filepath.FromSlash(p))
			if prev, existed := oldBundle.Files[p]; existed {
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					rErr = errors.Join(rErr, err)
					continue
				}
				if err := os.WriteFile(dst, prev, 0o644); err != nil {
					rErr = errors.Join(rErr, err)
				}
			}
		}
		return rErr
	}

	for _, p := range toWrite {
		src := filepath.Join(stageDir, filepath.FromSlash(p))
		dst := filepath.Join(targetDir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return errors.Join(err, rollback())
		}
		if err := os.Rename(src, dst); err != nil {
			return errors.Join(err, rollback())
		}
		appliedWrites = append(appliedWrites, p)
	}
	for _, p := range toDelete {
		dst := filepath.Join(targetDir, filepath.FromSlash(p))
		if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
			return errors.Join(err, rollback())
		}
		appliedDeletes = append(appliedDeletes, p)
	}
	if manifestChanged {
		src := filepath.Join(stageDir, "plugin.json")
		dst := filepath.Join(targetDir, "plugin.json")
		if err := os.Rename(src, dst); err != nil {
			return errors.Join(err, rollback())
		}
	}
	return nil
}

func restoreBundleOnDisk(targetDir string, oldBundle, appliedBundle model.PluginBundle) error {
	var rErr error
	for _, p := range slices.Sorted(maps.Keys(appliedBundle.Files)) {
		if _, existed := oldBundle.Files[p]; !existed {
			dst := filepath.Join(targetDir, filepath.FromSlash(p))
			if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				rErr = errors.Join(rErr, err)
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(oldBundle.Files)) {
		oldData := oldBundle.Files[p]
		if curData, ok := appliedBundle.Files[p]; !ok || !bytes.Equal(oldData, curData) {
			dst := filepath.Join(targetDir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				rErr = errors.Join(rErr, err)
				continue
			}
			if err := os.WriteFile(dst, oldData, 0o644); err != nil {
				rErr = errors.Join(rErr, err)
			}
		}
	}
	oldManifestBytes, oldErr := marshalManifestForDisk(oldBundle.Manifest)
	appliedManifestBytes, appErr := marshalManifestForDisk(appliedBundle.Manifest)
	if oldErr != nil {
		rErr = errors.Join(rErr, oldErr)
	} else if appErr != nil || !bytes.Equal(oldManifestBytes, appliedManifestBytes) {
		if err := os.WriteFile(filepath.Join(targetDir, "plugin.json"), oldManifestBytes, 0o644); err != nil {
			rErr = errors.Join(rErr, err)
		}
	}
	return rErr
}

func (s *Service) restoreDBRow(origRow model.PluginPackage, oldBundle model.PluginBundle, restoreApproval bool, reserved map[string]struct{}, prevAutomationEnabled map[string]bool) error {
	return s.restoreDBRowWithServices(origRow, oldBundle, restoreApproval, reserved, prevAutomationEnabled, nil)
}

func (s *Service) restoreDBRowWithServices(origRow model.PluginPackage, oldBundle model.PluginBundle, restoreApproval bool, reserved map[string]struct{}, prevAutomationEnabled map[string]bool, prevServices []model.PluginService) error {
	rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.store.WorkspaceWrite(rbCtx, func(tx *db.WorkspaceTx) error {
		if err := tx.SavePlugin(origRow, oldBundle, reserved); err != nil {
			return err
		}
		if restoreApproval {
			if err := tx.SavePluginApproval(origRow.Name, origRow.ApprovedBy, origRow.ApprovedCapabilitiesJSON, origRow.Manifest, origRow.Digest, origRow.Epoch, origRow.Enabled); err != nil {
				return err
			}
		}
		if err := tx.SavePluginSecretState(origRow.Name, origRow.UserConfig, origRow.SecretKeysJSON); err != nil {
			return err
		}
		for _, svcRow := range prevServices {
			if err := tx.SavePluginService(svcRow); err != nil {
				return err
			}
		}
		now := sqltype.NormalizeTime(time.Now())
		if _, err := syncPluginAutomationBundleTx(tx, origRow.Name, oldBundle, now, s.isPackageEffectivelyActive(origRow, oldBundle), false); err != nil {
			return err
		}
		if len(prevAutomationEnabled) > 0 {
			restored, err := tx.PluginAutomations(origRow.Name)
			if err != nil {
				return err
			}
			for _, auto := range restored {
				if wantEnabled, ok := prevAutomationEnabled[auto.DedupKey]; ok && auto.Enabled != wantEnabled {
					updates := map[string]any{"enabled": wantEnabled, "updated_at": now}
					if !wantEnabled {
						updates["next_run_at"] = time.Time{}
					}
					if err := tx.UpdatePluginAutomation(auto.ID, updates); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

func (s *Service) detectTableSchemaDrift(ctx context.Context, pkgName string, b model.PluginBundle) []model.PluginTableSchemaDrift {
	if len(b.Manifest.Templates) == 0 || s.store == nil {
		return nil
	}
	var drift []model.PluginTableSchemaDrift
	_ = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		bindings, err := tx.PluginTemplates(pkgName, "")
		if err != nil {
			return err
		}
		byTemplate := make(map[string]model.PluginTemplateBinding, len(bindings))
		for _, binding := range bindings {
			byTemplate[binding.Template] = binding
		}
		for _, tplPath := range b.Manifest.Templates {
			binding, ok := byTemplate[tplPath]
			if !ok || binding.TableNodeID == "" {
				continue
			}
			rawTpl := b.Files[tplPath]
			var tplSpec struct {
				Fields []struct {
					Name string `json:"name"`
					Kind string `json:"kind"`
				} `json:"fields"`
			}
			if json.Unmarshal(rawTpl, &tplSpec) != nil {
				continue
			}
			defRow, err := tx.Definition(binding.TableNodeID)
			if err != nil {
				continue
			}
			def, err := defRow.Definition.Decode[model.TableDefinition]()
			if err != nil {
				continue
			}
			existing := make(map[string]string, len(def.Fields))
			for _, f := range def.Fields {
				existing[f.Name] = f.Kind
			}
			wanted := make(map[string]string, len(tplSpec.Fields))
			for _, f := range tplSpec.Fields {
				wanted[f.Name] = f.Kind
			}
			var added, removed, changed []string
			for name, kind := range wanted {
				if curKind, ok := existing[name]; !ok {
					added = append(added, name)
				} else if curKind != kind {
					changed = append(changed, name)
				}
			}
			for name := range existing {
				if _, ok := wanted[name]; !ok {
					removed = append(removed, name)
				}
			}
			if len(added) > 0 || len(removed) > 0 || len(changed) > 0 {
				slices.Sort(added)
				slices.Sort(removed)
				slices.Sort(changed)
				drift = append(drift, model.PluginTableSchemaDrift{
					Template:      tplPath,
					TableNodeID:   string(binding.TableNodeID),
					AddedFields:   added,
					RemovedFields: removed,
					ChangedFields: changed,
					Hint:          "Templates only create tables on first install; use table.column to evolve existing table columns.",
				})
			}
		}
		return nil
	})
	return drift
}

// EditLocal implements plugin.edit with strict origin=local guard, live-disk digest conflict check,
// in-memory validation & pre-write approval, atomic .tmp replacement (plugin.json last), git commit,
// and pure-UI hot reload without canceling in-flight backend calls.
func (s *Service) EditLocal(ctx context.Context, in PluginEditInput) (PluginEditResult, error) {
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return PluginEditResult{}, err
	}
	if !access.Management {
		return PluginEditResult{}, errors.ErrPermissionDenied
	}
	if err := checkPluginWriteCaller(ctx, access); err != nil {
		return PluginEditResult{}, err
	}
	if !id.ValidPackageName(in.Name) || strings.Contains(in.Name, "/") {
		return PluginEditResult{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + in.Name)
	}
	if strings.TrimSpace(in.IfMatchDigest) == "" {
		return PluginEditResult{}, errors.ErrInvalidArgument.New("ifMatchDigest is required")
	}

	row, err := s.packageRow(ctx, in.Name)
	if err != nil {
		return PluginEditResult{}, err
	}
	if row.EffectiveOrigin() != model.PluginOriginLocal {
		return PluginEditResult{}, errors.ErrPermissionDenied.Newf("Plugin %q has origin %q and cannot be edited directly; call plugin.fork first", row.Name, row.EffectiveOrigin())
	}
	oldBundle, diskDigest, err := s.readBundleWithDigest(row)
	if err != nil {
		return PluginEditResult{}, err
	}
	if in.IfMatchDigest != diskDigest {
		return PluginEditResult{}, errors.ErrConflict.Newf("Plugin %q changed on disk (current digest: %s); call plugin.read and retry", row.Name, diskDigest)
	}

	candidate, changedFiles, err := applyEditOpsInMemory(oldBundle, in.Ops)
	if err != nil {
		return PluginEditResult{}, agenttool.Correctable(err)
	}
	if err := s.validatePackage(ctx, candidate, row.PoolNodeID); err != nil {
		return PluginEditResult{}, agenttool.Correctable(err)
	}
	uiSnap, builtDocs, err := s.validateViewBundle(ctx, candidate)
	if err != nil {
		return PluginEditResult{}, agenttool.Correctable(err)
	}
	assessment, err := AssessBundleChange(&row, &oldBundle, candidate)
	if err != nil {
		return PluginEditResult{}, err
	}
	newDigest := bundleDigest(candidate)
	scanRes := scanBundle(candidate)
	newCaps := ExtractCapabilities(candidate, newDigest, scanRes, nil)
	newCapsBytes, err := json.Marshal(newCaps, json.Deterministic(true))
	if err != nil {
		return PluginEditResult{}, err
	}
	updateApproval := false
	approver := ""
	if assessment.RequiresApproval && !s.autoApproveEnabled() {
		hostApproval, hasHostApproval := morningtool.HostPluginApprovalFrom(ctx)
		if !hasHostApproval || !hostApproval.Matches(row.Name, newDigest, jsontext.Value(newCapsBytes)) {
			return PluginEditResult{}, ErrApprovalRequired
		}
		approver = hostApproval.Approver
		updateApproval = true
	} else if assessment.RequiresApproval && s.autoApproveEnabled() {
		approver = auth.LocalAdmin
		updateApproval = true
	}

	_, cssOnly := s.isPureUIChange(ctx, oldBundle, candidate)
	if err := ctx.Err(); err != nil {
		return PluginEditResult{}, err
	}
	manifestJSON, err := sqltype.EncodeJSON(candidate.Manifest)
	if err != nil {
		return PluginEditResult{}, err
	}
	var capsJSON sqltype.JSON
	if updateApproval {
		capsJSON, err = sqltype.EncodeJSON(newCaps)
		if err != nil {
			return PluginEditResult{}, err
		}
	}
	active, reserved, _, err := s.builtins()
	if err != nil {
		return PluginEditResult{}, err
	}
	if err := checkBuiltinFunctionConflicts(candidate.Manifest, active); err != nil {
		return PluginEditResult{}, err
	}

	releasePkg, err := s.acquirePackageLock(ctx, in.Name)
	if err != nil {
		return PluginEditResult{}, err
	}
	defer releasePkg()

	origRow := row
	latestRow, err := s.packageRow(ctx, origRow.Name)
	if err != nil {
		return PluginEditResult{}, err
	}
	if latestRow.Enabled != origRow.Enabled || latestRow.Epoch != origRow.Epoch || latestRow.EffectiveOrigin() != origRow.EffectiveOrigin() || latestRow.Digest != origRow.Digest {
		return PluginEditResult{}, errors.ErrConflict.Newf("Plugin %q lifecycle or state changed during edit; reload and retry", origRow.Name)
	}
	if morningtool.IsAutoZeroPrivilegePluginApproval(ctx) && !isZeroPrivilegeAuthoring(&latestRow, &oldBundle, candidate, assessment) {
		return PluginEditResult{}, errors.ErrConflict.Newf("Plugin %q permissions or capabilities changed since approval assessment; reload and retry", origRow.Name)
	}
	_, liveDigest, err := s.readBundleWithDigest(latestRow)
	if err != nil {
		return PluginEditResult{}, err
	}
	if liveDigest != diskDigest {
		return PluginEditResult{}, errors.ErrConflict.Newf("Plugin %q changed on disk during edit (current digest: %s); call plugin.read and retry", origRow.Name, liveDigest)
	}
	targetDir := s.packageDirectory(latestRow)
	s.mu.Lock()
	stoppedServices, svcDones := s.stopPackageServicesLocked(origRow.Name, false)
	s.mu.Unlock()
	if err := s.waitStoppedServicesOrRestore(ctx, origRow.Name, stoppedServices, svcDones); err != nil {
		return PluginEditResult{}, err
	}
	if err := s.writeBundleInPlaceAtomic(targetDir, oldBundle, candidate); err != nil {
		if len(stoppedServices) > 0 {
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), origRow.Name, stoppedServices)
		}
		return PluginEditResult{}, err
	}

	now := sqltype.NormalizeTime(time.Now())
	var savedRow model.PluginPackage
	var prevAutomationEnabled map[string]bool
	var prevServices []model.PluginService
	var botStops []db.BotDisableTxResult

	writeDB := func(tx *db.WorkspaceTx) error {
		persisted, pErr := tx.PluginPackage(origRow.Name)
		if pErr != nil {
			return pErr
		}
		if persisted.Enabled != origRow.Enabled || persisted.Epoch != origRow.Epoch || persisted.EffectiveOrigin() != origRow.EffectiveOrigin() || persisted.Digest != origRow.Digest {
			return errors.ErrConflict.Newf("Plugin %q lifecycle or state changed during edit; reload and retry", origRow.Name)
		}
		if morningtool.IsAutoZeroPrivilegePluginApproval(ctx) && !isZeroPrivilegeAuthoring(&persisted, &oldBundle, candidate, assessment) {
			return errors.ErrConflict.Newf("Plugin %q permissions or capabilities changed since approval assessment; reload and retry", origRow.Name)
		}
		existingServices, svcErr := tx.PluginServices(origRow.Name)
		if svcErr != nil {
			return svcErr
		}
		prevServices = existingServices
		existingAutos, aErr := tx.PluginAutomations(origRow.Name)
		if aErr != nil {
			return aErr
		}
		prevAutomationEnabled = make(map[string]bool, len(existingAutos))
		for _, auto := range existingAutos {
			prevAutomationEnabled[auto.DedupKey] = auto.Enabled
		}
		var prevSchema jsontext.Value
		if prevManifest, decErr := persisted.Manifest.Decode[model.PluginManifest](); decErr == nil {
			prevSchema = prevManifest.ConfigSchema
		}
		nextUserCfg, nextSecretKeys, secretsChanged, recErr := reconcileSecretKeys(prevSchema, candidate.Manifest.ConfigSchema, persisted.UserConfig, persisted.SecretKeysJSON)
		if recErr != nil {
			return recErr
		}
		nextRow := persisted
		nextRow.Manifest = manifestJSON
		nextRow.Digest = newDigest
		nextRow.UpdatedAt = now
		if row.PoolNodeID != "" {
			nextRow.PoolNodeID = row.PoolNodeID
		}
		if updateApproval {
			nextRow.ApprovedBy = approver
			nextRow.ApprovedCapabilitiesJSON = capsJSON
		}
		if err := tx.SavePlugin(nextRow, candidate, reserved); err != nil {
			return err
		}
		if updateApproval {
			if err := tx.SavePluginApproval(nextRow.Name, nextRow.ApprovedBy, nextRow.ApprovedCapabilitiesJSON, nextRow.Manifest, nextRow.Digest, nextRow.Epoch, nextRow.Enabled); err != nil {
				return err
			}
			if nextRow.Enabled && candidate.Manifest.HasPermission(model.PluginPermExec) {
				if err := tx.RefreshRunningPluginServicesDigest(nextRow.Name, nextRow.Digest, now); err != nil {
					return err
				}
			}
		}
		if !candidate.Manifest.HasPermission(model.PluginPermExec) {
			if err := tx.StopAllPluginServices(nextRow.Name, now); err != nil {
				return err
			}
		}
		if secretsChanged {
			if err := tx.SavePluginSecretState(nextRow.Name, nextUserCfg, nextSecretKeys); err != nil {
				return err
			}
			nextRow.UserConfig = nextUserCfg
			nextRow.SecretKeysJSON = nextSecretKeys
		}
		var sErr error
		botStops, sErr = syncPluginAutomationBundleTx(tx, nextRow.Name, candidate, now, s.isPackageEffectivelyActive(nextRow, candidate), false)
		if sErr != nil {
			return sErr
		}
		savedRow = nextRow
		return nil
	}
	if len(candidate.Manifest.Templates) > 0 {
		err = s.publishTemplates(ctx, candidate, origRow.PoolNodeID, false, func(tx *db.WorkspaceTx, pool base.WorkspaceNodeID) error {
			row.PoolNodeID = pool
			return writeDB(tx)
		})
	} else {
		err = s.store.WorkspaceWrite(ctx, writeDB)
	}
	if err != nil {
		restoreDiskErr := restoreBundleOnDisk(targetDir, oldBundle, candidate)
		s.evictBundle(origRow.Name)
		if len(stoppedServices) > 0 {
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), origRow.Name, stoppedServices)
		}
		return PluginEditResult{}, errors.Join(err, restoreDiskErr)
	}
	s.finishBotStopCascade(ctx, botStops)
	row = savedRow

	commitMsg := strings.TrimSpace(in.Summary)
	if commitMsg == "" {
		commitMsg = "Edit " + row.Name + ": " + strings.Join(changedFiles, ", ")
	}
	if gitErr := gitCommitChangedPaths(ctx, targetDir, candidate, changedFiles, commitMsg); gitErr != nil {
		restoreDiskErr := restoreBundleOnDisk(targetDir, oldBundle, candidate)
		restoreDBErr := s.restoreDBRowWithServices(origRow, oldBundle, updateApproval, reserved, prevAutomationEnabled, prevServices)
		s.evictBundle(origRow.Name)
		if len(stoppedServices) > 0 {
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), origRow.Name, stoppedServices)
		}
		return PluginEditResult{}, errors.Join(gitErr, restoreDiskErr, restoreDBErr)
	}
	if !candidate.Manifest.HasPermission(model.PluginPermExec) {
		s.mu.Lock()
		s.markPackageServicesDesiredStoppedLocked(row.Name)
		s.mu.Unlock()
	} else if row.Enabled && (updateApproval || len(stoppedServices) > 0) {
		s.resumeManagedServicesForPackage(context.WithoutCancel(ctx), row.Name)
	}

	sig, sigOK := statDirectory(targetDir, s.statMeta)
	entry := buildCachedBundle(row, targetDir, candidate, newDigest, sig, sigOK, s.nowTime())
	s.mu.Lock()
	if s.bundles == nil {
		s.bundles = map[string]*cachedBundle{}
	}
	s.bundles[row.Name] = entry
	s.cacheGen++
	s.mu.Unlock()
	if uiSnap.digest != "" {
		s.recordLastGoodUI(row.Name, candidate, uiSnap, builtDocs)
	}
	s.clearViewError(row.Name)
	s.touchWatchedPackage(row.Name, sig, newDigest)

	drift := s.detectTableSchemaDrift(ctx, row.Name, candidate)
	needsConfig, _ := s.evaluateConfigState(ctx, row, candidate.Manifest)
	s.publishChanged(ctx, model.PluginChanged{
		Name:            row.Name,
		Enabled:         row.Enabled,
		Digest:          newDigest,
		UIDigest:        uiSnap.digest,
		SourceSessionID: access.ChatSessionID,
		CSSOnly:         cssOnly,
	}, row.EffectiveVisibility(candidate.Manifest), now)

	pageID, pageURL := primaryStandalonePage(row.Name, candidate.Manifest)
	return PluginEditResult{
		Name:             row.Name,
		Title:            cmp.Or(candidate.Manifest.Title, row.Name),
		PageID:           pageID,
		PageURL:          pageURL,
		Digest:           newDigest,
		UIDigest:         uiSnap.digest,
		CSSOnly:          cssOnly,
		ChangedFiles:     changedFiles,
		TableSchemaDrift: drift,
		NeedsConfig:      needsConfig,
		Findings:         scanRes.Findings,
	}, nil
}

// ForkPackage implements plugin.fork and POST /api/v1/plugins/:name/fork.
// It copies non-ignored files to a new local package, strips source.spec, writeOnly secrets,
// config binding values, pinned pages, and accepted mounts, and warns if an enabled source has hooks/replaces.
func (s *Service) ForkPackage(ctx context.Context, sourceName, newName string) (model.PluginForkResult, error) {
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return model.PluginForkResult{}, err
	}
	if !access.Management {
		return model.PluginForkResult{}, errors.ErrPermissionDenied
	}
	if err := checkPluginWriteCaller(ctx, access); err != nil {
		return model.PluginForkResult{}, err
	}
	if !id.ValidPackageName(sourceName) || strings.Contains(sourceName, "/") {
		return model.PluginForkResult{}, errors.ErrInvalidArgument.New("Invalid source plugin name: " + sourceName)
	}
	if !id.ValidPackageName(newName) || strings.Contains(newName, "/") {
		return model.PluginForkResult{}, errors.ErrInvalidArgument.New("Invalid new plugin name: " + newName)
	}
	if err := s.reservedPackage(newName); err != nil {
		return model.PluginForkResult{}, err
	}

	srcRow, err := s.packageRow(ctx, sourceName)
	if err != nil {
		return model.PluginForkResult{}, err
	}
	srcBundle, srcDigest, err := s.readBundleWithDigest(srcRow)
	if err != nil {
		return model.PluginForkResult{}, err
	}

	forkedBundle, sanitizedUserConfig := buildForkCandidate(srcRow, srcBundle, newName)
	forkedManifest := forkedBundle.Manifest

	if err := s.ValidatePackage(ctx, forkedBundle); err != nil {
		return model.PluginForkResult{}, agenttool.Correctable(err)
	}
	uiSnap, builtDocs, err := s.validateViewBundle(ctx, forkedBundle)
	if err != nil {
		return model.PluginForkResult{}, agenttool.Correctable(err)
	}
	digest := bundleDigest(forkedBundle)
	scanRes := scanBundle(forkedBundle)
	caps := ExtractCapabilities(forkedBundle, digest, scanRes, nil)
	capsBytes, err := json.Marshal(caps, json.Deterministic(true))
	if err != nil {
		return model.PluginForkResult{}, err
	}

	hostApproval, hasHostApproval := morningtool.HostPluginApprovalFrom(ctx)
	approved := false
	approver := ""
	if hasHostApproval && hostApproval.Matches(newName, digest, jsontext.Value(capsBytes)) {
		approved = true
		approver = hostApproval.Approver
	} else if s.autoApproveEnabled() || !RequiresCapabilityApproval(caps) {
		approved = true
		if p := auth.FromContext(ctx); p != nil && p.Subject != "" {
			approver = p.Subject
		} else {
			approver = auth.LocalAdmin
		}
	}

	forkedFrom := model.PluginForkedFrom{
		Name:       srcRow.Name,
		SourceSpec: srcRow.Source.Spec,
		Revision:   cmp.Or(srcRow.Source.Revision, srcDigest),
	}
	forkedFromJSON, err := sqltype.EncodeJSON(forkedFrom)
	if err != nil {
		return model.PluginForkResult{}, err
	}
	metadata, err := sqltype.EncodeJSON(forkedManifest)
	if err != nil {
		return model.PluginForkResult{}, err
	}

	var published *model.PluginChanged
	var publishedVis string
	var publishedAt time.Time
	defer func() {
		if published != nil {
			s.publishChanged(ctx, *published, publishedVis, publishedAt)
		}
	}()

	s.transitions.Lock()
	defer s.transitions.Unlock()
	if err := s.recoverPackages(ctx); err != nil {
		return model.PluginForkResult{}, err
	}
	if _, lookupErr := s.store.PluginPackage(ctx, newName); lookupErr == nil {
		return model.PluginForkResult{}, errors.ErrConflict.Newf("Plugin %q already exists", newName)
	} else if !errors.Is(lookupErr, errors.ErrNotFound) {
		return model.PluginForkResult{}, lookupErr
	}
	targetDir := filepath.Join(s.directory, newName)
	if _, statErr := os.Lstat(targetDir); statErr == nil {
		return model.PluginForkResult{}, localConflictError(newName)
	} else if !os.IsNotExist(statErr) {
		return model.PluginForkResult{}, statErr
	}

	now := sqltype.NormalizeTime(time.Now())
	row := model.PluginPackage{
		Name:           newName,
		Epoch:          uuid.NewV7().String(),
		Enabled:        approved,
		Origin:         model.PluginOriginLocal,
		Manifest:       metadata,
		UserConfig:     sanitizedUserConfig,
		ForkedFromJSON: forkedFromJSON,
		Digest:         digest,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if approved {
		capsJSON, err := sqltype.EncodeJSON(caps)
		if err != nil {
			return model.PluginForkResult{}, err
		}
		row.ApprovedBy = approver
		row.ApprovedCapabilitiesJSON = capsJSON
	}

	stage, err := s.stageWithApproval(row, forkedBundle, true, approved)
	if err != nil {
		return model.PluginForkResult{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			os.RemoveAll(stage)
		}
	}()
	if err := s.publishFiles(stage, row.Name); err != nil {
		cleanup = false
		return model.PluginForkResult{}, err
	}
	if err := s.savePackageWithSideEffects(ctx, row, forkedBundle, true, approved, false); err != nil {
		rollback := s.restoreFiles(stage, row.Name)
		cleanup = rollback == nil
		return model.PluginForkResult{}, errors.Join(err, rollback)
	}
	if err := os.Remove(filepath.Join(stage, "metadata.ready.json")); err != nil {
		cleanup = false
		return model.PluginForkResult{}, err
	}

	if err := gitInitAndCommit(ctx, targetDir, forkedBundle, "Fork "+srcRow.Name+" into "+newName); err != nil {
		_ = os.RemoveAll(filepath.Join(targetDir, ".git"))
		s.RecordLog(row.Name, model.PluginLogEntry{
			Source:  "host",
			Level:   "warn",
			Frame:   "git",
			Message: "Skipped local git initialization: " + err.Error(),
		})
	}
	if uiSnap.digest != "" && row.Enabled {
		s.recordLastGoodUI(row.Name, forkedBundle, uiSnap, builtDocs)
	}

	var warnings []string
	hasReplaces := srcBundle.Manifest.UI != nil && slices.ContainsFunc(srcBundle.Manifest.UI.Pages, func(p model.PluginUIPage) bool { return p.Replaces != "" })
	if srcRow.Enabled && (len(srcBundle.Manifest.Hooks) > 0 || hasReplaces) {
		warnings = append(warnings, fmt.Sprintf("Source plugin %q is currently enabled and declares hooks or route replacements; disable one copy to avoid running duplicate hooks or conflicting replacements.", srcRow.Name))
	}

	published = &model.PluginChanged{
		Name:            row.Name,
		Enabled:         row.Enabled,
		Digest:          row.Digest,
		UIDigest:        uiSnap.digest,
		SourceSessionID: access.ChatSessionID,
	}
	publishedVis = row.EffectiveVisibility(forkedManifest)
	publishedAt = now

	pageID, pageURL := primaryStandalonePage(row.Name, forkedManifest)
	return model.PluginForkResult{
		Name:             row.Name,
		Title:            cmp.Or(forkedManifest.Title, row.Name),
		PageID:           pageID,
		PageURL:          pageURL,
		Origin:           model.PluginOriginLocal,
		Digest:           row.Digest,
		UIDigest:         uiSnap.digest,
		Enabled:          row.Enabled,
		ApprovalRequired: !approved,
		ForkedFrom:       forkedFrom,
		Warnings:         warnings,
		Findings:         scanRes.Findings,
	}, nil
}

// UndoLocal reverts a local git-backed plugin's non-ignored files to HEAD~1, enforcing capability approval
// and publishing plugin.changed.
func (s *Service) UndoLocal(ctx context.Context, name string) (model.PluginUndoResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginUndoResult{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	gitBin, ok := gitExecutable()
	if !ok {
		return model.PluginUndoResult{}, errors.ErrUnavailable.New("git is not installed on this machine")
	}

	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	if row.EffectiveOrigin() != model.PluginOriginLocal {
		return model.PluginUndoResult{}, errors.ErrPermissionDenied.New("Undo is only available for local plugins")
	}
	targetDir := s.packageDirectory(row)
	if !gitCanUndo(ctx, targetDir) {
		return model.PluginUndoResult{}, errors.ErrInvalidArgument.New("No previous git commit available to undo")
	}
	oldBundle, origDiskDigest, err := s.readBundleWithDigest(row)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	origHead, err := gitRevParseHead(ctx, gitBin, targetDir)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	touchedPaths, err := gitLastCommitNonIgnoredPaths(ctx, gitBin, targetDir)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	if len(touchedPaths) == 0 {
		return model.PluginUndoResult{}, errors.ErrInvalidArgument.New("Last git commit has no non-ignored plugin files to undo")
	}

	prevBundle := model.PluginBundle{
		Manifest: oldBundle.Manifest,
		Files:    make(map[string][]byte, len(oldBundle.Files)),
	}
	for k, v := range oldBundle.Files {
		prevBundle.Files[k] = slices.Clone(v)
	}
	for _, p := range touchedPaths {
		headBytes, inHead, err := gitShowFileAtRef(ctx, gitBin, targetDir, "HEAD", p)
		if err != nil {
			return model.PluginUndoResult{}, err
		}
		diskPath := filepath.Join(targetDir, filepath.FromSlash(p))
		diskBytes, diskErr := os.ReadFile(diskPath)
		diskExists := diskErr == nil
		if diskErr != nil && !os.IsNotExist(diskErr) {
			return model.PluginUndoResult{}, diskErr
		}
		if diskExists != inHead || (inHead && !bytes.Equal(diskBytes, headBytes)) {
			return model.PluginUndoResult{}, errors.ErrConflict.Newf("Cannot undo %q: local modifications conflict with last commit on %s", row.Name, p)
		}
		idxBytes, idxExists, err := gitShowIndexFile(ctx, gitBin, targetDir, p)
		if err != nil {
			return model.PluginUndoResult{}, err
		}
		if idxExists != inHead || (inHead && !bytes.Equal(idxBytes, headBytes)) {
			return model.PluginUndoResult{}, errors.ErrConflict.Newf("Cannot undo %q: staged index changes conflict with last commit on %s", row.Name, p)
		}
		prevBytes, inPrev, err := gitShowFileAtRef(ctx, gitBin, targetDir, "HEAD~1", p)
		if err != nil {
			return model.PluginUndoResult{}, err
		}
		if p == "plugin.json" {
			if !inPrev {
				return model.PluginUndoResult{}, errors.ErrInvalidArgument.New("Previous git commit does not contain plugin.json")
			}
			var prevManifest model.PluginManifest
			if err := decodeManifest(prevBytes, &prevManifest); err != nil {
				return model.PluginUndoResult{}, err
			}
			prevBundle.Manifest = prevManifest
		} else if inPrev {
			prevBundle.Files[p] = prevBytes
		} else {
			delete(prevBundle.Files, p)
		}
	}

	if prevBundle.Manifest.Name != row.Name {
		return model.PluginUndoResult{}, errors.ErrConflict.New("Previous git commit manifest name mismatch")
	}
	if err := s.validatePackage(ctx, prevBundle, row.PoolNodeID); err != nil {
		return model.PluginUndoResult{}, err
	}
	uiSnap, builtDocs, err := s.validateViewBundle(ctx, prevBundle)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	prevDigest := bundleDigest(prevBundle)
	if err := s.checkCapabilitiesApproved(row, prevBundle, prevDigest, nil); err != nil {
		return model.PluginUndoResult{}, err
	}
	manifestJSON, err := sqltype.EncodeJSON(prevBundle.Manifest)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	active, reserved, _, err := s.builtins()
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	if err := checkBuiltinFunctionConflicts(prevBundle.Manifest, active); err != nil {
		return model.PluginUndoResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return model.PluginUndoResult{}, err
	}

	releasePkg, err := s.acquirePackageLock(ctx, name)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	defer releasePkg()

	origRow := row
	latestRow, err := s.packageRow(ctx, origRow.Name)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	if latestRow.Enabled != origRow.Enabled || latestRow.Epoch != origRow.Epoch || latestRow.EffectiveOrigin() != origRow.EffectiveOrigin() || latestRow.Digest != origRow.Digest {
		return model.PluginUndoResult{}, errors.ErrConflict.Newf("Plugin %q lifecycle or state changed during undo; reload and retry", origRow.Name)
	}
	currentHead, err := gitRevParseHead(ctx, gitBin, targetDir)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	if currentHead != origHead {
		return model.PluginUndoResult{}, errors.ErrConflict.Newf("Plugin %q git history changed during undo; retry", origRow.Name)
	}
	_, liveDigest, err := s.readBundleWithDigest(latestRow)
	if err != nil {
		return model.PluginUndoResult{}, err
	}
	if liveDigest != origDiskDigest {
		return model.PluginUndoResult{}, errors.ErrConflict.Newf("Plugin %q changed on disk during undo; retry", origRow.Name)
	}

	s.mu.Lock()
	stoppedServices, svcDones := s.stopPackageServicesLocked(origRow.Name, false)
	s.mu.Unlock()
	if err := s.waitStoppedServicesOrRestore(ctx, origRow.Name, stoppedServices, svcDones); err != nil {
		return model.PluginUndoResult{}, err
	}

	if err := s.writeBundleInPlaceAtomic(targetDir, oldBundle, prevBundle); err != nil {
		if len(stoppedServices) > 0 {
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), origRow.Name, stoppedServices)
		}
		return model.PluginUndoResult{}, err
	}
	if _, err := runGit(ctx, gitBin, targetDir, "reset", "--soft", "HEAD~1"); err != nil {
		restoreDiskErr := restoreBundleOnDisk(targetDir, oldBundle, prevBundle)
		s.evictBundle(origRow.Name)
		if len(stoppedServices) > 0 {
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), origRow.Name, stoppedServices)
		}
		return model.PluginUndoResult{}, errors.Join(err, restoreDiskErr)
	}
	resetArgs := append([]string{"reset", "HEAD", "--"}, touchedPaths...)
	if _, err := runGitLiteral(ctx, gitBin, targetDir, resetArgs...); err != nil {
		_, restoreHeadErr := runGit(context.Background(), gitBin, targetDir, "reset", "--soft", origHead)
		restoreDiskErr := restoreBundleOnDisk(targetDir, oldBundle, prevBundle)
		s.evictBundle(origRow.Name)
		if len(stoppedServices) > 0 {
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), origRow.Name, stoppedServices)
		}
		return model.PluginUndoResult{}, errors.Join(err, restoreHeadErr, restoreDiskErr)
	}

	now := sqltype.NormalizeTime(time.Now())
	var savedRow model.PluginPackage
	var botStops []db.BotDisableTxResult
	err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		persisted, pErr := tx.PluginPackage(origRow.Name)
		if pErr != nil {
			return pErr
		}
		if persisted.Enabled != origRow.Enabled || persisted.Epoch != origRow.Epoch || persisted.EffectiveOrigin() != origRow.EffectiveOrigin() || persisted.Digest != origRow.Digest {
			return errors.ErrConflict.Newf("Plugin %q lifecycle or state changed during undo; reload and retry", origRow.Name)
		}
		var prevSchema jsontext.Value
		if pm, decErr := persisted.Manifest.Decode[model.PluginManifest](); decErr == nil {
			prevSchema = pm.ConfigSchema
		}
		nextUserCfg, nextSecretKeys, secretsChanged, recErr := reconcileSecretKeys(prevSchema, prevBundle.Manifest.ConfigSchema, persisted.UserConfig, persisted.SecretKeysJSON)
		if recErr != nil {
			return recErr
		}
		nextRow := persisted
		nextRow.Manifest = manifestJSON
		nextRow.Digest = prevDigest
		nextRow.UpdatedAt = now
		if err := tx.SavePlugin(nextRow, prevBundle, reserved); err != nil {
			return err
		}
		if !nextRow.Enabled || !prevBundle.Manifest.HasPermission(model.PluginPermExec) {
			if err := tx.StopAllPluginServices(nextRow.Name, now); err != nil {
				return err
			}
		} else {
			if err := tx.RefreshRunningPluginServicesDigest(nextRow.Name, prevDigest, now); err != nil {
				return err
			}
		}
		if secretsChanged {
			if err := tx.SavePluginSecretState(nextRow.Name, nextUserCfg, nextSecretKeys); err != nil {
				return err
			}
			nextRow.UserConfig = nextUserCfg
			nextRow.SecretKeysJSON = nextSecretKeys
		}
		var sErr error
		botStops, sErr = syncPluginAutomationBundleTx(tx, nextRow.Name, prevBundle, now, s.isPackageEffectivelyActive(nextRow, prevBundle), false)
		if sErr != nil {
			return sErr
		}
		savedRow = nextRow
		return nil
	})
	if err != nil {
		restoreDiskErr := restoreBundleOnDisk(targetDir, oldBundle, prevBundle)
		_, restoreHeadErr := runGit(context.Background(), gitBin, targetDir, "reset", "--soft", origHead)
		_, restoreIdxErr := runGitLiteral(context.Background(), gitBin, targetDir, resetArgs...)
		s.evictBundle(origRow.Name)
		if len(stoppedServices) > 0 {
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), origRow.Name, stoppedServices)
		}
		return model.PluginUndoResult{}, errors.Join(err, restoreDiskErr, restoreHeadErr, restoreIdxErr)
	}
	s.finishBotStopCascade(ctx, botStops)
	row = savedRow

	sig, sigOK := statDirectory(targetDir, s.statMeta)
	entry := buildCachedBundle(row, targetDir, prevBundle, prevDigest, sig, sigOK, s.nowTime())
	s.mu.Lock()
	if s.bundles == nil {
		s.bundles = map[string]*cachedBundle{}
	}
	s.bundles[row.Name] = entry
	s.cacheGen++
	if !row.Enabled || !prevBundle.Manifest.HasPermission(model.PluginPermExec) {
		s.markPackageServicesDesiredStoppedLocked(row.Name)
	}
	s.mu.Unlock()
	if row.Enabled && prevBundle.Manifest.HasPermission(model.PluginPermExec) {
		s.resumeManagedServicesForPackage(context.WithoutCancel(ctx), row.Name)
	}
	if uiSnap.digest != "" {
		s.recordLastGoodUI(row.Name, prevBundle, uiSnap, builtDocs)
	}
	s.clearViewError(row.Name)
	s.touchWatchedPackage(row.Name, sig, prevDigest)

	s.publishChanged(ctx, model.PluginChanged{
		Name:     row.Name,
		Enabled:  row.Enabled,
		Digest:   prevDigest,
		UIDigest: uiSnap.digest,
	}, row.EffectiveVisibility(prevBundle.Manifest), now)

	return model.PluginUndoResult{
		Name:     row.Name,
		Digest:   prevDigest,
		UIDigest: uiSnap.digest,
		CanUndo:  gitCanUndo(ctx, targetDir),
	}, nil
}

func decodePinnedPages(raw sqltype.JSON) []string {
	if len(raw.Bytes()) == 0 {
		return nil
	}
	pages, err := raw.Decode[[]string]()
	if err != nil {
		return nil
	}
	return pages
}

func decodeAcceptedMounts(raw sqltype.JSON) model.PluginAcceptedMounts {
	if len(raw.Bytes()) == 0 {
		return model.PluginAcceptedMounts{}
	}
	mounts, err := raw.Decode[model.PluginAcceptedMounts]()
	if err != nil {
		return model.PluginAcceptedMounts{}
	}
	return mounts
}

func sameStringSliceSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa := slices.Clone(a)
	sb := slices.Clone(b)
	slices.Sort(sa)
	slices.Sort(sb)
	return slices.Equal(sa, sb)
}

func filterEffectiveAcceptedMounts(ui *model.PluginUI, stored model.PluginAcceptedMounts) model.PluginAcceptedMounts {
	if ui == nil {
		return model.PluginAcceptedMounts{}
	}
	panelByID := make(map[string]model.PluginUIPanel, len(ui.Panels))
	for _, p := range ui.Panels {
		panelByID[p.ID] = p
	}
	actionByID := make(map[string]model.PluginUIAction, len(ui.Actions))
	for _, a := range ui.Actions {
		actionByID[a.ID] = a
	}
	var out model.PluginAcceptedMounts
	for _, m := range stored.Panels {
		decl, ok := panelByID[m.PanelID]
		if !ok || decl.Slot != m.Slot || !sameStringSliceSet(decl.ChannelTypes, m.ChannelTypes) {
			continue
		}
		out.Panels = append(out.Panels, model.PluginAcceptedPanelMount{
			PanelID:      m.PanelID,
			Slot:         m.Slot,
			ChannelTypes: slices.Clone(decl.ChannelTypes),
		})
	}
	for _, m := range stored.Actions {
		decl, ok := actionByID[m.ActionID]
		if !ok || decl.Placement != m.Placement || !sameStringSliceSet(decl.ChannelTypes, m.ChannelTypes) {
			continue
		}
		out.Actions = append(out.Actions, model.PluginAcceptedActionMount{
			ActionID:     m.ActionID,
			Placement:    m.Placement,
			ChannelTypes: slices.Clone(decl.ChannelTypes),
		})
	}
	return out
}

func defaultStandalonePinnedPages(ui *model.PluginUI) []string {
	if ui == nil || len(ui.Pages) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range ui.Pages {
		if p.Replaces != "" || p.ID == "" || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		out = append(out, p.ID)
	}
	return out
}

func (s *Service) defaultPinnedPagesJSON(ctx context.Context, ui *model.PluginUI) (sqltype.JSON, error) {
	if !s.loadPluginSettings(ctx).EffectivePinNewPagesDefault() {
		return sqltype.JSON{}, nil
	}
	pages := defaultStandalonePinnedPages(ui)
	if len(pages) == 0 {
		return sqltype.JSON{}, nil
	}
	return sqltype.EncodeJSON(pages)
}

func filterEffectivePinnedPages(ui *model.PluginUI, stored []string) []string {
	if ui == nil || len(stored) == 0 {
		return nil
	}
	pageIDs := make(map[string]bool, len(ui.Pages))
	for _, p := range ui.Pages {
		pageIDs[p.ID] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, id := range stored {
		if pageIDs[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// SetPinnedPages persists sidebar-pinned page IDs for a package into pinned_pages_json.
func (s *Service) SetPinnedPages(ctx context.Context, name string, pages []string) (model.PluginPinResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginPinResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginPinResult{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	row, manifest, embedded, reserved, err := s.configTarget(ctx, name)
	if err != nil {
		return model.PluginPinResult{}, err
	}
	declared := map[string]bool{}
	if manifest.UI != nil {
		for _, p := range manifest.UI.Pages {
			declared[p.ID] = true
		}
	}
	clean := make([]string, 0, len(pages))
	seen := map[string]bool{}
	for _, pageID := range pages {
		if !declared[pageID] {
			return model.PluginPinResult{}, errors.ErrInvalidArgument.New("Page not declared in plugin ui.pages: " + pageID)
		}
		if !seen[pageID] {
			seen[pageID] = true
			clean = append(clean, pageID)
		}
	}
	encoded, err := sqltype.EncodeJSON(clean)
	if err != nil {
		return model.PluginPinResult{}, err
	}
	err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		if embedded != nil {
			if _, lookupErr := tx.PluginPackage(name); errors.Is(lookupErr, errors.ErrNotFound) {
				merged, mErr := mergeBuiltinTx(tx, embedded.row)
				if mErr != nil {
					return mErr
				}
				now := sqltype.NormalizeTime(time.Now())
				if merged.CreatedAt.IsZero() {
					merged.CreatedAt = now
				}
				merged.UpdatedAt = now
				if err := tx.SavePlugin(merged, embedded.bundle, reserved); err != nil {
					return err
				}
			} else if lookupErr != nil {
				return lookupErr
			}
		}
		return tx.SavePluginPinnedPages(name, encoded)
	})
	if err != nil {
		return model.PluginPinResult{}, err
	}
	s.publishChanged(ctx, model.PluginChanged{Name: row.Name, Enabled: row.Enabled, Digest: row.Digest}, row.EffectiveVisibility(manifest), time.Now())
	return model.PluginPinResult{Name: row.Name, PinnedPages: clean}, nil
}

// SetAcceptedMounts validates and persists confirmed panel and action mounts into accepted_mounts_json.
func (s *Service) SetAcceptedMounts(ctx context.Context, name string, mounts model.PluginAcceptedMounts) (model.PluginMountsResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginMountsResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginMountsResult{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	row, manifest, embedded, reserved, err := s.configTarget(ctx, name)
	if err != nil {
		return model.PluginMountsResult{}, err
	}
	panelByID := map[string]model.PluginUIPanel{}
	actionByID := map[string]model.PluginUIAction{}
	if manifest.UI != nil {
		for _, p := range manifest.UI.Panels {
			panelByID[p.ID] = p
		}
		for _, a := range manifest.UI.Actions {
			actionByID[a.ID] = a
		}
	}
	var clean model.PluginAcceptedMounts
	seenPanels := map[string]bool{}
	for _, m := range mounts.Panels {
		decl, ok := panelByID[m.PanelID]
		if !ok {
			return model.PluginMountsResult{}, errors.ErrInvalidArgument.New("Panel not declared in plugin ui.panels: " + m.PanelID)
		}
		if m.Slot != "" && m.Slot != decl.Slot {
			return model.PluginMountsResult{}, errors.ErrInvalidArgument.Newf("Panel %s slot mismatch: got %q, declared %q", m.PanelID, m.Slot, decl.Slot)
		}
		if len(m.ChannelTypes) > 0 && !sameStringSliceSet(m.ChannelTypes, decl.ChannelTypes) {
			return model.PluginMountsResult{}, errors.ErrInvalidArgument.Newf("Panel %s channelTypes mismatch", m.PanelID)
		}
		if !seenPanels[m.PanelID] {
			seenPanels[m.PanelID] = true
			clean.Panels = append(clean.Panels, model.PluginAcceptedPanelMount{
				PanelID:      decl.ID,
				Slot:         decl.Slot,
				ChannelTypes: slices.Clone(decl.ChannelTypes),
			})
		}
	}
	seenActions := map[string]bool{}
	for _, m := range mounts.Actions {
		decl, ok := actionByID[m.ActionID]
		if !ok {
			return model.PluginMountsResult{}, errors.ErrInvalidArgument.New("Action not declared in plugin ui.actions: " + m.ActionID)
		}
		if m.Placement != "" && m.Placement != decl.Placement {
			return model.PluginMountsResult{}, errors.ErrInvalidArgument.Newf("Action %s placement mismatch: got %q, declared %q", m.ActionID, m.Placement, decl.Placement)
		}
		if len(m.ChannelTypes) > 0 && !sameStringSliceSet(m.ChannelTypes, decl.ChannelTypes) {
			return model.PluginMountsResult{}, errors.ErrInvalidArgument.Newf("Action %s channelTypes mismatch", m.ActionID)
		}
		if !seenActions[m.ActionID] {
			seenActions[m.ActionID] = true
			clean.Actions = append(clean.Actions, model.PluginAcceptedActionMount{
				ActionID:     decl.ID,
				Placement:    decl.Placement,
				ChannelTypes: slices.Clone(decl.ChannelTypes),
			})
		}
	}
	var encoded sqltype.JSON
	if len(clean.Panels) > 0 || len(clean.Actions) > 0 {
		encoded, err = sqltype.EncodeJSON(clean)
		if err != nil {
			return model.PluginMountsResult{}, err
		}
	}
	err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		if embedded != nil {
			if _, lookupErr := tx.PluginPackage(name); errors.Is(lookupErr, errors.ErrNotFound) {
				merged, mErr := mergeBuiltinTx(tx, embedded.row)
				if mErr != nil {
					return mErr
				}
				now := sqltype.NormalizeTime(time.Now())
				if merged.CreatedAt.IsZero() {
					merged.CreatedAt = now
				}
				merged.UpdatedAt = now
				if err := tx.SavePlugin(merged, embedded.bundle, reserved); err != nil {
					return err
				}
			} else if lookupErr != nil {
				return lookupErr
			}
		}
		return tx.SavePluginMounts(name, encoded)
	})
	if err != nil {
		return model.PluginMountsResult{}, err
	}
	s.publishChanged(ctx, model.PluginChanged{Name: row.Name, Enabled: row.Enabled, Digest: row.Digest}, row.EffectiveVisibility(manifest), time.Now())
	return model.PluginMountsResult{Name: row.Name, AcceptedMounts: clean}, nil
}
