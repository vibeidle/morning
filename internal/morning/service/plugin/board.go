package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/xlog"
)

type boardDocument struct {
	Version     int                         `json:"version"`
	Description string                      `json:"description,omitempty"`
	Widgets     []map[string]jsontext.Value `json:"widgets"`
}

type boardSymbolicRef struct {
	Config   string `json:"$config,omitempty"`
	Template string `json:"$template,omitempty"`
	Field    string `json:"field,omitempty"`
}

type rawBoardDocument struct {
	Version     jsontext.Value              `json:"version"`
	Description string                      `json:"description,omitempty"`
	Widgets     []map[string]jsontext.Value `json:"widgets"`
}

func parseBoardDocument(raw []byte) (boardDocument, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return boardDocument{Version: 1, Widgets: []map[string]jsontext.Value{}}, nil
	}
	var doc boardDocument
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return boardDocument{}, errors.ErrInvalidArgument.Wrap(err, "Invalid board.json document")
	}
	if doc.Version == 0 {
		doc.Version = 1
	}
	if doc.Version != 1 {
		return boardDocument{}, errors.ErrInvalidArgument.New("Unsupported board.json version; expected 1")
	}
	if doc.Widgets == nil {
		doc.Widgets = []map[string]jsontext.Value{}
	}
	for i, w := range doc.Widgets {
		if w == nil {
			return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d] must be an object", i)
		}
		var widgetID, widgetType string
		if rawID, ok := w["id"]; ok {
			_ = json.Unmarshal(rawID, &widgetID)
		}
		if rawType, ok := w["type"]; ok {
			_ = json.Unmarshal(rawType, &widgetType)
		}
		if strings.TrimSpace(widgetID) == "" || strings.TrimSpace(widgetType) == "" {
			return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d] requires id and type", i)
		}
		switch widgetType {
		case "kpi", "bar", "line", "table", "plugin":
		default:
			return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d] has unsupported type %q", i, widgetType)
		}
	}
	return doc, nil
}

func parseBoardDocumentStrict(raw []byte) (boardDocument, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return boardDocument{Version: 1, Widgets: []map[string]jsontext.Value{}}, nil
	}
	var rawDoc rawBoardDocument
	if err := json.Unmarshal(trimmed, &rawDoc); err != nil {
		return boardDocument{}, errors.ErrInvalidArgument.Wrap(err, "Invalid board.json document")
	}
	doc := boardDocument{
		Version:     1,
		Description: rawDoc.Description,
		Widgets:     rawDoc.Widgets,
	}
	if rawVer := bytes.TrimSpace(rawDoc.Version); len(rawVer) > 0 {
		if bytes.Equal(rawVer, []byte("null")) {
			return boardDocument{}, errors.ErrInvalidArgument.New("Unsupported board.json version; expected 1")
		}
		var ver int
		if err := json.Unmarshal(rawVer, &ver); err != nil || ver != 1 {
			return boardDocument{}, errors.ErrInvalidArgument.New("Unsupported board.json version; expected 1")
		}
		doc.Version = ver
	}
	if doc.Widgets == nil {
		doc.Widgets = []map[string]jsontext.Value{}
	}
	seenIDs := make(map[string]bool, len(doc.Widgets))
	for i, w := range doc.Widgets {
		if w == nil {
			return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d] must be an object", i)
		}
		var widgetID, widgetType string
		if rawID, ok := w["id"]; ok {
			if s, ok := decodeJSONString(rawID); ok {
				widgetID = s
			} else {
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].id must be a string", i)
			}
		}
		if rawType, ok := w["type"]; ok {
			if s, ok := decodeJSONString(rawType); ok {
				widgetType = s
			} else {
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].type must be a string", i)
			}
		}
		widgetID = strings.TrimSpace(widgetID)
		if widgetID == "" || widgetType == "" {
			return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d] requires non-empty id and type", i)
		}
		if seenIDs[widgetID] {
			return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d] has duplicate id %q", i, widgetID)
		}
		seenIDs[widgetID] = true
		switch widgetType {
		case "kpi", "bar", "line", "table", "plugin":
		default:
			return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d] has unsupported type %q (valid types: kpi, bar, line, table, plugin)", i, widgetType)
		}
		if rawTitle, ok := w["title"]; ok {
			trimTitle := bytes.TrimSpace(rawTitle)
			if len(trimTitle) == 0 || trimTitle[0] != '"' {
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].title must be a string", i)
			}
			var titleStr string
			if err := json.Unmarshal(trimTitle, &titleStr); err != nil {
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].title must be a string", i)
			}
		}
		if rawOp, ok := w["op"]; ok {
			trimOp := bytes.TrimSpace(rawOp)
			if len(trimOp) == 0 || trimOp[0] != '"' {
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].op must be a string (valid ops: count, countDistinct, sum, avg, min, max)", i)
			}
			var opStr string
			if err := json.Unmarshal(trimOp, &opStr); err != nil {
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].op must be a string (valid ops: count, countDistinct, sum, avg, min, max)", i)
			}
			switch opStr {
			case "count", "countDistinct", "sum", "avg", "min", "max":
			default:
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d] has unsupported op %q (valid ops: count, countDistinct, sum, avg, min, max)", i, opStr)
			}
		}
		if rawTable, ok := w["tableID"]; ok {
			trimTable := bytes.TrimSpace(rawTable)
			if len(trimTable) == 0 {
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].tableID must be a library node ID or $config/$template reference", i)
			}
			switch trimTable[0] {
			case '"':
				var idStr string
				if err := json.Unmarshal(trimTable, &idStr); err != nil {
					return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].tableID must be a valid library node ID", i)
				}
				if idStr == "" || base.LibraryNodeID(idStr).Validate() != nil {
					return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].tableID %q is not a valid library node ID (use a node ID or {\"$config\": \"...\"} / {\"$template\": \"...\"})", i, idStr)
				}
			case '{':
				if _, ok := parseBoardSymbolicRef(trimTable); !ok {
					return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].tableID object must be a valid {\"$config\": \"...\"} or {\"$template\": \"...\"} reference", i)
				}
			default:
				return boardDocument{}, errors.ErrInvalidArgument.Newf("board.json widgets[%d].tableID must be a library node ID string or $config/$template reference object", i)
			}
		}
	}
	return doc, nil
}

func validateBoardFiles(b model.PluginBundle) error {
	if b.Manifest.UI == nil {
		return nil
	}
	for _, page := range b.Manifest.UI.Pages {
		if page.Board == "" {
			continue
		}
		raw, ok := b.Files[page.Board]
		if !ok {
			return errors.ErrInvalidArgument.New("Missing board file: " + page.Board)
		}
		if _, err := parseBoardDocumentStrict(raw); err != nil {
			return err
		}
	}
	return nil
}

func marshalBoardDocument(doc boardDocument) ([]byte, error) {
	if doc.Version == 0 {
		doc.Version = 1
	}
	if doc.Widgets == nil {
		doc.Widgets = []map[string]jsontext.Value{}
	}
	return json.Marshal(doc, json.Deterministic(true))
}

func parseBoardSymbolicRef(raw jsontext.Value) (boardSymbolicRef, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return boardSymbolicRef{}, false
	}
	var ref boardSymbolicRef
	if err := json.Unmarshal(trimmed, &ref, json.RejectUnknownMembers(true)); err != nil {
		return boardSymbolicRef{}, false
	}
	if (ref.Config == "") == (ref.Template == "") {
		return boardSymbolicRef{}, false
	}
	return ref, true
}

func decodeJSONString(raw jsontext.Value) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func encodeJSONString(s string) jsontext.Value {
	b, _ := json.Marshal(s)
	return jsontext.Value(b)
}

