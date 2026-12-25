package db

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/pinyin"
)

const (
	maxIdentityNotePreviewRunes = 200
	directoryLRUCapacity        = 16
	nameBucketGlobalCap         = 50
)

type memberAlias struct {
	displayName string
	remark      string
	name        string
	nickName    string
	fields      []pinyin.NamedField
}

// accountEntry is an immutable per-account directory record stored inside a channelShard.
type accountEntry struct {
	identityURI string
	channelID   base.ChannelID
	channelType string
	kind        string
	sourceID    string

	// Effective display/profile fields (with profile_overrides already merged).
	name         string
	sortName     string
	nickName     string
	remark       string
	rawName      string
	avatarURL    string
	summary      string
	country      string
	province     string
	city         string
	signature    string
	memberCount  int
	announcement string
	alias        string
	enterprise   string
	company      string
	department   string
	job          string
	phones       []string
	emails       []string

	// Precomputed search fields (excluding admin note) and note search field.
	searchFields []pinyin.NamedField
	groupAliases []memberAlias
	noteField    pinyin.NamedField

	// Separate label sources and derived sorted effective labels.
	manualLabels     []string
	channelLabels    []string
	suppressedLabels map[string]bool
	effectiveLabels  []string
	effectiveSet     map[string]struct{}

	// Activity & observation metadata.
	note           string
	noteUpdatedAt  *time.Time
	pinnedAt       *time.Time
	lastDirectAt   *time.Time
	lastGroupMsgAt *time.Time
	refCount       int64
	hasOverrides   bool
	isContact      bool // contacts.is_contact (true for friends)
	isFromContact  bool // exists in contacts table
	isGroupMember  bool // non-contact group member
	orphaned       bool
	noteOnlyOrphan bool // orphaned identity whose sole persisted fact is an admin note
}

// channelShard is an immutable snapshot of all directory entries for one channel.
type channelShard struct {
	channelID         base.ChannelID
	channelType       string
	channelName       string
	channelDisplay    string
	originMorningID   base.MorningID
	originMorningName string
	remote            bool
	tombstoneOnly     bool
	tombstoneReason   string
	flaggedChannel    bool
	entries           []*accountEntry
	bySource          map[string]int
}

type channelSlot struct {
	gen      uint64
	alive    bool
	dirty    bool
	shard    *channelShard
	building bool
	waitCh   chan struct{}
}

// globalDirectoryState is an immutable snapshot of cross-channel persons, exclusions, and unmaterialized manual labels.
type globalDirectoryState struct {
	persons         map[base.PersonID]model.Person
	personByURI     map[string]base.PersonID
	addedAtByURI    map[string]time.Time
	membersByPerson map[base.PersonID][]string
	exclusions      map[[2]string]bool
}

type directoryLRUEntry struct {
	key     string
	version uint64
	items   []model.DirectoryEntry
}

type directoryIndex struct {
	store *Store

	mu            sync.RWMutex
	globalVersion uint64
	globalDirty   bool
	global        *globalDirectoryState
	slots         map[base.ChannelID]*channelSlot
	lru           []directoryLRUEntry

	// testHookAfterShardRead is an optional test-only barrier invoked inside buildShard right after DB read and before publish.
	testHookAfterShardRead func(channelID base.ChannelID)
}

func newDirectoryIndex(store *Store) *directoryIndex {
	return &directoryIndex{
		store:       store,
		globalDirty: true,
		slots:       make(map[base.ChannelID]*channelSlot),
	}
}

func (idx *directoryIndex) invalidateAll() {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.globalVersion++
	idx.globalDirty = true
	for _, slot := range idx.slots {
		slot.gen++
		slot.dirty = true
		slot.shard = nil
	}
	idx.lru = nil
}

