package model

import (
	"encoding/json/jsontext"
)

// Contact is a source protocol value without local ownership or server-side remarks.
type Contact struct {
	// DisplayName is the final display name determined by the source.
	DisplayName string `json:"displayName"`

	// SortName is the sort key supplied by the source; receivers do not recalculate it.
	SortName string `json:"sortName"`

	// ID is the source record's original key, scoped by the currently registered account and parent resource.
	ID string `json:"id"`

	// Name is the source display name, not a unique contact identifier.
	Name string `json:"name"`

	// Remark is the contact remark set by the current account on the source platform.
	Remark string `json:"remark"`

	// AvatarURL is the avatar URL supplied by the source; storing the URL does not mean the image is cached.
	AvatarURL string `json:"avatarURL"`

	// Phones lists phone numbers, preserving leading zeros and original formatting; stored as a JSON array.
	Phones []string `json:"phones"`

	// Emails lists email addresses; stored as a JSON array.
	Emails []string `json:"emails"`

	// Company is the company name supplied by the source.
	Company string `json:"company"`

	// Department is the department name supplied by the source.
	Department string `json:"department"`

	// Job is the job title supplied by the source.
	Job string `json:"job"`

	// Signature is the personal signature from the source.
	Signature string `json:"signature"`

	// Country is the country in the source location, without inferring or converting region codes.
	Country string `json:"country"`

	// Province is the province or equivalent administrative division in the source location.
	Province string `json:"province"`

	// City is the city in the source location.
	City string `json:"city"`

	// IsContact is the contact relationship confirmed by the source; false does not distinguish unknown from explicitly not a contact.
	IsContact bool `json:"isContact"`

	// Labels lists source labels; stored as a JSON array.
	Labels []string `json:"labels"`

	// Payload is a source extension JSON object; omission means not provided.
	Payload jsontext.Value `json:"payload,omitzero"`
}
