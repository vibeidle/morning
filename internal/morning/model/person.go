package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

const (
	// PersonSuggestionConfidenceHigh denotes an exact shared non-empty phone or email across distinct channels.
	PersonSuggestionConfidenceHigh = "high"
	// PersonSuggestionConfidenceMedium denotes an exact shared non-empty remark or identical name across distinct channels.
	PersonSuggestionConfidenceMedium = "medium"

	// PersonSuggestionReasonPhone indicates a match on an exact phone number.
	PersonSuggestionReasonPhone = "phone"
	// PersonSuggestionReasonEmail indicates a match on an exact email address.
	PersonSuggestionReasonEmail = "email"
	// PersonSuggestionReasonRemark indicates a match on an exact contact remark.
	PersonSuggestionReasonRemark = "remark"
	// PersonSuggestionReasonName indicates a match on an identical contact name.
	PersonSuggestionReasonName = "name"
)

// Person represents a user-confirmed natural person grouping two or more cross-channel contact identities.
type Person struct {
	ID          base.PersonID `json:"id" gorm:"column:id;type:text;primaryKey;not null"`
	DisplayName string        `json:"displayName" gorm:"column:display_name;type:text;not null;default:''"`
	Note        string        `json:"note" gorm:"column:note;type:text;not null;default:''"`
	CreatedAt   time.Time     `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	UpdatedAt   time.Time     `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the persons table name.
func (Person) TableName() string { return "persons" }

// PersonAccount binds a canonical contact identity URI to at most one Person.
type PersonAccount struct {
	PersonID    base.PersonID `json:"personID" gorm:"column:person_id;type:text;not null;index:idx_person_accounts_person"`
	IdentityURI string        `json:"identityURI" gorm:"column:identity_uri;type:text;primaryKey;not null"`
	AddedAt     time.Time     `json:"addedAt" gorm:"column:added_at;type:time;not null"`
}

// TableName fixes the person_accounts table name.
func (PersonAccount) TableName() string { return "person_accounts" }

// PersonLinkExclusion persistently records a confirmed "not the same person" pair (always stored with URIA < URIB).
type PersonLinkExclusion struct {
	URIA        string    `json:"uriA" gorm:"column:uri_a;type:text;primaryKey;not null"`
	URIB        string    `json:"uriB" gorm:"column:uri_b;type:text;primaryKey;not null;index:idx_person_exclusions_uri_b"`
	Reason      string    `json:"reason" gorm:"column:reason;type:text;not null;default:''"`
	DismissedBy string    `json:"dismissedBy" gorm:"column:dismissed_by;type:text;not null;default:'human'"`
	CreatedAt   time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName fixes the person_link_exclusions table name.
func (PersonLinkExclusion) TableName() string { return "person_link_exclusions" }

// PersonUpdateInput updates mutable fields on an existing Person.
type PersonUpdateInput struct {
	DisplayName *string
	Note        *string
}

// PersonAccountView enriches a linked or suggested account with live directory display metadata.
type PersonAccountView struct {
	IdentityURI string
	ChannelID   base.ChannelID
	ChannelType string
	SourceID    string
	Name        string
	AvatarURL   string
	AddedAt     *time.Time
}

// PersonView represents a Person together with its authorized linked channel accounts.
type PersonView struct {
	ID          base.PersonID
	DisplayName string
	Note        string
	Accounts    []PersonAccountView
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// PersonMergeSuggestion represents a deterministic cross-channel merge candidate derived from synced contacts.
type PersonMergeSuggestion struct {
	Confidence     string
	Reason         string
	MatchedValue   string
	TargetPersonID base.PersonID
	Accounts       []PersonAccountView
}

// PersonAccountAdvisory warns when an Automation's frozen Senders list references a Person who has
// additional linked channel accounts not yet explicitly opted in.
type PersonAccountAdvisory struct {
	PersonID        base.PersonID
	DisplayName     string
	List            string // "allow" or "deny"
	MissingAccounts []PersonAccountView
}
