package model

// Mention is a mention confirmed by the source; names in the message body do not imply actual mentions.
type Mention struct {
	// ContactID is the mentioned contact ID confirmed by the source; empty if no ID is available.
	ContactID string `json:"contactID"`

	// Name is the mention's display name supplied by the source; it is not used to match contacts.
	Name string `json:"name"`

	// IsSelf indicates that the source confirms the mention targets the current Channel account.
	IsSelf bool `json:"isSelf"`

	// All indicates that the source confirms the mention targets all members; it is not inferred from the body.
	All bool `json:"all"`
}
