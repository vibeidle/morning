package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChannelAdmin is the Channel management, directory and session surface used by the channel domain.
type ChannelAdmin interface {
	Sources
	Backups
	ListGroupMembers(context.Context, string, string, string, model.Page, bool) ([]model.GroupMember, int64, error)
	GetSubsession(context.Context, base.ChannelID, string, string) (model.Subsession, bool, error)
	CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error)
	IsOnline(base.ChannelID) bool
	ListTasks(base.ChannelID) []model.ChannelTask
	Sync(context.Context, string, bool) (int, error)
	DeleteRemoteChannel(context.Context, base.ChannelID) error
}

// channelInput holds the members of the channel domain tools; each tool's schema admits its own subset.
type channelInput struct {
	ChannelID      base.ChannelID `json:"channelID"`
	Op             string         `json:"op"`
	Kind           string         `json:"kind"`
	ID             string         `json:"id"`
	Keyword        string         `json:"keyword"`
	Flush          bool           `json:"flush"`
	SessionID      string         `json:"sessionID"`
	SubsessionID   string         `json:"subsessionID"`
	Filter         jsontext.Value `json:"filter,omitzero"`
	Name           *string        `json:"name"`
	Alias          *string        `json:"alias"`
	Comment        *string        `json:"comment"`
	Backup         *bool          `json:"backup"`
	Refresh        bool           `json:"refresh"`
	DeleteEntities bool           `json:"deleteEntities"`
	DeleteBackup   bool           `json:"deleteBackup"`
	Options        jsontext.Value `json:"options,omitzero"`
	Cursor         string         `json:"cursor"`
	Limit          int            `json:"limit"`
}

type channelSummary struct {
	channelOutput
	// AvatarURL is the source account avatar URL, included in single-account detail when present.
	AvatarURL string `json:"avatarURL,omitempty"`
	// Online reports a usable connection now; it is not inferred from stored data.
	Online bool `json:"online"`
	// Disabled marks a managed local Channel disabled in instance configuration.
	Disabled bool `json:"disabled,omitzero"`
	// Backup is the local message backup progress when backup is enabled.
	Backup *model.MessageBackup `json:"backup,omitempty"`
	// Tasks are the source's reported synchronization tasks.
	Tasks []model.ChannelTask `json:"tasks,omitempty"`
}

