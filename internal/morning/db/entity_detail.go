package db

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/pinyin"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func extractGroupRichPayload(payload sqltype.JSON) (editor string, publishTime *time.Time) {
	if payload.IsSQLNull() {
		return "", nil
	}
	var raw struct {
		AnnouncementEditor      string `json:"announcementEditor"`
		AnnouncementPublishTime any    `json:"announcementPublishTime"`
	}
	if err := json.Unmarshal(payload.Bytes(), &raw); err != nil {
		return "", nil
	}
	editor = strings.TrimSpace(raw.AnnouncementEditor)
	switch v := raw.AnnouncementPublishTime.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(v)); err == nil && !t.IsZero() {
			u := t.UTC()
			publishTime = &u
		}
	case float64:
		if v > 0 {
			sec := int64(v)
			if sec > 1e12 {
				t := time.UnixMilli(sec).UTC()
				publishTime = &t
			} else {
				t := time.Unix(sec, 0).UTC()
				publishTime = &t
			}
		}
	}
	return editor, publishTime
}

func extractMemberRole(payload sqltype.JSON, ownerID, contactID string) string {
	if ownerID != "" && contactID == ownerID {
		return "owner"
	}
	if !payload.IsSQLNull() {
		var raw struct {
			Role    string `json:"role"`
			IsAdmin bool   `json:"isAdmin"`
			IsOwner bool   `json:"isOwner"`
		}
		if json.Unmarshal(payload.Bytes(), &raw) == nil {
			if raw.IsOwner || strings.EqualFold(raw.Role, "owner") {
				return "owner"
			}
			if raw.IsAdmin || strings.EqualFold(raw.Role, "admin") {
				return "admin"
			}
		}
	}
	return "member"
}

