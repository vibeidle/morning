package platform

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"net/http"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// WorkspaceSearchOptions holds plain lexical search parameters for POST /api/v1/workspace/search.
type WorkspaceSearchOptions struct {
	PageOptions
	// Query is plain lexical text (1..32 analyzed terms, max 4096 characters).
	Query string
	// Kinds restricts object categories (document, row, table, catalog, setting, plugin).
	Kinds []string
	// Path limits workspace nodes to this node or its descendants.
	Path string
}

// WorkspaceSearchHit locates one matching field or indexed fragment in a workspace search item.
type WorkspaceSearchHit struct {
	Field   string   `json:"field"`
	FieldID string   `json:"fieldID,omitempty"`
	Terms   []string `json:"terms"`
	Snippet string   `json:"snippet"`
}

// WorkspaceSearchItem previews one matched workspace, catalog, setting, or plugin object.
type WorkspaceSearchItem struct {
	Kind      string               `json:"kind"`
	Title     string               `json:"title"`
	Path      string               `json:"path,omitempty"`
	RowID     string               `json:"rowID,omitempty"`
	Reference string               `json:"reference"`
	Hits      []WorkspaceSearchHit `json:"hits"`
}

// WorkspaceSearchPage is one paginated response from POST /api/v1/workspace/search.
type WorkspaceSearchPage struct {
	Items      []WorkspaceSearchItem   `json:"items"`
	Pagination channelmodel.Pagination `json:"pagination"`
}

// WorkspaceSearch queries Morning's full-text lexical index at POST /api/v1/workspace/search.
func (c *Client) WorkspaceSearch(ctx context.Context, opts WorkspaceSearchOptions) (WorkspaceSearchPage, error) {
	if opts.Query == "" {
		return WorkspaceSearchPage{}, ErrInvalid.New("A search query is required")
	}
	if _, err := pageQuery(opts.PageOptions); err != nil {
		return WorkspaceSearchPage{}, err
	}
	payload, err := json.Marshal(struct {
		Query  string   `json:"query"`
		Kinds  []string `json:"kinds,omitempty"`
		Path   string   `json:"path,omitempty"`
		After  string   `json:"after,omitempty"`
		Before string   `json:"before,omitempty"`
		Limit  int      `json:"limit,omitzero"`
	}{
		Query:  opts.Query,
		Kinds:  opts.Kinds,
		Path:   opts.Path,
		After:  opts.After,
		Before: opts.Before,
		Limit:  opts.Limit,
	})
	if err != nil {
		return WorkspaceSearchPage{}, err
	}
	data, _, err := c.request(ctx, http.MethodPost, "/api/v1/workspace/search", nil, bytes.NewReader(payload))
	if err != nil {
		return WorkspaceSearchPage{}, err
	}
	result := WorkspaceSearchPage{Items: []WorkspaceSearchItem{}}
	if err := decodeData(data, &result); err != nil {
		return WorkspaceSearchPage{}, err
	}
	if result.Items == nil {
		result.Items = []WorkspaceSearchItem{}
	}
	for i := range result.Items {
		if result.Items[i].Hits == nil {
			result.Items[i].Hits = []WorkspaceSearchHit{}
		}
		for j := range result.Items[i].Hits {
			if result.Items[i].Hits[j].Terms == nil {
				result.Items[i].Hits[j].Terms = []string{}
			}
		}
	}
	if err := validatePage(data, result.Pagination, nil, len(result.Items), opts.PageOptions, true); err != nil {
		return WorkspaceSearchPage{}, err
	}
	return result, nil
}

// MessageSearchCursor locks global federated search continuation to one Channel and mode.
type MessageSearchCursor struct {
	ChannelID string `json:"channelID"`
	Mode      string `json:"mode"`
	After     string `json:"after"`
}

// MessageSearchOptions holds parameters for POST /api/v1/messages/search.
type MessageSearchOptions struct {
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
	Cursor       *MessageSearchCursor
}

// MessageSearchPagination holds forward continuation state for one Channel group.
type MessageSearchPagination struct {
	AfterCursor string `json:"afterCursor,omitempty"`
	HasMore     bool   `json:"hasMore"`
}

