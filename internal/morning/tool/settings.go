package tool

import (
	"context"
	"encoding/json/jsontext"
	"time"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

// Settings operates only on named system settings without exposing arbitrary database rows or environment variables.
type Settings interface {
	System(context.Context) (model.SystemSettings, error)
	RestartRequired(model.SystemSettings) bool
	ResetSystem(context.Context, string) error
}

// Defaults owns the default logical model for new Runs.
type Defaults interface {
	DefaultModel(context.Context) (string, error)
	SetDefaultModel(context.Context, string) error
}

// LANSharing owns the non-loopback listener switch.
type LANSharing interface {
	State() model.LANSharing
	SetEnabled(context.Context, bool) error
}

// Instance owns this morning instance's identity.
type Instance interface {
	Morning(context.Context) (model.Morning, error)
	RenameMorning(context.Context, string) (model.Morning, error)
}

// Audits reads diagnostic records shared with the HTTP audit pages.
type Audits interface {
	AgentSessions(context.Context, base.AgentSessionID, string, int) ([]agentmodel.Session, error)
	ToolCalls(context.Context, model.ToolCallFilter, model.Page) ([]model.ToolCall, error)
	AdmissionGaps(context.Context, *auth.Principal, model.Page) ([]model.EventGap, error)
}

// ScriptReceipts reads a script's original receipt with its nested calls for the current principal.
type ScriptReceipts interface {
	ScriptReceipt(context.Context, string) (jsontext.Value, error)
}

// SystemServices groups the owners behind the system domain; LAN may be nil when not configured.
type SystemServices struct {
	Settings  Settings
	Defaults  Defaults
	LAN       LANSharing
	Instance  Instance
	Audits    Audits
	Workspace interface {
		Receipt(context.Context, string) (model.WorkspaceWriteResult, error)
	}
	Scripts *Late[ScriptReceipts]
}

type systemInput struct {
	Op             string  `json:"op"`
	Kind           string  `json:"kind"`
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Enabled        *bool   `json:"enabled"`
	DefaultModelID *string `json:"defaultModelID"`
	ChannelID      string  `json:"channelID"`
	Tool           string  `json:"tool"`
	Status         string  `json:"status"`
	Cursor         string  `json:"cursor"`
	Limit          int     `json:"limit"`
}

type systemInfo struct {
	Version        string    `json:"version"`
	ServerTime     time.Time `json:"serverTime"`
	Timezone       string    `json:"timezone"`
	InstanceID     string    `json:"instanceID"`
	InstanceName   string    `json:"instanceName"`
	DefaultModelID string    `json:"defaultModelID"`
	LANSharing     *struct {
		Enabled       bool     `json:"enabled"`
		HTTPEnabled   bool     `json:"httpEnabled"`
		CanToggleHTTP bool     `json:"canToggleHTTP"`
		Port          int      `json:"port"`
		ReadOnly      bool     `json:"readOnly"`
		Reason        string   `json:"reason,omitempty"`
		PublicURL     string   `json:"publicURL"`
		LANURLs       []string `json:"lanURLs,omitempty"`
	} `json:"lanSharing,omitempty"`
	// JWTConfigured indicates a saved login signing key.
	JWTConfigured bool `json:"jwtConfigured"`
	// RestartRequired indicates persisted signing configuration not yet applied.
	RestartRequired bool `json:"restartRequired"`
}

type toolCallView struct {
	ID            base.ToolCallID `json:"id"`
	ChannelID     base.ChannelID  `json:"channelID"`
	Name          string          `json:"name"`
	CallerKind    string          `json:"callerKind"`
	CallerID      string          `json:"callerID,omitempty"`
	Status        string          `json:"status"`
	ErrorCode     string          `json:"errorCode,omitempty"`
	Error         string          `json:"error,omitempty"`
	ArgumentsSize int64           `json:"argumentsSize"`
	ResultSize    int64           `json:"resultSize"`
	StartedAt     time.Time       `json:"startedAt"`
	DurationMs    int64           `json:"durationMs"`
}

// SystemEntries exposes instance status, diagnostics and receipts, and named instance settings.
func SystemEntries(accounts Accounts, s SystemServices) []agenttool.Entry {
	info := func(ctx context.Context) (systemInfo, error) {
		value, err := s.Settings.System(ctx)
		if err != nil {
			return systemInfo{}, err
		}
		now := time.Now()
		out := systemInfo{Version: version.Current(), ServerTime: now, Timezone: now.Location().String(), JWTConfigured: value.JWTPrivateKey != "", RestartRequired: s.Settings.RestartRequired(value)}
		instance, err := s.Instance.Morning(ctx)
		if err != nil {
			return out, err
		}
		out.InstanceID, out.InstanceName = string(instance.ID), instance.Name
		if out.DefaultModelID, err = s.Defaults.DefaultModel(ctx); err != nil {
			return out, err
		}
		if s.LAN != nil {
			state := s.LAN.State()
			out.LANSharing = &struct {
				Enabled       bool     `json:"enabled"`
				HTTPEnabled   bool     `json:"httpEnabled"`
				CanToggleHTTP bool     `json:"canToggleHTTP"`
				Port          int      `json:"port"`
				ReadOnly      bool     `json:"readOnly"`
				Reason        string   `json:"reason,omitempty"`
				PublicURL     string   `json:"publicURL"`
				LANURLs       []string `json:"lanURLs,omitempty"`
			}{state.Enabled, state.HTTPEnabled, state.CanToggleHTTP, state.Port, state.ReadOnly, state.Reason, state.PublicURL, state.LANURLs}
		}
		return out, nil
	}
	return []agenttool.Entry{
		entry(accounts, builtin("system.info", "Read instance status", "Return the morning version, server time and timezone, instance ID and name, default model, LAN sharing state, public URL and reachable LAN addresses, whether a signing key is configured and whether a restart is pending. Never returns keys or environment variables.", true, true, 15, object(``), "version", "time", "timezone", "settings", "status", "lan"), func(ctx context.Context, _ Access, _ struct{}) (any, error) {
			return info(ctx)
		}),
		entry(accounts, builtin("system.audit", "Read diagnostics and receipts", "kind receipt reads a workspace write receipt by its requestID and kind script_receipt a script receipt with nested calls by receiptID: after a timeout or uncertain write, check the receipt before any retry. In the management chat, kind tool_calls pages Channel tool call records (filter by channelID, tool, status), agent_sessions pages agent execution sessions and event_gaps lists event retention gaps.", true, false, 15, object(`"kind":`+enum("receipt", "script_receipt", "tool_calls", "agent_sessions", "event_gaps")+`,"id":{"type":"string"},"channelID":{"type":"string"},"tool":{"type":"string"},"status":{"type":"string"},`+page, "kind"), "receipt", "logs", "history", "calls", "diagnostics", "outcome"), func(ctx context.Context, a Access, in systemInput) (any, error) {
			if (in.Kind == "receipt" || in.Kind == "script_receipt") != (in.ID != "") {
				return nil, agenttool.ArgumentFailure("id is required for receipt kinds only")
			}
			if in.Kind != "tool_calls" && (in.ChannelID != "" || in.Tool != "" || in.Status != "") {
				return nil, agenttool.ArgumentFailure("channelID, tool and status filter tool_calls")
			}
			switch in.Kind {
			case "receipt":
				if !a.principal.IsAdmin() {
					return nil, errors.ErrPermissionDenied
				}
				r, err := s.Workspace.Receipt(workspaceContext(ctx, a), in.ID)
				return r, workspaceToolError(err, false)
			case "script_receipt":
				scripts, ok := s.Scripts.Get()
				if !ok {
					return nil, errors.ErrUnavailable
				}
				return scripts.ScriptReceipt(ctx, in.ID)
			}
			if err := requireGlobal(a); err != nil {
				return nil, err
			}
			switch in.Kind {
			case "tool_calls":
				filter := model.ToolCallFilter{ChannelID: in.ChannelID, Name: in.Tool, Status: in.Status}
				rows, pagination, err := discoveryList("tool_calls", in.Cursor, "", in.Limit, func(p model.Page) ([]model.ToolCall, error) {
					return s.Audits.ToolCalls(ctx, filter, p)
				}, func(v model.ToolCall) string { return string(v.ID) })
				if err != nil {
					return nil, err
				}
				items := make([]toolCallView, 0, len(rows))
				for _, v := range rows {
					items = append(items, toolCallView{ID: v.ID, ChannelID: v.ChannelID, Name: v.Name, CallerKind: v.CallerKind, CallerID: v.CallerID, Status: v.Status, ErrorCode: v.ErrorCode, Error: v.Error, ArgumentsSize: v.ArgumentsSize, ResultSize: v.ResultSize, StartedAt: v.StartedAt.Local(), DurationMs: v.DurationMs})
				}
				return discoveryPage[toolCallView]{Items: items, Pagination: pagination}, nil
			case "agent_sessions":
				rows, pagination, err := discoveryList("agent_sessions", in.Cursor, "", in.Limit, func(p model.Page) ([]agentmodel.Session, error) {
					return s.Audits.AgentSessions(ctx, base.AgentSessionID(p.After), p.Before, p.Limit)
				}, func(v agentmodel.Session) string { return string(v.ID) })
				return discoveryPage[agentmodel.Session]{Items: rows, Pagination: pagination}, err
			case "event_gaps":
				rows, pagination, err := readDiscoveryList("event_gaps", in.Cursor, "", in.Limit, func(p model.Page) ([]model.EventGap, error) {
					return s.Audits.AdmissionGaps(ctx, a.principal, p)
				}, func(v model.EventGap) string { return v.Consumer }, func(string) bool { return true })
				return discoveryPage[model.EventGap]{Items: rows, Pagination: pagination}, err
			}
			return nil, invalidOp(in.Kind)
		}),
		withAtomicLock(entry(accounts, builtin("system.set", "Change instance settings", "op instance renames this instance (name); op lan_sharing turns the LAN listener on or off (enabled); op defaults sets defaultModelID (empty clears; an Automation's explicit model wins); op reset_jwt generates a new login signing key, applied after restart and invalidating existing logins and upload links, only at the user's explicit request.", false, true, 15, object(`"op":`+enum("instance", "lan_sharing", "defaults", "reset_jwt")+`,"name":{"type":"string"},"enabled":{"type":"boolean"},"defaultModelID":{"type":"string"}`, "op"), "rename", "lan", "default", "model", "jwt"), func(ctx context.Context, _ Access, in systemInput) (any, error) {
			misuse := func(allowed bool) error {
				if !allowed {
					return agenttool.ArgumentFailure("op instance takes name; lan_sharing takes enabled; defaults takes defaultModelID; reset_jwt takes nothing")
				}
				return nil
			}
			none := in.Name == "" && in.Enabled == nil && in.DefaultModelID == nil
			switch in.Op {
			case "instance":
				if err := misuse(in.Name != "" && in.Enabled == nil && in.DefaultModelID == nil); err != nil {
					return nil, err
				}
				if _, err := s.Instance.RenameMorning(ctx, in.Name); err != nil {
					return nil, err
				}
			case "lan_sharing":
				if err := misuse(in.Enabled != nil && in.Name == "" && in.DefaultModelID == nil); err != nil {
					return nil, err
				}
				if s.LAN == nil {
					return nil, errors.ErrUnavailable.New("LAN sharing is not configured")
				}
				if err := s.LAN.SetEnabled(ctx, *in.Enabled); err != nil {
					return nil, err
				}
			case "defaults":
				if err := misuse(in.DefaultModelID != nil && in.Name == "" && in.Enabled == nil); err != nil {
					return nil, err
				}
				if err := s.Defaults.SetDefaultModel(ctx, *in.DefaultModelID); err != nil {
					return nil, err
				}
			case "reset_jwt":
				if err := misuse(none); err != nil {
					return nil, err
				}
				if err := s.Settings.ResetSystem(ctx, model.SettingJWTPrivateKey); err != nil {
					return nil, err
				}
			default:
				return nil, invalidOp(in.Op)
			}
			return info(ctx)
		}), s.Defaults, "instance", "defaults", "reset_jwt"),
	}
}