func (s *Service) resolveBoardTableField(tx *db.LibraryTx, tableID base.LibraryNodeID, fieldRef string) (string, bool) {
	if tableID == "" || fieldRef == "" || tx == nil {
		return "", false
	}
	defRow, err := tx.Definition(tableID)
	if err != nil {
		return "", false
	}
	def, err := defRow.Definition.Decode[model.TableDefinition]()
	if err != nil {
		return "", false
	}
	for _, f := range def.Fields {
		if string(f.ID) == fieldRef || strings.EqualFold(f.Name, fieldRef) {
			return string(f.ID), true
		}
	}
	return "", false
}

func rewriteFilterFields(raw jsontext.Value, rewriteField func(jsontext.Value) (jsontext.Value, bool)) (jsontext.Value, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return raw, true
	}
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return raw, true
	}
	allOK := true
	if rawField, ok := obj["field"]; ok {
		next, resolved := rewriteField(rawField)
		if !resolved {
			allOK = false
		} else {
			obj["field"] = next
		}
	}
	for _, key := range []string{"and", "or"} {
		if rawList, ok := obj[key]; ok {
			var list []jsontext.Value
			if json.Unmarshal(rawList, &list) == nil {
				for i, item := range list {
					nextItem, itemOK := rewriteFilterFields(item, rewriteField)
					if !itemOK {
						allOK = false
					}
					list[i] = nextItem
				}
				if encoded, err := json.Marshal(list, json.Deterministic(true)); err == nil {
					obj[key] = jsontext.Value(encoded)
				}
			}
		}
	}
	if rawNot, ok := obj["not"]; ok {
		nextNot, notOK := rewriteFilterFields(rawNot, rewriteField)
		if !notOK {
			allOK = false
		}
		obj["not"] = nextNot
	}
	encoded, err := json.Marshal(obj, json.Deterministic(true))
	if err != nil {
		return raw, allOK
	}
	return jsontext.Value(encoded), allOK
}

func (s *Service) resolveBoardDocument(
	ctx context.Context,
	row model.PluginPackage,
	manifest model.PluginManifest,
	raw []byte,
) (jsontext.Value, bool, []string, error) {
	doc, err := parseBoardDocument(raw)
	if err != nil {
		return nil, false, nil, err
	}
	specs, _ := parseConfigBindingSpecs(manifest.ConfigSchema)
	userOverrides, _ := decodeConfigObject(row.UserConfig.Bytes())

	effectiveConfigBindings := map[string]parsedConfigBinding{}
	for key, spec := range specs {
		if spec.Kind != bindingFormatTable && spec.Kind != bindingFormatField {
			continue
		}
		evalRes := s.evaluateBindingKey(ctx, key, spec, specs, userOverrides)
		if evalRes.missing || len(evalRes.bindings) == 0 {
			continue
		}
		effectiveConfigBindings[key] = evalRes.bindings[0]
	}

	templateTables := map[string]base.LibraryNodeID{}
	var missing []string
	missingSeen := map[string]bool{}
	addMissing := func(token string) {
		if !missingSeen[token] {
			missingSeen[token] = true
			missing = append(missing, token)
		}
	}

	resolvedWidgets := make([]map[string]jsontext.Value, 0, len(doc.Widgets))
	err = s.store.LibraryRead(ctx, func(tx *db.LibraryTx) error {
		bindings, bErr := tx.PluginTemplates(row.Name, "")
		if bErr == nil {
			for _, tb := range bindings {
				if tb.TableNodeID != "" {
					templateTables[tb.Template] = tb.TableNodeID
				}
			}
		}

		resolveTableRef := func(ref boardSymbolicRef) (base.LibraryNodeID, map[string]string, bool) {
			if ref.Template != "" {
				nodeID, ok := templateTables[ref.Template]
				if !ok || nodeID == "" {
					addMissing("$template:" + ref.Template)
					return "", nil, false
				}
				if _, nErr := tx.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: nodeID}}); nErr != nil {
					addMissing("$template:" + ref.Template)
					return "", nil, false
				}
				return nodeID, nil, true
			}
			grant, ok := effectiveConfigBindings[ref.Config]
			if !ok {
				addMissing("$config:" + ref.Config)
				return "", nil, false
			}
			nodeID := base.LibraryNodeID(grant.ResourceID)
			if _, nErr := tx.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: nodeID}}); nErr != nil {
				addMissing("$config:" + ref.Config)
				return "", nil, false
			}
			return nodeID, grant.Fields, true
		}

		resolveFieldRef := func(ref boardSymbolicRef, fallbackTable base.LibraryNodeID) (string, bool) {
			if ref.Config != "" && ref.Field == "" {
				spec, hasSpec := specs[ref.Config]
				grant, hasGrant := effectiveConfigBindings[ref.Config]
				if hasSpec && spec.Kind == bindingFormatField && hasGrant {
					if fid := grant.Fields["field"]; fid != "" {
						return fid, true
					}
				}
				addMissing("$config:" + ref.Config)
				return "", false
			}
			tableID, fieldsMap, ok := resolveTableRef(ref)
			if !ok {
				if fallbackTable != "" && ref.Field != "" {
					if fid, found := s.resolveBoardTableField(tx, fallbackTable, ref.Field); found {
						return fid, true
					}
				}
				return "", false
			}
			if ref.Field != "" {
				if fid, ok := fieldsMap[ref.Field]; ok && fid != "" {
					return fid, true
				}
				if fid, ok := s.resolveBoardTableField(tx, tableID, ref.Field); ok {
					return fid, true
				}
				if ref.Config != "" {
					addMissing("$config:" + ref.Config + "." + ref.Field)
				} else {
					addMissing("$template:" + ref.Template + "." + ref.Field)
				}
				return "", false
			}
			return "", false
		}

		for _, widget := range doc.Widgets {
			cloned := make(map[string]jsontext.Value, len(widget))
			for k, v := range widget {
				cloned[k] = slices.Clone(v)
			}
			var resolvedTableID base.LibraryNodeID
			if rawTable, ok := cloned["tableID"]; ok {
				if ref, isSym := parseBoardSymbolicRef(rawTable); isSym {
					tableID, _, ok := resolveTableRef(ref)
					if ok {
						resolvedTableID = tableID
						cloned["tableID"] = encodeJSONString(string(tableID))
					} else {
						delete(cloned, "tableID")
					}
				} else if idStr, isStr := decodeJSONString(rawTable); isStr && base.LibraryNodeID(idStr).Validate() == nil {
					resolvedTableID = base.LibraryNodeID(idStr)
				}
			}
			for _, fieldKey := range []string{"fieldID", "groupByFieldID"} {
				if rawField, ok := cloned[fieldKey]; ok {
					if ref, isSym := parseBoardSymbolicRef(rawField); isSym {
						if fid, ok := resolveFieldRef(ref, resolvedTableID); ok {
							cloned[fieldKey] = encodeJSONString(fid)
						} else {
							delete(cloned, fieldKey)
						}
					}
				}
			}
			if rawFilter, ok := cloned["filter"]; ok {
				resolvedFilter, filterOK := rewriteFilterFields(rawFilter, func(fieldVal jsontext.Value) (jsontext.Value, bool) {
					if ref, isSym := parseBoardSymbolicRef(fieldVal); isSym {
						if fid, ok := resolveFieldRef(ref, resolvedTableID); ok {
							return encodeJSONString(fid), true
						}
						return fieldVal, false
					}
					return fieldVal, true
				})
				if filterOK {
					cloned["filter"] = resolvedFilter
				} else {
					delete(cloned, "filter")
				}
			}
			resolvedWidgets = append(resolvedWidgets, cloned)
		}
		return nil
	})
	if err != nil {
		return nil, false, nil, err
	}
	resolvedDoc := boardDocument{
		Version:     doc.Version,
		Description: doc.Description,
		Widgets:     resolvedWidgets,
	}
	encoded, err := marshalBoardDocument(resolvedDoc)
	if err != nil {
		return nil, false, nil, err
	}
	slices.Sort(missing)
	return jsontext.Value(encoded), len(missing) > 0, missing, nil
}

