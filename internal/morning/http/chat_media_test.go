package http

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	chatservice "github.com/vibeidle/morning/internal/morning/service/chat"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type chatMediaTestModel func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (fn chatMediaTestModel) Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	return fn(ctx, req, emit)
}

type chatMediaTestResources struct{}

func (chatMediaTestResources) ResolveModel(_ context.Context, opts model.ModelSelectOptions) (llm.ResolvedModel, error) {
	resolved := llm.ResolvedModel{
		Protocol:  llm.ProtocolResponses,
		ForwardID: "vision-test",
		Info: llm.ModelInfo{
			Kind:            llm.KindLLM,
			ContextWindow:   32000,
			ToolCalling:     true,
			InputModalities: []string{llm.ModalityText, llm.ModalityImage, llm.ModalityFile, llm.ModalityAudio, llm.ModalityVideo},
		},
	}
	return llm.ApplyExecutionPreferences(resolved, opts.Preferences), nil
}

func (chatMediaTestResources) ValidateModelRef(_ context.Context, _, reasoning string, _ llm.Requirements) error {
	if !llm.ValidReasoning(reasoning) {
		return errors.ErrInvalidArgument.New("Reasoning must be empty, off, minimal, low, medium, high, xhigh or max")
	}
	return nil
}

func (chatMediaTestResources) IsResolvedAvailable(context.Context, llm.ResolvedModel, llm.Requirements) (bool, error) {
	return true, nil
}

func (chatMediaTestResources) Skill(context.Context, base.SkillID) (model.Skill, error) {
	return model.Skill{}, errors.ErrNotFound
}

func (chatMediaTestResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	return agenttool.ResolvedTool{
		ID:             string(id),
		DefinitionID:   string(id),
		Name:           string(id),
		InputSchema:    jsontext.Value(`{"type":"object"}`),
		TimeoutSeconds: 10,
	}, nil
}

