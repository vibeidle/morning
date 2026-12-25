package agent_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
)

type imageTool struct{ ref llm.MediaRef }

func (t imageTool) Execute(context.Context, tool.ResolvedTool, jsontext.Value) (string, error) {
	panic("media tool flattened into text")
}
func (t imageTool) ExecuteContent(context.Context, tool.ResolvedTool, jsontext.Value) (agent.ToolResult, error) {
	ref := t.ref
	return agent.ToolResult{Content: []llm.Part{{Type: llm.PartMedia, Media: &ref}}}, nil
}

func TestMediaHTTPAndToolBlocksRetainStableReferences(t *testing.T) {
	t.Parallel()
	for _, inline := range []bool{false, true} {
		t.Run(fmt.Sprint(inline), func(t *testing.T) {
			s := sessionService(t)
			ref := llm.MediaRef{Media: base.Media{URL: "media://" + string(base.NewFileID()), Type: "image", MIMEType: "image/png", Name: "sample.png"}}
			target := "https://cdn.example.test/sample.png"
			transport := "url"
			if inline {
				target = "data:image/png;base64,aW1hZ2U="
				transport = "base64"
			}
			s.PrepareMedia = func(ctx context.Context, r llm.Request) (llm.Request, llm.Request, error) {
				return llm.PrepareMedia(ctx, r, func(context.Context, llm.MediaRef) (llm.MediaData, error) {
					if inline {
						return llm.MediaData{Data: target}, nil
					}
					return llm.MediaData{URL: target}, nil
				})
			}
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				calls++
				if bytes.Contains(body, []byte("media://")) || !bytes.Contains(body, []byte(target)) {
					t.Error("media was not converted at model boundary")
				}
				if calls == 1 {
					fmt.Fprint(w, `{"status":"completed","output":[{"type":"function_call","call_id":"picture","name":"image","arguments":"{}"}]}`)
					return
				}
				if strings.Count(string(body), target) != 2 {
					t.Error("tool output lost media content block")
				}
				fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"image received"}]}]}`)
			}))
			defer upstream.Close()
			selected, err := tool.ResolveHTTP("image", "Image", "Read image", tool.HTTPToolConfig{URL: upstream.URL, Method: "GET", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)})
			if err != nil {
				t.Fatal(err)
			}
			req := request("", "view image")
			req.MaxSteps = 2
			req.Tools = []tool.ResolvedTool{selected}
			req.Model.Messages = []llm.Message{llm.UserMessage("describe", []llm.MediaRef{ref})}
			req.Model.Model.BaseURL = upstream.URL
			req.Model.Model.Info.Kind = "llm"
			req.Model.Model.Info.InputModalities = []string{llm.ModalityText, llm.ModalityImage, llm.ModalityFile, llm.ModalityAudio, llm.ModalityVideo}
			req.Model.Model.Info.ToolCalling = true
			_, err = s.Run(t.Context(), agent.Call{Scope: "media", Key: "test", Request: req, Model: llm.New(upstream.Client(), nil), Tools: imageTool{ref}})
			if err != nil {
				t.Fatal(err)
			}
			session, err := s.Store().Resolve(t.Context(), "", "media", "test")
			if err != nil {
				t.Fatal(err)
			}
			entries, err := s.Store().Entries(t.Context(), session.ID, "", 0, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 4 {
				t.Fatal("unexpected media loop", len(entries), calls)
			}
			row := entries[3]
			content, err := s.Store().Content(t.Context(), row.RequestContentID)
			if err != nil {
				t.Fatal(err)
			}
			var snap agentmodel.RequestSnapshot
			if err := json.Unmarshal([]byte(content.Data), &snap); err != nil {
				t.Fatal(err)
			}
			if snap.InputEstimate.Media != 2000 || snap.InputEstimate.Total <= snap.InputEstimate.Media {
				t.Fatal("missing prepared media estimate", snap.InputEstimate)
			}
			if len(snap.Media) != 2 || snap.Media[1].Transport != transport || snap.Media[1].Ref.Media.URL != ref.Media.URL {
				t.Fatal("missing transmission metadata", snap.Media)
			}
			for _, part := range snap.Inputs {
				c, err := s.Store().Content(t.Context(), part.ContentID)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(c.Data, "aW1hZ2U=") {
					t.Fatal("binary data duplicated in trace")
				}
			}
		})
	}
}
