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

// LibraryLink describes one resolved or unresolved link inside a Library document.
type LibraryLink struct {
	Input     string `json:"input"`
	Path      string `json:"path,omitempty"`
	Reference string `json:"reference,omitempty"`
	State     string `json:"state"`
}

// LibraryTableFieldHeader identifies one projected column in a Library table query response.
type LibraryTableFieldHeader struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// LibraryIdentityRef describes a deduplicated identity summary in LibraryRefs.
type LibraryIdentityRef struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	ChannelID   string `json:"channelID"`
	ChannelName string `json:"channelName,omitempty"`
	SourceID    string `json:"sourceID"`
}

// LibrarySessionRef describes a deduplicated session summary in LibraryRefs.
type LibrarySessionRef struct {
	ChannelID   string `json:"channelID"`
	SessionID   string `json:"sessionID"`
	Name        string `json:"name,omitempty"`
	ChannelName string `json:"channelName,omitempty"`
}

// LibraryFileRef describes a deduplicated Library node summary in LibraryRefs.
type LibraryFileRef struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// LibraryRowRef describes a deduplicated relation target row summary in LibraryRefs.
type LibraryRowRef struct {
	TableID string `json:"tableID"`
	Title   string `json:"title"`
}

// LibraryTableOption describes one option entry in LibraryRefs.
type LibraryTableOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// LibraryPrincipalRef describes a deduplicated principal display name in LibraryRefs.
type LibraryPrincipalRef struct {
	Name string `json:"name"`
}

// LibraryRefs is the top-level deduplicated reference dictionary returned by Library reads.
type LibraryRefs struct {
	Identities map[string]LibraryIdentityRef  `json:"identities,omitempty"`
	Sessions   map[string]LibrarySessionRef   `json:"sessions,omitempty"`
	Files      map[string]LibraryFileRef      `json:"files,omitempty"`
	Rows       map[string]LibraryRowRef       `json:"rows,omitempty"`
	Options    map[string]LibraryTableOption  `json:"options,omitempty"`
	Principals map[string]LibraryPrincipalRef `json:"principals,omitempty"`
}

// LibraryNode is one Library node returned by GET /api/v1/library/files or /files/list.
type LibraryNode struct {
	ID      string        `json:"id"`
	Path    string        `json:"path"`
	Kind    string        `json:"kind"`
	ETag    string        `json:"etag"`
	Content *string       `json:"content,omitempty"`
	Links   []LibraryLink `json:"links,omitempty"`
	Refs    *LibraryRefs  `json:"refs,omitempty"`
}

// LibraryTableQueryOptions holds query parameters for POST /api/v1/library/tables/{id}/rows/query.
type LibraryTableQueryOptions struct {
	PageOptions
	Fields []string
	Filter map[string]any
	Sort   []map[string]any
	View   string
	Keys   string
	Refs   *bool
}

// LibraryTableRow is one returned row from a Library table query.
type LibraryTableRow struct {
	RowID  string         `json:"rowID"`
	ETag   string         `json:"etag"`
	Values map[string]any `json:"values"`
}

// LibraryTableRowsPage is one paginated row query response from POST /api/v1/library/tables/{id}/rows/query.
type LibraryTableRowsPage struct {
	Kind           string                    `json:"kind"`
	TableID        string                    `json:"tableID"`
	DefinitionETag string                    `json:"definitionETag"`
	ViewID         string                    `json:"viewID,omitempty"`
	ViewETag       string                    `json:"viewETag,omitempty"`
	Fields         []LibraryTableFieldHeader `json:"fields"`
	Items          []LibraryTableRow         `json:"items"`
	Refs           *LibraryRefs              `json:"refs,omitempty"`
	Total          *int64                    `json:"total,omitempty"`
	Pagination     channelmodel.Pagination   `json:"pagination"`
}

// LibraryRead reads one Library node by absolute path or stable nodeID from GET /api/v1/library/files.
func (c *Client) LibraryRead(ctx context.Context, path, nodeID string) (LibraryNode, error) {
	if (path == "" && nodeID == "") || (path != "" && nodeID != "") {
		return LibraryNode{}, ErrInvalid.New("Provide exactly one of path or nodeID")
	}
	query := url.Values{}
	if path != "" {
		query.Set("path", path)
	} else {
		query.Set("nodeID", nodeID)
	}
	data, _, err := c.request(ctx, http.MethodGet, "/api/v1/library/files", query, nil)
	if err != nil {
		return LibraryNode{}, err
	}
	var out LibraryNode
	if err := decodeData(data, &out); err != nil {
		return LibraryNode{}, err
	}
	if out.Links == nil {
		out.Links = []LibraryLink{}
	}
	return out, nil
}

// LibraryList lists direct children of one Library directory from GET /api/v1/library/files/list.
func (c *Client) LibraryList(ctx context.Context, path, after string, limit int) ([]LibraryNode, error) {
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
	data, _, err := c.request(ctx, http.MethodGet, "/api/v1/library/files/list", query, nil)
	if err != nil {
		return nil, err
	}
	out := []LibraryNode{}
	if err := decodeData(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// LibraryQueryRows queries rows from one Library table via POST /api/v1/library/tables/{id}/rows/query.
func (c *Client) LibraryQueryRows(ctx context.Context, tableID string, opts LibraryTableQueryOptions) (LibraryTableRowsPage, error) {
	if tableID == "" {
		return LibraryTableRowsPage{}, ErrInvalid.New("A table ID is required")
	}
	if _, err := pageQuery(opts.PageOptions); err != nil {
		return LibraryTableRowsPage{}, err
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
		return LibraryTableRowsPage{}, err
	}
	endpoint := "/api/v1/library/tables/" + url.PathEscape(tableID) + "/rows/query"
	data, _, err := c.request(ctx, http.MethodPost, endpoint, nil, bytes.NewReader(payload))
	if err != nil {
		return LibraryTableRowsPage{}, err
	}
	out := LibraryTableRowsPage{Fields: []LibraryTableFieldHeader{}, Items: []LibraryTableRow{}}
	if err := decodeData(data, &out); err != nil {
		return LibraryTableRowsPage{}, err
	}
	if out.Fields == nil {
		out.Fields = []LibraryTableFieldHeader{}
	}
	if out.Items == nil {
		out.Items = []LibraryTableRow{}
	}
	for i := range out.Items {
		if out.Items[i].Values == nil {
			out.Items[i].Values = map[string]any{}
		}
	}
	return out, nil
}