func TestChatSendReceiptNormalizesAttachmentMediaType(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		for _, mode := range []struct {
			name   string
			stream bool
		}{
			{name: "json", stream: false},
			{name: "sse", stream: true},
		} {
			t.Run(mode.name, func(t *testing.T) {
				entered, resume := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(resume) })

				var mu sync.Mutex
				var transfers [][]llm.MediaTransfer
				callCount := 0

				agentStore := agentdb.New(h)
				if err := agentStore.Migrate(t.Context()); err != nil {
					t.Fatal(err)
				}
				agents := agent.NewService(agentStore)
				t.Cleanup(agents.Close)
				channels, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = channels.Close() })
				registry, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{}))
				if err != nil {
					t.Fatal(err)
				}
				principal := &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}
				accounts := &catalogAccounts{}
				accounts.principal.Store(principal)
				chat := chatservice.New(store, setting.New(store), accounts, chatMediaTestResources{}, channels, chatMediaTestModel(func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					_, record, prepErr := llm.PrepareMedia(ctx, request, func(_ context.Context, ref llm.MediaRef) (llm.MediaData, error) {
						return llm.MediaData{URL: "https://example.test/files/" + ref.Media.Name}, nil
					})
					if prepErr != nil {
						t.Errorf("PrepareMedia failed: %v", prepErr)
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
				}), registry, agents, nil)

				service := &Service{chat: chat, callTimeout: 5 * time.Second}
				router := gin.New()
				service.initChatRouter(router.Group("/api/v1/chat", func(c *gin.Context) {
					c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), principal))
				}))
				server := httptest.NewServer(router)
				t.Cleanup(server.Close)
				t.Cleanup(release)

				postChat := func(sessionID, text string, media base.Media) *http.Response {
					t.Helper()
					payload := map[string]any{
						"sessionID": sessionID,
						"stream":    mode.stream,
						"contents": []map[string]any{{
							"type":    base.MessageTypeText,
							"content": text,
							"media":   []base.Media{media},
						}},
					}
					raw, marshalErr := json.Marshal(payload)
					if marshalErr != nil {
						t.Fatalf("marshal send payload: %v", marshalErr)
					}
					req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/v1/chat/messages", strings.NewReader(string(raw)))
					if reqErr != nil {
						t.Fatalf("new request: %v", reqErr)
					}
					req.Header.Set("Content-Type", "application/json")
					resp, doErr := server.Client().Do(req)
					if doErr != nil {
						t.Fatalf("POST /api/v1/chat/messages: %v", doErr)
					}
					if resp.StatusCode != http.StatusOK {
						body, _ := io.ReadAll(resp.Body)
						resp.Body.Close()
						t.Fatalf("POST /api/v1/chat/messages status=%d body=%s", resp.StatusCode, string(body))
					}
					return resp
				}

				readSSE := func(resp *http.Response) (ChatStreamEvent, <-chan error) {
					t.Helper()
					if gotCT := resp.Header.Get("Content-Type"); gotCT != "text/event-stream" {
						resp.Body.Close()
						t.Fatalf("Content-Type = %q, want text/event-stream", gotCT)
					}
					scanner := bufio.NewScanner(resp.Body)
					var sent ChatStreamEvent
					for scanner.Scan() {
						line, ok := strings.CutPrefix(scanner.Text(), "data: ")
						if !ok {
							continue
						}
						if err := json.Unmarshal([]byte(line), &sent); err != nil {
							resp.Body.Close()
							t.Fatalf("unmarshal sent SSE frame: %v (line=%s)", err, line)
						}
						break
					}
					if sent.Type != "sent" {
						resp.Body.Close()
						t.Fatalf("first SSE frame type = %q, want sent (err=%v)", sent.Type, scanner.Err())
					}
					done := make(chan error, 1)
					go func() {
						defer resp.Body.Close()
						sawDone := false
						for scanner.Scan() {
							line, ok := strings.CutPrefix(scanner.Text(), "data: ")
							if !ok {
								continue
							}
							var frame ChatStreamEvent
							if err := json.Unmarshal([]byte(line), &frame); err != nil {
								done <- fmt.Errorf("unmarshal SSE frame: %w", err)
								return
							}
							if frame.Type == "error" {
								done <- fmt.Errorf("unexpected SSE error frame: %s", frame.Text)
								return
							}
							if frame.Type == "done" {
								sawDone = true
								break
							}
						}
						if err := scanner.Err(); err != nil {
							done <- err
							return
						}
						if !sawDone {
							done <- fmt.Errorf("SSE stream closed without done frame")
							return
						}
						done <- nil
					}()
					return sent, done
				}

				decodeJSONSend := func(resp *http.Response) ChatSendResp {
					t.Helper()
					defer resp.Body.Close()
					raw, readErr := io.ReadAll(resp.Body)
					if readErr != nil {
						t.Fatalf("read JSON response: %v", readErr)
					}
					var env struct {
						Data ChatSendResp `json:"data"`
					}
					if err := json.Unmarshal(raw, &env); err != nil {
						t.Fatalf("unmarshal JSON response: %v (raw=%s)", err, string(raw))
					}
					return env.Data
				}

				assertMediaNormalized := func(label string, media []base.Media, wantURL, wantName string) {
					t.Helper()
					if len(media) != 1 {
						t.Fatalf("%s media = %+v, want 1 item", label, media)
					}
					if media[0].Type != base.MediaTypeImage || media[0].URL != wantURL || media[0].Name != wantName || media[0].MIMEType != "image/png" {
						t.Errorf("%s media[0] = %+v, want type=%q url=%q name=%q mimeType=\"image/png\"",
							label, media[0], base.MediaTypeImage, wantURL, wantName)
					}
				}

				initialAttachment := base.Media{
					Type:     base.MediaTypeFile,
					URL:      "media://" + string(base.NewFileID()),
					Name:     "photo.png",
					MIMEType: "image/png",
				}
				initialResp := postChat("", "inspect initial image", initialAttachment)

				var sessionID, initialMessageID string
				var agentSessionID base.AgentSessionID
				var inputEntryID base.AgentEntryID
				var initialStreamDone <-chan error
				if mode.stream {
					sent, doneCh := readSSE(initialResp)
					initialStreamDone = doneCh
					if len(sent.Messages) != 1 || sent.Data == nil {
						t.Fatalf("initial SSE sent = %+v, want 1 message and data", sent)
					}
					assertMediaNormalized("initial SSE sent receipt", sent.Messages[0].Media, initialAttachment.URL, initialAttachment.Name)
					sessionID = sent.Data.SessionID
					initialMessageID = sent.Messages[0].ID
				} else {
					sent := decodeJSONSend(initialResp)
					if len(sent.Messages) != 1 || sent.Data == nil {
						t.Fatalf("initial JSON receipt = %+v, want 1 message and data", sent)
					}
					assertMediaNormalized("initial JSON receipt", sent.Messages[0].Media, initialAttachment.URL, initialAttachment.Name)
					sessionID = sent.Data.SessionID
					initialMessageID = sent.Messages[0].ID
					agentSessionID = base.AgentSessionID(sent.Data.AgentSessionID)
					inputEntryID = base.AgentEntryID(sent.Data.InputEntryID)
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
				steerResp := postChat(sessionID, "inspect steered image", steerAttachment)

				var steerMessageID string
				var steerStreamDone <-chan error
				if mode.stream {
					sent, doneCh := readSSE(steerResp)
					steerStreamDone = doneCh
					if len(sent.Messages) != 1 || sent.Data == nil {
						t.Fatalf("steer SSE sent = %+v, want 1 message and data", sent)
					}
					assertMediaNormalized("steer SSE sent receipt", sent.Messages[0].Media, steerAttachment.URL, steerAttachment.Name)
					steerMessageID = sent.Messages[0].ID
				} else {
					sent := decodeJSONSend(steerResp)
					if len(sent.Messages) != 1 || sent.Data == nil {
						t.Fatalf("steer JSON receipt = %+v, want 1 message and data", sent)
					}
					assertMediaNormalized("steer JSON receipt", sent.Messages[0].Media, steerAttachment.URL, steerAttachment.Name)
					steerMessageID = sent.Messages[0].ID
				}

				release()
				if mode.stream {
					for label, ch := range map[string]<-chan error{"initial": initialStreamDone, "steer": steerStreamDone} {
						select {
						case err := <-ch:
							if err != nil {
								t.Fatalf("%s SSE stream failed: %v", label, err)
							}
						case <-time.After(10 * time.Second):
							t.Fatalf("timed out waiting for %s SSE stream completion", label)
						}
					}
				} else {
					if err := chat.Wait(t.Context(), agentSessionID, inputEntryID); err != nil {
						t.Fatalf("chat.Wait: %v", err)
					}
				}

				getMessage := func(messageID string) ChatMessageResp {
					t.Helper()
					req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("%s/api/v1/chat/sessions/%s/messages/%s", server.URL, sessionID, messageID), nil)
					if reqErr != nil {
						t.Fatalf("new GET message request: %v", reqErr)
					}
					resp, doErr := server.Client().Do(req)
					if doErr != nil {
						t.Fatalf("GET message %s: %v", messageID, doErr)
					}
					defer resp.Body.Close()
					raw, readErr := io.ReadAll(resp.Body)
					if readErr != nil {
						t.Fatalf("read GET message body: %v", readErr)
					}
					if resp.StatusCode != http.StatusOK {
						t.Fatalf("GET message %s status=%d body=%s", messageID, resp.StatusCode, string(raw))
					}
					var env struct {
						Data ChatMessageResp `json:"data"`
					}
					if err := json.Unmarshal(raw, &env); err != nil {
						t.Fatalf("unmarshal GET message %s: %v (raw=%s)", messageID, err, string(raw))
					}
					return env.Data
				}

				assertMediaNormalized("persisted initial message GET", getMessage(initialMessageID).Media, initialAttachment.URL, initialAttachment.Name)
				assertMediaNormalized("persisted steer message GET", getMessage(steerMessageID).Media, steerAttachment.URL, steerAttachment.Name)

				mu.Lock()
				gotTransfers := append([][]llm.MediaTransfer(nil), transfers...)
				mu.Unlock()
				if len(gotTransfers) != 2 {
					t.Fatalf("expected 2 model calls (initial + steer), got %d", len(gotTransfers))
				}

				findTransfer := func(list []llm.MediaTransfer, wantURL string) *llm.MediaTransfer {
					for i := range list {
						if list[i].Ref.Media.URL == wantURL {
							return &list[i]
						}
					}
					return nil
				}
				for _, check := range []struct {
					label string
					list  []llm.MediaTransfer
					url   string
				}{
					{"initial PrepareMedia", gotTransfers[0], initialAttachment.URL},
					{"steer PrepareMedia", gotTransfers[1], steerAttachment.URL},
				} {
					tr := findTransfer(check.list, check.url)
					if tr == nil {
						t.Fatalf("%s missing transfer for %s in %+v", check.label, check.url, check.list)
					}
					if tr.Ref.Media.Type != base.MediaTypeImage || tr.Transport != "url" || tr.Reason != "" {
						t.Errorf("%s transfer = type=%q transport=%q reason=%q, want type=%q transport=\"url\" reason=\"\"",
							check.label, tr.Ref.Media.Type, tr.Transport, tr.Reason, base.MediaTypeImage)
					}
				}
			})
		}
	})
}
