package model

// Mention is a mention confirmed by the source; names appearing in body text do not imply actual mentions.
type Mention struct {
	// ContactID is the mentioned contact ID confirmed by the source; empty when no ID is available.
	ContactID string `json:"contactID"`

	// Name is the mention display name from the source and is not used to match contacts.
	Name string `json:"name"`

	// IsSelf means the source confirms the mention targets the current Channel account.
	IsSelf bool `json:"isSelf"`

	// All means the source confirms the mention targets all members; it is not inferred from body text.
	All bool `json:"all"`
}
