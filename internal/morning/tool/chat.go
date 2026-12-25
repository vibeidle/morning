package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChatConfiguration reuses built-in Chat session and configuration operations; ordinary Automations cannot reach them.
type ChatConfiguration interface {
	Config(context.Context) (model.ChatConfig, error)
	UpdateConfig(context.Context, string, model.ChatChanges) (model.ChatConfig, error)
	Sessions(context.Context, string, string, string, int) (model.ChatSessionPage, error)
	SessionsFiltered(context.Context, string, string, string, string, int) (model.ChatSessionPage, error)
	Session(context.Context, string) (model.ChatSession, error)
	CreateSession(context.Context, string, string, ...model.ChatSessionUpdate) (model.ChatSession, error)
	UpdateSession(context.Context, string, string, model.ChatSessionUpdate) (model.ChatSession, error)
	DeleteSession(context.Context, string, string) error
	CancelSession(context.Context, string, model.SessionRef) (bool, error)
	Messages(context.Context, model.MessageQuery) (model.ChatMessagePage, error)
}

// ChatEntries exposes built-in Chat questions, sessions and configuration to the morning management Chat.
func ChatEntries(accounts Accounts, chat ChatConfiguration) []agenttool.Entry {
	return []agenttool.Entry{
		{Definition: managementTool("ask_user", "assistant", "Ask user", "Ask the user 1-3 questions and wait. single/multi need 2-4 options; secret saves a credential into target and returns only a receipt.", true, model.QuestionSchema), Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
			a, err := authorize(ctx, accounts, true)
			if err != nil {
				return "", err
			}
			if !a.global || a.ChatSessionID == "" || a.ChatMessageID == "" {
				return "", errors.ErrPermissionDenied
			}
			var in model.QuestionInput
			if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
				return "", agenttool.Correctable(errors.ErrInvalidArgument)
			}
			if err := in.Validate(); err != nil {
				return "", agenttool.Correctable(err)
			}
			for _, q := range in.Questions {
				if q.Type == "secret" {
					if err := checkCall(ctx, SecretQuestionOperation, false); err != nil {
						return "", err
					}
					break
				}
			}
			return "", &agenttool.Deferred{Principal: a.Subject, SessionID: a.ChatSessionID, MessageID: a.ChatMessageID, Input: raw}
		}},
		entry(accounts, builtin("chat.list", "List Assistant sessions", "kind sessions (default) pages Assistant sessions newest-first, optionally by name keyword and/or botID; kind session reads sessionID; kind messages pages sessionID's messages (before/after cursor, keyword, start/end RFC3339); kind config reads the instance Assistant settings: defaults for new sessions (modelID, reasoning, fastMode) and instance runtime budgets for subsequent turns (recentMessages, maxSteps, timeoutSeconds). The first-turn tools are fixed: search, call, execute and ask_user.", true, true, 15, object(`"kind":`+enum("sessions", "session", "messages", "config")+`,"sessionID":{"type":"string"},"botID":{"type":"string"},"keyword":{"type":"string"},"start":{"type":"string"},"end":{"type":"string"},"before":{"type":"string"},`+page), "conversations", "history", "assistant", "settings", "threads"), func(ctx context.Context, _ Access, in chatInput) (any, error) {
			needsSession := in.Kind == "session" || in.Kind == "messages"
			if needsSession != (in.SessionID != "") || in.Kind != "messages" && (in.Start != "" || in.End != "") {
				return nil, agenttool.ArgumentFailure("sessionID is required for kind session and messages only; start and end apply to messages")
			}
			if in.BotID != nil && *in.BotID != "" && in.Kind != "" && in.Kind != "sessions" {
				return nil, agenttool.ArgumentFailure("botID filter applies only to kind sessions")
			}
			switch in.Kind {
			case "", "sessions":
				if in.Limit < 0 || in.Limit > 500 {
					return nil, agenttool.Correctable(errors.ErrInvalidArgument.New("limit must be between 1 and 500"))
				}
				limit := cmp.Or(in.Limit, 50)
				filterBot := ""
				if in.BotID != nil && *in.BotID != "" {
					if err := base.BotID(*in.BotID).Validate(); err != nil {
						return nil, agenttool.Correctable(err)
					}
					filterBot = *in.BotID
				}
				page, err := chat.SessionsFiltered(ctx, in.Cursor, in.Before, in.Keyword, filterBot, limit)
				if err != nil {
					return nil, err
				}
				items := make([]chatSessionOutput, 0, len(page.Items))
				for _, row := range page.Items {
					items = append(items, chatSessionValue(row))
				}
				return map[string]any{"items": items, "pagination": page.Pagination}, nil
			case "session":
				row, err := chat.Session(ctx, in.SessionID)
				if err != nil {
					return nil, err
				}
				return chatSessionValue(row), nil
			case "messages":
				q, err := messageQuery{SessionID: in.SessionID, Start: in.Start, End: in.End, After: in.Cursor, Before: in.Before, Limit: cmp.Or(in.Limit, 50), Keyword: in.Keyword}.query()
				if err != nil {
					return nil, agenttool.Correctable(err)
				}
				page, err := chat.Messages(ctx, q)
				if err != nil {
					return nil, err
				}
				items := make([]messageOutput, 0, len(page.Items))
				for _, row := range page.Items {
					items = append(items, messageValue(row.Message()))
				}
				return map[string]any{"items": items, "pagination": page.Pagination}, nil
			case "config":
				return chat.Config(ctx)
			}
			return nil, invalidOp(in.Kind)
		}),
		withAtomicLock(entry(accounts, builtin("chat.session", "Manage Assistant session", "op create opens a new empty Assistant session with optional name, botID, modelID, reasoning and fastMode; op update modifies sessionID's name, modelID, reasoning and/or fastMode (empty name resets title, empty modelID follows default, empty reasoning means Auto); op cancel stops sessionID's running turn and reports canceled=false when idle; op delete removes sessionID and its history. Never use cancel or delete on the current session unless the user asks.", false, true, 15, object(`"op":`+enum("create", "update", "cancel", "delete")+`,"sessionID":{"type":"string"},"botID":{"type":"string"},"name":{"type":"string"},"modelID":{"type":"string"},"reasoning":`+enum("", "off", "minimal", "low", "medium", "high", "xhigh", "max")+`,"fastMode":{"type":"boolean"}`, "op"), "conversation", "rename", "new", "stop", "remove"), func(ctx context.Context, a Access, in chatInput) (any, error) {
			hasSessionFields := in.Name != nil || in.ModelID != nil || in.Reasoning != nil || in.FastMode != nil || in.BotID != nil
			if in.Op != "create" && in.SessionID == "" || in.Op == "create" && in.SessionID != "" || (in.Op == "cancel" || in.Op == "delete") && hasSessionFields || in.Op == "update" && in.BotID != nil {
				return nil, agenttool.ArgumentFailure("create takes optional name/botID/modelID/reasoning/fastMode; update takes sessionID with at least one of name/modelID/reasoning/fastMode; cancel and delete take sessionID")
			}
			switch in.Op {
			case "create":
				var opts []model.ChatSessionUpdate
				if in.BotID != nil || in.ModelID != nil || in.Reasoning != nil || in.FastMode != nil {
					opts = append(opts, model.ChatSessionUpdate{BotID: in.BotID, ModelID: in.ModelID, Reasoning: in.Reasoning, FastMode: in.FastMode})
				}
				row, err := chat.CreateSession(ctx, a.Subject, *cmpPointer(in.Name), opts...)
				if err != nil {
					return nil, err
				}
				return chatSessionValue(row), nil
			case "update":
				if !hasSessionFields {
					return nil, agenttool.ArgumentFailure("update needs at least one of name, modelID, reasoning, or fastMode")
				}
				row, err := chat.UpdateSession(ctx, a.Subject, in.SessionID, model.ChatSessionUpdate{Name: in.Name, ModelID: in.ModelID, Reasoning: in.Reasoning, FastMode: in.FastMode})
				if err != nil {
					return nil, err
				}
				return chatSessionValue(row), nil
			case "cancel":
				canceled, err := chat.CancelSession(ctx, a.Subject, model.SessionRef{SessionID: in.SessionID})
				return map[string]any{"sessionID": in.SessionID, "canceled": canceled}, err
			case "delete":
				return map[string]any{"sessionID": in.SessionID, "deleted": true}, chat.DeleteSession(ctx, a.Subject, in.SessionID)
			}
			return nil, invalidOp(in.Op)
		}), chat, "create", "update"),
		withAtomicLock(entry(accounts, builtin("chat.config", "Update Assistant defaults", "Update instance Assistant settings (does not affect in-flight turns): modelID, reasoning (\"\", off, minimal, low, medium, high, xhigh, max) and fastMode set defaults for new sessions without changing already-snapshotted sessions; recentMessages, maxSteps and timeoutSeconds are instance runtime budgets applied to subsequent turns of all sessions (including existing ones). Replace only supplied fields; 0 restores a default. Read current values with chat.list kind config.", false, true, 15, object(`"modelID":{"type":"string"},"reasoning":`+enum("", "off", "minimal", "low", "medium", "high", "xhigh", "max")+`,"fastMode":{"type":"boolean"},"recentMessages":{"type":"integer","minimum":0,"maximum":10000},"maxSteps":{"type":"integer","minimum":0,"maximum":100},"timeoutSeconds":{"type":"integer","minimum":0,"maximum":86400}`), "assistant", "settings", "model", "defaults", "reasoning"), func(ctx context.Context, a Access, in chatInput) (any, error) {
			changes := model.ChatChanges{ModelID: in.ModelID, Reasoning: in.Reasoning, FastMode: in.FastMode, RecentMessages: in.RecentMessages, MaxSteps: in.MaxSteps, TimeoutSeconds: in.TimeoutSeconds}
			if changes == (model.ChatChanges{}) {
				return nil, agenttool.ArgumentFailure("Supply at least one setting")
			}
			return chat.UpdateConfig(ctx, a.Subject, changes)
		}), chat),
	}
}

