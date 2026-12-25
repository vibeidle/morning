package db

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func lockChatSessionTx(tx *gorm.DB, sessionID string) (bool, error) {
	var row model.ChatSession
	err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", sessionID).First(&row).Error
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// CreateChatSession saves a built-in session; external sessions are still provided by their source.
// When bot_id is set, the referenced Bot is locked FOR SHARE inside the write transaction to serialize against DeleteBot.
func (s *Store) CreateChatSession(ctx context.Context, row model.ChatSession) error {
	if row.BotID == "" {
		return s.writeDB(ctx).Create(&row).Error
	}
	return s.writeTx(ctx, func(tx *gorm.DB) error {
		if err := lockBotForBindingTx(tx, base.BotID(row.BotID)); err != nil {
			return err
		}
		return tx.Create(&row).Error
	})
}

// ChatSession reads a saved session.
func (s *Store) ChatSession(ctx context.Context, id string) (model.ChatSession, error) {
	var row model.ChatSession
	err := s.readDB(ctx).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// UpdateChatSession updates the provided session metadata columns without touching messages or last_message_time.
func (s *Store) UpdateChatSession(ctx context.Context, id string, update model.ChatSessionUpdate) error {
	updates := map[string]any{}
	if update.Name != nil {
		updates["name"] = *update.Name
	}
	if update.ModelID != nil {
		updates["model_id"] = *update.ModelID
	}
	if update.Reasoning != nil {
		updates["reasoning"] = *update.Reasoning
	}
	if update.FastMode != nil {
		updates["fast_mode"] = *update.FastMode
	}
	if len(updates) == 0 {
		_, err := s.ChatSession(ctx, id)
		return err
	}
	r := s.writeDB(ctx).Model(&model.ChatSession{}).Where("id = ?", id).Updates(updates)
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// SetChatSessionNameIfEmpty assigns an automatic title only while the session remains unnamed.
func (s *Store) SetChatSessionNameIfEmpty(ctx context.Context, id, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	r := s.handle.Write().WithContext(ctx).Model(&model.ChatSession{}).Where("id = ? AND name = ''", id).Update("name", name)
	return r.RowsAffected > 0, r.Error
}

// SetChatSessionNameIf atomically replaces the session name only while it still matches expected.
func (s *Store) SetChatSessionNameIf(ctx context.Context, id, expected, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	r := s.handle.Write().WithContext(ctx).Model(&model.ChatSession{}).Where("id = ? AND name = ?", id, expected).Update("name", name)
	return r.RowsAffected > 0, r.Error
}

// SetChatSessionSuggestion merges suggestion into chat_sessions.payload while preserving all other keys.
func (s *Store) SetChatSessionSuggestion(ctx context.Context, id string, suggestion model.ChatSessionSuggestion) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row model.ChatSession
		err := tx.Select("id", "payload").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&row).Error
		if err != nil {
			return lookupError(err)
		}
		payload := map[string]jsontext.Value{}
		if !row.Payload.IsSQLNull() && len(row.Payload.Bytes()) > 0 {
			if err := json.Unmarshal(row.Payload.Bytes(), &payload); err != nil || payload == nil {
				payload = map[string]jsontext.Value{}
			}
		}
		encodedSuggestion, err := json.Marshal(suggestion)
		if err != nil {
			return err
		}
		payload["suggestion"] = encodedSuggestion
		encoded, err := sqltype.EncodeJSON(payload)
		if err != nil {
			return err
		}
		r := tx.Model(&model.ChatSession{}).Where("id = ?", id).Update("payload", encoded)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return nil
	})
}

