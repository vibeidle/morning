// Package model defines durable script invocation receipts.
package model

import (
	"encoding/json/jsontext"
	"time"
)

// Record retains the full accepted input and outcome of one host-assigned call.
type Record struct {
	ID             string         `json:"id" gorm:"column:id;primaryKey;type:text"`
	RootID         string         `json:"rootID" gorm:"column:root_id;index;type:text;not null"`
	ParentID       string         `json:"parentID" gorm:"column:parent_id;type:text"`
	Owner          string         `json:"-" gorm:"column:owner;type:text;not null"`
	Name           string         `json:"name" gorm:"column:name;type:text;not null"`
	Input          string         `json:"input" gorm:"column:input;type:text;not null"`
	Definition     string         `json:"definition" gorm:"column:definition;type:text;not null"`
	Targets        jsontext.Value `json:"targets,omitzero" gorm:"-"`
	Output         string         `json:"output" gorm:"column:output;type:text;not null"`
	Status         string         `json:"status" gorm:"column:status;type:text;not null"`
	Error          string         `json:"error,omitempty" gorm:"column:error;type:text"`
	WriteAttempted bool           `json:"writeAttempted" gorm:"column:write_attempted;type:boolean;not null"`
	StartedAt      time.Time      `json:"startedAt" gorm:"column:started_at;type:time;not null"`
	FinishedAt     time.Time      `json:"finishedAt" gorm:"column:finished_at;type:time"`
}

func (Record) TableName() string { return "script_call_records" }
