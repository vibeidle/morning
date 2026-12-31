package model

import (
	"time"
)

// LibraryRowMeta is optional host-owned attribution.
type LibraryRowMeta struct {
	// CreatedAt is host-recorded creation time.
	CreatedAt time.Time `json:"createdAt"`
	// UpdatedAt is the latest value-write time.
	UpdatedAt time.Time `json:"updatedAt"`
	// CreatedBy is the original principal.
	CreatedBy string `json:"createdBy"`
	// UpdatedBy is the latest principal.
	UpdatedBy string `json:"updatedBy"`
}
