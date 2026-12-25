package chat

import (
	"context"
	"encoding/json/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func builtinFixture(t *testing.T, store *db.Store, h *database.Handle) (*Service, model.ChatSession) {
	t.Helper()
	f := newTurnFixture(t, store, h, nil)
	session, err := store.ChatSession(t.Context(), f.ref.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	return f.service, session
}

func TestBuiltinMessageValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s, session := builtinFixture(t, store, h)
		good := model.ChatMessage{ID: string(base.NewBuiltinMessageID()), SessionID: session.ID, SenderID: "user", Type: "text", Content: "hello"}
		saved, err := s.appendMessage(t.Context(), good)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Time.IsZero() {
			t.Fatalf("identity/time = %+v", saved)
		}
		for name, mutate := range map[string]func(*model.ChatMessage){
			"message ID":  func(m *model.ChatMessage) { m.ID = "invalid" },
			"session ID":  func(m *model.ChatMessage) { m.SessionID = "" },
			"sender ID":   func(m *model.ChatMessage) { m.SenderID = "bad\x00id" },
			"text":        func(m *model.ChatMessage) { m.Content = "bad\x00text" },
			"utf8":        func(m *model.ChatMessage) { m.SenderName = "\xff" },
			"reference":   func(m *model.ChatMessage) { m.ReplyTo = "bad\x00id" },
			"type":        func(m *model.ChatMessage) { m.Type = "unknown" },
			"status":      func(m *model.ChatMessage) { m.Status = "unknown" },
			"count":       func(m *model.ChatMessage) { m.SubmessageCount = -1 },
			"time":        func(m *model.ChatMessage) { m.Time = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) },
			"media":       func(m *model.ChatMessage) { m.Media = builtinJSON(t, []base.Media{{Type: "image", URL: "bad"}}) },
			"media shape": func(m *model.ChatMessage) { m.Media = builtinJSON(t, map[string]any{}) },
			"mention":     func(m *model.ChatMessage) { m.Mentions = builtinJSON(t, []base.Mention{{}}) },
			"payload":     func(m *model.ChatMessage) { m.Payload = builtinJSON(t, []string{}) },
			"payload limit": func(m *model.ChatMessage) {
				m.Payload = builtinJSON(t, map[string]string{"x": strings.Repeat("x", base.MaxPayloadBytes)})
			},
			"thread self": func(m *model.ChatMessage) {
				m.SubsessionID = "thread"
				m.Subsessions = builtinJSON(t, []model.SubsessionSummary{{ID: "thread"}})
			},
			"thread duplicate": func(m *model.ChatMessage) {
				m.Subsessions = builtinJSON(t, []model.SubsessionSummary{{ID: "t"}, {ID: "t"}})
			},
			"inline status": func(m *model.ChatMessage) {
				m.Submessages = builtinJSON(t, []channelclient.SubmessageResp{{Type: "text", Status: "invalid"}})
			},
			"inline media index": func(m *model.ChatMessage) {
				m.Submessages = builtinJSON(t, []channelclient.SubmessageResp{{Type: "image", Media: []base.Media{{Type: "image", URL: "https://example.com/image.png"}}}})
			},
		} {
			t.Run(name, func(t *testing.T) {
				bad := saved
				mutate(&bad)
				for _, write := range []func(context.Context, model.ChatMessage) (model.ChatMessage, error){s.appendMessage, s.updateMessage} {
					_, err := write(t.Context(), bad)
					want := errors.ErrUpstream
					if name == "message ID" {
						want = errors.ErrInvalidArgument
					}
					if !errors.Is(err, want) {
						t.Fatalf("invalid %s returned %v, want %v", name, err, want)
					}
				}
				got, err := store.ChatMessage(t.Context(), session.ID, saved.ID)
				if err != nil || got.Content != "hello" || got.Status != "" {
					t.Fatalf("invalid write changed saved message: %+v %v", got, err)
				}
			})
		}
		saved.Content = "trusted"
		if _, err := s.updateMessage(t.Context(), saved); err != nil {
			t.Fatal(err)
		}
		got, err := store.ChatMessage(t.Context(), session.ID, saved.ID)
		if err != nil || got.Content != "trusted" {
			t.Fatalf("saved content: %+v %v", got, err)
		}

	})
}

