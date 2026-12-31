package workspace

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
)

const defaultQueryGuardTimeout = 5 * time.Second

func withQueryGuard(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= defaultQueryGuardTimeout {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultQueryGuardTimeout)
}

func (s *Service) tableRead(ctx context.Context, target jsontext.Value, visit func(*writeUnit, *writeTable) error) error {
	if _, err := authorizeRead(ctx); err != nil {
		return err
	}
	ctx, cancel := withQueryGuard(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		if err := tx.ApplyQueryGuard(ctx); err != nil {
			return err
		}
		id, err := table.ResolveTableRef(target, tx, "/table")
		if err != nil {
			return err
		}
		vs := model.ViewScopeFromContext(ctx)
		if vs != nil && !vs.CanReadTable(id) {
			return model.BindingRequiredError(id)
		}
		u := transactionTables(tx)
		u.viewScope = vs
		t, err := u.load(id)
		if err != nil {
			return err
		}
		return visit(u, t)
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func selectedFields(t *writeTable, refs []string) ([]base.WorkspaceFieldID, error) {
	if refs == nil {
		ids := make([]base.WorkspaceFieldID, 0)
		for _, f := range t.Definition().Fields {
			ids = append(ids, f.ID)
		}
		return ids, nil
	}
	return t.FieldIDs(refs, "/fields")
}

func stringIDs(ids []base.WorkspaceFieldID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return out
}

func parseRowKeys(raw string) (string, error) {
	switch raw {
	case "", "id":
		return "id", nil
	case "name":
		return "name", nil
	default:
		return "", invalid("Expected keys to be id or name")
	}
}

type readProjection struct {
	*writeUnit
	principal          *auth.Principal
	redactionKey       []byte
	fetched            map[base.WorkspaceNodeID]map[base.WorkspaceRowID]model.WorkspaceRow
	identities         map[string]model.IdentityDetails
	identitiesFetched  map[string]bool
	channelNames       map[base.ChannelID]string
	sessionLabels      map[model.SessionRef]db.SessionDisplayLabel
	sessionsFetched    map[model.SessionRef]bool
	files              map[base.WorkspaceNodeID]db.WorkspaceNodeSummary
	filesFetched       map[base.WorkspaceNodeID]bool
	attachments        map[base.FileID]model.File
	attachmentsFetched map[base.FileID]bool
	principals         map[string]string
	principalsFetched  map[string]bool
}

func newReadProjection(u *writeUnit, principal *auth.Principal, redactionKey []byte) *readProjection {
	return &readProjection{
		writeUnit:          u,
		principal:          principal,
		redactionKey:       redactionKey,
		fetched:            map[base.WorkspaceNodeID]map[base.WorkspaceRowID]model.WorkspaceRow{},
		identities:         map[string]model.IdentityDetails{},
		identitiesFetched:  map[string]bool{},
		channelNames:       map[base.ChannelID]string{},
		sessionLabels:      map[model.SessionRef]db.SessionDisplayLabel{},
		sessionsFetched:    map[model.SessionRef]bool{},
		files:              map[base.WorkspaceNodeID]db.WorkspaceNodeSummary{},
		filesFetched:       map[base.WorkspaceNodeID]bool{},
		attachments:        map[base.FileID]model.File{},
		attachmentsFetched: map[base.FileID]bool{},
		principals:         map[string]string{},
		principalsFetched:  map[string]bool{},
	}
}

func (s *Service) projection(u *writeUnit, principal *auth.Principal) *readProjection {
	return newReadProjection(u, principal, s.redactionKey)
}

func adminProjection(u *writeUnit) *readProjection {
	return newReadProjection(u, &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil)
}

func (p *readProjection) FilePath(id base.WorkspaceNodeID) (string, bool, error) {
	if !p.filesFetched[id] {
		loaded, err := p.WorkspaceNodesWithPaths([]base.WorkspaceNodeID{id})
		if err != nil {
			return "", false, err
		}
		p.filesFetched[id] = true
		if info, ok := loaded[id]; ok {
			p.files[id] = info
		}
	}
	info, ok := p.files[id]
	if !ok {
		return "", false, nil
	}
	return info.Path, true, nil
}

func (p *readProjection) PrincipalName(id string) (string, bool, error) {
	if id == "" || id == auth.LocalAdmin {
		return "", false, nil
	}
	if !p.principalsFetched[id] {
		name, found, err := p.WorkspaceTx.PrincipalName(id)
		if err != nil {
			return "", false, err
		}
		p.principalsFetched[id] = true
		if found && name != "" {
			p.principals[id] = name
		}
	}
	name, ok := p.principals[id]
	return name, ok && name != "", nil
}

func (p *readProjection) RowTitle(id base.WorkspaceNodeID, rid base.WorkspaceRowID) (string, bool, error) {
	row, ok := p.fetched[id][rid]
	if !ok {
		return "", false, nil
	}
	snap, err := p.Table(id)
	if err != nil {
		return "", false, err
	}
	title, err := snap.Title(row, p)
	return title, true, err
}

var channelURIPattern = regexp.MustCompile(`(?i)morning://channels/[^\s<>'"()\[\]{}]+`)

func redactChannelURIValue(key []byte, principal *auth.Principal, channelID, rawURI string) (string, bool) {
	if principal != nil && (principal.IsAdmin() || principal.CanReadChannel(channelID)) {
		return "", false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(rawURI))
	sum := mac.Sum(nil)
	return "morning://redacted/" + hex.EncodeToString(sum[:8]), true
}

func splitTrailingURIPunctuation(raw string) (string, string) {
	end := len(raw)
	for end > 0 {
		switch raw[end-1] {
		case '.', ',', ';', '!', '?':
			end--
		default:
			return raw[:end], raw[end:]
		}
	}
	return raw, ""
}

func parseChannelScopedURI(candidate string) (string, string, bool) {
	if canonical, ref, err := uri.NormalizeIdentityURI(candidate); err == nil {
		return ref.ChannelID, canonical, true
	}
	if ref, err := uri.ParseMessageURI(candidate); err == nil {
		return ref.ChannelID, uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID), true
	}
	if ref, err := uri.ParseSessionURI(candidate); err == nil {
		return ref.ChannelID, uri.FormatSessionURI(ref.ChannelID, ref.SessionID), true
	}
	return "", "", false
}

func extractChannelSegment(raw string) string {
	idx := strings.Index(strings.ToLower(raw), "morning://channels/")
	if idx < 0 {
		return ""
	}
	rest := raw[idx+len("morning://channels/"):]
	seg, _, _ := strings.Cut(rest, "/")
	if seg == "" {
		return ""
	}
	unescaped, err := url.PathUnescape(seg)
	if err != nil {
		return seg
	}
	return unescaped
}

// redactChannelText replaces any morning://channels/... URI belonging to a channel unreadable by principal
// with its deterministic morning://redacted/{16-hex} HMAC placeholder.
func redactChannelText(key []byte, principal *auth.Principal, text string) string {
	if principal != nil && principal.IsAdmin() {
		return text
	}
	if !strings.Contains(strings.ToLower(text), "morning://channels/") {
		return text
	}
	return channelURIPattern.ReplaceAllStringFunc(text, func(match string) string {
		if chID, canonical, ok := parseChannelScopedURI(match); ok {
			if redacted, isRedacted := redactChannelURIValue(key, principal, chID, canonical); isRedacted {
				return redacted
			}
			return match
		}
		trimmed, suffix := splitTrailingURIPunctuation(match)
		if suffix != "" {
			if chID, canonical, ok := parseChannelScopedURI(trimmed); ok {
				if redacted, isRedacted := redactChannelURIValue(key, principal, chID, canonical); isRedacted {
					return redacted + suffix
				}
				return match
			}
		}
		if chID := extractChannelSegment(trimmed); chID != "" {
			if redacted, isRedacted := redactChannelURIValue(key, principal, chID, trimmed); isRedacted {
				return redacted + suffix
			}
		}
		return match
	})
}

func (s *Service) redactNodeView(principal *auth.Principal, view *model.WorkspaceNodeView) {
	if principal != nil && principal.IsAdmin() {
		return
	}
	if view.Node.Content != "" {
		view.Node.Content = redactChannelText(s.redactionKey, principal, view.Node.Content)
	}
	if view.Node.Description != "" {
		view.Node.Description = redactChannelText(s.redactionKey, principal, view.Node.Description)
	}
	if view.Definition != nil && view.Definition.Description != "" {
		view.Definition.Description = redactChannelText(s.redactionKey, principal, view.Definition.Description)
	}
	for i := range view.Links {
		view.Links[i].Input = redactChannelText(s.redactionKey, principal, view.Links[i].Input)
		view.Links[i].Reference = redactChannelText(s.redactionKey, principal, view.Links[i].Reference)
	}
}

func (p *readProjection) RedactChannelURI(channelID, rawURI string) (string, bool) {
	return redactChannelURIValue(p.redactionKey, p.principal, channelID, rawURI)
}

func (p *readProjection) IdentityInfo(canonicalURI string) (table.IdentityLabel, bool, error) {
	canonical, ref, err := uri.NormalizeIdentityURI(canonicalURI)
	if err != nil {
		return table.IdentityLabel{URI: canonicalURI}, false, nil
	}
	if redacted, isRedacted := p.RedactChannelURI(ref.ChannelID, canonical); isRedacted {
		return table.IdentityLabel{URI: redacted, Redacted: true}, true, nil
	}
	if !p.identitiesFetched[canonical] {
		loaded, err := p.WorkspaceIdentitiesByURI([]string{canonical})
		if err != nil {
			return table.IdentityLabel{}, false, err
		}
		p.identitiesFetched[canonical] = true
		if detail, ok := loaded[canonical]; ok {
			p.identities[canonical] = detail
		}
	}
	detail, ok := p.identities[canonical]
	if !ok {
		return table.IdentityLabel{URI: canonical}, false, nil
	}
	return table.IdentityLabel{
		URI:       detail.IdentityURI,
		Kind:      detail.Kind,
		ChannelID: detail.ChannelID,
		SourceID:  detail.SourceID,
		Name:      detail.Name,
	}, true, nil
}

func (p *readProjection) SessionLabel(channelID, sessionID string) (string, string, bool, error) {
	if channelID == "" || sessionID == "" {
		return "", "", false, nil
	}
	ref := model.SessionRef{ChannelID: base.ChannelID(channelID), SessionID: sessionID}
	if !p.sessionsFetched[ref] {
		loaded, err := p.WorkspaceSessionLabels([]model.SessionRef{ref})
		if err != nil {
			return "", "", false, err
		}
		p.sessionsFetched[ref] = true
		if label, ok := loaded[ref]; ok {
			p.sessionLabels[ref] = label
		}
	}
	label, ok := p.sessionLabels[ref]
	if !ok || (label.Name == "" && label.ChannelName == "") {
		return "", "", false, nil
	}
	return label.Name, label.ChannelName, true, nil
}

type expansion struct {
	Field          base.WorkspaceFieldID   `json:"field"`
	Target         base.WorkspaceNodeID    `json:"table"`
	DefinitionETag string                  `json:"definitionETag"`
	Fields         []base.WorkspaceFieldID `json:"fields"`
}

func expansions(u *writeUnit, t *writeTable, selected []base.WorkspaceFieldID, raw []jsontext.Value) ([]expansion, error) {
	if len(raw) > 8 {
		return nil, model.WorkspaceLimit("query", "expand", len(raw), 8)
	}
	out := make([]expansion, 0, len(raw))
	seen := map[base.WorkspaceFieldID]bool{}
	for _, v := range raw {
		var ref string
		var fields jsontext.Value
		if v.Kind() == '"' {
			if err := decode(v, &ref); err != nil {
				return nil, err
			}
		} else {
			obj, err := closedObject(v, "field fields", "")
			if err != nil {
				return nil, err
			}
			if err = decode(obj["field"], &ref); err != nil {
				return nil, err
			}
			fields = obj["fields"]
		}
		field, err := t.Field(ref, "/expand")
		if err != nil {
			return nil, err
		}
		if field.Kind != "relation" || !slices.Contains(selected, field.ID) || seen[field.ID] {
			return nil, invalid("Expand distinct selected relation fields only")
		}
		seen[field.ID] = true
		target, err := u.load(field.Config.Table)
		if err != nil {
			return nil, err
		}
		if u.viewScope != nil && !u.viewScope.CanReadTable(target.ID()) {
			return nil, model.BindingRequiredError(target.ID())
		}
		var refs []string
		switch {
		case fields == nil:
			refs = []string{}
			for _, f := range target.Definition().Fields {
				if f.Primary {
					refs = append(refs, string(f.ID))
				}
			}
		case fields.Kind() == '[':
			if err := decode(fields, &refs); err != nil {
				return nil, err
			}
		default:
			var all string
			if decode(fields, &all) != nil || all != "all" {
				return nil, invalid("Expected fields array or all")
			}
		}
		ids, err := selectedFields(target, refs)
		if err != nil {
			return nil, err
		}
		out = append(out, expansion{field.ID, target.ID(), target.ETag(), ids})
	}
	return out, nil
}

func relationIDs(raw jsontext.Value, multiple bool) ([]base.WorkspaceRowID, error) {
	if raw == nil || raw.Kind() == 'n' {
		return nil, nil
	}
	if multiple {
		var ids []base.WorkspaceRowID
		err := json.Unmarshal(raw, &ids)
		return ids, err
	}
	var id base.WorkspaceRowID
	err := json.Unmarshal(raw, &id)
	return []base.WorkspaceRowID{id}, err
}

func isInvisibleIdentityRune(r rune) bool {
	if !unicode.IsGraphic(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
		return true
	}
	switch r {
	case '\u115F', '\u1160', '\u200B', '\u200C', '\u200D', '\u2060', '\u2800', '\u3164', '\uFEFF', '\uFFA0':
		return true
	}
	return false
}

func hasVisibleText(s string) bool {
	for _, r := range s {
		if !isInvisibleIdentityRune(r) {
			return true
		}
	}
	return false
}

func (p *readProjection) compactIdentityDisplay(rawURI string) string {
	canonical, ref, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return rawURI
	}
	if redacted, isRedacted := p.RedactChannelURI(ref.ChannelID, canonical); isRedacted {
		return redacted
	}
	if detail, ok := p.identities[canonical]; ok {
		if hasVisibleText(detail.Name) {
			return detail.Name
		}
		if hasVisibleText(detail.SourceID) {
			return detail.SourceID
		}
	}
	if hasVisibleText(ref.SourceID) {
		return ref.SourceID
	}
	return canonical
}

