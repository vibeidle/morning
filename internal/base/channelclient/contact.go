package channelclient

import (
	"context"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// GetContact makes one call through the fixed account's reverse connection; the result does not trigger message archiving or automatic resending.
func (c *Client) GetContact(ctx context.Context, contactID string) (ContactResp, error) {
	if !base.ValidKey(contactID) {
		return ContactResp{}, errors.ErrInvalidArgument
	}
	result, err := c.standard[ContactResp](ctx, ToolContactGet, map[string]string{"contactID": contactID})
	if err == nil && (result.ID != contactID) {
		return ContactResp{}, errors.ErrUpstream.New("Channel returned a different or invalid source entity.")
	}
	if err != nil {
		return ContactResp{}, err
	}
	return result, nil
}
