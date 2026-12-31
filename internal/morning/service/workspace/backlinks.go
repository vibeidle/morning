package workspace

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/mediaref"
)

const (
	defaultBacklinksLimit = 50
	maxBacklinksLimit     = 100
	maxBacklinkExcerpt    = 160
)

var bareBacklinkURIPattern = regexp.MustCompile(`(?i)(?:morning://(?:files|tables)/[^\s<>'"()\[\]{}]+|media://[^\s<>'"()\[\]{}]+|/files/file_[A-Za-z0-9_-]+)`)

type backlinkCursor struct {
	UpdatedAtNano int64  `json:"u"`
	SourceKey     string `json:"k"`
}

func encodeBacklinkCursor(item model.WorkspaceBacklinkItem) string {
	raw, err := json.Marshal(backlinkCursor{
		UpdatedAtNano: item.UpdatedAt.UTC().UnixNano(),
		SourceKey:     backlinkSourceKey(item.SourceKind, item.SourceNodeID, item.SourceRowID),
	})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeBacklinkCursor(raw string) (*backlinkCursor, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 512 {
		return nil, invalidCursor()
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, invalidCursor()
	}
	var cursor backlinkCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.SourceKey == "" {
		return nil, invalidCursor()
	}
	return &cursor, nil
}

func backlinkSourceKey(kind string, nodeID base.WorkspaceNodeID, rowID base.WorkspaceRowID) string {
	return kind + ":" + string(nodeID) + ":" + string(rowID)
}

// Backlinks returns stably paginated Library-internal incoming references for a node, table row, or managed file
// by combining search_fragments, workspace_relations, and workspace_members with AST link verification and redaction.
func (s *Service) Backlinks(ctx context.Context, in model.WorkspaceBacklinksInput) (model.WorkspaceBacklinksPage, error) {
	page := model.WorkspaceBacklinksPage{Items: []model.WorkspaceBacklinkItem{}}
	principal, err := authorizeRead(ctx)
	if err != nil {
		return page, err
	}
	if err := validateBacklinksInput(&in); err != nil {
		return page, err
	}
	cursor, err := decodeBacklinkCursor(in.After)
	if err != nil {
		return page, err
	}
	ctx, cancel := withQueryGuard(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return page, err
	}

	vs := model.ViewScopeFromContext(ctx)
	targetToken := in.TargetID
	if in.TargetKind == "row" {
		targetToken = string(in.TargetRowID)
	}
	terms, err := lexical.Query(targetToken)
	if err != nil {
		return page, model.WorkspaceFailure("invalid_field", "Invalid target identifier")
	}

	err = s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		if err := tx.ApplyQueryGuard(ctx); err != nil {
			return err
		}
		u := transactionTables(tx)
		u.viewScope = vs
		proj := s.projection(u, principal)

		candidates, err := tx.FindBacklinkSearchCandidates(terms, 2000)
		if err != nil {
			return err
		}
		var relations []model.WorkspaceRelation
		if in.TargetKind == "node" || in.TargetKind == "row" {
			relations, err = tx.IncomingRowRelations(base.WorkspaceNodeID(in.TargetID), in.TargetRowID)
			if err != nil {
				return err
			}
		}
		var members []model.WorkspaceMember
		if in.TargetKind == "file" {
			members, err = tx.IncomingFileMembers(MemberDigest(in.TargetID))
			if err != nil {
				return err
			}
		}

		dedup := map[string]model.WorkspaceBacklinkItem{}
		putItem := func(item model.WorkspaceBacklinkItem, strong bool) {
			key := backlinkSourceKey(item.SourceKind, item.SourceNodeID, item.SourceRowID)
			existing, ok := dedup[key]
			if !ok {
				dedup[key] = item
				return
			}
			if strong && existing.ReferenceKind == "link" {
				if item.Excerpt == "" {
					item.Excerpt = existing.Excerpt
				}
				dedup[key] = item
				return
			}
			if !strong && existing.Excerpt == "" && item.Excerpt != "" {
				existing.Excerpt = item.Excerpt
				dedup[key] = existing
			}
		}

		if err := s.collectRelationBacklinks(u, proj, principal, vs, in, relations, putItem); err != nil {
			return err
		}
		if err := s.collectAttachmentBacklinks(u, proj, principal, vs, in, members, putItem); err != nil {
			return err
		}
		if err := s.collectSearchBacklinks(u, proj, principal, vs, in, candidates, putItem); err != nil {
			return err
		}

		all := make([]model.WorkspaceBacklinkItem, 0, len(dedup))
		for _, item := range dedup {
			all = append(all, item)
		}
		slices.SortFunc(all, func(a, b model.WorkspaceBacklinkItem) int {
			if cmpTime := cmp.Compare(b.UpdatedAt.UTC().UnixNano(), a.UpdatedAt.UTC().UnixNano()); cmpTime != 0 {
				return cmpTime
			}
			return cmp.Compare(
				backlinkSourceKey(a.SourceKind, a.SourceNodeID, a.SourceRowID),
				backlinkSourceKey(b.SourceKind, b.SourceNodeID, b.SourceRowID),
			)
		})

		page.Total = len(all)
		filtered := all
		if cursor != nil {
			filtered = make([]model.WorkspaceBacklinkItem, 0, len(all))
			for _, item := range all {
				uNano := item.UpdatedAt.UTC().UnixNano()
				key := backlinkSourceKey(item.SourceKind, item.SourceNodeID, item.SourceRowID)
				if uNano < cursor.UpdatedAtNano || (uNano == cursor.UpdatedAtNano && key > cursor.SourceKey) {
					filtered = append(filtered, item)
				}
			}
		}
		if len(filtered) > in.Limit {
			page.Items = filtered[:in.Limit]
			page.HasMore = true
			page.NextAfter = encodeBacklinkCursor(page.Items[len(page.Items)-1])
		} else {
			page.Items = filtered
			page.HasMore = false
		}
		if page.Items == nil {
			page.Items = []model.WorkspaceBacklinkItem{}
		}
		return nil
	})
	if ctx.Err() != nil {
		return page, ctx.Err()
	}
	return page, err
}

