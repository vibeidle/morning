package model

import (
	"fmt"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Skill source constants classify where a Skill definition originates.
const (
	SkillSourceBuiltin = "builtin"
	SkillSourceUser    = "user"
	SkillSourceAgent   = "agent"
	SkillSourcePlugin  = "plugin"
	SkillSourceChannel = "channel"
)

// Skill stores a reusable method with a canonical ID.
type Skill struct {
	// ID is a globally unique canonical ID: bare semantic ID, <package>.<local>, or channel.<channelID>.<local>.
	ID base.SkillID `json:"id" gorm:"column:id;type:text;primaryKey"`

	// Name is the display name; duplicates are allowed, and renaming does not affect references.
	Name string `json:"name" gorm:"column:name;type:text;not null"`

	// Description describes the method's purpose and may be empty.
	Description string `json:"description" gorm:"column:description;type:text;not null"`

	// Content contains the method text, examples, and evaluation criteria.
	Content string `json:"content" gorm:"column:content;type:text;not null"`

	// Source identifies where the Skill comes from: builtin, user, agent, plugin, or channel.
	Source string `json:"source" gorm:"column:source;type:text;not null;default:'user'"`

	// Disabled excludes the Skill from new prompt resolution and Agent catalog discovery without deleting it.
	Disabled bool `json:"disabled" gorm:"column:disabled;type:boolean;not null;default:false"`

	// Overridden indicates whether a built-in Skill has customized Name, Description, or Content in storage.
	Overridden bool `json:"overridden" gorm:"-"`

	// Origin is the human-readable external source name (plugin package name or Channel display name).
	Origin string `json:"origin,omitempty" gorm:"-"`

	// OriginID is the stable external source identity (plugin package name or Channel ID).
	OriginID string `json:"originID,omitempty" gorm:"-"`

	// ReadOnly indicates whether the Skill content is owned by an external source and cannot be edited or deleted locally.
	ReadOnly bool `json:"readOnly" gorm:"-"`

	// Offline indicates whether a Channel Skill is currently served from its persisted snapshot while the Channel is offline.
	Offline bool `json:"offline,omitempty" gorm:"-"`

	// CreatedAt is the creation time.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`

	// UpdatedAt is the last modification time and is not used for version comparison.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the table name.
func (Skill) TableName() string { return "skills" }

// SkillSectionHeadingPrefix marks the start of each Skill section appended to system instructions.
const SkillSectionHeadingPrefix = "\n\n## Skill: "

// SkillSection formats a Skill as a system-instruction section shared by Automations, Chat, and bot.ask.
func SkillSection(skill Skill) string {
	return fmt.Sprintf("%s%s (%s)\n%s", SkillSectionHeadingPrefix, skill.Name, skill.ID, skill.Content)
}

// Tool stores only configured instances of new tools.
type Tool struct {
	// ID is the instance's semantic ID, such as notify_ops; it must not duplicate a built-in executable tool or template name.
	ID base.ToolID `json:"id" gorm:"column:id;type:text;primaryKey"`

	// Template is an implementation template ID, such as httptool; it must reference a registered capability. Tool instances cannot inherit from other instances.
	Template string `json:"template" gorm:"column:template;type:text;not null;index"`

	// Name is the display name; duplicates are allowed.
	Name string `json:"name" gorm:"column:name;type:text;not null"`

	// Description describes the instance's purpose so users and models can select it.
	Description string `json:"description" gorm:"column:description;type:text;not null"`

	// Config is the required configuration object for Definition.ConfigSchema; the template owns its fields.
	Config sqltype.JSON `json:"config" gorm:"column:config;type:json;not null"`

	// CreatedAt is the creation time.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`

	// UpdatedAt is the last modification time.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the table name.
func (Tool) TableName() string { return "tools" }
