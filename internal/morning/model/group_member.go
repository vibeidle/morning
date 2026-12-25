package model

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// GroupMember uses groupID/contactID as its relationship key; group-specific information does not overwrite Contact.
type GroupMember struct {
	// DisplayName is the final display name supplied by the source; the server does not recompute it.
	DisplayName string `json:"displayName" gorm:"column:display_name;type:text;not null;default:''"`

	// SortName is the sort key supplied by the source.
	SortName string `json:"sortName" gorm:"column:sort_name;type:text;not null;default:''"`

	// Name is a snapshot of the source member name.
	Name string `json:"name" gorm:"column:name;type:text;not null;default:''"`

	// Remark is a snapshot of the source member remark.
	Remark string `json:"remark" gorm:"column:remark;type:text;not null;default:''"`

	// ChannelID is the local Channel owning the membership and is part of the composite primary key.
	ChannelID base.ChannelID `json:"channelID" gorm:"type:text;column:channel_id;primaryKey;not null;index:idx_group_members_contact,priority:1"`

	// GroupID is the source group ID; together with ChannelID and ContactID it identifies the relationship.
	GroupID string `json:"groupID" gorm:"type:text;column:group_id;primaryKey;not null"`

	// ContactID is the source contact ID; the corresponding Contact need not be synced.
	ContactID string `json:"contactID" gorm:"type:text;column:contact_id;primaryKey;not null;index:idx_group_members_contact,priority:2"`

	// NickName is the group nickname supplied by the source; an empty string means absent or cleared and does not overwrite contact information.
	NickName string `json:"nickName" gorm:"type:text;column:nick_name;not null;default:''"`

	// Payload contains source extension data for the membership, stored as a JSON object.
	Payload sqltype.JSON `json:"payload" gorm:"type:json;column:payload"`
}

// TableName fixes the group member table name.
func (GroupMember) TableName() string { return "group_members" }