func validateBacklinksInput(in *model.WorkspaceBacklinksInput) error {
	switch in.TargetKind {
	case "node":
		if in.TargetID == "" || base.WorkspaceNodeID(in.TargetID).Validate() != nil {
			return model.WorkspaceFailure("invalid_field", "Expected valid workspace node targetID")
		}
		if in.TargetRowID != "" {
			return model.WorkspaceFailure("invalid_field", "targetRowID is only allowed when targetKind is row")
		}
	case "row":
		if in.TargetID == "" || base.WorkspaceNodeID(in.TargetID).Validate() != nil {
			return model.WorkspaceFailure("invalid_field", "Expected valid table node targetID")
		}
		if in.TargetRowID == "" || in.TargetRowID.Validate() != nil {
			return model.WorkspaceFailure("invalid_field", "Expected valid targetRowID when targetKind is row")
		}
	case "file":
		if in.TargetID == "" || base.FileID(in.TargetID).Validate() != nil {
			return model.WorkspaceFailure("invalid_field", "Expected valid file targetID")
		}
		if in.TargetRowID != "" {
			return model.WorkspaceFailure("invalid_field", "targetRowID is only allowed when targetKind is row")
		}
	default:
		return model.WorkspaceFailure("invalid_field", "Expected targetKind to be node, row, or file")
	}
	if in.Limit == 0 {
		in.Limit = defaultBacklinksLimit
	}
	if in.Limit < 1 || in.Limit > maxBacklinksLimit {
		return model.WorkspaceFailure("invalid_field", "Expected limit from 1 to 100")
	}
	return nil
}

