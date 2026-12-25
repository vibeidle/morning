package http

import (
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

// AttentionQuery binds query parameters for GET /api/v1/attention.
type AttentionQuery struct {
	Bucket string `form:"bucket"`
	BotID  string `form:"botID"`
	Q      string `form:"q"`
	Cursor string `form:"cursor"`
	Limit  int    `form:"limit"`
}

// AttentionCountsResp reports live counts for all four pending attention buckets and their sum.
type AttentionCountsResp struct {
	All       int `json:"all"`
	Outbox    int `json:"outbox"`
	Action    int `json:"action"`
	Question  int `json:"question"`
	Attention int `json:"attention"`
}

// AutomationAlertResp projects an expired once Automation needing attention.
type AutomationAlertResp struct {
	AutomationID  string    `json:"automationID" binding:"required"`
	Name          string    `json:"name" binding:"required"`
	BotID         string    `json:"botID,omitempty"`
	BotName       string    `json:"botName,omitempty"`
	Trigger       string    `json:"trigger" binding:"required"`
	AlertKind     string    `json:"alertKind" binding:"required" enums:"expired_once"`
	ScheduleError string    `json:"scheduleError,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt" binding:"required"`
}

// AttentionItemResp represents one projected item across Outbox, pending actions, Chat approvals, Chat questions, alerts, or resolved history.
type AttentionItemResp struct {
	ID              string                   `json:"id" binding:"required"`
	Bucket          string                   `json:"bucket" binding:"required" enums:"outbox,action,question,attention,resolved"`
	Kind            string                   `json:"kind" binding:"required"`
	Title           string                   `json:"title" binding:"required"`
	Summary         string                   `json:"summary,omitempty"`
	Status          string                   `json:"status" binding:"required"`
	BotID           string                   `json:"botID,omitempty"`
	BotName         string                   `json:"botName,omitempty"`
	AutomationID    string                   `json:"automationID,omitempty"`
	AutomationName  string                   `json:"automationName,omitempty"`
	RunID           string                   `json:"runID,omitempty"`
	SessionID       string                   `json:"sessionID,omitempty"`
	CreatedAt       time.Time                `json:"createdAt" binding:"required"`
	UpdatedAt       time.Time                `json:"updatedAt" binding:"required"`
	Outbox          *OutboxTaskResp          `json:"outbox,omitempty"`
	PendingAction   *PendingActionResp       `json:"pendingAction,omitempty"`
	ChatApproval    *ChatApprovalResp        `json:"chatApproval,omitempty"`
	ChatQuestion    *ChatQuestionResp        `json:"chatQuestion,omitempty"`
	AutomationAlert *AutomationAlertResp     `json:"automationAlert,omitempty"`
	Targets         []OutboxTargetDetailResp `json:"targets,omitempty"`
}

// AttentionResp is the unified read-only projection response for GET /api/v1/attention.
type AttentionResp struct {
	Counts     AttentionCountsResp `json:"counts" binding:"required"`
	Truncated  bool                `json:"truncated"`
	Items      []AttentionItemResp `json:"items" binding:"required"`
	NextCursor string              `json:"nextCursor,omitempty"`
}

func attentionResp(res model.AttentionResult) AttentionResp {
	items := make([]AttentionItemResp, 0, len(res.Items))
	for _, it := range res.Items {
		item := AttentionItemResp{
			ID:             it.ID,
			Bucket:         it.Bucket,
			Kind:           it.Kind,
			Title:          it.Title,
			Summary:        it.Summary,
			Status:         it.Status,
			BotID:          it.BotID,
			BotName:        it.BotName,
			AutomationID:   it.AutomationID,
			AutomationName: it.AutomationName,
			RunID:          it.RunID,
			SessionID:      it.SessionID,
			CreatedAt:      it.CreatedAt.Local(),
			UpdatedAt:      it.UpdatedAt.Local(),
		}
		if it.Outbox != nil {
			ob := NewOutboxTaskResp(*it.Outbox)
			applyOutboxHydration(&ob, res.OutboxHydration)
			item.Outbox = &ob
			if len(it.OutboxTargets) > 0 {
				tgts := make([]OutboxTargetDetailResp, len(it.OutboxTargets))
				for i, tgt := range it.OutboxTargets {
					tgts[i] = NewHydratedOutboxTargetDetailResp(tgt, res.OutboxHydration)
				}
				item.Targets = tgts
			} else if len(ob.Targets) > 0 {
				item.Targets = ob.Targets
			}
		}
		if it.PendingAction != nil {
			pa := pendingActionResp(*it.PendingAction)
			item.PendingAction = &pa
		}
		if it.ChatApproval != nil {
			ca := chatApprovalResp(*it.ChatApproval)
			item.ChatApproval = &ca
		}
		if it.ChatQuestion != nil {
			cq := chatQuestionResp(*it.ChatQuestion)
			item.ChatQuestion = &cq
		}
		if it.AutomationAlert != nil {
			al := AutomationAlertResp{
				AutomationID:  string(it.AutomationAlert.AutomationID),
				Name:          it.AutomationAlert.Name,
				BotID:         string(it.AutomationAlert.BotID),
				BotName:       it.AutomationAlert.BotName,
				Trigger:       it.AutomationAlert.Trigger,
				AlertKind:     it.AutomationAlert.AlertKind,
				ScheduleError: it.AutomationAlert.ScheduleError,
				UpdatedAt:     it.AutomationAlert.UpdatedAt.Local(),
			}
			item.AutomationAlert = &al
		}
		items = append(items, item)
	}
	return AttentionResp{
		Counts: AttentionCountsResp{
			All:       res.Counts.All,
			Outbox:    res.Counts.Outbox,
			Action:    res.Counts.Action,
			Question:  res.Counts.Question,
			Attention: res.Counts.Attention,
		},
		Truncated:  res.Truncated,
		Items:      items,
		NextCursor: res.NextCursor,
	}
}
