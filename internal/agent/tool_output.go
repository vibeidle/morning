package agent

import (
	"context"
	"encoding/json/jsontext"
	"log/slog"
	"runtime/debug"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
)

// ToolResult stores text or multimodal content blocks; blocks are used when Content is nonempty.
type ToolResult struct {
	// IsError marks a failed tool outcome for provider adapters.
	IsError bool
	// Text is the text result.
	Text string
	// Content contains text and media blocks; media stores only stable references.
	Content []llm.Part
}

// ContentTools is the tool host capability for returning media; ordinary text tools continue to use Tools.
type ContentTools interface {
	ExecuteContent(context.Context, tool.ResolvedTool, jsontext.Value) (ToolResult, error)
}

func executeTool(ctx context.Context, tools Tools, t tool.ResolvedTool, args jsontext.Value) (out ToolResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("tool execution panicked", "toolID", t.ID, "callID", ToolCallIDFrom(ctx), "panic", r, "stack", string(debug.Stack()))
			out = ToolResult{}
			err = tool.PanicError()
		}
	}()
	if typed, ok := tools.(ContentTools); ok {
		return typed.ExecuteContent(ctx, t, args)
	}
	text, err := tools.Execute(ctx, t, args)
	return ToolResult{Text: text}, err
}

// toolMessage is the sole constructor for tool result messages, taking call identity from the model request.
func toolMessage(call llm.ToolCall, result ToolResult) llm.Message {
	message := llm.ToolMessage(call, result.Text, result.Content)
	message.IsError = result.IsError
	return message
}