func (s *Service) collectRelationBacklinks(
	u *writeUnit,
	proj *readProjection,
	principal *auth.Principal,
	vs *model.ViewScope,
	in model.WorkspaceBacklinksInput,
	relations []model.WorkspaceRelation,
	put func(model.WorkspaceBacklinkItem, bool),
) error {
	if len(relations) == 0 {
		return nil
	}
	byTable := map[base.WorkspaceNodeID][]model.WorkspaceRelation{}
	tableIDs := []base.WorkspaceNodeID{}
	for _, rel := range relations {
		if rel.SourceTableID == "" || rel.SourceID == "" || rel.SourceID == string(rel.SourceTableID) {
			continue
		}
		if vs != nil && !vs.CanReadTable(rel.SourceTableID) {
			continue
		}
		rowID := base.WorkspaceRowID(rel.SourceID)
		if rowID.Validate() != nil {
			continue
		}
		if in.TargetKind == "row" && rel.SourceTableID == base.WorkspaceNodeID(in.TargetID) && rowID == in.TargetRowID {
			continue
		}
		if in.TargetKind == "node" && rel.SourceTableID == base.WorkspaceNodeID(in.TargetID) {
			continue
		}
		if _, ok := byTable[rel.SourceTableID]; !ok {
			tableIDs = append(tableIDs, rel.SourceTableID)
		}
		byTable[rel.SourceTableID] = append(byTable[rel.SourceTableID], rel)
	}
	if len(tableIDs) == 0 {
		return nil
	}
	nodeSummaries, err := u.WorkspaceNodesWithPaths(tableIDs)
	if err != nil {
		return err
	}
	for _, tableID := range tableIDs {
		summary, ok := nodeSummaries[tableID]
		if !ok || summary.Kind != "table" {
			continue
		}
		t, err := u.load(tableID)
		if err != nil {
			continue
		}
		fieldByID := map[base.WorkspaceFieldID]model.TableField{}
		for _, f := range t.Definition().Fields {
			fieldByID[f.ID] = f
		}
		rowIDSet := map[base.WorkspaceRowID]bool{}
		rowIDs := []base.WorkspaceRowID{}
		for _, rel := range byTable[tableID] {
			rid := base.WorkspaceRowID(rel.SourceID)
			if !rowIDSet[rid] {
				rowIDSet[rid] = true
				rowIDs = append(rowIDs, rid)
			}
		}
		rows, err := u.WorkspaceRowsByID(tableID, rowIDs)
		if err != nil {
			return err
		}
		rowByID := map[base.WorkspaceRowID]model.WorkspaceRow{}
		for _, row := range rows {
			rowByID[row.ID] = row
		}
		for _, rel := range byTable[tableID] {
			field, exists := fieldByID[rel.FieldID]
			if !exists {
				continue
			}
			if in.TargetKind == "row" && field.Kind != "relation" {
				continue
			}
			if in.TargetKind == "node" && field.Kind != "file" {
				continue
			}
			row, exists := rowByID[base.WorkspaceRowID(rel.SourceID)]
			if !exists {
				continue
			}
			allowed, err := rowSourceChannelsAuthorized(t, row, principal, vs)
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			rowTitle, err := t.Title(row, proj)
			if err != nil {
				rowTitle = string(row.ID)
			}
			rowTitle = redactChannelText(s.redactionKey, principal, rowTitle)
			excerpt := s.buildRowFallbackExcerpt(t, row, field, principal)
			put(model.WorkspaceBacklinkItem{
				SourceKind:      "row",
				SourceNodeID:    tableID,
				SourcePath:      summary.Path,
				SourceTitle:     path.Base(summary.Path),
				SourceRowID:     row.ID,
				SourceRowTitle:  rowTitle,
				SourceFieldName: field.Name,
				ReferenceKind:   "relation",
				Excerpt:         excerpt,
				UpdatedAt:       row.UpdatedAt,
			}, true)
		}
	}
	return nil
}

