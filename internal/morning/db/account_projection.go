package db

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
)

// identityRowHasViewerAgnosticNonNoteFacts reports whether an identity row carries any
// viewer-agnostic non-note fact (ignoring viewer-scoped cross-channel Person links).
// Safe to bake into viewer-agnostic per-channel directory snapshots.
func identityRowHasViewerAgnosticNonNoteFacts(row model.Identity, hasLive bool, overrides *model.ProfileOverrides, manualLabels []string, suppressed map[string]bool) bool {
	if hasLive {
		return true
	}
	return row.RefCount > 0 ||
		(row.LastDirectSessionAt != nil && !row.LastDirectSessionAt.IsZero()) ||
		(row.LastGroupMsgAt != nil && !row.LastGroupMsgAt.IsZero()) ||
		(row.PinnedAt != nil && !row.PinnedAt.IsZero()) ||
		len(manualLabels) > 0 ||
		len(suppressed) > 0 ||
		(overrides != nil && !overrides.Empty())
}

// identityRowHasVisibleNonNoteFacts adds viewer-scoped cross-channel Person link visibility
// on top of viewer-agnostic facts. Must NEVER be baked into per-channel directory snapshots.
func identityRowHasVisibleNonNoteFacts(row model.Identity, hasLive bool, overrides *model.ProfileOverrides, manualLabels []string, suppressed map[string]bool, linkedPerson bool) bool {
	return linkedPerson || identityRowHasViewerAgnosticNonNoteFacts(row, hasLive, overrides, manualLabels, suppressed)
}

type accountProjectionInput struct {
	ChannelID         base.ChannelID
	Channel           model.Channel
	HasChannel        bool
	ChannelRemote     bool
	OriginMorningName string
	TombstoneReason   string
	FlaggedChannel    bool
	RequestedURI      string
	RequestedKind     string
	SourceID          string
	Identity          *model.Identity // nil if no persisted row or hidden from viewer
	Contact           *model.Contact
	Group             *model.Group
	GroupMembers      []model.GroupMember // ordered by group_id ASC
	GroupMemberCount  int
	ManualLabels      []string
	SuppressedLabels  map[string]bool
}

type accountProjection struct {
	IdentityURI string
	ChannelID   base.ChannelID
	ChannelType string
	ChannelName string
	HasChannel  bool
	Kind        string
	SourceID    string

	// Effective display & profile fields (with ProfileOverrides applied).
	Name              string
	SortName          string
	NickName          string
	Remark            string
	RawName           string // raw Contact.Name or Group.Name
	LastName          string // raw Identity.LastName (for orphan directory search)
	AvatarURL         string
	Summary           string
	Gender            string
	Phones            []string
	Emails            []string
	Company           string
	Department        string
	Job               string
	Country           string
	Province          string
	City              string
	Signature         string
	RemarkDescription string
	Alias             string
	EnterpriseName    string
	MemberCount       int
	Announcement      string

	// Raw source values prior to ProfileOverrides (for IdentityAccountProfile).
	SourceValues model.ProfileSourceValues

	// Labels (separate sources + derived sorted effective labels).
	ManualLabels     []string
	ChannelLabels    []string
	SuppressedLabels map[string]bool
	EffectiveLabels  []string

	// Observation & activity metadata (when Identity is present and visible).
	HasIdentity      bool
	Note             string
	NoteSource       string
	NoteUpdatedAt    *time.Time
	Pinned           bool
	PinnedAt         *time.Time
	LastDirectAt     *time.Time
	LastGroupMsgAt   *time.Time
	LastActivityAt   *time.Time
	RefCount         int64
	FirstSeen        *time.Time
	UpdatedAt        *time.Time
	ProfileOverrides *model.ProfileOverrides

	// Classification flags.
	IsContact             bool
	IsFromContact         bool
	IsGroupMember         bool
	IsFriend              bool
	Orphaned              bool
	ArchiveReason         string
	ChannelRemote         bool
	OriginMorningName     string
	ViewerAgnosticNonNote bool
}

