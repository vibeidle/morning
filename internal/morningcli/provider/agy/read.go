package agy

import (
	"context"
	json "encoding/json/v2"
	"strconv"
	"strings"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// ReadBodies reconstructs Antigravity message and block bodies on demand from single or chunked JSONL files.
func (p *Provider) ReadBodies(ctx context.Context, groups [][]store.SourceRef) ([]channelmodel.Submessage, error) {
	values, err := provider.ReadSourceGroups(ctx, p.store, groups)
	if err != nil {
		return nil, err
	}
	result := make([]channelmodel.Submessage, len(groups))
	for index, refs := range groups {
		if len(refs) == 0 {
			return nil, provider.ErrSourceChanged.New("The Antigravity item has no source reference")
		}
		var first transcriptLine
		if err := json.Unmarshal(values[index][0], &first); err != nil || !first.StepIndex.Set {
			return nil, provider.ErrSourceChanged.New("The indexed Antigravity record is no longer readable")
		}
		wantNative := "step:" + strconv.Itoa(first.StepIndex.Value)
		if refs[0].NativeID != "" && refs[0].NativeID != wantNative {
			return nil, provider.ErrSourceChanged.New("The indexed Antigravity record has a different step identity")
		}

		var block provider.Block
		switch refs[0].Role {
		case "input":
			block.Type = "text"
			block.Text = extractUserRequest(first.Content)
		case "system_input":
			block.Type = "text"
			block.Text = strings.TrimSpace(first.Content)
		case "system":
			block.Type = "notice"
			block.Text = strings.TrimSpace(first.Content)
		case "thinking":
			block.Type = "reasoning"
			block.Text = first.Thinking
		case "text":
			block.Type = "text"
			block.Text = first.Content
		case "tool":
			if refs[0].Selector < 0 || refs[0].Selector >= len(first.ToolCalls) {
				return nil, provider.ErrSourceChanged.New("The indexed Antigravity tool call no longer exists")
			}
			block.Type = "tool"
			block.Tool = buildToolCall(first.StepIndex.Value, refs[0].Selector, first.ToolCalls[refs[0].Selector])
			for part := 1; part < len(refs); part++ {
				if refs[part].Role != "result" {
					continue
				}
				var resLine transcriptLine
				if err := json.Unmarshal(values[index][part], &resLine); err != nil || !resLine.StepIndex.Set {
					return nil, provider.ErrSourceChanged.New("The indexed Antigravity tool result is no longer readable")
				}
				resNative := "step:" + strconv.Itoa(resLine.StepIndex.Value)
				if refs[part].NativeID != "" && refs[part].NativeID != resNative {
					return nil, provider.ErrSourceChanged.New("The indexed Antigravity tool result has a different step identity")
				}
				applyToolResult(block.Tool, resLine.Content, resLine.Status)
			}
		default:
			return nil, provider.ErrSourceChanged.New("The indexed Antigravity reference has an unsupported role")
		}
		sub, err := provider.SourceSubmessage(block)
		if err != nil {
			return nil, err
		}
		result[index] = sub
	}
	return result, nil
}
