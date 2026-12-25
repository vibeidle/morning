package workspace

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/errors"
)

const maxIdentityRefPreviewFields = 5

func isWorkspaceRefFieldKind(kind string) bool {
	return kind == "identity" || kind == "session" || kind == "message"
}

func isPreviewScalarKind(kind string) bool {
	switch kind {
	case "text", "number", "select", "multiSelect", "checkbox", "date", "url":
		return true
	default:
		return false
	}
}

func defaultViewScalarFields(tx *db.WorkspaceTx, t *writeTable) ([]model.TableField, error) {
	fields := t.Definition().Fields
	byID := make(map[base.WorkspaceFieldID]model.TableField, len(fields))
	for _, f := range fields {
		byID[f.ID] = f
	}
	views, err := tx.TableViews(t.ID())
	if err != nil {
		return nil, err
	}
	var layout model.TableViewLayout
	hasDefault := false
	for _, v := range views {
		if v.IsDefault {
			if decoded, decErr := v.LayoutState.Decode[model.TableViewLayout](); decErr == nil {
				layout = decoded
				hasDefault = true
			}
			break
		}
	}
	hidden := make(map[base.WorkspaceFieldID]bool, len(layout.Hidden))
	for _, id := range layout.Hidden {
		hidden[id] = true
	}
	ordered := make([]model.TableField, 0, len(fields))
	seen := make(map[base.WorkspaceFieldID]bool, len(fields))
	if hasDefault {
		for _, id := range layout.FieldOrder {
			if f, ok := byID[id]; ok && !seen[id] {
				seen[id] = true
				if !hidden[id] && isPreviewScalarKind(f.Kind) {
					ordered = append(ordered, f)
				}
			}
		}
	}
	for _, f := range fields {
		if seen[f.ID] {
			continue
		}
		seen[f.ID] = true
		if !hidden[f.ID] && isPreviewScalarKind(f.Kind) {
			ordered = append(ordered, f)
		}
	}
	return ordered, nil
}

func decodeURIList(raw jsontext.Value, multiple bool) []string {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return nil
	}
	if multiple {
		var list []string
		if json.Unmarshal(raw, &list) == nil {
			return list
		}
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}
	}
	return nil
}

