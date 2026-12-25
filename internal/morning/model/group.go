package model

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Group contains source group information; members are read and written separately, and a missing member page does not mean an empty group.
type Group struct {
	// DisplayName is the final display name supplied by the source; the server does not recompute it.
	DisplayName string `json:"displayName" gorm:"column:display_name;type:text;not null;default:''"`

	// SortName is the sort key supplied by the source.
	SortName string `json:"sortName" gorm:"column:sort_name;type:text;not null;default:''"`

	// ID is the original group ID within the Channel; together with ChannelID it forms the primary key.
	ID string `json:"id" gorm:"type:text;column:id;primaryKey;not null"`

	// ChannelID is the group's local Channel, filled in by the Channel service when converting source information.
	ChannelID base.ChannelID `json:"channelID" gorm:"type:text;column:channel_id;primaryKey;not null"`

	// Name is the group name supplied by the source, not an identity key.
	Name string `json:"name" gorm:"type:text;column:name;not null;default:''"`

	// Remark is the group note set by the current account on the source platform.
	Remark string `json:"remark" gorm:"type:text;column:remark;not null;default:''"`

	// AvatarURL is the source group avatar URL; it does not mean the image is saved locally.
	AvatarURL string `json:"avatarURL" gorm:"type:text;column:avatar_url;not null;default:''"`

	// Announcement is the source group announcement; an empty string means absent or cleared.
	Announcement string `json:"announcement" gorm:"type:text;column:announcement;not null;default:''"`

	// OwnerID is the source group owner's contact ID; the corresponding Contact need not be synced.
	OwnerID string `json:"ownerID" gorm:"type:text;column:owner_id;not null;default:''"`

	// Payload contains source extension data for the group, stored as a JSON object and parsed when used.
	Payload sqltype.JSON `json:"payload" gorm:"type:json;column:payload"`
}

// TableName fixes the group table name.
func (Group) TableName() string { return "groups" }

// GroupFilter queries synced groups; search precedes pagination and does not change source identity.
type GroupFilter struct {
	// After is the previous page's last source key; empty starts from the beginning.
	After string
	// Before is the exclusive upper bound; END denotes the last page.
	Before string

	// Limit is the page size; zero uses 100, and the maximum is 500.
	Limit int

	// Keyword matches a case-sensitive literal substring of the name or remark; empty imposes no restriction.
	Keyword string
}
