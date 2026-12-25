// Package mcp exposes Morning's read-only MCP stdio server surface.
package mcp

import (
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibeidle/morning/pkg/errors"
)

var (
	// ErrInvalidURI indicates a malformed, relative, traversal, or unsupported MCP resource URI.
	ErrInvalidURI = errors.Define(
		"morningmcp.invalid_uri",
		errors.InvalidArgument,
		"Invalid Morning resource URI",
		"Use morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId} with each opaque ID percent-encoded.",
	)
	// ErrInvalidArgument indicates a correctable tool argument violation before calling Morning.
	ErrInvalidArgument = errors.Define(
		"morningmcp.invalid_argument",
		errors.InvalidArgument,
		"One or more tool arguments are invalid",
		"Correct the reported parameter constraints and retry.",
	)
)

// toolErrorResult formats a tool execution failure with isError=true and safe actionable text.
func toolErrorResult(err error) *mcp.CallToolResult {
	report := errors.Describe(err)
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{
			&mcp.TextContent{Text: report.Text()},
		},
	}
}

// resourceError maps resource read failures to clean JSON-RPC errors without leaking internals.
func resourceError(uri string, err error) error {
	report := errors.Describe(err)
	switch report.Kind {
	case errors.InvalidArgument, errors.BadRequest:
		return &jsonrpc.Error{
			Code:    jsonrpc.CodeInvalidParams,
			Message: report.Text(),
		}
	case errors.NotFound:
		return mcp.ResourceNotFoundError(uri)
	default:
		return &jsonrpc.Error{
			Code:    jsonrpc.CodeInternalError,
			Message: report.Text(),
		}
	}
}