// SetChatSessionProvider pins or updates the session's LLM provider without touching messages or last_message_time.
func (s *Store) SetChatSessionProvider(ctx context.Context, id, providerID string) error {
	r := s.handle.Write().WithContext(ctx).Model(&model.ChatSession{}).Where("id = ?", id).Update("provider_id", providerID)
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// SaveChatSessionFrozenContext records or refreshes the session's frozen context.
func (s *Store) SaveChatSessionFrozenContext(ctx context.Context, id, frozen string) error {
	r := s.handle.Write().WithContext(ctx).Model(&model.ChatSession{}).Where("id = ?", id).Update("frozen_context", frozen)
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// DeleteChatSession deletes the session, its messages, its content_refs, and its on-demand submessages in one business transaction.
func (s *Store) DeleteChatSession(ctx context.Context, id string) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		exists, err := lockChatSessionTx(tx, id)
		if err != nil {
			return err
		}
		if !exists {
			return errors.ErrNotFound
		}
		if err := tx.Where("session_id = ?", id).Delete(&model.Submessage{}).Error; err != nil {
			return err
		}
		if err := tx.Where("session_id = ?", id).Delete(&model.ChatMessage{}).Error; err != nil {
			return err
		}
		if err := deleteChatSessionContentRefsTx(tx, id); err != nil {
			return err
		}
		res := tx.Where("id = ?", id).Delete(&model.ChatSession{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return nil
	})
}

// ChatSessions paginates by descending latest-message time and ascending session ID, optionally filtering by case-insensitive keyword substring.
func (s *Store) ChatSessions(ctx context.Context, after, before, keyword string, limit int) (model.ChatSessionPage, error) {
	return s.ChatSessionsFiltered(ctx, after, before, keyword, "", false, limit)
}

// ChatSessionsFiltered paginates built-in Chat sessions with optional keyword, botID, or generalOnly filters applied in SQL
// before cursor bounds and page slicing so forward/backward cursors and has_more flags remain exact.
func (s *Store) ChatSessionsFiltered(ctx context.Context, after, before, keyword, botID string, generalOnly bool, limit int) (model.ChatSessionPage, error) {
	if len(keyword) > 200 || (botID != "" && generalOnly) {
		return model.ChatSessionPage{Items: []model.ChatSession{}}, errors.ErrInvalidArgument
	}
	query := s.handle.Read().WithContext(ctx).Model(&model.ChatSession{})
	if generalOnly {
		query = query.Where("bot_id = ''")
	} else if botID != "" {
		query = query.Where("bot_id = ?", botID)
	}
	if keyword != "" {
		if s.handle.Backend() == database.PostgreSQL {
			query = query.Where("strpos(lower(name), lower(?)) > 0 OR strpos(lower(content), lower(?)) > 0", keyword, keyword)
		} else {
			query = query.Where("instr(lower(name), lower(?)) > 0 OR instr(lower(content), lower(?)) > 0", keyword, keyword)
		}
	}
	decode := func(token string) (string, error) {
		raw, err := base64.RawURLEncoding.DecodeString(token)
		var v []string
		if err != nil || json.Unmarshal(raw, &v) != nil || len(v) != 2 || v[0] != "1" || !model.ValidDirectoryPosition(v[1]) {
			return "", errors.ErrInvalidArgument
		}
		return v[1], nil
	}
	encode := func(id string) string {
		if id == "" {
			return ""
		}
		raw, _ := json.Marshal([2]string{"1", id})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	items, pagination, err := readSessionListPage(query, after, before, limit, decode, encode, func(row model.ChatSession) timeIDCursor {
		return timeIDCursor{Time: row.LastMessageTime, ID: row.ID}
	})
	return model.ChatSessionPage{Items: items, Pagination: pagination}, err
}

// AppendChatMessage atomically saves a built-in message and updates the session preview; the main timeline requires an existing session,
// and subsession replies also require one, though they do not advance the preview or latest time.
func (s *Store) AppendChatMessage(ctx context.Context, row model.ChatMessage) error {
	row.Time = sqltype.NormalizeTime(row.Time)
	preview := []rune(row.Content)
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		exists, err := lockChatSessionTx(tx, row.SessionID)
		if err != nil {
			return err
		}
		if !exists {
			return errors.ErrNotFound
		}
		if row.SubsessionID == "" {
			updated := tx.Model(&model.ChatSession{}).Where("id = ?", row.SessionID).Updates(map[string]any{"last_message_time": row.Time, "content": string(preview[:min(200, len(preview))])})
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected == 0 {
				return errors.ErrNotFound
			}
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return insertChatMessageContentRefsTx(tx, row.SessionID, row.ID, row.Content, row.Time)
	})
}

// UpdateChatMessage replaces an existing built-in message in full and updates its session preview; absent messages return NotFound.
// Subsession replies replace only the message, without advancing the main timeline preview.
// Completing an older turn must not replace a newer preview.
func (s *Store) UpdateChatMessage(ctx context.Context, row model.ChatMessage) error {
	row.Time = sqltype.NormalizeTime(row.Time)
	preview := []rune(row.Content)
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		exists, err := lockChatSessionTx(tx, row.SessionID)
		if err != nil {
			return err
		}
		saved := tx.Model(&model.ChatMessage{}).Where("session_id = ? AND id = ?", row.SessionID, row.ID).Select("*").Updates(&row)
		if saved.Error != nil {
			return saved.Error
		}
		if saved.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		if chatTerminalMessageStatus(row.Status) {
			if err := tx.Model(&model.Submessage{}).Where("session_id = ? AND message_id = ? AND status IN ?", row.SessionID, row.ID, []string{model.SubmessageStatusPending, model.MessageStatusRunning}).Update("status", row.Status).Error; err != nil {
				return err
			}
		}
		if !exists {
			return tx.Where("kind = ? AND source_id = ? AND item_id = ?", model.ContentRefKindChat, row.SessionID, row.ID).Delete(&model.ContentRef{}).Error
		}
		if err := replaceChatMessageContentRefsTx(tx, row.SessionID, row.ID, row.Content, row.Time); err != nil {
			return err
		}
		if row.SubsessionID != "" {
			return nil
		}
		if row.Content == "" && (row.Status == model.MessageStatusFailed || row.Status == model.MessageStatusCanceled || row.Status == model.MessageStatusInterrupted) {
			var input model.ChatMessage
			found := tx.Where("session_id = ? AND subsession_id = ? AND is_self = ? AND time <= ?", row.SessionID, "", false, row.Time).Order("time DESC, id DESC").Limit(1).Find(&input)
			if found.Error != nil {
				return found.Error
			}
			if found.RowsAffected > 0 {
				preview = []rune(input.Content)
			}
		}
		return tx.Model(&model.ChatSession{}).Where("id = ? AND last_message_time <= ?", row.SessionID, row.Time).Update("content", string(preview[:min(200, len(preview))])).Error
	})
}