func (s *Service) collectAttachmentBacklinks(
	u *writeUnit,
	proj *readProjection,
	principal *auth.Principal,
	vs *model.ViewScope,
	in model.WorkspaceBacklinksInput,
	members []model.WorkspaceMember,
	put func(model.WorkspaceBacklinkItem, bool),
) error {
	if len(members) == 0 {
		return nil
	}
	byTable := map[base.WorkspaceNodeID][]model.WorkspaceMember{}
	tableIDs := []base.WorkspaceNodeID{}
	for _, m := range members {
		if m.TableID == "" || m.RowID == "" {
			continue
		}
		if vs != nil && !vs.CanReadTable(m.TableID) {
			continue
		}
		if _, ok := byTable[m.TableID]; !ok {
			tableIDs = append(tableIDs, m.TableID)
		}
		byTable[m.TableID] = append(byTable[m.TableID], m)
	}
	if len(tableIDs) == 0 {
		return nil
	}
	nodeSummaries, err := u.WorkspaceNodesWithPaths(tableIDs)
	if err != nil {
		return err
	}
	for _, tableID := range tableIDs {
		summary, ok := nodeSummaries[tableID]
		if !ok || summary.Kind != "table" {
			continue
		}
		t, err := u.load(tableID)
		if err != nil {
			continue
		}
		fieldByID := map[base.WorkspaceFieldID]model.TableField{}
		for _, f := range t.Definition().Fields {
			fieldByID[f.ID] = f
		}
		rowIDSet := map[base.WorkspaceRowID]bool{}
		rowIDs := []base.WorkspaceRowID{}
		for _, m := range byTable[tableID] {
			if field, ok := fieldByID[m.FieldID]; !ok || field.Kind != "attachment" {
				continue
			}
			if !rowIDSet[m.RowID] {
				rowIDSet[m.RowID] = true
				rowIDs = append(rowIDs, m.RowID)
			}
		}
		if len(rowIDs) == 0 {
			continue
		}
		rows, err := u.WorkspaceRowsByID(tableID, rowIDs)
		if err != nil {
			return err
		}
		rowByID := map[base.WorkspaceRowID]model.WorkspaceRow{}
		for _, row := range rows {
			rowByID[row.ID] = row
		}
		for _, m := range byTable[tableID] {
			field, exists := fieldByID[m.FieldID]
			if !exists || field.Kind != "attachment" {
				continue
			}
			row, exists := rowByID[m.RowID]
			if !exists {
				continue
			}
			if !rowFieldContainsAttachment(row, field.ID, in.TargetID) {
				continue
			}
			allowed, err := rowSourceChannelsAuthorized(t, row, principal, vs)
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			rowTitle, err := t.Title(row, proj)
			if err != nil {
				rowTitle = string(row.ID)
			}
			rowTitle = redactChannelText(s.redactionKey, principal, rowTitle)
			excerpt := s.buildRowFallbackExcerpt(t, row, field, principal)
			put(model.WorkspaceBacklinkItem{
				SourceKind:      "row",
				SourceNodeID:    tableID,
				SourcePath:      summary.Path,
				SourceTitle:     path.Base(summary.Path),
				SourceRowID:     row.ID,
				SourceRowTitle:  rowTitle,
				SourceFieldName: field.Name,
				ReferenceKind:   "attachment",
				Excerpt:         excerpt,
				UpdatedAt:       row.UpdatedAt,
			}, true)
		}
	}
	return nil
}

