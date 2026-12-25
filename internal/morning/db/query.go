package db

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

// Contacts returns synced contact data in ascending source sortName and ID order.
func (s *Store) Contacts(ctx context.Context, channelID string, f model.ContactFilter) ([]model.Contact, int64, error) {
	limit, err := (model.Page{After: f.After, Before: f.Before, Limit: f.Limit}).PageSize()
	if err != nil {
		return nil, 0, err
	}
	q := s.handle.Read().WithContext(ctx).Model(&model.Contact{}).Where("channel_id = ?", channelID)
	q = s.directoryName(q, f.Keyword)
	for _, filter := range []struct{ column, value string }{{"company", f.Company}, {"department", f.Department}, {"job", f.Job}} {
		if filter.value != "" {
			q = q.Where(filter.column+" = ?", filter.value)
		}
	}
	if f.IsContact != nil {
		q = q.Where("is_contact = ?", *f.IsContact)
	}
	for _, filter := range []struct{ column, value string }{{"phones", f.Phone}, {"emails", f.Email}} {
		if filter.value == "" {
			continue
		}
		if s.handle.Backend() == database.PostgreSQL {
			q = q.Where("EXISTS (SELECT 1 FROM jsonb_array_elements_text("+filter.column+") AS element(value) WHERE element.value = ?)", filter.value)
		} else {
			q = q.Where("EXISTS (SELECT 1 FROM json_each("+filter.column+") WHERE json_each.value = ?)", filter.value)
		}
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows, err := readDirectoryPage[model.Contact](q, "id", f.After, f.Before, limit)
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// Contact queries current data by Channel and source key; deleted contacts return not found.
func (s *Store) Contact(ctx context.Context, channelID, sourceID string) (model.Contact, error) {
	r, err := gorm.G[model.Contact](s.handle.Read()).Where("channel_id = ? AND id = ?", channelID, sourceID).First(ctx)
	if err != nil {
		return model.Contact{}, lookupError(err)
	}
	return r, nil
}

// Groups returns current group data; group members are queried separately.
func (s *Store) Groups(ctx context.Context, channelID string, f model.GroupFilter) ([]model.Group, int64, error) {
	limit, err := (model.Page{After: f.After, Before: f.Before, Limit: f.Limit}).PageSize()
	if err != nil {
		return nil, 0, err
	}
	q := s.handle.Read().WithContext(ctx).Model(&model.Group{}).Where("channel_id = ?", channelID)
	q = s.directoryName(q, f.Keyword)
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows, err := readDirectoryPage[model.Group](q, "id", f.After, f.Before, limit)
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// directoryName preserves literal matching in both databases; % and _ are not wildcards.
func (s *Store) directoryName(q *gorm.DB, keyword string) *gorm.DB {
	if keyword == "" {
		return q
	}
	if s.handle.Backend() == database.PostgreSQL {
		return q.Where("(strpos(name, ?) > 0 OR strpos(remark, ?) > 0)", keyword, keyword)
	}
	return q.Where("(instr(name, ?) > 0 OR instr(remark, ?) > 0)", keyword, keyword)
}

// Group queries current group data by Channel and source key; local deletion does not imply the native group was dissolved.
func (s *Store) Group(ctx context.Context, channelID, sourceID string) (model.Group, error) {
	r, err := gorm.G[model.Group](s.handle.Read()).Where("channel_id = ? AND id = ?", channelID, sourceID).First(ctx)
	if err != nil {
		return model.Group{}, lookupError(err)
	}
	return r, nil
}

// Members reads only current membership in the specified group; optional contactID provides exact filtering.
func (s *Store) Members(ctx context.Context, channelID, groupID, contactID string, p model.Page) ([]model.GroupMember, int64, error) {
	limit, err := p.PageSize()
	if err != nil {
		return nil, 0, err
	}
	q := s.handle.Read().WithContext(ctx).Model(&model.GroupMember{}).Where("channel_id = ? AND group_id = ?", channelID, groupID)
	if contactID != "" {
		q = q.Where("contact_id = ?", contactID)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows, err := readDirectoryPage[model.GroupMember](q, "contact_id", p.After, p.Before, limit)
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// SaveContact replaces the complete source record, including zero values, without changing sync Seq.
func (s *Store) SaveContact(ctx context.Context, row model.Contact) error {
	if err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "channel_id"}, {Name: "id"}}, UpdateAll: true}).Create(&row).Error; err != nil {
			return err
		}
		if err := tx.Where("channel_id = ?", row.ChannelID).Delete(&model.ChannelTombstone{}).Error; err != nil {
			return err
		}
		return upsertContactIdentityTx(tx, row)
	}); err != nil {
		return err
	}
	s.dirIndex.markChannelDirty(row.ChannelID, true)
	s.notifyChannelLabelsChanged(ChannelLabelChange{
		Kind:      ChannelLabelChangeContact,
		ChannelID: row.ChannelID,
		ContactID: row.ID,
	})
	return nil
}

// SaveGroup atomically replaces a source group and its complete member set, without changing sync Seq.
func (s *Store) SaveGroup(ctx context.Context, row model.Group, members []model.GroupMember) error {
	if err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "channel_id"}, {Name: "id"}}, UpdateAll: true}).Create(&row).Error; err != nil {
			return err
		}
		if err := tx.Where("channel_id = ? AND group_id = ?", row.ChannelID, row.ID).Delete(&model.GroupMember{}).Error; err != nil {
			return err
		}
		if len(members) > 0 {
			if err := tx.CreateInBatches(members, 100).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("channel_id = ?", row.ChannelID).Delete(&model.ChannelTombstone{}).Error; err != nil {
			return err
		}
		return upsertGroupIdentityTx(tx, row)
	}); err != nil {
		return err
	}
	s.dirIndex.markChannelDirty(row.ChannelID, true)
	return nil
}

// ContactGroups queries synced groups and members in the current Channel once, without reading the source.
func (s *Store) ContactGroups(ctx context.Context, channelID, contactID string) ([]model.ContactGroup, error) {
	rows := []model.ContactGroup{}
	err := s.handle.Read().WithContext(ctx).Table("group_members AS m").
		Select("m.group_id, g.display_name AS group_name, m.nick_name").
		Joins("JOIN groups AS g ON g.channel_id = m.channel_id AND g.id = m.group_id").
		Where("m.channel_id = ? AND m.contact_id = ?", channelID, contactID).
		Order("m.group_id").Scan(&rows).Error
	return rows, err
}
