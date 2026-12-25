package mcp

import (
	"context"
	json "encoding/json/v2"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/version"
)

const (
	defaultPageLimit = 100
	maxPageLimit     = 500
	maxCursorBytes   = 8192
	maxQueryRunes    = 4096
	serverGuide      = "Morning read-only MCP server. Use channel.list, directory.search, session.list, message.list, message.get, message.search (Channel-first federated message search), search (Library full-text search), doc.read, table.list, and table.query to inspect Morning data, or read messages via morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId} resources."
)

var allowedSearchKinds = []string{"document", "row", "table", "catalog", "plugin"}

// Backend defines the narrow read-only Morning API operations used by the MCP server.
type Backend interface {
	ListChannels(ctx context.Context, limit int, after, before string) (ChannelListOutput, error)
	SearchDirectory(ctx context.Context, req DirectorySearchRequest) (DirectorySearchOutput, error)
	ListSessions(ctx context.Context, channelID string, limit int, after, before, filter string) (SessionListOutput, error)
	ListMessages(ctx context.Context, req MessageListRequest) (MessageListOutput, error)
	GetMessage(ctx context.Context, channelID, sessionID, messageID string) (MessageGetOutput, error)
	SearchMessages(ctx context.Context, req MessageSearchRequest) (MessageSearchOutput, error)
	SearchWorkspace(ctx context.Context, req WorkspaceSearchRequest) (SearchOutput, error)
	ReadDocument(ctx context.Context, req DocReadRequest) (DocReadOutput, error)
	ListTables(ctx context.Context, req TableListRequest) (TableListOutput, error)
	QueryTable(ctx context.Context, req TableQueryRequest) (TableQueryOutput, error)
}

// DocReadRequest holds validated parameters passed to Backend.ReadDocument.
type DocReadRequest struct {
	Path   string
	NodeID string
}

// TableListRequest holds validated parameters passed to Backend.ListTables.
type TableListRequest struct {
	Path      string
	Recursive bool
	Limit     int
}

// TableQueryRequest holds validated parameters passed to Backend.QueryTable.
type TableQueryRequest struct {
	Table  string
	Fields []string
	Filter map[string]any
	Sort   []map[string]any
	View   string
	Keys   string
	Refs   *bool
	Limit  int
	After  string
	Before string
}

// MessageSearchRequest holds validated parameters passed to Backend.SearchMessages.
type MessageSearchRequest struct {
	Keyword      string
	ChannelIDs   []string
	SessionID    string
	SubsessionID string
	SenderID     string
	Start        string
	End          string
	Type         string
	Source       string
	Limit        int
	Cursor       *MessageSearchCursorInput
}

// DirectorySearchRequest holds validated parameters passed to Backend.SearchDirectory.
type DirectorySearchRequest struct {
	Kind           string
	ChannelID      string
	Keyword        string
	IncludeMembers *bool
	Recorded       *bool
	Limit          int
	After          string
	Before         string
}

// MessageListRequest holds validated parameters passed to Backend.ListMessages.
type MessageListRequest struct {
	ChannelID    string
	SessionID    string
	SubsessionID string
	SenderID     string
	Start        string
	End          string
	Type         string
	Keyword      string
	Source       string
	Limit        int
	After        string
	Before       string
}

// WorkspaceSearchRequest holds validated parameters passed to Backend.SearchWorkspace.
type WorkspaceSearchRequest struct {
	Query  string
	Kinds  []string
	Path   string
	Limit  int
	After  string
	Before string
}

