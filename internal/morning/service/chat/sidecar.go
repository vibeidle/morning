package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	turnSidecarTimeout      = 20 * time.Second
	turnSidecarMaxInputRune = 2000
	turnSidecarMaxTitleRune = 24
	turnSidecarMaxSugRune   = 60
)

const (
	sidecarSchemaWithTitle = `{"type":"object","properties":{"title":{"type":"string"},"suggestion":{"type":"string"}},"required":["title","suggestion"],"additionalProperties":false}`
	sidecarSchemaSugOnly   = `{"type":"object","properties":{"suggestion":{"type":"string"}},"required":["suggestion"],"additionalProperties":false}`
)

// TurnSidecarInput provides bounded context from a succeeded Chat turn for post-turn title and suggestion generation.
type TurnSidecarInput struct {
	SessionID     string
	MessageID     string
	Model         llm.ResolvedModel
	UserText      string
	AssistantText string
	NeedTitle     bool
}

// TurnSidecarOutput holds optional title and next-turn suggestion produced by a TurnSidecar.
type TurnSidecarOutput struct {
	Title      string
	Suggestion string
}

// TurnSidecar produces an optional title and next-turn suggestion after a Chat turn succeeds.
type TurnSidecar func(context.Context, TurnSidecarInput) (TurnSidecarOutput, error)

// SetTurnSidecar injects the optional post-turn sidecar handler (nil disables sidecar execution).
func (s *Service) SetTurnSidecar(fn TurnSidecar) {
	s.turnsMu.Lock()
	s.turnSidecar = fn
	s.turnsMu.Unlock()
}

func (s *Service) getTurnSidecar() TurnSidecar {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	return s.turnSidecar
}

func (s *Service) setAutoTitle(sessionID, placeholder string) {
	if sessionID == "" || placeholder == "" {
		return
	}
	s.turnsMu.Lock()
	if s.autoTitles == nil {
		s.autoTitles = map[string]string{}
	}
	s.autoTitles[sessionID] = placeholder
	s.turnsMu.Unlock()
}

func (s *Service) getAutoTitle(sessionID string) string {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	return s.autoTitles[sessionID]
}

func (s *Service) clearAutoTitle(sessionID string) {
	s.turnsMu.Lock()
	delete(s.autoTitles, sessionID)
	s.turnsMu.Unlock()
}

func (s *Service) claimAutoTitle(sessionID, expected string) bool {
	if sessionID == "" || expected == "" {
		return false
	}
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	if s.autoTitles[sessionID] != expected {
		return false
	}
	delete(s.autoTitles, sessionID)
	return true
}

