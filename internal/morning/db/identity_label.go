package db

import (
	"context"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// normalizeIdentityURIs validates and deduplicates deterministic identity URIs preserving order.
func normalizeIdentityURIs(rawURIs []string) ([]string, error) {
	if len(rawURIs) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(rawURIs))
	seen := make(map[string]bool, len(rawURIs))
	for _, raw := range rawURIs {
		canonical, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			return nil, errors.ErrInvalidArgument.New(err.Error())
		}
		if err := base.ChannelID(ref.ChannelID).Validate(); err != nil {
			return nil, err
		}
		if !seen[canonical] {
			seen[canonical] = true
			out = append(out, canonical)
		}
	}
	return out, nil
}

// resolveFrozenIdentityURIsTx maps any canonical URI whose (channel_id, source_id) already has a persisted
// identities row to that row's frozen identity_uri, without creating any identities row.
func resolveFrozenIdentityURIsTx(tx *gorm.DB, canonicalURIs []string) ([]string, error) {
	if len(canonicalURIs) == 0 {
		return nil, nil
	}
	type chSrc struct {
		chID     base.ChannelID
		sourceID string
	}
	parsed := make([]uri.IdentityRef, len(canonicalURIs))
	chSet := make(map[base.ChannelID]bool)
	srcSet := make(map[string]bool)
	for i, raw := range canonicalURIs {
		ref, err := uri.ParseIdentityURI(raw)
		if err != nil {
			return nil, errors.ErrInvalidArgument.New(err.Error())
		}
		parsed[i] = ref
		chSet[base.ChannelID(ref.ChannelID)] = true
		srcSet[ref.SourceID] = true
	}
	chIDs := make([]base.ChannelID, 0, len(chSet))
	for id := range chSet {
		chIDs = append(chIDs, id)
	}
	srcIDs := make([]string, 0, len(srcSet))
	for id := range srcSet {
		srcIDs = append(srcIDs, id)
	}
	frozen := make(map[chSrc]string)
	for chunk := range slices.Chunk(srcIDs, 500) {
		var rows []struct {
			IdentityURI string
			ChannelID   base.ChannelID
			SourceID    string
		}
		if err := tx.Model(&model.Identity{}).
			Select("identity_uri, channel_id, source_id").
			Where("channel_id IN ? AND source_id IN ?", chIDs, chunk).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			frozen[chSrc{r.ChannelID, r.SourceID}] = r.IdentityURI
		}
	}
	out := make([]string, 0, len(canonicalURIs))
	seen := make(map[string]bool, len(canonicalURIs))
	for i, raw := range canonicalURIs {
		u := raw
		if existing, ok := frozen[chSrc{base.ChannelID(parsed[i].ChannelID), parsed[i].SourceID}]; ok {
			u = existing
		}
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out, nil
}

