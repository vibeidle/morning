package model

import (
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// ModelProvider stores a model provider and its model declarations; API keys are stored in plaintext but only masks are returned publicly.
type ModelProvider struct {
	// ID is the reference name, immutable after creation and used in explicit provider/model references.
	ID string `json:"id" gorm:"column:id;type:text;primaryKey"`

	// Name is the display name.
	Name string `json:"name" gorm:"column:name;type:text;not null"`

	// Preset is the provider preset ID.
	Preset string `json:"preset" gorm:"column:preset;type:text;not null"`

	// Protocol is the wire protocol adapter determined by the preset.
	Protocol string `json:"protocol" gorm:"column:protocol;type:text;not null"`

	// BaseURL is the upstream API base URL.
	BaseURL string `json:"baseURL" gorm:"column:base_url;type:text;not null"`

	// APIKey is the plaintext key; empty means unconfigured. It is read only for upstream calls and excluded from execution snapshots.
	APIKey string `json:"-" gorm:"column:api_key;type:text;not null"`

	// Compat contains llm.Compat protocol compatibility options.
	Compat sqltype.JSON `json:"compat" gorm:"column:compat;type:json;not null"`

	// Disabled prevents execution; explicit connectivity checks remain allowed.
	Disabled bool `json:"disabled" gorm:"column:disabled;type:boolean;not null"`

	// Weight is the automatic selection weight; zero permits only explicit selection.
	Weight int64 `json:"weight" gorm:"column:weight;type:bigint;not null"`

	// Headers contains additional non-sensitive request headers.
	Headers sqltype.JSON `json:"headers" gorm:"column:headers;type:json;not null"`

	// Models contains llm.ModelConfig model declarations and capabilities.
	Models sqltype.JSON `json:"models" gorm:"column:models;type:json;not null"`

	// Source is empty for creation through the page or API; env means imported from environment variables at startup, with connection fields overwritten from the environment on every startup.
	Source string `json:"source" gorm:"column:source;type:text;not null"`

	// CreatedAt is the creation time in UTC.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`

	// UpdatedAt is the last modification time in UTC.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the standalone resource table name.
func (ModelProvider) TableName() string { return "modelproviders" }

// MaskKey returns a recognizable key mask: lengths of at least 16 preserve the first and last 4 characters with at least half masked; shorter keys are fully masked. Empty means unconfigured.
func MaskKey(key string) string {
	runes := []rune(key)
	if len(runes) == 0 {
		return ""
	}
	if len(runes) < 16 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:4]) + strings.Repeat("*", len(runes)-8) + string(runes[len(runes)-4:])
}