// DefaultTurnSidecar returns the production sidecar using the turn's frozen model with low reasoning and no tools.
func (s *Service) DefaultTurnSidecar() TurnSidecar {
	return func(ctx context.Context, in TurnSidecarInput) (TurnSidecarOutput, error) {
		if s.model == nil {
			return TurnSidecarOutput{}, errors.ErrUnavailable.New("Model client is unavailable")
		}
		schema := jsontext.Value(sidecarSchemaSugOnly)
		instructions := "Return strict JSON matching the schema. Generate a short natural next user follow-up message in `suggestion` (same language as the user, <= 60 characters, no quotes or trailing punctuation; empty string if no natural follow-up)."
		if in.NeedTitle {
			schema = jsontext.Value(sidecarSchemaWithTitle)
			instructions = "Return strict JSON matching the schema. Generate a concise conversation title in `title` (same language as the user, <= 24 characters, no quotes or trailing punctuation) and a short natural next user follow-up message in `suggestion` (same language as the user, <= 60 characters, no quotes or trailing punctuation; empty string if no natural follow-up)."
		}
		req := llm.Request{
			Model:        llm.ApplyChatReasoning(in.Model, "low"),
			Instructions: instructions,
			Messages: []llm.Message{
				llm.TextMessage(llm.RoleUser, "User:\n"+in.UserText+"\n\nAssistant:\n"+in.AssistantText),
			},
			DisableTools: true,
			OutputSchema: schema,
		}
		resp, err := s.model.Generate(ctx, req, nil)
		if err != nil {
			return TurnSidecarOutput{}, err
		}
		raw, err := resp.StructuredOutput()
		if err != nil {
			return TurnSidecarOutput{}, err
		}
		var parsed struct {
			Title      string `json:"title"`
			Suggestion string `json:"suggestion"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return TurnSidecarOutput{}, errors.ErrInvalidArgument.Wrap(err, "Sidecar returned invalid JSON")
		}
		return TurnSidecarOutput{Title: parsed.Title, Suggestion: parsed.Suggestion}, nil
	}
}

func (s *Service) scheduleTurnSidecar(ctx context.Context, sessionID, messageID, replyTo, assistantText string, resolved llm.ResolvedModel) {
	fn := s.getTurnSidecar()
	if fn == nil || sessionID == "" || messageID == "" {
		return
	}
	logger := zerolog.Ctx(ctx)
	s.lifecycle.goWait(func(waitCtx context.Context) {
		sidecarCtx, cancel := context.WithTimeout(logger.WithContext(waitCtx), turnSidecarTimeout)
		defer cancel()
		s.runTurnSidecar(sidecarCtx, fn, sessionID, messageID, replyTo, assistantText, resolved)
	})
}

func (s *Service) runTurnSidecar(ctx context.Context, fn TurnSidecar, sessionID, messageID, replyTo, assistantText string, resolved llm.ResolvedModel) {
	userText := ""
	if replyTo != "" {
		if msg, err := s.store.ChatMessage(ctx, sessionID, replyTo); err == nil {
			userText = msg.Content
		}
	}
	expectedTitle := s.getAutoTitle(sessionID)
	in := TurnSidecarInput{
		SessionID:     sessionID,
		MessageID:     messageID,
		Model:         resolved,
		UserText:      truncateRunes(userText, turnSidecarMaxInputRune),
		AssistantText: truncateRunes(assistantText, turnSidecarMaxInputRune),
		NeedTitle:     expectedTitle != "",
	}
	out, err := fn(ctx, in)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("sessionID", sessionID).Msg("Chat turn sidecar failed")
		return
	}
	var title string
	if expectedTitle != "" {
		title = cleanSidecarText(out.Title, turnSidecarMaxTitleRune)
	}
	suggestionText := cleanSidecarText(out.Suggestion, turnSidecarMaxSugRune)

	changed := false
	if title != "" && expectedTitle != "" && s.claimAutoTitle(sessionID, expectedTitle) {
		updated, err := s.store.SetChatSessionNameIf(ctx, sessionID, expectedTitle, title)
		if err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("sessionID", sessionID).Msg("Chat turn sidecar failed to update session title")
		} else if updated {
			changed = true
		}
	}
	if suggestionText != "" {
		sug := model.ChatSessionSuggestion{Text: suggestionText, MessageID: messageID}
		if err := s.store.SetChatSessionSuggestion(ctx, sessionID, sug); err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("sessionID", sessionID).Msg("Chat turn sidecar failed to update session suggestion")
		} else {
			changed = true
		}
	}
	if !changed {
		return
	}
	row, err := s.store.ChatSession(ctx, sessionID)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("sessionID", sessionID).Msg("Chat turn sidecar failed to reload session for event")
		return
	}
	s.publishSessionUpdated(ctx, row)
}

type sessionUpdatedEvent struct {
	SessionID  string                       `json:"sessionID"`
	BotID      string                       `json:"botID"`
	Name       string                       `json:"name"`
	Suggestion *model.ChatSessionSuggestion `json:"suggestion,omitempty"`
}

func (s *Service) publishSessionUpdated(ctx context.Context, row model.ChatSession) {
	if s.events == nil {
		return
	}
	payload := sessionUpdatedEvent{
		SessionID:  row.ID,
		BotID:      row.BotID,
		Name:       row.Name,
		Suggestion: row.Suggestion(),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Str("sessionID", row.ID).Msg("Chat chat.session.updated event could not be encoded")
		return
	}
	if _, err := s.events.Publish(ctx, event.Event{
		ChatSessionID: row.ID,
		Type:          event.ChatSessionUpdated,
		Time:          sqltype.NormalizeTime(time.Now()),
		Data:          data,
	}); err != nil {
		zerolog.Ctx(ctx).Warn().Str("sessionID", row.ID).Msg("Chat chat.session.updated event failed")
	}
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func cleanSidecarText(raw string, maxRunes int) string {
	s := strings.Join(strings.Fields(raw), " ")
	s = strings.Trim(s, "\"'`“”‘’「」《》")
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, ".。!！?？;；,，:：")
	s = strings.Trim(s, "\"'`“”‘’「」《》")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.TrimSpace(truncateRunes(s, maxRunes))
}