func TestBuiltinMessageFullReplacement(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s, session := builtinFixture(t, store, h)
		at := time.Date(2026, 11, 2, 10, 0, 0, 123456000, time.UTC)
		row := model.ChatMessage{SessionID: session.ID, SessionName: "name", SenderID: "user", SenderName: "User", IsSelf: true, IsMentionSelf: true, Time: at, Type: "text", Content: "hello", ReplyTo: "previous", Status: "running", SubsessionID: "parent", SubmessageCount: 1,
			Media: builtinJSON(t, []base.Media{{Type: "video", URL: "https://example.com/video.mp4", Thumbnail: "https://example.com/cover.png"}}), Mentions: builtinJSON(t, []base.Mention{{ContactID: "user"}}), Subsessions: builtinJSON(t, []model.SubsessionSummary{{ID: "child", ReplyCount: 1}}), Submessages: builtinJSON(t, []channelclient.SubmessageResp{{Type: "text", Content: "child"}}), Payload: builtinJSON(t, map[string]any{"n": 9007199254740993})}
		saved, err := s.appendMessage(t.Context(), row)
		if err != nil {
			t.Fatal(err)
		}
		media, err := saved.Media.Decode[[]base.Media]()
		if err != nil || len(media) != 1 || media[0].Thumbnail != "https://example.com/cover.png" {
			t.Fatalf("thumbnail lost: %+v %v", media, err)
		}
		for _, empty := range []bool{false, true} {
			replacement := model.ChatMessage{ID: saved.ID, SessionID: session.ID, Type: "text"}
			if empty {
				replacement.Media = builtinJSON(t, []base.Media{})
				replacement.Mentions = builtinJSON(t, []base.Mention{})
				replacement.Subsessions = builtinJSON(t, []model.SubsessionSummary{})
				replacement.Submessages = builtinJSON(t, []channelclient.SubmessageResp{})
			}
			if _, err := s.updateMessage(t.Context(), replacement); err != nil {
				t.Fatal(err)
			}
			got, err := store.ChatMessage(t.Context(), session.ID, saved.ID)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got, replacement) {
				t.Fatalf("full replacement lost zero/NULL/empty semantics:\ngot %+v\nwant %+v", got, replacement)
			}
		}
	})
}

// Only the notification transport boundary is replaced; transactions and queries use the real database.
type builtinPublisher struct {
	hub     *events.Hub
	publish func(context.Context, event.Event) (event.PublishResult, error)
}

func (p builtinPublisher) Publish(ctx context.Context, e event.Event) (event.PublishResult, error) {
	return p.publish(ctx, e)
}

func (p builtinPublisher) Subscribe(name, subscriber string) (*event.Subscription, error) {
	return p.hub.Subscribe(name, subscriber)
}

func TestBuiltinCommitAndNotificationFailures(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s, session := builtinFixture(t, store, h)
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		obs, err := hub.Observe()
		if err != nil {
			t.Fatal(err)
		}
		defer obs.Stop()
		failNotification := false
		s.events = builtinPublisher{hub: hub, publish: func(ctx context.Context, e event.Event) (event.PublishResult, error) {
			var message channelclient.MessageResp
			if err := json.Unmarshal(e.Data, &message); err != nil {
				t.Fatal(err)
			}
			got, err := store.ChatMessage(ctx, message.SessionID, message.ID)
			if err != nil || got.Content != message.Content {
				t.Fatalf("notification preceded commit: %+v %v event=%s", got, err, e.Data)
			}
			if failNotification {
				return "", errors.ErrUnavailable
			}
			return hub.Publish(ctx, e)
		}}
		row := model.ChatMessage{ID: string(base.NewBuiltinMessageID()), SessionID: "missing", Type: "text", Content: "failed"}
		if _, err := s.appendMessage(t.Context(), row); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("save failure = %v", err)
		}
		row.SessionID = session.ID
		if _, err := s.updateMessage(t.Context(), row); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("update missing = %v", err)
		}
		row.Content = "created"
		saved, err := s.appendMessage(t.Context(), row)
		if err != nil {
			t.Fatal(err)
		}
		next := func(wantType, want string) {
			t.Helper()
			deadline := time.After(5 * time.Second)
			for {
				select {
				case ev := <-obs.Events():
					if ev.ChatSessionID == "" || ev.Type != wantType {
						continue
					}
					var message channelclient.MessageResp
					if err := json.Unmarshal(ev.Data, &message); err != nil {
						t.Fatal(err)
					}
					if ev.Type == "message.created" && !ev.Time.Equal(saved.Time) {
						t.Fatalf("created event time = %v, want message time %v", ev.Time, saved.Time)
					}
					if message.ID != saved.ID || message.Content != want || strings.Contains(string(ev.Data), "channelID") {
						t.Fatalf("unexpected wire event: %s", ev.Data)
					}
					return
				case <-deadline:
					t.Fatal("notification missing")
				}
			}
		}
		next("message.created", "created")
		saved.Content = "updated"
		if _, err := s.updateMessage(t.Context(), saved); err != nil {
			t.Fatal(err)
		}
		next("message.updated", "updated")
		failNotification = true
		saved.Content = "committed despite notification failure"
		if _, err := s.updateMessage(t.Context(), saved); err != nil {
			t.Fatal(err)
		}
		another := saved
		another.ID = string(base.NewBuiltinMessageID())
		if _, err := s.appendMessage(t.Context(), another); err != nil {
			t.Fatal(err)
		}
		page, err := store.ChatMessages(t.Context(), model.MessageQuery{SessionID: session.ID})
		if err != nil || len(page.Items) != 2 {
			t.Fatalf("notification failure rolled back or duplicated messages: %+v %v", page, err)
		}
		for _, got := range page.Items {
			if got.Content != "committed despite notification failure" {
				t.Fatalf("notification failure lost content: %+v", got)
			}
		}
	})
}

