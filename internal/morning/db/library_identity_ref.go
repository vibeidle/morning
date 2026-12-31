package db

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"maps"
	"slices"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const settingLibraryRefsV1 = "people_groups_library_refs_v1"

func normalizeLibraryRefTarget(raw string) (canonical string, isDirectIdentity bool, ok bool) {
	if norm, _, err := uri.NormalizeIdentityURI(raw); err == nil {
		return norm, true, true
	}
	if ref, err := uri.ParseSessionURI(raw); err == nil {
		return uri.FormatSessionURI(ref.ChannelID, ref.SessionID), false, true
	}
	if ref, err := uri.ParseMessageURI(raw); err == nil {
		return uri.FormatSessionURI(ref.ChannelID, ref.SessionID), false, true
	}
	return "", false, false
}

func isDirectIdentityURI(raw string) bool {
	_, err := uri.ParseIdentityURI(raw)
	return err == nil
}

// ReplaceLibraryRowIdentityRefs atomically replaces all identity and session backlinks emitted by one table row
// and updates identities.ref_count and inv_activity_score for direct identity URIs in the same transaction.
func (w *LibraryTx) ReplaceLibraryRowIdentityRefs(tableID base.LibraryNodeID, rowID base.LibraryRowID, refs []model.LibraryIdentityRef) error {
	affected := map[string]bool{}
	var existing []string
	if err := w.tx.Model(&model.LibraryIdentityRef{}).
		Distinct("identity_uri").
		Where("node_id = ? AND row_id = ?", tableID, rowID).
		Pluck("identity_uri", &existing).Error; err != nil {
		return err
	}
	for _, u := range existing {
		if isDirectIdentityURI(u) {
			affected[u] = true
		}
	}

	if err := w.tx.Delete(&model.LibraryIdentityRef{}, "node_id = ? AND row_id = ?", tableID, rowID).Error; err != nil {
		return err
	}

	if len(refs) > 0 {
		type normalizedRef struct {
			ref        model.LibraryIdentityRef
			isIdentity bool
		}
		normalized := make([]normalizedRef, 0, len(refs))
		directURIs := make([]string, 0, len(refs))
		for _, r := range refs {
			canonical, isID, ok := normalizeLibraryRefTarget(r.IdentityURI)
			if !ok {
				continue
			}
			r.IdentityURI = canonical
			normalized = append(normalized, normalizedRef{ref: r, isIdentity: isID})
			if isID {
				directURIs = append(directURIs, canonical)
			}
		}
		if err := w.ensureIdentitiesTx(directURIs); err != nil {
			return err
		}
		frozenMap, err := w.resolveFrozenIdentityURIsTx(directURIs)
		if err != nil {
			return err
		}
		seen := make(map[[4]string]bool, len(normalized))
		deduped := make([]model.LibraryIdentityRef, 0, len(normalized))
		for _, item := range normalized {
			r := item.ref
			if item.isIdentity {
				if frozen, ok := frozenMap[r.IdentityURI]; ok {
					r.IdentityURI = frozen
				}
			}
			key := [4]string{r.IdentityURI, string(r.NodeID), string(r.FieldID), string(r.RowID)}
			if seen[key] {
				continue
			}
			seen[key] = true
			deduped = append(deduped, r)
			if item.isIdentity {
				affected[r.IdentityURI] = true
			}
		}
		if len(deduped) > 0 {
			if err := w.tx.CreateInBatches(deduped, 100).Error; err != nil {
				return err
			}
		}
	}
	return w.refreshIdentityRefCountsTx(slices.Collect(maps.Keys(affected)))
}

