// Package transcript projects source material without executing or archiving it.
package transcript

import (
	"context"
	"encoding/json/v2"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	maxSubmessageArgBytes    = 512
	maxSubmessageOutputBytes = 3072
	toolBodyFoldedMarker     = "\n[tool body folded]\n"
)

// Reader supplies original blocks under the caller's current source authority.
type Reader interface {
	ListSubmessages(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error)
}

// Read traverses every available block within the source-byte budget. Folding is
// a readable projection; incomplete source reads are never proof of coverage.
func Read(ctx context.Context, reader Reader, message model.Message, backup bool) (model.MessageInput, []string, error) {
	seenBlocks := map[string]bool{}
	out := model.MessageInput{
		ID:              message.ID,
		ChannelID:       message.ChannelID,
		SessionID:       message.SessionID,
		SessionName:     message.SessionName,
		SenderID:        message.SenderID,
		SenderName:      message.SenderName,
		IsSelf:          message.IsSelf,
		IsMentionSelf:   message.IsMentionSelf,
		Time:            message.Time,
		Type:            message.Type,
		Content:         fold(message.Content, seenBlocks),
		ReplyTo:         message.ReplyTo,
		Media:           message.Media.Bytes(),
		Mentions:        message.Mentions.Bytes(),
		Payload:         SanitizeStandardPayload(message.Payload.Bytes()),
		SubmessageCount: int(message.SubmessageCount),
	}
	limits := []string{}
	media := []base.Media{}
	if !message.Media.IsSQLNull() {
		if err := json.Unmarshal(message.Media.Bytes(), &media); err != nil {
			return out, limits, err
		}
	}
	bytes := message.Size()
	if bytes > 4<<20 {
		return out, limits, errors.ErrResourceExhausted.New("Transcript source exceeds 4 MiB; coverage is incomplete")
	}
	seen := map[string]bool{}
	readCount := 0
	appendBlock := func(item model.Submessage, scope string) error {
		if item.ID != "" && seen[scope+"\x00"+item.ID] {
			return nil
		}
		if item.ID != "" {
			seen[scope+"\x00"+item.ID] = true
		}
		readCount++
		if scope == "paged" {
			bytes += item.Size()
		}
		if bytes > 4<<20 {
			return errors.ErrResourceExhausted.New("Transcript source exceeds 4 MiB; coverage is incomplete")
		}
		if item.Truncated {
			out.SubmessagesTruncated = true
		}
		if !item.Media.IsSQLNull() {
			var attachments []base.Media
			if err := json.Unmarshal(item.Media.Bytes(), &attachments); err != nil {
				return err
			}
			media = append(media, attachments...)
		}
		data, err := item.DecodeSubmessageData()
		if err != nil {
			return err
		}
		content := fold(item.Content, seenBlocks)
		if (item.Type == "text" || item.Type == "reasoning") && content != "" && (item.SenderID == "" || item.SenderID == message.SenderID) && strings.Contains(out.Content, content) {
			content = ""
		}
		projected := model.MessageSubmessage{SenderID: item.SenderID, SenderName: item.SenderName, Time: item.Time, Position: item.Position, Type: item.Type, Status: item.Status, Name: data.Name, Arguments: excerpt(Fold(string(data.Arguments)), maxSubmessageArgBytes), Output: excerpt(Fold(data.Output), maxSubmessageOutputBytes), Error: Fold(data.Error), Content: content, Truncated: item.Truncated}
		if content != "" || data.Name != "" || data.Output != "" || data.Error != "" || item.Status == model.MessageStatusFailed {
			out.Submessages = append(out.Submessages, projected)
		}
		return nil
	}
	var inline func([]channelclient.SubmessageResp, string) error
	inline = func(items []channelclient.SubmessageResp, scope string) error {
		for index, item := range items {
			media, err := sqltype.EncodeJSON(item.Media)
			if err != nil {
				return err
			}
			var data sqltype.JSON
			if len(item.Data) > 0 {
				data, err = sqltype.ParseJSON(item.Data)
				if err != nil {
					return err
				}
			}
			block := model.Submessage{ID: item.ID, SenderID: item.SenderID, SenderName: item.SenderName, Time: item.Time, Position: int64(item.Position), Type: item.Type, Status: item.Status, Content: item.Content, Media: media, Data: data, Truncated: item.Truncated}
			if err := appendBlock(block, scope); err != nil {
				return err
			}
			if item.SubmessageCount > len(item.Submessages) {
				out.SubmessagesTruncated = true
			}
			if err := inline(item.Submessages, scope+"/"+strconv.Itoa(index)); err != nil {
				return err
			}
		}
		return nil
	}
	inlineCount := 0
	if !message.Submessages.IsSQLNull() {
		items, err := message.Submessages.Decode[[]channelclient.SubmessageResp]()
		if err != nil {
			return out, limits, err
		}
		inlineCount = len(items)
		if len(items) > 0 && int64(len(items)) < message.SubmessageCount {
			out.SubmessagesTruncated = true
		}
		if err := inline(items, "inline"); err != nil {
			return out, limits, err
		}
	}
	if inlineCount == 0 && message.SubmessageCount > 0 {
		if backup {
			out.SubmessagesTruncated = true
			limits = append(limits, "Offline backup does not contain on-demand transcript blocks")
		} else {
			query := model.SubmessageQuery{SessionID: message.SessionID, MessageID: message.ID, Limit: 100}
			cursors := map[string]bool{}
			for {
				if err := ctx.Err(); err != nil {
					return out, limits, err
				}
				page, err := reader.ListSubmessages(ctx, message.ChannelID, query)
				if err != nil {
					return out, limits, err
				}
				for _, item := range page.Items {
					if item.SessionID != "" && item.SessionID != message.SessionID || item.MessageID != "" && item.MessageID != message.ID {
						return out, limits, errors.ErrUpstream.New("Transcript block belongs to another message")
					}
					if err := appendBlock(item, "paged"); err != nil {
						return out, limits, err
					}
				}
				if !page.Pagination.HasMoreAfter {
					if int64(readCount) < message.SubmessageCount {
						out.SubmessagesTruncated = true
					}
					break
				}
				next := page.Pagination.AfterCursor
				if len(page.Items) == 0 || next == "" || next == query.After || cursors[next] {
					return out, limits, errors.ErrUpstream.New("Transcript pagination did not advance")
				}
				cursors[next] = true
				query.After = next
			}
		}
	}
	if out.SubmessagesTruncated {
		limits = append(limits, "Source transcript is incomplete or truncated; missing content is unknown")
	}
	if len(media) > 0 {
		raw, err := json.Marshal(media)
		if err != nil {
			return out, limits, err
		}
		out.Media = raw
	}
	return out, limits, nil
}