// projectAccount is the single pure in-memory account projector used across directory shards,
// IdentityDetails, IdentityAccountProfile, and PersonAccountView. It issues zero DB queries.
func projectAccount(in accountProjectionInput) accountProjection {
	chID := in.ChannelID
	if chID == "" {
		chID = in.Channel.ID
	}
	effKind := in.RequestedKind
	effURI := in.RequestedURI
	var overrides *model.ProfileOverrides
	if in.Identity != nil {
		effKind = in.Identity.Kind
		effURI = in.Identity.IdentityURI
		overrides = model.DecodeProfileOverrides(in.Identity.ProfileOverrides)
	}
	if effURI == "" {
		effURI = uri.FormatIdentityURI(string(chID), effKind, in.SourceID)
	}

	p := accountProjection{
		IdentityURI:       effURI,
		ChannelID:         chID,
		ChannelType:       in.Channel.ChannelType,
		ChannelName:       cmp.Or(in.Channel.DisplayName, in.Channel.Name, string(in.Channel.ID)),
		HasChannel:        in.HasChannel,
		ChannelRemote:     in.ChannelRemote,
		OriginMorningName: in.OriginMorningName,
		Kind:              effKind,
		SourceID:          in.SourceID,
		ProfileOverrides:  overrides,
	}

	var idLastName, idLastAvatar string
	if in.Identity != nil {
		idLastName = in.Identity.LastName
		idLastAvatar = in.Identity.LastAvatar
		p.HasIdentity = true
		p.LastName = idLastName
		p.Note = in.Identity.Note
		p.NoteSource = in.Identity.NoteSource
		p.NoteUpdatedAt = cloneTimePtr(in.Identity.NoteUpdatedAt)
		p.Pinned = in.Identity.PinnedAt != nil && !in.Identity.PinnedAt.IsZero()
		p.PinnedAt = cloneTimePtr(in.Identity.PinnedAt)
		p.LastDirectAt = cloneTimePtr(in.Identity.LastDirectSessionAt)
		p.LastGroupMsgAt = cloneTimePtr(in.Identity.LastGroupMsgAt)
		p.LastActivityAt = maxTimePtr(in.Identity.LastDirectSessionAt, in.Identity.LastGroupMsgAt)
		p.RefCount = in.Identity.RefCount
		fs := in.Identity.FirstSeen
		ua := in.Identity.UpdatedAt
		p.FirstSeen = &fs
		p.UpdatedAt = &ua
	}

	hasLive := false
	var rawChanLabels []string

	if effKind == model.IdentityKindGroup {
		if in.Group != nil {
			hasLive = true
			g := *in.Group
			p.SourceValues = model.ProfileSourceValues{Remark: g.Remark}
			p.Remark = g.Remark
			p.RawName = g.Name
			applyOverridesToProjection(&p, overrides)
			p.Name = cmp.Or(pickDisplayName(g.DisplayName, p.Remark, g.Name, idLastName), g.ID)
			p.SortName = cmp.Or(pickDisplayName(g.SortName, g.DisplayName, p.Remark, g.Name, idLastName), g.ID)
			if overrides != nil && overrides.Remark != "" {
				p.Name = overrides.Remark
				p.SortName = overrides.Remark
			}
			p.AvatarURL = cmp.Or(g.AvatarURL, idLastAvatar)
			p.Announcement = identitySummary(true, "", "", "", p.Remark, g.Name, g.Announcement)
			p.Summary = p.Announcement
			p.MemberCount = in.GroupMemberCount
		} else {
			p.Orphaned = true
			applyOverridesToProjection(&p, overrides)
			p.Name = cmp.Or(p.Remark, idLastName, in.SourceID)
			p.SortName = p.Name
			p.AvatarURL = idLastAvatar
		}
	} else {
		if in.Contact != nil {
			hasLive = true
			c := *in.Contact
			p.IsFromContact = true
			p.IsContact = c.IsContact
			if in.FlaggedChannel {
				p.IsFriend = c.IsContact
			} else {
				p.IsFriend = true
			}
			rawChanLabels = c.Labels

			var pf model.ContactPayloadFields
			if !c.Payload.IsSQLNull() {
				pf = model.ExtractContactPayloadFields(c.Payload.Bytes())
			}
			p.SourceValues = model.ProfileSourceValues{
				Remark:            c.Remark,
				Gender:            pf.Gender,
				Phones:            []string(c.Phones),
				Emails:            []string(c.Emails),
				Company:           c.Company,
				Department:        c.Department,
				Job:               c.Job,
				Country:           c.Country,
				Province:          c.Province,
				City:              c.City,
				Signature:         c.Signature,
				RemarkDescription: pf.RemarkDescription,
			}
			p.NickName = c.Name
			p.RawName = c.Name
			p.Remark = c.Remark
			p.Gender = pf.Gender
			p.Phones = []string(c.Phones)
			p.Emails = []string(c.Emails)
			p.Company = c.Company
			p.Department = c.Department
			p.Job = c.Job
			p.Country = c.Country
			p.Province = c.Province
			p.City = c.City
			p.Signature = c.Signature
			p.RemarkDescription = pf.RemarkDescription
			p.Alias = pf.Alias
			p.EnterpriseName = pf.EnterpriseName
			p.AvatarURL = cmp.Or(c.AvatarURL, idLastAvatar)

			applyOverridesToProjection(&p, overrides)
			p.Name = cmp.Or(pickDisplayName(c.DisplayName, p.Remark, c.Name, idLastName), c.ID)
			p.SortName = cmp.Or(pickDisplayName(c.SortName, c.DisplayName, p.Remark, c.Name, idLastName), c.ID)
			if overrides != nil && overrides.Remark != "" {
				p.Name = overrides.Remark
				p.SortName = overrides.Remark
			}
			p.Summary = identitySummary(false, p.Company, p.Department, p.Job, p.Remark, c.Name, "")
		} else if len(in.GroupMembers) > 0 {
			hasLive = true
			p.IsGroupMember = true
			var repName, repSortName, repRemark, repNickName string
			for _, m := range in.GroupMembers {
				if repName == "" {
					repName = pickDisplayName(m.DisplayName, m.Remark, m.Name, m.NickName)
				}
				if repSortName == "" {
					repSortName = pickDisplayName(m.SortName, m.DisplayName, m.Remark, m.Name, m.NickName)
				}
				if repRemark == "" && strings.TrimSpace(m.Remark) != "" {
					repRemark = m.Remark
				}
				if repNickName == "" {
					repNickName = pickDisplayName(m.NickName, m.Name)
				}
			}
			p.SourceValues = model.ProfileSourceValues{Remark: repRemark}
			p.Remark = repRemark
			p.NickName = repNickName
			applyOverridesToProjection(&p, overrides)
			p.Name = repName
			p.SortName = repSortName
			if overrides != nil && overrides.Remark != "" {
				p.Name = overrides.Remark
				p.SortName = overrides.Remark
			}
			if p.Name == "" {
				p.Name = cmp.Or(idLastName, in.SourceID)
			}
			if p.SortName == "" {
				p.SortName = p.Name
			}
			p.AvatarURL = idLastAvatar
		} else {
			p.Orphaned = true
			applyOverridesToProjection(&p, overrides)
			p.Name = cmp.Or(p.Remark, idLastName, in.SourceID)
			p.SortName = p.Name
			p.AvatarURL = idLastAvatar
		}
	}

	p.ManualLabels = slices.Clone(in.ManualLabels)
	p.ChannelLabels = model.CleanChannelLabels(rawChanLabels)
	p.SuppressedLabels = cloneBoolMap(in.SuppressedLabels)
	p.EffectiveLabels = model.ComputeEffectiveLabels(in.ManualLabels, rawChanLabels, in.SuppressedLabels)

	if in.Identity != nil {
		p.ViewerAgnosticNonNote = identityRowHasViewerAgnosticNonNoteFacts(*in.Identity, hasLive, overrides, in.ManualLabels, in.SuppressedLabels)
	} else {
		p.ViewerAgnosticNonNote = hasLive || len(p.EffectiveLabels) > 0
	}
	if p.Orphaned {
		p.ArchiveReason = cmp.Or(in.TombstoneReason, model.ArchiveReasonSourceMissing)
	}
	return p
}