// AddIdentityLabels attaches normalized labels to one or more canonical identity URIs without creating identities rows.
func (s *Store) AddIdentityLabels(ctx context.Context, rawURIs []string, rawLabels []string, source string) error {
	uris, err := normalizeIdentityURIs(rawURIs)
	if err != nil {
		return err
	}
	labels, err := model.NormalizeIdentityLabels(rawLabels)
	if err != nil {
		return err
	}
	if len(uris) == 0 || len(labels) == 0 {
		return nil
	}
	src := strings.TrimSpace(source)
	var touched []string
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdentityChannelsForShareTx(tx, channelIDsFromIdentityURIs(uris)); err != nil {
			return err
		}
		resolved, err := resolveFrozenIdentityURIsTx(tx, uris)
		if err != nil {
			return err
		}
		touched = resolved
		now := sqltype.NormalizeTime(time.Now())
		rows := make([]model.IdentityLabel, 0, len(resolved)*len(labels))
		for _, u := range resolved {
			for _, l := range labels {
				rows = append(rows, model.IdentityLabel{
					IdentityURI: u,
					Label:       l,
					Source:      src,
					CreatedAt:   now,
				})
			}
		}
		for chunk := range slices.Chunk(rows, 200) {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&chunk).Error; err != nil {
				return err
			}
		}
		for chunk := range slices.Chunk(resolved, 500) {
			if err := tx.Where("identity_uri IN ? AND label IN ?", chunk, labels).Delete(&model.IdentityLabelSuppression{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && len(touched) > 0 {
		s.dirIndex.patchIdentities(ctx, touched)
	}
	return err
}

// RemoveIdentityLabels removes normalized labels from one or more canonical identity URIs and records suppressions
// so channel-synced labels never resurrect after explicit removal.
func (s *Store) RemoveIdentityLabels(ctx context.Context, rawURIs []string, rawLabels []string) error {
	return s.removeIdentityLabelsWithSource(ctx, rawURIs, rawLabels, model.IdentityNoteSourceHuman)
}

func (s *Store) removeIdentityLabelsWithSource(ctx context.Context, rawURIs []string, rawLabels []string, source string) error {
	uris, err := normalizeIdentityURIs(rawURIs)
	if err != nil {
		return err
	}
	labels, err := model.NormalizeIdentityLabels(rawLabels)
	if err != nil {
		return err
	}
	if len(uris) == 0 || len(labels) == 0 {
		return nil
	}
	src := strings.TrimSpace(source)
	if src == "" {
		src = model.IdentityNoteSourceHuman
	}
	var touched []string
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdentityChannelsForShareTx(tx, channelIDsFromIdentityURIs(uris)); err != nil {
			return err
		}
		resolved, err := resolveFrozenIdentityURIsTx(tx, uris)
		if err != nil {
			return err
		}
		allURIs := make([]string, 0, len(uris)+len(resolved))
		seen := make(map[string]bool, len(uris)+len(resolved))
		for _, u := range append(uris, resolved...) {
			if !seen[u] {
				seen[u] = true
				allURIs = append(allURIs, u)
			}
		}
		touched = allURIs
		for chunk := range slices.Chunk(allURIs, 500) {
			if err := tx.Where("identity_uri IN ? AND label IN ?", chunk, labels).Delete(&model.IdentityLabel{}).Error; err != nil {
				return err
			}
		}
		now := sqltype.NormalizeTime(time.Now())
		suppressions := make([]model.IdentityLabelSuppression, 0, len(resolved)*len(labels))
		for _, u := range resolved {
			for _, l := range labels {
				suppressions = append(suppressions, model.IdentityLabelSuppression{
					IdentityURI:  u,
					Label:        l,
					SuppressedBy: src,
					CreatedAt:    now,
				})
			}
		}
		for chunk := range slices.Chunk(suppressions, 200) {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&chunk).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && len(touched) > 0 {
		s.dirIndex.patchIdentities(ctx, touched)
	}
	return err
}

func listIdentityLabelSuppressionsIn(ctx context.Context, handle *gorm.DB, rawURIs []string) (map[string]map[string]bool, error) {
	out := make(map[string]map[string]bool, len(rawURIs))
	if len(rawURIs) == 0 {
		return out, nil
	}
	canonicalList := make([]string, 0, len(rawURIs))
	seen := make(map[string]bool, len(rawURIs))
	for _, raw := range rawURIs {
		canonical, _, err := uri.NormalizeIdentityURI(raw)
		if err != nil || seen[canonical] {
			continue
		}
		seen[canonical] = true
		canonicalList = append(canonicalList, canonical)
	}
	for chunk := range slices.Chunk(canonicalList, 500) {
		var rows []model.IdentityLabelSuppression
		if err := handle.WithContext(ctx).
			Select("identity_uri, label").
			Where("identity_uri IN ?", chunk).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			set, ok := out[r.IdentityURI]
			if !ok {
				set = make(map[string]bool)
				out[r.IdentityURI] = set
			}
			set[r.Label] = true
		}
	}
	return out, nil
}

// LabelStoreSnapshot holds all three persisted label sources for constructing the unified in-memory Labels component.
type LabelStoreSnapshot struct {
	Manual     map[string]map[string]struct{}
	Channel    map[base.ChannelID]map[string][]string
	Suppressed map[string]map[string]bool
}

// LoadLabelStoreSnapshot reads all manual labels, channel contact labels, and suppressions in a consistent snapshot.
func (s *Store) LoadLabelStoreSnapshot(ctx context.Context) (LabelStoreSnapshot, error) {
	snap := LabelStoreSnapshot{
		Manual:     make(map[string]map[string]struct{}),
		Channel:    make(map[base.ChannelID]map[string][]string),
		Suppressed: make(map[string]map[string]bool),
	}
	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		var manualRows []struct {
			IdentityURI string
			Label       string
		}
		if err := tx.Model(&model.IdentityLabel{}).Select("identity_uri, label").Find(&manualRows).Error; err != nil {
			return err
		}
		for _, r := range manualRows {
			set, ok := snap.Manual[r.IdentityURI]
			if !ok {
				set = make(map[string]struct{})
				snap.Manual[r.IdentityURI] = set
			}
			set[r.Label] = struct{}{}
		}

		var supRows []struct {
			IdentityURI string
			Label       string
		}
		if err := tx.Model(&model.IdentityLabelSuppression{}).Select("identity_uri, label").Find(&supRows).Error; err != nil {
			return err
		}
		for _, r := range supRows {
			set, ok := snap.Suppressed[r.IdentityURI]
			if !ok {
				set = make(map[string]bool)
				snap.Suppressed[r.IdentityURI] = set
			}
			set[r.Label] = true
		}

		var frozenRows []struct {
			ChannelID   base.ChannelID
			SourceID    string
			Kind        string
			IdentityURI string
		}
		if err := tx.Model(&model.Identity{}).Select("channel_id, source_id, kind, identity_uri").Find(&frozenRows).Error; err != nil {
			return err
		}
		type chSrc struct {
			ch  base.ChannelID
			src string
		}
		type frozenEntry struct {
			kind string
			uri  string
		}
		frozen := make(map[chSrc]frozenEntry, len(frozenRows))
		for _, r := range frozenRows {
			frozen[chSrc{r.ChannelID, r.SourceID}] = frozenEntry{kind: r.Kind, uri: r.IdentityURI}
		}

		var contacts []struct {
			ChannelID base.ChannelID     `gorm:"column:channel_id"`
			ID        string             `gorm:"column:id"`
			Labels    sqltype.StringList `gorm:"column:labels"`
		}
		if err := tx.Model(&model.Contact{}).Select("channel_id, id, labels").Find(&contacts).Error; err != nil {
			return err
		}
		for _, c := range contacts {
			cleaned := model.CleanChannelLabels(c.Labels)
			if len(cleaned) == 0 {
				continue
			}
			var u string
			if f, ok := frozen[chSrc{c.ChannelID, c.ID}]; ok {
				if f.kind != model.IdentityKindContact {
					continue
				}
				u = f.uri
			} else {
				u = uri.FormatIdentityURI(string(c.ChannelID), model.IdentityKindContact, c.ID)
			}
			byURI, ok := snap.Channel[c.ChannelID]
			if !ok {
				byURI = make(map[string][]string)
				snap.Channel[c.ChannelID] = byURI
			}
			byURI[u] = cleaned
		}
		return nil
	})
	return snap, err
}