// chatTerminalMessageStatus checks whether a message is terminal; terminal reply segments also finalize nonterminal blocks.
func chatTerminalMessageStatus(status string) bool {
	switch status {
	case model.MessageStatusSucceeded, model.MessageStatusFailed, model.MessageStatusCanceled, model.MessageStatusInterrupted:
		return true
	}
	return false
}

// RunningChatTurns returns running morning chat replies; the predicate matches idx_chat_message_running.
func (s *Store) RunningChatTurns(ctx context.Context) ([]model.ChatMessage, error) {
	rows := []model.ChatMessage{}
	err := s.handle.Read().WithContext(ctx).Where("status = 'running'").Order("time ASC").Find(&rows).Error
	return rows, err
}

// ClearChatInput completes internal bookkeeping without publishing an unchanged consumed message.
func (s *Store) ClearChatInput(ctx context.Context, sessionID, id string) error {
	return s.handle.Write().WithContext(ctx).Model(&model.ChatMessage{}).Where("session_id = ? AND id = ?", sessionID, id).Update("steer_input_id", "").Error
}

// UnsettledChatInputs reads durable supplementary inputs, optionally restricted to one Agent call.
func (s *Store) UnsettledChatInputs(ctx context.Context, input base.AgentEntryID, sessionID string) ([]model.ChatMessage, error) {
	query := s.handle.Read().WithContext(ctx).Where("steer_input_id <> ?", "")
	if sessionID != "" {
		query = query.Where("session_id = ?", sessionID)
	}
	if input != "" {
		query = query.Where("steer_input_id = ?", input)
	}
	rows := []model.ChatMessage{}
	err := query.Order("time ASC, id ASC").Find(&rows).Error
	return rows, err
}

func (s *Store) FirstChatReply(ctx context.Context, sessionID, inputID string) (model.ChatMessage, error) {
	reply, err := gorm.G[model.ChatMessage](s.handle.Read()).Where("session_id = ? AND reply_to = ? AND sender_id = ?", sessionID, inputID, "assistant").Order("time, id").First(ctx)
	return reply, lookupError(err)
}

// ChatMessage reads local original content by the complete message identity.
func (s *Store) ChatMessage(ctx context.Context, sessionID, id string) (model.ChatMessage, error) {
	row, err := gorm.G[model.ChatMessage](s.handle.Read()).Where("session_id = ? AND id = ?", sessionID, id).First(ctx)
	return row, lookupError(err)
}
