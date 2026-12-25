package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) validateMessage(row *model.ChatMessage) error {
	if err := base.BuiltinMessageID(row.ID).Validate(); err != nil {
		return err
	}
	content := row.Message()
	if err := s.channels.NormalizeMessage(&content, "user"); err != nil {
		return err
	}
	input := row.SteerInputID
	*row = model.ChatMessageContent(content)
	row.SteerInputID = input
	return nil
}

func (s *Service) appendMessage(ctx context.Context, row model.ChatMessage) (model.ChatMessage, error) {
	if row.SenderID == systemSender.id && row.ID != "" {
		runID := base.RunID("run_" + strings.TrimPrefix(row.ID, "msg_"))
		payload, err := sqltype.EncodeJSON(model.BuiltinMessageData{RunIDs: []base.RunID{runID}, TaskIDs: []base.TaskID{}, ResultFiles: []base.FileID{}})
		if err != nil {
			return row, err
		}
		row.Payload = payload
		saved, err := s.store.ChatMessage(ctx, row.SessionID, row.ID)
		if err == nil {
			if saved.SenderID != row.SenderID || saved.Content != row.Content {
				return row, errors.ErrConflict.New("Conflicting Chat wake input")
			}
			if saved.SteerInputID == row.SteerInputID && saved.Status == "" {
				return saved, nil
			}
			row.Time = saved.Time
			return s.updateMessage(ctx, row)
		}
		if !errors.Is(err, errors.ErrNotFound) {
			return row, err
		}
	}
	if row.ID == "" {
		row.ID = string(base.NewBuiltinMessageID())
	}
	if row.Time.IsZero() {
		row.Time = time.Now()
	}
	if err := s.validateMessage(&row); err != nil {
		return row, err
	}
	if err := s.store.AppendChatMessage(ctx, row); err != nil {
		return row, err
	}
	if row.IsSelf && row.SubsessionID == "" {
		if title := autoSessionTitle(row); title != "" {
			assigned, err := s.store.SetChatSessionNameIfEmpty(ctx, row.SessionID, title)
			if err != nil {
				zerolog.Ctx(ctx).Warn().Str("sessionID", row.SessionID).Msg("Failed to set automatic chat session title")
			} else if assigned {
				s.setAutoTitle(row.SessionID, title)
			}
		}
	}
	s.notifyMessage(ctx, "message.created", row)
	return row, nil
}

func autoSessionTitle(row model.ChatMessage) string {
	cleaned := cleanTitleText(row.Content)
	if cleaned == "" && !row.Media.IsSQLNull() {
		if media, err := row.Media.Decode[[]base.Media](); err == nil && len(media) > 0 {
			cleaned = cleanTitleText(media[0].Name)
		}
	}
	runes := []rune(cleaned)
	if len(runes) > 32 {
		runes = runes[:32]
	}
	return strings.TrimSpace(string(runes))
}

