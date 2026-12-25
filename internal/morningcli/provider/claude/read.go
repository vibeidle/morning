package claude

import (
	"context"
	json "encoding/json/v2"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// ReadBodies reconstructs input and block bodies on demand from indexed JSONL spans without replaying the session.
func (p *Provider) ReadBodies(ctx context.Context, groups [][]store.SourceRef) ([]channelmodel.Submessage, error) {
	values, err := provider.ReadSourceGroups(ctx, p.store, groups)
	if err != nil {
		return nil, err
	}
	result := make([]channelmodel.Submessage, len(groups))
	for index, refs := range groups {
		var block provider.Block
		for part, ref := range refs {
			var item envelope
			if err := json.Unmarshal(values[index][part], &item); err != nil {
				return nil, err
			}
			if ref.NativeID != "" && item.UUID != ref.NativeID {
				return nil, provider.ErrSourceChanged.New("The indexed Claude record has a different identity")
			}
			text, content := parseContent(item.Message)
			switch ref.Role {
			case "input":
				block.Type, block.Text = "text", text
			case "compaction":
				block.Type, block.Text = "compaction", "Context compacted"
				var metadata struct {
					Summary string `json:"summary"`
				}
				if len(item.CompactMetadata) > 0 && json.Unmarshal(item.CompactMetadata, &metadata) == nil && metadata.Summary != "" {
					block.Text = metadata.Summary
				}
			case "block", "result":
				if ref.Selector < 0 || ref.Selector >= len(content) {
					return nil, provider.ErrSourceChanged.New("The indexed Claude block no longer exists")
				}
				value := content[ref.Selector]
				if ref.Role == "result" {
					if block.Tool == nil || block.Tool.CallID != value.ToolUseID {
						return nil, provider.ErrSourceChanged.New("The indexed Claude tool result no longer matches its call")
					}
					block.Tool.Output = parseResultContent(value.Content)
					block.Tool.Status = "succeeded"
					if value.IsError {
						block.Tool.Error, block.Tool.Status, block.Tool.Failed = "The tool reported an error", "failed", true
					}
					continue
				}
				switch value.Type {
				case "text":
					block.Type, block.Text = "text", value.Text
				case "thinking":
					block.Type, block.Text = "reasoning", value.Thinking
				case "image":
					block.Type = "image"
				case "tool_use":
					block.Type = "tool"
					block.Tool = &provider.Tool{
						CallID:    value.ID,
						Name:      value.Name,
						Arguments: string(value.Input),
						Kind:      provider.KindForTool(value.Name),
						Status:    "running",
					}
				default:
					return nil, provider.ErrSourceChanged.New("The indexed Claude block has an unsupported type")
				}
			default:
				return nil, provider.ErrSourceChanged.New("The indexed Claude reference has an unsupported role")
			}
		}
		sub, err := provider.SourceSubmessage(block)
		if err != nil {
			return nil, err
		}
		result[index] = sub
	}
	return result, nil
}