func (idx *directoryIndex) markChannelDirty(chID base.ChannelID, alive bool) {
	if chID == "" {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.globalVersion++
	idx.lru = nil
	slot, ok := idx.slots[chID]
	if !ok {
		slot = &channelSlot{gen: 1, alive: alive, dirty: true}
		idx.slots[chID] = slot
		return
	}
	slot.gen++
	if alive {
		slot.alive = true
	}
	slot.dirty = true
}

// refreshGlobalPersons reloads cross-channel persons, person_accounts, and person_link_exclusions copy-on-write.
func (idx *directoryIndex) refreshGlobalPersons(ctx context.Context) {
	idx.mu.Lock()
	idx.globalVersion++
	idx.globalDirty = true
	idx.lru = nil
	idx.mu.Unlock()

	_, _, _ = idx.ensureGlobal(ctx)
}

func (idx *directoryIndex) ensureGlobal(ctx context.Context) (*globalDirectoryState, uint64, error) {
	for {
		idx.mu.RLock()
		if !idx.globalDirty && idx.global != nil {
			g, ver := idx.global, idx.globalVersion
			idx.mu.RUnlock()
			return g, ver, nil
		}
		startVer := idx.globalVersion
		idx.mu.RUnlock()

		loaded, err := idx.loadGlobalSnapshot(ctx)
		if err != nil {
			return nil, 0, err
		}

		idx.mu.Lock()
		if idx.globalVersion == startVer {
			idx.global = loaded
			idx.globalDirty = false
			ver := idx.globalVersion
			idx.mu.Unlock()
			return loaded, ver, nil
		}
		idx.mu.Unlock()
	}
}

func (idx *directoryIndex) loadGlobalSnapshot(ctx context.Context) (*globalDirectoryState, error) {
	state := &globalDirectoryState{
		persons:         make(map[base.PersonID]model.Person),
		personByURI:     make(map[string]base.PersonID),
		addedAtByURI:    make(map[string]time.Time),
		membersByPerson: make(map[base.PersonID][]string),
		exclusions:      make(map[[2]string]bool),
	}
	err := idx.store.readSnapshot(ctx, func(tx *gorm.DB) error {
		var persons []model.Person
		if err := tx.Find(&persons).Error; err != nil {
			return err
		}
		for _, p := range persons {
			state.persons[p.ID] = p
		}
		var accounts []model.PersonAccount
		if err := tx.Order("added_at ASC, identity_uri ASC").Find(&accounts).Error; err != nil {
			return err
		}
		for _, acc := range accounts {
			state.personByURI[acc.IdentityURI] = acc.PersonID
			state.addedAtByURI[acc.IdentityURI] = acc.AddedAt
			state.membersByPerson[acc.PersonID] = append(state.membersByPerson[acc.PersonID], acc.IdentityURI)
		}
		var excls []model.PersonLinkExclusion
		if err := tx.Find(&excls).Error; err != nil {
			return err
		}
		for _, ex := range excls {
			a, b := ex.URIA, ex.URIB
			if a > b {
				a, b = b, a
			}
			state.exclusions[[2]string{a, b}] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

// patchIdentities bumps affected channels' gen & globalVersion and re-reads the latest committed DB rows
// copy-on-write so out-of-order point callbacks can never overwrite newer committed truth.
func (idx *directoryIndex) patchIdentities(ctx context.Context, rawURIs []string) {
	if len(rawURIs) == 0 {
		return
	}
	byCh := make(map[base.ChannelID][]string)
	for _, raw := range rawURIs {
		_, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			continue
		}
		chID := base.ChannelID(ref.ChannelID)
		if !slices.Contains(byCh[chID], ref.SourceID) {
			byCh[chID] = append(byCh[chID], ref.SourceID)
		}
	}
	if len(byCh) == 0 {
		return
	}

	idx.mu.Lock()
	idx.globalVersion++
	idx.lru = nil
	loadedChs := make(map[base.ChannelID][]string)
	for chID, srcIDs := range byCh {
		slot, ok := idx.slots[chID]
		if !ok {
			idx.slots[chID] = &channelSlot{gen: 1, alive: true, dirty: true}
			continue
		}
		slot.gen++
		if slot.shard != nil && !slot.dirty && slot.alive {
			loadedChs[chID] = srcIDs
		} else {
			slot.dirty = true
		}
	}
	idx.mu.Unlock()

	for chID, srcIDs := range loadedChs {
		idx.patchChannelSources(ctx, chID, srcIDs)
	}
}

func (idx *directoryIndex) patchChannelSources(ctx context.Context, chID base.ChannelID, sourceIDs []string) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	slot, ok := idx.slots[chID]
	if !ok || !slot.alive || slot.dirty || slot.shard == nil {
		return
	}
	updated, err := idx.loadEntriesForSources(ctx, slot.shard, sourceIDs)
	if err != nil {
		slot.gen++
		slot.dirty = true
		slot.shard = nil
		idx.globalVersion++
		idx.lru = nil
		return
	}
	old := slot.shard
	nextEntries := make([]*accountEntry, len(old.entries), len(old.entries)+len(updated))
	copy(nextEntries, old.entries)
	nextBySource := make(map[string]int, len(old.bySource)+len(updated))
	maps.Copy(nextBySource, old.bySource)
	for _, srcID := range sourceIDs {
		entry, exists := updated[srcID]
		pos, hadPos := nextBySource[srcID]
		if !exists {
			if hadPos {
				lastIdx := len(nextEntries) - 1
				if pos != lastIdx {
					moved := nextEntries[lastIdx]
					nextEntries[pos] = moved
					nextBySource[moved.sourceID] = pos
				}
				nextEntries = nextEntries[:lastIdx]
				delete(nextBySource, srcID)
			}
			continue
		}
		if hadPos {
			nextEntries[pos] = entry
		} else {
			nextBySource[srcID] = len(nextEntries)
			nextEntries = append(nextEntries, entry)
		}
	}
	slot.shard = &channelShard{
		channelID:         old.channelID,
		channelType:       old.channelType,
		channelName:       old.channelName,
		channelDisplay:    old.channelDisplay,
		originMorningID:   old.originMorningID,
		originMorningName: old.originMorningName,
		remote:            old.remote,
		tombstoneOnly:     old.tombstoneOnly,
		tombstoneReason:   old.tombstoneReason,
		flaggedChannel:    old.flaggedChannel,
		entries:           nextEntries,
		bySource:          nextBySource,
	}
	slot.gen++
	idx.globalVersion++
	idx.lru = nil
}

// ensureShard returns an up-to-date immutable channelShard using singleflight with gen/alive verification.
func (idx *directoryIndex) ensureShard(ctx context.Context, chID base.ChannelID) (*channelShard, error) {
	for {
		idx.mu.Lock()
		slot, ok := idx.slots[chID]
		if !ok {
			slot = &channelSlot{gen: 1, alive: true, dirty: true}
			idx.slots[chID] = slot
		}
		if !slot.alive {
			idx.mu.Unlock()
			return nil, nil
		}
		if !slot.dirty && slot.shard != nil {
			sh := slot.shard
			idx.mu.Unlock()
			return sh, nil
		}
		if slot.building {
			ch := slot.waitCh
			idx.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		slot.building = true
		slot.waitCh = make(chan struct{})
		startGen := slot.gen
		idx.mu.Unlock()

		built, exists, err := idx.buildChannelShard(ctx, chID)
		if idx.testHookAfterShardRead != nil {
			idx.testHookAfterShardRead(chID)
		}

		idx.mu.Lock()
		waitCh := slot.waitCh
		slot.building = false
		slot.waitCh = nil
		if err != nil {
			close(waitCh)
			idx.mu.Unlock()
			return nil, err
		}
		if !slot.alive {
			close(waitCh)
			idx.mu.Unlock()
			return nil, nil
		}
		if slot.gen != startGen {
			close(waitCh)
			idx.mu.Unlock()
			continue
		}
		if !exists {
			slot.alive = false
			slot.dirty = false
			slot.shard = nil
			close(waitCh)
			idx.mu.Unlock()
			return nil, nil
		}
		slot.shard = built
		slot.dirty = false
		idx.globalVersion++
		idx.lru = nil
		close(waitCh)
		idx.mu.Unlock()
		return built, nil
	}
}

func (idx *directoryIndex) buildChannelShard(ctx context.Context, chID base.ChannelID) (*channelShard, bool, error) {
	var ch model.Channel
	var tomb model.ChannelTombstone
	hasChannel := true
	hasTombstone := false
	var localMorning model.Morning
	var originMorning model.Morning
	var contacts []model.Contact
	var groups []model.Group
	var members []model.GroupMember
	var identities []model.Identity
	var manualRows []model.IdentityLabel
	var supRows []model.IdentityLabelSuppression

	err := idx.store.readSnapshot(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("id = ?", chID).First(&ch).Error; err != nil {
			if lookupError(err) == nil || err == gorm.ErrRecordNotFound {
				hasChannel = false
			} else {
				return err
			}
		}
		if err := tx.Where("channel_id = ?", chID).First(&tomb).Error; err == nil {
			hasTombstone = true
		} else if lookupError(err) != nil && err != gorm.ErrRecordNotFound {
			return err
		}
		if !hasChannel && !hasTombstone {
			return nil
		}
		if !hasChannel && hasTombstone {
			ch = model.Channel{
				ID:          tomb.ChannelID,
				MorningID:   tomb.OriginMorningID,
				ChannelType: tomb.ChannelType,
				Name:        tomb.Name,
				DisplayName: tomb.Name,
			}
		}
		_ = tx.Where("local = ?", true).First(&localMorning).Error
		if ch.MorningID != "" {
			_ = tx.Where("id = ?", ch.MorningID).First(&originMorning).Error
		}
		if hasChannel {
			if err := tx.Where("channel_id = ?", chID).Find(&contacts).Error; err != nil {
				return err
			}
			if err := tx.Where("channel_id = ?", chID).Find(&groups).Error; err != nil {
				return err
			}
			if err := tx.Where("channel_id = ?", chID).Order("group_id ASC, contact_id ASC").Find(&members).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("channel_id = ?", chID).Find(&identities).Error; err != nil {
			return err
		}
		prefix := "morning://channels/" + string(chID) + "/%"
		if err := tx.Where("identity_uri LIKE ?", prefix).Order("identity_uri ASC, label ASC").Find(&manualRows).Error; err != nil {
			return err
		}
		if err := tx.Where("identity_uri LIKE ?", prefix).Find(&supRows).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil || (!hasChannel && !hasTombstone) {
		return nil, hasChannel || hasTombstone, err
	}

	originName := cmp.Or(originMorning.Name, tomb.OriginMorningName)
	isRemote := localMorning.ID != "" && ch.MorningID != "" && ch.MorningID != localMorning.ID

	manualByURI := make(map[string][]string)
	for _, r := range manualRows {
		manualByURI[r.IdentityURI] = append(manualByURI[r.IdentityURI], r.Label)
	}
	supByURI := make(map[string]map[string]bool)
	for _, r := range supRows {
		set, ok := supByURI[r.IdentityURI]
		if !ok {
			set = make(map[string]bool)
			supByURI[r.IdentityURI] = set
		}
		set[r.Label] = true
	}

	idBySource := make(map[string]model.Identity, len(identities))
	for _, id := range identities {
		idBySource[id.SourceID] = id
	}
	contactByID := make(map[string]model.Contact, len(contacts))
	flaggedChannel := false
	for _, c := range contacts {
		contactByID[c.ID] = c
		if c.IsContact {
			flaggedChannel = true
		}
	}
	groupByID := make(map[string]model.Group, len(groups))
	for _, g := range groups {
		groupByID[g.ID] = g
	}
	groupMemberCount := make(map[string]int, len(groups))
	membersByContact := make(map[string][]model.GroupMember)
	for _, m := range members {
		groupMemberCount[m.GroupID]++
		if _, isContact := contactByID[m.ContactID]; isContact {
			continue
		}
		if _, isGroup := groupByID[m.ContactID]; isGroup {
			if idRow, hasID := idBySource[m.ContactID]; !hasID || idRow.Kind != model.IdentityKindContact {
				continue
			}
		}
		membersByContact[m.ContactID] = append(membersByContact[m.ContactID], m)
	}

	shard := &channelShard{
		channelID:         ch.ID,
		channelType:       ch.ChannelType,
		channelName:       ch.Name,
		channelDisplay:    ch.DisplayName,
		originMorningID:   ch.MorningID,
		originMorningName: originName,
		remote:            isRemote,
		tombstoneOnly:     !hasChannel && hasTombstone,
		tombstoneReason:   tomb.ArchiveReason,
		flaggedChannel:    flaggedChannel,
		entries:           make([]*accountEntry, 0, len(contacts)+len(groups)+len(membersByContact)),
		bySource:          make(map[string]int, len(contacts)+len(groups)+len(membersByContact)),
	}

	seenSource := make(map[string]bool, len(contacts)+len(groups)+len(membersByContact)+len(identities))
	appendEntry := func(e *accountEntry) {
		if seenSource[e.sourceID] {
			return
		}
		seenSource[e.sourceID] = true
		shard.bySource[e.sourceID] = len(shard.entries)
		shard.entries = append(shard.entries, e)
	}

	for _, idRow := range identities {
		idCopy := idRow
		in := accountProjectionInput{
			ChannelID:        ch.ID,
			Channel:          ch,
			HasChannel:       true,
			FlaggedChannel:   flaggedChannel,
			RequestedURI:     idCopy.IdentityURI,
			RequestedKind:    idCopy.Kind,
			SourceID:         idCopy.SourceID,
			Identity:         &idCopy,
			ManualLabels:     manualByURI[idCopy.IdentityURI],
			SuppressedLabels: supByURI[idCopy.IdentityURI],
		}
		if idCopy.Kind == model.IdentityKindGroup {
			if g, ok := groupByID[idCopy.SourceID]; ok {
				gCopy := g
				in.Group = &gCopy
				in.GroupMemberCount = groupMemberCount[g.ID]
			}
		} else {
			if c, ok := contactByID[idCopy.SourceID]; ok {
				cCopy := c
				in.Contact = &cCopy
			} else if mList := membersByContact[idCopy.SourceID]; len(mList) > 0 {
				in.GroupMembers = mList
			}
		}
		if e := buildDirectoryAccountEntry(in); e != nil {
			appendEntry(e)
		}
	}
	for _, c := range contacts {
		if seenSource[c.ID] {
			continue
		}
		cCopy := c
		effURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, c.ID)
		if e := buildDirectoryAccountEntry(accountProjectionInput{
			ChannelID:        ch.ID,
			Channel:          ch,
			HasChannel:       true,
			FlaggedChannel:   flaggedChannel,
			RequestedURI:     effURI,
			RequestedKind:    model.IdentityKindContact,
			SourceID:         c.ID,
			Contact:          &cCopy,
			ManualLabels:     manualByURI[effURI],
			SuppressedLabels: supByURI[effURI],
		}); e != nil {
			appendEntry(e)
		}
	}
	for _, g := range groups {
		if seenSource[g.ID] {
			continue
		}
		gCopy := g
		effURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, g.ID)
		if e := buildDirectoryAccountEntry(accountProjectionInput{
			ChannelID:        ch.ID,
			Channel:          ch,
			HasChannel:       true,
			FlaggedChannel:   flaggedChannel,
			RequestedURI:     effURI,
			RequestedKind:    model.IdentityKindGroup,
			SourceID:         g.ID,
			Group:            &gCopy,
			GroupMemberCount: groupMemberCount[g.ID],
			ManualLabels:     manualByURI[effURI],
			SuppressedLabels: supByURI[effURI],
		}); e != nil {
			appendEntry(e)
		}
	}
	for contactID, mList := range membersByContact {
		if seenSource[contactID] {
			continue
		}
		effURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, contactID)
		if e := buildDirectoryAccountEntry(accountProjectionInput{
			ChannelID:        ch.ID,
			Channel:          ch,
			HasChannel:       true,
			FlaggedChannel:   flaggedChannel,
			RequestedURI:     effURI,
			RequestedKind:    model.IdentityKindContact,
			SourceID:         contactID,
			GroupMembers:     mList,
			ManualLabels:     manualByURI[effURI],
			SuppressedLabels: supByURI[effURI],
		}); e != nil {
			appendEntry(e)
		}
	}
	manualURIs := make([]string, 0, len(manualByURI))
	for u := range manualByURI {
		manualURIs = append(manualURIs, u)
	}
	slices.Sort(manualURIs)
	for _, u := range manualURIs {
		ref, err := uri.ParseIdentityURI(u)
		if err != nil || base.ChannelID(ref.ChannelID) != ch.ID || seenSource[ref.SourceID] {
			continue
		}
		if e := buildDirectoryAccountEntry(accountProjectionInput{
			ChannelID:        ch.ID,
			Channel:          ch,
			HasChannel:       true,
			FlaggedChannel:   flaggedChannel,
			RequestedURI:     u,
			RequestedKind:    ref.Kind,
			SourceID:         ref.SourceID,
			ManualLabels:     manualByURI[u],
			SuppressedLabels: supByURI[u],
		}); e != nil {
			appendEntry(e)
		}
	}

	return shard, true, nil
}

func (idx *directoryIndex) loadEntriesForSources(ctx context.Context, shard *channelShard, sourceIDs []string) (map[string]*accountEntry, error) {
	ch := model.Channel{
		ID:          shard.channelID,
		ChannelType: shard.channelType,
		Name:        shard.channelName,
		DisplayName: shard.channelDisplay,
	}
	var contacts []model.Contact
	var groups []model.Group
	var members []model.GroupMember
	var identities []model.Identity
	var manualRows []model.IdentityLabel
	var supRows []model.IdentityLabelSuppression
	groupMemberCount := make(map[string]int)

	err := idx.store.readSnapshot(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("channel_id = ? AND id IN ?", ch.ID, sourceIDs).Find(&contacts).Error; err != nil {
			return err
		}
		if err := tx.Where("channel_id = ? AND id IN ?", ch.ID, sourceIDs).Find(&groups).Error; err != nil {
			return err
		}
		if len(groups) > 0 {
			groupIDs := make([]string, len(groups))
			for i, g := range groups {
				groupIDs[i] = g.ID
			}
			var cntRows []struct {
				GroupID string `gorm:"column:group_id"`
				Cnt     int64  `gorm:"column:cnt"`
			}
			if err := tx.Model(&model.GroupMember{}).
				Select("group_id, COUNT(*) AS cnt").
				Where("channel_id = ? AND group_id IN ?", ch.ID, groupIDs).
				Group("group_id").
				Scan(&cntRows).Error; err != nil {
				return err
			}
			for _, cr := range cntRows {
				groupMemberCount[cr.GroupID] = int(cr.Cnt)
			}
		}
		if err := tx.Where("channel_id = ? AND contact_id IN ?", ch.ID, sourceIDs).Order("group_id ASC").Find(&members).Error; err != nil {
			return err
		}
		if err := tx.Where("channel_id = ? AND source_id IN ?", ch.ID, sourceIDs).Find(&identities).Error; err != nil {
			return err
		}
		candidateURIs := make([]string, 0, len(sourceIDs)*2+len(identities))
		for _, srcID := range sourceIDs {
			candidateURIs = append(candidateURIs,
				uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, srcID),
				uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, srcID),
			)
		}
		for _, id := range identities {
			candidateURIs = append(candidateURIs, id.IdentityURI)
		}
		if err := tx.Where("identity_uri IN ?", candidateURIs).Order("identity_uri ASC, label ASC").Find(&manualRows).Error; err != nil {
			return err
		}
		if err := tx.Where("identity_uri IN ?", candidateURIs).Find(&supRows).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	manualByURI := make(map[string][]string)
	for _, r := range manualRows {
		manualByURI[r.IdentityURI] = append(manualByURI[r.IdentityURI], r.Label)
	}
	supByURI := make(map[string]map[string]bool)
	for _, r := range supRows {
		set, ok := supByURI[r.IdentityURI]
		if !ok {
			set = make(map[string]bool)
			supByURI[r.IdentityURI] = set
		}
		set[r.Label] = true
	}
	contactByID := make(map[string]model.Contact, len(contacts))
	for _, c := range contacts {
		contactByID[c.ID] = c
	}
	groupByID := make(map[string]model.Group, len(groups))
	for _, g := range groups {
		groupByID[g.ID] = g
	}
	membersByContact := make(map[string][]model.GroupMember)
	for _, m := range members {
		membersByContact[m.ContactID] = append(membersByContact[m.ContactID], m)
	}
	idBySource := make(map[string]model.Identity, len(identities))
	for _, id := range identities {
		idBySource[id.SourceID] = id
	}

	out := make(map[string]*accountEntry, len(sourceIDs))
	for _, srcID := range sourceIDs {
		var idPtr *model.Identity
		if idRow, ok := idBySource[srcID]; ok {
			idCopy := idRow
			idPtr = &idCopy
		}
		if idPtr != nil {
			in := accountProjectionInput{
				ChannelID:        ch.ID,
				Channel:          ch,
				HasChannel:       true,
				FlaggedChannel:   shard.flaggedChannel,
				RequestedURI:     idPtr.IdentityURI,
				RequestedKind:    idPtr.Kind,
				SourceID:         srcID,
				Identity:         idPtr,
				ManualLabels:     manualByURI[idPtr.IdentityURI],
				SuppressedLabels: supByURI[idPtr.IdentityURI],
			}
			if idPtr.Kind == model.IdentityKindGroup {
				if g, ok := groupByID[srcID]; ok {
					gCopy := g
					in.Group = &gCopy
					in.GroupMemberCount = groupMemberCount[g.ID]
				}
			} else if c, ok := contactByID[srcID]; ok {
				cCopy := c
				in.Contact = &cCopy
			} else if mList := membersByContact[srcID]; len(mList) > 0 {
				in.GroupMembers = mList
			}
			if e := buildDirectoryAccountEntry(in); e != nil {
				out[srcID] = e
			}
			continue
		}
		if c, ok := contactByID[srcID]; ok {
			cCopy := c
			effURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, srcID)
			if e := buildDirectoryAccountEntry(accountProjectionInput{
				ChannelID:        ch.ID,
				Channel:          ch,
				HasChannel:       true,
				FlaggedChannel:   shard.flaggedChannel,
				RequestedURI:     effURI,
				RequestedKind:    model.IdentityKindContact,
				SourceID:         srcID,
				Contact:          &cCopy,
				ManualLabels:     manualByURI[effURI],
				SuppressedLabels: supByURI[effURI],
			}); e != nil {
				out[srcID] = e
			}
		} else if g, ok := groupByID[srcID]; ok {
			gCopy := g
			effURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, srcID)
			if e := buildDirectoryAccountEntry(accountProjectionInput{
				ChannelID:        ch.ID,
				Channel:          ch,
				HasChannel:       true,
				FlaggedChannel:   shard.flaggedChannel,
				RequestedURI:     effURI,
				RequestedKind:    model.IdentityKindGroup,
				SourceID:         srcID,
				Group:            &gCopy,
				GroupMemberCount: groupMemberCount[g.ID],
				ManualLabels:     manualByURI[effURI],
				SuppressedLabels: supByURI[effURI],
			}); e != nil {
				out[srcID] = e
			}
		} else if mList := membersByContact[srcID]; len(mList) > 0 {
			effURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, srcID)
			if e := buildDirectoryAccountEntry(accountProjectionInput{
				ChannelID:        ch.ID,
				Channel:          ch,
				HasChannel:       true,
				FlaggedChannel:   shard.flaggedChannel,
				RequestedURI:     effURI,
				RequestedKind:    model.IdentityKindContact,
				SourceID:         srcID,
				GroupMembers:     mList,
				ManualLabels:     manualByURI[effURI],
				SuppressedLabels: supByURI[effURI],
			}); e != nil {
				out[srcID] = e
			}
		} else {
			contactU := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, srcID)
			groupU := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, srcID)
			if e := buildDirectoryAccountEntry(accountProjectionInput{
				ChannelID:        ch.ID,
				Channel:          ch,
				HasChannel:       true,
				FlaggedChannel:   shard.flaggedChannel,
				RequestedURI:     contactU,
				RequestedKind:    model.IdentityKindContact,
				SourceID:         srcID,
				ManualLabels:     manualByURI[contactU],
				SuppressedLabels: supByURI[contactU],
			}); e != nil {
				out[srcID] = e
			} else if e := buildDirectoryAccountEntry(accountProjectionInput{
				ChannelID:        ch.ID,
				Channel:          ch,
				HasChannel:       true,
				FlaggedChannel:   shard.flaggedChannel,
				RequestedURI:     groupU,
				RequestedKind:    model.IdentityKindGroup,
				SourceID:         srcID,
				ManualLabels:     manualByURI[groupU],
				SuppressedLabels: supByURI[groupU],
			}); e != nil {
				out[srcID] = e
			}
		}
	}
	return out, nil
}