// ReplaceLibraryRowIdentityRefsBatch replaces identity and session backlinks for a batch of rows in one set-based operation.
func (w *LibraryTx) ReplaceLibraryRowIdentityRefsBatch(tableID base.LibraryNodeID, rowIDs []base.LibraryRowID, refs []model.LibraryIdentityRef, isNewInsert bool) error {
	if len(rowIDs) == 0 && len(refs) == 0 {
		return nil
	}
	affected := map[string]bool{}
	if !isNewInsert && len(rowIDs) > 0 {
		for chunk := range slices.Chunk(rowIDs, 500) {
			var existing []string
			if err := w.tx.Model(&model.LibraryIdentityRef{}).
				Distinct("identity_uri").
				Where("node_id = ? AND row_id IN ?", tableID, chunk).
				Pluck("identity_uri", &existing).Error; err != nil {
				return err
			}
			for _, u := range existing {
				if isDirectIdentityURI(u) {
					affected[u] = true
				}
			}
			if err := w.tx.Delete(&model.LibraryIdentityRef{}, "node_id = ? AND row_id IN ?", tableID, chunk).Error; err != nil {
				return err
			}
		}
	}
	if len(refs) > 0 {
		type normalizedRef struct {
			ref        model.LibraryIdentityRef
			isIdentity bool
		}
		normalized := make([]normalizedRef, 0, len(refs))
		directURIs := make([]string, 0, len(refs))
		for _, r := range refs {
			canonical, isID, ok := normalizeLibraryRefTarget(r.IdentityURI)
			if !ok {
				continue
			}
			r.IdentityURI = canonical
			normalized = append(normalized, normalizedRef{ref: r, isIdentity: isID})
			if isID {
				directURIs = append(directURIs, canonical)
			}
		}
		if err := w.ensureIdentitiesTx(directURIs); err != nil {
			return err
		}
		frozenMap, err := w.resolveFrozenIdentityURIsTx(directURIs)
		if err != nil {
			return err
		}
		seen := make(map[[4]string]bool, len(normalized))
		deduped := make([]model.LibraryIdentityRef, 0, len(normalized))
		for _, item := range normalized {
			r := item.ref
			if item.isIdentity {
				if frozen, ok := frozenMap[r.IdentityURI]; ok {
					r.IdentityURI = frozen
				}
			}
			key := [4]string{r.IdentityURI, string(r.NodeID), string(r.FieldID), string(r.RowID)}
			if seen[key] {
				continue
			}
			seen[key] = true
			deduped = append(deduped, r)
			if item.isIdentity {
				affected[r.IdentityURI] = true
			}
		}
		if len(deduped) > 0 {
			if err := w.tx.CreateInBatches(deduped, 500).Error; err != nil {
				return err
			}
		}
	}
	if len(affected) == 0 {
		return nil
	}
	return w.refreshIdentityRefCountsTx(slices.Collect(maps.Keys(affected)))
}

// ReplaceLibraryDocumentIdentityRefs atomically replaces all document-level identity and session backlinks for one document node
// and updates identities.ref_count and inv_activity_score for direct identity URIs in the same transaction.
func (w *LibraryTx) ReplaceLibraryDocumentIdentityRefs(nodeID base.LibraryNodeID, identityURIs []string) error {
	affected := map[string]bool{}
	var existing []string
	if err := w.tx.Model(&model.LibraryIdentityRef{}).
		Distinct("identity_uri").
		Where("node_id = ? AND field_id = '' AND row_id = ''", nodeID).
		Pluck("identity_uri", &existing).Error; err != nil {
		return err
	}
	for _, u := range existing {
		if isDirectIdentityURI(u) {
			affected[u] = true
		}
	}

	if err := w.tx.Delete(&model.LibraryIdentityRef{}, "node_id = ? AND field_id = '' AND row_id = ''", nodeID).Error; err != nil {
		return err
	}

	if len(identityURIs) > 0 {
		type normalizedURI struct {
			canonical  string
			isIdentity bool
		}
		normalized := make([]normalizedURI, 0, len(identityURIs))
		directURIs := make([]string, 0, len(identityURIs))
		for _, raw := range identityURIs {
			canonical, isID, ok := normalizeLibraryRefTarget(raw)
			if !ok {
				continue
			}
			normalized = append(normalized, normalizedURI{canonical: canonical, isIdentity: isID})
			if isID {
				directURIs = append(directURIs, canonical)
			}
		}
		if err := w.ensureIdentitiesTx(directURIs); err != nil {
			return err
		}
		frozenMap, err := w.resolveFrozenIdentityURIsTx(directURIs)
		if err != nil {
			return err
		}
		seen := make(map[string]bool, len(normalized))
		refs := make([]model.LibraryIdentityRef, 0, len(normalized))
		for _, item := range normalized {
			target := item.canonical
			if item.isIdentity {
				if frozen, ok := frozenMap[item.canonical]; ok {
					target = frozen
				}
			}
			if seen[target] {
				continue
			}
			seen[target] = true
			refs = append(refs, model.LibraryIdentityRef{IdentityURI: target, NodeID: nodeID})
			if item.isIdentity {
				affected[target] = true
			}
		}
		if len(refs) > 0 {
			if err := w.tx.CreateInBatches(refs, 100).Error; err != nil {
				return err
			}
		}
	}
	return w.refreshIdentityRefCountsTx(slices.Collect(maps.Keys(affected)))
}

