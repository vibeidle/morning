package platform

import (
	"context"
	"net/http"
	"strconv"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// DirectoryOptions holds query and pagination parameters for GET /api/v1/directory.
type DirectoryOptions struct {
	PageOptions
	Kind           string
	ChannelID      string
	Keyword        string
	IncludeMembers *bool
	Recorded       *bool
}

// DirectoryItem represents one person or group returned by GET /api/v1/directory.
type DirectoryItem struct {
	IdentityURI    string `json:"identityURI"`
	ChannelID      string `json:"channelID"`
	ChannelType    string `json:"channelType"`
	Kind           string `json:"kind"`
	SourceID       string `json:"sourceID"`
	Name           string `json:"name"`
	Remark         string `json:"remark,omitempty"`
	AvatarURL      string `json:"avatarURL,omitempty"`
	Summary        string `json:"summary,omitempty"`
	NotePreview    string `json:"notePreview,omitempty"`
	RefCount       int64  `json:"refCount"`
	LastActivityAt string `json:"lastActivityAt,omitempty"`
	Orphaned       bool   `json:"orphaned,omitzero"`
}

// DirectoryExcludedChannel discloses an authorized remote Channel omitted from local directory scanning.
type DirectoryExcludedChannel struct {
	ChannelID string `json:"channelID"`
	Reason    string `json:"reason"`
}

// DirectoryCoverage describes directory scan blind spots.
type DirectoryCoverage struct {
	ExcludedChannels []DirectoryExcludedChannel `json:"excludedChannels"`
}

// DirectoryPage is one paginated response from GET /api/v1/directory.
type DirectoryPage struct {
	Items      []DirectoryItem         `json:"items"`
	Pagination channelmodel.Pagination `json:"pagination"`
	Coverage   DirectoryCoverage       `json:"coverage"`
}

// Directory queries Morning's cross-channel directory at GET /api/v1/directory.
func (c *Client) Directory(ctx context.Context, opts DirectoryOptions) (DirectoryPage, error) {
	q, err := pageQuery(opts.PageOptions)
	if err != nil {
		return DirectoryPage{}, err
	}
	if opts.Kind != "" {
		q.Set("kind", opts.Kind)
	}
	if opts.ChannelID != "" {
		q.Set("channelID", opts.ChannelID)
	}
	if opts.Keyword != "" {
		q.Set("keyword", opts.Keyword)
	}
	if opts.IncludeMembers != nil {
		q.Set("includeMembers", strconv.FormatBool(*opts.IncludeMembers))
	}
	if opts.Recorded != nil {
		q.Set("recorded", strconv.FormatBool(*opts.Recorded))
	}
	data, _, err := c.request(ctx, http.MethodGet, "/api/v1/directory", q, nil)
	if err != nil {
		return DirectoryPage{}, err
	}
	result := DirectoryPage{
		Items:    []DirectoryItem{},
		Coverage: DirectoryCoverage{ExcludedChannels: []DirectoryExcludedChannel{}},
	}
	if err := decodeData(data, &result); err != nil {
		return DirectoryPage{}, err
	}
	if result.Items == nil {
		result.Items = []DirectoryItem{}
	}
	if result.Coverage.ExcludedChannels == nil {
		result.Coverage.ExcludedChannels = []DirectoryExcludedChannel{}
	}
	if err := validatePage(data, result.Pagination, nil, len(result.Items), opts.PageOptions, true); err != nil {
		return DirectoryPage{}, err
	}
	return result, nil
}
