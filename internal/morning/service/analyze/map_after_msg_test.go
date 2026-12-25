package analyze_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestAnalyzeMapAfterMsgIDExclusiveBoundary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	ch := &stubChannels{
		ch:   model.Channel{ID: chID, Name: "Discord"},
		sess: model.Session{ID: "room_wm", ChannelID: chID, Name: "Watermark Group"},
		messages: []model.Message{
			{ID: "m1", ChannelID: chID, SessionID: "room_wm", SenderID: "u1", SenderName: "Alice", Time: t0, Type: "text", Content: "MSG_ONE_BEFORE"},
			{ID: "m2", ChannelID: chID, SessionID: "room_wm", SenderID: "u2", SenderName: "Bob", Time: t0, Type: "text", Content: "MSG_TWO_BOUNDARY"},
			{ID: "m3", ChannelID: chID, SessionID: "room_wm", SenderID: "u3", SenderName: "Carol", Time: t0, Type: "text", Content: "MSG_THREE_SAME_TS_AFTER"},
			{ID: "m4", ChannelID: chID, SessionID: "room_wm", SenderID: "u1", SenderName: "Alice", Time: t0.Add(time.Minute), Type: "text", Content: "MSG_FOUR_LATER"},
		},
	}

	var mu sync.Mutex
	var transcripts []string
	llmFn := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
		mu.Lock()
		if len(req.Messages) > 0 {
			transcripts = append(transcripts, req.Messages[0].Text())
		}
		mu.Unlock()
		txt := `{"chunkSummary":"ok","items":[{"title":"test","content":"ok","message":"#1"}]}`
		return llm.Response{Status: "completed", Text: txt, Message: llm.TextMessage(llm.RoleAssistant, txt)}, nil
	})

	svc := analyze.New(ch, stubModels{}, llmFn, nil, nil, nil)

	if _, err := svc.Map(ctx, analyze.MapInput{
		ChannelID:  chID,
		SessionID:  "room_wm",
		Start:      t0.Format(time.RFC3339Nano),
		End:        t0.Add(2 * time.Minute).Format(time.RFC3339Nano),
		StartMsgID: "m1",
		AfterMsgID: "m2",
		Prompt:     "Extract items.",
	}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument when both startMsgID and afterMsgID set, got %v", err)
	}

	out, err := svc.Map(ctx, analyze.MapInput{
		ChannelID:  chID,
		SessionID:  "room_wm",
		Start:      t0.Format(time.RFC3339Nano),
		End:        t0.Add(2 * time.Minute).Format(time.RFC3339Nano),
		AfterMsgID: "m2",
		Prompt:     "Extract items.",
	})
	if err != nil {
		t.Fatalf("Map with afterMsgID failed: %v", err)
	}
	if out.Stats.TotalMessages != 2 || out.Stats.FilteredMessages != 2 {
		t.Fatalf("expected 2 messages after m2 (m3, m4), got stats=%+v", out.Stats)
	}
	mu.Lock()
	gotTranscript := strings.Join(transcripts, "\n")
	transcripts = nil
	mu.Unlock()
	if strings.Contains(gotTranscript, "MSG_ONE_BEFORE") || strings.Contains(gotTranscript, "MSG_TWO_BOUNDARY") {
		t.Fatalf("afterMsgID failed to exclude m1/m2:\n%s", gotTranscript)
	}
	if !strings.Contains(gotTranscript, "MSG_THREE_SAME_TS_AFTER") || !strings.Contains(gotTranscript, "MSG_FOUR_LATER") {
		t.Fatalf("afterMsgID dropped m3/m4:\n%s", gotTranscript)
	}

	emptyOut, err := svc.Map(ctx, analyze.MapInput{
		ChannelID:  chID,
		SessionID:  "room_wm",
		Start:      t0.Format(time.RFC3339Nano),
		End:        t0.Format(time.RFC3339Nano),
		AfterMsgID: "m3",
		Prompt:     "Extract items.",
	})
	if err != nil {
		t.Fatalf("Map with boundary-only range failed: %v", err)
	}
	if emptyOut.Stats.TotalMessages != 0 || emptyOut.Stats.TotalChunks != 0 {
		t.Fatalf("expected 0 messages when nothing follows afterMsgID, got %+v", emptyOut.Stats)
	}

	laterOut, err := svc.Map(ctx, analyze.MapInput{
		ChannelID:  chID,
		SessionID:  "room_wm",
		Start:      t0.Add(30 * time.Second).Format(time.RFC3339Nano),
		End:        t0.Add(2 * time.Minute).Format(time.RFC3339Nano),
		AfterMsgID: "m2",
		Prompt:     "Extract items.",
	})
	if err != nil {
		t.Fatalf("Map when afterMsgID precedes start failed: %v", err)
	}
	if laterOut.Stats.TotalMessages != 1 {
		t.Fatalf("expected 1 message (m4) when afterMsgID precedes start, got %+v", laterOut.Stats)
	}
}

type realBackupChannels struct {
	ch    model.Channel
	sess  model.Session
	store *db.Store
}

func (c *realBackupChannels) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if string(c.ch.ID) != id {
		return model.Channel{}, errors.ErrNotFound
	}
	return c.ch, nil
}