func (p *readProjection) project(
	t *writeTable,
	rows []model.WorkspaceRow,
	ids []base.WorkspaceFieldID,
	meta bool,
	keys string,
	includeRefs bool,
	expand []expansion,
	exact bool,
	compact bool,
) ([]model.TableRowValue, *model.WorkspaceRefs, func([]model.TableRowValue) (*model.WorkspaceRefs, error), error) {
	keyMap := t.ValueKeys(ids, keys)
	selectedDefs := make([]model.TableField, 0, len(ids))
	fieldsByID := make(map[base.WorkspaceFieldID]model.TableField, len(t.Definition().Fields))
	for _, f := range t.Definition().Fields {
		fieldsByID[f.ID] = f
	}
	var selectOptionNames map[string]map[string]string
	var identityFieldIDs []base.WorkspaceFieldID
	var identityFieldKeys map[string]bool
	var attachmentFieldIDs []base.WorkspaceFieldID
	var attachmentFieldKeys map[string]bool
	for _, id := range ids {
		if f, ok := fieldsByID[id]; ok {
			selectedDefs = append(selectedDefs, f)
			if compact && (f.Kind == "select" || f.Kind == "multiSelect") {
				optMap := make(map[string]string, len(f.Config.Options))
				for _, opt := range f.Config.Options {
					optMap[string(opt.ID)] = opt.Name
				}
				if selectOptionNames == nil {
					selectOptionNames = map[string]map[string]string{}
				}
				selectOptionNames[keyMap[f.ID]] = optMap
			}
			if compact && f.Kind == "identity" {
				identityFieldIDs = append(identityFieldIDs, f.ID)
				if identityFieldKeys == nil {
					identityFieldKeys = map[string]bool{}
				}
				identityFieldKeys[keyMap[f.ID]] = f.Config.Multiple
			}
			if compact && f.Kind == "attachment" {
				attachmentFieldIDs = append(attachmentFieldIDs, f.ID)
				if attachmentFieldKeys == nil {
					attachmentFieldKeys = map[string]bool{}
				}
				attachmentFieldKeys[keyMap[f.ID]] = true
			}
		}
	}
	if compact && (len(identityFieldIDs) > 0 || len(attachmentFieldIDs) > 0) && len(rows) > 0 {
		preloadIDs := append(slices.Clone(identityFieldIDs), attachmentFieldIDs...)
		if err := p.preloadTableRows(t, rows, preloadIDs); err != nil {
			return nil, nil, nil, err
		}
	}

	type expandedTargetInfo struct {
		entry        expansion
		sourceField  model.TableField
		sourceKey    string
		targetFields []model.TableField
		targetKeyMap map[base.WorkspaceFieldID]string
		encoded      map[base.WorkspaceRowID]jsontext.Value
		projected    map[base.WorkspaceRowID]model.TableRowValue
	}
	expandedInfos := make([]expandedTargetInfo, 0, len(expand))
	if len(expand) > 0 {
		byTable := map[base.WorkspaceNodeID]map[base.WorkspaceRowID]struct{}{}
		for _, row := range rows {
			rowCells, err := row.Values.Decode[cells]()
			if err != nil {
				return nil, nil, nil, err
			}
			for _, entry := range expand {
				sf := fieldsByID[entry.Field]
				rids, err := relationIDs(rowCells[sf.ID], sf.Config.Multiple)
				if err != nil {
					return nil, nil, nil, err
				}
				for _, rid := range rids {
					if byTable[entry.Target] == nil {
						byTable[entry.Target] = map[base.WorkspaceRowID]struct{}{}
					}
					byTable[entry.Target][rid] = struct{}{}
				}
			}
		}
		if err := p.fetchMissingRows(byTable); err != nil {
			return nil, nil, nil, err
		}
		for _, entry := range expand {
			target, err := p.load(entry.Target)
			if err != nil {
				return nil, nil, nil, err
			}
			tKeyMap := target.ValueKeys(entry.Fields, keys)
			tFieldByID := make(map[base.WorkspaceFieldID]model.TableField, len(target.Definition().Fields))
			for _, tf := range target.Definition().Fields {
				tFieldByID[tf.ID] = tf
			}
			tFields := make([]model.TableField, 0, len(entry.Fields))
			for _, fid := range entry.Fields {
				if tf, ok := tFieldByID[fid]; ok {
					tFields = append(tFields, tf)
				}
			}
			info := expandedTargetInfo{
				entry:        entry,
				sourceField:  fieldsByID[entry.Field],
				sourceKey:    keyMap[entry.Field],
				targetFields: tFields,
				targetKeyMap: tKeyMap,
				encoded:      map[base.WorkspaceRowID]jsontext.Value{},
				projected:    map[base.WorkspaceRowID]model.TableRowValue{},
			}
			for rid := range byTable[entry.Target] {
				row, ok := p.fetched[entry.Target][rid]
				if !ok {
					continue
				}
				v, _, err := target.ProjectRow(row, stringIDs(entry.Fields), false, keys, p)
				if err != nil {
					return nil, nil, nil, err
				}
				enc, err := json.Marshal(model.ExactItem{Row: &v})
				if err != nil {
					return nil, nil, nil, err
				}
				info.encoded[row.ID] = enc
				info.projected[row.ID] = v
			}
			expandedInfos = append(expandedInfos, info)
		}
	}

	out := make([]model.TableRowValue, len(rows))
	var preCompactRows []model.TableRowValue
	if compact && includeRefs {
		preCompactRows = make([]model.TableRowValue, 0, len(rows))
	}
	refsArg := stringIDs(ids)
	missing, err := json.Marshal(missingItem())
	if err != nil {
		return nil, nil, nil, err
	}
	bytesUsed := 0
	for index, row := range rows {
		v, _, err := t.ProjectRow(row, refsArg, meta, keys, p)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(expandedInfos) > 0 {
			v.Expanded = map[string]jsontext.Value{}
		}
		expandedBytes := 0
		for _, info := range expandedInfos {
			targets, err := relationIDs(v.Values[info.sourceKey], info.sourceField.Config.Multiple)
			if err != nil {
				return nil, nil, nil, err
			}
			items := make([]jsontext.Value, 0, len(targets))
			for _, rid := range targets {
				raw := info.encoded[rid]
				if raw == nil {
					raw = missing
				}
				expandedBytes += len(raw)
				if bytesUsed+expandedBytes > table.MaxRowBytes {
					if !exact && index > 0 {
						out = out[:index]
						goto done
					}
					return nil, nil, nil, model.WorkspaceLimit("expansion", "bytes", bytesUsed+expandedBytes, table.MaxRowBytes)
				}
				items = append(items, raw)
			}
			if info.sourceField.Config.Multiple {
				v.Expanded[info.sourceKey], err = json.Marshal(items)
				if err != nil {
					return nil, nil, nil, err
				}
			} else if len(items) > 0 {
				v.Expanded[info.sourceKey] = items[0]
			} else {
				v.Expanded[info.sourceKey] = missing
			}
		}
		var rawRow model.TableRowValue
		if compact && includeRefs {
			rawRow = model.TableRowValue{Meta: v.Meta, Values: maps.Clone(v.Values)}
		}
		if compact {
			v.RowID = ""
			v.ETag = ""
			for fieldKey, optMap := range selectOptionNames {
				rawVal, ok := v.Values[fieldKey]
				if !ok || len(rawVal) == 0 || rawVal.Kind() == 'n' {
					continue
				}
				switch rawVal.Kind() {
				case '"':
					var optID string
					if json.Unmarshal(rawVal, &optID) == nil {
						if optName, found := optMap[optID]; found {
							if encoded, mErr := json.Marshal(optName); mErr == nil {
								v.Values[fieldKey] = encoded
							}
						}
					}
				case '[':
					var optIDs []string
					if json.Unmarshal(rawVal, &optIDs) == nil {
						names := make([]string, 0, len(optIDs))
						for _, optID := range optIDs {
							if optName, found := optMap[optID]; found {
								names = append(names, optName)
							} else {
								names = append(names, optID)
							}
						}
						if encoded, mErr := json.Marshal(names); mErr == nil {
							v.Values[fieldKey] = encoded
						}
					}
				}
			}
			for fieldKey := range identityFieldKeys {
				rawVal, ok := v.Values[fieldKey]
				if !ok || len(rawVal) == 0 || rawVal.Kind() == 'n' {
					continue
				}
				switch rawVal.Kind() {
				case '"':
					var rawURI string
					if json.Unmarshal(rawVal, &rawURI) == nil {
						if encoded, mErr := json.Marshal(p.compactIdentityDisplay(rawURI)); mErr == nil {
							v.Values[fieldKey] = encoded
						}
					}
				case '[':
					var rawURIs []string
					if json.Unmarshal(rawVal, &rawURIs) == nil {
						names := make([]string, 0, len(rawURIs))
						for _, rawURI := range rawURIs {
							names = append(names, p.compactIdentityDisplay(rawURI))
						}
						if encoded, mErr := json.Marshal(names); mErr == nil {
							v.Values[fieldKey] = encoded
						}
					}
				}
			}
			for fieldKey := range attachmentFieldKeys {
				rawVal, ok := v.Values[fieldKey]
				if !ok || len(rawVal) == 0 || rawVal.Kind() != '[' {
					continue
				}
				var fileIDs []base.FileID
				if json.Unmarshal(rawVal, &fileIDs) == nil {
					names := make([]string, 0, len(fileIDs))
					for _, fid := range fileIDs {
						if f, found := p.attachments[fid]; found && strings.TrimSpace(f.Name) != "" {
							names = append(names, f.Name)
						} else {
							names = append(names, "media://"+string(fid))
						}
					}
					if encoded, mErr := json.Marshal(names); mErr == nil {
						v.Values[fieldKey] = encoded
					}
				}
			}
		}
		raw, err := json.Marshal(v, base.LocalTimes)
		if err != nil {
			return nil, nil, nil, err
		}
		bytesUsed += len(raw)
		if bytesUsed > table.MaxRowBytes {
			if !exact {
				if index > 0 {
					out = out[:index]
					break
				}
				out[0] = v
				out = out[:1]
				if compact && includeRefs {
					preCompactRows = append(preCompactRows, rawRow)
				}
				break
			}
			if len(rows) == 1 {
				return nil, nil, nil, model.WorkspaceLimit("query", "bytes", bytesUsed, table.MaxRowBytes)
			}
		}
		out[index] = v
		if compact && includeRefs {
			preCompactRows = append(preCompactRows, rawRow)
		}
	}

done:
	buildRefs := func(kept []model.TableRowValue) (*model.WorkspaceRefs, error) {
		if !includeRefs || len(kept) == 0 {
			return nil, nil
		}
		source := kept
		if compact && len(preCompactRows) >= len(kept) {
			source = preCompactRows[:len(kept)]
		}
		set := newRefSet()
		for i := range source {
			row := &source[i]
			set.AddRowMeta(row.Meta)
			for _, f := range selectedDefs {
				set.AddCell(f, row.Values[keyMap[f.ID]])
			}
			for _, info := range expandedInfos {
				targets, err := relationIDs(row.Values[info.sourceKey], info.sourceField.Config.Multiple)
				if err != nil {
					return nil, err
				}
				for _, rid := range targets {
					targetRow, ok := info.projected[rid]
					if !ok {
						continue
					}
					for _, tf := range info.targetFields {
						set.AddCell(tf, targetRow.Values[info.targetKeyMap[tf.ID]])
					}
				}
			}
		}
		return p.Resolve(set)
	}
	resolvedRefs, err := buildRefs(out)
	if err != nil {
		return nil, nil, nil, err
	}
	return out, resolvedRefs, buildRefs, nil
}