// LoadChannelContactLabels reads the latest committed cleaned channel labels for an entire channel (when contactID=="")
// or for a single contact (when contactID!=""), returning URI -> cleaned labels and the resolved URI for single-contact mode.
func (s *Store) LoadChannelContactLabels(ctx context.Context, channelID base.ChannelID, contactID string) (map[string][]string, string, error) {
	out := make(map[string][]string)
	var singleURI string
	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		if contactID != "" {
			var idRow struct {
				Kind        string
				IdentityURI string
			}
			if err := tx.Model(&model.Identity{}).Select("kind, identity_uri").Where("channel_id = ? AND source_id = ?", channelID, contactID).Limit(1).Scan(&idRow).Error; err != nil {
				return err
			}
			if idRow.Kind != "" && idRow.Kind != model.IdentityKindContact {
				singleURI = ""
				return nil
			}
			singleURI = idRow.IdentityURI
			if singleURI == "" {
				singleURI = uri.FormatIdentityURI(string(channelID), model.IdentityKindContact, contactID)
			}
			var c model.Contact
			err := tx.Select("channel_id, id, labels").Where("channel_id = ? AND id = ?", channelID, contactID).First(&c).Error
			if err != nil {
				if errors.Is(lookupError(err), errors.ErrNotFound) {
					return nil
				}
				return err
			}
			if cleaned := model.CleanChannelLabels(c.Labels); len(cleaned) > 0 {
				out[singleURI] = cleaned
			}
			return nil
		}

		var frozenRows []struct {
			SourceID    string
			Kind        string
			IdentityURI string
		}
		if err := tx.Model(&model.Identity{}).Select("source_id, kind, identity_uri").Where("channel_id = ?", channelID).Find(&frozenRows).Error; err != nil {
			return err
		}
		type frozenEntry struct {
			kind string
			uri  string
		}
		frozen := make(map[string]frozenEntry, len(frozenRows))
		for _, r := range frozenRows {
			frozen[r.SourceID] = frozenEntry{kind: r.Kind, uri: r.IdentityURI}
		}
		var contacts []struct {
			ID     string             `gorm:"column:id"`
			Labels sqltype.StringList `gorm:"column:labels"`
		}
		if err := tx.Model(&model.Contact{}).Select("id, labels").Where("channel_id = ?", channelID).Find(&contacts).Error; err != nil {
			return err
		}
		for _, c := range contacts {
			cleaned := model.CleanChannelLabels(c.Labels)
			if len(cleaned) == 0 {
				continue
			}
			var u string
			if f, ok := frozen[c.ID]; ok {
				if f.kind != model.IdentityKindContact {
					continue
				}
				u = f.uri
			} else {
				u = uri.FormatIdentityURI(string(channelID), model.IdentityKindContact, c.ID)
			}
			out[u] = cleaned
		}
		return nil
	})
	return out, singleURI, err
}