func extractRowChannels(snap *table.Snapshot, row model.WorkspaceRow) ([]string, error) {
	if snap == nil {
		return nil, nil
	}
	vals, err := row.Values.Decode[cells]()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, f := range snap.Definition().Fields {
		if f.Kind != "session" && f.Kind != "message" {
			continue
		}
		raw, ok := vals[f.ID]
		if !ok {
			continue
		}
		for _, item := range decodeURIList(raw, f.Config.Multiple) {
			var chID string
			switch f.Kind {
			case "session":
				if ref, err := uri.ParseSessionURI(item); err == nil {
					chID = ref.ChannelID
				}
			case "message":
				if ref, err := uri.ParseMessageURI(item); err == nil {
					chID = ref.ChannelID
				}
			}
			if chID != "" && !seen[chID] {
				seen[chID] = true
				out = append(out, chID)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func rowSourceChannelsAuthorized(t *writeTable, row model.WorkspaceRow, principal *auth.Principal, vs *model.ViewScope) (bool, error) {
	if vs == nil && principal != nil && principal.IsAdmin() {
		return true, nil
	}
	channels, err := extractRowChannels(t.Snapshot, row)
	if err != nil {
		return false, err
	}
	for _, chID := range channels {
		if vs != nil {
			if !vs.CanReadChannel(chID) {
				return false, nil
			}
			continue
		}
		if principal == nil || !principal.CanReadChannel(chID) {
			return false, nil
		}
	}
	return true, nil
}

func buildPreviewFields(
	t *writeTable,
	cols []model.TableField,
	row model.WorkspaceRow,
	proj *readProjection,
	redactionKey []byte,
	principal *auth.Principal,
) ([]model.IdentityReferencePreviewField, error) {
	if len(cols) == 0 {
		return nil, nil
	}
	refs := make([]string, len(cols))
	for i, c := range cols {
		refs[i] = string(c.ID)
	}
	projected, _, err := t.ProjectRow(row, refs, false, "id", proj)
	if err != nil {
		return nil, err
	}
	redact := principal != nil && !principal.IsAdmin()
	out := make([]model.IdentityReferencePreviewField, 0, min(len(cols), maxIdentityRefPreviewFields))
	for _, col := range cols {
		if len(out) >= maxIdentityRefPreviewFields {
			break
		}
		raw, ok := projected.Values[string(col.ID)]
		if !ok || len(raw) == 0 || raw.Kind() == 'n' {
			continue
		}
		switch col.Kind {
		case "text", "url":
			var v string
			if json.Unmarshal(raw, &v) != nil || strings.TrimSpace(v) == "" {
				continue
			}
			if redact {
				v = redactChannelText(redactionKey, principal, v)
			}
			out = append(out, model.IdentityReferencePreviewField{Name: col.Name, Kind: col.Kind, Value: v})
		case "date":
			var v string
			if json.Unmarshal(raw, &v) != nil || strings.TrimSpace(v) == "" {
				continue
			}
			out = append(out, model.IdentityReferencePreviewField{Name: col.Name, Kind: col.Kind, Value: v})
		case "number":
			var v float64
			if json.Unmarshal(raw, &v) != nil {
				continue
			}
			out = append(out, model.IdentityReferencePreviewField{Name: col.Name, Kind: col.Kind, Value: v})
		case "checkbox":
			var v bool
			if json.Unmarshal(raw, &v) != nil {
				continue
			}
			out = append(out, model.IdentityReferencePreviewField{Name: col.Name, Kind: col.Kind, Value: v})
		case "select":
			var optID string
			if json.Unmarshal(raw, &optID) != nil || optID == "" {
				continue
			}
			var optName, optColor string
			for _, opt := range col.Config.Options {
				if string(opt.ID) == optID {
					optName = opt.Name
					optColor = opt.Color
					break
				}
			}
			if optName == "" {
				continue
			}
			if optColor == "default" {
				optColor = ""
			}
			out = append(out, model.IdentityReferencePreviewField{Name: col.Name, Kind: col.Kind, Value: optName, OptionColor: optColor})
		case "multiSelect":
			var optIDs []string
			if json.Unmarshal(raw, &optIDs) != nil || len(optIDs) == 0 {
				continue
			}
			optByID := make(map[string]model.TableOption, len(col.Config.Options))
			for _, opt := range col.Config.Options {
				optByID[string(opt.ID)] = opt
			}
			names := make([]string, 0, len(optIDs))
			firstColor := ""
			for _, oid := range optIDs {
				if opt, found := optByID[oid]; found && opt.Name != "" {
					names = append(names, opt.Name)
					if firstColor == "" && opt.Color != "" && opt.Color != "default" {
						firstColor = opt.Color
					}
				}
			}
			if len(names) == 0 {
				continue
			}
			out = append(out, model.IdentityReferencePreviewField{Name: col.Name, Kind: col.Kind, Value: names, OptionColor: firstColor})
		}
	}
	return out, nil
}

var bareMorningURIPattern = regexp.MustCompile(`morning://(?:channels|files|tables)/[^\s<>()\[\]{}"'` + "`" + `“”‘’「」『』，。；：、（）【】《》！？]+`)

func maskHrefSpans(content string, spans []hrefSpan) string {
	if len(spans) == 0 {
		return content
	}
	buf := []byte(content)
	for _, span := range spans {
		start := max(0, span.Start)
		end := min(len(buf), span.End)
		for i := start; i < end; i++ {
			buf[i] = ' '
		}
	}
	return string(buf)
}

func extractBareMorningURIsWithSpans(content string, spans []hrefSpan) []string {
	if !strings.Contains(content, "morning://") {
		return nil
	}
	masked := maskHrefSpans(content, spans)
	if !strings.Contains(masked, "morning://") {
		return nil
	}
	matches := bareMorningURIPattern.FindAllString(masked, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		cleaned := strings.TrimRight(m, ".,;:!?")
		if cleaned != "" {
			out = append(out, cleaned)
		}
	}
	return out
}

func extractBareChannelURIsWithSpans(content string, spans []hrefSpan) []string {
	return mention.ExtractBareChannelURIsWithSpans(content, spans)
}

func syncDocumentIdentityRefsWithSpans(w *db.WorkspaceTx, nodeID base.WorkspaceNodeID, links []model.WorkspaceLink, content string, spans []hrefSpan) error {
	candidates := make([]string, 0, len(links))
	seenCand := map[string]bool{}
	addCandidate := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || seenCand[raw] {
			return
		}
		seenCand[raw] = true
		candidates = append(candidates, raw)
	}
	for _, link := range links {
		addCandidate(link.Reference)
	}
	for _, bare := range extractBareChannelURIsWithSpans(content, spans) {
		addCandidate(bare)
	}

	uris := make([]string, 0, len(candidates))
	seenURI := map[string]bool{}
	for _, refStr := range candidates {
		if canonical, _, err := uri.NormalizeIdentityURI(refStr); err == nil {
			if !seenURI[canonical] {
				seenURI[canonical] = true
				uris = append(uris, canonical)
			}
			continue
		}
		if ref, err := uri.ParseSessionURI(refStr); err == nil {
			sessURI := uri.FormatSessionURI(ref.ChannelID, ref.SessionID)
			if !seenURI[sessURI] {
				seenURI[sessURI] = true
				uris = append(uris, sessURI)
			}
			continue
		}
		if ref, err := uri.ParseMessageURI(refStr); err == nil {
			sessURI := uri.FormatSessionURI(ref.ChannelID, ref.SessionID)
			if !seenURI[sessURI] {
				seenURI[sessURI] = true
				uris = append(uris, sessURI)
			}
		}
	}
	return w.ReplaceWorkspaceDocumentIdentityRefs(nodeID, uris)
}

func firstRowMessageURI(fields []model.TableField, row model.WorkspaceRow) string {
	var msgFields []base.WorkspaceFieldID
	for _, f := range fields {
		if f.Kind == "message" {
			msgFields = append(msgFields, f.ID)
		}
	}
	if len(msgFields) == 0 {
		return ""
	}
	cells, err := row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
	if err != nil {
		return ""
	}
	for _, fid := range msgFields {
		raw, ok := cells[fid]
		if !ok || len(raw) == 0 {
			continue
		}
		var single string
		if json.Unmarshal(raw, &single) == nil && single != "" {
			if _, err := uri.ParseMessageURI(single); err == nil {
				return single
			}
		}
		var many []string
		if json.Unmarshal(raw, &many) == nil {
			for _, candidate := range many {
				if _, err := uri.ParseMessageURI(candidate); err == nil {
					return candidate
				}
			}
		}
	}
	return ""
}

// Initialize is retained as an idempotent startup hook for workspace maintenance.
func (s *Service) Initialize(ctx context.Context) error {
	return nil
}

// IdentityReferences returns a cursor-paginated slice of Library documents and table rows referencing rawURI.
// It authorizes directly from the parsed URI's ChannelID and does not require a persisted identities row.
func (s *Service) IdentityReferences(ctx context.Context, rawURI string, page model.Page) ([]model.IdentityReference, error) {
	return s.IdentityReferencesMany(ctx, []string{rawURI}, page)
}

// IdentityReferencesMany returns a deduplicated, cursor-paginated slice of Library documents and table rows
// referencing the primary rawURIs[0] and any additional authorized identity URIs (such as linked Person accounts).
// The primary URI is strictly authorized first; unauthorized additional URIs are silently filtered out.
func (s *Service) IdentityReferencesMany(ctx context.Context, rawURIs []string, page model.Page) ([]model.IdentityReference, error) {
	principal, err := authorizeRead(ctx)
	if err != nil {
		return nil, err
	}
	if len(rawURIs) == 0 {
		return nil, errors.ErrInvalidArgument.New("At least one identity URI is required")
	}
	primaryCanonical, primaryRef, err := uri.NormalizeIdentityURI(rawURIs[0])
	if err != nil {
		return nil, errors.ErrInvalidArgument.New(err.Error())
	}
	if err := base.ChannelID(primaryRef.ChannelID).Validate(); err != nil {
		return nil, err
	}
	vs := model.ViewScopeFromContext(ctx)
	if vs != nil {
		switch vs.Kind {
		case model.ViewScopeKindChannel:
			if !vs.CanReadChannel(primaryRef.ChannelID) {
				return nil, errors.ErrPermissionDenied
			}
		case model.ViewScopeKindPlugin:
			if !vs.CanReadPeople() {
				return nil, errors.ErrPermissionDenied
			}
		default:
			return nil, errors.ErrPermissionDenied
		}
	}
	if !principal.IsAdmin() && !principal.CanReadChannel(primaryRef.ChannelID) {
		return nil, errors.ErrNotFound
	}
	authorizedURIs := []string{primaryCanonical}
	seen := map[string]bool{primaryCanonical: true}
	for _, extra := range rawURIs[1:] {
		canonical, ref, err := uri.NormalizeIdentityURI(extra)
		if err != nil || seen[canonical] {
			continue
		}
		if base.ChannelID(ref.ChannelID).Validate() != nil {
			continue
		}
		if vs != nil && !vs.CanReadChannel(ref.ChannelID) {
			continue
		}
		if !principal.IsAdmin() && !principal.CanReadChannel(ref.ChannelID) {
			continue
		}
		seen[canonical] = true
		authorizedURIs = append(authorizedURIs, canonical)
	}
	queryTargets := authorizedURIs
	if s.sessionExpander != nil {
		expanded, expErr := s.sessionExpander(ctx, principal, authorizedURIs)
		if expErr != nil {
			return nil, expErr
		}
		if len(expanded) > 0 {
			seenTarget := make(map[string]bool, len(authorizedURIs)+len(expanded))
			queryTargets = make([]string, 0, len(authorizedURIs)+len(expanded))
			for _, u := range authorizedURIs {
				if !seenTarget[u] {
					seenTarget[u] = true
					queryTargets = append(queryTargets, u)
				}
			}
			for _, u := range expanded {
				if !seenTarget[u] {
					seenTarget[u] = true
					queryTargets = append(queryTargets, u)
				}
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := []model.IdentityReference{}
	err = s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		refs, err := tx.WorkspaceIdentityRefsMany(queryTargets, page)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return nil
		}
		unit := transactionTables(tx)
		proj := s.projection(unit, principal)
		nodes := map[base.WorkspaceNodeID]model.WorkspaceNode{}
		paths := map[base.WorkspaceNodeID]string{}
		loadNode := func(id base.WorkspaceNodeID) (model.WorkspaceNode, string, error) {
			if node, ok := nodes[id]; ok {
				return node, paths[id], nil
			}
			node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}})
			if err != nil {
				return model.WorkspaceNode{}, "", err
			}
			p, err := tx.Path(node)
			if err != nil {
				return model.WorkspaceNode{}, "", err
			}
			nodes[id], paths[id] = node, p
			return node, p, nil
		}
		rowIDsByTable := map[base.WorkspaceNodeID][]base.WorkspaceRowID{}
		seenRow := map[batchRow]bool{}
		for _, r := range refs {
			if r.RowID == "" {
				continue
			}
			if vs != nil && !vs.CanReadTable(r.NodeID) {
				continue
			}
			key := batchRow{table: r.NodeID, row: r.RowID}
			if !seenRow[key] {
				seenRow[key] = true
				rowIDsByTable[r.NodeID] = append(rowIDsByTable[r.NodeID], r.RowID)
			}
		}
		rowsByTable := map[base.WorkspaceNodeID]map[base.WorkspaceRowID]model.WorkspaceRow{}
		previewColsByTable := map[base.WorkspaceNodeID][]model.TableField{}
		for tableID, rowIDs := range rowIDsByTable {
			t, err := unit.load(tableID)
			if err != nil {
				return err
			}
			previewCols, err := defaultViewScalarFields(tx, t)
			if err != nil {
				return err
			}
			previewColsByTable[tableID] = previewCols
			rowsByTable[tableID] = map[base.WorkspaceRowID]model.WorkspaceRow{}
			var tableRows []model.WorkspaceRow
			for chunk := range slices.Chunk(rowIDs, 500) {
				loaded, err := tx.WorkspaceRowsByID(tableID, chunk)
				if err != nil {
					return err
				}
				for _, row := range loaded {
					rowsByTable[tableID][row.ID] = row
					tableRows = append(tableRows, row)
				}
			}
			var primaryIDs []base.WorkspaceFieldID
			for _, f := range t.Definition().Fields {
				if f.Primary {
					primaryIDs = append(primaryIDs, f.ID)
					break
				}
			}
			if len(primaryIDs) > 0 {
				if err := proj.preloadTableRows(t, tableRows, primaryIDs); err != nil {
					return err
				}
			}
		}
		out = make([]model.IdentityReference, 0, len(refs))
		for _, r := range refs {
			if vs != nil && (r.RowID == "" || !vs.CanReadTable(r.NodeID)) {
				continue
			}
			node, p, err := loadNode(r.NodeID)
			if err != nil {
				return err
			}
			if r.RowID == "" {
				out = append(out, model.IdentityReference{
					Kind:      "document",
					NodeID:    r.NodeID,
					Path:      p,
					Title:     strings.TrimSuffix(node.Name, ".md"),
					Reference: uri.FormatFileURI(r.NodeID),
				})
				continue
			}
			t, err := unit.load(r.NodeID)
			if err != nil {
				return err
			}
			tableTitle := strings.TrimSuffix(node.Name, ".data")
			fieldIDSet := make(map[base.WorkspaceFieldID]bool, len(r.FieldIDs)+1)
			for _, fid := range r.FieldIDs {
				if fid != "" {
					fieldIDSet[fid] = true
				}
			}
			if len(fieldIDSet) == 0 && r.FieldID != "" {
				fieldIDSet[r.FieldID] = true
			}
			fieldNames := make([]string, 0, len(fieldIDSet))
			matched := make(map[base.WorkspaceFieldID]bool, len(fieldIDSet))
			for _, defField := range t.Definition().Fields {
				if fieldIDSet[defField.ID] {
					fieldNames = append(fieldNames, defField.Name)
					matched[defField.ID] = true
				}
			}
			for _, fid := range r.FieldIDs {
				if !matched[fid] {
					fieldNames = append(fieldNames, string(fid))
					matched[fid] = true
				}
			}
			fieldName := string(r.FieldID)
			if len(fieldNames) > 0 {
				fieldName = fieldNames[0]
			}
			row, ok := rowsByTable[r.NodeID][r.RowID]
			if !ok {
				continue
			}
			rowAuthorized, err := rowSourceChannelsAuthorized(t, row, principal, vs)
			if err != nil {
				return err
			}
			rowTitle := string(r.RowID)
			var previewFields []model.IdentityReferencePreviewField
			var sourceMsgURI string
			if rowAuthorized {
				title, err := t.Title(row, proj)
				if err != nil {
					return err
				}
				if title != "" {
					if principal != nil && !principal.IsAdmin() {
						title = redactChannelText(s.redactionKey, principal, title)
					}
					rowTitle = title
				}
				previewFields, err = buildPreviewFields(t, previewColsByTable[r.NodeID], row, proj, s.redactionKey, principal)
				if err != nil {
					return err
				}
				sourceMsgURI = firstRowMessageURI(t.Definition().Fields, row)
				if sourceMsgURI != "" && principal != nil && !principal.IsAdmin() {
					if msgRef, mErr := uri.ParseMessageURI(sourceMsgURI); mErr == nil {
						if _, isRedacted := proj.RedactChannelURI(msgRef.ChannelID, sourceMsgURI); isRedacted {
							sourceMsgURI = ""
						}
					}
				}
			}
			out = append(out, model.IdentityReference{
				Kind:             "row",
				NodeID:           r.NodeID,
				Path:             p,
				Title:            tableTitle,
				FieldID:          r.FieldID,
				FieldName:        fieldName,
				FieldNames:       fieldNames,
				RowID:            r.RowID,
				RowTitle:         rowTitle,
				SourceMessageURI: sourceMsgURI,
				PreviewFields:    previewFields,
				Reference:        uri.FormatRowURI(r.NodeID, r.RowID),
			})
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

func previewFieldMatchText(pf model.IdentityReferencePreviewField) string {
	switch v := pf.Value.(type) {
	case string:
		return v
	case []string:
		return strings.Join(v, " ")
	default:
		return fmt.Sprint(v)
	}
}

func docPreviewExcerpt(content string) string {
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(strings.TrimLeft(line, "#>*+- "))
		if trimmed != "" {
			runes := []rune(trimmed)
			if len(runes) > 160 {
				return string(runes[:160]) + "…"
			}
			return trimmed
		}
	}
	return ""
}

// QueryIdentityContent resolves all authorized Library document and table row backlinks for targetURIs,
// mapping every hit's targetURI through targetToAccounts to preserve complete viaAccountURIs[],
// applying M11/channel redaction projection BEFORE keyword filtering.
func (s *Service) QueryIdentityContent(
	ctx context.Context,
	principal *auth.Principal,
	targetURIs []string,
	targetToAccounts map[string][]string,
	keyword string,
) ([]model.IdentityContentItem, error) {
	if principal == nil || !principal.CanReadWorkspace() || len(targetURIs) == 0 {
		return nil, nil
	}
	vs := model.ViewScopeFromContext(ctx)
	ctx, cancel := withQueryGuard(ctx)
	defer cancel()
	kwLower := strings.ToLower(strings.TrimSpace(keyword))
	var out []model.IdentityContentItem
	err := s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		hits, err := tx.WorkspaceIdentityRefHits(targetURIs)
		if err != nil || len(hits) == 0 {
			return err
		}
		type resourceAgg struct {
			nodeID    base.WorkspaceNodeID
			rowID     base.WorkspaceRowID
			fieldSet  map[base.WorkspaceFieldID]bool
			viaSet    map[string]bool
			updatedAt time.Time
		}
		type aggKey struct {
			nodeID base.WorkspaceNodeID
			rowID  base.WorkspaceRowID
		}
		aggs := make(map[aggKey]*resourceAgg)
		for _, h := range hits {
			if vs != nil {
				if h.RowID == "" {
					if !vs.CanReadDocuments() {
						continue
					}
				} else if !vs.CanReadTable(h.NodeID) {
					continue
				}
			}
			k := aggKey{nodeID: h.NodeID, rowID: h.RowID}
			agg, ok := aggs[k]
			if !ok {
				agg = &resourceAgg{
					nodeID:    h.NodeID,
					rowID:     h.RowID,
					fieldSet:  make(map[base.WorkspaceFieldID]bool),
					viaSet:    make(map[string]bool),
					updatedAt: h.UpdatedAt,
				}
				aggs[k] = agg
			}
			if h.UpdatedAt.After(agg.updatedAt) {
				agg.updatedAt = h.UpdatedAt
			}
			if h.FieldID != "" {
				agg.fieldSet[h.FieldID] = true
			}
			if accounts := targetToAccounts[h.TargetURI]; len(accounts) > 0 {
				for _, acc := range accounts {
					agg.viaSet[acc] = true
				}
			} else if _, err := uri.ParseIdentityURI(h.TargetURI); err == nil {
				agg.viaSet[h.TargetURI] = true
			}
		}

		unit := transactionTables(tx)
		proj := s.projection(unit, principal)
		nodes := map[base.WorkspaceNodeID]model.WorkspaceNode{}
		paths := map[base.WorkspaceNodeID]string{}
		loadNode := func(id base.WorkspaceNodeID) (model.WorkspaceNode, string, error) {
			if node, ok := nodes[id]; ok {
				return node, paths[id], nil
			}
			node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}})
			if err != nil {
				return model.WorkspaceNode{}, "", err
			}
			p, err := tx.Path(node)
			if err != nil {
				return model.WorkspaceNode{}, "", err
			}
			nodes[id], paths[id] = node, p
			return node, p, nil
		}

		rowIDsByTable := map[base.WorkspaceNodeID][]base.WorkspaceRowID{}
		for _, agg := range aggs {
			if agg.rowID != "" {
				rowIDsByTable[agg.nodeID] = append(rowIDsByTable[agg.nodeID], agg.rowID)
			}
		}
		rowsByTable := map[base.WorkspaceNodeID]map[base.WorkspaceRowID]model.WorkspaceRow{}
		previewColsByTable := map[base.WorkspaceNodeID][]model.TableField{}
		for tableID, rowIDs := range rowIDsByTable {
			t, err := unit.load(tableID)
			if err != nil {
				return err
			}
			previewCols, err := defaultViewScalarFields(tx, t)
			if err != nil {
				return err
			}
			previewColsByTable[tableID] = previewCols
			rowsByTable[tableID] = map[base.WorkspaceRowID]model.WorkspaceRow{}
			var tableRows []model.WorkspaceRow
			for chunk := range slices.Chunk(rowIDs, 500) {
				loaded, err := tx.WorkspaceRowsByID(tableID, chunk)
				if err != nil {
					return err
				}
				for _, row := range loaded {
					rowsByTable[tableID][row.ID] = row
					tableRows = append(tableRows, row)
				}
			}
			var primaryIDs []base.WorkspaceFieldID
			for _, f := range t.Definition().Fields {
				if f.Primary {
					primaryIDs = append(primaryIDs, f.ID)
					break
				}
			}
			if len(primaryIDs) > 0 {
				if err := proj.preloadTableRows(t, tableRows, primaryIDs); err != nil {
					return err
				}
			}
		}

		isAdmin := principal.IsAdmin()
		for _, agg := range aggs {
			node, p, err := loadNode(agg.nodeID)
			if err != nil {
				return err
			}
			via := make([]string, 0, len(agg.viaSet))
			for u := range agg.viaSet {
				via = append(via, u)
			}
			slices.Sort(via)

			if agg.rowID == "" {
				title := strings.TrimSuffix(node.Name, ".md")
				visibleContent := node.Content
				if !isAdmin {
					visibleContent = redactChannelText(s.redactionKey, principal, visibleContent)
				}
				summary := docPreviewExcerpt(visibleContent)
				if kwLower != "" {
					hay := strings.ToLower(title + "\n" + p + "\n" + visibleContent)
					if !strings.Contains(hay, kwLower) {
						continue
					}
				}
				out = append(out, model.IdentityContentItem{
					Kind:           model.IdentityContentKindDocument,
					ResourceKey:    string(agg.nodeID),
					Title:          title,
					Subtitle:       p,
					Summary:        summary,
					UpdatedAt:      agg.updatedAt,
					ViaAccountURIs: via,
					NodeID:         agg.nodeID,
					Path:           p,
					Reference:      uri.FormatFileURI(agg.nodeID),
				})
				continue
			}

			t, err := unit.load(agg.nodeID)
			if err != nil {
				return err
			}
			tableTitle := strings.TrimSuffix(node.Name, ".data")
			fieldNames := make([]string, 0, len(agg.fieldSet))
			matched := make(map[base.WorkspaceFieldID]bool, len(agg.fieldSet))
			for _, defField := range t.Definition().Fields {
				if agg.fieldSet[defField.ID] {
					fieldNames = append(fieldNames, defField.Name)
					matched[defField.ID] = true
				}
			}
			for fid := range agg.fieldSet {
				if !matched[fid] {
					fieldNames = append(fieldNames, string(fid))
				}
			}
			row, ok := rowsByTable[agg.nodeID][agg.rowID]
			if !ok {
				continue
			}
			rowAuthorized, err := rowSourceChannelsAuthorized(t, row, principal, vs)
			if err != nil {
				return err
			}
			rowTitle := string(agg.rowID)
			var previewFields []model.IdentityReferencePreviewField
			var sourceMsgURI string
			if rowAuthorized {
				title, err := t.Title(row, proj)
				if err != nil {
					return err
				}
				if title != "" {
					if !isAdmin {
						title = redactChannelText(s.redactionKey, principal, title)
					}
					rowTitle = title
				}
				previewFields, err = buildPreviewFields(t, previewColsByTable[agg.nodeID], row, proj, s.redactionKey, principal)
				if err != nil {
					return err
				}
				sourceMsgURI = firstRowMessageURI(t.Definition().Fields, row)
				if sourceMsgURI != "" && !isAdmin {
					if msgRef, mErr := uri.ParseMessageURI(sourceMsgURI); mErr == nil {
						if _, isRedacted := proj.RedactChannelURI(msgRef.ChannelID, sourceMsgURI); isRedacted {
							sourceMsgURI = ""
						}
					}
				}
			}
			var summaryParts []string
			for _, pf := range previewFields {
				txt := strings.TrimSpace(previewFieldMatchText(pf))
				if txt != "" {
					summaryParts = append(summaryParts, pf.Name+": "+txt)
				}
			}
			summary := strings.Join(summaryParts, " · ")
			if kwLower != "" {
				var hayParts []string
				hayParts = append(hayParts, tableTitle, p, rowTitle)
				hayParts = append(hayParts, fieldNames...)
				for _, pf := range previewFields {
					hayParts = append(hayParts, pf.Name, previewFieldMatchText(pf))
				}
				if !strings.Contains(strings.ToLower(strings.Join(hayParts, "\n")), kwLower) {
					continue
				}
			}
			out = append(out, model.IdentityContentItem{
				Kind:             model.IdentityContentKindTableRow,
				ResourceKey:      string(agg.nodeID) + "/" + string(agg.rowID),
				Title:            rowTitle,
				Subtitle:         tableTitle,
				Summary:          summary,
				UpdatedAt:        agg.updatedAt,
				ViaAccountURIs:   via,
				NodeID:           agg.nodeID,
				Path:             p,
				RowID:            agg.rowID,
				FieldNames:       fieldNames,
				PreviewFields:    previewFields,
				SourceMessageURI: sourceMsgURI,
				Reference:        uri.FormatRowURI(agg.nodeID, agg.rowID),
			})
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}
