package pi

import (
	"cmp"
	"context"
	json "encoding/json/v2"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// ReadBodies reconstructs Pi input, assistant block, tool result, and compaction bodies on demand from source JSONL.
func (p *Provider) ReadBodies(ctx context.Context, groups [][]store.SourceRef) ([]channelmodel.Submessage, error) {
	values, err := provider.ReadSourceGroups(ctx, p.store, groups)
	if err != nil {
		return nil, err
	}
	result := make([]channelmodel.Submessage, len(groups))
	for index, refs := range groups {
		var block provider.Block
		for part, ref := range refs {
			var item entry
			if err := json.Unmarshal(values[index][part], &item); err != nil {
				return nil, err
			}
			if item.ID != ref.NativeID {
				return nil, provider.ErrSourceChanged.New("The indexed Pi entry has a different identity")
			}
			if ref.Role == "summary" {
				block.Type, block.Text = "compaction", cmp.Or(item.Summary, "Context compacted")
				continue
			}
			var payload message
			if err := json.Unmarshal(item.Message, &payload); err != nil {
				return nil, err
			}
			switch ref.Role {
			case "input":
				block.Type, block.Text = "text", userText(payload.Content)
			case "block":
				var turn provider.Turn
				item.ref = ref
				appendContent(&turn, item, payload.Content, time.Time{})
				found := false
				for _, candidate := range turn.Blocks {
					if candidate.SourceRefs[0].Selector == ref.Selector {
						block, found = candidate, true
						break
					}
				}
				if !found {
					return nil, provider.ErrSourceChanged.New("The indexed Pi block no longer exists")
				}
			case "result":
				if block.Tool == nil || block.Tool.CallID != payload.ToolCallID {
					return nil, provider.ErrSourceChanged.New("The indexed Pi tool result no longer matches its call")
				}
				turn := provider.Turn{Blocks: []provider.Block{block}}
				attachResult(&turn, payload.Content, payload.ToolCallID, payload.IsError, nil)
				block = turn.Blocks[0]
			default:
				return nil, provider.ErrSourceChanged.New("The indexed Pi reference has an unsupported role")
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