func findBoardPage(manifest model.PluginManifest, pageID string) (int, model.PluginUIPage, error) {
	if manifest.UI == nil {
		return -1, model.PluginUIPage{}, errors.ErrNotFound.New("Plugin has no UI pages")
	}
	for i, page := range manifest.UI.Pages {
		if page.ID == pageID {
			if page.Board == "" {
				return -1, model.PluginUIPage{}, errors.ErrInvalidArgument.New("Page " + pageID + " is not a declarative board page")
			}
			return i, page, nil
		}
	}
	return -1, model.PluginUIPage{}, errors.ErrNotFound.New("Plugin page not found: " + pageID)
}

func allocateUnusedEntryPath(files map[string][]byte, pageID string) (string, error) {
	candidates := make([]string, 0, 102)
	if pageID == "main" {
		candidates = append(candidates, "index.html")
	} else {
		candidates = append(candidates, pageID+".html")
	}
	candidates = append(candidates, "pages/"+pageID+".html")
	for i := 2; i <= 99; i++ {
		candidates = append(candidates, fmt.Sprintf("pages/%s-%d.html", pageID, i))
	}
	for _, cand := range candidates {
		if _, exists := files[cand]; !exists {
			return cand, nil
		}
	}
	return "", errors.ErrConflict.New("Cannot allocate unused HTML entry path for page " + pageID)
}

// GetBoard loads a plugin page's declarative board.json, verifies caller visibility, and resolves $config/$template refs.
func (s *Service) GetBoard(ctx context.Context, name, pageID string) (model.PluginBoardResult, error) {
	ctx, principal, err := s.viewCallerContext(ctx)
	if err != nil {
		return model.PluginBoardResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginBoardResult{}, errors.ErrInvalidArgument.New("Invalid plugin name")
	}
	if !uiIDPattern.MatchString(pageID) {
		return model.PluginBoardResult{}, errors.ErrInvalidArgument.New("Invalid page ID")
	}
	row, cached, err := s.viewBundle(ctx, name)
	if err != nil {
		if !principal.IsAdmin() && (errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable)) {
			return model.PluginBoardResult{}, errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
		}
		return model.PluginBoardResult{}, err
	}
	bundle := cached.bundle
	if !principal.IsAdmin() && row.EffectiveVisibility(bundle.Manifest) != model.PluginVisibilityAll {
		return model.PluginBoardResult{}, errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
	}
	if row.IsLiveDirectory() {
		s.renewWatch(name)
	}
	_, page, err := findBoardPage(bundle.Manifest, pageID)
	if err != nil {
		return model.PluginBoardResult{}, err
	}
	rawBoard, ok := bundle.Files[page.Board]
	if !ok {
		return model.PluginBoardResult{}, errors.ErrNotFound.New("Board file is missing: " + page.Board)
	}
	doc, err := parseBoardDocument(rawBoard)
	if err != nil {
		return model.PluginBoardResult{}, err
	}
	canonicalRaw, err := marshalBoardDocument(doc)
	if err != nil {
		return model.PluginBoardResult{}, err
	}
	resolvedBoard, bindingRequired, missing, err := s.resolveBoardDocument(ctx, row, bundle.Manifest, canonicalRaw)
	if err != nil {
		return model.PluginBoardResult{}, err
	}
	var uiDigest string
	if snap, snapErr := cached.uiSnapshot(); snapErr == nil {
		uiDigest = snap.digest
	}
	origin := row.EffectiveOrigin()
	editable := principal.IsAdmin() && (origin == model.PluginOriginLocal || origin == model.PluginOriginDev)
	return model.PluginBoardResult{
		Name:            row.Name,
		PageID:          page.ID,
		BoardPath:       page.Board,
		Origin:          origin,
		Editable:        editable,
		Digest:          cached.digest,
		UIDigest:        uiDigest,
		Board:           jsontext.Value(canonicalRaw),
		ResolvedBoard:   resolvedBoard,
		BindingRequired: bindingRequired,
		MissingBindings: missing,
	}, nil
}

// PutBoard atomically overwrites board.json for a local or dev plugin guarded by ifMatchDigest.
func (s *Service) PutBoard(ctx context.Context, name, pageID string, in model.PluginBoardWriteInput) (model.PluginBoardWriteResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginBoardWriteResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginBoardWriteResult{}, errors.ErrInvalidArgument.New("Invalid plugin name")
	}
	if !uiIDPattern.MatchString(pageID) {
		return model.PluginBoardWriteResult{}, errors.ErrInvalidArgument.New("Invalid page ID")
	}
	if strings.TrimSpace(in.IfMatchDigest) == "" {
		return model.PluginBoardWriteResult{}, errors.ErrInvalidArgument.New("ifMatchDigest is required")
	}
	doc, err := parseBoardDocumentStrict(in.Board)
	if err != nil {
		return model.PluginBoardWriteResult{}, err
	}
	boardBytes, err := marshalBoardDocument(doc)
	if err != nil {
		return model.PluginBoardWriteResult{}, err
	}

	releasePkg, err := s.acquirePackageLock(ctx, name)
	if err != nil {
		return model.PluginBoardWriteResult{}, err
	}
	defer releasePkg()

	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginBoardWriteResult{}, err
	}
	origin := row.EffectiveOrigin()
	if origin != model.PluginOriginLocal && origin != model.PluginOriginDev {
		return model.PluginBoardWriteResult{}, errors.ErrPermissionDenied.New("Fork this plugin to a local copy before editing its board")
	}
	oldBundle, diskDigest, err := s.readBundleWithDigest(row)
	if err != nil {
		return model.PluginBoardWriteResult{}, err
	}
	if in.IfMatchDigest != diskDigest {
		return model.PluginBoardWriteResult{}, errors.ErrConflict.Newf("Plugin %q board changed on disk (current digest: %s); reload and retry", row.Name, diskDigest)
	}
	_, page, err := findBoardPage(oldBundle.Manifest, pageID)
	if err != nil {
		return model.PluginBoardWriteResult{}, err
	}

	candidate := model.PluginBundle{
		Manifest: oldBundle.Manifest,
		Files:    make(map[string][]byte, len(oldBundle.Files)),
	}
	for k, v := range oldBundle.Files {
		candidate.Files[k] = slices.Clone(v)
	}
	candidate.Files[page.Board] = boardBytes

	if err := s.validatePackage(ctx, candidate, row.PoolNodeID); err != nil {
		return model.PluginBoardWriteResult{}, err
	}
	uiSnap, builtDocs, err := s.validateViewBundle(ctx, candidate)
	if err != nil {
		return model.PluginBoardWriteResult{}, err
	}
	newDigest := bundleDigest(candidate)
	targetDir := s.packageDirectory(row)
	if err := s.writeBundleInPlaceAtomic(targetDir, oldBundle, candidate); err != nil {
		return model.PluginBoardWriteResult{}, err
	}

	now := sqltype.NormalizeTime(time.Now())
	manifestJSON, err := sqltype.EncodeJSON(candidate.Manifest)
	if err != nil {
		_ = restoreBundleOnDisk(targetDir, oldBundle, candidate)
		return model.PluginBoardWriteResult{}, err
	}
	_, reserved, _, err := s.builtins()
	if err != nil {
		_ = restoreBundleOnDisk(targetDir, oldBundle, candidate)
		return model.PluginBoardWriteResult{}, err
	}
	var savedRow model.PluginPackage
	var botStops []db.BotDisableTxResult
	err = s.store.LibraryWrite(ctx, func(tx *db.LibraryTx) error {
		persisted, pErr := tx.PluginPackage(row.Name)
		if pErr != nil {
			return pErr
		}
		persisted.Manifest = manifestJSON
		persisted.Digest = newDigest
		persisted.UpdatedAt = now
		if err := tx.SavePlugin(persisted, candidate, reserved); err != nil {
			return err
		}
		var sErr error
		botStops, sErr = syncPluginAutomationBundleTx(tx, persisted.Name, candidate, now, s.isPackageEffectivelyActive(persisted, candidate), false)
		if sErr != nil {
			return sErr
		}
		savedRow = persisted
		return nil
	})
	if err != nil {
		restoreErr := restoreBundleOnDisk(targetDir, oldBundle, candidate)
		return model.PluginBoardWriteResult{}, errors.Join(err, restoreErr)
	}
	s.finishBotStopCascade(ctx, botStops)
	if origin == model.PluginOriginLocal && hasGitDir(targetDir) {
		_ = gitCommitChangedPaths(ctx, targetDir, candidate, []string{page.Board}, "Update board "+page.ID)
	}

	sig, sigOK := statDirectory(targetDir, s.statMeta)
	entry := buildCachedBundle(savedRow, targetDir, candidate, newDigest, sig, sigOK, s.nowTime())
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

	s.publishChanged(ctx, model.PluginChanged{
		Name:     row.Name,
		Enabled:  savedRow.Enabled,
		Digest:   newDigest,
		UIDigest: uiSnap.digest,
	}, savedRow.EffectiveVisibility(candidate.Manifest), now)

	return model.PluginBoardWriteResult{
		Name:     row.Name,
		PageID:   page.ID,
		Digest:   newDigest,
		UIDigest: uiSnap.digest,
		Board:    jsontext.Value(boardBytes),
	}, nil
}

