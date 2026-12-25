package chat

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// history never replays tools. RecentMessages bounds the source window before excluding reply segments,
// their answered inputs, and host input already in Agent context, including notifications held by a question.
// Other assistant messages remain source material; system wake-ups are prompts, not assistant speech.
func (s *Service) history(ctx context.Context, cfg model.RunConfig) ([]jsontext.Value, error) {
	input := []jsontext.Value{}
	cursor := ""
	cursors := map[string]bool{}
	seen := map[string]bool{}
	answered := map[string]bool{}
	end := cfg.EndAt
	remaining := max(0, cfg.RecentMessages-1)
	for remaining > 0 {
		q := model.MessageQuery{SessionID: chatSessionRef(cfg).SessionID, End: end.Format(time.RFC3339Nano), Before: cmp.Or(cursor, "END"), Limit: int(min(100, remaining))}
		var page model.MessagePage
		var err error

		var saved model.ChatMessagePage
		saved, err = s.store.ChatMessages(ctx, q)
		page.Pagination = saved.Pagination
		for _, m := range saved.Items {
			page.Items = append(page.Items, m.Message())
		}

		if err != nil {
			return nil, err
		}
		next := ""
		if page.Pagination.HasMoreBefore {
			next = page.Pagination.BeforeCursor
			if len(page.Items) == 0 || next == "" || next == q.Before || cursors[next] {
				return nil, channelclient.InvalidPagination(errors.ErrUpstream.New("Channel repeated a chat history cursor"))
			}
		}
		for _, m := range slices.Backward(page.Items) {
			if remaining == 0 {
				break
			}
			if m.ChannelID != chatSessionRef(cfg).ChannelID || m.SessionID != chatSessionRef(cfg).SessionID {
				return nil, errors.ErrUpstream.New("Chat history escaped requested session")
			}
			if seen[m.ID] || m.ID == cfg.TriggerMessage.ID || !m.Time.IsZero() && !m.Time.Before(end) {
				continue
			}
			seen[m.ID] = true
			remaining--
			role := "user"
			var content []byte

			refs := model.BuiltinMessageData{}
			if !m.Payload.IsSQLNull() {
				refs, err = m.Payload.Decode[model.BuiltinMessageData]()
				if err != nil {
					return nil, err
				}
			}
			if m.Status == model.MessageStatusUnconsumed {
				continue
			}
			if !m.IsSelf && m.Status != "" {
				if m.ReplyTo != "" {
					answered[m.ReplyTo] = true
				}
				continue
			}
			if answered[m.ID] {
				continue
			}
			if m.SenderID == systemSender.id {
				if len(refs.RunIDs) != 0 {
					continue
				}
				id, e := s.questionSession(ctx, chatSessionRef(cfg))
				if e != nil && !errors.Is(e, errors.ErrNotFound) {
					return nil, e
				}
				if e == nil {
					recorded, e := s.agents.Store().HasHostInput(ctx, id, m.ID)
					if e != nil {
						return nil, e
					}
					if recorded {
						continue
					}
				}
			}
			if !m.IsSelf && m.SenderID != systemSender.id {
				role = "assistant"
			}
			content, err = json.Marshal(chatContent{Text: m.Content, References: refs})

			if err != nil {
				return nil, err
			}
			raw, err := json.Marshal(chatInput{Role: role, Content: string(content)})
			if err != nil {
				return nil, err
			}
			input = append(input, raw)
		}
		if remaining == 0 || next == "" {
			break
		}
		cursors[next] = true
		cursor = next
	}
	slices.Reverse(input)
	return input, nil
}