// ChannelEntries exposes connected accounts, their directories and sessions, and account maintenance.
func ChannelEntries(accounts Accounts, channels ChannelAdmin, agents *Late[LocalAgents]) []agenttool.Entry {
	summary := func(ctx context.Context, row model.Channel, detail bool) (channelSummary, error) {
		out := channelSummary{channelOutput: channelValue(row), Online: channels.IsOnline(row.ID)}
		if local, ok := agents.Get(); ok {
			out.Disabled = local.IsChannelDisabled(row.ID)
		}
		if !detail {
			return out, nil
		}
		out.AvatarURL = row.AvatarURL
		if row.MessageBackupEnabled {
			progress, err := channels.MessageBackupProgress(ctx, row.ID)
			if err != nil {
				return out, err
			}
			progress.UpdatedAt = progress.UpdatedAt.Local()
			out.Backup = &progress
		}
		out.Tasks = channels.ListTasks(row.ID)
		return out, nil
	}
	return []agenttool.Entry{
		entry(accounts, builtin("channel.list", "List connected accounts", "List connected accounts (Channels) in ascending ID order with online and disabled state, including offline ones. With channelID, return that account's detail (including avatarURL when present, message backup progress, and reported sync tasks). selfID is the account owner's platform identity; accountID is not a contact ID. Use the returned id as channelID elsewhere; continue with pagination.after_cursor as cursor.", true, true, 15, object(`"channelID":{"type":"string"},`+page), "accounts", "channels", "connections", "online", "backup", "sources"), func(ctx context.Context, _ Access, in channelInput) (any, error) {
			if in.ChannelID != "" {
				row, err := channels.GetChannel(ctx, string(in.ChannelID))
				if err != nil {
					return nil, err
				}
				return summary(ctx, row, true)
			}
			rows, pagination, err := discoveryList("ListChannels", in.Cursor, "", in.Limit, func(p model.Page) ([]model.Channel, error) { return channels.ListChannels(ctx, p) }, func(v model.Channel) string { return string(v.ID) })
			if err != nil {
				return nil, err
			}
			result := discoveryPage[channelSummary]{Pagination: pagination, Items: make([]channelSummary, 0, len(rows))}
			for _, row := range rows {
				item, err := summary(ctx, row, false)
				if err != nil {
					return nil, err
				}
				result.Items = append(result.Items, item)
			}
			return result, nil
		}),
		entry(accounts, builtin("channel.directory", "Find contacts and groups", "Read an account's synced directory, including offline. kind contacts or groups pages entries (keyword is a case-sensitive literal substring of name/remark, not IDs; clear cursor when changing keyword); with id, read one contact or group's detail (including profile fields or group announcement when present), and flush:true refreshes it from the source. kind members pages the members of group id. Directory IDs are never session IDs: find a contact's or group's session with channel.sessions filter {contactID|groupID}.", true, true, 15, object(`"channelID":{"type":"string"},"kind":`+enum("contacts", "groups", "members")+`,"id":{"type":"string"},"keyword":{"type":"string"},"flush":{"type":"boolean"},`+page, "channelID", "kind"), "contacts", "people", "groups", "members", "address", "book", "friends"), func(ctx context.Context, _ Access, in channelInput) (any, error) {
			if err := discoveryChannel(ctx, channels, in.ChannelID); err != nil {
				return nil, err
			}
			id := string(in.ChannelID)
			if in.ID != "" && !base.ValidKey(in.ID) {
				return nil, errors.ErrInvalidArgument
			}
			switch in.Kind {
			case "contacts":
				if in.ID != "" {
					row, err := channels.GetContact(ctx, id, in.ID, in.Flush)
					return contactDetailValue(row), err
				}
				var total int64
				rows, pagination, err := readDiscoveryList("ListContacts", in.Cursor, "", in.Limit, func(p model.Page) ([]model.Contact, error) {
					v, n, err := channels.ListContacts(ctx, id, model.ContactFilter{After: p.After, Before: p.Before, Limit: p.Limit, Keyword: in.Keyword})
					total = n
					return v, err
				}, func(v model.Contact) string { return model.DirectoryPosition(v.SortName, v.ID) }, model.ValidDirectoryPosition)
				if err != nil {
					return nil, err
				}
				result := discoveryPage[contactOutput]{Pagination: pagination, Items: make([]contactOutput, 0, len(rows)), Total: new(total)}
				for _, row := range rows {
					result.Items = append(result.Items, contactValue(row))
				}
				return result, nil
			case "groups":
				if in.ID != "" {
					row, err := channels.GetGroup(ctx, id, in.ID, in.Flush)
					return groupDetailValue(row), err
				}
				var total int64
				rows, pagination, err := readDiscoveryList("ListGroups", in.Cursor, "", in.Limit, func(p model.Page) ([]model.Group, error) {
					v, n, err := channels.ListGroups(ctx, id, model.GroupFilter{After: p.After, Before: p.Before, Limit: p.Limit, Keyword: in.Keyword})
					total = n
					return v, err
				}, func(v model.Group) string { return model.DirectoryPosition(v.SortName, v.ID) }, model.ValidDirectoryPosition)
				if err != nil {
					return nil, err
				}
				result := discoveryPage[groupOutput]{Pagination: pagination, Items: make([]groupOutput, 0, len(rows)), Total: new(total)}
				for _, row := range rows {
					result.Items = append(result.Items, groupValue(row))
				}
				return result, nil
			case "members":
				if in.ID == "" || in.Keyword != "" {
					return nil, agenttool.ArgumentFailure("members needs the group id and takes no keyword")
				}
				var total int64
				refresh := in.Flush
				rows, pagination, err := readDiscoveryList("ListGroupMembers", in.Cursor, "", in.Limit, func(p model.Page) ([]model.GroupMember, error) {
					v, n, err := channels.ListGroupMembers(ctx, id, in.ID, "", p, refresh)
					total, refresh = n, false
					return v, err
				}, func(v model.GroupMember) string { return model.DirectoryPosition(v.SortName, v.ContactID) }, model.ValidDirectoryPosition)
				if err != nil {
					return nil, err
				}
				return discoveryPage[model.GroupMember]{Pagination: pagination, Items: rows, Total: new(total)}, nil
			}
			return nil, invalidOp(in.Kind)
		}),
		entry(accounts, builtin("channel.sessions", "Find sessions", "Page an account's actual sessions; sessionID reads one session with its source-declared contactID/groupID, and subsessionID one of its subsessions. filter is the source-declared session.list filter, e.g. {groupID} or {contactID} for exact association lookup before paging (keys combine with AND); if the source reports it unsupported, page without filter, since an incomplete scan cannot prove absence. Offline sources read existing backups with an empty filter only. Never derive a sessionID from a contact or group ID; clear cursor when changing filter.", true, true, 15, object(`"channelID":{"type":"string"},"sessionID":{"type":"string"},"subsessionID":{"type":"string"},"filter":{"type":"object"},`+page, "channelID"), "conversations", "chats", "threads", "dialogs", "group", "contact"), func(ctx context.Context, _ Access, in channelInput) (any, error) {
			if err := discoveryChannel(ctx, channels, in.ChannelID); err != nil {
				return nil, err
			}
			if in.SessionID != "" {
				if !base.ValidKey(in.SessionID) || len(in.Filter) > 0 || in.Cursor != "" {
					return nil, errors.ErrInvalidArgument
				}
				if in.SubsessionID != "" {
					row, found, err := channels.GetSubsession(ctx, in.ChannelID, in.SessionID, in.SubsessionID)
					if err == nil && !found {
						err = errors.ErrNotFound
					}
					return row, err
				}
				row, err := channels.GetSession(ctx, in.ChannelID, in.SessionID)
				return sessionValue(row), err
			}
			if in.SubsessionID != "" {
				return nil, agenttool.ArgumentFailure("subsessionID requires sessionID")
			}
			page, err := channels.ListSessions(ctx, in.ChannelID, in.Cursor, "", string(in.Filter), in.Limit)
			if err != nil {
				return nil, err
			}
			result := discoveryPage[sessionOutput]{Items: make([]sessionOutput, 0, len(page.Items)), Pagination: page.Pagination, Total: page.Total}
			for _, row := range page.Items {
				result.Items = append(result.Items, sessionValue(row))
			}
			return result, nil
		}),
		entry(accounts, builtin("channel.session_act", "Start or cancel a session", "op create asks the source to open a new session (optional name and source options) and returns its ID; op cancel stops the source's current reply in sessionID and reports canceled=false when nothing runs. Completed side effects are not rolled back. Requires write permission on the Channel.", false, true, 30, object(`"op":`+enum("create", "cancel")+`,"channelID":{"type":"string"},"sessionID":{"type":"string"},"name":{"type":"string"},"options":{"type":"object"}`, "op", "channelID"), "new", "stop", "abort", "open"), func(ctx context.Context, a Access, in channelInput) (any, error) {
			if err := discoveryChannel(ctx, channels, in.ChannelID); err != nil {
				return nil, err
			}
			var name string
			var args any
			switch in.Op {
			case "create":
				if in.SessionID != "" {
					return nil, agenttool.ArgumentFailure("create takes name and options only")
				}
				name = channelclient.ToolSessionCreate
				args = struct {
					Name    string         `json:"name,omitempty"`
					Options jsontext.Value `json:"options,omitzero"`
				}{*cmpPointer(in.Name), in.Options}
			case "cancel":
				if !base.ValidKey(in.SessionID) || in.Name != nil || len(in.Options) > 0 {
					return nil, agenttool.ArgumentFailure("cancel takes sessionID only")
				}
				name, args = channelclient.ToolSessionCancel, map[string]string{"sessionID": in.SessionID}
			default:
				return nil, invalidOp(in.Op)
			}
			if a.principal == nil || !a.principal.CanCallTool(string(in.ChannelID), false) {
				return nil, errors.ErrPermissionDenied
			}
			raw, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			caller := model.ToolCallerFrom(ctx)
			result, err := channels.CallTool(auth.WithPrincipal(ctx, a.principal), model.ToolInvocation{CallID: hostCallID(ctx), ChannelID: in.ChannelID, Name: name, Arguments: raw, CallerKind: caller.Kind, CallerID: caller.ID}, nil)
			if err != nil {
				return nil, err
			}
			return result, nil
		}),
		entry(accounts, builtin("channel.manage", "Maintain an account", "op update sets the owner name, local alias, comment, or backup (true enables a separate local message backup and backfills history; false pauses it and keeps data). op sync pulls directory and session changes from the source now (refresh:true refetches everything). op delete_backup disables backup and deletes its local copy without touching source messages. op delete removes an offline local or remote Channel (deleteEntities:true also deep-purges L2 people/group records; deleteBackup:true removes local backup files; op delete_remote is kept as a compatible alias).", false, true, 30, object(`"op":`+enum("update", "sync", "delete_backup", "delete", "delete_remote")+`,"channelID":{"type":"string"},"name":{"type":"string"},"alias":{"type":"string"},"comment":{"type":"string"},"backup":{"type":"boolean"},"refresh":{"type":"boolean"},"deleteEntities":{"type":"boolean"},"deleteBackup":{"type":"boolean"}`, "op", "channelID"), "rename", "alias", "sync", "backup", "configure", "refresh", "delete"), func(ctx context.Context, _ Access, in channelInput) (any, error) {
			if err := in.ChannelID.Validate(); err != nil {
				return nil, err
			}
			changes := in.Name != nil || in.Alias != nil || in.Comment != nil || in.Backup != nil
			switch in.Op {
			case "update":
				if !changes || in.Refresh || in.DeleteEntities || in.DeleteBackup {
					return nil, agenttool.ArgumentFailure("update needs name, alias, comment or backup")
				}
				row, err := channels.UpdateChannel(ctx, in.ChannelID, model.ChannelChanges{Name: in.Name, Alias: in.Alias, Comment: in.Comment, MessageBackupEnabled: in.Backup})
				if err != nil {
					return nil, err
				}
				return summary(ctx, row, false)
			case "sync":
				if changes || in.DeleteEntities || in.DeleteBackup {
					return nil, errors.ErrInvalidArgument
				}
				count, err := channels.Sync(ctx, string(in.ChannelID), in.Refresh)
				return map[string]any{"channelID": in.ChannelID, "synced": count}, err
			case "delete_backup":
				if changes || in.Refresh || in.DeleteEntities || in.DeleteBackup {
					return nil, errors.ErrInvalidArgument
				}
				err := channels.DeleteMessageBackup(ctx, in.ChannelID)
				return map[string]any{"channelID": in.ChannelID, "deleted": err == nil}, err
			case "delete", "delete_remote":
				if changes || in.Refresh {
					return nil, errors.ErrInvalidArgument
				}
				type channelDeleterWithOptions interface {
					DeleteChannelWithOptions(context.Context, base.ChannelID, model.DeleteRemoteChannelOptions) error
				}
				var err error
				if deleter, ok := channels.(channelDeleterWithOptions); ok {
					err = deleter.DeleteChannelWithOptions(ctx, in.ChannelID, model.DeleteRemoteChannelOptions{
						DeleteEntities: in.DeleteEntities,
						DeleteBackup:   in.DeleteBackup,
					})
				} else {
					err = channels.DeleteRemoteChannel(ctx, in.ChannelID)
				}
				return map[string]any{"channelID": in.ChannelID, "deleted": err == nil}, err
			}
			return nil, invalidOp(in.Op)
		}),
	}
}