// ListIdentityLabels returns sorted labels keyed by canonical identity URI.
func (s *Store) ListIdentityLabels(ctx context.Context, rawURIs []string) (map[string][]string, error) {
	return listIdentityLabelsIn(ctx, s.handle.Read(), rawURIs)
}

func listIdentityLabelsIn(ctx context.Context, handle *gorm.DB, rawURIs []string) (map[string][]string, error) {
	out := make(map[string][]string, len(rawURIs))
	if len(rawURIs) == 0 {
		return out, nil
	}
	canonicalToRaw := make(map[string][]string, len(rawURIs))
	canonicalList := make([]string, 0, len(rawURIs))
	for _, raw := range rawURIs {
		canonical, _, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			continue
		}
		if _, exists := canonicalToRaw[canonical]; !exists {
			canonicalList = append(canonicalList, canonical)
		}
		canonicalToRaw[canonical] = append(canonicalToRaw[canonical], raw)
	}
	if len(canonicalList) == 0 {
		return out, nil
	}
	byCanonical := make(map[string][]string, len(canonicalList))
	for chunk := range slices.Chunk(canonicalList, 500) {
		var rows []model.IdentityLabel
		if err := handle.WithContext(ctx).
			Select("identity_uri, label").
			Where("identity_uri IN ?", chunk).
			Order("identity_uri ASC, label ASC").
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			byCanonical[r.IdentityURI] = append(byCanonical[r.IdentityURI], r.Label)
		}
	}
	for canonical, raws := range canonicalToRaw {
		labels := byCanonical[canonical]
		if len(labels) == 0 {
			continue
		}
		out[canonical] = labels
		for _, raw := range raws {
			if raw != canonical {
				out[raw] = labels
			}
		}
	}
	return out, nil
}