func rowFieldContainsAttachment(row model.WorkspaceRow, fieldID base.WorkspaceFieldID, targetFileID string) bool {
	cells, err := row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
	if err != nil {
		return false
	}
	raw, ok := cells[fieldID]
	if !ok || len(raw) == 0 || raw.Kind() == 'n' {
		return false
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err == nil {
		return slices.Contains(ids, targetFileID)
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return single == targetFileID
	}
	return false
}

func (s *Service) collectSearchBacklinks(
	u *writeUnit,
	proj *readProjection,
	principal *auth.Principal,
	vs *model.ViewScope,
	in model.WorkspaceBacklinksInput,
	candidates []db.SearchBacklinkCandidate,
	put func(model.WorkspaceBacklinkItem, bool),
) error {
	if len(candidates) == 0 {
		return nil
	}
	nodeIDs := []base.WorkspaceNodeID{}
	seenNodes := map[base.WorkspaceNodeID]bool{}
	rowCandByTable := map[base.WorkspaceNodeID][]base.WorkspaceRowID{}
	seenRows := map[batchRow]bool{}
	docCandIDs := []base.WorkspaceNodeID{}
	tableDescCandIDs := []base.WorkspaceNodeID{}

	for _, c := range candidates {
		if c.NodeID == "" {
			continue
		}
		if !seenNodes[c.NodeID] {
			seenNodes[c.NodeID] = true
			nodeIDs = append(nodeIDs, c.NodeID)
		}
		switch c.Kind {
		case "document", "dashboard":
			if vs != nil && !vs.CanReadDocuments() {
				continue
			}
			if in.TargetKind == "node" && c.NodeID == base.WorkspaceNodeID(in.TargetID) {
				continue
			}
			docCandIDs = append(docCandIDs, c.NodeID)
		case "table":
			if vs != nil && !vs.CanReadTable(c.NodeID) {
				continue
			}
			if in.TargetKind == "node" && c.NodeID == base.WorkspaceNodeID(in.TargetID) {
				continue
			}
			tableDescCandIDs = append(tableDescCandIDs, c.NodeID)
		case "row":
			if c.RowID == "" {
				continue
			}
			if vs != nil && !vs.CanReadTable(c.NodeID) {
				continue
			}
			if in.TargetKind == "row" && c.NodeID == base.WorkspaceNodeID(in.TargetID) && c.RowID == in.TargetRowID {
				continue
			}
			if in.TargetKind == "node" && c.NodeID == base.WorkspaceNodeID(in.TargetID) {
				continue
			}
			key := batchRow{table: c.NodeID, row: c.RowID}
			if !seenRows[key] {
				seenRows[key] = true
				rowCandByTable[c.NodeID] = append(rowCandByTable[c.NodeID], c.RowID)
			}
		}
	}

	summaries, err := u.WorkspaceNodesWithPaths(nodeIDs)
	if err != nil {
		return err
	}

	for _, docID := range docCandIDs {
		summary, ok := summaries[docID]
		if !ok {
			continue
		}
		node, err := u.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: docID}})
		if err != nil {
			continue
		}
		if node.Kind != "document" && node.Kind != "dashboard" {
			continue
		}
		excerpt, matched := s.matchAndExcerpt(node.Content, principal, in)
		if !matched && node.Description != "" {
			excerpt, matched = s.matchAndExcerpt(node.Description, principal, in)
		}
		if !matched {
			continue
		}
		put(model.WorkspaceBacklinkItem{
			SourceKind:    node.Kind,
			SourceNodeID:  node.ID,
			SourcePath:    summary.Path,
			SourceTitle:   redactChannelText(s.redactionKey, principal, node.Name),
			ReferenceKind: "link",
			Excerpt:       excerpt,
			UpdatedAt:     node.UpdatedAt,
		}, false)
	}

	for _, tableID := range tableDescCandIDs {
		summary, ok := summaries[tableID]
		if !ok || summary.Kind != "table" {
			continue
		}
		node, err := u.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: tableID}})
		if err != nil {
			continue
		}
		excerpt, matched := s.matchAndExcerpt(node.Description, principal, in)
		if !matched {
			continue
		}
		put(model.WorkspaceBacklinkItem{
			SourceKind:    "table",
			SourceNodeID:  node.ID,
			SourcePath:    summary.Path,
			SourceTitle:   redactChannelText(s.redactionKey, principal, node.Name),
			ReferenceKind: "link",
			Excerpt:       excerpt,
			UpdatedAt:     node.UpdatedAt,
		}, false)
	}

	for tableID, rowIDs := range rowCandByTable {
		summary, ok := summaries[tableID]
		if !ok || summary.Kind != "table" {
			continue
		}
		t, err := u.load(tableID)
		if err != nil {
			continue
		}
		def := t.Definition()
		rows, err := u.WorkspaceRowsByID(tableID, rowIDs)
		if err != nil {
			return err
		}
		for _, row := range rows {
			allowed, err := rowSourceChannelsAuthorized(t, row, principal, vs)
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			cells, err := row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
			if err != nil {
				continue
			}
			matchedFieldName := ""
			matchedExcerpt := ""
			for _, field := range def.Fields {
				if field.Kind != "text" && field.Kind != "url" {
					continue
				}
				rawVal, exists := cells[field.ID]
				if !exists || len(rawVal) == 0 || rawVal.Kind() == 'n' {
					continue
				}
				var cellStr string
				if err := json.Unmarshal(rawVal, &cellStr); err != nil || cellStr == "" {
					continue
				}
				excerpt, matched := s.matchAndExcerpt(cellStr, principal, in)
				if matched {
					matchedFieldName = field.Name
					matchedExcerpt = excerpt
					break
				}
			}
			if matchedFieldName == "" {
				continue
			}
			rowTitle, err := t.Title(row, proj)
			if err != nil {
				rowTitle = string(row.ID)
			}
			rowTitle = redactChannelText(s.redactionKey, principal, rowTitle)
			put(model.WorkspaceBacklinkItem{
				SourceKind:      "row",
				SourceNodeID:    tableID,
				SourcePath:      summary.Path,
				SourceTitle:     path.Base(summary.Path),
				SourceRowID:     row.ID,
				SourceRowTitle:  rowTitle,
				SourceFieldName: matchedFieldName,
				ReferenceKind:   "link",
				Excerpt:         matchedExcerpt,
				UpdatedAt:       row.UpdatedAt,
			}, false)
		}
	}
	return nil
}