func cleanTitleText(raw string) string {
	raw = mention.FormatPlainText(raw)
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch r {
		case '#', '*', '`', '>':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func (s *Service) updateMessage(ctx context.Context, row model.ChatMessage) (model.ChatMessage, error) {
	if err := s.validateMessage(&row); err != nil {
		return row, err
	}
	if err := s.store.UpdateChatMessage(ctx, row); err != nil {
		return row, err
	}
	s.notifyMessage(ctx, "message.updated", row)
	return row, nil
}

func (s *Service) deleteMessage(ctx context.Context, sessionID, id string) error {
	if err := s.store.DeleteChatMessage(ctx, sessionID, id); err != nil {
		return err
	}
	s.notifyMessage(ctx, "message.removed", model.ChatMessage{ID: id, SessionID: sessionID})
	return nil
}

func (s *Service) notifyMessage(ctx context.Context, kind string, row model.ChatMessage) {
	if s.events == nil {
		return
	}
	value, err := messageEvent(row)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Str("sessionID", row.SessionID).Msg("Chat notification could not be encoded")
		return
	}
	var payload any = value
	if kind == "message.removed" {
		payload = struct {
			SessionID string `json:"sessionID"`
			ID        string `json:"id"`
		}{row.SessionID, row.ID}
	}
	at := time.Now()
	if kind == "message.created" {
		at = row.Time.Local()
	}
	data, err := json.Marshal(payload)
	if err == nil {
		_, err = s.events.Publish(ctx, event.Event{ChatSessionID: row.SessionID, Type: kind, Time: at, Data: data})
	}
	if err != nil {
		zerolog.Ctx(ctx).Warn().Str("sessionID", row.SessionID).Msg("Chat message saved but notification failed")
	}
}

// Sessions lists morning chat sessions; HTTP and tool entry points require an administrator.
func (s *Service) Sessions(ctx context.Context, after, before, keyword string, limit int) (model.ChatSessionPage, error) {
	return s.ListSessions(ctx, after, before, keyword, "", false, limit)
}

// SessionsFiltered lists morning chat sessions optionally filtered by keyword and botID in storage.
func (s *Service) SessionsFiltered(ctx context.Context, after, before, keyword, botID string, limit int) (model.ChatSessionPage, error) {
	return s.ListSessions(ctx, after, before, keyword, botID, false, limit)
}

// ListSessions lists morning chat sessions with optional keyword, botID, or generalOnly filtering.
func (s *Service) ListSessions(ctx context.Context, after, before, keyword, botID string, generalOnly bool, limit int) (model.ChatSessionPage, error) {
	botID = strings.TrimSpace(botID)
	if botID != "" && generalOnly {
		return model.ChatSessionPage{Items: []model.ChatSession{}}, errors.ErrInvalidArgument.New("botID and general cannot both be set")
	}
	page, err := s.store.ChatSessionsFiltered(ctx, after, before, strings.TrimSpace(keyword), botID, generalOnly, limit)
	if err != nil {
		return page, err
	}
	active := s.activeSessionIDs()
	if len(active) > 0 {
		for i := range page.Items {
			if active[page.Items[i].ID] {
				page.Items[i].Running = true
			}
		}
	}
	return page, nil
}

// Session reads one morning chat session.
func (s *Service) Session(ctx context.Context, id string) (model.ChatSession, error) {
	row, err := s.store.ChatSession(ctx, id)
	if err != nil {
		return row, err
	}
	row.Running = s.isSessionRunning(id)
	return row, nil
}

// Messages reads persisted morning chat history.
func (s *Service) Messages(ctx context.Context, q model.MessageQuery) (model.ChatMessagePage, error) {
	page, err := s.store.ChatMessages(ctx, q)
	if err != nil {
		return page, err
	}
	for i := range page.Items {
		s.ensureProjectionV2(ctx, &page.Items[i])
	}
	return page, nil
}

// Message reads one persisted morning chat message.
func (s *Service) Message(ctx context.Context, sessionID, id string) (model.ChatMessage, error) {
	row, err := s.store.ChatMessage(ctx, sessionID, id)
	if err != nil {
		return row, err
	}
	s.ensureProjectionV2(ctx, &row)
	return row, nil
}

// Submessages reads reply blocks in position order.
func (s *Service) Submessages(ctx context.Context, q model.SubmessageQuery) (model.SubmessagePage, error) {
	page, err := s.store.Submessages(ctx, q)
	if err != nil {
		return page, err
	}
	return page, s.projectLiveDeltas(q.SessionID, q.MessageID, page.Items)
}

// Submessage reads one reply block.
func (s *Service) Submessage(ctx context.Context, sessionID, messageID, id string) (model.Submessage, error) {
	row, err := s.store.Submessage(ctx, sessionID, messageID, id)
	if err != nil {
		return row, err
	}
	rows := []model.Submessage{row}
	err = s.projectLiveDeltas(sessionID, messageID, rows)
	return rows[0], err
}

func (s *Service) projectLiveDeltas(sessionID, messageID string, rows []model.Submessage) error {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	for _, turn := range s.turns {
		if chatSessionRef(turn.cfg).SessionID != sessionID || turn.turnID != messageID {
			continue
		}
		for index := range rows {
			row := &rows[index]
			if row.Status != model.MessageStatusRunning || (row.Type != model.SubmessageTypeText && row.Type != model.SubmessageTypeReasoning) {
				continue
			}
			if text := turn.liveDeltas[row.ID]; text != nil {
				row.Content = text.String()
				if err := row.Sanitize(); err != nil {
					return err
				}
			}
		}
		break
	}
	return nil
}

func messageEvent(row model.ChatMessage) (channelclient.MessageResp, error) {
	value := channelclient.MessageResp{ID: row.ID, SessionID: row.SessionID, SessionName: row.SessionName, SenderID: row.SenderID, SenderName: row.SenderName, IsSelf: row.IsSelf, IsMentionSelf: row.IsMentionSelf, Time: row.Time.Local(), Type: row.Type, Content: row.Content, ReplyTo: row.ReplyTo, Status: row.Status, SubsessionID: row.SubsessionID, SubmessageCount: int(row.SubmessageCount), Payload: row.Payload.Bytes()}
	var err error
	if !row.Media.IsSQLNull() {
		value.Media, err = row.Media.Decode[[]base.Media]()
		if err != nil {
			return value, err
		}
	}
	if !row.Mentions.IsSQLNull() {
		value.Mentions, err = row.Mentions.Decode[[]base.Mention]()
		if err != nil {
			return value, err
		}
	}
	if !row.Submessages.IsSQLNull() {
		value.Submessages, err = row.Submessages.Decode[[]channelclient.SubmessageResp]()
		if err != nil {
			return value, err
		}
	}
	if !row.Subsessions.IsSQLNull() {
		value.Subsessions, err = row.Subsessions.Decode[[]channelclient.SubsessionSummary]()
		if err != nil {
			return value, err
		}
	}
	return value, nil
}