func applyOverridesToProjection(p *accountProjection, o *model.ProfileOverrides) {
	if o == nil {
		return
	}
	if o.Remark != "" {
		p.Remark = o.Remark
	}
	if o.Gender != "" {
		p.Gender = o.Gender
	}
	if len(o.Phones) > 0 {
		p.Phones = o.Phones
	}
	if len(o.Emails) > 0 {
		p.Emails = o.Emails
	}
	if o.Company != "" {
		p.Company = o.Company
	}
	if o.Department != "" {
		p.Department = o.Department
	}
	if o.Job != "" {
		p.Job = o.Job
	}
	if o.Country != "" {
		p.Country = o.Country
	}
	if o.Province != "" {
		p.Province = o.Province
	}
	if o.City != "" {
		p.City = o.City
	}
	if o.Signature != "" {
		p.Signature = o.Signature
	}
	if o.RemarkDescription != "" {
		p.RemarkDescription = o.RemarkDescription
	}
}

func (p accountProjection) toIdentityDetails() model.IdentityDetails {
	return model.IdentityDetails{
		IdentityURI:       p.IdentityURI,
		ChannelID:         p.ChannelID,
		ChannelName:       p.ChannelName,
		Kind:              p.Kind,
		SourceID:          p.SourceID,
		Name:              p.Name,
		AvatarURL:         p.AvatarURL,
		Summary:           p.Summary,
		Note:              p.Note,
		NoteSource:        p.NoteSource,
		NoteUpdatedAt:     p.NoteUpdatedAt,
		Pinned:            p.Pinned,
		PinnedAt:          p.PinnedAt,
		ProfileOverrides:  p.ProfileOverrides,
		Labels:            p.EffectiveLabels,
		RefCount:          p.RefCount,
		LastActivityAt:    p.LastActivityAt,
		Orphaned:          p.Orphaned,
		ArchiveReason:     p.ArchiveReason,
		ChannelRemote:     p.ChannelRemote,
		OriginMorningName: p.OriginMorningName,
		FirstSeen:         p.FirstSeen,
		UpdatedAt:         p.UpdatedAt,
	}
}