func (s *Service) buildRowFallbackExcerpt(t *writeTable, row model.WorkspaceRow, refField model.TableField, principal *auth.Principal) string {
	cells, err := row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
	if err != nil {
		return truncateRunes(refField.Name, maxBacklinkExcerpt)
	}
	parts := []string{}
	for _, field := range t.Definition().Fields {
		if field.Primary || field.ID == refField.ID {
			continue
		}
		if field.Kind != "text" && field.Kind != "url" && field.Kind != "select" {
			continue
		}
		rawVal, ok := cells[field.ID]
		if !ok || len(rawVal) == 0 || rawVal.Kind() == 'n' {
			continue
		}
		var textVal string
		if err := json.Unmarshal(rawVal, &textVal); err != nil || strings.TrimSpace(textVal) == "" {
			continue
		}
		if field.Kind == "select" {
			for _, opt := range field.Config.Options {
				if string(opt.ID) == textVal {
					textVal = opt.Name
					break
				}
			}
		}
		redacted := redactChannelText(s.redactionKey, principal, textVal)
		cleaned := collapseWhitespace(redacted)
		if cleaned != "" {
			parts = append(parts, field.Name+": "+cleaned)
		}
		if len(parts) >= 2 {
			break
		}
	}
	if len(parts) == 0 {
		return truncateRunes(refField.Name, maxBacklinkExcerpt)
	}
	return truncateRunes(strings.Join(parts, " · "), maxBacklinkExcerpt)
}

func (s *Service) matchAndExcerpt(rawText string, principal *auth.Principal, in model.WorkspaceBacklinksInput) (string, bool) {
	if rawText == "" {
		return "", false
	}
	redacted := redactChannelText(s.redactionKey, principal, rawText)
	start, end, ok := findMatchingBacklinkSpan(redacted, in.TargetKind, in.TargetID, in.TargetRowID)
	if !ok {
		return "", false
	}
	return excerptAroundSpan(redacted, start, end, maxBacklinkExcerpt), true
}

func findMatchingBacklinkSpan(content, targetKind, targetID string, targetRowID base.WorkspaceRowID) (int, int, bool) {
	if mention.HasMarkdownLinks(content) {
		spans, textSegs, err := mention.ParseMarkdownHrefs(content, true)
		if err == nil {
			for _, span := range spans {
				if hrefMatchesBacklinkTarget(span.Value, targetKind, targetID, targetRowID) {
					return span.Start, span.End, true
				}
			}
			for _, seg := range textSegs {
				if seg.Start < 0 || seg.Stop > len(content) || seg.Start >= seg.Stop {
					continue
				}
				if s, e, ok := findBareBacklinkURI(content[seg.Start:seg.Stop], targetKind, targetID, targetRowID); ok {
					return seg.Start + s, seg.Start + e, true
				}
			}
		}
	}
	return findNonCodeBacklinkSpan(content, targetKind, targetID, targetRowID)
}

