package llm

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestMagpieAndNewAPIPresetsAndRichDiscovery(t *testing.T) {
	t.Parallel()

	t.Run("presets include magpie and new-api", func(t *testing.T) {
		magpie, ok := PresetFor("magpie")
		if !ok {
			t.Fatal("magpie preset not found")
		}
		if magpie.Name != "magpie" || magpie.KeyRequired || len(magpie.BaseURLs) == 0 || magpie.BaseURLs[0] != "http://127.0.0.1:3425/v1" || magpie.ModelList != "openai" {
			t.Fatalf("unexpected magpie preset: %+v", magpie)
		}
		newAPI, ok := PresetFor("new-api")
		if !ok {
			t.Fatal("new-api preset not found")
		}
		if !newAPI.KeyRequired || newAPI.ModelList != "openai" || newAPI.Protocol != ProtocolCompletions {
			t.Fatalf("unexpected new-api preset: %+v", newAPI)
		}
	})

	t.Run("normalize baseURL strips endpoint suffixes and appends /v1 for bare host", func(t *testing.T) {
		cases := []struct {
			raw    string
			preset string
			want   string
		}{
			{"http://host:3000", "new-api", "http://host:3000/v1"},
			{"http://host:3000/", "new-api", "http://host:3000/v1"},
			{"http://host:3000/v1/chat/completions", "new-api", "http://host:3000/v1"},
			{"http://host:3000/chat/completions", "new-api", "http://host:3000/v1"},
			{"https://api.openai.com/v1/responses", "openai", "https://api.openai.com/v1"},
			{"https://api.anthropic.com/v1/messages", "anthropic", "https://api.anthropic.com/v1"},
			{"http://127.0.0.1:3425", "magpie", "http://127.0.0.1:3425/v1"},
			{"127.0.0.1:3425", "magpie", "http://127.0.0.1:3425/v1"},
			{"localhost:3425", "magpie", "http://localhost:3425/v1"},
			{"[::1]:3425", "magpie", "http://[::1]:3425/v1"},
			{"localhost.evil.com/v1", "new-api", "https://localhost.evil.com/v1"},
			{"localhost.evil.com:8443/v1", "new-api", "https://localhost.evil.com:8443/v1"},
			{"127.0.0.1.evil.com/v1", "new-api", "https://127.0.0.1.evil.com/v1"},
			{"relay.example.com/v1/chat/completions", "new-api", "https://relay.example.com/v1"},
		}
		for _, tc := range cases {
			if got := NormalizeBaseURL(tc.raw, tc.preset); got != tc.want {
				t.Errorf("NormalizeBaseURL(%q, %q) = %q, want %q", tc.raw, tc.preset, got, tc.want)
			}
		}
	})

	t.Run("discover filters non-chat models and parses magpie rich metadata", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[
				{"id":"acme-chat-1","name":"Acme Chat 1","kind":"llm","context_window":200000,"max_output_tokens":16384,"reasoning":true,"modalities":{"input":["text","image"]},"tool_call":true},
				{"id":"acme-img-1","kind":"image"},
				{"id":"acme-vid-1","kind":"video"},
				{"id":"acme-aud-1","kind":"audio"},
				{"id":"acme-emb-1","kind":"embedding"},
				{"id":"text-embedding-3-small"},
				{"id":"bge-reranker-v2-m3"},
				{"id":"whisper-1"},
				{"id":"tts-1-hd"},
				{"id":"dall-e-3"},
				{"id":"gpt-image-1"},
				{"id":"flux-pro-1.1"},
				{"id":"sora-2"},
				{"id":"veo-3"},
				{"id":"omni-moderation-latest"}
			]}`)
		}))
		defer server.Close()

		preset, ok := PresetFor("magpie")
		if !ok {
			t.Fatal("magpie preset missing")
		}
		models, err := New(server.Client(), nil).Discover(t.Context(), preset, server.URL+"/v1/chat/completions", "")
		if err != nil {
			t.Fatalf("Discover failed: %v", err)
		}
		if len(models) != 1 {
			t.Fatalf("expected only 1 chat model after filtering non-chat models, got %d: %+v", len(models), models)
		}
		m := models[0]
		if m.ID != "acme-chat-1" || m.Name != "Acme Chat 1" || m.ContextWindow != 200000 || m.MaxOutputTokens != 16384 {
			t.Fatalf("unexpected model dimensions: %+v", m)
		}
		if m.Thinking == nil || !*m.Thinking {
			t.Fatalf("expected Thinking=true, got %v", m.Thinking)
		}
		if m.ToolCalling == nil || !*m.ToolCalling {
			t.Fatalf("expected ToolCalling=true, got %v", m.ToolCalling)
		}
		if m.InputModalities == nil || !slices.Equal(*m.InputModalities, []string{"text", "image"}) {
			t.Fatalf("expected InputModalities=[text image], got %v", m.InputModalities)
		}
	})

	t.Run("discover preserves chat models containing image/embed/tts/audio/video fragments while filtering known non-chat models", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[
				{"id":"vendor/image-chat","kind":"llm"},
				{"id":"vendor/embed-chat","kind":"llm"},
				{"id":"vendor/tts-chat","kind":"llm"},
				{"id":"vendor/audio-chat","kind":"llm"},
				{"id":"vendor/video-chat","kind":"llm"},
				{"id":"vendor/image-chat-plain"},
				{"id":"vendor/embed-chat-plain"},
				{"id":"vendor/tts-chat-plain"},
				{"id":"flux-chat"},
				{"id":"gpt-4o-audio-preview"},
				{"id":"text-embedding-3-small"},
				{"id":"mistral-embed"},
				{"id":"nomic-embed-text"},
				{"id":"bge-reranker-v2-m3"},
				{"id":"whisper-1"},
				{"id":"tts-1-hd"},
				{"id":"gpt-4o-mini-tts"},
				{"id":"dall-e-3"},
				{"id":"gpt-image-1"},
				{"id":"flux-pro-1.1"},
				{"id":"sora-2"},
				{"id":"veo-3"},
				{"id":"omni-moderation-latest"},
				{"id":"vendor/nonchat-declared","kind":"image"}
			]}`)
		}))
		defer server.Close()

		preset, _ := PresetFor("magpie")
		models, err := New(server.Client(), nil).Discover(t.Context(), preset, server.URL+"/v1", "")
		if err != nil {
			t.Fatalf("Discover failed: %v", err)
		}
		gotIDs := make([]string, 0, len(models))
		for _, m := range models {
			gotIDs = append(gotIDs, m.ID)
		}
		wantIDs := []string{
			"flux-chat",
			"gpt-4o-audio-preview",
			"vendor/audio-chat",
			"vendor/embed-chat",
			"vendor/embed-chat-plain",
			"vendor/image-chat",
			"vendor/image-chat-plain",
			"vendor/tts-chat",
			"vendor/tts-chat-plain",
			"vendor/video-chat",
		}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("filtered chat models = %v, want %v", gotIDs, wantIDs)
		}

		explicitServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"gpt-image-1","kind":"llm"}]}`)
		}))
		defer explicitServer.Close()
		explicitModels, err := New(explicitServer.Client(), nil).Discover(t.Context(), preset, explicitServer.URL+"/v1", "")
		if err != nil {
			t.Fatalf("Discover explicit kind=llm failed: %v", err)
		}
		if len(explicitModels) != 1 || explicitModels[0].ID != "gpt-image-1" {
			t.Fatalf("explicit kind=llm model not preserved: %+v", explicitModels)
		}
	})

	t.Run("discover parses openrouter rich metadata", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{
				"id":"openai/gpt-6.2-sol",
				"name":"OpenAI: GPT-6.2 Sol",
				"context_length":131072,
				"top_provider":{"max_completion_tokens":32768},
				"architecture":{"input_modalities":["text","image","file"],"output_modalities":["text"]},
				"supported_parameters":["reasoning","tools"]
			},{
				"id":"deepseek/deepseek-r1",
				"name":"DeepSeek: R1",
				"context_length":64000,
				"supported_parameters":["reasoning","tools"]
			}]}`)
		}))
		defer server.Close()

		preset, _ := PresetFor("openrouter")
		models, err := New(server.Client(), nil).Discover(t.Context(), preset, server.URL+"/v1", "sk-or")
		if err != nil {
			t.Fatalf("Discover openrouter failed: %v", err)
		}
		if len(models) != 2 {
			t.Fatalf("expected 2 models, got %d", len(models))
		}
		if models[0].ID != "deepseek/deepseek-r1" || models[0].Name != "DeepSeek R1" {
			t.Fatalf("expected cleaned DeepSeek R1 name, got %+v", models[0])
		}
		m := models[1]
		if m.ID != "openai/gpt-6.2-sol" || m.Name != "GPT-6.2 Sol" {
			t.Fatalf("expected cleaned GPT-6.2 Sol name, got %+v", m)
		}
		if m.ContextWindow != 131072 || m.MaxOutputTokens != 32768 {
			t.Fatalf("unexpected context/maxOut: %+v", m)
		}
		if m.Thinking == nil || !*m.Thinking || m.ToolCalling == nil || !*m.ToolCalling {
			t.Fatalf("expected thinking=true toolCalling=true, got %+v", m)
		}
		if m.InputModalities == nil || !slices.Equal(*m.InputModalities, []string{"text", "image", "file"}) {
			t.Fatalf("unexpected inputModalities: %v", m.InputModalities)
		}
	})

	t.Run("discover parses gemini outputTokenLimit and thinking", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"models":[{
				"name":"models/gemini-custom-pro",
				"displayName":"Gemini Custom Pro",
				"inputTokenLimit":1048576,
				"outputTokenLimit":65536,
				"thinking":true,
				"supportedGenerationMethods":["generateContent"]
			}]}`)
		}))
		defer server.Close()

		preset, _ := PresetFor("gemini")
		models, err := New(server.Client(), nil).Discover(t.Context(), preset, server.URL+"/v1beta", "gem-key")
		if err != nil {
			t.Fatalf("Discover gemini failed: %v", err)
		}
		if len(models) != 1 || models[0].ContextWindow != 1048576 || models[0].MaxOutputTokens != 65536 || models[0].Thinking == nil || !*models[0].Thinking {
			t.Fatalf("unexpected gemini metadata: %+v", models)
		}
	})

	t.Run("enhanced catalog match handles underscores, dates, tags, and bedrock prefixes", func(t *testing.T) {
		for upstream, want := range map[string]string{
			"claude_sonnet_4_5":                            "claude-sonnet-4.5",
			"claude-sonnet-4-5-2025-09-29":                 "claude-sonnet-4.5",
			"claude-sonnet-4.5@20250929":                   "claude-sonnet-4.5",
			"us.anthropic.claude-sonnet-4-5-20250929-v1:0": "claude-sonnet-4.5",
			"deepseek/deepseek-r1:free":                    "deepseek-r1",
			"gemini-2.5-pro-preview-05-06":                 "gemini-2.5-pro-preview",
		} {
			info, ok := CatalogMatch(upstream)
			if !ok || info.ID != want {
				t.Errorf("CatalogMatch(%q) = (%q, %v), want %q", upstream, info.ID, ok, want)
			}
		}
	})
}

func TestAutoDiscoverAndLocalMagpie(t *testing.T) {
	t.Parallel()

	t.Run("auto detects magpie via /v1 handshake", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1":
				fmt.Fprint(w, `{"name":"magpie","version":"1.0.0"}`)
			case "/v1/models":
				fmt.Fprint(w, `{"data":[{"id":"magpie-chat","kind":"llm","context_window":256000},{"id":"magpie-img","kind":"image"}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		got, err := New(server.Client(), nil).AutoDiscover(t.Context(), server.URL, "")
		if err != nil {
			t.Fatalf("AutoDiscover magpie failed: %v", err)
		}
		if got.DetectedPreset != "magpie" || got.DetectedBaseURL != server.URL+"/v1" {
			t.Fatalf("detected = (%q, %q), want (magpie, %s/v1)", got.DetectedPreset, got.DetectedBaseURL, server.URL)
		}
		if len(got.Models) != 1 || got.Models[0].ID != "magpie-chat" {
			t.Fatalf("unexpected models: %+v", got.Models)
		}
	})

	t.Run("auto detects new-api with bare host and mistakenly pasted chat/completions path", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer sk-newapi" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-New-Api-Version", "0.6.1")
			fmt.Fprint(w, `{"data":[{"id":"gpt-4o"},{"id":"text-embedding-3-small"}]}`)
		}))
		defer server.Close()

		for _, inputURL := range []string{server.URL, server.URL + "/v1/chat/completions"} {
			got, err := New(server.Client(), nil).AutoDiscover(t.Context(), inputURL, "sk-newapi")
			if err != nil {
				t.Fatalf("AutoDiscover(%q) failed: %v", inputURL, err)
			}
			if got.DetectedPreset != "new-api" || got.DetectedBaseURL != server.URL+"/v1" {
				t.Fatalf("AutoDiscover(%q) detected = (%q, %q), want (new-api, %s/v1)", inputURL, got.DetectedPreset, got.DetectedBaseURL, server.URL)
			}
			if len(got.Models) != 1 || got.Models[0].ID != "gpt-4o" {
				t.Fatalf("unexpected models: %+v", got.Models)
			}
		}
	})

	t.Run("auto detects openrouter by payload metadata shape", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"anthropic/claude-sonnet-4.5","context_length":200000,"top_provider":{"max_completion_tokens":16384},"architecture":{"input_modalities":["text","image"]},"supported_parameters":["reasoning","tools"]}]}`)
		}))
		defer server.Close()

		got, err := New(server.Client(), nil).AutoDiscover(t.Context(), server.URL, "sk-or")
		if err != nil {
			t.Fatalf("AutoDiscover openrouter failed: %v", err)
		}
		if got.DetectedPreset != "openrouter" || got.DetectedBaseURL != server.URL+"/v1" {
			t.Fatalf("detected = (%q, %q), want (openrouter, %s/v1)", got.DetectedPreset, got.DetectedBaseURL, server.URL)
		}
	})

	t.Run("auto detects anthropic protocol", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("x-api-key") != "sk-ant" || r.Header.Get("anthropic-version") != "2023-06-01" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"claude-sonnet-4-5-20250929","display_name":"Claude Sonnet 4.5"}]}`)
		}))
		defer server.Close()

		got, err := New(server.Client(), nil).AutoDiscover(t.Context(), server.URL+"/v1/messages", "sk-ant")
		if err != nil {
			t.Fatalf("AutoDiscover anthropic failed: %v", err)
		}
		if got.DetectedPreset != "anthropic" || got.DetectedBaseURL != server.URL+"/v1" {
			t.Fatalf("detected = (%q, %q), want (anthropic, %s/v1)", got.DetectedPreset, got.DetectedBaseURL, server.URL)
		}
	})

	t.Run("auto detects gemini protocol", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1beta/models" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("x-goog-api-key") != "sk-gem" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"models":[{"name":"models/gemini-2.5-pro","inputTokenLimit":1048576,"outputTokenLimit":65536,"supportedGenerationMethods":["generateContent"]}]}`)
		}))
		defer server.Close()

		got, err := New(server.Client(), nil).AutoDiscover(t.Context(), server.URL, "sk-gem")
		if err != nil {
			t.Fatalf("AutoDiscover gemini failed: %v", err)
		}
		if got.DetectedPreset != "gemini" || got.DetectedBaseURL != server.URL+"/v1beta" {
			t.Fatalf("detected = (%q, %q), want (gemini, %s/v1beta)", got.DetectedPreset, got.DetectedBaseURL, server.URL)
		}
	})

	t.Run("auto detects generic custom-completions", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"my-chat-model"}]}`)
		}))
		defer server.Close()

		got, err := New(server.Client(), nil).AutoDiscover(t.Context(), server.URL, "sk-generic")
		if err != nil {
			t.Fatalf("AutoDiscover generic failed: %v", err)
		}
		if got.DetectedPreset != "custom-completions" || got.DetectedBaseURL != server.URL+"/v1" {
			t.Fatalf("detected = (%q, %q), want (custom-completions, %s/v1)", got.DetectedPreset, got.DetectedBaseURL, server.URL)
		}
	})

	t.Run("DiscoverLocalMagpie succeeds without credentials and errors clearly when unreachable", func(t *testing.T) {
		var sawAuth string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sawAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1":
				fmt.Fprint(w, `{"name":"magpie"}`)
			case "/v1/models":
				fmt.Fprint(w, `{"data":[{"id":"local-llm","kind":"llm","context_window":128000}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		client := New(server.Client(), nil)
		client.SetLocalMagpieURL(server.URL + "/v1")

		got, err := client.DiscoverLocalMagpie(t.Context())
		if err != nil {
			t.Fatalf("DiscoverLocalMagpie failed: %v", err)
		}
		if sawAuth != "" {
			t.Fatalf("local magpie must not send Authorization header, got %q", sawAuth)
		}
		if got.DetectedPreset != "magpie" || got.DetectedBaseURL != server.URL+"/v1" || len(got.Models) != 1 {
			t.Fatalf("unexpected local magpie result: %+v", got)
		}

		server.Close()
		_, err = client.DiscoverLocalMagpie(t.Context())
		if err == nil || !strings.Contains(err.Error(), "magpie") || strings.Contains(err.Error(), "Magpie") {
			t.Fatalf("expected lowercase magpie unreachable error, got: %v", err)
		}

		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		defer badSrv.Close()
		client.SetLocalMagpieURL(badSrv.URL + "/v1")
		_, err = client.DiscoverLocalMagpie(t.Context())
		if err == nil || !strings.Contains(err.Error(), "magpie") || strings.Contains(err.Error(), "Magpie") {
			t.Fatalf("expected lowercase magpie invalid model list error, got: %v", err)
		}
	})
}
