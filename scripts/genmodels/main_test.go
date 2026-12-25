package main

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestFillFirstNonEmptyWins(t *testing.T) {
	t.Parallel()
	first := entry{id: "model", name: "First", maxOutput: 32, thinking: true}
	second := entry{id: "other", name: "Second", contextWindow: 128, maxOutput: 64, toolCalling: true, structured: true, inputModalities: []string{"text", "image"}}
	third := entry{name: "Third", contextWindow: 256, maxOutput: 128, inputModalities: []string{"audio"}}
	want := entry{id: "model", name: "First", contextWindow: 128, maxOutput: 32, thinking: true, inputModalities: []string{"text", "image"}}
	if got := fill(fill(first, second), third); !reflect.DeepEqual(got, want) {
		t.Fatalf("fill = %+v, want %+v", got, want)
	}
	if got := fill(entry{id: "empty"}, second); !reflect.DeepEqual(got, entry{id: "empty", name: "Second", contextWindow: 128, maxOutput: 64, inputModalities: []string{"text", "image"}}) {
		t.Fatalf("fill empty fields = %+v", got)
	}
}

func TestParseOpenRouter(t *testing.T) {
	t.Parallel()
	data := []byte(`{"data":[
		{"id":"reseller/shared","context_length":999},
		{"id":"openai/shared:free","context_length":999},
		{"id":"shared","context_length":999},
		{"id":"openai/shared","name":"OpenAI: GPT-6.2 Sol","context_length":128,"top_provider":{"max_completion_tokens":32},"architecture":{"input_modalities":["text","image","file","audio","video"]},"supported_parameters":["structured_outputs","reasoning","tools"]},
		{"id":"anthropic/shared","name":"Duplicate","context_length":256},
		{"id":"anthropic/claude","name":"Anthropic: Claude Opus 5.5","context_length":64},
		{"id":"deepseek/json-only","name":"DeepSeek: R1","context_length":64,"supported_parameters":["response_format","include_reasoning"]},
		{"id":"google/output-only","name":"Google: Gemini 2.5 Pro","top_provider":{"max_completion_tokens":16}},
		{"id":"qwen/empty"},
		{"id":"qwen/empty","context_length":8},
		{"id":"meta-llama/meta","context_length":8},
		{"id":"mistralai/mistral","context_length":8},
		{"id":"x-ai/grok","context_length":8},
		{"id":"cohere/command","context_length":8},
		{"id":"typesafe/type","context_length":8}
	]}`)
	got, err := parseOpenRouter(data)
	if err != nil {
		t.Fatal(err)
	}
	want := []entry{
		{id: "shared", name: "GPT-6.2 Sol", contextWindow: 128, maxOutput: 32, thinking: true, toolCalling: true, structured: true, inputModalities: []string{"text", "image", "file", "audio", "video"}},
		{id: "claude", name: "Claude Opus 5.5", contextWindow: 64},
		{id: "json-only", name: "DeepSeek R1", contextWindow: 64, thinking: true},
		{id: "output-only", name: "Gemini 2.5 Pro", maxOutput: 16},
		{id: "empty", contextWindow: 8},
		{id: "meta", contextWindow: 8},
		{id: "mistral", contextWindow: 8},
		{id: "grok", contextWindow: 8},
		{id: "command", contextWindow: 8},
		{id: "type", contextWindow: 8},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseOpenRouter = %+v, want %+v", got, want)
	}
	if _, err := parseOpenRouter([]byte(`{"data":`)); err == nil {
		t.Fatal("malformed JSON must fail")
	}
}

