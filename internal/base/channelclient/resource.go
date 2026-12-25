package channelclient

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	stderrors "errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/vibeidle/morning/internal/base/channelrpc"
	"github.com/vibeidle/morning/pkg/errors"
)

const maxResourceListPages = 32

// ListResources reads one page of resource declarations from the Channel.
func (c *Client) ListResources(ctx context.Context, cursor string) (ResourceListResult, error) {
	if c.rpc != nil {
		return c.rpc.listResources(ctx, cursor)
	}
	path := "/resources"
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	raw, err := c.callResourceHTTP(ctx, http.MethodGet, path, nil, ErrResourcesUnsupported)
	if err != nil {
		return ResourceListResult{}, err
	}
	return decodeResourceListResult(raw)
}

// ListAllResources follows nextCursor across resource pages with a cycle and page-count guard.
func (c *Client) ListAllResources(ctx context.Context) ([]ResourceSpec, error) {
	var all []ResourceSpec
	seen := make(map[string]bool)
	cursor := ""
	for range maxResourceListPages {
		page, err := c.ListResources(ctx, cursor)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Resources...)
		if page.NextCursor == "" {
			if all == nil {
				all = []ResourceSpec{}
			}
			return all, nil
		}
		if page.NextCursor == cursor || seen[page.NextCursor] {
			return nil, errors.ErrUpstream.New("Channel resources pagination cursor repeated.")
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
	return nil, errors.ErrUpstream.New("Channel resources exceeded pagination page limit.")
}

// ReadResource reads one declared resource by URI from the Channel.
func (c *Client) ReadResource(ctx context.Context, uri string) (ResourceReadResult, error) {
	if strings.TrimSpace(uri) == "" {
		return ResourceReadResult{}, errors.ErrInvalidArgument.New("Resource URI is required.")
	}
	if c.rpc != nil {
		return c.rpc.readResource(ctx, uri)
	}
	raw, err := c.callResourceHTTP(ctx, http.MethodPost, "/resources/read", struct {
		URI string `json:"uri"`
	}{URI: uri}, ErrResourceNotFound)
	if err != nil {
		return ResourceReadResult{}, err
	}
	return decodeResourceReadResult(raw)
}

func (c *Client) callResourceHTTP(ctx context.Context, method, path string, input any, notFoundErr error) (jsontext.Value, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		if len(raw) > 1<<20 {
			return nil, errors.ErrInvalidArgument
		}
		body = io.NopCloser(bytes.NewReader(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://channel.internal"+path, body)
	if err != nil {
		return nil, err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(err, true)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, notFoundErr
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return nil, errors.ErrUpstream.New("Invalid Channel response type.")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return nil, transportError(err, true)
	}
	if len(raw) > 4<<20 {
		return nil, errors.ErrUpstream.New("Invalid Channel response size.")
	}
	var wire struct {
		Code    *string        `json:"code"`
		Data    jsontext.Value `json:"data"`
		Message string         `json:"message"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.Code == nil {
		return nil, errors.ErrUpstream.New("Invalid Channel response envelope.")
	}
	if *wire.Code != codeOK || resp.StatusCode != http.StatusOK {
		if *wire.Code == "" || *wire.Code == codeOK {
			return nil, errors.ErrUpstream.New("Invalid Channel error envelope.")
		}
		return nil, remoteErrorWithCode(resp.StatusCode, *wire.Code, wire.Data, wire.Message)
	}
	return wire.Data, nil
}

func (r *rpcTransport) listResources(ctx context.Context, cursor string) (ResourceListResult, error) {
	if r.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	params := map[string]any{}
	if cursor != "" {
		params["cursor"] = cursor
	}
	raw, err := r.peer.Call(ctx, channelrpc.MethodResourcesList, params)
	if err != nil {
		if rpcErr, ok := stderrors.AsType[*channelrpc.RPCError](err); ok && rpcErr.Code == channelrpc.CodeMethodNotFound {
			return ResourceListResult{}, ErrResourcesUnsupported
		}
		return ResourceListResult{}, mapRPCTransportError(err, true)
	}
	if len(raw) > 4<<20 {
		return ResourceListResult{}, errors.ErrUpstream.New("Invalid Channel response size.")
	}
	return decodeResourceListResult(raw)
}

func (r *rpcTransport) readResource(ctx context.Context, uri string) (ResourceReadResult, error) {
	if r.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	raw, err := r.peer.Call(ctx, channelrpc.MethodResourcesRead, map[string]any{"uri": uri})
	if err != nil {
		if rpcErr, ok := stderrors.AsType[*channelrpc.RPCError](err); ok {
			switch rpcErr.Code {
			case channelrpc.CodeMethodNotFound:
				return ResourceReadResult{}, ErrResourcesUnsupported
			case channelrpc.CodeResourceNotFound:
				return ResourceReadResult{}, ErrResourceNotFound
			}
		}
		return ResourceReadResult{}, mapRPCTransportError(err, true)
	}
	if len(raw) > 4<<20 {
		return ResourceReadResult{}, errors.ErrUpstream.New("Invalid Channel response size.")
	}
	return decodeResourceReadResult(raw)
}

func decodeResourceListResult(raw jsontext.Value) (ResourceListResult, error) {
	if !validToolObject(raw) {
		return ResourceListResult{}, ErrResourcesInvalid.New("Invalid resource list result.")
	}
	var wire struct {
		Resources  *[]ResourceSpec `json:"resources"`
		NextCursor string          `json:"nextCursor"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.Resources == nil {
		return ResourceListResult{}, ErrResourcesInvalid.New("Resource list must include a resources array.")
	}
	for _, spec := range *wire.Resources {
		if strings.TrimSpace(spec.URI) == "" || strings.TrimSpace(spec.Name) == "" {
			return ResourceListResult{}, ErrResourcesInvalid.New("Resource declaration requires non-empty uri and name.")
		}
		if spec.Size != nil && *spec.Size < 0 {
			return ResourceListResult{}, ErrResourcesInvalid.New("Resource declaration size must be non-negative.")
		}
	}
	return ResourceListResult{Resources: *wire.Resources, NextCursor: wire.NextCursor}, nil
}

func decodeResourceReadResult(raw jsontext.Value) (ResourceReadResult, error) {
	if !validToolObject(raw) {
		return ResourceReadResult{}, ErrResourcesInvalid.New("Invalid resource read result.")
	}
	var wire struct {
		Contents *[]ResourceContent `json:"contents"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.Contents == nil {
		return ResourceReadResult{}, ErrResourcesInvalid.New("Resource read must include a contents array.")
	}
	for _, item := range *wire.Contents {
		if strings.TrimSpace(item.URI) == "" {
			return ResourceReadResult{}, ErrResourcesInvalid.New("Resource content requires a non-empty uri.")
		}
		if item.Text != "" && item.Blob != "" {
			return ResourceReadResult{}, ErrResourcesInvalid.New("Resource content cannot include both text and blob.")
		}
	}
	return ResourceReadResult{Contents: *wire.Contents}, nil
}
