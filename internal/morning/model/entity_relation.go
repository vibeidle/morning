package model

import (
	"strings"
	"time"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	RelationCategoryReferrer    = "referrer"
	RelationCategoryColleague   = "colleague"
	RelationCategoryPartner     = "partner"
	RelationCategoryManager     = "manager"
	RelationCategoryMirrorGroup = "mirror_group"
	RelationCategorySubGroup    = "sub_group"
	RelationCategoryCustom      = "custom"

	RelationDirectionOutgoing  = "outgoing"
	RelationDirectionIncoming  = "incoming"
	RelationDirectionSymmetric = "symmetric"

	MaxRelationLabelRunes = 32
	MaxRelationNoteRunes  = 500
)

// EntityRelation stores a lightweight bidirectional relationship between two distinct canonical identity URIs.
type EntityRelation struct {
	ID           base.RelationID `json:"id" gorm:"column:id;type:text;primaryKey;not null"`
	SourceURI    string          `json:"sourceURI" gorm:"column:source_uri;type:text;not null;index:idx_entity_relations_source"`
	TargetURI    string          `json:"targetURI" gorm:"column:target_uri;type:text;not null;index:idx_entity_relations_target"`
	Category     string          `json:"category" gorm:"column:category;type:text;not null"`
	ForwardLabel string          `json:"forwardLabel" gorm:"column:forward_label;type:text;not null;default:''"`
	ReverseLabel string          `json:"reverseLabel" gorm:"column:reverse_label;type:text;not null;default:''"`
	Note         string          `json:"note" gorm:"column:note;type:text;not null;default:''"`
	CreatedBy    string          `json:"createdBy" gorm:"column:created_by;type:text;not null;default:'human'"`
	CreatedAt    time.Time       `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	UpdatedAt    time.Time       `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the entity_relations table name.
func (EntityRelation) TableName() string { return "entity_relations" }

// IsSymmetricRelationCategory reports whether category is a symmetric preset where endpoint order is canonicalized.
func IsSymmetricRelationCategory(category string) bool {
	switch category {
	case RelationCategoryColleague, RelationCategoryPartner, RelationCategoryMirrorGroup:
		return true
	default:
		return false
	}
}

// IsDirectedRelationCategory reports whether category is a directed preset preserving semantic direction.
func IsDirectedRelationCategory(category string) bool {
	switch category {
	case RelationCategoryReferrer, RelationCategoryManager, RelationCategorySubGroup:
		return true
	default:
		return false
	}
}

// ValidRelationCategory reports whether category is a supported relation category.
func ValidRelationCategory(category string) bool {
	return IsSymmetricRelationCategory(category) || IsDirectedRelationCategory(category) || category == RelationCategoryCustom
}

// NormalizeRelationLabel trims and validates a custom relation label (1..32 runes, valid UTF-8, no NUL).
func NormalizeRelationLabel(raw string) (string, error) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return "", errors.ErrInvalidArgument.New("Relation label must be valid UTF-8 without NUL bytes")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.ErrInvalidArgument.New("Custom relation requires non-empty forwardLabel and reverseLabel")
	}
	if utf8.RuneCountInString(trimmed) > MaxRelationLabelRunes {
		return "", errors.ErrInvalidArgument.New("Relation label exceeds maximum length of 32 characters")
	}
	return trimmed, nil
}

// ValidateRelationNote validates an optional relation note (0..500 runes, valid UTF-8, no NUL).
func ValidateRelationNote(note string) error {
	if !utf8.ValidString(note) || strings.ContainsRune(note, 0) {
		return errors.ErrInvalidArgument.New("Relation note must be valid UTF-8 without NUL bytes")
	}
	if utf8.RuneCountInString(note) > MaxRelationNoteRunes {
		return errors.ErrInvalidArgument.New("Relation note exceeds maximum length of 500 characters")
	}
	return nil
}

// EntityRelationCreateInput carries normalized write arguments for creating an entity relation.
type EntityRelationCreateInput struct {
	SourceURI    string
	TargetURI    string
	Category     string
	ForwardLabel string
	ReverseLabel string
	Note         string
	CreatedBy    string
}

// EntityRelationPeer summarizes the opposite visible subject of a projected relation edge.
type EntityRelationPeer struct {
	IdentityURI  string
	PersonID     base.PersonID
	Kind         string
	ChannelID    base.ChannelID
	ChannelType  string
	SourceID     string
	Name         string
	AvatarURL    string
	AccountCount int
}

// EntityRelationView is one deduplicated, authorization-filtered bidirectional relation projected from the queried subject's perspective.
type EntityRelationView struct {
	RelationIDs   []base.RelationID
	Category      string
	Direction     string
	Label         string
	ReverseLabel  string
	Note          string
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Peer          EntityRelationPeer
	ViaAccountURI string
}

// EntityRelationsResult wraps projected visible relations for GET /api/v1/identities/relations.
type EntityRelationsResult struct {
	Scope string
	Items []EntityRelationView
	Total int
}
