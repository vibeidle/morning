package http

import (
	"context"
	"encoding/json/jsontext"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type streamChannels struct {
	ChannelService
	timeout time.Duration
	run     func(context.Context, model.DirectSend, func(model.ToolFrame) error) (jsontext.Value, error)
}

func (s streamChannels) ToolCallTimeout(base.ChannelID, string) time.Duration { return s.timeout }

func (s streamChannels) SendMessageStream(ctx context.Context, request model.DirectSend, emit func(model.ToolFrame) error) (jsontext.Value, error) {
	return s.run(ctx, request, emit)
}

func sendContext(ctx context.Context) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest("POST", "/api/v1/channels/c/messages", nil).WithContext(ctx)
	return c, recorder
}

func TestStreamSendWritesFramesWithoutEnvelope(t *testing.T) {
	t.Parallel()
	service := &Service{channels: streamChannels{timeout: time.Second, run: func(_ context.Context, _ model.DirectSend, emit func(model.ToolFrame) error) (jsontext.Value, error) {
		if err := emit(model.ToolFrame{ID: 1, Event: "sent", Data: jsontext.Value(`{"messages":[]}`)}); err != nil {
			return nil, err
		}
		return jsontext.Value(`{}`), emit(model.ToolFrame{ID: 2, Event: "done", Data: jsontext.Value(`{}`)})
	}}}
	c, recorder := sendContext(t.Context())
	service.streamSend(c, base.NewChannelID(), model.DirectSend{})
	body := recorder.Body.String()
	want := "id: 1\nevent: sent\ndata: {\"messages\":[]}\n\nid: 2\nevent: done\ndata: {}\n\n"
	if recorder.Code != 200 || recorder.Header().Get("Content-Type") != "text/event-stream" || body != want {
		t.Fatal(recorder.Code, recorder.Header(), body)
	}
}

func TestStreamSendFailsBeforeFirstFrameAsJSON(t *testing.T) {
	t.Parallel()
	service := &Service{channels: streamChannels{timeout: time.Second, run: func(context.Context, model.DirectSend, func(model.ToolFrame) error) (jsontext.Value, error) {
		return nil, errors.ErrUnavailable
	}}}
	c, recorder := sendContext(t.Context())
	c.Header("X-Call-ID", "call_01j00000000000000000000000")
	service.streamSend(c, base.NewChannelID(), model.DirectSend{})
	if recorder.Code != 503 || !strings.HasPrefix(recorder.Header().Get("Content-Type"), "application/json") || !strings.Contains(recorder.Body.String(), `"code":"common.unavailable"`) {
		t.Fatal(recorder.Code, recorder.Header(), recorder.Body.String())
	}
}

func TestStreamSendReturnsWhenCallerDisconnects(t *testing.T) {
	t.Parallel()
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	service := &Service{channels: streamChannels{timeout: time.Second, run: func(_ context.Context, _ model.DirectSend, emit func(model.ToolFrame) error) (jsontext.Value, error) {
		if err := emit(model.ToolFrame{ID: 1, Event: "sent", Data: jsontext.Value(`{"messages":[]}`)}); err != nil {
			return nil, err
		}
		close(started)
		<-release
		defer close(finished)
		return jsontext.Value(`{}`), emit(model.ToolFrame{ID: 2, Event: "done", Data: jsontext.Value(`{}`)})
	}}}
	ctx, cancel := context.WithCancel(t.Context())
	c, _ := sendContext(ctx)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		service.streamSend(c, base.NewChannelID(), model.DirectSend{})
	}()
	<-started
	cancel()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("handler waited for the channel after the caller disconnected")
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("channel call was interrupted by caller disconnect")
	}
}