// DeleteLibraryFieldIdentityRefs removes all identity backlinks owned by a removed or converted table field
// and updates identities.ref_count and inv_activity_score in the same transaction.
func (w *LibraryTx) DeleteLibraryFieldIdentityRefs(tableID base.LibraryNodeID, fieldID base.LibraryFieldID) error {
	var affected []string
	if err := w.tx.Model(&model.LibraryIdentityRef{}).
		Distinct("identity_uri").
		Where("node_id = ? AND field_id = ?", tableID, fieldID).
		Pluck("identity_uri", &affected).Error; err != nil {
		return err
	}
	if err := w.tx.Delete(&model.LibraryIdentityRef{}, "node_id = ? AND field_id = ?", tableID, fieldID).Error; err != nil {
		return err
	}
	return w.refreshIdentityRefCountsTx(affected)
}

func (w *LibraryTx) deleteLibraryNodeIdentityRefs(condition string, id base.LibraryNodeID) error {
	var affected []string
	if err := w.tx.Model(&model.LibraryIdentityRef{}).
		Distinct("identity_uri").
		Where("node_id"+condition, id).
		Pluck("identity_uri", &affected).Error; err != nil {
		return err
	}
	if err := w.tx.Delete(&model.LibraryIdentityRef{}, "node_id"+condition, id).Error; err != nil {
		return err
	}
	return w.refreshIdentityRefCountsTx(affected)
}

// ensureIdentitiesTx idempotently inserts minimal identity observation rows for URIs belonging to registered non-agent channels.
func (w *LibraryTx) ensureIdentitiesTx(canonicalURIs []string) error {
	if len(canonicalURIs) == 0 {
		return nil
	}
	type candidate struct {
		canonical string
		chID      base.ChannelID
		kind      string
		sourceID  string
	}
	cands := make([]candidate, 0, len(canonicalURIs))
	chSet := map[base.ChannelID]bool{}
	for _, raw := range canonicalURIs {
		canonical, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			continue
		}
		chID := base.ChannelID(ref.ChannelID)
		if chID.Validate() != nil {
			continue
		}
		cands = append(cands, candidate{canonical: canonical, chID: chID, kind: ref.Kind, sourceID: ref.SourceID})
		chSet[chID] = true
	}
	if len(cands) == 0 {
		return nil
	}

	var channels []model.Channel
	if err := w.tx.Select("id, type").Where("id IN ?", slices.Collect(maps.Keys(chSet))).Find(&channels).Error; err != nil {
		return err
	}
	allowed := make(map[base.ChannelID]bool, len(channels))
	for _, ch := range channels {
		if !base.IsLocalAgentChannelType(ch.ChannelType) {
			allowed[ch.ID] = true
		}
	}

	now := sqltype.NormalizeTime(time.Now())
	seenSource := make(map[[2]string]bool, len(cands))
	rows := make([]model.Identity, 0, len(cands))
	for _, c := range cands {
		if !allowed[c.chID] {
			continue
		}
		sk := [2]string{string(c.chID), c.sourceID}
		if seenSource[sk] {
			continue
		}
		seenSource[sk] = true
		resolvedKind := c.kind
		resolvedURI := c.canonical
		if dirKind, found, err := lookupDirectoryKindTx(w.tx, c.chID, c.sourceID); err != nil {
			return err
		} else if found && dirKind != c.kind {
			zerolog.Ctx(w.tx.Statement.Context).Warn().
				Str("channelID", string(c.chID)).
				Str("sourceID", c.sourceID).
				Str("directoryKind", dirKind).
				Str("incomingKind", c.kind).
				Msg("Identity kind mismatch against directory; using directory kind")
			resolvedKind = dirKind
			resolvedURI = uri.FormatIdentityURI(string(c.chID), dirKind, c.sourceID)
		}
		lastName, lastAvatar, err := lookupDirectoryProfileTx(w.tx, c.chID, resolvedKind, c.sourceID)
		if err != nil {
			return err
		}
		rows = append(rows, model.Identity{
			IdentityURI: resolvedURI,
			ChannelID:   c.chID,
			Kind:        resolvedKind,
			SourceID:    c.sourceID,
			LastName:    lastName,
			LastAvatar:  lastAvatar,
			FirstSeen:   now,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
	}
	if len(rows) == 0 {
		return nil
	}
	return w.tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "channel_id"}, {Name: "source_id"}},
		DoNothing: true,
	}).CreateInBatches(rows, 100).Error
}

