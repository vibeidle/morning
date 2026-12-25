package mcp

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"path"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/platform"
)

// PlatformBackend adapts Morning's HTTP/Unix-socket platform client to the MCP Backend interface.
type PlatformBackend struct {
	client *platform.Client
}

// NewPlatformBackend wraps a platform.Client for use by Morning's MCP server.
func NewPlatformBackend(client *platform.Client) *PlatformBackend {
	return &PlatformBackend{client: client}
}

// ListChannels fetches one page of visible Channels from GET /api/v1/channels.
func (b *PlatformBackend) ListChannels(ctx context.Context, limit int, after, before string) (ChannelListOutput, error) {
	page, err := b.client.Channels(ctx, platform.PageOptions{Limit: limit, After: after, Before: before})
	if err != nil {
		return ChannelListOutput{}, err
	}
	items := make([]Channel, 0, len(page.Items))
	for _, ch := range page.Items {
		items = append(items, Channel{
			ID:                   ch.ID,
			MorningID:            ch.MorningID,
			MorningName:          ch.MorningName,
			Remote:               ch.Remote,
			Type:                 ch.Type,
			Name:                 ch.Name,
			Alias:                ch.Alias,
			DisplayName:          ch.DisplayName,
			AccountID:            ch.AccountID,
			SelfID:               ch.SelfID,
			AvatarURL:            ch.AvatarURL,
			Comment:              ch.Comment,
			Online:               ch.Online,
			Disabled:             ch.Disabled,
			MessageBackupEnabled: ch.MessageBackupEnabled,
			ToolsError:           ch.ToolsError,
			Payload:              decodeJSONObject(ch.Payload),
		})
	}
	return ChannelListOutput{
		Items: items,
		Pagination: Pagination{
			HasMoreBefore: page.Pagination.HasMoreBefore,
			HasMoreAfter:  page.Pagination.HasMoreAfter,
			BeforeCursor:  page.Pagination.BeforeCursor,
			AfterCursor:   page.Pagination.AfterCursor,
		},
		Total: page.Total,
	}, nil
}

// SearchDirectory queries Morning's cross-channel directory at GET /api/v1/directory.
func (b *PlatformBackend) SearchDirectory(ctx context.Context, req DirectorySearchRequest) (DirectorySearchOutput, error) {
	page, err := b.client.Directory(ctx, platform.DirectoryOptions{
		Limit: req.Limit, After: req.After, Before: req.Before,
		Kind:           req.Kind,
		ChannelID:      req.ChannelID,
		Keyword:        req.Keyword,
		IncludeMembers: req.IncludeMembers,
		Recorded:       req.Recorded,
	})
	if err != nil {
		return DirectorySearchOutput{}, err
	}
	items := make([]DirectoryItem, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, DirectoryItem{
			IdentityURI:    item.IdentityURI,
			ChannelID:      item.ChannelID,
			ChannelType:    item.ChannelType,
			Kind:           item.Kind,
			SourceID:       item.SourceID,
			Name:           item.Name,
			Remark:         item.Remark,
			AvatarURL:      item.AvatarURL,
			Summary:        item.Summary,
			NotePreview:    item.NotePreview,
			RefCount:       item.RefCount,
			LastActivityAt: item.LastActivityAt,
			Orphaned:       item.Orphaned,
		})
	}
	excluded := make([]DirectoryExcludedChannel, 0, len(page.Coverage.ExcludedChannels))
	for _, ex := range page.Coverage.ExcludedChannels {
		excluded = append(excluded, DirectoryExcludedChannel{
			ChannelID: ex.ChannelID,
			Reason:    ex.Reason,
		})
	}
	return DirectorySearchOutput{
		Items: items,
		Pagination: Pagination{
			HasMoreBefore: page.Pagination.HasMoreBefore,
			HasMoreAfter:  page.Pagination.HasMoreAfter,
			BeforeCursor:  page.Pagination.BeforeCursor,
			AfterCursor:   page.Pagination.AfterCursor,
		},
		Coverage: DirectoryCoverage{ExcludedChannels: excluded},
	}, nil
}

