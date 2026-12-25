package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

var hardcodedNodeIDPattern = regexp.MustCompile(`\bnode_[0-7][0-9a-hjkmnp-tv-z]{25}\b`)

func currentExportEngineConstraint() string {
	running := strings.TrimSpace(runningMorningVersion())
	if match := releaseSemverPattern.FindStringSubmatch(running); match != nil {
		if triple, ok := parseSemverTriple(match[1:4]); ok && (triple[0] > 0 || triple[1] > 0 || triple[2] > 0) {
			return fmt.Sprintf(">=%d.%d.%d", triple[0], triple[1], triple[2])
		}
	}
	return ">=0.9.0"
}

type exportTableOption struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

type exportTableField struct {
	Name        string         `json:"name"`
	Kind        string         `json:"kind"`
	Description string         `json:"description,omitempty"`
	Primary     bool           `json:"primary,omitempty"`
	Config      map[string]any `json:"config,omitempty"`
}

type exportTableIndex struct {
	Name   string   `json:"name"`
	Fields []string `json:"fields"`
}

type exportTableDefinition struct {
	Name     string             `json:"name,omitempty"`
	Fields   []exportTableField `json:"fields"`
	Indexes  []exportTableIndex `json:"indexes,omitempty"`
	FullText []string           `json:"fullText,omitempty"`
}

func serializeLiveTableTemplate(
	def model.TableDefinition,
	templatePathByNode map[base.WorkspaceNodeID]string,
	tplPath string,
) ([]byte, []string, error) {
	var warnings []string
	fieldNameByID := make(map[base.WorkspaceFieldID]string, len(def.Fields))
	for _, f := range def.Fields {
		fieldNameByID[f.ID] = f.Name
	}

	out := exportTableDefinition{
		Name:   def.Name,
		Fields: make([]exportTableField, 0, len(def.Fields)),
	}
	for _, f := range def.Fields {
		cfg := map[string]any{}
		switch f.Kind {
		case "number":
			if f.Config.Format != "" {
				cfg["format"] = f.Config.Format
			}
			if len(bytes.TrimSpace(f.Config.Decimals)) > 0 {
				var dec any
				if json.Unmarshal(f.Config.Decimals, &dec) == nil && dec != nil {
					cfg["decimals"] = dec
				}
			}
			if f.Config.Currency != "" {
				cfg["currency"] = f.Config.Currency
			}
		case "date":
			if f.Config.WithTime {
				cfg["withTime"] = true
			}
			if f.Config.Timezone != "" {
				cfg["timezone"] = f.Config.Timezone
			}
		case "select", "multiSelect":
			if len(f.Config.Options) > 0 {
				opts := make([]exportTableOption, 0, len(f.Config.Options))
				for _, opt := range f.Config.Options {
					opts = append(opts, exportTableOption{Name: opt.Name, Color: opt.Color})
				}
				cfg["options"] = opts
			}
		case "identity", "channel", "file":
			if f.Config.Multiple {
				cfg["multiple"] = true
			}
		case "relation":
			if targetTpl, ok := templatePathByNode[f.Config.Table]; ok {
				cfg["table"] = map[string]string{"template": targetTpl}
				if f.Config.Multiple {
					cfg["multiple"] = true
				}
			} else {
				warnings = append(warnings, fmt.Sprintf("template %s relation field %q points to external table %s and was omitted from portable template", tplPath, f.Name, f.Config.Table))
				continue
			}
		}
		if len(cfg) == 0 {
			cfg = nil
		}
		out.Fields = append(out.Fields, exportTableField{
			Name:        f.Name,
			Kind:        f.Kind,
			Description: f.Description,
			Primary:     f.Primary,
			Config:      cfg,
		})
	}
	if len(out.Fields) == 0 {
		out.Fields = []exportTableField{{Name: "Name", Kind: "text", Primary: true}}
	}
	if len(def.FullText) > 0 {
		for _, fid := range def.FullText {
			if name, ok := fieldNameByID[fid]; ok {
				out.FullText = append(out.FullText, name)
			}
		}
	}
	if len(def.Indexes) > 0 {
		for _, idx := range def.Indexes {
			names := make([]string, 0, len(idx.Fields))
			for _, fid := range idx.Fields {
				if name, ok := fieldNameByID[fid]; ok {
					names = append(names, name)
				}
			}
			if len(names) > 0 {
				out.Indexes = append(out.Indexes, exportTableIndex{Name: idx.Name, Fields: names})
			}
		}
	}
	raw, err := json.Marshal(out, json.Deterministic(true))
	return raw, warnings, err
}

