package model

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Contact is morning's internal contact information. ChannelID + ID forms the source key within a Channel; protocol entry points reject client-specified local ownership.
// Scalar zero values do not distinguish unknown from explicitly empty; only the source event reception boundary expresses update presence.
type Contact struct {
	// DisplayName is the final display name supplied by the source; the server does not recompute it.
	DisplayName string `json:"displayName" gorm:"column:display_name;type:text;not null;default:''"`

	// SortName is the sort key supplied by the source.
	SortName string `json:"sortName" gorm:"column:sort_name;type:text;not null;default:''"`

	// ID is the original contact ID within the Channel; together with ChannelID it forms the primary key.
	ID string `json:"id" gorm:"type:text;column:id;primaryKey;not null"`

	// ChannelID is the contact's local Channel, filled in by the Channel service when converting source information.
	ChannelID base.ChannelID `json:"channelID" gorm:"type:text;column:channel_id;primaryKey;not null"`

	// Name is the source display name, not a unique contact identifier.
	Name string `json:"name" gorm:"type:text;column:name;not null;default:''"`

	// Remark is the contact note set by the current account on the source platform.
	Remark string `json:"remark" gorm:"type:text;column:remark;not null;default:''"`

	// AvatarURL is the avatar URL supplied by the source; storing the URL does not mean the image is cached.
	AvatarURL string `json:"avatarURL" gorm:"type:text;column:avatar_url;not null;default:''"`

	// Phones contains phone numbers with leading zeros and original formatting preserved; it is stored as a JSON array.
	Phones sqltype.StringList `json:"phones" gorm:"type:json;column:phones"`

	// Emails contains email addresses, stored as a JSON array.
	Emails sqltype.StringList `json:"emails" gorm:"type:json;column:emails"`

	// Company is the company name supplied by the source.
	Company string `json:"company" gorm:"type:text;column:company;not null;default:''"`

	// Department is the department name supplied by the source.
	Department string `json:"department" gorm:"type:text;column:department;not null;default:''"`

	// Job is the job title supplied by the source.
	Job string `json:"job" gorm:"type:text;column:job;not null;default:''"`

	// Signature is the personal signature from the source.
	Signature string `json:"signature" gorm:"type:text;column:signature;not null;default:''"`

	// Country is the country in source location information; region codes are not inferred or converted.
	Country string `json:"country" gorm:"type:text;column:country;not null;default:''"`

	// Province is the province or equivalent administrative region in source location information.
	Province string `json:"province" gorm:"type:text;column:province;not null;default:''"`

	// City is the city in source location information.
	City string `json:"city" gorm:"type:text;column:city;not null;default:''"`

	// IsContact is the contact relationship confirmed by the source; false does not distinguish unknown from explicitly not a contact.
	IsContact bool `json:"isContact" gorm:"type:boolean;column:is_contact;not null;default:false"`

	// Labels contains source labels, stored as a JSON array.
	Labels sqltype.StringList `json:"labels" gorm:"type:json;column:labels"`

	// Payload contains unnormalized source extension data, stored as a JSON object and parsed when used.
	Payload sqltype.JSON `json:"payload" gorm:"type:json;column:payload"`
}

// TableName fixes the contact table name.
func (Contact) TableName() string { return "contacts" }

// ContactFilter queries synced contacts; Keyword matches names/remarks, and other conditions match exactly.
type ContactFilter struct {
	// After is the previous page's source key; empty starts from the beginning.
	After string
	// Before is the exclusive upper bound; database.KeyPageEnd denotes the last page.
	Before string

	// Limit is the page size; zero uses 100, and the maximum is 500.
	Limit int

	// Keyword matches a case-sensitive literal substring of the name or remark; empty imposes no restriction.
	Keyword string

	// Phone matches one phone number exactly.
	Phone string

	// Email matches one email address exactly.
	Email string

	// Company matches the company exactly.
	Company string

	// Department matches the department exactly.
	Department string

	// Job matches the job title exactly.
	Job string

	// IsContact does not filter the contact flag when nil.
	IsContact *bool
}

// ContactGroup is a group relationship query result from the synced directory; it is not persisted separately.
type ContactGroup struct {
	// GroupID is the source group identity.
	GroupID string
	// GroupName is the display name, preferring the group remark.
	GroupName string
	// NickName is this contact's nickname in the group.
	NickName string
}