// resolveFrozenIdentityURIsTx maps each canonical identity URI to any existing frozen identities.identity_uri
// matching its (channel_id, source_id) inside the current transaction.
func (w *LibraryTx) resolveFrozenIdentityURIsTx(canonicalURIs []string) (map[string]string, error) {
	out := make(map[string]string, len(canonicalURIs))
	if len(canonicalURIs) == 0 {
		return out, nil
	}
	type sourceKey struct {
		channelID base.ChannelID
		sourceID  string
	}
	parsed := make(map[string]sourceKey, len(canonicalURIs))
	chSet := map[base.ChannelID]bool{}
	srcSet := map[string]bool{}
	for _, raw := range canonicalURIs {
		canonical, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			continue
		}
		chID := base.ChannelID(ref.ChannelID)
		if chID.Validate() != nil {
			continue
		}
		parsed[canonical] = sourceKey{channelID: chID, sourceID: ref.SourceID}
		chSet[chID] = true
		srcSet[ref.SourceID] = true
	}
	if len(parsed) == 0 {
		return out, nil
	}
	frozenBySource := make(map[sourceKey]string, len(parsed))
	chIDs := slices.Collect(maps.Keys(chSet))
	srcIDs := slices.Collect(maps.Keys(srcSet))
	for srcChunk := range slices.Chunk(srcIDs, 500) {
		var rows []struct {
			ChannelID   base.ChannelID `gorm:"column:channel_id"`
			SourceID    string         `gorm:"column:source_id"`
			IdentityURI string         `gorm:"column:identity_uri"`
		}
		if err := w.tx.Table("identities").
			Select("channel_id, source_id, identity_uri").
			Where("channel_id IN ? AND source_id IN ?", chIDs, srcChunk).
			Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			frozenBySource[sourceKey{channelID: r.ChannelID, sourceID: r.SourceID}] = r.IdentityURI
		}
	}
	for canonical, sk := range parsed {
		if frozen, ok := frozenBySource[sk]; ok {
			out[canonical] = frozen
		} else {
			out[canonical] = canonical
		}
	}
	return out, nil
}

// refreshIdentityRefCountsTx locks affected direct identities in sorted URI order on PostgreSQL before recomputing ref_count and activity scores.
func (w *LibraryTx) refreshIdentityRefCountsTx(uris []string) error {
	if len(uris) == 0 {
		return nil
	}
	sorted := make([]string, 0, len(uris))
	for _, u := range uris {
		if isDirectIdentityURI(u) {
			sorted = append(sorted, u)
		}
	}
	if len(sorted) == 0 {
		return nil
	}
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	for chunk := range slices.Chunk(sorted, 500) {
		var rows []model.Identity
		if err := w.tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("identity_uri IN ?", chunk).Order("identity_uri ASC").Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			continue
		}
		var counts []struct {
			IdentityURI string `gorm:"column:identity_uri"`
			Count       int64  `gorm:"column:cnt"`
		}
		if err := w.tx.Table("library_identity_refs").
			Select("identity_uri, COUNT(*) AS cnt").
			Where("identity_uri IN ?", chunk).
			Group("identity_uri").
			Scan(&counts).Error; err != nil {
			return err
		}
		countMap := make(map[string]int64, len(counts))
		for _, c := range counts {
			countMap[c.IdentityURI] = c.Count
		}
		for _, row := range rows {
			nextCount := countMap[row.IdentityURI]
			actDay, invScore := model.ComputeIdentityActivity(row.Note, nextCount, row.LastDirectSessionAt, row.LastGroupMsgAt, row.NoteUpdatedAt)
			if row.RefCount == nextCount && row.ActivityDay == actDay && row.InvActivityScore == invScore {
				continue
			}
			if err := w.tx.Model(&model.Identity{}).Where("identity_uri = ?", row.IdentityURI).Updates(map[string]any{
				"ref_count":          nextCount,
				"activity_day":       actDay,
				"inv_activity_score": invScore,
			}).Error; err != nil {
				return err
			}
			w.recordTouchedIdentityURI(row.IdentityURI)
		}
	}
	return nil
}

// LibraryIdentityRefHit is one ungrouped exact backlink hit preserving target_uri, field_id, and updated_at.
type LibraryIdentityRefHit struct {
	TargetURI string
	NodeID    base.LibraryNodeID
	FieldID   base.LibraryFieldID
	RowID     base.LibraryRowID
	UpdatedAt time.Time
}

