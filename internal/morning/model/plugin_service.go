package model

import (
	"time"

	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const (
	PluginServicePhaseStarting   = "starting"
	PluginServicePhaseRunning    = "running"
	PluginServicePhaseRestarting = "restarting"
	PluginServicePhaseStopped    = "stopped"
	PluginServicePhaseFailed     = "failed"

	PluginServiceDesiredRunning = "running"
	PluginServiceDesiredStopped = "stopped"
)

// PluginService persists a plugin-owned managed long-running subprocess specification and desired state.
type PluginService struct {
	Package        string       `json:"package" gorm:"column:package;type:text;primaryKey"`
	Name           string       `json:"name" gorm:"column:name;type:text;primaryKey"`
	ArgvJSON       sqltype.JSON `json:"-" gorm:"column:argv_json;type:json;not null"`
	EnvJSON        sqltype.JSON `json:"-" gorm:"column:env_json;type:json"`
	Cwd            string       `json:"cwd,omitempty" gorm:"column:cwd;type:text;not null;default:''"`
	DesiredState   string       `json:"desiredState" gorm:"column:desired_state;type:text;not null;default:'stopped'"`
	ApprovedDigest string       `json:"-" gorm:"column:approved_digest;type:text;not null;default:''"`
	CreatedAt      time.Time    `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	UpdatedAt      time.Time    `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName returns the physical table name for plugin managed services.
func (PluginService) TableName() string { return "plugin_services" }

// PluginServiceStatus projects the runtime and persisted state of one managed service without exposing env.
type PluginServiceStatus struct {
	Package        string     `json:"package"`
	Name           string     `json:"name"`
	Argv           []string   `json:"argv"`
	Cwd            string     `json:"cwd,omitempty"`
	DesiredState   string     `json:"desiredState"`
	Phase          string     `json:"phase"`
	Failure        string     `json:"failure,omitempty"`
	RestartCount   int        `json:"restartCount"`
	StartedAt      *time.Time `json:"startedAt,omitempty"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	DigestMismatch bool       `json:"digestMismatch,omitempty"`
}