func compileBoardToHTML(pageTitle string, symbolicBoardJSON []byte) string {
	escapedTitle := html.EscapeString(cmp.Or(pageTitle, "Dashboard"))
	safeJSON := strings.ReplaceAll(string(symbolicBoardJSON), "</", `<\/`)
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />
<title>%s</title>
<style>
  :root { color-scheme: light dark; }
  body {
    margin: 0;
    padding: 16px 20px;
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    background: var(--morning-background, #ffffff);
    color: var(--morning-foreground, #111827);
  }
  .board-header {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 12px;
    margin-bottom: 16px;
  }
  .board-title { margin: 0; font-size: 18px; font-weight: 600; }
  .board-desc { margin: 4px 0 0; font-size: 13px; color: var(--morning-muted-foreground, #6b7280); }
  .board-grid {
    display: grid;
    grid-template-columns: repeat(12, minmax(0, 1fr));
    gap: 16px;
  }
  .widget-card {
    background: var(--morning-card, #ffffff);
    border: 1px solid var(--morning-border, #e5e7eb);
    border-radius: var(--morning-radius-card, 12px);
    padding: 14px 16px;
    min-width: 0;
  }
  .widget-title {
    margin: 0 0 10px;
    font-size: 13px;
    font-weight: 600;
    color: var(--morning-foreground, #111827);
  }
  .kpi-value {
    font-size: 28px;
    font-weight: 700;
    font-variant-numeric: tabular-nums;
    margin: 6px 0;
  }
  .widget-empty {
    font-size: 12px;
    color: var(--morning-muted-foreground, #6b7280);
    padding: 12px 0;
  }
</style>
</head>
<body>
<header class="board-header">
  <div>
    <h1 class="board-title">%s</h1>
    <p id="board-desc" class="board-desc"></p>
  </div>
</header>
<main id="board-grid" class="board-grid"></main>
<script type="application/json" id="board-spec">%s</script>
<script type="module">
const spec = JSON.parse(document.getElementById("board-spec").textContent || "{}");
const descEl = document.getElementById("board-desc");
if (spec.description) {
  descEl.textContent = spec.description;
} else {
  descEl.remove();
}
const grid = document.getElementById("board-grid");

function renderEmpty(el, text) {
  const div = document.createElement("div");
  div.className = "widget-empty";
  div.textContent = text;
  el.appendChild(div);
}

function resolveTableID(raw, ctx) {
  if (typeof raw === "string") return raw;
  if (!raw || typeof raw !== "object") return "";
  if (typeof raw.$config === "string") {
    const entry = ctx && ctx.pluginConfig ? ctx.pluginConfig[raw.$config] : null;
    if (entry && typeof entry === "object" && typeof entry.table === "string") return entry.table;
    return "";
  }
  if (typeof raw.$template === "string") {
    const tpl = ctx && ctx.pluginTemplates ? ctx.pluginTemplates[raw.$template] : "";
    return typeof tpl === "string" ? tpl : "";
  }
  return "";
}

function resolveFieldID(raw, schema, ctx) {
  if (typeof raw === "string") return raw;
  if (!raw || typeof raw !== "object") return "";
  const fields = Array.isArray(schema && schema.fields) ? schema.fields : [];
  if (typeof raw.$config === "string") {
    const entry = ctx && ctx.pluginConfig ? ctx.pluginConfig[raw.$config] : null;
    if (entry && typeof entry === "object") {
      if (!raw.field && typeof entry.field === "string") return entry.field;
      if (raw.field && entry.fields && typeof entry.fields[raw.field] === "string") {
        return entry.fields[raw.field];
      }
    }
  }
  if (typeof raw.field === "string") {
    const lower = raw.field.toLowerCase();
    const match = fields.find((f) => f.id === raw.field || (typeof f.name === "string" && f.name.toLowerCase() === lower));
    if (match) return match.id;
  }
  return "";
}

function resolveFilter(raw, schema, ctx) {
  if (!raw || typeof raw !== "object") return raw;
  const copy = { ...raw };
  if (copy.field !== undefined) {
    const resolved = resolveFieldID(copy.field, schema, ctx);
    if (!resolved) return undefined;
    copy.field = resolved;
  }
  for (const key of ["and", "or"]) {
    if (Array.isArray(copy[key])) {
      copy[key] = copy[key].map((item) => resolveFilter(item, schema, ctx)).filter(Boolean);
    }
  }
  if (copy.not && typeof copy.not === "object") {
    copy.not = resolveFilter(copy.not, schema, ctx);
  }
  return copy;
}

async function renderWidget(widget, ctx) {
  const card = document.createElement("section");
  card.className = "widget-card mk-card";
  const span = Math.max(1, Math.min(12, Number(widget.span) || 6));
  card.style.gridColumn = "span " + span + " / span " + span;

  const h2 = document.createElement("h2");
  h2.className = "widget-title";
  h2.textContent = widget.title || widget.type;
  card.appendChild(h2);

  const body = document.createElement("div");
  card.appendChild(body);
  grid.appendChild(card);

  const tableID = resolveTableID(widget.tableID, ctx);
  if (!tableID || !window.morning || !window.morning.table) {
    renderEmpty(body, tableID ? "Waiting for Morning table bridge..." : "Table binding required.");
    return;
  }

  try {
    const schema = await window.morning.table.getSchema(tableID);
    const fields = Array.isArray(schema && schema.fields) ? schema.fields : [];
    const fieldID = resolveFieldID(widget.fieldID, schema, ctx);
    const groupByFieldID = resolveFieldID(widget.groupByFieldID, schema, ctx);
    const filter = widget.filter ? resolveFilter(widget.filter, schema, ctx) : undefined;

    if (widget.type === "kpi") {
      const op = widget.op || "count";
      const measure = op === "count" || !fieldID
        ? { name: "value", op: "count" }
        : { name: "value", op, field: fieldID };
      const stats = await window.morning.table.queryStats({
        ...(filter ? { filter } : {}),
        aggregate: [measure],
      }, tableID);
      const items = stats && Array.isArray(stats.items) ? stats.items : [];
      const val = items[0] && items[0].values ? items[0].values.value : 0;
      const num = document.createElement("div");
      num.className = "kpi-value";
      num.textContent = val == null ? "0" : String(val);
      body.appendChild(num);
      return;
    }

    if (widget.type === "bar" || widget.type === "line") {
      const op = widget.op || "count";
      const measure = op === "count" || !fieldID
        ? { name: "value", op: "count" }
        : { name: "value", op, field: fieldID };
      const groupField = fields.find((f) => f.id === groupByFieldID);
      const isDateField = groupField && (groupField.kind === "date" || groupField.kind === "createdAt" || groupField.kind === "updatedAt");
      const groupBy = groupByFieldID
        ? [widget.dateTrunc && isDateField ? { field: groupByFieldID, dateTrunc: widget.dateTrunc } : groupByFieldID]
        : [];
      const orderBy = groupByFieldID
        ? (widget.type === "line"
          ? [{ field: groupByFieldID, source: "group", desc: true }]
          : [{ field: "value", source: "aggregation", desc: true }])
        : undefined;
      const stats = await window.morning.table.queryStats({
        ...(filter ? { filter } : {}),
        ...(groupBy.length ? { groupBy } : {}),
        ...(orderBy ? { orderBy } : {}),
        aggregate: [measure],
        limit: widget.limit || (widget.type === "line" ? 24 : 12),
      }, tableID);
      const items = stats && Array.isArray(stats.items) ? stats.items : [];
      const groups = items.map((item) => {
        const rawGroup = item && item.group && groupByFieldID ? item.group[groupByFieldID] : undefined;
        let label = rawGroup == null || rawGroup === "" ? "—" : String(rawGroup);
        if (groupField && groupField.kind === "select" && groupField.config && Array.isArray(groupField.config.options)) {
          const opt = groupField.config.options.find((o) => o.id === rawGroup);
          if (opt && opt.name) label = opt.name;
        }
        return {
          label,
          value: Number(item && item.values && item.values.value != null ? item.values.value : 0),
        };
      });
      if (groups.length === 0) {
        renderEmpty(body, "No data.");
        return;
      }
      const chartBox = document.createElement("div");
      body.appendChild(chartBox);
      if (window.morningKit && typeof window.morningKit.chart === "function") {
        window.morningKit.chart(chartBox, {
          type: widget.type === "line" ? "line" : "bar",
          data: groups,
          height: widget.height === "lg" ? 300 : widget.height === "sm" ? 180 : 240,
          showValues: true,
        });
      } else {
        renderEmpty(body, JSON.stringify(groups));
      }
      return;
    }

    if (widget.type === "table") {
      const cols = fields.slice(0, 6);
      const win = await window.morning.table.queryWindow({
        fields: cols.map((f) => f.id),
        limit: Math.min(50, widget.limit || 15),
        offset: 0,
        cellPreviewBytes: 256,
        ...(widget.viewID ? { view: widget.viewID } : {}),
        ...(filter ? { filter } : {}),
      }, tableID);
      const rows = win && Array.isArray(win.items) ? win.items : [];
      const wrap = document.createElement("div");
      wrap.className = "mk-table-wrap";
      const table = document.createElement("table");
      table.className = "mk-table mk-table--compact";
      const thead = document.createElement("thead");
      const headRow = document.createElement("tr");
      for (const f of cols) {
        const th = document.createElement("th");
        th.textContent = f.name || f.id;
        headRow.appendChild(th);
      }
      thead.appendChild(headRow);
      table.appendChild(thead);
      const tbody = document.createElement("tbody");
      for (const row of rows) {
        const tr = document.createElement("tr");
        for (const f of cols) {
          const td = document.createElement("td");
          const rawVal = row && row.values ? row.values[f.id] : "";
          td.textContent = rawVal == null ? "" : (typeof rawVal === "object" ? JSON.stringify(rawVal) : String(rawVal));
          if (f.kind === "number") td.className = "mk-num";
          tr.appendChild(td);
        }
        tbody.appendChild(tr);
      }
      table.appendChild(tbody);
      wrap.appendChild(table);
      body.appendChild(wrap);
      return;
    }

    renderEmpty(body, "Custom widget");
  } catch (err) {
    renderEmpty(body, err && err.message ? err.message : "Failed to load widget");
  }
}

let renderSeq = 0;
async function renderAll(ctx) {
  const seq = ++renderSeq;
  grid.textContent = "";
  const widgets = Array.isArray(spec.widgets) ? spec.widgets : [];
  for (const w of widgets) {
    if (seq !== renderSeq) return;
    await renderWidget(w, ctx);
  }
}

if (window.morning && typeof window.morning.onContext === "function") {
  window.morning.onContext((ctx) => { void renderAll(ctx); });
} else {
  void renderAll((window.morning && window.morning.context) || {});
}
</script>
</body>
</html>
`, escapedTitle, escapedTitle, safeJSON)
}

// ConvertBoardToCode compiles a local declarative board page into an editable HTML entry using morningKit.chart() and .mk-table.
func (s *Service) ConvertBoardToCode(ctx context.Context, name, pageID string) (model.PluginBoardConvertResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginBoardConvertResult{}, errors.ErrInvalidArgument.New("Invalid plugin name")
	}
	if !uiIDPattern.MatchString(pageID) {
		return model.PluginBoardConvertResult{}, errors.ErrInvalidArgument.New("Invalid page ID")
	}

	releasePkg, err := s.acquirePackageLock(ctx, name)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	defer releasePkg()

	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	if row.EffectiveOrigin() != model.PluginOriginLocal {
		return model.PluginBoardConvertResult{}, errors.ErrPermissionDenied.New("Only local plugins can convert board pages to code; fork to a local copy first")
	}
	oldBundle, oldDigest, err := s.readBundleWithDigest(row)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	if !s.autoApproveEnabled() {
		if err := s.checkCapabilitiesApproved(row, oldBundle, oldDigest, nil); err != nil {
			return model.PluginBoardConvertResult{}, err
		}
	}
	pageIdx, page, err := findBoardPage(oldBundle.Manifest, pageID)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	rawBoard, ok := oldBundle.Files[page.Board]
	if !ok {
		return model.PluginBoardConvertResult{}, errors.ErrNotFound.New("Board file is missing: " + page.Board)
	}
	boardDoc, err := parseBoardDocument(rawBoard)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	canonicalBoard, err := marshalBoardDocument(boardDoc)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}

	entryPath, err := allocateUnusedEntryPath(oldBundle.Files, pageID)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}

	candidate := model.PluginBundle{
		Manifest: oldBundle.Manifest,
		Files:    make(map[string][]byte, len(oldBundle.Files)+1),
	}
	for k, v := range oldBundle.Files {
		candidate.Files[k] = slices.Clone(v)
	}
	htmlContent := compileBoardToHTML(page.Title, canonicalBoard)
	candidate.Files[entryPath] = []byte(htmlContent)

	uiCopy := *oldBundle.Manifest.UI
	uiCopy.Pages = slices.Clone(oldBundle.Manifest.UI.Pages)
	uiCopy.Pages[pageIdx].Board = ""
	uiCopy.Pages[pageIdx].Entry = entryPath
	candidate.Manifest.UI = &uiCopy

	boardStillUsed := false
	for _, p := range candidate.Manifest.UI.Pages {
		if p.Board == page.Board {
			boardStillUsed = true
			break
		}
	}
	changedFiles := []string{"plugin.json", entryPath}
	if !boardStillUsed {
		delete(candidate.Files, page.Board)
		changedFiles = append(changedFiles, page.Board)
	}

	if err := s.validatePackage(ctx, candidate, row.PoolNodeID); err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	uiSnap, builtDocs, err := s.validateViewBundle(ctx, candidate)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	newDigest := bundleDigest(candidate)
	scanRes := scanBundle(candidate)
	newCaps := ExtractCapabilities(candidate, newDigest, scanRes, nil)

	approvedCaps := newCaps
	if !s.autoApproveEnabled() {
		var baseApproved model.PluginApprovedCapabilities
		neverApproved := row.ApprovedBy == ""
		if !neverApproved {
			baseApproved = decodeApprovedCapabilities(row.ApprovedCapabilitiesJSON)
		} else {
			baseApproved = ExtractCapabilities(oldBundle, oldDigest, scanBundle(oldBundle), nil)
			neverApproved = false
		}
		if CapabilitiesExceed(newCaps, baseApproved, neverApproved) {
			return model.PluginBoardConvertResult{}, ErrApprovalRequired
		}
		approvedCaps = baseApproved
	}

	capsJSON, err := sqltype.EncodeJSON(approvedCaps)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	manifestJSON, err := sqltype.EncodeJSON(candidate.Manifest)
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}
	_, reserved, _, err := s.builtins()
	if err != nil {
		return model.PluginBoardConvertResult{}, err
	}

	targetDir := s.packageDirectory(row)
	if err := s.writeBundleInPlaceAtomic(targetDir, oldBundle, candidate); err != nil {
		return model.PluginBoardConvertResult{}, err
	}

	now := sqltype.NormalizeTime(time.Now())
	approver := auth.LocalAdmin
	if p := auth.FromContext(ctx); p != nil && p.Subject != "" {
		approver = p.Subject
	}
	var savedRow model.PluginPackage
	var botStops []db.BotDisableTxResult
	err = s.store.LibraryWrite(ctx, func(tx *db.LibraryTx) error {
		persisted, pErr := tx.PluginPackage(row.Name)
		if pErr != nil {
			return pErr
		}
		persisted.Manifest = manifestJSON
		persisted.Digest = newDigest
		persisted.ApprovedBy = approver
		persisted.ApprovedCapabilitiesJSON = capsJSON
		persisted.UpdatedAt = now
		if err := tx.SavePlugin(persisted, candidate, reserved); err != nil {
			return err
		}
		if err := tx.SavePluginApproval(persisted.Name, approver, capsJSON, manifestJSON, newDigest, persisted.Epoch, persisted.Enabled); err != nil {
			return err
		}
		var sErr error
		botStops, sErr = syncPluginAutomationBundleTx(tx, persisted.Name, candidate, now, s.isPackageEffectivelyActive(persisted, candidate), false)
		if sErr != nil {
			return sErr
		}
		savedRow = persisted
		return nil
	})
	if err != nil {
		restoreErr := restoreBundleOnDisk(targetDir, oldBundle, candidate)
		return model.PluginBoardConvertResult{}, errors.Join(err, restoreErr)
	}
	s.finishBotStopCascade(ctx, botStops)
	if hasGitDir(targetDir) {
		_ = gitCommitChangedPaths(ctx, targetDir, candidate, changedFiles, "Convert board "+pageID+" to editable HTML")
	}

	sig, sigOK := statDirectory(targetDir, s.statMeta)
	entry := buildCachedBundle(savedRow, targetDir, candidate, newDigest, sig, sigOK, s.nowTime())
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

	s.publishChanged(ctx, model.PluginChanged{
		Name:     row.Name,
		Enabled:  savedRow.Enabled,
		Digest:   newDigest,
		UIDigest: uiSnap.digest,
	}, savedRow.EffectiveVisibility(candidate.Manifest), now)

	return model.PluginBoardConvertResult{
		Name:      row.Name,
		PageID:    pageID,
		Entry:     entryPath,
		RiskLevel: candidate.Manifest.RiskLevel(),
		Digest:    newDigest,
		UIDigest:  uiSnap.digest,
	}, nil
}

// MigrateLegacyDashboard creates a new origin=local declarative board plugin from a legacy library_nodes(kind="dashboard")
// without modifying or deleting the original library node (preserving morning://files/<id> compatibility).
func (s *Service) MigrateLegacyDashboard(ctx context.Context, nodeID base.LibraryNodeID, targetName string) (model.PluginMigrateDashboardResult, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	if nodeID.Validate() != nil {
		return model.PluginMigrateDashboardResult{}, errors.ErrInvalidArgument.New("Valid dashboard nodeID is required")
	}

	var node model.LibraryNode
	tableTitles := map[base.LibraryNodeID]string{}
	tableFieldNames := map[base.LibraryNodeID]map[string]string{}
	err = s.store.LibraryRead(ctx, func(tx *db.LibraryTx) error {
		n, nErr := tx.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: nodeID}})
		if nErr != nil {
			return missingTarget(nErr)
		}
		if n.Kind != "dashboard" {
			return errors.ErrInvalidArgument.New("Library node is not a dashboard")
		}
		node = n
		return nil
	})
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}

	doc, err := parseBoardDocument([]byte(node.Content))
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}

	seenTables := map[base.LibraryNodeID]string{}
	orderedTableIDs := []base.LibraryNodeID{}
	for _, w := range doc.Widgets {
		if rawTable, ok := w["tableID"]; ok {
			if idStr, isStr := decodeJSONString(rawTable); isStr && base.LibraryNodeID(idStr).Validate() == nil {
				tid := base.LibraryNodeID(idStr)
				if _, seen := seenTables[tid]; !seen {
					key := fmt.Sprintf("table%d", len(orderedTableIDs)+1)
					seenTables[tid] = key
					orderedTableIDs = append(orderedTableIDs, tid)
				}
			}
		}
	}
	if len(orderedTableIDs) > 0 {
		_ = s.store.LibraryRead(ctx, func(tx *db.LibraryTx) error {
			for _, tid := range orderedTableIDs {
				if tn, tErr := tx.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: tid}}); tErr == nil && tn.Kind == "table" {
					tableTitles[tid] = strings.TrimSuffix(tn.Name, ".data")
					if defRow, dErr := tx.Definition(tid); dErr == nil {
						if def, decErr := defRow.Definition.Decode[model.TableDefinition](); decErr == nil {
							fmap := make(map[string]string, len(def.Fields))
							for _, f := range def.Fields {
								fmap[string(f.ID)] = f.Name
							}
							tableFieldNames[tid] = fmap
						}
					}
				}
			}
			return nil
		})
	}

	configProps := map[string]any{}
	requiredKeys := []string{}
	userConfigMap := map[string]any{}
	for _, tid := range orderedTableIDs {
		key := seenTables[tid]
		title := cmp.Or(tableTitles[tid], "Data Table "+key)
		configProps[key] = map[string]any{
			"type":             "object",
			"title":            title,
			"format":           bindingFormatTable,
			"x-morning-public": true,
		}
		requiredKeys = append(requiredKeys, key)
		if _, exists := tableTitles[tid]; exists {
			userConfigMap[key] = map[string]any{"table": string(tid)}
		}
	}

	rewrittenWidgets := make([]map[string]jsontext.Value, 0, len(doc.Widgets))
	for _, w := range doc.Widgets {
		cloned := make(map[string]jsontext.Value, len(w))
		for k, v := range w {
			cloned[k] = slices.Clone(v)
		}
		var mappedKey string
		var mappedTID base.LibraryNodeID
		if rawTable, ok := cloned["tableID"]; ok {
			if idStr, isStr := decodeJSONString(rawTable); isStr {
				tid := base.LibraryNodeID(idStr)
				if key, mapped := seenTables[tid]; mapped {
					mappedKey = key
					mappedTID = tid
					refBytes, _ := json.Marshal(boardSymbolicRef{Config: key})
					cloned["tableID"] = jsontext.Value(refBytes)
				}
			}
		}
		if mappedKey != "" {
			fmap := tableFieldNames[mappedTID]
			symbolizeField := func(rawVal jsontext.Value) (jsontext.Value, bool) {
				if fid, isStr := decodeJSONString(rawVal); isStr && fid != "" {
					if fname, ok := fmap[fid]; ok && fname != "" {
						refBytes, _ := json.Marshal(boardSymbolicRef{Config: mappedKey, Field: fname})
						return jsontext.Value(refBytes), true
					}
				}
				return rawVal, true
			}
			for _, fieldKey := range []string{"fieldID", "groupByFieldID"} {
				if rawField, ok := cloned[fieldKey]; ok {
					nextField, _ := symbolizeField(rawField)
					cloned[fieldKey] = nextField
				}
			}
			if rawFilter, ok := cloned["filter"]; ok {
				nextFilter, _ := rewriteFilterFields(rawFilter, symbolizeField)
				cloned["filter"] = nextFilter
			}
		}
		rewrittenWidgets = append(rewrittenWidgets, cloned)
	}
	doc.Widgets = rewrittenWidgets
	boardBytes, err := marshalBoardDocument(doc)
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}

	pkgName := strings.TrimSpace(targetName)
	if pkgName == "" {
		baseSlug := slugifyPluginTitle(node.Name)
		pkgName = baseSlug
		for suffix := 2; suffix < 100; suffix++ {
			_, dbErr := s.packageRow(ctx, pkgName)
			_, dirErr := os.Stat(filepath.Join(s.directory, pkgName))
			if errors.Is(dbErr, errors.ErrNotFound) && os.IsNotExist(dirErr) {
				break
			}
			pkgName = fmt.Sprintf("%s-%d", baseSlug, suffix)
		}
	}
	if !id.ValidPackageName(pkgName) || strings.Contains(pkgName, "/") || model.ReservedPackageNamespace(pkgName) {
		return model.PluginMigrateDashboardResult{}, errors.ErrInvalidArgument.New("Invalid target plugin name: " + pkgName)
	}

	var configSchemaRaw jsontext.Value
	if len(configProps) > 0 {
		schemaDoc := map[string]any{
			"type":       "object",
			"required":   requiredKeys,
			"properties": configProps,
		}
		encoded, encErr := json.Marshal(schemaDoc, json.Deterministic(true))
		if encErr != nil {
			return model.PluginMigrateDashboardResult{}, encErr
		}
		configSchemaRaw = jsontext.Value(encoded)
	}

	title := cmp.Or(strings.TrimSpace(node.Name), pkgName)
	manifest := model.PluginManifest{
		Name:         pkgName,
		Version:      "0.1.0-local",
		Engines:      &model.PluginEngines{Morning: currentExportEngineConstraint()},
		Visibility:   model.PluginVisibilityAll,
		Title:        title,
		Description:  cmp.Or(doc.Description, "Migrated from dashboard "+title),
		ConfigSchema: configSchemaRaw,
		UI: &model.PluginUI{
			Pages: []model.PluginUIPage{{
				ID:    "main",
				Title: title,
				Icon:  &model.PluginIcon{Name: "layout-dashboard"},
				Board: "board.json",
			}},
		},
	}
	bundle := model.PluginBundle{
		Manifest: manifest,
		Files: map[string][]byte{
			"board.json": boardBytes,
		},
	}
	if err := s.validatePackage(ctx, bundle, ""); err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	uiSnap, builtDocs, err := s.validateViewBundle(ctx, bundle)
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	digest := bundleDigest(bundle)
	scanRes := scanBundle(bundle)
	caps := ExtractCapabilities(bundle, digest, scanRes, nil)
	capsJSON, err := sqltype.EncodeJSON(caps)
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	manifestJSON, err := sqltype.EncodeJSON(bundle.Manifest)
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}

	var userConfigJSON sqltype.JSON
	if len(userConfigMap) > 0 {
		userConfigJSON, err = sqltype.EncodeJSON(userConfigMap)
		if err != nil {
			return model.PluginMigrateDashboardResult{}, err
		}
	}

	s.transitions.Lock()
	defer s.transitions.Unlock()

	if _, lookupErr := s.packageRow(ctx, pkgName); lookupErr == nil {
		return model.PluginMigrateDashboardResult{}, errors.ErrConflict.Newf("Plugin %q already exists", pkgName)
	} else if !errors.Is(lookupErr, errors.ErrNotFound) {
		return model.PluginMigrateDashboardResult{}, lookupErr
	}
	targetDir := filepath.Join(s.directory, pkgName)
	if _, statErr := os.Stat(targetDir); statErr == nil {
		return model.PluginMigrateDashboardResult{}, errors.ErrConflict.Newf("Plugin directory %q already exists on disk", pkgName)
	} else if !os.IsNotExist(statErr) {
		return model.PluginMigrateDashboardResult{}, statErr
	}

	tmpRoot := filepath.Join(s.directory, ".tmp")
	if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	stageDir, err := os.MkdirTemp(tmpRoot, pkgName+"-migrate-")
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	stageCleaned := false
	defer func() {
		if !stageCleaned {
			_ = os.RemoveAll(stageDir)
		}
	}()
	manifestBytes, err := marshalManifestForDisk(bundle.Manifest)
	if err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	if err := writePackageFile(filepath.Join(stageDir, "plugin.json"), manifestBytes); err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	if err := writePackageFile(filepath.Join(stageDir, "board.json"), boardBytes); err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	if err := os.Rename(stageDir, targetDir); err != nil {
		return model.PluginMigrateDashboardResult{}, err
	}
	stageCleaned = true

	if err := gitInitAndCommit(ctx, targetDir, bundle, "Migrate dashboard "+title); err != nil {
		_ = os.RemoveAll(filepath.Join(targetDir, ".git"))
	}

	now := sqltype.NormalizeTime(time.Now())
	approver := auth.LocalAdmin
	if p := auth.FromContext(ctx); p != nil && p.Subject != "" {
		approver = p.Subject
	}
	_, reserved, _, err := s.builtins()
	if err != nil {
		_ = os.RemoveAll(targetDir)
		return model.PluginMigrateDashboardResult{}, err
	}
	row := model.PluginPackage{
		Name:                     pkgName,
		Epoch:                    uuid.NewV7().String(),
		Enabled:                  true,
		Origin:                   model.PluginOriginLocal,
		ApprovedBy:               approver,
		ApprovedCapabilitiesJSON: capsJSON,
		Manifest:                 manifestJSON,
		Digest:                   digest,
		UserConfig:               userConfigJSON,
		CreatedAt:                now,
		UpdatedAt:                now,
	}
	err = s.store.LibraryWrite(ctx, func(tx *db.LibraryTx) error {
		if err := tx.SavePlugin(row, bundle, reserved); err != nil {
			return err
		}
		if len(userConfigJSON.Bytes()) > 0 {
			return tx.SavePluginConfigState(pkgName, userConfigJSON, sqltype.JSON{})
		}
		return nil
	})
	if err != nil {
		_ = os.RemoveAll(targetDir)
		return model.PluginMigrateDashboardResult{}, err
	}

	sig, sigOK := statDirectory(targetDir, s.statMeta)
	entry := buildCachedBundle(row, targetDir, bundle, digest, sig, sigOK, s.nowTime())
	s.mu.Lock()
	if s.bundles == nil {
		s.bundles = map[string]*cachedBundle{}
	}
	s.bundles[pkgName] = entry
	s.cacheGen++
	s.mu.Unlock()
	if uiSnap.digest != "" {
		s.recordLastGoodUI(pkgName, bundle, uiSnap, builtDocs)
	}

	needsConfig, _ := s.evaluateConfigState(ctx, row, bundle.Manifest)
	s.publishChanged(ctx, model.PluginChanged{
		Name:     pkgName,
		Enabled:  true,
		Digest:   digest,
		UIDigest: uiSnap.digest,
	}, row.EffectiveVisibility(bundle.Manifest), now)

	return model.PluginMigrateDashboardResult{
		Name:         pkgName,
		PageID:       "main",
		PageURL:      "/plugins/" + pkgName + "/main",
		SourceNodeID: string(node.ID),
		Digest:       digest,
		UIDigest:     uiSnap.digest,
		NeedsConfig:  needsConfig,
	}, nil
}

func isDeclarativeBoardOnlyManifest(m model.PluginManifest) bool {
	if len(m.Permissions) > 0 || m.HasBackendCapabilities() || len(m.Skills) > 0 || len(m.Templates) > 0 {
		return false
	}
	if m.UI == nil || len(m.UI.Panels) > 0 || len(m.UI.Actions) > 0 || len(m.UI.Pages) == 0 {
		return false
	}
	for _, p := range m.UI.Pages {
		if strings.TrimSpace(p.Board) == "" || strings.TrimSpace(p.Entry) != "" || strings.TrimSpace(p.Replaces) != "" {
			return false
		}
	}
	return true
}

func rewriteLegacyBoardManifestVisibility(raw []byte) ([]byte, bool, error) {
	var doc map[string]jsontext.Value
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return nil, false, err
	}
	rawVis, ok := doc["visibility"]
	if !ok || len(rawVis) == 0 {
		return nil, false, nil
	}
	var vis string
	if err := json.Unmarshal(rawVis, &vis); err != nil || vis != "workspace" {
		return nil, false, nil
	}
	encodedVis, err := json.Marshal(model.PluginVisibilityAll)
	if err != nil {
		return nil, false, err
	}
	doc["visibility"] = encodedVis
	encoded, err := json.Marshal(doc, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return nil, false, err
	}
	return append(encoded, '\n'), true, nil
}

func overwriteFileAtomic(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".plugin-upgrade-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	renamed = true
	return nil
}

// upgradeLegacyBoardPlugins migrates host-generated declarative board plugins created under
// schema v6 (origin=local, declarative board-only pages, visibility="workspace") to "all"
// across disk plugin.json and persisted DB manifest/digest/approval records during startup.
func (s *Service) upgradeLegacyBoardPlugins(ctx context.Context) error {
	if s.store == nil {
		return nil
	}
	s.transitions.Lock()
	defer s.transitions.Unlock()

	rows, err := s.packages(ctx)
	if err != nil {
		return err
	}
	_, reserved, _, err := s.builtins()
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Builtin || row.EffectiveOrigin() != model.PluginOriginLocal || row.DevDirectory != "" {
			continue
		}
		var dbManifest model.PluginManifest
		dbNeedsUpgrade := false
		if len(row.Manifest.Bytes()) > 0 {
			if decErr := json.Unmarshal(row.Manifest.Bytes(), &dbManifest); decErr == nil &&
				dbManifest.Visibility == "workspace" &&
				isDeclarativeBoardOnlyManifest(dbManifest) {
				dbNeedsUpgrade = true
			}
		}

		pkgDir := ""
		manifestPath := ""
		var diskRaw []byte
		diskExists := false
		diskNeedsUpgrade := false
		if s.directory != "" {
			pkgDir = filepath.Join(s.directory, row.Name)
			manifestPath = filepath.Join(pkgDir, "plugin.json")
			if raw, readErr := os.ReadFile(manifestPath); readErr == nil {
				diskExists = true
				diskRaw = raw
				var diskManifest model.PluginManifest
				if decErr := json.Unmarshal(raw, &diskManifest); decErr == nil &&
					diskManifest.Visibility == "workspace" &&
					isDeclarativeBoardOnlyManifest(diskManifest) {
					diskNeedsUpgrade = true
				}
			}
		}
		if !dbNeedsUpgrade && !diskNeedsUpgrade {
			continue
		}

		if diskNeedsUpgrade {
			rewritten, changed, rwErr := rewriteLegacyBoardManifestVisibility(diskRaw)
			if rwErr != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), rwErr).Str("plugin", row.Name).Msg("Upgrade legacy board plugin.json failed")
				continue
			}
			if changed {
				if err := overwriteFileAtomic(manifestPath, rewritten); err != nil {
					xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("plugin", row.Name).Msg("Write upgraded legacy board plugin.json failed")
					continue
				}
			}
		}

		if diskExists {
			b, readErr := ReadDirectory(pkgDir)
			if readErr != nil || b.Manifest.Name != row.Name {
				continue
			}
			if valErr := s.validatePackage(ctx, b, ""); valErr != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), valErr).Str("plugin", row.Name).Msg("Validate upgraded legacy board plugin failed")
				continue
			}
			digest := bundleDigest(b)
			manifestJSON, encErr := sqltype.EncodeJSON(b.Manifest)
			if encErr != nil {
				continue
			}
			if err := s.store.LibraryWrite(ctx, func(tx *db.LibraryTx) error {
				persisted, pErr := tx.PluginPackage(row.Name)
				if pErr != nil {
					return pErr
				}
				if persisted.Enabled {
					if err := tx.ReloadPlugin(persisted, b, digest, reserved); err != nil {
						return err
					}
				} else {
					if err := tx.RefreshDisabledPluginMetadata(persisted.Name, manifestJSON, digest); err != nil {
						return err
					}
				}
				if persisted.ApprovedBy != "" && len(persisted.ApprovedCapabilitiesJSON.Bytes()) > 0 {
					if approved, decErr := persisted.ApprovedCapabilitiesJSON.Decode[model.PluginApprovedCapabilities](); decErr == nil && approved.Visibility == "workspace" {
						approved.Visibility = model.PluginVisibilityAll
						approvedJSON, encErr := sqltype.EncodeJSON(approved)
						if encErr != nil {
							return encErr
						}
						if err := tx.SavePluginApproval(persisted.Name, persisted.ApprovedBy, approvedJSON, manifestJSON, digest, "", persisted.Enabled); err != nil {
							return err
						}
					}
				}
				return nil
			}); err != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("plugin", row.Name).Msg("Persist upgraded legacy board plugin failed")
				continue
			}
			s.evictBundle(row.Name)
			continue
		}

		if dbNeedsUpgrade {
			rewritten, changed, rwErr := rewriteLegacyBoardManifestVisibility(row.Manifest.Bytes())
			if rwErr != nil || !changed {
				continue
			}
			parsed, parseErr := sqltype.ParseJSON(rewritten)
			if parseErr != nil {
				continue
			}
			_ = s.store.LibraryWrite(ctx, func(tx *db.LibraryTx) error {
				persisted, pErr := tx.PluginPackage(row.Name)
				if pErr != nil {
					return pErr
				}
				if !persisted.Enabled {
					return tx.RefreshDisabledPluginMetadata(persisted.Name, parsed, persisted.Digest)
				}
				persisted.Manifest = parsed
				persisted.UpdatedAt = sqltype.NormalizeTime(time.Now())
				return tx.SavePlugin(persisted, model.PluginBundle{}, reserved)
			})
			s.evictBundle(row.Name)
		}
	}
	return nil
}
