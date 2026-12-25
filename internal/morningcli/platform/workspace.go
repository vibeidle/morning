package platform

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/url"
	"strconv"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// WorkspaceLink describes one resolved or unresolved link inside a Library document.
type WorkspaceLink struct {
	Input     string `json:"input"`
	Path      string `json:"path,omitempty"`
	Reference string `json:"reference,omitempty"`
	State     string `json:"state"`
}

// WorkspaceTableFieldHeader identifies one projected column in a Library table query response.
type WorkspaceTableFieldHeader struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// WorkspaceIdentityRef describes a deduplicated identity summary in WorkspaceRefs.
type WorkspaceIdentityRef struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	ChannelID   string `json:"channelID"`
	ChannelName string `json:"channelName,omitempty"`
	SourceID    string `json:"sourceID"`
}

// WorkspaceSessionRef describes a deduplicated session summary in WorkspaceRefs.
type WorkspaceSessionRef struct {
	ChannelID   string `json:"channelID"`
	SessionID   string `json:"sessionID"`
	Name        string `json:"name,omitempty"`
	ChannelName string `json:"channelName,omitempty"`
}

// WorkspaceFileRef describes a deduplicated Library node summary in WorkspaceRefs.
type WorkspaceFileRef struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// WorkspaceRowRef describes a deduplicated relation target row summary in WorkspaceRefs.
type WorkspaceRowRef struct {
	TableID string `json:"tableID"`
	Title   string `json:"title"`
}

// WorkspaceTableOption describes one option entry in WorkspaceRefs.
type WorkspaceTableOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// WorkspacePrincipalRef describes a deduplicated principal display name in WorkspaceRefs.
type WorkspacePrincipalRef struct {
	Name string `json:"name"`
}

// WorkspaceRefs is the top-level deduplicated reference dictionary returned by Library reads.
type WorkspaceRefs struct {
	Identities map[string]WorkspaceIdentityRef  `json:"identities,omitempty"`
	Sessions   map[string]WorkspaceSessionRef   `json:"sessions,omitempty"`
	Files      map[string]WorkspaceFileRef      `json:"files,omitempty"`
	Rows       map[string]WorkspaceRowRef       `json:"rows,omitempty"`
	Options    map[string]WorkspaceTableOption  `json:"options,omitempty"`
	Principals map[string]WorkspacePrincipalRef `json:"principals,omitempty"`
}

// WorkspaceNode is one Library node returned by GET /api/v1/workspace/files or /files/list.
type WorkspaceNode struct {
	ID      string          `json:"id"`
	Path    string          `json:"path"`
	Kind    string          `json:"kind"`
	ETag    string          `json:"etag"`
	Content *string         `json:"content,omitempty"`
	Links   []WorkspaceLink `json:"links,omitempty"`
	Refs    *WorkspaceRefs  `json:"refs,omitempty"`
}

// WorkspaceTableQueryOptions holds query parameters for POST /api/v1/workspace/tables/{id}/rows/query.
type WorkspaceTableQueryOptions struct {
	PageOptions
	Fields []string
	Filter map[string]any
	Sort   []map[string]any
	View   string
	Keys   string
	Refs   *bool
}

// WorkspaceTableRow is one returned row from a Library table query.
type WorkspaceTableRow struct {
	RowID  string         `json:"rowID"`
	ETag   string         `json:"etag"`
	Values map[string]any `json:"values"`
}

// WorkspaceTableRowsPage is one paginated row query response from POST /api/v1/workspace/tables/{id}/rows/query.
type WorkspaceTableRowsPage struct {
	Kind           string                      `json:"kind"`
	TableID        string                      `json:"tableID"`
	DefinitionETag string                      `json:"definitionETag"`
	ViewID         string                      `json:"viewID,omitempty"`
	ViewETag       string                      `json:"viewETag,omitempty"`
	Fields         []WorkspaceTableFieldHeader `json:"fields"`
	Items          []WorkspaceTableRow         `json:"items"`
	Refs           *WorkspaceRefs              `json:"refs,omitempty"`
	Total          *int64                      `json:"total,omitempty"`
	Pagination     channelmodel.Pagination     `json:"pagination"`
}

