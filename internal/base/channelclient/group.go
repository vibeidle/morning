package channelclient

import (
	"context"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// GetGroup makes one call through the fixed account's reverse connection; the result does not trigger message archiving or automatic resending.
func (c *Client) GetGroup(ctx context.Context, groupID string) (GroupResp, error) {
	if !base.ValidKey(groupID) {
		return GroupResp{}, errors.ErrInvalidArgument
	}
	result, err := c.standard[GroupResp](ctx, ToolGroupGet, map[string]string{"groupID": groupID})
	if err == nil && (result.ID != groupID) {
		return GroupResp{}, errors.ErrUpstream.New("Channel returned a different or invalid source entity.")
	}
	if err != nil {
		return GroupResp{}, err
	}
	if result.Members == nil {
		return GroupResp{}, errors.ErrUpstream.New("Channel group details must include complete members.")
	}
	return result, nil
}