func TestBuiltinMessageNormalization(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s, session := builtinFixture(t, store, h)
		at := time.Date(2026, 11, 2, 10, 0, 0, 123456789, time.FixedZone("source", 8*3600))
		row := model.ChatMessage{SessionID: session.ID, Type: "video", Time: at,
			Media:       builtinJSON(t, []base.Media{{Type: "video", URL: "https://example.com/video.mp4", Thumbnail: "invalid"}}),
			Mentions:    builtinJSON(t, []base.Mention{{ContactID: "user"}}),
			Subsessions: builtinJSON(t, []model.SubsessionSummary{{ID: "later"}, {ID: "earlier", CreatedAt: at, LastReplyTime: at}}),
			Payload:     builtinJSON(t, map[string]string{"x": strings.Repeat("x", base.MaxPayloadBytes-8)}),
		}
		saved, err := s.appendMessage(t.Context(), row)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.ChatMessage(t.Context(), session.ID, saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		media, err := got.Media.Decode[[]base.Media]()
		if err != nil {
			t.Fatal(err)
		}
		summaries, err := got.DecodeSubsessions()
		if err != nil {
			t.Fatal(err)
		}
		wantTime := time.Date(2026, 11, 2, 2, 0, 0, 123456000, time.UTC)
		if !got.Time.Equal(wantTime) || !got.IsMentionSelf || len(media) != 1 || media[0].URL != "https://example.com/video.mp4" || media[0].Thumbnail != "" || len(got.Payload.Bytes()) != base.MaxPayloadBytes {
			t.Fatalf("normalized message=%+v media=%+v", got, media)
		}
		if len(summaries) != 2 || summaries[0].ID != "earlier" || summaries[1].ID != "later" || !summaries[0].CreatedAt.Equal(wantTime) || !summaries[0].LastReplyTime.Equal(wantTime) {
			t.Fatalf("normalized summaries=%+v", summaries)
		}
		saved.IsMentionSelf = false
		saved.Mentions = builtinJSON(t, []base.Mention{{All: true}})
		if _, err := s.updateMessage(t.Context(), saved); err != nil {
			t.Fatal(err)
		}
		got, err = store.ChatMessage(t.Context(), session.ID, saved.ID)
		if err != nil || got.IsMentionSelf {
			t.Fatalf("all mention counted as self: %+v %v", got, err)
		}
	})
}

func TestChatSessionRejectsInvalidName(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, nil)
		for _, name := range []string{"invalid\x00name", "\xff", strings.Repeat("a", 201)} {
			if _, err := f.service.CreateSession(t.Context(), f.subject, name); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("invalid name accepted: %v", err)
			}
		}
		page, err := f.service.Sessions(t.Context(), "", "", "", 100)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("invalid names changed sessions: %+v %v", page, err)
		}
	})
}