func cmpPointer(value *string) *string {
	if value == nil {
		return new("")
	}
	return value
}

func channelValue(row model.Channel) channelOutput {
	return channelOutput{MessageBackupEnabled: row.MessageBackupEnabled, ID: row.ID, ChannelType: row.ChannelType, AccountID: row.AccountID, SelfID: row.SelfID, Name: row.Name, Alias: row.Alias, DisplayName: row.DisplayName, MorningID: row.MorningID, Comment: row.Comment}
}

// LocalAgents supervises the local coding-agent collectors.
type LocalAgents interface {
	List(context.Context) ([]model.LocalAgentStatus, error)
	SetEnabled(context.Context, string, bool) (model.LocalAgentStatus, error)
	IsChannelDisabled(base.ChannelID) bool
}

// LocalAgentEntries exposes the manageable local coding agents; the service is bound after startup.
func LocalAgentEntries(accounts Accounts, agents *Late[LocalAgents]) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("local_agent.list", "List local coding agents", "List the supported local coding agents (claude, codex, pi, agy) with detected source path, enabled flag, allocated Channel ID and live collector state. Reading never creates directories or indexes history.", true, true, 15, object(``), "claude", "codex", "pi", "agy", "antigravity", "collector", "history"), func(ctx context.Context, _ Access, _ struct{}) (any, error) {
			local, ok := agents.Get()
			if !ok {
				return nil, errors.ErrUnavailable
			}
			return local.List(ctx)
		}),
		entry(accounts, builtin("local_agent.set", "Enable a local coding agent", "Enable or disable collecting one local coding agent's session history as a Channel. Disabling stops the collector and keeps collected data.", false, true, 15, object(`"agent":`+enum("claude", "codex", "pi", "agy")+`,"enabled":{"type":"boolean"}`, "agent", "enabled"), "claude", "codex", "pi", "agy", "antigravity", "collector", "enable", "disable"), func(ctx context.Context, _ Access, in struct {
			Agent   string `json:"agent"`
			Enabled bool   `json:"enabled"`
		}) (any, error) {
			local, ok := agents.Get()
			if !ok {
				return nil, errors.ErrUnavailable
			}
			return local.SetEnabled(ctx, in.Agent, in.Enabled)
		}),
	}
}
