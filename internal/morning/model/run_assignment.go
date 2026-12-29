package model

import (
	"encoding/json/jsontext"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Opaque run_kind values passed through to workflow.Run without leaking business semantics into internal/workflow.
const (
	RunKindTrial      = "trial"
	RunKindAutomation = "automation"
	RunKindBot        = "bot"
	RunKindManual     = "manual"
	RunKindAnalysis   = "analysis"
)

// Priority classes for RunAssignment scheduling lanes.
const (
	PriorityForeground = "foreground"
	PriorityBackground = "background"
)

// ScanWindowEntry freezes one source session's confirmed incremental scan upper bound for scheduled polling.
type ScanWindowEntry struct {
	ChannelID base.ChannelID `json:"channelID"`
	SessionID string         `json:"sessionID"`
	EndMsgID  string         `json:"endMsgID"`
	EndTime   time.Time      `json:"endTime"`
}

// RunAssignment owns the accepted snapshot and lane position across process exits.
type RunAssignment struct {
	Sequence           int64               `json:"sequence" gorm:"column:sequence;primaryKey;autoIncrement;index:idx_assignment_lane,priority:3"`
	ID                 base.RunID          `json:"id" gorm:"column:id;type:text;not null;uniqueIndex"`
	AutomationID       base.TaskID         `json:"automationID" gorm:"column:automation_id;type:text;not null;index"`
	BotID              string              `json:"botID,omitempty" gorm:"column:bot_id;type:text;not null;default:'';index:idx_run_assignments_bot_id"`
	BotStopEpoch       int64               `json:"botStopEpoch,omitempty" gorm:"column:bot_stop_epoch;type:bigint;not null;default:0"`
	PriorityClass      string              `json:"priorityClass,omitempty" gorm:"column:priority_class;type:text;not null;default:'foreground'"`
	Lane               string              `json:"lane" gorm:"column:lane;type:text;not null;index:idx_assignment_lane,priority:1"`
	Subject            string              `json:"subject" gorm:"column:subject;type:text;not null"`
	RequestKey         string              `json:"requestKey" gorm:"column:request_key;type:text;not null"`
	InputDigest        string              `json:"inputDigest" gorm:"column:input_digest;type:text;not null"`
	OriginKind         string              `json:"originKind" gorm:"column:origin_kind;type:text;not null"`
	RunKind            string              `json:"runKind,omitempty" gorm:"column:run_kind;type:text;not null;default:''"`
	Title              string              `json:"title" gorm:"column:title;type:text;not null;default:''"`
	Summary            string              `json:"summary" gorm:"column:summary;type:text;not null;default:''"`
	SearchText         string              `json:"-" gorm:"column:search_text;type:text;not null;default:''"`
	Config             sqltype.JSON        `json:"config" gorm:"column:config;type:json;not null"`
	ScanWindowJSON     sqltype.JSON        `json:"scanWindow" gorm:"column:scan_window_json;type:json"`
	DeferredScan       bool                `json:"deferredScan,omitzero" gorm:"column:deferred_scan;type:boolean;not null;default:false"`
	WatermarkSettledAt *time.Time          `json:"watermarkSettledAt,omitempty" gorm:"column:watermark_settled_at;type:time"`
	Status             string              `json:"status" gorm:"column:status;type:text;not null;index;index:idx_assignment_lane,priority:2"`
	Reason             string              `json:"reason" gorm:"column:reason;type:text;not null"`
	AdmittedAt         time.Time           `json:"admittedAt" gorm:"column:admitted_at;type:time;not null"`
	ClaimedAt          time.Time           `json:"claimedAt" gorm:"column:claimed_at;type:time"`
	FinishedAt         time.Time           `json:"finishedAt" gorm:"column:finished_at;type:time"`
	ResultContentID    base.TraceContentID `json:"resultContentID" gorm:"column:result_content_id;type:text"`
	Recorded           bool                `json:"recorded" gorm:"column:recorded;type:boolean;not null"`
}

func (RunAssignment) TableName() string { return "run_assignments" }

type ChatRunDelivery struct {
	SessionID string     `json:"sessionID" gorm:"column:session_id;type:text;primaryKey"`
	RunID     base.RunID `json:"runID" gorm:"column:run_id;type:text;primaryKey"`
	Status    string     `json:"status" gorm:"column:status;type:text;not null;index"`
}

func (ChatRunDelivery) TableName() string { return "chat_run_deliveries" }

func (cfg RunConfig) ChatWakeOrigin() RunOrigin {
	origin := cfg.Origin
	if origin.Kind != RunOriginChat || origin.ChannelID != "" || origin.Subject == "" {
		return RunOrigin{}
	}
	if work := cfg.OneOff; work != nil {
		if work.ParentRunID != "" {
			return RunOrigin{}
		}
		origin.SessionID = work.ChatSessionID
	}
	return origin
}

type RunReceipt struct {
	RunID   base.RunID     `json:"runID"`
	Summary jsontext.Value `json:"summary"`
}

type OneOffRun struct {
	Receipt       RunReceipt `json:"receipt"`
	ParentRunID   base.RunID `json:"parentRunID,omitempty"`
	RootRunID     base.RunID `json:"rootRunID"`
	Depth         int        `json:"depth"`
	ChatSessionID string     `json:"chatSessionID,omitempty"`
}

// RunTitleFromConfig derives a language-neutral persisted title from the frozen RunConfig.
// Unnamed chat-originated runs stay empty so clients localize the generic label in the active UI language.
func RunTitleFromConfig(automationID, originKind string, cfg RunConfig) string {
	name := strings.TrimSpace(cfg.Name)
	if automationID != "" && name != "" {
		return name
	}
	if originKind == RunOriginChat {
		return ""
	}
	if cfg.Plugin != nil {
		if name != "" {
			return name
		}
		if pluginName := strings.TrimSpace(cfg.Plugin.Name); pluginName != "" {
			return pluginName
		}
	}
	return name
}

func (row RunAssignment) Run() execution.Run {
	maxParallel := 1
	channelID, sessionID := "", ""
	if !row.Config.IsSQLNull() {
		if cfg, err := row.Config.Decode[RunConfig](); err == nil {
			if cfg.MaxParallel > 0 {
				maxParallel = int(cfg.MaxParallel)
			}
			if row.OriginKind != RunOriginChat {
				channelID = string(cfg.Origin.ChannelID)
				sessionID = cfg.Origin.SessionID
				if channelID == "" && sessionID == "" && len(cfg.Sessions) == 1 {
					channelID = string(cfg.Sessions[0].ChannelID)
					sessionID = cfg.Sessions[0].SessionID
				}
			}
		}
	}
	return execution.Run{ID: row.ID, AutomationID: string(row.AutomationID), BotID: row.BotID, ChannelID: channelID, SessionID: sessionID, Config: row.Config, OriginKind: row.OriginKind, RunKind: row.RunKind, Title: row.Title, Summary: row.Summary, SearchText: row.SearchText, Status: row.Status, Error: row.Reason, FinishedAt: row.FinishedAt, ResultContentID: row.ResultContentID, MaxParallel: maxParallel, TotalSteps: -1}
}