func missingItem() model.ExactItem {
	return model.ExactItem{Error: model.WorkspaceFailure("not_found", "Row does not exist in this table")}
}

func successBytes(result any) (int, error) {
	data, err := json.Marshal(basehttp.OKResponse(result), base.LocalTimes)
	return len(data), err
}

func projectedTextFieldKeys(t *writeTable, ids []base.WorkspaceFieldID, keys string) []string {
	keyMap := t.ValueKeys(ids, keys)
	fieldsByID := make(map[base.WorkspaceFieldID]model.TableField, len(t.Definition().Fields))
	for _, f := range t.Definition().Fields {
		fieldsByID[f.ID] = f
	}
	var out []string
	for _, id := range ids {
		if f, ok := fieldsByID[id]; ok && f.Kind == "text" {
			out = append(out, keyMap[id])
		}
	}
	slices.Sort(out)
	return out
}

// jsonEncodedPrefixCut finds the longest valid UTF-8 prefix of s whose JSON string encoding (excluding quotes) fits within maxBodyBytes.
func jsonEncodedPrefixCut(s string, maxBodyBytes int) int {
	if maxBodyBytes <= 0 {
		return 0
	}
	used := 0
	pos := 0
	for pos < len(s) {
		b := s[pos]
		var step, add int
		if b < utf8.RuneSelf {
			step = 1
			switch b {
			case '"', '\\', '\b', '\f', '\n', '\r', '\t':
				add = 2
			default:
				if b < 0x20 {
					add = 6
				} else {
					add = 1
				}
			}
		} else {
			r, size := utf8.DecodeRuneInString(s[pos:])
			step = size
			if r == utf8.RuneError && size == 1 {
				add = 3
			} else {
				add = size
			}
		}
		if used+add > maxBodyBytes {
			break
		}
		used += add
		pos += step
	}
	return pos
}

