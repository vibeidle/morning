package db

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/pinyin"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// SearchDirectory queries the in-memory sharded directory index with 4-tier ranking, pinyin/initials search,
// cross-account Person collapsing, non-admin strict zero-leak projection, 4 sort modes, and scope-bound v1/v2 cursors.
func (s *Store) SearchDirectory(ctx context.Context, f model.DirectoryFilter, page model.Page) ([]model.DirectoryEntry, error) {
	items, _, err := s.SearchDirectoryWithTotal(ctx, f, page)
	return items, err
}

// SearchDirectoryWithTotal returns one page of directory entries along with the exact total count of filtered entries.
func (s *Store) SearchDirectoryWithTotal(ctx context.Context, f model.DirectoryFilter, page model.Page) ([]model.DirectoryEntry, int, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, 0, err
	}
	if !model.ValidIdentityKind(f.Kind) {
		return nil, 0, errors.ErrInvalidArgument.New("Unsupported directory kind filter")
	}
	if !model.ValidDirectorySort(f.Sort) {
		return nil, 0, errors.ErrInvalidArgument.New("Unsupported directory sort mode")
	}
	if page.After == database.KeyPageEnd {
		return nil, 0, errors.ErrInvalidArgument.New("after cursor cannot be END")
	}

	normLabels, err := model.NormalizeIdentityLabels(f.Labels)
	if err != nil {
		return nil, 0, err
	}
	f.Labels = normLabels
	f.Sort = model.NormalizeDirectorySort(f.Sort)

	var cursor *model.DecodedCrossDirectoryCursor
	isBefore := false
	isBeforeEnd := false
	if page.After != "" {
		dec, decErr := model.DecodeCrossDirectoryCursor(page.After, f)
		if decErr != nil {
			return nil, 0, decErr
		}
		cursor = &dec
	} else if page.Before != "" {
		isBefore = true
		if page.Before == database.KeyPageEnd {
			isBeforeEnd = true
		} else {
			dec, decErr := model.DecodeCrossDirectoryCursor(page.Before, f)
			if decErr != nil {
				return nil, 0, decErr
			}
			cursor = &dec
		}
	}

	allSorted, err := s.dirIndex.querySorted(ctx, f)
	if err != nil {
		return nil, 0, err
	}
	total := len(allSorted)
	if total == 0 {
		return []model.DirectoryEntry{}, 0, nil
	}

	if isBeforeEnd {
		start := max(0, total-limit)
		return cloneDirectoryEntries(allSorted[start:]), total, nil
	}
	if cursor == nil {
		end := min(limit, total)
		return cloneDirectoryEntries(allSorted[:end]), total, nil
	}

	if !isBefore {
		pos := sortSearchEntries(allSorted, f.Sort, cursor.Key, true)
		if pos >= total {
			return []model.DirectoryEntry{}, total, nil
		}
		end := min(pos+limit, total)
		return cloneDirectoryEntries(allSorted[pos:end]), total, nil
	}
	pos := sortSearchEntries(allSorted, f.Sort, cursor.Key, false)
	if pos <= 0 {
		return []model.DirectoryEntry{}, total, nil
	}
	start := max(0, pos-limit)
	return cloneDirectoryEntries(allSorted[start:pos]), total, nil
}

func cloneDirectoryEntries(src []model.DirectoryEntry) []model.DirectoryEntry {
	out := make([]model.DirectoryEntry, len(src))
	for i, e := range src {
		e.Labels = slices.Clone(e.Labels)
		if e.LastActivityAt != nil {
			t := *e.LastActivityAt
			e.LastActivityAt = &t
		}
		if e.PinnedAt != nil {
			t := *e.PinnedAt
			e.PinnedAt = &t
		}
		if e.IsFriend != nil {
			v := *e.IsFriend
			e.IsFriend = &v
		}
		if e.IsGroupMemberOnly != nil {
			v := *e.IsGroupMemberOnly
			e.IsGroupMemberOnly = &v
		}
		out[i] = e
	}
	return out
}