func scrubManifestBindingDefaults(m model.PluginManifest) model.PluginManifest {
	if len(bytes.TrimSpace(m.ConfigSchema)) == 0 {
		return m
	}
	specs, err := parseConfigBindingSpecs(m.ConfigSchema)
	if err != nil || len(specs) == 0 {
		return m
	}
	if len(bytes.TrimSpace(m.Config)) > 0 {
		if cfgMap, decErr := decodeConfigObject(m.Config); decErr == nil && len(cfgMap) > 0 {
			changed := false
			for key := range specs {
				if _, ok := cfgMap[key]; ok {
					delete(cfgMap, key)
					changed = true
				}
			}
			if changed {
				if len(cfgMap) == 0 {
					m.Config = nil
				} else if encoded, encErr := marshalConfigMap(cfgMap); encErr == nil {
					m.Config = encoded
				}
			}
		}
	}
	var schemaDoc map[string]any
	if json.Unmarshal(m.ConfigSchema, &schemaDoc) == nil {
		if props, ok := schemaDoc["properties"].(map[string]any); ok {
			changed := false
			for key := range specs {
				if propMap, ok := props[key].(map[string]any); ok {
					if _, hasDef := propMap["default"]; hasDef {
						delete(propMap, "default")
						changed = true
					}
				}
			}
			if changed {
				if encoded, encErr := json.Marshal(schemaDoc, json.Deterministic(true)); encErr == nil {
					m.ConfigSchema = jsontext.Value(encoded)
				}
			}
		}
	}
	return m
}

type tableGeneralizationTarget struct {
	ref            boardSymbolicRef
	fieldAliasByID map[string]string
	fieldNameByID  map[string]string
}

func boardSymbolicTargetKey(ref boardSymbolicRef) string {
	if ref.Config != "" {
		return "$config:" + ref.Config
	}
	if ref.Template != "" {
		return "$template:" + ref.Template
	}
	return ""
}