// ListAllLabels returns all distinct unified effective labels with their account-level counts ordered by count descending then label ascending.
// When allowedChannelIDs is non-nil, only identities belonging to those Channels are counted.
func (s *Store) ListAllLabels(ctx context.Context, allowedChannelIDs []base.ChannelID) ([]model.IdentityLabelSummary, error) {
	if allowedChannelIDs != nil && len(allowedChannelIDs) == 0 {
		return []model.IdentityLabelSummary{}, nil
	}
	snap, err := s.LoadLabelStoreSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	var allowed map[base.ChannelID]bool
	if allowedChannelIDs != nil {
		allowed = make(map[base.ChannelID]bool, len(allowedChannelIDs))
		for _, id := range allowedChannelIDs {
			allowed[id] = true
		}
	}
	allURIs := make(map[string]struct{}, len(snap.Manual))
	for u := range snap.Manual {
		allURIs[u] = struct{}{}
	}
	chanByURI := make(map[string][]string)
	for chID, byURI := range snap.Channel {
		if allowed != nil && !allowed[chID] {
			continue
		}
		for u, labels := range byURI {
			allURIs[u] = struct{}{}
			chanByURI[u] = labels
		}
	}
	counts := make(map[string]int64)
	for u := range allURIs {
		if allowed != nil {
			ref, err := uri.ParseIdentityURI(u)
			if err != nil || !allowed[base.ChannelID(ref.ChannelID)] {
				continue
			}
		}
		var manualList []string
		for l := range snap.Manual[u] {
			manualList = append(manualList, l)
		}
		for _, l := range model.ComputeEffectiveLabels(manualList, chanByURI[u], snap.Suppressed[u]) {
			counts[l]++
		}
	}
	out := make([]model.IdentityLabelSummary, 0, len(counts))
	for label, count := range counts {
		out = append(out, model.IdentityLabelSummary{Label: label, Count: count})
	}
	slices.SortFunc(out, func(a, b model.IdentityLabelSummary) int {
		if a.Count != b.Count {
			if a.Count > b.Count {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Label, b.Label)
	})
	return out, nil
}

// LoadAllLabelMappings loads the unified effective identity_uri -> set(label) mapping for zero-DB in-memory matching.
func (s *Store) LoadAllLabelMappings(ctx context.Context) (map[string]map[string]struct{}, error) {
	snap, err := s.LoadLabelStoreSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	allURIs := make(map[string]struct{}, len(snap.Manual))
	for u := range snap.Manual {
		allURIs[u] = struct{}{}
	}
	chanByURI := make(map[string][]string)
	for _, byURI := range snap.Channel {
		for u, labels := range byURI {
			allURIs[u] = struct{}{}
			chanByURI[u] = labels
		}
	}
	out := make(map[string]map[string]struct{}, len(allURIs))
	for u := range allURIs {
		var manualList []string
		for l := range snap.Manual[u] {
			manualList = append(manualList, l)
		}
		eff := model.ComputeEffectiveLabels(manualList, chanByURI[u], snap.Suppressed[u])
		if len(eff) == 0 {
			continue
		}
		set := make(map[string]struct{}, len(eff))
		for _, l := range eff {
			set[l] = struct{}{}
		}
		out[u] = set
	}
	return out, nil
}

// ListURIsByLabels returns canonical identity URIs that carry ALL specified normalized labels.
func (s *Store) ListURIsByLabels(ctx context.Context, rawLabels []string) ([]string, error) {
	labels, err := model.NormalizeIdentityLabels(rawLabels)
	if err != nil {
		return nil, err
	}
	if len(labels) == 0 {
		return []string{}, nil
	}
	var uris []string
	err = s.handle.Read().WithContext(ctx).
		Model(&model.IdentityLabel{}).
		Select("identity_uri").
		Where("label IN ?", labels).
		Group("identity_uri").
		Having("COUNT(DISTINCT label) = ?", len(labels)).
		Order("identity_uri ASC").
		Pluck("identity_uri", &uris).Error
	if err != nil {
		return nil, err
	}
	if uris == nil {
		uris = []string{}
	}
	return uris, nil
}
