package http

import (
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

// PersonLinkReq links two or more cross-channel contact identity URIs into one Person.
type PersonLinkReq struct {
	// IdentityURIs lists at least two canonical contact identity URIs to link.
	IdentityURIs []string `json:"identityURIs" binding:"required"`
	// DisplayName optionally sets or updates the Person's display name.
	DisplayName string `json:"displayName,omitempty"`
}

// PersonUnlinkReq detaches one contact identity URI from its Person.
type PersonUnlinkReq struct {
	// IdentityURI is the canonical contact identity URI to detach.
	IdentityURI string `json:"identityURI" binding:"required"`
}

// PersonAccountResp describes one linked or suggested channel account for a Person.
type PersonAccountResp struct {
	// IdentityURI is the canonical deterministic contact identity URI.
	IdentityURI string `json:"identityURI" binding:"required"`
	// ChannelID identifies the account's Channel.
	ChannelID string `json:"channelID" binding:"required"`
	// ChannelType is the Channel adapter type, if available.
	ChannelType string `json:"channelType,omitempty"`
	// SourceID is the contact ID within the Channel.
	SourceID string `json:"sourceID" binding:"required"`
	// Name is the live contact display name, falling back to snapshot or sourceID.
	Name string `json:"name" binding:"required"`
	// AvatarURL is the contact's avatar URL, if available.
	AvatarURL string `json:"avatarURL,omitempty"`
	// AddedAt is when this account was linked to the Person, if linked.
	AddedAt *time.Time `json:"addedAt,omitempty" format:"date-time"`
}

// PersonResp describes a cross-channel natural Person and its authorized linked accounts.
type PersonResp struct {
	// ID is the server-generated Person TypeID with the per_ prefix.
	ID string `json:"id" binding:"required"`
	// DisplayName is the Person's display name.
	DisplayName string `json:"displayName" binding:"required"`
	// Note is an optional note stored on the Person.
	Note string `json:"note,omitempty"`
	// Accounts lists the caller-authorized linked contact accounts belonging to this Person.
	Accounts []PersonAccountResp `json:"accounts" binding:"required"`
	// CreatedAt is when this Person record was created.
	CreatedAt time.Time `json:"createdAt" binding:"required" format:"date-time"`
	// UpdatedAt is when this Person record was last updated.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// PersonUpdateReq updates a Person's displayName and/or note.
type PersonUpdateReq struct {
	DisplayName *string `json:"displayName,omitempty"`
	Note        *string `json:"note,omitempty"`
}

// PersonExclusionReq records that two distinct contact identities are NOT the same person.
type PersonExclusionReq struct {
	URIA   string `json:"uriA" binding:"required"`
	URIB   string `json:"uriB" binding:"required"`
	Reason string `json:"reason,omitempty"`
}

// PersonExclusionResp describes one persisted non-same-person exclusion pair.
type PersonExclusionResp struct {
	URIA        string    `json:"uriA" binding:"required"`
	URIB        string    `json:"uriB" binding:"required"`
	Reason      string    `json:"reason,omitempty"`
	DismissedBy string    `json:"dismissedBy" binding:"required"`
	CreatedAt   time.Time `json:"createdAt" binding:"required" format:"date-time"`
}

// PersonExclusionsResp wraps persisted non-same-person exclusions.
type PersonExclusionsResp struct {
	Items []PersonExclusionResp `json:"items" binding:"required"`
}

// PersonMergeSuggestionResp describes one deterministic cross-channel merge candidate.
type PersonMergeSuggestionResp struct {
	// Confidence is "high" (shared phone/email) or "medium" (shared remark or identical name across channels).
	Confidence string `json:"confidence" binding:"required" enums:"high,medium"`
	// Reason identifies the matching signal: phone, email, remark, or name.
	Reason string `json:"reason" binding:"required" enums:"phone,email,remark,name"`
	// MatchedValue is the exact shared phone, email, remark, or name value.
	MatchedValue string `json:"matchedValue" binding:"required"`
	// TargetPersonID is set when merging into an existing Person.
	TargetPersonID string `json:"targetPersonID,omitempty"`
	// Accounts lists the candidate contact accounts across distinct channels.
	Accounts []PersonAccountResp `json:"accounts" binding:"required"`
}

// PersonMergeSuggestionsResp wraps cross-channel merge suggestions.
type PersonMergeSuggestionsResp struct {
	// Items lists deterministic cross-channel merge suggestions ordered by confidence.
	Items []PersonMergeSuggestionResp `json:"items" binding:"required"`
}

// PersonAccountAdvisoryResp warns that an Automation's frozen Senders list references a Person who has
// additional linked accounts not yet listed in Allow or Deny.
type PersonAccountAdvisoryResp struct {
	// PersonID is the Person TypeID (per_ prefix).
	PersonID string `json:"personID" binding:"required"`
	// DisplayName is the Person's display name.
	DisplayName string `json:"displayName" binding:"required"`
	// List indicates whether the matched account appears in allow or deny.
	List string `json:"list,omitempty" enums:"allow,deny"`
	// MissingAccounts lists linked accounts of this Person not yet present in the Automation's Senders snapshot.
	MissingAccounts []PersonAccountResp `json:"missingAccounts" binding:"required"`
}

func personAccountResp(v model.PersonAccountView) PersonAccountResp {
	return PersonAccountResp{
		IdentityURI: v.IdentityURI,
		ChannelID:   string(v.ChannelID),
		ChannelType: v.ChannelType,
		SourceID:    v.SourceID,
		Name:        v.Name,
		AvatarURL:   v.AvatarURL,
		AddedAt:     localTimePtr(v.AddedAt),
	}
}

func personResp(v *model.PersonView) *PersonResp {
	if v == nil {
		return nil
	}
	accounts := make([]PersonAccountResp, 0, len(v.Accounts))
	for _, acc := range v.Accounts {
		accounts = append(accounts, personAccountResp(acc))
	}
	return &PersonResp{
		ID:          string(v.ID),
		DisplayName: v.DisplayName,
		Note:        v.Note,
		Accounts:    accounts,
		CreatedAt:   v.CreatedAt.Local(),
		UpdatedAt:   v.UpdatedAt.Local(),
	}
}