func generalizeBoardForExport(
	pageID string,
	rawBoard []byte,
	targetsByNode map[base.WorkspaceNodeID]tableGeneralizationTarget,
	targetsBySymbol map[string]tableGeneralizationTarget,
) ([]byte, []string, error) {
	doc, err := parseBoardDocument(rawBoard)
	if err != nil {
		return nil, nil, err
	}
	var warnings []string
	outWidgets := make([]map[string]jsontext.Value, 0, len(doc.Widgets))
	for i, w := range doc.Widgets {
		cloned := make(map[string]jsontext.Value, len(w))
		for k, v := range w {
			cloned[k] = slices.Clone(v)
		}
		widgetTitle := fmt.Sprintf("widget#%d", i+1)
		if rawTitle, ok := cloned["title"]; ok {
			if t, ok := decodeJSONString(rawTitle); ok && strings.TrimSpace(t) != "" {
				widgetTitle = t
			}
		}
		var matchedTarget *tableGeneralizationTarget
		if rawTable, ok := cloned["tableID"]; ok {
			if symRef, isSym := parseBoardSymbolicRef(rawTable); isSym {
				if target, found := targetsBySymbol[boardSymbolicTargetKey(symRef)]; found {
					tCopy := target
					matchedTarget = &tCopy
				}
			} else if idStr, isStr := decodeJSONString(rawTable); isStr && strings.TrimSpace(idStr) != "" {
				tid := base.WorkspaceNodeID(idStr)
				if target, found := targetsByNode[tid]; found {
					refBytes, _ := json.Marshal(target.ref)
					cloned["tableID"] = jsontext.Value(refBytes)
					tCopy := target
					matchedTarget = &tCopy
				} else if tid.Validate() == nil {
					warnings = append(warnings, fmt.Sprintf("board %s widget %q references hardcoded local table %s (not bound via configSchema or templates)", pageID, widgetTitle, idStr))
				}
			}
		}

		generalizeField := func(rawField jsontext.Value, role string) jsontext.Value {
			if _, isSym := parseBoardSymbolicRef(rawField); isSym {
				return rawField
			}
			fid, isStr := decodeJSONString(rawField)
			if !isStr || strings.TrimSpace(fid) == "" {
				return rawField
			}
			if matchedTarget != nil {
				fieldSymbol := ""
				if alias, ok := matchedTarget.fieldAliasByID[fid]; ok && alias != "" {
					fieldSymbol = alias
				} else if name, ok := matchedTarget.fieldNameByID[fid]; ok && name != "" {
					fieldSymbol = name
				}
				if fieldSymbol != "" {
					fRef := matchedTarget.ref
					fRef.Field = fieldSymbol
					refBytes, _ := json.Marshal(fRef)
					return jsontext.Value(refBytes)
				}
			}
			if base.WorkspaceFieldID(fid).Validate() == nil {
				warnings = append(warnings, fmt.Sprintf("board %s widget %q %s references hardcoded local field %s which could not be generalized", pageID, widgetTitle, role, fid))
			}
			return rawField
		}

		for _, fieldKey := range []string{"fieldID", "groupByFieldID"} {
			if rawField, ok := cloned[fieldKey]; ok {
				cloned[fieldKey] = generalizeField(rawField, fieldKey)
			}
		}
		if rawFilter, ok := cloned["filter"]; ok {
			nextFilter, _ := rewriteFilterFields(rawFilter, func(fieldVal jsontext.Value) (jsontext.Value, bool) {
				return generalizeField(fieldVal, "filter.field"), true
			})
			cloned["filter"] = nextFilter
		}
		if rawView, ok := cloned["viewID"]; ok {
			if vid, isStr := decodeJSONString(rawView); isStr && strings.TrimSpace(vid) != "" {
				warnings = append(warnings, fmt.Sprintf("board %s widget %q references local table view %s which is not portable across instances", pageID, widgetTitle, vid))
			}
		}
		outWidgets = append(outWidgets, cloned)
	}
	doc.Widgets = outWidgets
	encoded, err := marshalBoardDocument(doc)
	return encoded, warnings, err
}

func isExportScannableCodeFile(filePath string) bool {
	switch strings.ToLower(path.Ext(filePath)) {
	case ".html", ".htm", ".js", ".mjs", ".ts", ".tsx", ".jsx":
		return true
	default:
		return false
	}
}

func scanExportHardcodedNodeWarnings(files map[string][]byte) []string {
	var warnings []string
	for _, filePath := range slices.Sorted(maps.Keys(files)) {
		if !isExportScannableCodeFile(filePath) {
			continue
		}
		matches := hardcodedNodeIDPattern.FindAllString(string(files[filePath]), -1)
		if len(matches) == 0 {
			continue
		}
		seen := map[string]bool{}
		unique := make([]string, 0, len(matches))
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				unique = append(unique, m)
			}
		}
		warnings = append(warnings, fmt.Sprintf("code file %s contains hardcoded local node ID(s): %s", filePath, strings.Join(unique, ", ")))
	}
	return warnings
}

