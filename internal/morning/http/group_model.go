package http

import (
	"encoding/json/jsontext"

	"github.com/vibeidle/morning/internal/morning/model"
)

// GroupsResp does not embed members.
type GroupsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// ChannelID is the Channel ID allocated by morning; source data does not determine this ownership.
	ChannelID string `json:"channelID"`

	// Items contains records returned by the current page or operation.
	Items []GroupResp `json:"items" binding:"required"`

	// Total is the exact total under the current filters, unaffected by the cursor; omitted if counting is expensive.
	Total *int64 `json:"total,omitempty"`
}

// GroupResp contains group list and cached group details, without members.
type GroupResp struct {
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

	// Remark is the remark set by the current source account.
	Remark string `json:"remark"`

	// AvatarURL is the avatar URL provided by the source; it does not imply morning has cached the image.
	AvatarURL string `json:"avatarURL"`

	// Announcement is the source group's announcement.
	Announcement string `json:"announcement"`

	// OwnerID is the group owner's source contact ID; empty if unknown.
	OwnerID string `json:"ownerID"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

// NewGroupResp converts protocol output without parsing or re-encoding payload.
func NewGroupResp(v model.Group) GroupResp {
	return GroupResp{ID: v.ID, ChannelID: string(v.ChannelID), Name: v.Name, DisplayName: v.DisplayName, SortName: v.SortName, Remark: v.Remark, AvatarURL: v.AvatarURL, Announcement: v.Announcement, OwnerID: v.OwnerID, Payload: v.Payload.Bytes()}
}

// GroupResps converts a list while preserving order.
func GroupResps(values []model.Group) []GroupResp {
	result := make([]GroupResp, len(values))
	for i, v := range values {
		result[i] = NewGroupResp(v)
	}
	return result
}

// MembersResp contains membership relationships within a single group only.
type MembersResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// ChannelID is the Channel ID allocated by morning; source data does not determine this ownership.
	ChannelID string `json:"channelID"`

	// GroupID is the source group ID within its Channel.
	GroupID string `json:"groupID"`

	// Items contains records returned by the current page or operation.
	Items []GroupMemberResp `json:"items" binding:"required"`

	// Total is the exact total under the current filters, unaffected by the cursor; omitted if counting is expensive.
	Total *int64 `json:"total,omitempty"`
}

// GroupMemberResp is the morning API output schema; Payload preserves the JSON object.
type GroupMemberResp struct {
	// Name is a snapshot of the source member name.
	Name string `json:"name"`
	// Remark is a snapshot of the source member remark.
	Remark string `json:"remark"`
	// DisplayName is the display name determined by the source.
	DisplayName string `json:"displayName"`
	// SortName is the source sort key.
	SortName string `json:"sortName"`
	// ContactID is the source contact ID within its Channel.
	ContactID string `json:"contactID" binding:"required"`

	// NickName is the source group nickname and does not override the contact name.
	NickName string `json:"nickName"`

	// IdentityURI is the canonical deterministic identity URI for this member.
	IdentityURI string `json:"identityURI,omitempty"`

	// AvatarURL is the synced contact or identity avatar URL, if available.
	AvatarURL string `json:"avatarURL,omitempty"`

	// IsFriend indicates whether this member is a confirmed contact friend in this Channel.
	IsFriend bool `json:"isFriend,omitempty"`

	// Role indicates the member's role in the group (owner, admin, or member).
	Role string `json:"role,omitempty"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

// NewGroupMemberResp converts protocol output without parsing or re-encoding payload.
func NewGroupMemberResp(v model.GroupMember) GroupMemberResp {
	return GroupMemberResp{ContactID: v.ContactID, Name: v.Name, Remark: v.Remark, DisplayName: v.DisplayName, SortName: v.SortName, NickName: v.NickName, Payload: v.Payload.Bytes()}
}

// GroupMemberResps converts a list while preserving order.
func GroupMemberResps(values []model.GroupMember) []GroupMemberResp {
	result := make([]GroupMemberResp, len(values))
	for i, v := range values {
		result[i] = NewGroupMemberResp(v)
	}
	return result
}

// GroupMemberViewResps converts enriched member views while preserving order.
func GroupMemberViewResps(values []model.GroupMemberView) []GroupMemberResp {
	result := make([]GroupMemberResp, len(values))
	for i, v := range values {
		r := NewGroupMemberResp(v.Member)
		r.IdentityURI = v.IdentityURI
		r.AvatarURL = v.AvatarURL
		r.IsFriend = v.IsFriend
		r.Role = v.Role
		result[i] = r
	}
	return result
}
