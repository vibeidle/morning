package platform

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/url"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

// SearchTools returns the shared function catalog's JSON result.
// SearchTools finds tools by keywords or exact names; a non-empty channel (ID, alias or name) narrows to that Channel's extension tools.
func (c *Client) SearchTools(ctx context.Context, query, channel string, names ...string) (jsontext.Value, error) {
	params := url.Values{}
	if query != "" {
		params.Set("q", query)
	}
	if channel != "" {
		params.Set("channel", channel)
	}
	for _, name := range names {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			params.Add("names", trimmed)
		}
	}
	data, _, err := c.get(ctx, "/api/v1/toolcatalog", params)
	return data, err
}

// CallFunction serializes JSON arguments without shell or string interpolation and never retries.
func (c *Client) CallFunction(ctx context.Context, name string, args jsontext.Value) (string, error) {
	return c.CallFunctionWithKey(ctx, name, "", args, "")
}

// CallChannelFunction calls a Channel extension tool by its source name on the selected Channel (ID, alias or name).
func (c *Client) CallChannelFunction(ctx context.Context, name, channel string, args jsontext.Value) (string, error) {
	return c.CallFunctionWithKey(ctx, name, channel, args, "")
}

// CallFunctionWithKey leaves the call deadline to the target and the caller's context;
// the browsing timeout must not interrupt an in-flight write.
func (c *Client) CallFunctionWithKey(ctx context.Context, name, channel string, args jsontext.Value, key string) (string, error) {
	if c == nil {
		return "", ErrMissingAPIKey
	}
	body, err := json.Marshal(struct {
		Name       string         `json:"name"`
		Channel    string         `json:"channel,omitempty"`
		Args       jsontext.Value `json:"args"`
		RequestKey string         `json:"requestKey,omitempty"`
	}{name, channel, args, key})
	if err != nil {
		return "", err
	}
	caller, transport := *c, *c.http
	transport.Timeout = 0
	caller.http = &transport
	data, _, err := caller.request(ctx, "POST", "/api/v1/call", nil, bytes.NewReader(body))
	if err != nil && len(data) == 0 {
		return "", err
	}
	var result struct {
		Output string `json:"output"`
	}
	if decodeErr := decodeData(data, &result); decodeErr != nil {
		if err != nil {
			return "", err
		}
		if c.remoteCLI {
			return "", ErrRemoteInvalidResponse.New(errors.Describe(decodeErr).Detail)
		}
		return "", decodeErr
	}
	return result.Output, err
}