// ListSessions fetches one page of sessions from GET /api/v1/channels/{channelID}/sessions.
func (b *PlatformBackend) ListSessions(ctx context.Context, channelID string, limit int, after, before, filter string) (SessionListOutput, error) {
	page, err := b.client.Sessions(ctx, channelID, platform.PageOptions{Limit: limit, After: after, Before: before}, filter)
	if err != nil {
		return SessionListOutput{}, err
	}
	items := make([]Session, 0, len(page.Items))
	for _, s := range page.Items {
		items = append(items, Session{
			ID:              s.ID,
			ChannelID:       channelID,
			IndexingState:   s.IndexingState,
			Name:            s.Name,
			AvatarURL:       s.AvatarURL,
			ContactID:       s.ContactID,
			GroupID:         s.GroupID,
			LastMessageTime: formatTime(s.LastMessageTime),
			Content:         s.Content,
			Payload:         decodeJSONObject(s.Payload),
		})
	}
	return SessionListOutput{
		ChannelID: channelID,
		Items:     items,
		Pagination: Pagination{
			HasMoreBefore: page.Pagination.HasMoreBefore,
			HasMoreAfter:  page.Pagination.HasMoreAfter,
			BeforeCursor:  page.Pagination.BeforeCursor,
			AfterCursor:   page.Pagination.AfterCursor,
		},
		Total:      page.Total,
		FromBackup: page.FromBackup,
	}, nil
}

// ListMessages fetches one page of messages from GET /api/v1/channels/{channelID}/sessions/{sessionID}/messages.
func (b *PlatformBackend) ListMessages(ctx context.Context, req MessageListRequest) (MessageListOutput, error) {
	page, err := b.client.Messages(ctx, req.ChannelID, req.SessionID, platform.MessageOptions{
		Limit:        req.Limit,
		After:        req.After,
		Before:       req.Before,
		SubsessionID: req.SubsessionID,
		SenderID:     req.SenderID,
		Start:        req.Start,
		End:          req.End,
		Type:         req.Type,
		Keyword:      req.Keyword,
		Source:       req.Source,
	})
	if err != nil {
		return MessageListOutput{}, err
	}
	items := make([]Message, 0, len(page.Items))
	for _, m := range page.Items {
		converted, err := convertMessage(req.ChannelID, m)
		if err != nil {
			return MessageListOutput{}, err
		}
		items = append(items, converted)
	}
	return MessageListOutput{
		ChannelID: req.ChannelID,
		SessionID: req.SessionID,
		Items:     items,
		Pagination: Pagination{
			HasMoreBefore: page.Pagination.HasMoreBefore,
			HasMoreAfter:  page.Pagination.HasMoreAfter,
			BeforeCursor:  page.Pagination.BeforeCursor,
			AfterCursor:   page.Pagination.AfterCursor,
		},
		Total:      page.Total,
		FromBackup: page.FromBackup,
	}, nil
}

// GetMessage fetches a single message from GET /api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}.
func (b *PlatformBackend) GetMessage(ctx context.Context, channelID, sessionID, messageID string) (MessageGetOutput, error) {
	raw, fromBackup, err := b.client.Message(ctx, channelID, sessionID, messageID)
	if err != nil {
		return MessageGetOutput{}, err
	}
	msg, err := convertMessage(channelID, raw)
	if err != nil {
		return MessageGetOutput{}, err
	}
	return MessageGetOutput{
		Message:    msg,
		FromBackup: fromBackup,
	}, nil
}

// SearchWorkspace queries Morning's full-text lexical index at POST /api/v1/workspace/search.
func (b *PlatformBackend) SearchWorkspace(ctx context.Context, req WorkspaceSearchRequest) (SearchOutput, error) {
	page, err := b.client.WorkspaceSearch(ctx, platform.WorkspaceSearchOptions{
		Limit:  req.Limit,
		After:  req.After,
		Before: req.Before,
		Query:  req.Query,
		Kinds:  req.Kinds,
		Path:   req.Path,
	})
	if err != nil {
		return SearchOutput{}, err
	}
	items := make([]SearchItem, 0, len(page.Items))
	for _, item := range page.Items {
		hits := make([]SearchHit, 0, len(item.Hits))
		for _, h := range item.Hits {
			terms := h.Terms
			if terms == nil {
				terms = []string{}
			}
			hits = append(hits, SearchHit{
				Field:   h.Field,
				FieldID: h.FieldID,
				Terms:   terms,
				Snippet: h.Snippet,
			})
		}
		items = append(items, SearchItem{
			Kind:      item.Kind,
			Title:     item.Title,
			Path:      item.Path,
			RowID:     item.RowID,
			Reference: item.Reference,
			Hits:      hits,
		})
	}
	return SearchOutput{
		Items: items,
		Pagination: Pagination{
			HasMoreBefore: page.Pagination.HasMoreBefore,
			HasMoreAfter:  page.Pagination.HasMoreAfter,
			BeforeCursor:  page.Pagination.BeforeCursor,
			AfterCursor:   page.Pagination.AfterCursor,
		},
	}, nil
}

