package platform

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/url"

	base "github.com/vibeidle/morning/internal/base/model"
)

// Remote is the public link projection; no credential is returned by the server.
type Remote struct {
	// ID and Name identify the owning instance.
	ID string `json:"id"`
	// Name is refreshed from the remote instance.
	Name string `json:"name"`
	// Alias is the locally assigned reference.
	Alias string `json:"alias"`
	// Local identifies this instance itself.
	Local bool `json:"local"`
	// URL is set only for configured outbound links.
	URL string `json:"url,omitempty"`
	// Enabled permits outbound retries.
	Enabled bool `json:"enabled"`
	// OutboundConnected reports the dialed direction.
	OutboundConnected bool `json:"outboundConnected"`
	// InboundConnected reports the accepted direction.
	InboundConnected bool `json:"inboundConnected"`
	// Accessor identifies the local key used for the inbound direction.
	Accessor string `json:"accessor,omitempty"`
	// SharedChannelPermissions is the outbound local Channel selection.
	SharedChannelPermissions []base.ChannelPermission `json:"sharedChannelPermissions"`
	// ReceivedChannelIDs contains the current share received on the inbound link.
	ReceivedChannelIDs []string `json:"receivedChannelIDs"`
	// ShareError reports a refused share.
	ShareError string `json:"shareError,omitempty"`
	// LastError is a safe explanation of the latest outbound failure.
	LastError string `json:"lastError,omitempty"`
}

// AddRemote verifies and saves an outbound link, or updates a disconnected link's key.
func (c *Client) AddRemote(ctx context.Context, address, key string, alias *string) (Remote, error) {
	body, err := json.Marshal(struct {
		URL   string  `json:"url"`
		Key   string  `json:"key"`
		Alias *string `json:"alias,omitempty"`
	}{address, key, alias})
	if err != nil {
		return Remote{}, err
	}
	raw, _, err := c.request(ctx, "POST", "/api/v1/remotes", nil, bytes.NewReader(body))
	if err != nil {
		return Remote{}, err
	}
	var row Remote
	err = decodeData(raw, &row)
	return row, err
}

// Remotes lists known identities and their independent connection directions.
func (c *Client) Remotes(ctx context.Context) ([]Remote, error) {
	raw, _, err := c.get(ctx, "/api/v1/remotes", nil)
	if err != nil {
		return nil, err
	}
	var result struct {
		Items []Remote `json:"items"`
	}
	err = decodeData(raw, &result)
	return result.Items, err
}

// RemoveRemote stops the outbound direction resolved by ID, alias or name.
func (c *Client) RemoveRemote(ctx context.Context, ref string) error {
	_, _, err := c.request(ctx, "DELETE", "/api/v1/remotes/"+url.PathEscape(ref), nil, nil)
	return err
}

// ShareRemote replaces the outbound selection; an empty list withdraws every share.
func (c *Client) ShareRemote(ctx context.Context, ref string, grants []base.ChannelPermission) (Remote, error) {
	body, err := json.Marshal(struct {
		ChannelPermissions []base.ChannelPermission `json:"channelPermissions"`
	}{grants})
	if err != nil {
		return Remote{}, err
	}
	raw, _, err := c.request(ctx, "PUT", "/api/v1/remotes/"+url.PathEscape(ref)+"/shares", nil, bytes.NewReader(body))
	if err != nil {
		return Remote{}, err
	}
	var row Remote
	err = decodeData(raw, &row)
	return row, err
}