func (c *realBackupChannels) GetSession(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
	if c.sess.ID == key {
		return c.sess, nil
	}
	return model.Session{}, errors.ErrNotFound
}

func (c *realBackupChannels) ListMessages(ctx context.Context, channelID base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	return c.store.StoredMessages(ctx, channelID, q)
}

func TestAnalyzeMapRightEndpointOnRealBackupStorage(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		ctx := t.Context()
		h, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		})
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		store := db.New(h)

		chID := base.NewChannelID()
		tEnd := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

		save := func(sessionID, id string, at time.Time, content string) {
			t.Helper()
			if err := store.SaveMessage(ctx, model.Message{
				ID:         id,
				ChannelID:  chID,
				SessionID:  sessionID,
				SenderID:   "u1",
				SenderName: "Alice",
				Time:       at,
				Type:       "text",
				Content:    content,
			}); err != nil {
				t.Fatalf("SaveMessage(%s): %v", id, err)
			}
		}

		save("room_range", "m1", tEnd.Add(-time.Second), "MSG_RANGE_M1_EXCLUDED")
		save("room_range", "m2", tEnd, "MSG_RANGE_M2_ENDPOINT")
		save("room_range", "m3", tEnd.Add(500*time.Microsecond), "MSG_RANGE_M3_AFTER_END")

		save("room_same", "m1", tEnd, "MSG_SAME_M1_EXCLUDED")
		save("room_same", "m2", tEnd, "MSG_SAME_M2_ENDPOINT")
		save("room_same", "m3", tEnd.Add(500*time.Microsecond), "MSG_SAME_M3_AFTER_END")

		var mu sync.Mutex
		var transcripts []string
		llmFn := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			mu.Lock()
			if len(req.Messages) > 0 {
				transcripts = append(transcripts, req.Messages[0].Text())
			}
			mu.Unlock()
			txt := `{"chunkSummary":"ok","items":[{"title":"test","content":"ok","message":"#1"}]}`
			return llm.Response{Status: "completed", Text: txt, Message: llm.TextMessage(llm.RoleAssistant, txt)}, nil
		})

		rangeSvc := analyze.New(&realBackupChannels{
			ch:    model.Channel{ID: chID, Name: "BackupCh"},
			sess:  model.Session{ID: "room_range", ChannelID: chID, Name: "Range Room"},
			store: store,
		}, stubModels{}, llmFn, nil, nil, nil)

		out1, err := rangeSvc.Map(ctx, analyze.MapInput{
			ChannelID:  chID,
			SessionID:  "room_range",
			Start:      tEnd.Add(-time.Second).Format(time.RFC3339Nano),
			End:        tEnd.Format(time.RFC3339Nano),
			AfterMsgID: "m1",
			Prompt:     "Extract items.",
		})
		if err != nil {
			t.Fatalf("Case 1 Map failed: %v", err)
		}
		if out1.Stats.TotalMessages != 1 || out1.Stats.FilteredMessages != 1 {
			t.Fatalf("Case 1 expected TotalMessages=1 (m2 at exact End), got stats=%+v", out1.Stats)
		}
		mu.Lock()
		tr1 := strings.Join(transcripts, "\n")
		transcripts = nil
		mu.Unlock()
		if !strings.Contains(tr1, "MSG_RANGE_M2_ENDPOINT") {
			t.Fatalf("Case 1 transcript missing right-endpoint m2:\n%s", tr1)
		}
		if strings.Contains(tr1, "MSG_RANGE_M1_EXCLUDED") || strings.Contains(tr1, "MSG_RANGE_M3_AFTER_END") {
			t.Fatalf("Case 1 transcript leaked out-of-window message:\n%s", tr1)
		}

		sameSvc := analyze.New(&realBackupChannels{
			ch:    model.Channel{ID: chID, Name: "BackupCh"},
			sess:  model.Session{ID: "room_same", ChannelID: chID, Name: "Same TS Room"},
			store: store,
		}, stubModels{}, llmFn, nil, nil, nil)

		out2, err := sameSvc.Map(ctx, analyze.MapInput{
			ChannelID:  chID,
			SessionID:  "room_same",
			Start:      tEnd.Format(time.RFC3339Nano),
			End:        tEnd.Format(time.RFC3339Nano),
			AfterMsgID: "m1",
			Prompt:     "Extract items.",
		})
		if err != nil {
			t.Fatalf("Case 2 Map failed: %v", err)
		}
		if out2.Stats.TotalMessages != 1 || out2.Stats.FilteredMessages != 1 {
			t.Fatalf("Case 2 expected TotalMessages=1 (m2 at Start==End==T), got stats=%+v", out2.Stats)
		}
		mu.Lock()
		tr2 := strings.Join(transcripts, "\n")
		transcripts = nil
		mu.Unlock()
		if !strings.Contains(tr2, "MSG_SAME_M2_ENDPOINT") {
			t.Fatalf("Case 2 transcript missing same-timestamp m2:\n%s", tr2)
		}
		if strings.Contains(tr2, "MSG_SAME_M1_EXCLUDED") || strings.Contains(tr2, "MSG_SAME_M3_AFTER_END") {
			t.Fatalf("Case 2 transcript leaked out-of-window message:\n%s", tr2)
		}
	})
}