func buildExportZip(bundle model.PluginBundle) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	manifestBytes, err := marshalManifestForDisk(bundle.Manifest)
	if err != nil {
		return nil, err
	}
	w, err := zw.Create("plugin.json")
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(manifestBytes); err != nil {
		return nil, err
	}
	for _, p := range slices.Sorted(maps.Keys(bundle.Files)) {
		fw, err := zw.Create(p)
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(bundle.Files[p]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildExportTarGz(bundle model.PluginBundle) ([]byte, error) {
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	manifestBytes, err := marshalManifestForDisk(bundle.Manifest)
	if err != nil {
		return nil, err
	}
	writeEntry := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := writeEntry("plugin.json", manifestBytes); err != nil {
		return nil, err
	}
	for _, p := range slices.Sorted(maps.Keys(bundle.Files)) {
		if err := writeEntry(p, bundle.Files[p]); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gzw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ExportPackage produces a sanitized, portable plugin bundle stripped of all user_config, secrets,
// bindings, pins, mounts, and business data rows. Live table templates are regenerated with column
// schemas only (0 rows), and board.json local table/field references are generalized to $config/$template.
func (s *Service) ExportPackage(ctx context.Context, name, format string) (model.PluginExportResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginExportResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginExportResult{}, errors.ErrInvalidArgument.New("Invalid plugin name")
	}
	format = strings.ToLower(strings.TrimSpace(cmp.Or(format, "json")))
	if format != "json" && format != "zip" && format != "tar.gz" {
		return model.PluginExportResult{}, errors.ErrInvalidArgument.New(`format must be "json", "zip", or "tar.gz"`)
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginExportResult{}, err
	}
	bundle, _, err := s.readBundleWithDigest(row)
	if err != nil {
		return model.PluginExportResult{}, err
	}

	cleanFiles := make(map[string][]byte, len(bundle.Files))
	for p, data := range bundle.Files {
		if scan.IsIgnoredPackagePath(p) {
			continue
		}
		cleanFiles[p] = slices.Clone(data)
	}

	sensitive := mergedSensitiveKeys(row, bundle.Manifest.ConfigSchema)
	cleanManifest := scrubManifestSecrets(bundle.Manifest, sensitive)
	cleanManifest = scrubManifestBindingDefaults(cleanManifest)
	if cleanManifest.Engines == nil || strings.TrimSpace(cleanManifest.Engines.Morning) == "" {
		cleanManifest.Engines = &model.PluginEngines{Morning: currentExportEngineConstraint()}
	}

	var warnings []string
	var regenerated []string
	targetsByNode := map[base.WorkspaceNodeID]tableGeneralizationTarget{}
	targetsBySymbol := map[string]tableGeneralizationTarget{}

	if s.store != nil {
		specs, _ := parseConfigBindingSpecs(cleanManifest.ConfigSchema)
		userOverrides, _ := decodeConfigObject(row.UserConfig.Bytes())
		effectiveTableGrants := make(map[string]parsedConfigBinding)
		for _, key := range slices.Sorted(maps.Keys(specs)) {
			spec := specs[key]
			if spec.Kind != bindingFormatTable {
				continue
			}
			evalRes := s.evaluateBindingKey(ctx, key, spec, specs, userOverrides)
			if evalRes.missing || len(evalRes.bindings) == 0 {
				continue
			}
			effectiveTableGrants[key] = evalRes.bindings[0]
		}

		err = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
			bindings, bErr := tx.PluginTemplates(row.Name, "")
			if bErr != nil {
				return bErr
			}
			tplByNode := make(map[base.WorkspaceNodeID]string, len(bindings))
			nodeByTpl := make(map[string]base.WorkspaceNodeID, len(bindings))
			for _, tb := range bindings {
				if tb.TableNodeID != "" {
					tplByNode[tb.TableNodeID] = tb.Template
					nodeByTpl[tb.Template] = tb.TableNodeID
				}
			}

			for _, tplPath := range cleanManifest.Templates {
				tableID, ok := nodeByTpl[tplPath]
				if !ok || tableID == "" {
					continue
				}
				defRow, dErr := tx.Definition(tableID)
				if dErr != nil {
					continue
				}
				def, decErr := defRow.Definition.Decode[model.TableDefinition]()
				if decErr != nil {
					continue
				}
				tplBytes, tplWarnings, serErr := serializeLiveTableTemplate(def, tplByNode, tplPath)
				if serErr != nil {
					return serErr
				}
				cleanFiles[tplPath] = tplBytes
				regenerated = append(regenerated, tplPath)
				warnings = append(warnings, tplWarnings...)

				fieldNames := make(map[string]string, len(def.Fields))
				for _, f := range def.Fields {
					fieldNames[string(f.ID)] = f.Name
				}
				target := tableGeneralizationTarget{
					ref:           boardSymbolicRef{Template: tplPath},
					fieldNameByID: fieldNames,
				}
				targetsByNode[tableID] = target
				targetsBySymbol[boardSymbolicTargetKey(target.ref)] = target
			}

			for _, key := range slices.Sorted(maps.Keys(effectiveTableGrants)) {
				grant := effectiveTableGrants[key]
				tid := base.WorkspaceNodeID(grant.ResourceID)
				fieldAliases := map[string]string{}
				for alias, fid := range grant.Fields {
					if fid != "" {
						fieldAliases[fid] = alias
					}
				}
				fieldNames := map[string]string{}
				if defRow, dErr := tx.Definition(tid); dErr == nil {
					if def, decErr := defRow.Definition.Decode[model.TableDefinition](); decErr == nil {
						for _, f := range def.Fields {
							fieldNames[string(f.ID)] = f.Name
						}
					}
				}
				target := tableGeneralizationTarget{
					ref:            boardSymbolicRef{Config: key},
					fieldAliasByID: fieldAliases,
					fieldNameByID:  fieldNames,
				}
				targetsBySymbol[boardSymbolicTargetKey(target.ref)] = target
				if _, alreadyTpl := targetsByNode[tid]; !alreadyTpl {
					targetsByNode[tid] = target
				}
			}
			return nil
		})
		if err != nil {
			return model.PluginExportResult{}, err
		}
	}

	if cleanManifest.UI != nil {
		processedBoards := map[string]bool{}
		for _, page := range cleanManifest.UI.Pages {
			if page.Board == "" || processedBoards[page.Board] {
				continue
			}
			processedBoards[page.Board] = true
			rawBoard, ok := cleanFiles[page.Board]
			if !ok {
				continue
			}
			genBytes, boardWarnings, gErr := generalizeBoardForExport(page.ID, rawBoard, targetsByNode, targetsBySymbol)
			if gErr != nil {
				return model.PluginExportResult{}, gErr
			}
			cleanFiles[page.Board] = genBytes
			warnings = append(warnings, boardWarnings...)
		}
	}

	warnings = append(warnings, scanExportHardcodedNodeWarnings(cleanFiles)...)

	exportedBundle := model.PluginBundle{
		Manifest: cleanManifest,
		Files:    cleanFiles,
	}
	if err := Validate(exportedBundle); err != nil {
		return model.PluginExportResult{}, err
	}

	ext := ".morning-plugin.json"
	zipBase64 := ""
	archiveBase64 := ""
	switch format {
	case "zip":
		ext = ".zip"
		zipBytes, zErr := buildExportZip(exportedBundle)
		if zErr != nil {
			return model.PluginExportResult{}, zErr
		}
		zipBase64 = base64.StdEncoding.EncodeToString(zipBytes)
		archiveBase64 = zipBase64
	case "tar.gz":
		ext = ".tar.gz"
		tgzBytes, tErr := buildExportTarGz(exportedBundle)
		if tErr != nil {
			return model.PluginExportResult{}, tErr
		}
		archiveBase64 = base64.StdEncoding.EncodeToString(tgzBytes)
	}
	verPart := cmp.Or(cleanManifest.Version, "local")
	filename := fmt.Sprintf("%s-%s%s", cleanManifest.Name, verPart, ext)
	return model.PluginExportResult{
		Name:                 cleanManifest.Name,
		Version:              cleanManifest.Version,
		Filename:             filename,
		Format:               format,
		Bundle:               exportedBundle,
		ZipBase64:            zipBase64,
		ArchiveBase64:        archiveBase64,
		RegeneratedTemplates: regenerated,
		Warnings:             warnings,
	}, nil
}
