package codex

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

func inputReference(ref store.SourceRef) store.SourceRef {
	ref.Role = "input:" + ref.Role
	return ref
}

func referencedItem(raw jsontext.Value, ref store.SourceRef) (itemEntry, error) {
	role := strings.TrimPrefix(ref.Role, "input:")
	var envelope rolloutEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return itemEntry{}, err
	}
	var itemRaw jsontext.Value
	switch role {
	case "response":
		if envelope.Type != "response_item" {
			return itemEntry{}, provider.ErrSourceChanged.New("The indexed Codex response record changed")
		}
		itemRaw = envelope.Payload
	case "completed":
		var payload struct {
			Type string         `json:"type"`
			Item jsontext.Value `json:"item"`
		}
		if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
			return itemEntry{}, err
		}
		if envelope.Type != "event_msg" || payload.Type != "item_completed" {
			return itemEntry{}, provider.ErrSourceChanged.New("The indexed Codex completion record changed")
		}
		itemRaw = payload.Item
	case "compacted":
		if envelope.Type != "compacted" {
			return itemEntry{}, provider.ErrSourceChanged.New("The indexed Codex compaction record changed")
		}
		var payload struct {
			Message     string `json:"message"`
			Summary     string `json:"summary"`
			SummaryText string `json:"summary_text"`
			Text        string `json:"text"`
		}
		_ = json.Unmarshal(envelope.Payload, &payload)
		item := &codexItem{
			Type:    "contextCompaction",
			Message: cmp.Or(payload.Message, payload.Summary, payload.SummaryText, payload.Text, "Context compacted"),
		}
		return itemEntry{ID: ref.NativeID, Typ: "contextCompaction", Payload: item, Ref: ref}, nil
	default:
		return itemEntry{}, fmt.Errorf("codex: unsupported source reference role %q", ref.Role)
	}
	if len(itemRaw) == 0 || !itemRaw.IsValid() {
		return itemEntry{}, provider.ErrSourceChanged.New("The indexed Codex item is no longer available")
	}
	var decoded codexItem
	if err := json.Unmarshal(itemRaw, &decoded); err != nil {
		return itemEntry{}, provider.ErrSourceChanged.Wrap(err, "The indexed Codex item could not be decoded")
	}
	return itemEntry{ID: ref.NativeID, Typ: cmp.Or(ref.Kind, decoded.Type), Payload: &decoded, Ref: ref}, nil
}

// ReadBodies reads item bodies and their tool outputs from Codex .jsonl or .jsonl.zst rollout lines.
func (p *Provider) ReadBodies(ctx context.Context, groups [][]store.SourceRef) ([]channelmodel.Submessage, error) {
	values, err := provider.ReadSourceGroups(ctx, p.store, groups)
	if err != nil {
		return nil, err
	}
	result := make([]channelmodel.Submessage, len(groups))
	for index, refs := range groups {
		if len(refs) == 0 {
			return nil, provider.ErrSourceChanged.New("The Codex item has no source reference")
		}
		var first itemEntry
		outputs := newOutputMaps()
		for part, ref := range refs {
			entry, err := referencedItem(values[index][part], ref)
			if err != nil {
				return nil, err
			}
			if part == 0 {
				first = entry
			}
			collectOutput(outputs, entry)
		}
		var block provider.Block
		if strings.HasPrefix(refs[0].Role, "input:") {
			block.Type, block.Text = "text", userTextValue(first.Payload)
		} else {
			var found bool
			block, found = convertItem(outputs, first)
			if !found {
				return nil, provider.ErrSourceChanged.New("The indexed Codex block is no longer readable")
			}
		}
		result[index], err = provider.SourceSubmessage(block)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}