func (p accountProjection) toAccountProfile() model.IdentityAccountProfile {
	sv := p.SourceValues
	sv.Phones = slices.Clone(sv.Phones)
	sv.Emails = slices.Clone(sv.Emails)
	return model.IdentityAccountProfile{
		IdentityURI:       p.IdentityURI,
		ChannelID:         p.ChannelID,
		ChannelType:       p.ChannelType,
		ChannelName:       p.ChannelName,
		Kind:              p.Kind,
		SourceID:          p.SourceID,
		Name:              p.Name,
		NickName:          p.NickName,
		Remark:            p.Remark,
		AvatarURL:         p.AvatarURL,
		Gender:            p.Gender,
		Phones:            slices.Clone(p.Phones),
		Emails:            slices.Clone(p.Emails),
		Company:           p.Company,
		Department:        p.Department,
		Job:               p.Job,
		Country:           p.Country,
		Province:          p.Province,
		City:              p.City,
		Signature:         p.Signature,
		RemarkDescription: p.RemarkDescription,
		Alias:             p.Alias,
		EnterpriseName:    p.EnterpriseName,
		Labels:            p.EffectiveLabels,
		IsFriend:          p.IsFriend,
		Orphaned:          p.Orphaned,
		Pinned:            p.Pinned,
		PinnedAt:          p.PinnedAt,
		LastActivityAt:    p.LastActivityAt,
		RefCount:          p.RefCount,
		OverriddenFields:  p.ProfileOverrides.OverriddenFields(),
		SourceValues:      sv,
		ProfileOverrides:  p.ProfileOverrides,
	}
}

func (p accountProjection) toPersonAccountView(identityURI string, addedAt time.Time) model.PersonAccountView {
	var addedPtr *time.Time
	if !addedAt.IsZero() {
		t := addedAt
		addedPtr = &t
	}
	return model.PersonAccountView{
		IdentityURI: identityURI,
		ChannelID:   p.ChannelID,
		ChannelType: p.ChannelType,
		SourceID:    p.SourceID,
		Name:        cmp.Or(p.Name, p.SourceID),
		AvatarURL:   p.AvatarURL,
		AddedAt:     addedPtr,
	}
}

type accountProjectionKey struct {
	Canonical string
	ChannelID base.ChannelID
	Kind      string
	SourceID  string
}