// WorkspaceRead reads one Library node by absolute path or stable nodeID from GET /api/v1/workspace/files.
func (c *Client) WorkspaceRead(ctx context.Context, path, nodeID string) (WorkspaceNode, error) {
	if (path == "" && nodeID == "") || (path != "" && nodeID != "") {
		return WorkspaceNode{}, ErrInvalid.New("Provide exactly one of path or nodeID")
	}
	query := url.Values{}
	if path != "" {
		query.Set("path", path)
	} else {
		query.Set("nodeID", nodeID)
	}
	data, _, err := c.request(ctx, http.MethodGet, "/api/v1/workspace/files", query, nil)
	if err != nil {
		return WorkspaceNode{}, err
	}
	var out WorkspaceNode
	if err := decodeData(data, &out); err != nil {
		return WorkspaceNode{}, err
	}
	if out.Links == nil {
		out.Links = []WorkspaceLink{}
	}
	return out, nil
}

// WorkspaceList lists direct children of one Library directory from GET /api/v1/workspace/files/list.
func (c *Client) WorkspaceList(ctx context.Context, path, after string, limit int) ([]WorkspaceNode, error) {
	if path == "" {
		path = "/"
	}
	query := url.Values{}
	query.Set("path", path)
	if after != "" {
		query.Set("after", after)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	data, _, err := c.request(ctx, http.MethodGet, "/api/v1/workspace/files/list", query, nil)
	if err != nil {
		return nil, err
	}
	out := []WorkspaceNode{}
	if err := decodeData(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// WorkspaceQueryRows queries rows from one Library table via POST /api/v1/workspace/tables/{id}/rows/query.
func (c *Client) WorkspaceQueryRows(ctx context.Context, tableID string, opts WorkspaceTableQueryOptions) (WorkspaceTableRowsPage, error) {
	if tableID == "" {
		return WorkspaceTableRowsPage{}, ErrInvalid.New("A table ID is required")
	}
	if _, err := pageQuery(opts.PageOptions); err != nil {
		return WorkspaceTableRowsPage{}, err
	}
	payload, err := json.Marshal(struct {
		Fields []string         `json:"fields,omitempty"`
		Filter map[string]any   `json:"filter,omitempty"`
		Sort   []map[string]any `json:"sort,omitempty"`
		View   string           `json:"view,omitempty"`
		Keys   string           `json:"keys,omitempty"`
		Refs   *bool            `json:"refs,omitempty"`
		After  string           `json:"after,omitempty"`
		Before string           `json:"before,omitempty"`
		Limit  int              `json:"limit,omitzero"`
	}{
		Fields: opts.Fields,
		Filter: opts.Filter,
		Sort:   opts.Sort,
		View:   opts.View,
		Keys:   opts.Keys,
		Refs:   opts.Refs,
		After:  opts.After,
		Before: opts.Before,
		Limit:  opts.Limit,
	})
	if err != nil {
		return WorkspaceTableRowsPage{}, err
	}
	endpoint := "/api/v1/workspace/tables/" + url.PathEscape(tableID) + "/rows/query"
	data, _, err := c.request(ctx, http.MethodPost, endpoint, nil, bytes.NewReader(payload))
	if err != nil {
		return WorkspaceTableRowsPage{}, err
	}
	out := WorkspaceTableRowsPage{Fields: []WorkspaceTableFieldHeader{}, Items: []WorkspaceTableRow{}}
	if err := decodeData(data, &out); err != nil {
		return WorkspaceTableRowsPage{}, err
	}
	if out.Fields == nil {
		out.Fields = []WorkspaceTableFieldHeader{}
	}
	if out.Items == nil {
		out.Items = []WorkspaceTableRow{}
	}
	for i := range out.Items {
		if out.Items[i].Values == nil {
			out.Items[i].Values = map[string]any{}
		}
	}
	return out, nil
}
