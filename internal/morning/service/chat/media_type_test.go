package chat

import (
	"context"
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

type multimodalResources struct {
	turnResources
	modalities []string
}

func (r multimodalResources) ResolveModel(_ context.Context, opts model.ModelSelectOptions) (llm.ResolvedModel, error) {
	resolved := llm.ResolvedModel{
		Protocol:  llm.ProtocolResponses,
		ForwardID: "vision-test",
		Info: llm.ModelInfo{
			Kind:            llm.KindLLM,
			ContextWindow:   32000,
			ToolCalling:     true,
			InputModalities: r.modalities,
		},
	}
	return llm.ApplyExecutionPreferences(resolved, opts.Preferences), nil
}

func TestChatAttachmentMediaTypeNormalizedForInitialAndSteerTurns(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		entered, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })

		var mu sync.Mutex
		var transfers [][]llm.MediaTransfer
		callCount := 0

		f := newTurnFixture(t, store, h, func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			_, record, err := llm.PrepareMedia(ctx, request, func(_ context.Context, ref llm.MediaRef) (llm.MediaData, error) {
				return llm.MediaData{URL: "https://example.test/files/" + ref.Media.Name}, nil
			})
			if err != nil {
				t.Errorf("PrepareMedia failed: %v", err)
			}
			mu.Lock()
			callCount++
			currentCall := callCount
			transfers = append(transfers, record.Media)
			mu.Unlock()
			if currentCall == 1 {
				close(entered)
				select {
				case <-resume:
				case <-ctx.Done():
					return llm.Response{}, ctx.Err()
				}
			}
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		t.Cleanup(release)
		f.service.resources = multimodalResources{
			registry:   f.service.tools,
			modalities: []string{llm.ModalityText, llm.ModalityImage, llm.ModalityFile, llm.ModalityAudio, llm.ModalityVideo},
		}

		initialAttachments := []base.Media{
			{Type: base.MediaTypeFile, URL: "media://" + string(base.NewFileID()), Name: "photo.png", MIMEType: "image/png"},
			{Type: base.MediaTypeFile, URL: "media://" + string(base.NewFileID()), Name: "doc.pdf", MIMEType: "application/pdf"},
			{Type: base.MediaTypeFile, URL: "media://" + string(base.NewFileID()), Name: "clip.mp3", MIMEType: "audio/mpeg"},
			{Type: base.MediaTypeFile, URL: "media://" + string(base.NewFileID()), Name: "movie.mp4", MIMEType: "video/mp4"},
			{Type: base.MediaTypeFile, URL: "media://" + string(base.NewFileID()), Name: "notes.txt", MIMEType: "text/plain"},
		}
		initialRun, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "inspect initial attachments",
			Media:   initialAttachments,
		}, nil)
		if err != nil {
			t.Fatalf("initial Start: %v", err)
		}
		select {
		case <-entered:
		case <-t.Context().Done():
			t.Fatalf("context canceled waiting for initial model call: %v", t.Context().Err())
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for initial model call")
		}

		steerAttachment := base.Media{
			Type:     base.MediaTypeFile,
			URL:      "media://" + string(base.NewFileID()),
			Name:     "followup.png",
			MIMEType: "image/png",
		}
		steerRun, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{
			Type:    base.MessageTypeText,
			Content: "inspect steered image",
			Media:   []base.Media{steerAttachment},
		}, nil)
		if err != nil {
			t.Fatalf("steer Start: %v", err)
		}
		release()
		f.wait(t, initialRun)

		mu.Lock()
		gotTransfers := append([][]llm.MediaTransfer(nil), transfers...)
		mu.Unlock()
		if len(gotTransfers) != 2 {
			t.Fatalf("expected 2 model calls (initial + steer), got %d", len(gotTransfers))
		}

		wantInitial := []struct {
			name      string
			mediaType string
			transport string
			reason    string
		}{
			{"photo.png", base.MediaTypeImage, "url", ""},
			{"doc.pdf", base.MediaTypeFile, "url", ""},
			{"clip.mp3", base.MediaTypeVoice, "url", ""},
			{"movie.mp4", base.MediaTypeVideo, "url", ""},
			{"notes.txt", base.MediaTypeFile, "unread", "unsupported_type"},
		}
		if len(gotTransfers[0]) != len(wantInitial) {
			t.Fatalf("initial media transfers = %+v, want %d items", gotTransfers[0], len(wantInitial))
		}
		for i, want := range wantInitial {
			got := gotTransfers[0][i]
			if got.Ref.Media.Name != want.name || got.Ref.Media.Type != want.mediaType || got.Transport != want.transport || got.Reason != want.reason {
				t.Errorf("initial transfer[%d] (%s) = type=%q transport=%q reason=%q, want type=%q transport=%q reason=%q",
					i, got.Ref.Media.Name, got.Ref.Media.Type, got.Transport, got.Reason, want.mediaType, want.transport, want.reason)
			}
		}

		var steerTransfer *llm.MediaTransfer
		for i := range gotTransfers[1] {
			if gotTransfers[1][i].Ref.Media.URL == steerAttachment.URL {
				steerTransfer = &gotTransfers[1][i]
				break
			}
		}
		if steerTransfer == nil {
			t.Fatalf("steered image missing from second model call transfers: %+v", gotTransfers[1])
		}
		if steerTransfer.Ref.Media.Type != base.MediaTypeImage || steerTransfer.Transport != "url" || steerTransfer.Reason != "" {
			t.Errorf("steered transfer = type=%q transport=%q reason=%q, want type=%q transport=%q reason=\"\"",
				steerTransfer.Ref.Media.Type, steerTransfer.Transport, steerTransfer.Reason, base.MediaTypeImage, "url")
		}

		savedInitial, err := f.store.ChatMessage(t.Context(), f.ref.SessionID, initialRun.InputMessageID)
		if err != nil {
			t.Fatalf("load initial ChatMessage: %v", err)
		}
		persistedInitial, err := savedInitial.Media.Decode[[]base.Media]()
		if err != nil || len(persistedInitial) != len(wantInitial) {
			t.Fatalf("decode persisted initial media: %+v, %v", persistedInitial, err)
		}
		for i, want := range wantInitial {
			if len(initialRun.InputMedia) != len(wantInitial) || initialRun.InputMedia[i].Type != want.mediaType {
				t.Errorf("initialRun.InputMedia[%d] = %+v, want type=%q", i, initialRun.InputMedia, want.mediaType)
			}
			if persistedInitial[i].Type != want.mediaType {
				t.Errorf("persisted initial media[%d] (%s) type = %q, want %q", i, persistedInitial[i].Name, persistedInitial[i].Type, want.mediaType)
			}
		}

		savedSteer, err := f.store.ChatMessage(t.Context(), f.ref.SessionID, steerRun.InputMessageID)
		if err != nil {
			t.Fatalf("load steer ChatMessage: %v", err)
		}
		persistedSteer, err := savedSteer.Media.Decode[[]base.Media]()
		if err != nil || len(persistedSteer) != 1 || persistedSteer[0].Type != base.MediaTypeImage {
			t.Errorf("persisted steer media = %+v (err=%v), want 1 image item", persistedSteer, err)
		}
		if len(steerRun.InputMedia) != 1 || steerRun.InputMedia[0].Type != base.MediaTypeImage || steerRun.InputMedia[0].URL != steerAttachment.URL {
			t.Errorf("steerRun.InputMedia = %+v, want 1 image item with url %q", steerRun.InputMedia, steerAttachment.URL)
		}
	})
}

func TestNormalizeChatMediaTypeCases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		in       base.Media
		wantType string
	}{
		{"empty type image", base.Media{MIMEType: "IMAGE/PNG"}, base.MediaTypeImage},
		{"file type audio with params", base.Media{Type: base.MediaTypeFile, MIMEType: "audio/ogg; codecs=opus"}, base.MediaTypeVoice},
		{"file type video", base.Media{Type: base.MediaTypeFile, MIMEType: "video/webm"}, base.MediaTypeVideo},
		{"file type pdf", base.Media{Type: base.MediaTypeFile, MIMEType: "application/pdf"}, base.MediaTypeFile},
		{"empty type empty mime", base.Media{}, base.MediaTypeFile},
		{"explicit image without mime preserved", base.Media{Type: base.MediaTypeImage}, base.MediaTypeImage},
		{"sticker with image mime preserved", base.Media{Type: base.MediaTypeSticker, MIMEType: "image/webp"}, base.MediaTypeSticker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeChatMediaType(tc.in).Type; got != tc.wantType {
				t.Errorf("normalizeChatMediaType(%+v).Type = %q, want %q", tc.in, got, tc.wantType)
			}
		})
	}
}