type accountProjectionLoadOpts struct {
	IncludeNoteOnly     bool
	CanReadChannel      func(string) bool
	NeedChannels        bool
	NeedFlaggedChannels bool
}

// loadAccountProjectionsIn batch-loads and projects accounts for keys in a single DB pass
// with zero per-row N+1 queries and zero pre-check Count queries.
func loadAccountProjectionsIn(ctx context.Context, tx *gorm.DB, keys []accountProjectionKey, opts accountProjectionLoadOpts) ([]accountProjection, error) {
	if len(keys) == 0 {
		return nil, nil
	}

	chSet := make(map[base.ChannelID]bool)
	srcByCh := make(map[base.ChannelID][]string)
	seenChSrc := make(map[[2]string]bool, len(keys))
	for _, k := range keys {
		chSet[k.ChannelID] = true
		pair := [2]string{string(k.ChannelID), k.SourceID}
		if !seenChSrc[pair] {
			seenChSrc[pair] = true
			srcByCh[k.ChannelID] = append(srcByCh[k.ChannelID], k.SourceID)
		}
	}
	chList := make([]base.ChannelID, 0, len(chSet))
	for id := range chSet {
		chList = append(chList, id)
	}

	dbCtx := tx.WithContext(ctx)

	chMap := make(map[base.ChannelID]model.Channel, len(chList))
	tombMap := make(map[base.ChannelID]model.ChannelTombstone)
	morningNames := make(map[base.MorningID]string)
	var localMorningID base.MorningID
	if opts.NeedChannels {
		var channels []model.Channel
		for chunk := range slices.Chunk(chList, 500) {
			var batch []model.Channel
			if err := dbCtx.Where("id IN ?", chunk).Find(&batch).Error; err != nil {
				return nil, err
			}
			channels = append(channels, batch...)
		}
		for _, ch := range channels {
			chMap[ch.ID] = ch
		}
		var tombs []model.ChannelTombstone
		for chunk := range slices.Chunk(chList, 500) {
			var batch []model.ChannelTombstone
			if err := dbCtx.Where("channel_id IN ?", chunk).Find(&batch).Error; err != nil {
				return nil, err
			}
			tombs = append(tombs, batch...)
		}
		for _, t := range tombs {
			tombMap[t.ChannelID] = t
		}
		var mornings []model.Morning
		if err := dbCtx.Find(&mornings).Error; err == nil {
			for _, m := range mornings {
				morningNames[m.ID] = m.Name
				if m.Local {
					localMorningID = m.ID
				}
			}
		}
	}

	flaggedCh := make(map[base.ChannelID]bool, len(chList))
	if opts.NeedFlaggedChannels {
		for _, chID := range chList {
			var cnt int64
			if err := dbCtx.Model(&model.Contact{}).Where("channel_id = ? AND is_contact = ?", chID, true).Limit(1).Count(&cnt).Error; err != nil {
				return nil, err
			}
			flaggedCh[chID] = cnt > 0
		}
	}

	type chSrc struct {
		ch  base.ChannelID
		src string
	}
	contactMap := make(map[chSrc]model.Contact)
	groupMap := make(map[chSrc]model.Group)
	membersMap := make(map[chSrc][]model.GroupMember)
	idMap := make(map[chSrc]model.Identity)

	for chID, srcs := range srcByCh {
		for chunk := range slices.Chunk(srcs, 500) {
			var cBatch []model.Contact
			if err := dbCtx.Where("channel_id = ? AND id IN ?", chID, chunk).Find(&cBatch).Error; err != nil {
				return nil, err
			}
			for _, c := range cBatch {
				contactMap[chSrc{c.ChannelID, c.ID}] = c
			}

			var gBatch []model.Group
			if err := dbCtx.Where("channel_id = ? AND id IN ?", chID, chunk).Find(&gBatch).Error; err != nil {
				return nil, err
			}
			for _, g := range gBatch {
				groupMap[chSrc{g.ChannelID, g.ID}] = g
			}

			var mBatch []model.GroupMember
			if err := dbCtx.Where("channel_id = ? AND contact_id IN ?", chID, chunk).Order("group_id ASC").Find(&mBatch).Error; err != nil {
				return nil, err
			}
			for _, m := range mBatch {
				cs := chSrc{m.ChannelID, m.ContactID}
				membersMap[cs] = append(membersMap[cs], m)
			}

			var iBatch []model.Identity
			if err := dbCtx.Where("channel_id = ? AND source_id IN ?", chID, chunk).Find(&iBatch).Error; err != nil {
				return nil, err
			}
			for _, id := range iBatch {
				idMap[chSrc{id.ChannelID, id.SourceID}] = id
			}
		}
	}

	allURIs := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		allURIs = append(allURIs, k.Canonical)
		if idRow, ok := idMap[chSrc{k.ChannelID, k.SourceID}]; ok && idRow.IdentityURI != k.Canonical {
			allURIs = append(allURIs, idRow.IdentityURI)
		}
	}

	labelsByURI, err := listIdentityLabelsIn(ctx, tx, allURIs)
	if err != nil {
		return nil, err
	}
	supByURI, err := listIdentityLabelSuppressionsIn(ctx, tx, allURIs)
	if err != nil {
		return nil, err
	}
	var personLinked map[string]bool
	if !opts.IncludeNoteOnly && len(allURIs) > 0 {
		personLinked, err = visibleLinkedPersonURIsIn(ctx, tx, allURIs, opts.CanReadChannel)
		if err != nil {
			return nil, err
		}
	}

	out := make([]accountProjection, 0, len(keys))
	for _, k := range keys {
		cs := chSrc{k.ChannelID, k.SourceID}
		ch, hasCh := chMap[k.ChannelID]
		tomb, hasTomb := tombMap[k.ChannelID]
		if !hasCh && hasTomb {
			ch = model.Channel{
				ID:          tomb.ChannelID,
				MorningID:   tomb.OriginMorningID,
				ChannelType: tomb.ChannelType,
				Name:        tomb.Name,
				DisplayName: tomb.Name,
			}
			hasCh = true
		}
		isRemote := localMorningID != "" && ch.MorningID != "" && ch.MorningID != localMorningID
		originName := cmp.Or(morningNames[ch.MorningID], tomb.OriginMorningName)
		c, hasC := contactMap[cs]
		g, hasG := groupMap[cs]
		members := membersMap[cs]
		hasM := len(members) > 0

		var idPtr *model.Identity
		if idRow, hasID := idMap[cs]; hasID {
			visible := true
			if !opts.IncludeNoteOnly {
				hasLive := hasC || hasM
				if idRow.Kind == model.IdentityKindGroup {
					hasLive = hasG
				}
				overrides := model.DecodeProfileOverrides(idRow.ProfileOverrides)
				visible = identityRowHasVisibleNonNoteFacts(idRow, hasLive, overrides, labelsByURI[idRow.IdentityURI], supByURI[idRow.IdentityURI], personLinked[idRow.IdentityURI])
			}
			if visible {
				idCopy := idRow
				idPtr = &idCopy
			}
		}

		effURI := k.Canonical
		if idPtr != nil {
			effURI = idPtr.IdentityURI
		}
		manual := labelsByURI[effURI]
		if len(manual) == 0 && effURI != k.Canonical {
			manual = labelsByURI[k.Canonical]
		}
		sup := supByURI[effURI]
		if len(sup) == 0 && effURI != k.Canonical {
			sup = supByURI[k.Canonical]
		}

		var cPtr *model.Contact
		if hasC {
			cCopy := c
			cPtr = &cCopy
		}
		var gPtr *model.Group
		if hasG {
			gCopy := g
			gPtr = &gCopy
		}

		out = append(out, projectAccount(accountProjectionInput{
			ChannelID:         k.ChannelID,
			Channel:           ch,
			HasChannel:        hasCh,
			ChannelRemote:     isRemote,
			OriginMorningName: originName,
			TombstoneReason:   tomb.ArchiveReason,
			FlaggedChannel:    flaggedCh[k.ChannelID],
			RequestedURI:      k.Canonical,
			RequestedKind:     k.Kind,
			SourceID:          k.SourceID,
			Identity:          idPtr,
			Contact:           cPtr,
			Group:             gPtr,
			GroupMembers:      members,
			ManualLabels:      manual,
			SuppressedLabels:  sup,
		}))
	}
	return out, nil
}