type chatInput struct {
	// Op selects the chat.session action.
	Op string `json:"op"`
	// Kind selects the chat.list view.
	Kind string `json:"kind"`
	// SessionID identifies a built-in Chat session.
	SessionID string `json:"sessionID"`
	// BotID binds a newly created session to a Bot or filters chat.list kind=sessions.
	BotID *string `json:"botID"`
	// Name is a session title.
	Name *string `json:"name"`
	// Keyword filters sessions by name or messages by text.
	Keyword string `json:"keyword"`
	// Start and End bound messages by time.
	Start string `json:"start"`
	End   string `json:"end"`
	// Cursor continues forward; Before pages backward.
	Cursor string `json:"cursor"`
	Before string `json:"before"`
	// Limit bounds a page.
	Limit int `json:"limit"`
	// ModelID is the logical model; empty uses the instance default.
	ModelID *string `json:"modelID"`
	// Reasoning overrides the reasoning effort level; empty restores the model or provider default.
	Reasoning *string `json:"reasoning"`
	// FastMode toggles priority-speed mode.
	FastMode *bool `json:"fastMode"`
	// RecentMessages is the recent message count; zero uses the default.
	RecentMessages *int64 `json:"recentMessages"`
	// MaxSteps is the model turn limit; zero uses the default.
	MaxSteps *int64 `json:"maxSteps"`
	// TimeoutSeconds is the whole-turn limit in seconds; zero uses the default.
	TimeoutSeconds *int64 `json:"timeoutSeconds"`
}