// NewServer constructs Morning's read-only MCP server exposing its read-only tools and the message resource template.
func NewServer(backend Backend) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "morning",
		Title:   "Morning",
		Version: version.Current(),
	}, &mcp.ServerOptions{
		Instructions: serverGuide,
	})

	annotations := &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: new(false),
		IdempotentHint:  true,
		OpenWorldHint:   new(false),
	}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "channel.list",
		Title:       "List Channels",
		Description: "List visible Morning Channels in ascending ID order with online and backup state. Use the returned id as channelID in session.list, message.list, and message.get. Continue pagination using pagination.after_cursor or pagination.before_cursor.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ChannelListInput) (*mcp.CallToolResult, ChannelListOutput, error) {
		limit, err := validatePageParams(in.Limit, in.After, in.Before)
		if err != nil {
			return toolErrorResult(err), ChannelListOutput{}, nil
		}
		out, err := backend.ListChannels(ctx, limit, in.After, in.Before)
		if err != nil {
			return toolErrorResult(err), ChannelListOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "directory.search",
		Title:       "Search Directory",
		Description: "Search deduplicated people and groups (contacts, groups, non-contact group members, and orphaned entity anchors) across readable local Channels. Discloses authorized remote Channels without local directory tables in coverage.excludedChannels.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in DirectorySearchInput) (*mcp.CallToolResult, DirectorySearchOutput, error) {
		if in.Kind != "" && in.Kind != "contact" && in.Kind != "group" {
			return toolErrorResult(ErrInvalidArgument.New("kind must be empty, \"contact\", or \"group\"")), DirectorySearchOutput{}, nil
		}
		if in.ChannelID != "" && !base.ValidKey(in.ChannelID) {
			return toolErrorResult(ErrInvalidArgument.New("channelID is invalid")), DirectorySearchOutput{}, nil
		}
		if utf8.RuneCountInString(in.Keyword) > maxQueryRunes {
			return toolErrorResult(ErrInvalidArgument.New("keyword exceeds 4096 characters")), DirectorySearchOutput{}, nil
		}
		limit, err := validatePageParams(in.Limit, in.After, in.Before)
		if err != nil {
			return toolErrorResult(err), DirectorySearchOutput{}, nil
		}
		out, err := backend.SearchDirectory(ctx, DirectorySearchRequest{
			Kind:           in.Kind,
			ChannelID:      in.ChannelID,
			Keyword:        in.Keyword,
			IncludeMembers: in.IncludeMembers,
			Recorded:       in.Recorded,
			Limit:          limit,
			After:          in.After,
			Before:         in.Before,
		})
		if err != nil {
			return toolErrorResult(err), DirectorySearchOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "session.list",
		Title:       "List Sessions",
		Description: "List sessions for a Morning Channel sorted by descending lastMessageTime and ascending ID. Reads online when connected and falls back to local backup when offline (empty filter only). Continue pagination using pagination.after_cursor or pagination.before_cursor.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in SessionListInput) (*mcp.CallToolResult, SessionListOutput, error) {
		if !base.ValidKey(in.ChannelID) {
			return toolErrorResult(ErrInvalidArgument.New("channelID is required and must be a valid Channel ID")), SessionListOutput{}, nil
		}
		limit, err := validatePageParams(in.Limit, in.After, in.Before)
		if err != nil {
			return toolErrorResult(err), SessionListOutput{}, nil
		}
		var filter string
		if len(in.Filter) > 0 {
			raw, err := json.Marshal(in.Filter)
			if err != nil {
				return toolErrorResult(ErrInvalidArgument.New("filter must be a valid JSON object")), SessionListOutput{}, nil
			}
			filter = string(raw)
		}
		out, err := backend.ListSessions(ctx, in.ChannelID, limit, in.After, in.Before, filter)
		if err != nil {
			return toolErrorResult(err), SessionListOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "message.list",
		Title:       "List Messages",
		Description: "List messages in a Channel session sorted by ascending time and ID. Defaults to the latest page (or the start of the range when start is provided). Supports RFC3339 or YYYY-MM-DD [start, end) time bounds, senderID, type, subsessionID, backup keyword filtering (offline fallback or source=\"backup\"), and cursor pagination.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MessageListInput) (*mcp.CallToolResult, MessageListOutput, error) {
		if !base.ValidKey(in.ChannelID) || !base.ValidKey(in.SessionID) {
			return toolErrorResult(ErrInvalidArgument.New("channelID and sessionID are required")), MessageListOutput{}, nil
		}
		if in.SubsessionID != "" && !base.ValidKey(in.SubsessionID) {
			return toolErrorResult(ErrInvalidArgument.New("subsessionID is invalid")), MessageListOutput{}, nil
		}
		if in.SenderID != "" && !base.ValidKey(in.SenderID) {
			return toolErrorResult(ErrInvalidArgument.New("senderID is invalid")), MessageListOutput{}, nil
		}
		if in.Type != "" && !base.ValidKey(in.Type) {
			return toolErrorResult(ErrInvalidArgument.New("type is invalid")), MessageListOutput{}, nil
		}
		if utf8.RuneCountInString(in.Keyword) > maxQueryRunes {
			return toolErrorResult(ErrInvalidArgument.New("keyword exceeds 4096 characters")), MessageListOutput{}, nil
		}
		if in.Source != "" && in.Source != "backup" {
			return toolErrorResult(ErrInvalidArgument.New("source must be empty or \"backup\"")), MessageListOutput{}, nil
		}
		limit, err := validatePageParams(in.Limit, in.After, in.Before)
		if err != nil {
			return toolErrorResult(err), MessageListOutput{}, nil
		}
		out, err := backend.ListMessages(ctx, MessageListRequest{
			ChannelID:    in.ChannelID,
			SessionID:    in.SessionID,
			SubsessionID: in.SubsessionID,
			SenderID:     in.SenderID,
			Start:        in.Start,
			End:          in.End,
			Type:         in.Type,
			Keyword:      in.Keyword,
			Source:       in.Source,
			Limit:        limit,
			After:        in.After,
			Before:       in.Before,
		})
		if err != nil {
			return toolErrorResult(err), MessageListOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "message.get",
		Title:       "Get Message",
		Description: "Retrieve a single message by channelID, sessionID, and messageID. Reads online when connected and falls back to local backup when unreachable.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MessageGetInput) (*mcp.CallToolResult, MessageGetOutput, error) {
		if !base.ValidKey(in.ChannelID) || !base.ValidKey(in.SessionID) || !base.ValidKey(in.MessageID) {
			return toolErrorResult(ErrInvalidArgument.New("channelID, sessionID, and messageID are required")), MessageGetOutput{}, nil
		}
		out, err := backend.GetMessage(ctx, in.ChannelID, in.SessionID, in.MessageID)
		if err != nil {
			return toolErrorResult(err), MessageGetOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "message.search",
		Title:       "Search Messages",
		Description: "Channel-first federated literal substring search across authorized Channels, grouped by Channel without cross-source score blending. Prioritizes online Channels declaring message.search, falls back to local backup.db when enabled, forwards remote Channels, and discloses all unsearched Channels in coverage. Use cursor {channelID, mode, after} to continue paging one Channel without switching source modes.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MessageSearchInput) (*mcp.CallToolResult, MessageSearchOutput, error) {
		if in.Keyword == "" || utf8.RuneCountInString(in.Keyword) > maxQueryRunes {
			return toolErrorResult(ErrInvalidArgument.New("keyword is required and must be at most 4096 characters")), MessageSearchOutput{}, nil
		}
		for _, id := range in.ChannelIDs {
			if !base.ValidKey(id) {
				return toolErrorResult(ErrInvalidArgument.New("channelIDs contains an invalid Channel ID")), MessageSearchOutput{}, nil
			}
		}
		if in.SessionID != "" && !base.ValidKey(in.SessionID) {
			return toolErrorResult(ErrInvalidArgument.New("sessionID is invalid")), MessageSearchOutput{}, nil
		}
		if in.SubsessionID != "" {
			if !base.ValidKey(in.SubsessionID) {
				return toolErrorResult(ErrInvalidArgument.New("subsessionID is invalid")), MessageSearchOutput{}, nil
			}
			singleChannel := len(in.ChannelIDs) == 1 || in.Cursor != nil
			if in.SessionID == "" || !singleChannel {
				return toolErrorResult(ErrInvalidArgument.New("subsessionID requires a single channelID and sessionID")), MessageSearchOutput{}, nil
			}
		}
		if in.SenderID != "" && !base.ValidKey(in.SenderID) {
			return toolErrorResult(ErrInvalidArgument.New("senderID is invalid")), MessageSearchOutput{}, nil
		}
		if in.Type != "" && !base.ValidKey(in.Type) {
			return toolErrorResult(ErrInvalidArgument.New("type is invalid")), MessageSearchOutput{}, nil
		}
		if in.Source != "" && in.Source != "auto" && in.Source != "live" && in.Source != "backup" {
			return toolErrorResult(ErrInvalidArgument.New("source must be empty, \"auto\", \"live\", or \"backup\"")), MessageSearchOutput{}, nil
		}
		limit := 20
		if in.Limit != nil {
			if *in.Limit < 1 || *in.Limit > 100 {
				return toolErrorResult(ErrInvalidArgument.New("limit must be between 1 and 100")), MessageSearchOutput{}, nil
			}
			limit = *in.Limit
		}
		if in.Cursor != nil {
			if !base.ValidKey(in.Cursor.ChannelID) || (in.Cursor.Mode != "live" && in.Cursor.Mode != "backup") || in.Cursor.After == "" || len(in.Cursor.After) > maxCursorBytes {
				return toolErrorResult(ErrInvalidArgument.New("cursor requires valid channelID, mode (live or backup), and after")), MessageSearchOutput{}, nil
			}
			if len(in.ChannelIDs) > 1 || len(in.ChannelIDs) == 1 && in.ChannelIDs[0] != in.Cursor.ChannelID {
				return toolErrorResult(ErrInvalidArgument.New("cursor requires at most one matching channelID")), MessageSearchOutput{}, nil
			}
		}
		out, err := backend.SearchMessages(ctx, MessageSearchRequest{
			Keyword:      in.Keyword,
			ChannelIDs:   in.ChannelIDs,
			SessionID:    in.SessionID,
			SubsessionID: in.SubsessionID,
			SenderID:     in.SenderID,
			Start:        in.Start,
			End:          in.End,
			Type:         in.Type,
			Source:       in.Source,
			Limit:        limit,
			Cursor:       in.Cursor,
		})
		if err != nil {
			return toolErrorResult(err), MessageSearchOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "search",
		Title:       "Search Library",
		Description: "Full-text search across Morning Library items (documents, table rows, table descriptions, authorized catalog entries, and plugin documentation). All query terms must match the same object. Source messages are not indexed here; use message.search for Channel-first federated message search.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
		if strings.TrimSpace(in.Query) == "" || utf8.RuneCountInString(in.Query) > maxQueryRunes {
			return toolErrorResult(ErrInvalidArgument.New("query is required and must be at most 4096 characters")), SearchOutput{}, nil
		}
		for _, kind := range in.Kinds {
			if !slices.Contains(allowedSearchKinds, kind) {
				return toolErrorResult(ErrInvalidArgument.New("kinds must be a subset of document, row, table, catalog, plugin")), SearchOutput{}, nil
			}
		}
		limit, err := validatePageParams(in.Limit, in.After, in.Before)
		if err != nil {
			return toolErrorResult(err), SearchOutput{}, nil
		}
		out, err := backend.SearchWorkspace(ctx, WorkspaceSearchRequest{
			Query:  in.Query,
			Kinds:  in.Kinds,
			Path:   in.Path,
			Limit:  limit,
			After:  in.After,
			Before: in.Before,
		})
		if err != nil {
			return toolErrorResult(err), SearchOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "doc.read",
		Title:       "Read Library Document",
		Description: "Read a Library document or node metadata by absolute path (e.g. /collections/Slack/Engineering/ANALYZE) or stable nodeID. Supports legacy .md/.data path fallback.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in DocReadInput) (*mcp.CallToolResult, DocReadOutput, error) {
		path := strings.TrimSpace(in.Path)
		nodeID := strings.TrimSpace(in.NodeID)
		if (path == "" && nodeID == "") || (path != "" && nodeID != "") {
			return toolErrorResult(ErrInvalidArgument.New("provide exactly one of path or nodeID")), DocReadOutput{}, nil
		}
		if path != "" && !strings.HasPrefix(path, "/") {
			return toolErrorResult(ErrInvalidArgument.New("path must start with /")), DocReadOutput{}, nil
		}
		out, err := backend.ReadDocument(ctx, DocReadRequest{Path: path, NodeID: nodeID})
		if err != nil {
			return toolErrorResult(err), DocReadOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "table.list",
		Title:       "List Library Tables",
		Description: "List data tables (Base) in Morning's Library under an optional directory prefix (default /). Traverses nested directories by default (bounded to 100 directories); sets truncated=true when results are cut short by limit or the directory traversal bound.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in TableListInput) (*mcp.CallToolResult, TableListOutput, error) {
		path := strings.TrimSpace(in.Path)
		if path == "" {
			path = "/"
		}
		if !strings.HasPrefix(path, "/") {
			return toolErrorResult(ErrInvalidArgument.New("path must start with /")), TableListOutput{}, nil
		}
		limit := 100
		if in.Limit != nil {
			if *in.Limit < 1 || *in.Limit > 100 {
				return toolErrorResult(ErrInvalidArgument.New("limit must be between 1 and 100")), TableListOutput{}, nil
			}
			limit = *in.Limit
		}
		recursive := true
		if in.Recursive != nil {
			recursive = *in.Recursive
		}
		out, err := backend.ListTables(ctx, TableListRequest{Path: path, Recursive: recursive, Limit: limit})
		if err != nil {
			return toolErrorResult(err), TableListOutput{}, nil
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "table.query",
		Title:       "Query Library Table",
		Description: "Query rows from a Library data table (Base) by stable table nodeID or absolute path. Supports field projection, filter, sort, view, and cursor pagination.",
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in TableQueryInput) (*mcp.CallToolResult, TableQueryOutput, error) {
		table := strings.TrimSpace(in.Table)
		if table == "" {
			return toolErrorResult(ErrInvalidArgument.New("table is required")), TableQueryOutput{}, nil
		}
		limit, err := validatePageParams(in.Limit, in.After, in.Before)
		if err != nil {
			return toolErrorResult(err), TableQueryOutput{}, nil
		}
		out, err := backend.QueryTable(ctx, TableQueryRequest{
			Table:  table,
			Fields: in.Fields,
			Filter: in.Filter,
			Sort:   in.Sort,
			View:   strings.TrimSpace(in.View),
			Keys:   strings.TrimSpace(in.Keys),
			Refs:   in.Refs,
			Limit:  limit,
			After:  in.After,
			Before: in.Before,
		})
		if err != nil {
			return toolErrorResult(err), TableQueryOutput{}, nil
		}
		return nil, out, nil
	})

	server.AddResourceTemplate(&mcp.ResourceTemplate{
		Name:        "message",
		Title:       "Morning Message",
		Description: "Read a single Morning message by its canonical morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId} URI. Each opaque ID component must be independently percent-encoded.",
		MIMEType:    "application/json",
		URITemplate: MessageResourceTemplate,
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		ref, err := ParseMessageURI(req.Params.URI)
		if err != nil {
			return nil, resourceError(req.Params.URI, err)
		}
		out, err := backend.GetMessage(ctx, ref.ChannelID, ref.SessionID, ref.MessageID)
		if err != nil {
			return nil, resourceError(req.Params.URI, err)
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return nil, resourceError(req.Params.URI, err)
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{
				URI:      req.Params.URI,
				MIMEType: "application/json",
				Text:     string(encoded),
			}},
		}, nil
	})

	return server
}

// RunStdio runs Morning's MCP server over the provided stdio streams until EOF or context cancellation.
// Only MCP JSON-RPC frames are ever written to stdout.
func RunStdio(ctx context.Context, backend Backend, stdin io.Reader, stdout io.Writer) error {
	server := NewServer(backend)
	transport := &mcp.IOTransport{
		Reader: io.NopCloser(stdin),
		Writer: nopWriteCloser{stdout},
	}
	return server.Run(ctx, transport)
}

func validatePageParams(limit *int, after, before string) (int, error) {
	resolved := defaultPageLimit
	if limit != nil {
		if *limit < 1 || *limit > maxPageLimit {
			return 0, ErrInvalidArgument.New("limit must be between 1 and 500")
		}
		resolved = *limit
	}
	if after != "" && before != "" {
		return 0, ErrInvalidArgument.New("after and before are mutually exclusive")
	}
	if after == "END" {
		return 0, ErrInvalidArgument.New("after cannot be END; use before=END for the last page")
	}
	if len(after) > maxCursorBytes || len(before) > maxCursorBytes {
		return 0, ErrInvalidArgument.New("cursor exceeds 8192 bytes")
	}
	return resolved, nil
}

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error { return nil }
