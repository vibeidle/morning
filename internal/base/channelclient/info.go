package channelclient

import (
	"context"
)

// Info makes one call through the fixed account's reverse connection; the result does not trigger message archiving or automatic resending.
func (c *Client) Info(ctx context.Context) (InfoResp, error) {
	return c.standard[InfoResp](ctx, ToolChannelInfo, struct{}{})
}