// Fold removes repeated complete quote/code blocks, preserving ordinary prose
// and the first exact occurrence rather than guessing semantic equivalence.
func Fold(text string) string { return fold(text, map[string]bool{}) }

func fold(text string, seen map[string]bool) string {
	text = model.ReplaceNUL(text)
	lines := strings.Split(text, "\n")
	out := []string{}
	for i := 0; i < len(lines); {
		start := i
		trimmed := strings.TrimSpace(lines[i])
		fence := ""
		if strings.HasPrefix(trimmed, "```") {
			fence = "```"
		} else if strings.HasPrefix(trimmed, "~~~") {
			fence = "~~~"
		}
		switch {
		case fence != "":
			i++
			for i < len(lines) {
				closing := strings.HasPrefix(strings.TrimSpace(lines[i]), fence)
				i++
				if closing {
					break
				}
			}
		case strings.HasPrefix(trimmed, ">"):
			i++
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				i++
			}
		default:
			out = append(out, lines[i])
			i++
			continue
		}
		block := strings.Join(lines[start:i], "\n")
		if !seen[block] {
			out = append(out, block)
			seen[block] = true
		} else {
			out = append(out, "[repeated block folded]")
		}
	}
	return strings.Join(out, "\n")
}

// excerpt keeps both ends, including the final result or failure paragraph.
func excerpt(text string, budget int) string {
	if len(text) <= budget {
		return text
	}
	head, tail := budget/2, budget/2
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	start := len(text) - tail
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return text[:head] + toolBodyFoldedMarker + text[start:]
}

// projectInlineSubmessages projects inline submessages from a model.Message using the same
// folding and 512/3072 truncation rules as Read, without invoking on-demand submessage RPCs.
func projectInlineSubmessages(message model.Message) ([]model.MessageSubmessage, bool) {
	if message.Submessages.IsSQLNull() {
		return nil, false
	}
	items, err := message.Submessages.Decode[[]channelclient.SubmessageResp]()
	if err != nil || len(items) == 0 {
		return nil, false
	}
	seenBlocks := map[string]bool{}
	foldedParent := fold(message.Content, seenBlocks)
	seen := map[string]bool{}
	var out []model.MessageSubmessage
	truncated := int64(len(items)) < message.SubmessageCount

	var walk func([]channelclient.SubmessageResp, string)
	walk = func(list []channelclient.SubmessageResp, scope string) {
		for idx, item := range list {
			if item.ID != "" {
				key := scope + "\x00" + item.ID
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			if item.Truncated {
				truncated = true
			}
			var data model.SubmessageData
			if len(item.Data) > 0 {
				if parsed, err := sqltype.ParseJSON(item.Data); err == nil {
					if decoded, err := (model.Submessage{Data: parsed}).DecodeSubmessageData(); err == nil {
						data = decoded
					}
				}
			}
			content := fold(item.Content, seenBlocks)
			if (item.Type == "text" || item.Type == "reasoning") && content != "" && (item.SenderID == "" || item.SenderID == message.SenderID) && strings.Contains(foldedParent, content) {
				content = ""
			}
			projected := model.MessageSubmessage{
				SenderID:   item.SenderID,
				SenderName: item.SenderName,
				Time:       item.Time,
				Position:   int64(item.Position),
				Type:       item.Type,
				Status:     item.Status,
				Name:       data.Name,
				Arguments:  excerpt(Fold(string(data.Arguments)), maxSubmessageArgBytes),
				Output:     excerpt(Fold(data.Output), maxSubmessageOutputBytes),
				Error:      Fold(data.Error),
				Content:    content,
				Truncated:  item.Truncated,
			}
			if content != "" || data.Name != "" || data.Output != "" || data.Error != "" || item.Status == model.MessageStatusFailed {
				out = append(out, projected)
			}
			if item.SubmessageCount > len(item.Submessages) {
				truncated = true
			}
			if len(item.Submessages) > 0 {
				walk(item.Submessages, scope+"/"+strconv.Itoa(idx))
			}
		}
	}
	walk(items, "inline")
	return out, truncated
}