type chatSessionOutput struct {
	ID              string         `json:"id"`
	BotID           string         `json:"botID,omitempty"`
	IndexingState   string         `json:"indexingState,omitempty"`
	Name            string         `json:"name"`
	ModelID         string         `json:"modelID"`
	Reasoning       string         `json:"reasoning"`
	FastMode        bool           `json:"fastMode"`
	ContactID       string         `json:"contactID"`
	GroupID         string         `json:"groupID"`
	LastMessageTime time.Time      `json:"lastMessageTime,omitzero"`
	Content         string         `json:"content"`
	Payload         jsontext.Value `json:"payload,omitzero"`
	Running         bool           `json:"running,omitempty"`
}

func chatSessionValue(v model.ChatSession) chatSessionOutput {
	return chatSessionOutput{
		ID:              v.ID,
		BotID:           v.BotID,
		IndexingState:   v.IndexingState,
		Name:            v.Name,
		ModelID:         v.ModelID,
		Reasoning:       v.Reasoning,
		FastMode:        v.FastMode,
		ContactID:       v.ContactID,
		GroupID:         v.GroupID,
		LastMessageTime: v.LastMessageTime.Local(),
		Content:         v.Content,
		Payload:         v.Payload.Bytes(),
		Running:         v.Running,
	}
}