// DirectorySummary computes sidebar counts, channel counts, collapsed label counts, and top 50 pinned subjects
// in a single pass over the exact same visible directory projection as SearchDirectory.
func (s *Store) DirectorySummary(ctx context.Context, localChannelIDs, orphanChannelIDs []base.ChannelID, matchNote bool, collapsePersons bool, includeMembers bool, onlineChannels map[base.ChannelID]bool) (model.DirectorySummary, error) {
	baseFilter := model.DirectoryFilter{
		LocalChannelIDs:  localChannelIDs,
		OrphanChannelIDs: orphanChannelIDs,
		IncludeMembers:   true,
		CollapsePersons:  collapsePersons,
		MatchNote:        matchNote,
		Sort:             model.DirectorySortDefault,
	}

	global, _, shards, localSet, orphanSet, err := s.dirIndex.loadQueryInputs(ctx, localChannelIDs, orphanChannelIDs)
	if err != nil {
		return model.DirectorySummary{}, err
	}

	allGroups := projectDirectoryGroups(shards, localSet, orphanSet, global, baseFilter)

	summary := model.DirectorySummary{
		Channels: make([]model.DirectorySummaryChannel, 0, len(shards)),
		Labels:   []model.IdentityLabelSummary{},
		Pinned:   []model.DirectorySummaryPinned{},
	}

	labelCounts := make(map[string]int64)
	channelCounts := make(map[base.ChannelID]int, len(shards))
	type pinnedCand struct {
		item model.DirectorySummaryPinned
	}
	var pinnedList []pinnedCand

	for _, g := range allGroups {
		visibleAll := g.inDefaultList || (includeMembers && !g.entry.Orphaned)
		if visibleAll {
			summary.Counts.All++
		}
		for chID := range g.defaultChannels {
			channelCounts[chID]++
		}
		if includeMembers {
			for chID := range g.activeChannels {
				if !g.defaultChannels[chID] {
					channelCounts[chID]++
				}
			}
		}
		if g.isTier0 {
			summary.Counts.Recorded++
		}
		if g.entry.Kind == model.IdentityKindContact && !g.entry.Orphaned && g.entry.IsFriend != nil && *g.entry.IsFriend {
			summary.Counts.Friends++
		}
		if g.entry.Kind == model.IdentityKindContact && visibleAll && !g.entry.Orphaned {
			summary.Counts.Contact++
		}
		if g.entry.Kind == model.IdentityKindGroup && !g.entry.Orphaned {
			summary.Counts.Group++
		}
		if g.isStranger && !g.entry.Orphaned {
			summary.Counts.Strangers++
		}
		if g.entry.Orphaned && g.inArchivedList {
			summary.Counts.Archived++
		}
		for _, l := range g.entry.Labels {
			labelCounts[l]++
		}
		if g.entry.Pinned && g.entry.PinnedAt != nil {
			pinnedList = append(pinnedList, pinnedCand{
				item: model.DirectorySummaryPinned{
					IdentityURI:  g.entry.IdentityURI,
					PersonID:     g.entry.PersonID,
					ChannelID:    g.entry.ChannelID,
					ChannelType:  g.entry.ChannelType,
					Kind:         g.entry.Kind,
					SourceID:     g.entry.SourceID,
					Name:         g.entry.Name,
					AvatarURL:    g.entry.AvatarURL,
					AccountCount: g.entry.AccountCount,
					PinnedAt:     *g.entry.PinnedAt,
				},
			})
		}
	}

	orderedChs := append(make([]*channelShard, 0, len(shards)), shards...)
	slices.SortFunc(orderedChs, func(a, b *channelShard) int {
		return cmp.Compare(string(a.channelID), string(b.channelID))
	})
	for _, sh := range orderedChs {
		chCount := channelCounts[sh.channelID]
		if sh.tombstoneOnly && chCount == 0 {
			continue
		}
		if base.IsLocalAgentChannelType(sh.channelType) && chCount == 0 {
			continue
		}
		summary.Channels = append(summary.Channels, model.DirectorySummaryChannel{
			ChannelID:         sh.channelID,
			ChannelType:       sh.channelType,
			Name:              sh.channelName,
			DisplayName:       sh.channelDisplay,
			Online:            onlineChannels[sh.channelID],
			Count:             chCount,
			Remote:            sh.remote,
			OriginMorningID:   sh.originMorningID,
			OriginMorningName: sh.originMorningName,
			ArchiveReason:     sh.tombstoneReason,
		})
	}

	for l, cnt := range labelCounts {
		summary.Labels = append(summary.Labels, model.IdentityLabelSummary{Label: l, Count: cnt})
	}
	slices.SortFunc(summary.Labels, func(a, b model.IdentityLabelSummary) int {
		if a.Count != b.Count {
			if a.Count > b.Count {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Label, b.Label)
	})

	slices.SortFunc(pinnedList, func(a, b pinnedCand) int {
		if !a.item.PinnedAt.Equal(b.item.PinnedAt) {
			if a.item.PinnedAt.After(b.item.PinnedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.item.IdentityURI, b.item.IdentityURI)
	})
	if len(pinnedList) > 50 {
		pinnedList = pinnedList[:50]
	}
	for _, p := range pinnedList {
		summary.Pinned = append(summary.Pinned, p.item)
	}

	if matchNote {
		suggs, err := s.SuggestPersonMergesFiltered(ctx, "", 200)
		if err != nil {
			return model.DirectorySummary{}, err
		}
		n := len(suggs)
		summary.Counts.PendingMerge = &n
	}

	return summary, nil
}

// SuggestPersonMergesFiltered computes cross-channel merge suggestions in-memory from DirectoryIndex,
// supporting 3rd-account merges into an existing Person, cross-subject exclusions, 50-person name bucket cap,
// and optional targeted ?uri= lookup.
func (s *Store) SuggestPersonMergesFiltered(ctx context.Context, targetURI string, limit int) ([]model.PersonMergeSuggestion, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	channels, err := s.AllChannels(ctx)
	if err != nil {
		return nil, err
	}
	var eligibleChs []base.ChannelID
	for _, ch := range channels {
		if !base.IsLocalAgentChannelType(ch.ChannelType) {
			eligibleChs = append(eligibleChs, ch.ID)
		}
	}
	if len(eligibleChs) < 2 {
		return []model.PersonMergeSuggestion{}, nil
	}

	global, _, shards, _, _, err := s.dirIndex.loadQueryInputs(ctx, eligibleChs, nil)
	if err != nil {
		return nil, err
	}

	type candAccount struct {
		entry    *accountEntry
		personID base.PersonID
		view     model.PersonAccountView
	}

	byURI := make(map[string]candAccount)
	phoneBuckets := make(map[string][]candAccount)
	emailBuckets := make(map[string][]candAccount)
	remarkBuckets := make(map[string][]candAccount)
	nameBuckets := make(map[string][]candAccount)

	for _, sh := range shards {
		for _, e := range sh.entries {
			if !e.isFromContact || e.kind != model.IdentityKindContact {
				continue
			}
			pid := global.personByURI[e.identityURI]
			item := candAccount{
				entry:    e,
				personID: pid,
				view: model.PersonAccountView{
					IdentityURI: e.identityURI,
					ChannelID:   e.channelID,
					ChannelType: e.channelType,
					SourceID:    e.sourceID,
					Name:        e.name,
					AvatarURL:   e.avatarURL,
				},
			}
			byURI[e.identityURI] = item
			if len(e.phones) > 0 {
				seenPhones := make(map[string]struct{}, len(e.phones))
				for _, phone := range e.phones {
					if key := strings.TrimSpace(phone); key != "" {
						if _, dup := seenPhones[key]; !dup {
							seenPhones[key] = struct{}{}
							phoneBuckets[key] = append(phoneBuckets[key], item)
						}
					}
				}
			}
			if len(e.emails) > 0 {
				seenEmails := make(map[string]struct{}, len(e.emails))
				for _, email := range e.emails {
					if key := strings.ToLower(strings.TrimSpace(email)); key != "" {
						if _, dup := seenEmails[key]; !dup {
							seenEmails[key] = struct{}{}
							emailBuckets[key] = append(emailBuckets[key], item)
						}
					}
				}
			}
			if key := strings.TrimSpace(e.remark); key != "" {
				remarkBuckets[key] = append(remarkBuckets[key], item)
			}
			if key := strings.TrimSpace(e.rawName); key != "" {
				nameBuckets[key] = append(nameBuckets[key], item)
			}
		}
	}

	subjectKey := func(item candAccount) string {
		if item.personID != "" {
			return "P:" + string(item.personID)
		}
		return "A:" + item.entry.identityURI
	}
	subjectMembers := func(item candAccount) []string {
		if item.personID != "" && len(global.membersByPerson[item.personID]) > 0 {
			return global.membersByPerson[item.personID]
		}
		return []string{item.entry.identityURI}
	}
	isCrossSubjectExcluded := func(a, b candAccount) bool {
		mA := subjectMembers(a)
		mB := subjectMembers(b)
		for _, uA := range mA {
			for _, uB := range mB {
				x, y := uA, uB
				if x > y {
					x, y = y, x
				}
				if global.exclusions[[2]string{x, y}] {
					return true
				}
			}
		}
		return false
	}

	targetSubject := ""
	if targetURI != "" {
		if item, ok := byURI[targetURI]; ok {
			targetSubject = subjectKey(item)
		} else if pid, ok := global.personByURI[targetURI]; ok {
			targetSubject = "P:" + string(pid)
		} else {
			return []model.PersonMergeSuggestion{}, nil
		}
	}

	coveredSubjects := make(map[[2]string]bool)
	out := make([]model.PersonMergeSuggestion, 0)

	collect := func(buckets map[string][]candAccount, confidence, reason string, capGlobal int) {
		keys := make([]string, 0, len(buckets))
		for k := range buckets {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, key := range keys {
			entries := buckets[key]
			if len(entries) < 2 {
				continue
			}
			if targetSubject == "" && capGlobal > 0 && len(entries) > capGlobal {
				continue
			}
			slices.SortFunc(entries, func(a, b candAccount) int {
				return cmp.Compare(a.entry.identityURI, b.entry.identityURI)
			})
			tryPair := func(a, b candAccount) bool {
				if a.entry.channelID == b.entry.channelID {
					return false
				}
				if a.personID != "" && a.personID == b.personID {
					return false
				}
				if a.personID != "" && b.personID != "" {
					return false
				}
				sA, sB := subjectKey(a), subjectKey(b)
				if sA > sB {
					sA, sB = sB, sA
				}
				if coveredSubjects[[2]string{sA, sB}] {
					return false
				}
				if isCrossSubjectExcluded(a, b) {
					return false
				}
				coveredSubjects[[2]string{sA, sB}] = true
				targetPID := a.personID
				if targetPID == "" {
					targetPID = b.personID
				}
				views := []model.PersonAccountView{a.view, b.view}
				slices.SortFunc(views, func(x, y model.PersonAccountView) int {
					return cmp.Compare(x.IdentityURI, y.IdentityURI)
				})
				out = append(out, model.PersonMergeSuggestion{
					Confidence:     confidence,
					Reason:         reason,
					MatchedValue:   key,
					TargetPersonID: targetPID,
					Accounts:       views,
				})
				return len(out) >= limit
			}
			if targetSubject != "" {
				var targets, others []candAccount
				for _, e := range entries {
					if subjectKey(e) == targetSubject {
						targets = append(targets, e)
					} else {
						others = append(others, e)
					}
				}
				if len(targets) == 0 || len(others) == 0 {
					continue
				}
				for _, a := range targets {
					for _, b := range others {
						if tryPair(a, b) {
							return
						}
					}
				}
				continue
			}
			for i := range entries {
				for j := i + 1; j < len(entries); j++ {
					if tryPair(entries[i], entries[j]) {
						return
					}
				}
			}
		}
	}

	collect(phoneBuckets, model.PersonSuggestionConfidenceHigh, model.PersonSuggestionReasonPhone, 0)
	if len(out) < limit {
		collect(emailBuckets, model.PersonSuggestionConfidenceHigh, model.PersonSuggestionReasonEmail, 0)
	}
	if len(out) < limit {
		collect(remarkBuckets, model.PersonSuggestionConfidenceMedium, model.PersonSuggestionReasonRemark, 0)
	}
	if len(out) < limit {
		collect(nameBuckets, model.PersonSuggestionConfidenceMedium, model.PersonSuggestionReasonName, nameBucketGlobalCap)
	}
	return out, nil
}

func (idx *directoryIndex) loadQueryInputs(ctx context.Context, localChs, orphanChs []base.ChannelID) (*globalDirectoryState, uint64, []*channelShard, map[base.ChannelID]bool, map[base.ChannelID]bool, error) {
	localSet := make(map[base.ChannelID]bool, len(localChs))
	orphanSet := make(map[base.ChannelID]bool, len(orphanChs))
	allChs := make([]base.ChannelID, 0, len(localChs)+len(orphanChs))
	seenCh := make(map[base.ChannelID]bool, len(localChs)+len(orphanChs))
	for _, id := range localChs {
		localSet[id] = true
		if !seenCh[id] {
			seenCh[id] = true
			allChs = append(allChs, id)
		}
	}
	for _, id := range orphanChs {
		orphanSet[id] = true
		if !seenCh[id] {
			seenCh[id] = true
			allChs = append(allChs, id)
		}
	}

	for {
		global, _, err := idx.ensureGlobal(ctx)
		if err != nil {
			return nil, 0, nil, nil, nil, err
		}
		shardByCh := make(map[base.ChannelID]*channelShard, len(allChs))
		shards := make([]*channelShard, 0, len(allChs))
		for _, chID := range allChs {
			sh, shErr := idx.ensureShard(ctx, chID)
			if shErr != nil {
				return nil, 0, nil, nil, nil, shErr
			}
			shardByCh[chID] = sh
			if sh != nil {
				shards = append(shards, sh)
			}
		}

		idx.mu.RLock()
		consistent := idx.global == global && !idx.globalDirty
		if consistent {
			for _, chID := range allChs {
				slot := idx.slots[chID]
				want := shardByCh[chID]
				if want == nil {
					if slot != nil && slot.alive {
						consistent = false
						break
					}
					continue
				}
				if slot == nil || !slot.alive || slot.dirty || slot.shard != want {
					consistent = false
					break
				}
			}
		}
		ver := idx.globalVersion
		idx.mu.RUnlock()
		if consistent {
			return global, ver, shards, localSet, orphanSet, nil
		}
	}
}

func (idx *directoryIndex) querySorted(ctx context.Context, f model.DirectoryFilter) ([]model.DirectoryEntry, error) {
	global, ver, shards, localSet, orphanSet, err := idx.loadQueryInputs(ctx, f.LocalChannelIDs, f.OrphanChannelIDs)
	if err != nil {
		return nil, err
	}
	if len(shards) == 0 {
		return nil, nil
	}

	cacheKey := model.DirectoryCursorScopeHash(f)
	idx.mu.RLock()
	if idx.globalVersion == ver {
		for _, item := range idx.lru {
			if item.version == ver && item.key == cacheKey {
				res := item.items
				idx.mu.RUnlock()
				return res, nil
			}
		}
	}
	idx.mu.RUnlock()

	groups := projectDirectoryGroups(shards, localSet, orphanSet, global, f)
	out := make([]model.DirectoryEntry, 0, len(groups))
	for _, g := range groups {
		if !groupMatchesFilter(g, f) {
			continue
		}
		out = append(out, g.entry)
	}

	sortMode := model.NormalizeDirectorySort(f.Sort)
	slices.SortFunc(out, func(a, b model.DirectoryEntry) int {
		return compareDirectoryEntries(a, b, sortMode)
	})

	idx.mu.Lock()
	if idx.globalVersion == ver {
		if len(idx.lru) >= directoryLRUCapacity {
			copy(idx.lru, idx.lru[1:])
			idx.lru[len(idx.lru)-1] = directoryLRUEntry{key: cacheKey, version: ver, items: out}
		} else {
			idx.lru = append(idx.lru, directoryLRUEntry{key: cacheKey, version: ver, items: out})
		}
	}
	idx.mu.Unlock()
	return out, nil
}

type projectedGroup struct {
	entry           model.DirectoryEntry
	isTier0         bool
	isStranger      bool
	inDefaultList   bool
	inArchivedList  bool
	matchedKeyword  bool
	effectiveSet    map[string]struct{}
	defaultChannels map[base.ChannelID]bool
	activeChannels  map[base.ChannelID]bool
}

func entryEligibleForChannels(e *accountEntry, isLocal, isOrphan, matchNote bool) bool {
	if e.orphaned {
		if !isOrphan {
			return false
		}
		if !matchNote && e.noteOnlyOrphan {
			return false
		}
		return true
	}
	return isLocal
}

func entryHasTier0(e *accountEntry, matchNote bool) bool {
	if matchNote && e.note != "" {
		return true
	}
	return e.refCount > 0 ||
		(e.lastDirectAt != nil && !e.lastDirectAt.IsZero()) ||
		len(e.effectiveLabels) > 0 ||
		(e.pinnedAt != nil && !e.pinnedAt.IsZero())
}

func entryHasOrphanValue(e *accountEntry, matchNote bool) bool {
	if matchNote && e.note != "" {
		return true
	}
	return e.refCount > 0 ||
		len(e.effectiveLabels) > 0 ||
		len(e.suppressedLabels) > 0 ||
		(e.pinnedAt != nil && !e.pinnedAt.IsZero())
}

func entryTier(e *accountEntry, flaggedChannel, matchNote bool) int {
	if entryHasTier0(e, matchNote) {
		return 0
	}
	if e.orphaned {
		if e.kind == model.IdentityKindGroup {
			return 2
		}
		return 1
	}
	if e.kind == model.IdentityKindGroup {
		return 2
	}
	if e.isGroupMember {
		return 3
	}
	if e.isFromContact && !e.isContact && flaggedChannel {
		return 3
	}
	return 1
}

func entryIsStranger(e *accountEntry, flaggedChannel bool) bool {
	if e.orphaned || e.kind != model.IdentityKindContact {
		return false
	}
	if e.isGroupMember {
		return true
	}
	return e.isFromContact && !e.isContact && flaggedChannel
}

func entryVisibleInDefault(e *accountEntry, flaggedChannel, matchNote bool) bool {
	if e.orphaned {
		return entryHasOrphanValue(e, matchNote)
	}
	if e.kind == model.IdentityKindGroup {
		return true
	}
	if e.isGroupMember {
		return entryHasTier0(e, matchNote)
	}
	if e.isFromContact && !e.isContact && flaggedChannel {
		return entryHasTier0(e, matchNote)
	}
	return true
}

func matchEntryKeyword(e *accountEntry, keyword string, matchNote bool) (pinyin.MatchResult, bool) {
	if keyword == "" {
		return pinyin.MatchResult{}, true
	}
	if res, ok := pinyin.MatchProvenance(e.searchFields, keyword); ok {
		return res, true
	}
	for _, al := range e.groupAliases {
		if res, ok := pinyin.MatchProvenance(al.fields, keyword); ok {
			return res, true
		}
	}
	if matchNote && e.note != "" {
		if kind, ok := pinyin.MatchField(e.note, e.noteField.Key, keyword); ok {
			return pinyin.MatchResult{Field: "note", Kind: kind, Value: identityNotePreview(e.note)}, true
		}
	}
	return pinyin.MatchResult{}, false
}

func projectDirectoryGroups(shards []*channelShard, localSet, orphanSet map[base.ChannelID]bool, global *globalDirectoryState, f model.DirectoryFilter) []projectedGroup {
	type memberRec struct {
		entry             *accountEntry
		channelName       string
		flaggedChannel    bool
		remote            bool
		originMorningID   base.MorningID
		originMorningName string
		tombstoneReason   string
		addedAt           time.Time
		personID          base.PersonID
	}

	groupOrder := make([]string, 0, 256)
	grouped := make(map[string][]memberRec, 256)

	for _, sh := range shards {
		isLocal := localSet[sh.channelID]
		isOrphan := orphanSet[sh.channelID]
		for _, e := range sh.entries {
			if !entryEligibleForChannels(e, isLocal, isOrphan, f.MatchNote) {
				continue
			}
			var gKey string
			var pid base.PersonID
			var addedAt time.Time
			if f.CollapsePersons && e.kind == model.IdentityKindContact {
				if p, ok := global.personByURI[e.identityURI]; ok {
					pid = p
					addedAt = global.addedAtByURI[e.identityURI]
					gKey = "P:" + string(p)
				}
			}
			if gKey == "" {
				gKey = "A:" + string(e.channelID) + "\x1f" + e.kind + "\x1f" + e.sourceID
			}
			if _, exists := grouped[gKey]; !exists {
				groupOrder = append(groupOrder, gKey)
			}
			grouped[gKey] = append(grouped[gKey], memberRec{
				entry:             e,
				channelName:       cmp.Or(sh.channelDisplay, sh.channelName),
				flaggedChannel:    sh.flaggedChannel,
				remote:            sh.remote,
				originMorningID:   sh.originMorningID,
				originMorningName: sh.originMorningName,
				tombstoneReason:   sh.tombstoneReason,
				addedAt:           addedAt,
				personID:          pid,
			})
		}
	}

	out := make([]projectedGroup, 0, len(groupOrder))
	kw := strings.TrimSpace(f.Keyword)
	for _, gKey := range groupOrder {
		members := grouped[gKey]
		slices.SortFunc(members, func(a, b memberRec) int {
			aZero, bZero := a.addedAt.IsZero(), b.addedAt.IsZero()
			if aZero != bZero {
				if aZero {
					return 1
				}
				return -1
			}
			if !a.addedAt.Equal(b.addedAt) {
				if a.addedAt.Before(b.addedAt) {
					return -1
				}
				return 1
			}
			if c := cmp.Compare(string(a.entry.channelID), string(b.entry.channelID)); c != 0 {
				return c
			}
			if c := cmp.Compare(a.entry.kind, b.entry.kind); c != 0 {
				return c
			}
			return cmp.Compare(a.entry.sourceID, b.entry.sourceID)
		})

		rep := members[0]
		isMultiPerson := rep.personID != "" && len(members) > 1

		bestTier := 99
		var bestInvScore int64
		var totalRefs int64
		var maxAct *time.Time
		var maxPinned *time.Time
		anyActive := false
		anyFriend := false
		anyGroupMemberOnly := false
		anyStranger := false
		anyDefaultVisible := false
		anyOrphanValue := false
		anyTier0 := false
		notePreview := ""
		nickName := ""
		country := ""
		province := ""
		city := ""
		hasRegion := false
		signature := ""
		labelSet := make(map[string]struct{})
		defaultChannels := make(map[base.ChannelID]bool, len(members))
		activeChannels := make(map[base.ChannelID]bool, len(members))
		var matchedRes pinyin.MatchResult
		matchedAccountURI := ""
		matchedKw := kw == ""

		for _, m := range members {
			e := m.entry
			t := entryTier(e, m.flaggedChannel, f.MatchNote)
			if t < bestTier {
				bestTier = t
			}
			if entryHasTier0(e, f.MatchNote) {
				anyTier0 = true
			}
			if entryVisibleInDefault(e, m.flaggedChannel, f.MatchNote) {
				anyDefaultVisible = true
				defaultChannels[e.channelID] = true
			}
			if e.orphaned {
				if entryHasOrphanValue(e, f.MatchNote) {
					anyOrphanValue = true
				}
			} else {
				anyActive = true
				activeChannels[e.channelID] = true
				if e.isFromContact && (e.isContact || !m.flaggedChannel) {
					anyFriend = true
				}
				if e.isGroupMember {
					anyGroupMemberOnly = true
				}
				if entryIsStranger(e, m.flaggedChannel) {
					anyStranger = true
				}
			}
			if nickName == "" && e.nickName != "" {
				nickName = e.nickName
			}
			if !hasRegion && (e.country != "" || e.province != "" || e.city != "") {
				country = e.country
				province = e.province
				city = e.city
				hasRegion = true
			}
			if signature == "" && e.signature != "" {
				signature = e.signature
			}

			var invScore int64
			if f.MatchNote {
				_, invScore = model.ComputeIdentityActivityWithOptions(e.note, e.refCount, e.lastDirectAt, e.lastGroupMsgAt, e.noteUpdatedAt, true)
			} else {
				_, invScore = model.ComputeIdentityActivityWithOptions("", e.refCount, e.lastDirectAt, e.lastGroupMsgAt, nil, false)
			}
			if invScore < bestInvScore {
				bestInvScore = invScore
			}
			totalRefs += e.refCount
			act := maxTimePtr(e.lastDirectAt, e.lastGroupMsgAt)
			maxAct = maxTimePtr(maxAct, act)
			maxPinned = maxTimePtr(maxPinned, e.pinnedAt)
			if f.MatchNote && notePreview == "" && e.note != "" {
				notePreview = identityNotePreview(e.note)
			}
			for _, l := range e.effectiveLabels {
				labelSet[l] = struct{}{}
			}
			if kw != "" && !matchedKw {
				if res, ok := matchEntryKeyword(e, kw, f.MatchNote); ok {
					matchedKw = true
					matchedRes = res
					matchedAccountURI = e.identityURI
				}
			}
		}

		displayName := rep.entry.name
		sortName := rep.entry.sortName
		avatar := rep.entry.avatarURL
		if f.MatchNote && rep.personID != "" {
			if p, ok := global.persons[rep.personID]; ok {
				if strings.TrimSpace(p.DisplayName) != "" {
					displayName = strings.TrimSpace(p.DisplayName)
					sortName = displayName
				}
				if kw != "" && !matchedKw && p.DisplayName != "" {
					if kind, ok := pinyin.MatchField(p.DisplayName, pinyin.Tokens(p.DisplayName, 64), kw); ok {
						matchedKw = true
						matchedRes = pinyin.MatchResult{Field: "displayName", Kind: kind, Value: p.DisplayName}
						matchedAccountURI = rep.entry.identityURI
					}
				}
			}
		}
		if avatar == "" {
			for _, m := range members {
				if m.entry.avatarURL != "" {
					avatar = m.entry.avatarURL
					break
				}
			}
		}

		var labels []string
		if len(labelSet) > 0 {
			labels = make([]string, 0, len(labelSet))
			for l := range labelSet {
				labels = append(labels, l)
			}
			slices.Sort(labels)
		}

		allOrphaned := !anyActive
		isStranger := !anyFriend && anyStranger

		// Non-admin M4: omit PersonID and AccountCount when only 1 visible account.
		var outPersonID base.PersonID
		accountCount := 0
		if rep.personID != "" && (f.MatchNote || isMultiPerson) {
			outPersonID = rep.personID
			accountCount = len(members)
		}

		var isFriendPtr, isGroupMemberPtr *bool
		if rep.entry.kind == model.IdentityKindContact && !allOrphaned {
			fVal := anyFriend
			isFriendPtr = &fVal
			gmVal := !anyFriend && anyGroupMemberOnly
			isGroupMemberPtr = &gmVal
		}

		archiveReason := ""
		if allOrphaned {
			archiveReason = cmp.Or(rep.tombstoneReason, model.ArchiveReasonSourceMissing)
		}

		entry := model.DirectoryEntry{
			Tier:              bestTier,
			InvActivityScore:  bestInvScore,
			IdentityURI:       rep.entry.identityURI,
			ChannelID:         rep.entry.channelID,
			ChannelType:       rep.entry.channelType,
			ChannelName:       rep.channelName,
			Kind:              rep.entry.kind,
			SourceID:          rep.entry.sourceID,
			Name:              displayName,
			SortName:          sortName,
			NickName:          nickName,
			Remark:            rep.entry.remark,
			AvatarURL:         avatar,
			Summary:           rep.entry.summary,
			Country:           country,
			Province:          province,
			City:              city,
			Signature:         signature,
			MemberCount:       rep.entry.memberCount,
			Announcement:      rep.entry.announcement,
			NotePreview:       notePreview,
			Labels:            labels,
			RefCount:          totalRefs,
			LastActivityAt:    maxAct,
			Pinned:            maxPinned != nil && !maxPinned.IsZero(),
			PinnedAt:          maxPinned,
			IsFriend:          isFriendPtr,
			IsGroupMemberOnly: isGroupMemberPtr,
			Orphaned:          allOrphaned,
			PersonID:          outPersonID,
			AccountCount:      accountCount,
			MatchedAccountURI: matchedAccountURI,
			MatchField:        matchedRes.Field,
			MatchKind:         matchedRes.Kind,
			MatchValue:        matchedRes.Value,
			Remote:            rep.remote,
			OriginMorningID:   rep.originMorningID,
			OriginMorningName: rep.originMorningName,
			ArchiveReason:     archiveReason,
		}

		out = append(out, projectedGroup{
			entry:           entry,
			isTier0:         anyTier0,
			isStranger:      isStranger,
			inDefaultList:   anyDefaultVisible,
			inArchivedList:  allOrphaned && (anyOrphanValue || anyTier0),
			matchedKeyword:  matchedKw,
			effectiveSet:    labelSet,
			defaultChannels: defaultChannels,
			activeChannels:  activeChannels,
		})
	}
	return out
}

func groupMatchesFilter(g projectedGroup, f model.DirectoryFilter) bool {
	if f.Kind != "" && g.entry.Kind != f.Kind {
		return false
	}
	if f.MorningID != "" && g.entry.OriginMorningID != f.MorningID {
		return false
	}
	if f.ArchiveReason != "" {
		if !g.entry.Orphaned || !g.inArchivedList || g.entry.ArchiveReason != f.ArchiveReason {
			return false
		}
	}
	if len(f.Labels) > 0 {
		for _, req := range f.Labels {
			if _, ok := g.effectiveSet[req]; !ok {
				return false
			}
		}
	}
	if f.Pinned && !g.entry.Pinned {
		return false
	}
	if f.Archived {
		if !g.entry.Orphaned || !g.inArchivedList {
			return false
		}
	}
	if f.StrangersOnly {
		if !g.isStranger || g.entry.Orphaned {
			return false
		}
	}
	if f.FriendsOnly {
		if g.entry.Kind != model.IdentityKindContact || g.entry.Orphaned || g.entry.IsFriend == nil || !*g.entry.IsFriend {
			return false
		}
	}
	if f.Recorded {
		if !g.isTier0 {
			return false
		}
	}
	kw := strings.TrimSpace(f.Keyword)
	if kw != "" {
		return g.matchedKeyword
	}
	if f.Recorded || f.Pinned || f.Archived || f.ArchiveReason != "" || f.StrangersOnly || f.FriendsOnly {
		return true
	}
	if g.entry.Orphaned {
		return g.inDefaultList
	}
	if f.IncludeMembers {
		return true
	}
	return g.inDefaultList
}

func compareDirectoryEntries(a, b model.DirectoryEntry, sortMode string) int {
	switch sortMode {
	case model.DirectorySortActivity:
		aNull := a.LastActivityAt == nil || a.LastActivityAt.IsZero()
		bNull := b.LastActivityAt == nil || b.LastActivityAt.IsZero()
		if aNull != bNull {
			if aNull {
				return 1
			}
			return -1
		}
		if !aNull {
			au, bu := a.LastActivityAt.UTC().UnixMicro(), b.LastActivityAt.UTC().UnixMicro()
			if au != bu {
				if au > bu {
					return -1
				}
				return 1
			}
		}
	case model.DirectorySortRefs:
		if a.RefCount != b.RefCount {
			if a.RefCount > b.RefCount {
				return -1
			}
			return 1
		}
	case model.DirectorySortName:
	default:
		if c := cmp.Compare(a.Tier, b.Tier); c != 0 {
			return c
		}
		if c := cmp.Compare(a.InvActivityScore, b.InvActivityScore); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(a.SortName, b.SortName); c != 0 {
		return c
	}
	if c := cmp.Compare(string(a.ChannelID), string(b.ChannelID)); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
		return c
	}
	return cmp.Compare(a.SourceID, b.SourceID)
}

func compareEntryToCursor(e model.DirectoryEntry, sortMode string, k model.CrossDirectoryCursorV2Key) int {
	curEntry := model.DirectoryEntry{
		Tier:             k.Tier,
		InvActivityScore: k.InvActivityScore,
		RefCount:         k.RefCount,
		SortName:         k.SortName,
		ChannelID:        k.ChannelID,
		Kind:             k.Kind,
		SourceID:         k.SourceID,
	}
	if t := k.CursorLastActivity(); !t.IsZero() {
		curEntry.LastActivityAt = &t
	} else if k.ActNull == 0 && k.HasAct {
		t := time.UnixMicro(k.ActUnixMicro).UTC()
		curEntry.LastActivityAt = &t
	}
	return compareDirectoryEntries(e, curEntry, sortMode)
}

// sortSearchEntries returns the smallest index i where e > k (strict=true) or e >= k (strict=false).
func sortSearchEntries(items []model.DirectoryEntry, sortMode string, k model.CrossDirectoryCursorV2Key, strict bool) int {
	lo, hi := 0, len(items)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		c := compareEntryToCursor(items[mid], sortMode, k)
		if (strict && c <= 0) || (!strict && c < 0) {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}