// MessageSearchGroup groups matching messages from one Channel without cross-source score blending.
type MessageSearchGroup struct {
	ChannelID      string                  `json:"channelID"`
	Mode           string                  `json:"mode"`
	MatchSemantics string                  `json:"matchSemantics"`
	BackupAsOf     string                  `json:"backupAsOf,omitempty"`
	DegradedFrom   string                  `json:"degradedFrom,omitempty"`
	Items          []channelmodel.Message  `json:"items"`
	Pagination     MessageSearchPagination `json:"pagination"`
}

// UnsearchedChannel discloses one Channel omitted or failing during message search.
type UnsearchedChannel struct {
	ChannelID string `json:"channelID"`
	Reason    string `json:"reason"`
	Error     string `json:"error,omitempty"`
}

// MessageSearchCoverage discloses searched Channels and blind spots.
type MessageSearchCoverage struct {
	LiveSearchedChannels   []string            `json:"liveSearchedChannels"`
	BackupSearchedChannels []string            `json:"backupSearchedChannels"`
	UnsearchedChannels     []UnsearchedChannel `json:"unsearchedChannels"`
}

// MessageSearchResult is the structured response from POST /api/v1/messages/search.
type MessageSearchResult struct {
	Groups   []MessageSearchGroup  `json:"groups"`
	Coverage MessageSearchCoverage `json:"coverage"`
}

// MessageSearch runs Channel-first federated message search at POST /api/v1/messages/search.
func (c *Client) MessageSearch(ctx context.Context, opts MessageSearchOptions) (MessageSearchResult, error) {
	if opts.Keyword == "" {
		return MessageSearchResult{}, ErrInvalid.New("A search keyword is required")
	}
	payload, err := json.Marshal(struct {
		Keyword      string               `json:"keyword"`
		ChannelIDs   []string             `json:"channelIDs,omitempty"`
		SessionID    string               `json:"sessionID,omitempty"`
		SubsessionID string               `json:"subsessionID,omitempty"`
		SenderID     string               `json:"senderID,omitempty"`
		Start        string               `json:"start,omitempty"`
		End          string               `json:"end,omitempty"`
		Type         string               `json:"type,omitempty"`
		Source       string               `json:"source,omitempty"`
		Limit        int                  `json:"limit,omitzero"`
		Cursor       *MessageSearchCursor `json:"cursor,omitempty"`
	}{
		Keyword:      opts.Keyword,
		ChannelIDs:   opts.ChannelIDs,
		SessionID:    opts.SessionID,
		SubsessionID: opts.SubsessionID,
		SenderID:     opts.SenderID,
		Start:        opts.Start,
		End:          opts.End,
		Type:         opts.Type,
		Source:       opts.Source,
		Limit:        opts.Limit,
		Cursor:       opts.Cursor,
	})
	if err != nil {
		return MessageSearchResult{}, err
	}
	data, _, err := c.request(ctx, http.MethodPost, "/api/v1/messages/search", nil, bytes.NewReader(payload))
	if err != nil {
		return MessageSearchResult{}, err
	}
	result := MessageSearchResult{
		Groups: []MessageSearchGroup{},
		Coverage: MessageSearchCoverage{
			LiveSearchedChannels:   []string{},
			BackupSearchedChannels: []string{},
			UnsearchedChannels:     []UnsearchedChannel{},
		},
	}
	if err := decodeData(data, &result); err != nil {
		return MessageSearchResult{}, err
	}
	if result.Groups == nil {
		result.Groups = []MessageSearchGroup{}
	}
	for i := range result.Groups {
		if result.Groups[i].Items == nil {
			result.Groups[i].Items = []channelmodel.Message{}
		}
	}
	if result.Coverage.LiveSearchedChannels == nil {
		result.Coverage.LiveSearchedChannels = []string{}
	}
	if result.Coverage.BackupSearchedChannels == nil {
		result.Coverage.BackupSearchedChannels = []string{}
	}
	if result.Coverage.UnsearchedChannels == nil {
		result.Coverage.UnsearchedChannels = []UnsearchedChannel{}
	}
	return result, nil
}