// LibraryIdentityRefHits fetches all exact backlink rows matching any direct identity or session URI in targetURIs,
// chunking IN clauses by 200 and preserving every (target_uri, node_id, row_id, field_id, updated_at) tuple.
func (w *LibraryTx) LibraryIdentityRefHits(targetURIs []string) ([]LibraryIdentityRefHit, error) {
	if len(targetURIs) == 0 {
		return nil, nil
	}
	directURIs := make([]string, 0, len(targetURIs))
	for _, raw := range targetURIs {
		if isDirectIdentityURI(raw) {
			directURIs = append(directURIs, raw)
		}
	}
	frozenMap, err := w.resolveFrozenIdentityURIsTx(directURIs)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(targetURIs))
	seen := make(map[string]bool, len(targetURIs))
	for _, raw := range targetURIs {
		target := raw
		if frozen, ok := frozenMap[raw]; ok {
			target = frozen
		}
		if target != "" && !seen[target] {
			seen[target] = true
			targets = append(targets, target)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	var out []LibraryIdentityRefHit
	for chunk := range slices.Chunk(targets, 200) {
		var rows []struct {
			TargetURI    string              `gorm:"column:identity_uri"`
			NodeID       base.LibraryNodeID  `gorm:"column:node_id"`
			FieldID      base.LibraryFieldID `gorm:"column:field_id"`
			RowID        base.LibraryRowID   `gorm:"column:row_id"`
			NodeUpdated  time.Time           `gorm:"column:node_updated"`
			RowUpdatedAt *time.Time          `gorm:"column:row_updated"`
		}
		if err := w.tx.Table("library_identity_refs AS r").
			Select("r.identity_uri, r.node_id, r.field_id, r.row_id, n.updated_at AS node_updated, rw.updated_at AS row_updated").
			Joins("JOIN library_nodes AS n ON n.id = r.node_id").
			Joins("LEFT JOIN library_rows AS rw ON rw.table_id = r.node_id AND rw.id = r.row_id AND r.row_id <> ''").
			Where("r.identity_uri IN ?", chunk).
			Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			at := r.NodeUpdated
			if r.RowID != "" && r.RowUpdatedAt != nil && !r.RowUpdatedAt.IsZero() {
				at = *r.RowUpdatedAt
			}
			out = append(out, LibraryIdentityRefHit{
				TargetURI: r.TargetURI,
				NodeID:    r.NodeID,
				FieldID:   r.FieldID,
				RowID:     r.RowID,
				UpdatedAt: at.UTC(),
			})
		}
	}
	return out, nil
}

// LibraryIdentityRefGroup is one SQL-grouped (node_id, row_id) backlink page entry with all citing field IDs.
type LibraryIdentityRefGroup struct {
	IdentityURI string
	NodeID      base.LibraryNodeID
	FieldID     base.LibraryFieldID
	FieldIDs    []base.LibraryFieldID
	RowID       base.LibraryRowID
}

// ResolveSessionIdentityURI maps a session (channelID, sessionID) to its canonical contact or group identity URI
// using local groups, contacts, and identities tables.
func (w *LibraryTx) ResolveSessionIdentityURI(channelID base.ChannelID, sessionID string) (string, bool, error) {
	if channelID.Validate() != nil || sessionID == "" {
		return "", false, nil
	}
	var groupCount int64
	if err := w.tx.Table("groups").Where("channel_id = ? AND id = ?", channelID, sessionID).Limit(1).Count(&groupCount).Error; err != nil {
		return "", false, err
	}
	if groupCount > 0 {
		return uri.FormatIdentityURI(string(channelID), model.IdentityKindGroup, sessionID), true, nil
	}
	var contactCount int64
	if err := w.tx.Table("contacts").Where("channel_id = ? AND id = ?", channelID, sessionID).Limit(1).Count(&contactCount).Error; err != nil {
		return "", false, err
	}
	if contactCount > 0 {
		return uri.FormatIdentityURI(string(channelID), model.IdentityKindContact, sessionID), true, nil
	}
	var ident struct {
		IdentityURI string `gorm:"column:identity_uri"`
	}
	if err := w.tx.Table("identities").
		Select("identity_uri").
		Where("channel_id = ? AND source_id = ?", channelID, sessionID).
		Limit(1).
		Scan(&ident).Error; err != nil {
		return "", false, err
	}
	if ident.IdentityURI != "" {
		return ident.IdentityURI, true, nil
	}
	return "", false, nil
}

// LibraryIdentityRefs paginates backlinks targeting identityURI grouped by (node_id, row_id).
func (w *LibraryTx) LibraryIdentityRefs(identityURI string, page model.Page) ([]LibraryIdentityRefGroup, error) {
	return w.LibraryIdentityRefsMany([]string{identityURI}, page)
}