// SearchMessages runs Channel-first federated message search at POST /api/v1/messages/search.
func (b *PlatformBackend) SearchMessages(ctx context.Context, req MessageSearchRequest) (MessageSearchOutput, error) {
	var cursor *platform.MessageSearchCursor
	if req.Cursor != nil {
		cursor = &platform.MessageSearchCursor{
			ChannelID: req.Cursor.ChannelID,
			Mode:      req.Cursor.Mode,
			After:     req.Cursor.After,
		}
	}
	raw, err := b.client.MessageSearch(ctx, platform.MessageSearchOptions{
		Keyword:      req.Keyword,
		ChannelIDs:   req.ChannelIDs,
		SessionID:    req.SessionID,
		SubsessionID: req.SubsessionID,
		SenderID:     req.SenderID,
		Start:        req.Start,
		End:          req.End,
		Type:         req.Type,
		Source:       req.Source,
		Limit:        req.Limit,
		Cursor:       cursor,
	})
	if err != nil {
		return MessageSearchOutput{}, err
	}
	groups := make([]MessageSearchGroup, 0, len(raw.Groups))
	for _, g := range raw.Groups {
		items := make([]Message, 0, len(g.Items))
		for _, m := range g.Items {
			converted, err := convertMessage(g.ChannelID, m)
			if err != nil {
				return MessageSearchOutput{}, err
			}
			items = append(items, converted)
		}
		groups = append(groups, MessageSearchGroup{
			ChannelID:      g.ChannelID,
			Mode:           g.Mode,
			MatchSemantics: g.MatchSemantics,
			BackupAsOf:     g.BackupAsOf,
			DegradedFrom:   g.DegradedFrom,
			Items:          items,
			Pagination: MessageSearchPagination{
				AfterCursor: g.Pagination.AfterCursor,
				HasMore:     g.Pagination.HasMore,
			},
		})
	}
	unsearched := make([]UnsearchedChannel, 0, len(raw.Coverage.UnsearchedChannels))
	for _, u := range raw.Coverage.UnsearchedChannels {
		unsearched = append(unsearched, UnsearchedChannel{
			ChannelID: u.ChannelID,
			Reason:    u.Reason,
			Error:     u.Error,
		})
	}
	return MessageSearchOutput{
		Groups: groups,
		Coverage: MessageSearchCoverage{
			LiveSearchedChannels:   raw.Coverage.LiveSearchedChannels,
			BackupSearchedChannels: raw.Coverage.BackupSearchedChannels,
			UnsearchedChannels:     unsearched,
		},
	}, nil
}

// ReadDocument reads a single Library node from GET /api/v1/workspace/files.
func (b *PlatformBackend) ReadDocument(ctx context.Context, req DocReadRequest) (DocReadOutput, error) {
	node, err := b.client.WorkspaceRead(ctx, req.Path, req.NodeID)
	if err != nil {
		return DocReadOutput{}, err
	}
	links := make([]WorkspaceLink, 0, len(node.Links))
	for _, l := range node.Links {
		links = append(links, WorkspaceLink{
			Input:     l.Input,
			Path:      l.Path,
			Reference: l.Reference,
			State:     l.State,
		})
	}
	return DocReadOutput{
		ID:      node.ID,
		Path:    node.Path,
		Kind:    node.Kind,
		ETag:    node.ETag,
		Content: node.Content,
		Links:   links,
		Refs:    node.Refs,
	}, nil
}