func truncateJSONStringToBytes(raw jsontext.Value, capBytes int) (jsontext.Value, bool) {
	if len(raw) <= capBytes || raw.Kind() != '"' {
		return raw, false
	}
	if capBytes <= 2 {
		return jsontext.Value(`""`), len(raw) > 2
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return raw, false
	}
	if len(s)+2 <= capBytes {
		if fullEnc, err := json.Marshal(s); err == nil && len(fullEnc) <= capBytes {
			return fullEnc, false
		}
	}
	cut := jsonEncodedPrefixCut(s, capBytes-2)
	if enc, err := json.Marshal(s[:cut]); err == nil && len(enc) <= capBytes {
		if cut == len(s) {
			return enc, false
		}
		_, nextSize := utf8.DecodeRuneInString(s[cut:])
		if nextEnc, nErr := json.Marshal(s[:cut+nextSize]); nErr == nil && len(nextEnc) > capBytes {
			return enc, true
		}
	}
	hi := min(len(s)-1, capBytes-2)
	if hi < 0 {
		return jsontext.Value(`""`), len(s) > 0
	}
	lo := 0
	best := jsontext.Value(`""`)
	for lo <= hi {
		mid := lo + (hi-lo)/2
		pos := mid
		for pos > 0 && pos < len(s) && !utf8.RuneStart(s[pos]) {
			pos--
		}
		enc, err := json.Marshal(s[:pos])
		if err != nil {
			break
		}
		if len(enc) <= capBytes {
			best = enc
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best, true
}

func applyTextCapToRows(items []model.TableRowValue, textKeys []string, capBytes int) ([]model.TableRowValue, bool) {
	out := make([]model.TableRowValue, len(items))
	anyChanged := false
	for i, row := range items {
		out[i] = row
		var clonedValues map[string]jsontext.Value
		var truncated []string
		for _, k := range textKeys {
			raw, ok := row.Values[k]
			if !ok || len(raw) <= capBytes || raw.Kind() != '"' {
				continue
			}
			enc, isTruncated := truncateJSONStringToBytes(raw, capBytes)
			if !isTruncated && len(enc) == len(raw) {
				continue
			}
			if clonedValues == nil {
				clonedValues = maps.Clone(row.Values)
			}
			clonedValues[k] = enc
			if isTruncated {
				truncated = append(truncated, k)
			}
		}
		if clonedValues != nil {
			out[i].Values = clonedValues
			out[i].TruncatedFields = truncated
			anyChanged = true
		}
	}
	return out, anyChanged
}

func fitRowsWithinMaxBytes(
	items []model.TableRowValue,
	textKeys []string,
	maxBytes int,
	measure func([]model.TableRowValue) (int, error),
) ([]model.TableRowValue, bool, error) {
	if len(items) == 0 || len(textKeys) == 0 {
		return nil, false, nil
	}
	maxTextLen := 0
	for _, row := range items {
		for _, k := range textKeys {
			if raw, ok := row.Values[k]; ok && raw.Kind() == '"' && len(raw) > maxTextLen {
				maxTextLen = len(raw)
			}
		}
	}
	if maxTextLen <= 2 {
		return nil, false, nil
	}
	minCand, _ := applyTextCapToRows(items, textKeys, 2)
	minSize, err := measure(minCand)
	if err != nil {
		return nil, false, err
	}
	if minSize > maxBytes {
		return nil, false, nil
	}
	best := minCand
	lo, hi := 3, maxTextLen-1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		cand, _ := applyTextCapToRows(items, textKeys, mid)
		sz, err := measure(cand)
		if err != nil {
			return nil, false, err
		}
		if sz <= maxBytes {
			best = cand
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best, true, nil
}

func (s *Service) Exact(ctx context.Context, target, raw jsontext.Value) (model.ExactResult, error) {
	var out model.ExactResult
	principal, err := authorizeRead(ctx)
	if err != nil {
		return out, err
	}
	members, err := closedObject(raw, "rows", "fields includeMeta expand cellOnly keys refs compact previewText")
	if err != nil {
		return out, err
	}
	var req struct {
		Rows        []jsontext.Value `json:"rows"`
		Fields      []string         `json:"fields"`
		IncludeMeta bool             `json:"includeMeta"`
		Expand      []jsontext.Value `json:"expand"`
		CellOnly    bool             `json:"cellOnly"`
		Keys        string           `json:"keys"`
		Refs        *bool            `json:"refs"`
		Compact     bool             `json:"compact"`
		PreviewText bool             `json:"previewText"`
	}
	if err = decode(raw, &req); err != nil {
		return out, err
	}
	keys, err := parseRowKeys(req.Keys)
	if err != nil {
		return out, err
	}
	includeRefs := !req.Compact
	if req.Refs != nil {
		includeRefs = *req.Refs
	}
	if err = checkCount("exact", "rows", len(req.Rows), 100); err != nil {
		return out, err
	}
	if req.CellOnly && (len(req.Rows) != 1 || req.Rows[0].Kind() != '"' || len(req.Fields) != 1 || base.WorkspaceFieldID(req.Fields[0]).Validate() != nil || members["includeMeta"] != nil || members["expand"] != nil) {
		return out, invalid("cellOnly requires exactly one row ID and one field ID, without expansion or meta")
	}
	err = s.tableRead(ctx, target, func(u *writeUnit, t *writeTable) error {
		ids, err := selectedFields(t, req.Fields)
		if err != nil {
			return err
		}
		expand, err := expansions(u, t, ids, req.Expand)
		if err != nil {
			return err
		}
		out = model.ExactResult{Kind: "exact", TableID: t.ID(), DefinitionETag: t.ETag(), Fields: t.FieldHeaders(ids), Items: make([]model.ExactItem, len(req.Rows))}
		rowIDs := make([]base.WorkspaceRowID, len(req.Rows))
		for i, v := range req.Rows {
			id, e := table.RowID(v, "/rows/"+pointerIndex(i))
			if e != nil {
				return e
			}
			rowIDs[i] = id
		}
		unique, err := u.WorkspaceRowsByID(t.ID(), rowIDs)
		if err != nil {
			return err
		}
		var projected []model.TableRowValue
		values := map[base.WorkspaceRowID]*model.TableRowValue{}
		if req.CellOnly {
			proj := s.projection(u, principal)
			keyMap := t.ValueKeys(ids, keys)
			cellKey := keyMap[ids[0]]
			for _, row := range unique {
				rowCells, err := row.Values.Decode[cells]()
				if err != nil {
					return err
				}
				v, err := t.StoredCell(ids[0], rowCells, row)
				if err != nil {
					return err
				}
				item := model.TableRowValue{RowID: row.ID, ETag: row.ETag(), Values: map[string]jsontext.Value{}}
				if v != nil {
					pubVal, err := t.PublicCell(string(ids[0]), v)
					if err != nil {
						return err
					}
					item.Values[cellKey], err = t.RedactCell(string(ids[0]), pubVal, proj)
					if err != nil {
						return err
					}
				}
				values[row.ID] = &item
			}
		} else {
			var resolvedRefs *model.WorkspaceRefs
			projected, resolvedRefs, _, err = s.projection(u, principal).project(t, unique, ids, req.IncludeMeta, keys, includeRefs, expand, true, req.Compact)
			if err != nil {
				return err
			}
			out.Refs = resolvedRefs
			for i := range projected {
				values[unique[i].ID] = &projected[i]
			}
		}
		for i, id := range rowIDs {
			if v := values[id]; v != nil {
				out.Items[i] = model.ExactItem{Row: v}
			} else {
				out.Items[i] = missingItem()
			}
		}
		size, err := successBytes(out)
		if err != nil {
			return err
		}
		maxBytes := table.MaxRowBytes
		if req.CellOnly {
			maxBytes += 2 << 10
		}
		if size > maxBytes {
			if req.PreviewText && !req.CellOnly && len(unique) > 1 {
				textKeys := projectedTextFieldKeys(t, ids, keys)
				fitted, ok, fitErr := fitRowsWithinMaxBytes(projected, textKeys, maxBytes, func(cand []model.TableRowValue) (int, error) {
					byID := make(map[base.WorkspaceRowID]*model.TableRowValue, len(cand))
					for i := range cand {
						byID[unique[i].ID] = &cand[i]
					}
					trial := out
					trial.Items = make([]model.ExactItem, len(rowIDs))
					for i, id := range rowIDs {
						if v := byID[id]; v != nil {
							trial.Items[i] = model.ExactItem{Row: v}
						} else {
							trial.Items[i] = missingItem()
						}
					}
					return successBytes(trial)
				})
				if fitErr != nil {
					return fitErr
				}
				if ok {
					byID := make(map[base.WorkspaceRowID]*model.TableRowValue, len(fitted))
					for i := range fitted {
						byID[unique[i].ID] = &fitted[i]
					}
					for i, id := range rowIDs {
						if v := byID[id]; v != nil {
							out.Items[i] = model.ExactItem{Row: v}
						} else {
							out.Items[i] = missingItem()
						}
					}
					return nil
				}
			}
			return model.WorkspaceLimit("exact", "bytes", size, maxBytes)
		}
		return nil
	})
	if err != nil {
		return model.ExactResult{}, err
	}
	return out, nil
}