func TestBuildCatalogModelsDevOffline(t *testing.T) {
	t.Parallel()

	orJSON := `{
		"data": [
			{
				"id": "anthropic/claude-opus-5.5",
				"name": "Anthropic: Claude Opus 5.5",
				"context_length": 1000000,
				"top_provider": {"max_completion_tokens": 128000},
				"architecture": {"input_modalities": ["text", "image", "file"]},
				"supported_parameters": ["reasoning", "tools", "structured_outputs"]
			},
			{
				"id": "openai/gpt-4.1",
				"name": "OpenAI: GPT-4.1",
				"context_length": 1047576,
				"top_provider": {"max_completion_tokens": 32768},
				"architecture": {"input_modalities": ["text", "image", "file"]},
				"supported_parameters": ["tools", "structured_outputs"]
			}
		]
	}`
	mdJSON := `{
		"anthropic": {
			"models": {
				"claude-opus-5-5": {
					"id": "claude-opus-5-5",
					"name": "Claude Opus 5.5",
					"reasoning": true,
					"reasoning_options": [{"type": "effort", "values": ["ultra", "max", "extra_high", "high", "medium", "low"]}],
					"tool_call": true,
					"structured_output": true,
					"limit": {"context": 1000000, "output": 128000},
					"modalities": {"input": ["text", "image", "pdf"], "output": ["text"]},
					"experimental": {"modes": {"fast": {"provider": {"body": {"speed": "fast"}}}}}
				},
				"claude-haiku-4-5": {
					"id": "claude-haiku-4-5",
					"name": "Claude Haiku 4.5",
					"reasoning": true,
					"reasoning_options": [{"type": "toggle"}, {"type": "budget_tokens"}],
					"tool_call": true,
					"structured_output": true,
					"limit": {"context": 200000, "output": 64000},
					"modalities": {"input": ["text", "image", "pdf"], "output": ["text"]}
				},
				"claude-haiku-4-5-20251001": {
					"id": "claude-haiku-4-5-20251001",
					"name": "Claude Haiku 4.5 Dated",
					"reasoning": true,
					"reasoning_options": [{"type": "toggle"}],
					"limit": {"context": 200000, "output": 64000},
					"modalities": {"input": ["text"], "output": ["text"]}
				}
			}
		},
		"openai": {
			"models": {
				"gpt-4.1": {
					"id": "gpt-4.1",
					"name": "GPT-4.1",
					"reasoning": false,
					"limit": {"context": 1047576, "output": 32768},
					"modalities": {"input": ["text", "image", "pdf"], "output": ["text"]},
					"experimental": {"modes": {"fast": {"provider": {"body": {"service_tier": "priority"}}}}}
				},
				"text-embedding-3-small": {
					"id": "text-embedding-3-small",
					"type": "embedding",
					"name": "Embedding",
					"limit": {"context": 8191, "output": 1536}
				}
			}
		},
		"reseller": {
			"models": {
				"ignored-model": {
					"id": "ignored-model",
					"name": "Ignored",
					"limit": {"context": 128000, "output": 8192}
				}
			}
		}
	}`

	dir := t.TempDir()
	orPath := filepath.Join(dir, "openrouter.json")
	if err := os.WriteFile(orPath, []byte(orJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write([]byte(mdJSON)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	mdPath := filepath.Join(dir, "modelsdev.json.gz")
	if err := os.WriteFile(mdPath, gzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	merged, stats, err := buildCatalog(map[string]string{
		"openrouter": orPath,
		"models.dev": mdPath,
	})
	if err != nil {
		t.Fatalf("buildCatalog: %v", err)
	}
	if stats.enrichedByModelsDev != 2 {
		t.Fatalf("enrichedByModelsDev = %d, want 2", stats.enrichedByModelsDev)
	}

	byID := map[string]entry{}
	for _, e := range merged {
		byID[e.id] = e
	}
	if len(byID) != 3 {
		t.Fatalf("merged models = %d (%v), want 3 (no duplicate claude-opus-5-5, no dated snapshot, no embedding, no reseller)", len(byID), byID)
	}
	opus := byID["claude-opus-5.5"]
	wantOpusLevels := []string{"low", "medium", "high", "xhigh", "max"}
	if !slices.Equal(opus.reasoningLevels, wantOpusLevels) || !opus.fast {
		t.Fatalf("claude-opus-5.5 = levels:%v fast:%v, want %v true", opus.reasoningLevels, opus.fast, wantOpusLevels)
	}
	haiku := byID["claude-haiku-4.5"]
	wantHaikuLevels := []string{"off", "low", "medium", "high"}
	if !slices.Equal(haiku.reasoningLevels, wantHaikuLevels) || haiku.fast || !slices.Contains(haiku.inputModalities, "file") {
		t.Fatalf("claude-haiku-4.5 = %+v, want toggle levels %v and pdf->file modality", haiku, wantHaikuLevels)
	}
	gpt41 := byID["gpt-4.1"]
	if len(gpt41.reasoningLevels) != 0 || !gpt41.fast {
		t.Fatalf("gpt-4.1 = levels:%v fast:%v, want empty true", gpt41.reasoningLevels, gpt41.fast)
	}
}

func TestBuildCatalogPreservesSourceZeroDatedModels(t *testing.T) {
	t.Parallel()

	orJSON := `{
		"data": [
			{
				"id": "openai/gpt-4o",
				"name": "OpenAI: GPT-4o",
				"context_length": 128000,
				"top_provider": {"max_completion_tokens": 16384},
				"architecture": {"input_modalities": ["text", "image", "file"]},
				"supported_parameters": ["tools", "structured_outputs"]
			},
			{
				"id": "openai/gpt-4o-2024-05-13",
				"name": "OpenAI: GPT-4o (2024-05-13)",
				"context_length": 128000,
				"top_provider": {"max_completion_tokens": 4096},
				"architecture": {"input_modalities": ["text", "image", "file"]},
				"supported_parameters": ["tools", "structured_outputs"]
			},
			{
				"id": "anthropic/claude-opus-5.5",
				"name": "Anthropic: Claude Opus 5.5",
				"context_length": 1000000,
				"top_provider": {"max_completion_tokens": 128000},
				"architecture": {"input_modalities": ["text", "image", "file"]},
				"supported_parameters": ["reasoning", "tools", "structured_outputs"]
			}
		]
	}`
	mdJSON := `{
		"openai": {
			"models": {
				"gpt-4o": {
					"id": "gpt-4o",
					"name": "GPT-4o",
					"reasoning": false,
					"limit": {"context": 128000, "output": 16384},
					"modalities": {"input": ["text", "image"], "output": ["text"]},
					"experimental": {"modes": {"fast": {"provider": {"body": {"service_tier": "priority"}}}}}
				}
			}
		},
		"anthropic": {
			"models": {
				"claude-opus-5-5": {
					"id": "claude-opus-5-5",
					"name": "Claude Opus 5.5",
					"reasoning": true,
					"reasoning_options": [{"type": "effort", "values": ["low", "medium", "high", "xhigh", "max"]}],
					"limit": {"context": 1000000, "output": 128000},
					"modalities": {"input": ["text", "image", "pdf"], "output": ["text"]},
					"experimental": {"modes": {"fast": {"provider": {"body": {"speed": "fast"}}}}}
				}
			}
		}
	}`

	dir := t.TempDir()
	orPath := filepath.Join(dir, "openrouter.json")
	mdPath := filepath.Join(dir, "modelsdev.json")
	if err := os.WriteFile(orPath, []byte(orJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mdPath, []byte(mdJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	merged, _, err := buildCatalog(map[string]string{
		"openrouter": orPath,
		"models.dev": mdPath,
	})
	if err != nil {
		t.Fatalf("buildCatalog: %v", err)
	}

	byID := map[string]entry{}
	for _, e := range merged {
		byID[e.id] = e
	}
	if len(byID) != 3 {
		t.Fatalf("merged models = %d (%v), want 3 (gpt-4o, gpt-4o-2024-05-13, claude-opus-5.5)", len(byID), byID)
	}
	if got := byID["gpt-4o"]; got.maxOutput != 16384 || !got.fast {
		t.Fatalf("gpt-4o = maxOutput:%d fast:%v, want 16384 true", got.maxOutput, got.fast)
	}
	dated, ok := byID["gpt-4o-2024-05-13"]
	if !ok {
		t.Fatal("gpt-4o-2024-05-13 was dropped from source 0")
	}
	if dated.maxOutput != 4096 || dated.contextWindow != 128000 {
		t.Fatalf("gpt-4o-2024-05-13 = context:%d maxOutput:%d, want 128000 4096", dated.contextWindow, dated.maxOutput)
	}
	if _, dup := byID["claude-opus-5-5"]; dup {
		t.Fatal("claude-opus-5-5 duplicated instead of aligning to claude-opus-5.5")
	}
	opus := byID["claude-opus-5.5"]
	if !slices.Equal(opus.reasoningLevels, []string{"low", "medium", "high", "xhigh", "max"}) || !opus.fast {
		t.Fatalf("claude-opus-5.5 = levels:%v fast:%v, want [low medium high xhigh max] true", opus.reasoningLevels, opus.fast)
	}
}