// ListTables discovers Library data tables under req.Path via GET /api/v1/workspace/files/list.
func (b *PlatformBackend) ListTables(ctx context.Context, req TableListRequest) (TableListOutput, error) {
	const maxDirsVisited = 100
	queue := []string{req.Path}
	visited := map[string]bool{req.Path: true}
	items := []TableSummary{}
	dirsVisited := 0
	for len(queue) > 0 && dirsVisited < maxDirsVisited {
		dir := queue[0]
		queue = queue[1:]
		dirsVisited++
		after := ""
		for {
			children, err := b.client.WorkspaceList(ctx, dir, after, 100)
			if err != nil {
				return TableListOutput{}, err
			}
			for _, child := range children {
				switch child.Kind {
				case "table":
					if len(items) >= req.Limit {
						return TableListOutput{Items: items, Truncated: true}, nil
					}
					items = append(items, TableSummary{
						ID:   child.ID,
						Path: child.Path,
						Name: path.Base(child.Path),
						ETag: child.ETag,
					})
				case "directory":
					if req.Recursive && child.Path != "" && !visited[child.Path] {
						visited[child.Path] = true
						queue = append(queue, child.Path)
					}
				}
			}
			if len(children) < 100 {
				break
			}
			lastBase := path.Base(children[len(children)-1].Path)
			if lastBase == "" || lastBase == after {
				break
			}
			after = lastBase
		}
	}
	return TableListOutput{Items: items, Truncated: len(queue) > 0}, nil
}

// QueryTable queries rows from a Library data table via POST /api/v1/workspace/tables/{id}/rows/query.
func (b *PlatformBackend) QueryTable(ctx context.Context, req TableQueryRequest) (TableQueryOutput, error) {
	tableID := req.Table
	resolvedPath := ""
	if strings.HasPrefix(req.Table, "/") {
		node, err := b.client.WorkspaceRead(ctx, req.Table, "")
		if err != nil {
			return TableQueryOutput{}, err
		}
		if node.Kind != "table" {
			return TableQueryOutput{}, ErrInvalidArgument.New("target path is not a table")
		}
		tableID = node.ID
		resolvedPath = node.Path
	}
	keys := strings.TrimSpace(req.Keys)
	if keys == "" {
		keys = "name"
	}
	page, err := b.client.WorkspaceQueryRows(ctx, tableID, platform.WorkspaceTableQueryOptions{
		Limit:  req.Limit,
		After:  req.After,
		Before: req.Before,
		Fields: req.Fields,
		Filter: req.Filter,
		Sort:   req.Sort,
		View:   req.View,
		Keys:   keys,
		Refs:   req.Refs,
	})
	if err != nil {
		return TableQueryOutput{}, err
	}
	return TableQueryOutput{
		TableID:        page.TableID,
		Path:           resolvedPath,
		DefinitionETag: page.DefinitionETag,
		ViewID:         page.ViewID,
		ViewETag:       page.ViewETag,
		Fields:         page.Fields,
		Items:          page.Items,
		Refs:           page.Refs,
		Total:          page.Total,
		Pagination: Pagination{
			HasMoreBefore: page.Pagination.HasMoreBefore,
			HasMoreAfter:  page.Pagination.HasMoreAfter,
			BeforeCursor:  page.Pagination.BeforeCursor,
			AfterCursor:   page.Pagination.AfterCursor,
		},
	}, nil
}

func convertMessage[T any](channelID string, src T) (Message, error) {
	raw, err := json.Marshal(src)
	if err != nil {
		return Message{}, err
	}
	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return Message{}, err
	}
	msg.ChannelID = channelID
	msg.URI = FormatMessageURI(channelID, msg.SessionID, msg.ID)
	if msg.Media == nil {
		msg.Media = []Media{}
	}
	if msg.Mentions == nil {
		msg.Mentions = []Mention{}
	}
	normalizeSubmessages(msg.Submessages)
	return msg, nil
}

func normalizeSubmessages(items []Submessage) {
	for i := range items {
		if items[i].Media == nil {
			items[i].Media = []Media{}
		}
		if items[i].Mentions == nil {
			items[i].Mentions = []Mention{}
		}
	}
}

func decodeJSONObject(raw jsontext.Value) map[string]any {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil || len(out) == 0 {
		return nil
	}
	return out
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}