// GroupMemberViews reads group members purely read-only with pinyin/substring keyword search,
// friend/stranger filtering, resolved identityURI, avatarURL, isFriend, and role.
func (s *Store) GroupMemberViews(ctx context.Context, channelID, groupID, contactID, keyword, filter string, p model.Page) ([]model.GroupMemberView, int64, error) {
	limit, err := p.PageSize()
	if err != nil {
		return nil, 0, err
	}
	filter = strings.TrimSpace(filter)
	if filter != "" && filter != "all" && filter != "friend" && filter != "stranger" {
		return nil, 0, errors.ErrInvalidArgument.New("filter must be all, friend, or stranger")
	}
	if len(keyword) > 4096 {
		return nil, 0, errors.ErrInvalidArgument.New("keyword exceeds maximum length")
	}

	var group model.Group
	var members []model.GroupMember
	var contacts []model.Contact
	var identities []model.Identity
	var flaggedCount int64

	err = s.readSnapshot(ctx, func(tx *gorm.DB) error {
		_ = tx.Where("channel_id = ? AND id = ?", channelID, groupID).First(&group).Error
		q := tx.Where("channel_id = ? AND group_id = ?", channelID, groupID)
		if contactID != "" {
			q = q.Where("contact_id = ?", contactID)
		}
		if err := q.Order("sort_name ASC, contact_id ASC").Find(&members).Error; err != nil {
			return err
		}
		if len(members) == 0 {
			return nil
		}
		if err := tx.Model(&model.Contact{}).Where("channel_id = ? AND is_contact = ?", channelID, true).Limit(1).Count(&flaggedCount).Error; err != nil {
			return err
		}
		ids := make([]string, 0, len(members))
		for _, m := range members {
			ids = append(ids, m.ContactID)
		}
		for chunk := range slices.Chunk(ids, 500) {
			var cBatch []model.Contact
			if err := tx.Where("channel_id = ? AND id IN ?", channelID, chunk).Find(&cBatch).Error; err != nil {
				return err
			}
			contacts = append(contacts, cBatch...)
			var iBatch []model.Identity
			if err := tx.Where("channel_id = ? AND source_id IN ?", channelID, chunk).Find(&iBatch).Error; err != nil {
				return err
			}
			identities = append(identities, iBatch...)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	contactByID := make(map[string]model.Contact, len(contacts))
	for _, c := range contacts {
		contactByID[c.ID] = c
	}
	idBySource := make(map[string]model.Identity, len(identities))
	for _, id := range identities {
		idBySource[id.SourceID] = id
	}
	flaggedChannel := flaggedCount > 0
	kw := strings.TrimSpace(keyword)

	matched := make([]model.GroupMemberView, 0, len(members))
	for _, m := range members {
		c, hasContact := contactByID[m.ContactID]
		idRow, hasID := idBySource[m.ContactID]

		isFriend := false
		if hasContact {
			if flaggedChannel {
				isFriend = c.IsContact
			} else {
				isFriend = true
			}
		}
		if filter == "friend" && !isFriend {
			continue
		}
		if filter == "stranger" && isFriend {
			continue
		}

		if kw != "" {
			fields := make([]pinyin.NamedField, 0, 7)
			addF := func(name, val string, withPinyin bool) {
				val = strings.TrimSpace(val)
				if val == "" {
					return
				}
				var key pinyin.Key
				if withPinyin {
					key = pinyin.Tokens(val, 64)
				}
				fields = append(fields, pinyin.NamedField{Name: name, Value: val, Key: key})
			}
			addF("nickName", m.NickName, true)
			addF("remark", m.Remark, true)
			addF("displayName", m.DisplayName, true)
			addF("name", m.Name, true)
			if hasContact {
				addF("contactRemark", c.Remark, true)
				addF("contactName", c.Name, true)
			}
			addF("contactID", m.ContactID, false)
			if _, ok := pinyin.MatchProvenance(fields, kw); !ok {
				continue
			}
		}

		effURI := uri.FormatIdentityURI(channelID, model.IdentityKindContact, m.ContactID)
		if hasID && idRow.IdentityURI != "" {
			effURI = idRow.IdentityURI
		}
		avatar := ""
		if hasContact && c.AvatarURL != "" {
			avatar = c.AvatarURL
		} else if hasID && idRow.LastAvatar != "" {
			avatar = idRow.LastAvatar
		}
		matched = append(matched, model.GroupMemberView{
			Member:      m,
			IdentityURI: effURI,
			AvatarURL:   avatar,
			IsFriend:    isFriend,
			Role:        extractMemberRole(m.Payload, group.OwnerID, m.ContactID),
		})
	}

	slices.SortFunc(matched, func(a, b model.GroupMemberView) int {
		if c := cmp.Compare(a.Member.SortName, b.Member.SortName); c != 0 {
			return c
		}
		return cmp.Compare(a.Member.ContactID, b.Member.ContactID)
	})

	total := int64(len(matched))
	if total == 0 {
		return []model.GroupMemberView{}, 0, nil
	}

	if p.Before == database.KeyPageEnd {
		start := max(0, len(matched)-limit)
		return slices.Clone(matched[start:]), total, nil
	}
	if p.After != "" {
		sn, cid, err := model.ParseDirectoryPosition(p.After)
		if err != nil {
			return nil, 0, err
		}
		pos := len(matched)
		for i, v := range matched {
			if v.Member.SortName > sn || (v.Member.SortName == sn && v.Member.ContactID > cid) {
				pos = i
				break
			}
		}
		if pos >= len(matched) {
			return []model.GroupMemberView{}, total, nil
		}
		end := min(pos+limit, len(matched))
		return slices.Clone(matched[pos:end]), total, nil
	}
	if p.Before != "" {
		sn, cid, err := model.ParseDirectoryPosition(p.Before)
		if err != nil {
			return nil, 0, err
		}
		pos := len(matched)
		for i, v := range matched {
			if v.Member.SortName > sn || (v.Member.SortName == sn && v.Member.ContactID >= cid) {
				pos = i
				break
			}
		}
		if pos <= 0 {
			return []model.GroupMemberView{}, total, nil
		}
		start := max(0, pos-limit)
		return slices.Clone(matched[start:pos]), total, nil
	}
	end := min(limit, len(matched))
	return slices.Clone(matched[:end]), total, nil
}

// IdentityAccountProfiles loads complete effective account profiles and source values for a batch of canonical URIs.
func (s *Store) IdentityAccountProfiles(ctx context.Context, rawURIs []string) ([]model.IdentityAccountProfile, error) {
	return s.IdentityAccountProfilesForViewer(ctx, rawURIs, true, nil)
}

// IdentityAccountProfilesForViewer batch-loads account profiles while optionally ignoring note-only orphan identity rows.
func (s *Store) IdentityAccountProfilesForViewer(ctx context.Context, rawURIs []string, includeNoteOnly bool, canReadChannel func(string) bool) ([]model.IdentityAccountProfile, error) {
	if len(rawURIs) == 0 {
		return []model.IdentityAccountProfile{}, nil
	}
	keys := make([]accountProjectionKey, 0, len(rawURIs))
	for _, raw := range rawURIs {
		c, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil {
			return nil, errors.ErrInvalidArgument.New(err.Error())
		}
		keys = append(keys, accountProjectionKey{
			Canonical: c,
			ChannelID: base.ChannelID(ref.ChannelID),
			Kind:      ref.Kind,
			SourceID:  ref.SourceID,
		})
	}

	var projected []accountProjection
	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		var loadErr error
		projected, loadErr = loadAccountProjectionsIn(ctx, tx, keys, accountProjectionLoadOpts{
			IncludeNoteOnly:     includeNoteOnly,
			CanReadChannel:      canReadChannel,
			NeedChannels:        true,
			NeedFlaggedChannels: true,
		})
		return loadErr
	})
	if err != nil {
		return nil, err
	}

	out := make([]model.IdentityAccountProfile, len(projected))
	for i, p := range projected {
		out[i] = p.toAccountProfile()
	}
	return out, nil
}

// IdentityGroupProfile loads complete group profile metadata including full announcement and member count.
func (s *Store) IdentityGroupProfile(ctx context.Context, channelID base.ChannelID, groupID string) (*model.IdentityGroupProfile, error) {
	var g model.Group
	var memberCount int64
	var ownerName string
	var ownerURI string

	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("channel_id = ? AND id = ?", channelID, groupID).First(&g).Error; err != nil {
			if errors.Is(lookupError(err), errors.ErrNotFound) {
				return nil
			}
			return err
		}
		if err := tx.Model(&model.GroupMember{}).Where("channel_id = ? AND group_id = ?", channelID, groupID).Count(&memberCount).Error; err != nil {
			return err
		}
		if g.OwnerID != "" {
			ownerURI = uri.FormatIdentityURI(string(channelID), model.IdentityKindContact, g.OwnerID)
			var ownerContact model.Contact
			if err := tx.Where("channel_id = ? AND id = ?", channelID, g.OwnerID).First(&ownerContact).Error; err == nil {
				ownerName = cmp.Or(pickDisplayName(ownerContact.DisplayName, ownerContact.Remark, ownerContact.Name), g.OwnerID)
			} else {
				var ownerMember model.GroupMember
				if err := tx.Where("channel_id = ? AND group_id = ? AND contact_id = ?", channelID, groupID, g.OwnerID).First(&ownerMember).Error; err == nil {
					ownerName = cmp.Or(pickDisplayName(ownerMember.DisplayName, ownerMember.Remark, ownerMember.Name, ownerMember.NickName), g.OwnerID)
				} else {
					ownerName = g.OwnerID
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if g.ID == "" {
		return nil, nil
	}
	editor, pubTime := extractGroupRichPayload(g.Payload)
	return &model.IdentityGroupProfile{
		OwnerID:                 g.OwnerID,
		OwnerName:               ownerName,
		OwnerURI:                ownerURI,
		MemberCount:             int(memberCount),
		Announcement:            g.Announcement,
		AnnouncementEditor:      editor,
		AnnouncementPublishTime: pubTime,
		Remark:                  g.Remark,
	}, nil
}

// IdentityGroups lists groups containing any of the specified contact identity URIs (friends or group-member strangers),
// ordered by (lastActivityAt DESC NULLS LAST, groupName ASC, groupURI ASC).
func (s *Store) IdentityGroups(ctx context.Context, contactURIs []string) ([]model.IdentityGroupItem, error) {
	if len(contactURIs) == 0 {
		return []model.IdentityGroupItem{}, nil
	}
	type pair struct {
		uri      string
		chID     base.ChannelID
		sourceID string
	}
	pairs := make([]pair, 0, len(contactURIs))
	chSet := make(map[base.ChannelID]bool)
	for _, raw := range contactURIs {
		c, ref, err := uri.NormalizeIdentityURI(raw)
		if err != nil || ref.Kind != model.IdentityKindContact {
			continue
		}
		chID := base.ChannelID(ref.ChannelID)
		chSet[chID] = true
		pairs = append(pairs, pair{uri: c, chID: chID, sourceID: ref.SourceID})
	}
	if len(pairs) == 0 {
		return []model.IdentityGroupItem{}, nil
	}

	chList := make([]base.ChannelID, 0, len(chSet))
	for id := range chSet {
		chList = append(chList, id)
	}
	var channels []model.Channel
	var memberRows []model.GroupMember
	var groups []model.Group
	var groupIdentities []model.Identity
	memberCounts := make(map[[2]string]int)

	err := s.readSnapshot(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("id IN ?", chList).Find(&channels).Error; err != nil {
			return err
		}
		byCh := make(map[base.ChannelID][]string)
		for _, p := range pairs {
			byCh[p.chID] = append(byCh[p.chID], p.sourceID)
		}
		groupIDsByCh := make(map[base.ChannelID][]string)
		for chID, cids := range byCh {
			var rows []model.GroupMember
			if err := tx.Where("channel_id = ? AND contact_id IN ?", chID, cids).Order("group_id ASC, contact_id ASC").Find(&rows).Error; err != nil {
				return err
			}
			memberRows = append(memberRows, rows...)
			seenG := make(map[string]bool)
			for _, r := range rows {
				if !seenG[r.GroupID] {
					seenG[r.GroupID] = true
					groupIDsByCh[chID] = append(groupIDsByCh[chID], r.GroupID)
				}
			}
		}
		for chID, gids := range groupIDsByCh {
			for chunk := range slices.Chunk(gids, 500) {
				var gBatch []model.Group
				if err := tx.Where("channel_id = ? AND id IN ?", chID, chunk).Find(&gBatch).Error; err != nil {
					return err
				}
				groups = append(groups, gBatch...)
				var iBatch []model.Identity
				if err := tx.Where("channel_id = ? AND kind = ? AND source_id IN ?", chID, model.IdentityKindGroup, chunk).Find(&iBatch).Error; err != nil {
					return err
				}
				groupIdentities = append(groupIdentities, iBatch...)
				var cntRows []struct {
					GroupID string `gorm:"column:group_id"`
					Cnt     int64  `gorm:"column:cnt"`
				}
				if err := tx.Model(&model.GroupMember{}).
					Select("group_id, COUNT(*) AS cnt").
					Where("channel_id = ? AND group_id IN ?", chID, chunk).
					Group("group_id").
					Scan(&cntRows).Error; err != nil {
					return err
				}
				for _, cr := range cntRows {
					memberCounts[[2]string{string(chID), cr.GroupID}] = int(cr.Cnt)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	chType := make(map[base.ChannelID]string, len(channels))
	for _, ch := range channels {
		chType[ch.ID] = ch.ChannelType
	}
	groupByKey := make(map[[2]string]model.Group, len(groups))
	for _, g := range groups {
		groupByKey[[2]string{string(g.ChannelID), g.ID}] = g
	}
	identByKey := make(map[[2]string]model.Identity, len(groupIdentities))
	for _, id := range groupIdentities {
		identByKey[[2]string{string(id.ChannelID), id.SourceID}] = id
	}
	viaByKey := make(map[[2]string]string, len(pairs))
	rankByKey := make(map[[2]string]int, len(pairs))
	for i, p := range pairs {
		pk := [2]string{string(p.chID), p.sourceID}
		viaByKey[pk] = p.uri
		if _, ok := rankByKey[pk]; !ok {
			rankByKey[pk] = i
		}
	}
	slices.SortFunc(memberRows, func(a, b model.GroupMember) int {
		ra := rankByKey[[2]string{string(a.ChannelID), a.ContactID}]
		rb := rankByKey[[2]string{string(b.ChannelID), b.ContactID}]
		if ra != rb {
			return cmp.Compare(ra, rb)
		}
		if c := cmp.Compare(string(a.ChannelID), string(b.ChannelID)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.GroupID, b.GroupID); c != 0 {
			return c
		}
		return cmp.Compare(a.ContactID, b.ContactID)
	})

	seen := make(map[[2]string]bool, len(memberRows))
	out := make([]model.IdentityGroupItem, 0, len(memberRows))
	for _, m := range memberRows {
		gk := [2]string{string(m.ChannelID), m.GroupID}
		if seen[gk] {
			continue
		}
		seen[gk] = true
		g := groupByKey[gk]
		idRow := identByKey[gk]
		gURI := uri.FormatIdentityURI(string(m.ChannelID), model.IdentityKindGroup, m.GroupID)
		if idRow.IdentityURI != "" {
			gURI = idRow.IdentityURI
		}
		gName := cmp.Or(pickDisplayName(g.DisplayName, g.Remark, g.Name), idRow.LastName, m.GroupID)
		out = append(out, model.IdentityGroupItem{
			GroupURI:       gURI,
			ChannelID:      m.ChannelID,
			ChannelType:    chType[m.ChannelID],
			GroupID:        m.GroupID,
			GroupName:      gName,
			AvatarURL:      cmp.Or(g.AvatarURL, idRow.LastAvatar),
			Role:           extractMemberRole(m.Payload, g.OwnerID, m.ContactID),
			MemberNickName: m.NickName,
			MemberCount:    memberCounts[gk],
			LastActivityAt: maxTimePtr(idRow.LastDirectSessionAt, idRow.LastGroupMsgAt),
			ViaAccountURI:  viaByKey[[2]string{string(m.ChannelID), m.ContactID}],
		})
	}

	slices.SortFunc(out, func(a, b model.IdentityGroupItem) int {
		aNull := a.LastActivityAt == nil || a.LastActivityAt.IsZero()
		bNull := b.LastActivityAt == nil || b.LastActivityAt.IsZero()
		if aNull != bNull {
			if aNull {
				return 1
			}
			return -1
		}
		if !aNull && !a.LastActivityAt.Equal(*b.LastActivityAt) {
			if a.LastActivityAt.After(*b.LastActivityAt) {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.GroupName, b.GroupName); c != 0 {
			return c
		}
		return cmp.Compare(a.GroupURI, b.GroupURI)
	})
	return out, nil
}
