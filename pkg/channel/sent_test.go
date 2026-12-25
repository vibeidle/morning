package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/id"
)

var sampleSendResult = model.SendResult{
	Messages: []model.Message{{ID: "m1", SessionID: "s1", Type: "text"}},
}

// TestSentJSON runs serially because its synctest bubble owns the timers and goroutines.
func TestSentJSON(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := testService(t)
		if err := svc.Handle("message.send", func(_ context.Context, call *channel.Call) error {
			return call.Sent(sampleSendResult)
		}); err != nil {
			t.Fatal(err)
		}
		resp := requestTool(svc, `{"callID":"`+id.NewTypeID("call")+`","name":"message.send","arguments":{"sessionID":"s1","contents":[{"type":"text","content":"hi"}]}}`)
		body := resp.Body.String()
		if resp.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", resp.Code, body)
		}
		if strings.Contains(resp.Header().Get("Content-Type"), "event-stream") {
			t.Fatalf("expected JSON content-type, got %s", resp.Header().Get("Content-Type"))
		}
		if !strings.Contains(body, `"messages"`) {
			t.Fatalf("response missing messages field: %s", body)
		}
		var result struct {
			Code string         `json:"code"`
			Data jsontext.Value `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil || result.Code != "ok" {
			t.Fatal("expected one successful JSON envelope", body, err)
		}
		assertSentMessages(t, result.Data)
	})
}

// TestSentSSE runs serially because its synctest bubble owns the timers and goroutines.
func TestSentSSE(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := testService(t)
		if err := svc.Handle("message.send", func(_ context.Context, call *channel.Call) error {
			return call.Sent(sampleSendResult)
		}); err != nil {
			t.Fatal(err)
		}
		resp := requestTool(svc, `{"callID":"`+id.NewTypeID("call")+`","name":"message.send","arguments":{"sessionID":"s1","contents":[{"type":"text","content":"hi"}]},"stream":true}`)
		body := resp.Body.String()
		if !strings.Contains(resp.Header().Get("Content-Type"), "text/event-stream") {
			t.Fatalf("expected SSE content-type, got %s", resp.Header().Get("Content-Type"))
		}
		if !strings.Contains(body, "event: sent\n") {
			t.Fatalf("missing sent frame: %s", body)
		}
		if !strings.Contains(body, "event: done\n") {
			t.Fatalf("missing done frame: %s", body)
		}
		if strings.Index(body, "event: sent") > strings.Index(body, "event: done") {
			t.Fatalf("sent frame appears after done frame: %s", body)
		}
		if !strings.Contains(body, `"messages"`) {
			t.Fatalf("sent frame missing messages field: %s", body)
		}
		assertSentFrames(t, body, []string{"sent", "done"})
	})
}

// TestSentStreamJSON runs serially because its synctest bubble owns the timers and goroutines.
func TestSentStreamJSON(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := testService(t)
		if err := svc.Handle("message.send", func(_ context.Context, call *channel.Call) error {
			w, err := call.SentStream(sampleSendResult)
			if err != nil {
				return err
			}
			if w != nil {
				t.Error("SentStream returned non-nil writer on JSON path")
				w.Close()
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		resp := requestTool(svc, `{"callID":"`+id.NewTypeID("call")+`","name":"message.send","arguments":{"sessionID":"s1","contents":[{"type":"text","content":"hi"}]}}`)
		body := resp.Body.String()
		if resp.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", resp.Code, body)
		}
		if !strings.Contains(body, `"messages"`) {
			t.Fatalf("response missing messages field: %s", body)
		}
	})
}

// TestSentStreamSSE runs serially because its synctest bubble owns the timers and goroutines.
func TestSentStreamSSE(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := testService(t)
		if err := svc.Handle("message.send", func(_ context.Context, call *channel.Call) error {
			w, err := call.SentStream(sampleSendResult)
			if err != nil {
				return err
			}
			if w == nil {
				t.Error("SentStream returned nil writer on SSE path")
				return nil
			}
			defer w.Close()
			if err := w.Event("message", map[string]any{"id": "r1"}); err != nil {
				return err
			}
			return w.Done(map[string]any{})
		}); err != nil {
			t.Fatal(err)
		}
		resp := requestTool(svc, `{"callID":"`+id.NewTypeID("call")+`","name":"message.send","arguments":{"sessionID":"s1","contents":[{"type":"text","content":"hi"}]},"stream":true}`)
		body := resp.Body.String()
		if !strings.Contains(resp.Header().Get("Content-Type"), "text/event-stream") {
			t.Fatalf("expected SSE content-type, got %s", resp.Header().Get("Content-Type"))
		}
		sentIdx := strings.Index(body, "event: sent\n")
		msgIdx := strings.Index(body, "event: message\n")
		doneIdx := strings.Index(body, "event: done\n")
		if sentIdx < 0 || msgIdx < 0 || doneIdx < 0 {
			t.Fatalf("missing frames in: %s", body)
		}
		if !(sentIdx < msgIdx && msgIdx < doneIdx) {
			t.Fatalf("wrong frame order (sent=%d message=%d done=%d): %s", sentIdx, msgIdx, doneIdx, body)
		}
		if !strings.Contains(body, `"messages"`) {
			t.Fatalf("sent frame missing messages field: %s", body)
		}
		assertSentFrames(t, body, []string{"sent", "message", "done"})
	})
}

func assertSentMessages(t *testing.T, raw []byte) {
	t.Helper()
	var result struct {
		Messages []struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
			Type      string `json:"type"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || len(result.Messages) != 1 {
		t.Fatalf("sent messages = %s, %v; want one message", raw, err)
	}
	message := result.Messages[0]
	if message.ID != "m1" || message.SessionID != "s1" || message.Type != "text" {
		t.Fatalf("sent identity = %+v; want m1/s1/text", message)
	}
}

func assertSentFrames(t *testing.T, body string, events []string) {
	t.Helper()
	index := 0
	for frame := range strings.SplitSeq(strings.TrimSpace(body), "\n\n") {
		if strings.HasPrefix(frame, ":") {
			continue
		}
		lines := strings.Split(frame, "\n")
		if index >= len(events) || len(lines) != 3 || lines[0] != "id: "+strconv.Itoa(index+1) || lines[1] != "event: "+events[index] || !strings.HasPrefix(lines[2], "data: ") {
			t.Fatalf("unexpected frame %d: %s", index, frame)
		}
		data := strings.TrimPrefix(lines[2], "data: ")
		switch events[index] {
		case "sent":
			assertSentMessages(t, []byte(data))
		case "message":
			var message map[string]string
			if err := json.Unmarshal([]byte(data), &message); err != nil || len(message) != 1 || message["id"] != "r1" {
				t.Fatalf("reply frame = %s, %v", data, err)
			}
		case "done":
			if data != `{}` {
				t.Fatalf("terminal frame = %s", data)
			}
		}
		index++
	}
	if index != len(events) {
		t.Fatalf("got %d frames, want %v", index, events)
	}
}
