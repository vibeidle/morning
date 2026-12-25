package channelclient

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"

	"github.com/vibeidle/morning/pkg/errors"
)

// ReadUIManifest discovers and reads the Channel's UI manifest resource by MIME type.
// It returns (nil, false, nil) when the Channel does not support resources or declares no UI manifest resource,
// ErrResourcesInvalid when the declaration or payload is malformed, and transport errors otherwise.
func (c *Client) ReadUIManifest(ctx context.Context) (jsontext.Value, bool, error) {
	resources, err := c.ListAllResources(ctx)
	if err != nil {
		if errors.Is(err, ErrResourcesUnsupported) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return c.ReadUIManifestFrom(ctx, resources)
}

// ReadUIManifestFrom reads the Channel's UI manifest from an already-fetched resource list.
func (c *Client) ReadUIManifestFrom(ctx context.Context, resources []ResourceSpec) (jsontext.Value, bool, error) {
	var target *ResourceSpec
	for i := range resources {
		if resources[i].MIMEType != UIManifestMIMEType {
			continue
		}
		if target != nil {
			return nil, false, ErrResourcesInvalid.New("Channel declared multiple UI manifest resources.")
		}
		target = &resources[i]
	}
	if target == nil {
		return nil, false, nil
	}
	readRes, err := c.ReadResource(ctx, target.URI)
	if err != nil {
		return nil, false, err
	}
	if len(readRes.Contents) != 1 {
		return nil, false, ErrResourcesInvalid.New("UI manifest resource must return exactly one content item.")
	}
	item := readRes.Contents[0]
	var raw []byte
	switch {
	case item.Text != "":
		raw = []byte(item.Text)
	case item.Blob != "":
		decoded, decErr := base64.StdEncoding.DecodeString(item.Blob)
		if decErr != nil {
			return nil, false, ErrResourcesInvalid.New("UI manifest resource blob is not valid base64.")
		}
		raw = decoded
	default:
		return nil, false, ErrResourcesInvalid.New("UI manifest resource content is empty.")
	}
	if len(raw) == 0 {
		return nil, false, ErrResourcesInvalid.New("UI manifest resource content is empty.")
	}
	return jsontext.Value(raw), true, nil
}
