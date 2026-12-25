package http

import (
	"encoding/json/jsontext"

	"github.com/vibeidle/morning/internal/morning/model"
)

// DirectorySearchQuery contains name search parameters shared by synced contact and group lists.
type DirectorySearchQuery struct {
	// Keyword matches a case-sensitive literal substring of the name or remark; empty means unrestricted, with a maximum of 4096 characters.
	Keyword string `form:"keyword" binding:"max=4096"`
}

// ContactsResp contains source keys that all belong to the enclosing ChannelID.
type ContactsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// ChannelID is the Channel ID allocated by morning; source data does not determine this ownership.
	ChannelID string `json:"channelID"`

	// Items contains records returned by the current page or operation.
	Items []ContactResp `json:"items" binding:"required"`

	// Total is the exact total under the current filters, unaffected by the cursor; omitted if counting is expensive.
	Total *int64 `json:"total,omitempty"`
}

// ContactResp is the morning API output schema; Payload preserves the JSON object.
type ContactResp struct {
	// ID is the source record ID, unique within its Channel and parent resource.
	ID string `json:"id" binding:"required"`

	// ChannelID is the trusted Channel ownership assigned by morning.
	ChannelID string `json:"channelID" binding:"required"`

	// Name is the display name provided by the source, not a resource identity.
	Name string `json:"name"`

	// DisplayName is the final display name determined by the source.
	DisplayName string `json:"displayName" binding:"required"`

	// SortName is the source sort key.
	SortName string `json:"sortName"`

	// Groups contains synced group relationships only in contact details; an empty array means no local relationships, not that the contact has joined no source groups.
	Groups *[]ContactGroupResp `json:"groups,omitempty"`

	// Remark is the remark set by the current source account.
	Remark string `json:"remark"`

	// AvatarURL is the avatar URL provided by the source; it does not imply morning has cached the image.
	AvatarURL string `json:"avatarURL"`

	// Phones lists phone numbers, preserving leading zeros and original formats.
	Phones []string `json:"phones"`

	// Emails lists email addresses.
	Emails []string `json:"emails"`

	// Company is the company name provided by the source.
	Company string `json:"company"`

	// Department is the department name provided by the source.
	Department string `json:"department"`

	// Job is the job title provided by the source.
	Job string `json:"job"`

	// Signature is the source's personal signature.
	Signature string `json:"signature"`

	// Country is the country in the source's region information.
	Country string `json:"country"`

	// Province is the province in the source's region information.
	Province string `json:"province"`

	// City is the city in the source's region information.
	City string `json:"city"`

	// IsContact indicates whether the source confirms this is a contact of the current account.
	IsContact bool `json:"isContact"`

	// Labels lists source contact labels.
	Labels []string `json:"labels"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

// NewContactResp converts protocol output without parsing or re-encoding payload.
func NewContactResp(v model.Contact) ContactResp {
	return ContactResp{ID: v.ID, ChannelID: string(v.ChannelID), Name: v.Name, DisplayName: v.DisplayName, SortName: v.SortName, Remark: v.Remark, AvatarURL: v.AvatarURL, Phones: v.Phones, Emails: v.Emails, Company: v.Company, Department: v.Department, Job: v.Job, Signature: v.Signature, Country: v.Country, Province: v.Province, City: v.City, IsContact: v.IsContact, Labels: v.Labels, Payload: v.Payload.Bytes()}
}

// ContactResps converts a list while preserving order.
func ContactResps(values []model.Contact) []ContactResp {
	result := make([]ContactResp, len(values))
	for i, v := range values {
		result[i] = NewContactResp(v)
	}
	return result
}

// ContactGroupResp contains a contact's nickname in a synced group; the group name prefers its remark.
type ContactGroupResp struct {
	// GroupID is the source group ID within the current Channel.
	GroupID string `json:"groupID" binding:"required"`
	// GroupName is the group's displayName, preferring remark over name.
	GroupName string `json:"groupName" binding:"required"`
	// NickName is the contact's source nickname in this group; it does not override the contact name.
	NickName string `json:"nickName" binding:"required"`
}