// LibraryIdentityRefsMany paginates backlinks targeting any of identityURIs grouped at the SQL layer
// by (node_id, row_id) in ascending (node_id, row_id) order, then batch-aggregates all citing field IDs per row.
func (w *LibraryTx) LibraryIdentityRefsMany(identityURIs []string, page model.Page) ([]LibraryIdentityRefGroup, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	if page.After != "" && page.Before != "" {
		return nil, errors.ErrInvalidArgument.New("after and before cursors are mutually exclusive")
	}
	if len(identityURIs) == 0 {
		return []LibraryIdentityRefGroup{}, nil
	}
	frozenMap, err := w.resolveFrozenIdentityURIsTx(identityURIs)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(identityURIs))
	seen := make(map[string]bool, len(identityURIs))
	for _, raw := range identityURIs {
		target := raw
		if frozen, ok := frozenMap[raw]; ok {
			target = frozen
		}
		if target != "" && !seen[target] {
			seen[target] = true
			targets = append(targets, target)
		}
	}
	if len(targets) == 0 {
		return []LibraryIdentityRefGroup{}, nil
	}
	col := w.SQL().BinaryCollation()
	reverse := false
	var anchorNode base.LibraryNodeID
	var anchorRow base.LibraryRowID
	hasAnchor := false
	switch {
	case page.After != "":
		nodeID, _, rowID, ok := model.ParseIdentityRefPosition(page.After)
		if !ok {
			return nil, errors.ErrInvalidArgument.New("Invalid identity reference cursor")
		}
		anchorNode, anchorRow, hasAnchor = nodeID, rowID, true
	case page.Before == database.KeyPageEnd:
		reverse = true
	case page.Before != "":
		nodeID, _, rowID, ok := model.ParseIdentityRefPosition(page.Before)
		if !ok {
			return nil, errors.ErrInvalidArgument.New("Invalid identity reference cursor")
		}
		reverse = true
		anchorNode, anchorRow, hasAnchor = nodeID, rowID, true
	}
	order := "node_id" + col + " ASC, row_id" + col + " ASC"
	if reverse {
		order = "node_id" + col + " DESC, row_id" + col + " DESC"
	}
	type pairKey struct {
		nodeID base.LibraryNodeID
		rowID  base.LibraryRowID
	}
	mergedMap := make(map[pairKey]model.LibraryIdentityRef)
	for targetChunk := range slices.Chunk(targets, 200) {
		q := w.tx.Model(&model.LibraryIdentityRef{}).
			Select("MIN(identity_uri) AS identity_uri, node_id, MIN(field_id) AS field_id, row_id").
			Where("identity_uri IN ?", targetChunk).
			Group("node_id, row_id")
		if hasAnchor {
			if reverse {
				q = q.Where(
					"(node_id"+col+" < ? OR (node_id"+col+" = ? AND row_id"+col+" < ?))",
					anchorNode, anchorNode, anchorRow,
				)
			} else {
				q = q.Where(
					"(node_id"+col+" > ? OR (node_id"+col+" = ? AND row_id"+col+" > ?))",
					anchorNode, anchorNode, anchorRow,
				)
			}
		}
		chunkRows := []model.LibraryIdentityRef{}
		if err := q.Order(order).Limit(limit).Find(&chunkRows).Error; err != nil {
			return nil, err
		}
		for _, r := range chunkRows {
			k := pairKey{nodeID: r.NodeID, rowID: r.RowID}
			if existing, exists := mergedMap[k]; !exists {
				mergedMap[k] = r
			} else {
				if r.IdentityURI < existing.IdentityURI {
					existing.IdentityURI = r.IdentityURI
				}
				if r.FieldID < existing.FieldID {
					existing.FieldID = r.FieldID
				}
				mergedMap[k] = existing
			}
		}
	}
	rows := make([]model.LibraryIdentityRef, 0, len(mergedMap))
	for _, r := range mergedMap {
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(a, b model.LibraryIdentityRef) int {
		if c := cmp.Compare(string(a.NodeID), string(b.NodeID)); c != 0 {
			if reverse {
				return -c
			}
			return c
		}
		c := cmp.Compare(string(a.RowID), string(b.RowID))
		if reverse {
			return -c
		}
		return c
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	if reverse {
		slices.Reverse(rows)
	}
	out := make([]LibraryIdentityRefGroup, len(rows))
	type rowKey struct {
		nodeID base.LibraryNodeID
		rowID  base.LibraryRowID
	}
	rowIdx := make(map[rowKey]int, len(rows))
	tableIDSet := map[base.LibraryNodeID]bool{}
	rowIDSet := map[base.LibraryRowID]bool{}
	for i, r := range rows {
		out[i] = LibraryIdentityRefGroup{
			IdentityURI: r.IdentityURI,
			NodeID:      r.NodeID,
			FieldID:     r.FieldID,
			RowID:       r.RowID,
		}
		if r.RowID != "" {
			rowIdx[rowKey{nodeID: r.NodeID, rowID: r.RowID}] = i
			tableIDSet[r.NodeID] = true
			rowIDSet[r.RowID] = true
		}
	}
	if len(rowIdx) > 0 {
		tableIDs := slices.Collect(maps.Keys(tableIDSet))
		rowIDs := slices.Collect(maps.Keys(rowIDSet))
		fieldSeen := make(map[rowKey]map[base.LibraryFieldID]bool, len(rowIdx))
		for targetChunk := range slices.Chunk(targets, 200) {
			for rowChunk := range slices.Chunk(rowIDs, 500) {
				var fieldRows []struct {
					NodeID  base.LibraryNodeID  `gorm:"column:node_id"`
					RowID   base.LibraryRowID   `gorm:"column:row_id"`
					FieldID base.LibraryFieldID `gorm:"column:field_id"`
				}
				if err := w.tx.Table("library_identity_refs").
					Select("DISTINCT node_id, row_id, field_id").
					Where("identity_uri IN ? AND node_id IN ? AND row_id IN ? AND field_id != ''", targetChunk, tableIDs, rowChunk).
					Order("node_id ASC, row_id ASC, field_id ASC").
					Scan(&fieldRows).Error; err != nil {
					return nil, err
				}
				for _, fr := range fieldRows {
					rk := rowKey{nodeID: fr.NodeID, rowID: fr.RowID}
					if idx, ok := rowIdx[rk]; ok {
						if fieldSeen[rk] == nil {
							fieldSeen[rk] = make(map[base.LibraryFieldID]bool)
						}
						if !fieldSeen[rk][fr.FieldID] {
							fieldSeen[rk][fr.FieldID] = true
							out[idx].FieldIDs = append(out[idx].FieldIDs, fr.FieldID)
						}
					}
				}
			}
		}
		for i := range out {
			if len(out[i].FieldIDs) > 1 {
				slices.Sort(out[i].FieldIDs)
			}
		}
	}
	return out, nil
}

// rebuildLibraryIdentityRefs performs a one-time idempotent offline rebuild of library_identity_refs
// from raw document contents and table row values, clearing legacy guessed identity rows, adding session URIs,
// and recomputing identities.ref_count without modifying document contents, row revisions, or ETags.
func (s *Store) rebuildLibraryIdentityRefs(ctx context.Context) error {
	done, err := s.migrationDone(ctx, settingLibraryRefsV1)
	if err != nil {
		return err
	}
	if done {
		return nil
	}
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		w := &LibraryTx{tx: tx}
		if err := tx.Where("1 = 1").Delete(&model.LibraryIdentityRef{}).Error; err != nil {
			return err
		}

		const docBatch = 200
		var lastDocID base.LibraryNodeID
		for {
			q := tx.Model(&model.LibraryNode{}).
				Select("id, content").
				Where("kind = ?", "document").
				Order("id ASC").
				Limit(docBatch)
			if lastDocID != "" {
				q = q.Where("id > ?", lastDocID)
			}
			var docs []model.LibraryNode
			if err := q.Find(&docs).Error; err != nil {
				return err
			}
			if len(docs) == 0 {
				break
			}
			for _, d := range docs {
				lastDocID = d.ID
				targets := mention.ExtractDocumentTargetURIs(d.Content)
				if len(targets) == 0 {
					continue
				}
				if err := w.insertRebuiltRefsTx(d.ID, "", "", targets); err != nil {
					return err
				}
			}
			if len(docs) < docBatch {
				break
			}
		}

		var defs []model.LibraryDefinition
		if err := tx.Order("node_id ASC").Find(&defs).Error; err != nil {
			return err
		}
		for _, defRow := range defs {
			def, decErr := defRow.Definition.Decode[model.TableDefinition]()
			if decErr != nil {
				continue
			}
			type refField struct {
				id       base.LibraryFieldID
				multiple bool
			}
			var fields []refField
			for _, f := range def.Fields {
				if f.Kind == "identity" || f.Kind == "session" || f.Kind == "message" {
					fields = append(fields, refField{id: f.ID, multiple: f.Config.Multiple})
				}
			}
			if len(fields) == 0 {
				continue
			}
			const rowBatch = 500
			var lastRowID base.LibraryRowID
			valuesSelect := `id, table_id, "values"`
			if s.handle.Backend() != database.PostgreSQL {
				valuesSelect = `id, table_id, json("values") AS "values"`
			}
			for {
				q := tx.Model(&model.LibraryRow{}).
					Select(valuesSelect).
					Where("table_id = ?", defRow.NodeID).
					Order("id ASC").
					Limit(rowBatch)
				if lastRowID != "" {
					q = q.Where("id > ?", lastRowID)
				}
				var rows []model.LibraryRow
				if err := q.Find(&rows).Error; err != nil {
					return err
				}
				if len(rows) == 0 {
					break
				}
				var pending []model.LibraryIdentityRef
				var directURIs []string
				for _, r := range rows {
					lastRowID = r.ID
					vals, vErr := r.Values.Decode[map[base.LibraryFieldID]jsontext.Value]()
					if vErr != nil {
						continue
					}
					for _, f := range fields {
						raw, ok := vals[f.id]
						if !ok || len(raw) == 0 || raw.Kind() == 'n' {
							continue
						}
						var items []string
						if f.multiple {
							if json.Unmarshal(raw, &items) != nil {
								continue
							}
						} else {
							var one string
							if json.Unmarshal(raw, &one) == nil && one != "" {
								items = []string{one}
							}
						}
						for _, rawURI := range items {
							canonical, isID, ok := normalizeLibraryRefTarget(rawURI)
							if !ok {
								continue
							}
							pending = append(pending, model.LibraryIdentityRef{
								IdentityURI: canonical,
								NodeID:      defRow.NodeID,
								FieldID:     f.id,
								RowID:       r.ID,
							})
							if isID {
								directURIs = append(directURIs, canonical)
							}
						}
					}
				}
				if len(pending) > 0 {
					if err := w.ensureIdentitiesTx(directURIs); err != nil {
						return err
					}
					frozenMap, err := w.resolveFrozenIdentityURIsTx(directURIs)
					if err != nil {
						return err
					}
					seen := make(map[[4]string]bool, len(pending))
					deduped := make([]model.LibraryIdentityRef, 0, len(pending))
					for _, ref := range pending {
						if frozen, ok := frozenMap[ref.IdentityURI]; ok {
							ref.IdentityURI = frozen
						}
						key := [4]string{ref.IdentityURI, string(ref.NodeID), string(ref.FieldID), string(ref.RowID)}
						if seen[key] {
							continue
						}
						seen[key] = true
						deduped = append(deduped, ref)
					}
					if len(deduped) > 0 {
						if err := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(deduped, 500).Error; err != nil {
							return err
						}
					}
				}
				if len(rows) < rowBatch {
					break
				}
			}
		}

		var allIdentities []model.Identity
		if err := tx.Order("identity_uri ASC").Find(&allIdentities).Error; err != nil {
			return err
		}
		if len(allIdentities) > 0 {
			var counts []struct {
				IdentityURI string `gorm:"column:identity_uri"`
				Count       int64  `gorm:"column:cnt"`
			}
			if err := tx.Table("library_identity_refs").
				Select("identity_uri, COUNT(*) AS cnt").
				Group("identity_uri").
				Scan(&counts).Error; err != nil {
				return err
			}
			countMap := make(map[string]int64, len(counts))
			for _, c := range counts {
				if isDirectIdentityURI(c.IdentityURI) {
					countMap[c.IdentityURI] = c.Count
				}
			}
			for _, row := range allIdentities {
				nextCount := countMap[row.IdentityURI]
				actDay, invScore := model.ComputeIdentityActivity(row.Note, nextCount, row.LastDirectSessionAt, row.LastGroupMsgAt, row.NoteUpdatedAt)
				if row.RefCount == nextCount && row.ActivityDay == actDay && row.InvActivityScore == invScore {
					continue
				}
				if err := tx.Model(&model.Identity{}).Where("identity_uri = ?", row.IdentityURI).Updates(map[string]any{
					"ref_count":          nextCount,
					"activity_day":       actDay,
					"inv_activity_score": invScore,
				}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if s.dirIndex != nil {
		s.dirIndex.invalidateAll()
	}
	return s.markMigrationDone(ctx, settingLibraryRefsV1)
}

func (w *LibraryTx) insertRebuiltRefsTx(nodeID base.LibraryNodeID, fieldID base.LibraryFieldID, rowID base.LibraryRowID, rawTargets []string) error {
	directURIs := make([]string, 0, len(rawTargets))
	for _, raw := range rawTargets {
		if canonical, isID, ok := normalizeLibraryRefTarget(raw); ok && isID {
			directURIs = append(directURIs, canonical)
		}
	}
	if err := w.ensureIdentitiesTx(directURIs); err != nil {
		return err
	}
	frozenMap, err := w.resolveFrozenIdentityURIsTx(directURIs)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(rawTargets))
	rows := make([]model.LibraryIdentityRef, 0, len(rawTargets))
	for _, raw := range rawTargets {
		canonical, isID, ok := normalizeLibraryRefTarget(raw)
		if !ok {
			continue
		}
		target := canonical
		if isID {
			if frozen, ok := frozenMap[canonical]; ok {
				target = frozen
			}
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		rows = append(rows, model.LibraryIdentityRef{
			IdentityURI: target,
			NodeID:      nodeID,
			FieldID:     fieldID,
			RowID:       rowID,
		})
	}
	if len(rows) == 0 {
		return nil
	}
	return w.tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 200).Error
}