func buildDirectoryAccountEntry(in accountProjectionInput) *accountEntry {
	p := projectAccount(in)
	if p.Orphaned && !p.HasIdentity && len(p.EffectiveLabels) == 0 {
		return nil
	}

	var fields []pinyin.NamedField
	var aliases []memberAlias

	switch {
	case p.IsFromContact:
		fields = make([]pinyin.NamedField, 0, 10)
		addField := func(fieldName, val string, maxRunes int, withPinyin bool) {
			val = strings.TrimSpace(val)
			if val == "" {
				return
			}
			var key pinyin.Key
			if withPinyin {
				key = pinyin.Tokens(val, maxRunes)
			}
			fields = append(fields, pinyin.NamedField{Name: fieldName, Value: val, Key: key})
		}
		addField("displayName", p.Name, 64, true)
		if p.Remark != "" && p.Remark != p.Name {
			addField("remark", p.Remark, 64, true)
		}
		if p.RawName != "" && p.RawName != p.Name {
			addField("name", p.RawName, 64, true)
		}
		addField("alias", p.Alias, 128, false)
		if p.SourceID != "" && p.SourceID != p.Alias && p.SourceID != p.Name {
			addField("sourceID", p.SourceID, 128, false)
		}
		for _, phone := range p.Phones {
			addField("phone", phone, 64, false)
		}
		for _, em := range p.Emails {
			addField("email", em, 128, false)
		}
		addField("company", p.Company, 64, true)
		addField("department", p.Department, 48, true)
		addField("job", p.Job, 48, true)
		addField("enterpriseName", p.EnterpriseName, 48, true)
		addField("signature", p.Signature, 128, false)
		for _, l := range p.EffectiveLabels {
			addField("label", l, 64, true)
		}

	case p.Kind == model.IdentityKindGroup && !p.Orphaned:
		fields = make([]pinyin.NamedField, 0, 5)
		addField := func(fieldName, val string, maxRunes int) {
			val = strings.TrimSpace(val)
			if val == "" {
				return
			}
			fields = append(fields, pinyin.NamedField{Name: fieldName, Value: val, Key: pinyin.Tokens(val, maxRunes)})
		}
		addField("displayName", p.Name, 80)
		if p.Remark != "" && p.Remark != p.Name {
			addField("remark", p.Remark, 64)
		}
		if p.RawName != "" && p.RawName != p.Name {
			addField("name", p.RawName, 80)
		}
		if p.SourceID != "" && p.SourceID != p.Name {
			fields = append(fields, pinyin.NamedField{Name: "sourceID", Value: p.SourceID})
		}
		for _, l := range p.EffectiveLabels {
			addField("label", l, 64)
		}

	case p.IsGroupMember:
		aliases = make([]memberAlias, 0, len(in.GroupMembers))
		seenAlias := make(map[string]bool)
		for _, m := range in.GroupMembers {
			key := m.DisplayName + "\x00" + m.Remark + "\x00" + m.Name + "\x00" + m.NickName
			if seenAlias[key] {
				continue
			}
			seenAlias[key] = true
			var af []pinyin.NamedField
			for _, pair := range [][2]string{
				{"groupAlias", m.DisplayName},
				{"groupAlias", m.Remark},
				{"groupAlias", m.Name},
				{"groupAlias", m.NickName},
			} {
				val := strings.TrimSpace(pair[1])
				if val == "" {
					continue
				}
				af = append(af, pinyin.NamedField{Name: pair[0], Value: val, Key: pinyin.Tokens(val, 64)})
			}
			if len(af) > 0 {
				aliases = append(aliases, memberAlias{
					displayName: m.DisplayName,
					remark:      m.Remark,
					name:        m.Name,
					nickName:    m.NickName,
					fields:      af,
				})
			}
		}
		fields = make([]pinyin.NamedField, 0, 4+len(p.EffectiveLabels))
		fields = append(fields, pinyin.NamedField{Name: "displayName", Value: p.Name, Key: pinyin.Tokens(p.Name, 64)})
		if p.Remark != "" && p.Remark != p.Name {
			fields = append(fields, pinyin.NamedField{Name: "remark", Value: p.Remark, Key: pinyin.Tokens(p.Remark, 64)})
		}
		if p.SourceID != "" && p.SourceID != p.Name {
			fields = append(fields, pinyin.NamedField{Name: "sourceID", Value: p.SourceID})
		}
		for _, l := range p.EffectiveLabels {
			fields = append(fields, pinyin.NamedField{Name: "label", Value: l, Key: pinyin.Tokens(l, 64)})
		}

	case p.HasIdentity:
		fields = make([]pinyin.NamedField, 0, 3+len(p.EffectiveLabels))
		if p.LastName != "" {
			fields = append(fields, pinyin.NamedField{Name: "displayName", Value: p.LastName, Key: pinyin.Tokens(p.LastName, 64)})
		}
		if p.ProfileOverrides != nil && p.ProfileOverrides.Remark != "" && p.ProfileOverrides.Remark != p.LastName {
			fields = append(fields, pinyin.NamedField{Name: "remark", Value: p.ProfileOverrides.Remark, Key: pinyin.Tokens(p.ProfileOverrides.Remark, 64)})
		}
		fields = append(fields, pinyin.NamedField{Name: "sourceID", Value: p.SourceID})
		for _, l := range p.EffectiveLabels {
			fields = append(fields, pinyin.NamedField{Name: "label", Value: l, Key: pinyin.Tokens(l, 64)})
		}

	default:
		fields = make([]pinyin.NamedField, 0, 1+len(p.EffectiveLabels))
		fields = append(fields, pinyin.NamedField{Name: "sourceID", Value: p.SourceID})
		for _, l := range p.EffectiveLabels {
			fields = append(fields, pinyin.NamedField{Name: "label", Value: l, Key: pinyin.Tokens(l, 64)})
		}
	}

	e := &accountEntry{
		identityURI:      p.IdentityURI,
		channelID:        p.ChannelID,
		channelType:      p.ChannelType,
		kind:             p.Kind,
		sourceID:         p.SourceID,
		name:             p.Name,
		sortName:         p.SortName,
		nickName:         p.NickName,
		remark:           p.Remark,
		rawName:          p.RawName,
		avatarURL:        p.AvatarURL,
		summary:          p.Summary,
		country:          p.Country,
		province:         p.Province,
		city:             p.City,
		signature:        p.Signature,
		memberCount:      p.MemberCount,
		announcement:     p.Announcement,
		alias:            p.Alias,
		enterprise:       p.EnterpriseName,
		company:          p.Company,
		department:       p.Department,
		job:              p.Job,
		phones:           slices.Clone(p.Phones),
		emails:           slices.Clone(p.Emails),
		searchFields:     fields,
		groupAliases:     aliases,
		manualLabels:     p.ManualLabels,
		channelLabels:    p.ChannelLabels,
		suppressedLabels: p.SuppressedLabels,
		effectiveLabels:  p.EffectiveLabels,
		effectiveSet:     sliceToSet(p.EffectiveLabels),
		note:             p.Note,
		noteUpdatedAt:    p.NoteUpdatedAt,
		pinnedAt:         p.PinnedAt,
		lastDirectAt:     p.LastDirectAt,
		lastGroupMsgAt:   p.LastGroupMsgAt,
		refCount:         p.RefCount,
		hasOverrides:     p.ProfileOverrides != nil && !p.ProfileOverrides.Empty(),
		isContact:        p.IsContact,
		isFromContact:    p.IsFromContact,
		isGroupMember:    p.IsGroupMember,
		orphaned:         p.Orphaned,
		noteOnlyOrphan:   p.Orphaned && !p.ViewerAgnosticNonNote,
	}
	if p.Note != "" {
		e.noteField = pinyin.NamedField{Name: "note", Value: p.Note}
	}
	return e
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.UTC()
	return &v
}

func cloneBoolMap(m map[string]bool) map[string]bool {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]bool, len(m))
	maps.Copy(out, m)
	return out
}

func sliceToSet(in []string) map[string]struct{} {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(in))
	for _, s := range in {
		out[s] = struct{}{}
	}
	return out
}

func identityNotePreview(note string) string {
	trimmed := strings.TrimSpace(note)
	if trimmed == "" {
		return ""
	}
	if idx := strings.IndexAny(trimmed, "\r\n"); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	runes := []rune(trimmed)
	if len(runes) > maxIdentityNotePreviewRunes {
		return string(runes[:maxIdentityNotePreviewRunes]) + "…"
	}
	return trimmed
}
