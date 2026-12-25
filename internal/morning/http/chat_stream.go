package http

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// sendChat owns the HTTP stream; Chat executes through the independent Agent service.
// The sent frame acknowledges persisted, admitted input; done follows execution and terminal persistence.
// Slow clients reconnect to persisted messages rather than blocking the Agent loop.
func (s *Service) sendChat(c *gin.Context, sessionID string, content model.OutboxContentItem, stream bool, permissionMode string) {
	user, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	ctx, stop := context.WithCancel(c.Request.Context())
	defer stop()
	events := make(chan model.ChatEvent, 64)
	var emit func(model.ChatEvent)
	if stream {
		emit = func(event model.ChatEvent) {
			select {
			case <-ctx.Done():
			case events <- event:
			default:
				stop()
			}
		}
	}
	var opts []model.ChatStartOption
	if permissionMode != "" {
		opts = append(opts, model.WithChatPermissionMode(permissionMode))
	}
	run, err := s.chat.Start(c.Request.Context(), user.Subject, model.SessionRef{SessionID: sessionID}, content, emit, opts...)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	response := chatSendResp(run, user.Subject, content)
	if !stream {
		basehttp.Success(c, response)
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache, no-transform")
	c.Header("X-Accel-Buffering", "no")
	controller := http.NewResponseController(c.Writer)
	write := func(event ChatStreamEvent) bool {
		data, err := json.Marshal(event, base.LocalTimes)
		if err != nil {
			return false
		}
		_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := fmt.Fprintf(c.Writer, "data: %s\n\n", data); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	if !write(ChatStreamEvent{Type: "sent", Messages: response.Messages, Data: response.Data}) {
		return
	}
	done := make(chan error, 1)
	go func() { done <- s.chat.Wait(ctx, run.AgentSessionID, run.InputEntryID) }()
	send := func(event model.ChatEvent) bool {
		item := ChatStreamEvent{Type: event.Type, MessageID: event.MessageID, SubmessageID: event.SubmessageID, BlockType: event.BlockType, Delta: event.Delta}
		if event.Message != nil {
			message, err := chatMessageResp(*event.Message)
			if err != nil {
				write(ChatStreamEvent{Type: "error", Text: "Unable to read the saved message."})
				return false
			}
			item.Message = &message
		}
		if event.Submessage != nil {
			submessage, err := NewSubmessageResp(*event.Submessage)
			if err != nil {
				write(ChatStreamEvent{Type: "error", Text: "Unable to read the saved submessage."})
				return false
			}
			item.Submessage = &submessage
		}
		return write(item)
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-events:
			if !send(event) {
				return
			}
		case err := <-done:
			if err != nil {
				write(ChatStreamEvent{Type: "error", Text: "Unable to wait for the execution result."})
				return
			}
			for len(events) > 0 {
				if !send(<-events) {
					return
				}
			}
			write(ChatStreamEvent{Type: "done"})
			return
		case <-ticker.C:
			_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := fmt.Fprint(c.Writer, ": keepalive\n\n"); err != nil {
				return
			}
			if controller.Flush() != nil {
				return
			}
		}
	}
}

// streamSend forwards external Channel message.send SSE frame by frame; non-read-only calls are not canceled when the caller disconnects.
func (s *Service) streamSend(c *gin.Context, _ base.ChannelID, request model.DirectSend) {
	frames := make(chan model.ToolFrame, 64)
	completed := make(chan toolCompletion, 1)
	var disconnected atomic.Bool
	defer disconnected.Store(true)
	go func() {
		result, err := s.channels.SendMessageStream(c.Request.Context(), request, func(frame model.ToolFrame) error {
			if frame.ID == 0 || disconnected.Load() {
				return nil
			}
			select {
			case frames <- frame:
			default:
				disconnected.Store(true)
			}
			return nil
		})
		completed <- toolCompletion{result: result, err: err}
	}()
	controller := http.NewResponseController(c.Writer)
	opened, terminal, sequence := false, false, 0
	write := func(frame model.ToolFrame) bool {
		if !opened {
			c.Header("Content-Type", "text/event-stream")
			c.Header("Cache-Control", "no-cache, no-transform")
			c.Header("X-Accel-Buffering", "no")
			opened = true
		}
		_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
		sequence = frame.ID
		terminal = frame.Event == "done" || frame.Event == "error"
		if _, err := fmt.Fprintf(c.Writer, "id: %d\nevent: %s\ndata: %s\n\n", frame.ID, frame.Event, frame.Data); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		if disconnected.Load() {
			return
		}
		select {
		case <-c.Request.Context().Done():
			return
		case <-ticker.C:
			_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := fmt.Fprint(c.Writer, ": ping\n\n"); err != nil {
				return
			}
			if controller.Flush() != nil {
				return
			}
		case frame := <-frames:
			if !write(frame) {
				return
			}
		case completion := <-completed:
			for len(frames) > 0 {
				if !write(<-frames) {
					return
				}
			}
			if completion.err != nil && !terminal {
				if !opened {
					if len(completion.result) > 0 {
						basehttp.FailData(c, completion.err, completion.result)
					} else {
						basehttp.Fail(c, completion.err)
					}
					return
				}
				report := errors.Describe(completion.err)
				data, _ := json.Marshal(basehttp.Response{
					Code:          report.Code,
					Message:       cmp.Or(report.Detail, report.Message),
					MessageParams: report.Params,
					Data:          completion.result,
				}, base.LocalTimes)
				write(model.ToolFrame{ID: sequence + 1, Event: "error", Data: data})
			}
			return
		}
	}
}

// ChatStreamEvent is the SSE data JSON for built-in Chat POST messages; external Channel streams emit sent/done/error frames instead.
type ChatStreamEvent struct {
	// Type is the event name. sent, done, and error are generated by the HTTP layer; the rest comes from saved data.
	Type string `json:"type" enums:"sent,message,submessage,submessage.delta,done,error"`
	// MessageID is the reply message ID for submessage and submessage.delta.
	MessageID string `json:"messageID,omitempty"`
	// SubmessageID is the content block ID for submessage.delta.
	SubmessageID string `json:"submessageID,omitempty"`
	// BlockType distinguishes text and reasoning deltas for submessage.delta.
	BlockType string `json:"blockType,omitempty" enums:"text,reasoning"`
	// Messages is the input message produced by the sent frame, with the same shape as messages in the JSON result.
	Messages []SendDirectMessageResp `json:"messages,omitempty"`
	// Data is the execution location extension in the sent frame.
	Data *ChatSendDataResp `json:"data,omitempty"`
	// Delta is the body fragment appended by submessage.delta.
	Delta string `json:"delta,omitempty"`
	// Submessage is the full content block state in a submessage frame.
	Submessage *SubmessageResp `json:"submessage,omitempty"`
	// Text is the public description of an error.
	Text string `json:"text,omitempty"`
	// Message is the persisted full message summary in a message event, replacing temporary state with the same ID.
	Message *ChatMessageResp `json:"message,omitempty"`
}