func findNonCodeBacklinkSpan(content, targetKind, targetID string, targetRowID base.WorkspaceRowID) (int, int, bool) {
	source := []byte(content)
	p := parser.NewParser(
		parser.WithBlockParsers(parser.DefaultBlockParsers()...),
		parser.WithInlineParsers(parser.DefaultInlineParsers()...),
		parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
	)
	tree := p.Parse(text.NewReader(source))
	foundStart, foundEnd := -1, -1
	_ = ast.Walk(tree, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || foundStart >= 0 {
			if foundStart >= 0 {
				return ast.WalkStop, nil
			}
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.CodeBlock, *ast.FencedCodeBlock, *ast.HTMLBlock, *ast.CodeSpan, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.AutoLink:
			raw := string(node.URL(source))
			if hrefMatchesBacklinkTarget(raw, targetKind, targetID, targetRowID) {
				if idx := strings.Index(content, raw); idx >= 0 {
					foundStart, foundEnd = idx, idx+len(raw)
					return ast.WalkStop, nil
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			seg := node.Segment
			if seg.Start >= 0 && seg.Stop <= len(source) && seg.Start < seg.Stop {
				if s, e, ok := findBareBacklinkURI(content[seg.Start:seg.Stop], targetKind, targetID, targetRowID); ok {
					foundStart, foundEnd = seg.Start+s, seg.Start+e
					return ast.WalkStop, nil
				}
			}
		}
		return ast.WalkContinue, nil
	})
	if foundStart >= 0 {
		return foundStart, foundEnd, true
	}
	return 0, 0, false
}

func findBareBacklinkURI(segment, targetKind, targetID string, targetRowID base.WorkspaceRowID) (int, int, bool) {
	matches := bareBacklinkURIPattern.FindAllStringIndex(segment, -1)
	for _, loc := range matches {
		candidate, _ := splitTrailingURIPunctuation(segment[loc[0]:loc[1]])
		if hrefMatchesBacklinkTarget(candidate, targetKind, targetID, targetRowID) {
			return loc[0], loc[0] + len(candidate), true
		}
	}
	return 0, 0, false
}

func hrefMatchesBacklinkTarget(rawHref, targetKind, targetID string, targetRowID base.WorkspaceRowID) bool {
	href := strings.TrimSpace(rawHref)
	if href == "" {
		return false
	}
	switch targetKind {
	case "node":
		id, err := uri.ParseFileURI(href)
		return err == nil && id == base.WorkspaceNodeID(targetID)
	case "row":
		ref, err := uri.ParseRowURI(href)
		return err == nil && ref.NodeID == base.WorkspaceNodeID(targetID) && ref.RowID == targetRowID
	case "file":
		if strings.HasPrefix(strings.ToLower(href), "media://") {
			ref, err := mediaref.Parse(href)
			return err == nil && base.FileID(ref.FileID) == base.FileID(targetID)
		}
		u, err := url.Parse(href)
		if err == nil && strings.HasPrefix(u.Path, "/files/") {
			candidate := strings.TrimPrefix(u.Path, "/files/")
			if seg, _, _ := strings.Cut(candidate, "/"); seg == targetID {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace && b.Len() > 0 {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		b.WriteRune(r)
		inSpace = false
	}
	return strings.TrimSpace(b.String())
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func excerptAroundSpan(text string, matchStart, matchEnd, maxRunes int) string {
	if matchStart < 0 {
		matchStart = 0
	}
	if matchEnd < matchStart {
		matchEnd = matchStart
	}
	if matchEnd > len(text) {
		matchEnd = len(text)
	}
	before := collapseWhitespace(text[:matchStart])
	matched := collapseWhitespace(text[matchStart:matchEnd])
	after := collapseWhitespace(text[matchEnd:])

	joined := strings.TrimSpace(strings.Join(nonEmptyStrings(before, matched, after), " "))
	joinedRunes := []rune(joined)
	if len(joinedRunes) <= maxRunes {
		return joined
	}

	beforeRunes := []rune(before)
	matchedRunes := []rune(matched)
	afterRunes := []rune(after)

	center := len(beforeRunes)
	if len(beforeRunes) > 0 {
		center++
	}
	center += len(matchedRunes) / 2

	half := maxRunes / 2
	start := max(center-half, 0)
	end := start + maxRunes
	if end > len(joinedRunes) {
		end = len(joinedRunes)
		start = max(end-maxRunes, 0)
	}
	_ = afterRunes

	prefix := ""
	suffix := ""
	if start > 0 {
		prefix = "…"
		start++
	}
	if end < len(joinedRunes) {
		suffix = "…"
		end--
	}
	if start > end {
		return truncateRunes(joined, maxRunes)
	}
	return prefix + strings.TrimSpace(string(joinedRunes[start:end])) + suffix
}

func nonEmptyStrings(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
