// Package channelclient calls Channel tools over authenticated HTTP connections without replaying requests.
package channelclient

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"time"

	"github.com/vibeidle/morning/internal/base/channelrpc"
)

// Client uses ordinary HTTP or JSON-RPC 2.0 on one authenticated connection. It never replays
// requests or follows redirects, including after a connection replacement.
type Client struct {
	http    *http.Client
	rpc     *rpcTransport
	timeout time.Duration
	caller  func(context.Context, ToolRequest, func(ToolFrame) error) (jsontext.Value, error)
}

func New(transport http.RoundTripper, timeout time.Duration) *Client {
	return &Client{timeout: timeout, http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// NewRPC creates a Channel client backed by a channelrpc.Peer (Transport B WebSocket or Transport C stdio).
func NewRPC(peer *channelrpc.Peer, timeout time.Duration, opts RPCOptions) *Client {
	return &Client{
		timeout: timeout,
		rpc: &rpcTransport{
			peer:                   peer,
			timeout:                timeout,
			localFileRoot:          opts.LocalFileRoot,
			disableChunkedFileRead: opts.DisableChunkedFileRead,
		},
	}
}

// SetCaller delegates typed standard calls to the consumer that owns logging and declaration policy; raw CallTool bypasses this callback.
func (c *Client) SetCaller(caller func(context.Context, ToolRequest, func(ToolFrame) error) (jsontext.Value, error)) {
	c.caller = caller
}
