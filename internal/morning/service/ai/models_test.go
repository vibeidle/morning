package ai

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestModelResources verifies real persistence, validation without consuming routing state, capability filtering, and frozen snapshots.
func TestModelResources(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		registry, err := tool.NewRegistry(tool.Builtins(&tool.HTTP{}))
		if err != nil {
			t.Fatal(err)
		}
		var requests atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if r.URL.Path != "/responses" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-private-value" {
				t.Error("incorrect protocol or credentials")
			}
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			if !strings.Contains(string(raw), `"model":"vendor/model"`) || strings.Contains(string(raw), "max_output_tokens") {
				t.Error("incorrect upstream mapping or output cap", string(raw))
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"probe","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}]}`)
		}))
		defer upstream.Close()
		var s *Service
		client := llm.New(nil, func(ctx context.Context, m llm.ResolvedModel) (string, error) { return s.ProviderKey(ctx, m) })
		s = New(store, setting.New(store), registry, client)
		key := "test-private-value"
		unknown := []llm.ModelConfig{{ID: "logical", ForwardID: "vendor/model"}}
		for _, p := range []struct {
			id     string
			weight int64
			models []llm.ModelConfig
		}{
			{"a", 1, unknown},
			{"b", 3, []llm.ModelConfig{{ID: "logical", ForwardID: "vendor/model", ContextWindow: 8192, ToolCalling: new(false)}}},
		} {
			if _, err := s.CreateProvider(ctx, p.id, model.ProviderInput{Preset: "openai", BaseURL: upstream.URL, APIKey: &key, Weight: p.weight, Models: p.models}); err != nil {
				t.Fatal(err)
			}
		}
		if m, err := s.SelectModel(ctx, "a/logical", llm.Requirements{Kind: "llm", Tools: true}); err != nil || m.Info.ContextWindow != 128000 || !m.Info.ToolCalling || !slices.Contains(m.Info.Assumed, "contextWindow") || !slices.Contains(m.Info.Assumed, "toolCalling") || m.Info.Accepts(llm.ModalityImage) {
			t.Fatal("unknown model defaults not applied", m.Info, err)
		}
		if m, err := s.SelectModel(ctx, "b/logical", llm.Requirements{Kind: "llm"}); err != nil || m.Info.Kind != "llm" || m.SchemaMode != "native" {
			t.Fatal("unknown model without kind not treated as llm", m.SchemaMode, err)
		}
		declared := func(window int64, tools bool) *[]llm.ModelConfig {
			return &[]llm.ModelConfig{{ID: "logical", ForwardID: "vendor/model", Kind: "llm", ContextWindow: window, ToolCalling: new(tools)}}
		}
		if _, err := s.UpdateProvider(ctx, "a", model.ProviderUpdate{Models: declared(262144, true)}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateProvider(ctx, "b", model.ProviderUpdate{Models: &[]llm.ModelConfig{{ID: "logical", ForwardID: "vendor/model", Kind: "llm", ContextWindow: 8192, ToolCalling: new(false)}}}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetDefaultModel(ctx, "logical"); err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		for range 40 {
			cfg, err := s.Models(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if err := cfg.Validate(); err != nil {
					t.Fatal(err)
				}
				if _, err := s.AvailableModels(ctx); err != nil {
					t.Fatal(err)
				}
			}
			selected, err := s.SelectModel(ctx, "", llm.Requirements{Kind: "llm"})
			if err != nil {
				t.Fatal(err)
			}
			counts[selected.ProviderID]++
		}
		if counts["a"] != 10 || counts["b"] != 30 {
			t.Fatal("weighted selection or validation changed sequence", counts)
		}
		frozen, err := s.SelectModel(ctx, "logical", llm.Requirements{Kind: "llm", Tools: true})
		if err != nil || frozen.ProviderID != "a" || frozen.Info.ContextWindow != 262144 {
			t.Fatal("capability filter failed", frozen, err)
		}
		if _, err := s.UpdateProvider(ctx, "a", model.ProviderUpdate{Models: declared(524288, true)}); err != nil {
			t.Fatal(err)
		}
		fresh, err := s.SelectModel(ctx, "a/logical", llm.Requirements{})
		if err != nil || fresh.Info.ContextWindow != 524288 || frozen.Info.ContextWindow != 262144 {
			t.Fatal("snapshot changed", err)
		}
		limited, err := s.SelectModel(ctx, "b/logical", llm.Requirements{})
		if err != nil || limited.Info.ContextWindow != 8192 || limited.Info.ToolCalling {
			t.Fatal("provider capability lost", limited, err)
		}
		raw, err := json.Marshal(frozen)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "test-private-value") {
			t.Fatal("secret in snapshot")
		}
		if requests.Load() != 0 {
			t.Fatal("resource reads or validation called upstream")
		}
		probe, err := s.CheckModel(ctx, "logical", "a")
		if err != nil || !probe.Success || probe.ProviderID != "a" {
			t.Fatal("probe failed", probe, err)
		}
		if _, err := s.UpdateProvider(ctx, "a", model.ProviderUpdate{Weight: new(int64(0))}); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			m, err := s.SelectModel(ctx, "logical", llm.Requirements{})
			if err != nil || m.ProviderID != "b" {
				t.Fatal("zero weight selected", err)
			}
		}
		if _, err := s.SelectModel(ctx, "a/logical", llm.Requirements{}); err != nil {
			t.Fatal("zero weight cannot be pinned", err)
		}
		if _, err := s.UpdateProvider(ctx, "a", model.ProviderUpdate{Disabled: new(true)}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SelectModel(ctx, "a/logical", llm.Requirements{}); err == nil {
			t.Fatal("disabled provider selected")
		}
		probe, err = s.CheckModel(ctx, "logical", "a")
		if err != nil || !probe.Success {
			t.Fatal("disabled explicit diagnostic failed", probe, err)
		}
		if err := s.DeleteProvider(ctx, "b"); err != nil {
			t.Fatalf("deleting last default candidate should succeed and clear default: %v", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != "" {
			t.Fatalf("DefaultModel after deleting last candidate = (%q, %v), want empty", got, err)
		}
		if _, err := s.CreateProvider(ctx, "b", model.ProviderInput{Preset: "openai", BaseURL: upstream.URL, APIKey: &key, Weight: 3, Models: []llm.ModelConfig{{ID: "logical", ForwardID: "vendor/model", Kind: "llm", ContextWindow: 8192, ToolCalling: new(false)}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateProvider(ctx, "a", model.ProviderUpdate{Disabled: new(false), Weight: new(int64(1))}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				if _, err := s.SelectModel(ctx, "logical", llm.Requirements{}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		reopened := New(store, setting.New(store), registry, client)
		info, err := reopened.Model(ctx, "logical")
		if err != nil || len(info.Providers) != 2 || info.Providers[0].Info.ContextWindow != 524288 {
			t.Fatal("model resources not persisted", info, err)
		}
		if err := s.SetDefaultModel(ctx, ""); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteProvider(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteProvider(ctx, "b"); err != nil {
			t.Fatal(err)
		}
	})
}

// TestProviderKeys verifies plaintext storage with masked output, preservation when omitted, clearing with an empty string, and rejection when a preset requires a missing key.
func TestProviderKeys(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		var sinkRequests atomic.Int32
		var leakedAuth atomic.Value
		sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sinkRequests.Add(1)
			for _, hdr := range []string{"Authorization", "X-Api-Key", "x-goog-api-key"} {
				if v := r.Header.Get(hdr); v != "" {
					leakedAuth.Store(hdr + "=" + v)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":[{"id":"gpt-4o"}]}`)
		}))
		defer sink.Close()

		s := New(store, setting.New(store), nil, llm.New(sink.Client(), nil))
		key := "sk-abcdefghijklmnop1234"
		models := []llm.ModelConfig{{ID: "gpt-6-astra", Kind: "llm", ContextWindow: 8192}}
		row, err := s.CreateProvider(ctx, "openai", model.ProviderInput{Preset: "openai", APIKey: &key, Weight: 1, Models: models})
		if err != nil || row.BaseURL != "https://api.openai.com/v1" || row.Protocol != "openai-responses" || row.Name != "OpenAI" {
			t.Fatal("preset defaults not applied", row, err)
		}
		if got := model.MaskKey(row.APIKey); got != "sk-a***************1234" {
			t.Fatal("mask", got)
		}
		if model.MaskKey("abcdefghijkl") != "************" || model.MaskKey("") != "" {
			t.Fatal("short keys must be fully masked")
		}
		if row, err = s.UpdateProvider(ctx, "openai", model.ProviderUpdate{Name: new("Main")}); err != nil || row.APIKey != key {
			t.Fatal("omitted key not retained", err)
		}
		resolved, err := s.SelectModel(ctx, "openai/gpt-6-astra", llm.Requirements{})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := s.ProviderKey(ctx, resolved); got != key {
			t.Fatal("key resolver", got)
		}
		if _, err := s.UpdateProvider(ctx, "openai", model.ProviderUpdate{BaseURL: new(sink.URL + "/v1")}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("saved key reused for a new baseURL: got err=%v, want ErrInvalidArgument", err)
		}
		for _, tc := range []struct {
			name string
			in   model.DiscoveryInput
		}{
			{name: "different baseURL", in: model.DiscoveryInput{ProviderID: "openai", BaseURL: sink.URL + "/v1"}},
			{name: "different preset", in: model.DiscoveryInput{ProviderID: "openai", Preset: "custom-completions"}},
			{name: "preset auto with different baseURL", in: model.DiscoveryInput{ProviderID: "openai", Preset: "auto", BaseURL: sink.URL + "/v1"}},
		} {
			if _, err := s.DiscoverModels(ctx, tc.in); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("discovery %s: got err=%v, want ErrInvalidArgument", tc.name, err)
			}
		}
		if sinkRequests.Load() != 0 || leakedAuth.Load() != nil {
			t.Fatalf("saved key guard bypassed: sinkRequests=%d leakedAuth=%v", sinkRequests.Load(), leakedAuth.Load())
		}
		other := "sk-zyxwvutsrqponmlk9876"
		if _, err := s.UpdateProvider(ctx, "openai", model.ProviderUpdate{BaseURL: new("https://other.example/v1"), APIKey: &other}); err != nil {
			t.Fatal("baseURL change with a new key rejected", err)
		}
		if _, err := s.ProviderKey(ctx, resolved); err == nil {
			t.Fatal("stale snapshot received the new key")
		}
		if _, err := s.UpdateProvider(ctx, "openai", model.ProviderUpdate{BaseURL: new("https://api.openai.com/v1"), APIKey: &key}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetDefaultModel(ctx, "gpt-6-astra"); err != nil {
			t.Fatal(err)
		}
		if row, err = s.UpdateProvider(ctx, "openai", model.ProviderUpdate{APIKey: new("")}); err != nil || row.APIKey != "" {
			t.Fatalf("clearing a required key should succeed and clear default: row=%+v err=%v", row, err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != "" {
			t.Fatalf("DefaultModel after clearing required key = (%q, %v), want empty", got, err)
		}
		if _, err := s.SelectModel(ctx, "openai/gpt-6-astra", llm.Requirements{}); err == nil {
			t.Fatal("provider without required key executed")
		}
		if _, err := s.CreateProvider(ctx, "local", model.ProviderInput{Preset: "ollama", Weight: 1, Models: models}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SelectModel(ctx, "local/gpt-6-astra", llm.Requirements{}); err != nil {
			t.Fatal("keyless preset rejected", err)
		}
		if _, err := s.CreateProvider(ctx, "local", model.ProviderInput{Preset: "ollama"}); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("duplicate provider not rejected", err)
		}
		if _, err := s.CreateProvider(ctx, "bad", model.ProviderInput{Preset: "unknown"}); err == nil {
			t.Fatal("unknown preset accepted")
		}
	})
}

// TestImportProviders verifies startup imports by ID: create, overwrite connection fields, add missing models, and preserve UI edits; identical configuration causes no writes.
func TestImportProviders(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		s := New(store, setting.New(store), nil, llm.New(nil, nil))
		seed := ProviderSeed{ID: "router", Preset: "openrouter", APIKey: "sk-or-first-key-000000", Models: []string{"anthropic/claude-sonnet-4.5"}}
		if err := s.ImportProviders(ctx, []ProviderSeed{seed}); err != nil {
			t.Fatal(err)
		}
		row, err := s.Provider(ctx, "router")
		if err != nil || row.Source != "env" || row.BaseURL != "https://openrouter.ai/api/v1" {
			t.Fatal("import did not create provider", row, err)
		}
		p, _ := providerConfig(row)
		if len(p.Models) != 1 || p.Models[0].ID != "anthropic/claude-sonnet-4.5" || p.Models[0].ForwardID != "" || p.Compat.ThinkingFormat != "openrouter" {
			t.Fatal("imported model or compat", p)
		}
		resolved, err := s.SelectModel(ctx, "router/anthropic/claude-sonnet-4.5", llm.Requirements{})
		if err != nil || resolved.Info.ContextWindow == 0 || resolved.ForwardID != "anthropic/claude-sonnet-4.5" {
			t.Fatal("imported model not executable from catalog", err)
		}
		edited := append(p.Models, llm.ModelConfig{ID: "manual", Kind: "llm", ContextWindow: 4096})
		if _, err := s.UpdateProvider(ctx, "router", model.ProviderUpdate{Models: &edited, Weight: new(int64(5))}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateProvider(ctx, "router", model.ProviderUpdate{APIKey: new("other")}); err == nil {
			t.Fatal("environment-managed key edited")
		}
		before, _ := s.Provider(ctx, "router")
		if err := s.ImportProviders(ctx, []ProviderSeed{seed}); err != nil {
			t.Fatal(err)
		}
		after, _ := s.Provider(ctx, "router")
		if !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatal("unchanged import rewrote the provider")
		}
		seed.APIKey, seed.Models = "sk-or-rotated-key-11111", append(seed.Models, "google/gemini-2.5-pro")
		if err := s.ImportProviders(ctx, []ProviderSeed{seed}); err != nil {
			t.Fatal(err)
		}
		row, _ = s.Provider(ctx, "router")
		p, _ = providerConfig(row)
		if row.APIKey != seed.APIKey || row.Weight != 5 || len(p.Models) != 3 || p.Models[1].ID != "manual" {
			t.Fatal("rotation lost page edits or did not add models", row.APIKey, row.Weight, p.Models)
		}
		rows, _ := s.Providers(ctx)
		if len(rows) != 1 {
			t.Fatal("import duplicated provider", len(rows))
		}
		if err := s.ImportProviders(ctx, []ProviderSeed{seed, seed}); err == nil {
			t.Fatal("duplicate seed ids accepted")
		}
		snapshots := ProviderSeed{ID: "claude", Preset: "anthropic", APIKey: "sk-ant-first-key-000000", Models: []string{"claude-sonnet-4-5", "claude-sonnet-4-5-20250929"}}
		if err := s.ImportProviders(ctx, []ProviderSeed{seed, snapshots}); err != nil {
			t.Fatal("snapshot aliases collided", err)
		}
		row, _ = s.Provider(ctx, "claude")
		p, _ = providerConfig(row)
		if len(p.Models) != 2 || p.Models[0].ID != "claude-sonnet-4-5" || p.Models[0].ForwardID != "" || p.Models[1].ID != "claude-sonnet-4-5-20250929" || p.Models[1].ForwardID != "" {
			t.Fatal("snapshot alias", p.Models)
		}
		if resolved, err := s.SelectModel(ctx, "claude/claude-sonnet-4-5-20250929", llm.Requirements{}); err != nil || resolved.Info.ContextWindow == 0 {
			t.Fatal("snapshot alias not executable", err)
		}
		withNative := p.Models
		withNative[0].SchemaMode = "prompt"
		withNative[0].Parameters = []llm.ModelParameter{{Name: "top_k", Value: jsontext.Value(`5`)}}
		if _, err := s.UpdateProvider(ctx, "claude", model.ProviderUpdate{Models: &withNative}); err != nil {
			t.Fatal(err)
		}
		snapshots.Preset = "gemini"
		if err := s.ImportProviders(ctx, []ProviderSeed{seed, snapshots}); err != nil {
			t.Fatal("protocol change kept protocol-specific model settings", err)
		}
		if err := s.ImportProviders(ctx, []ProviderSeed{seed}); err != nil {
			t.Fatal(err)
		}
		if row, _ = s.Provider(ctx, "claude"); row.Source != "" {
			t.Fatal("removed environment provider still read-only", row.Source)
		}
		if err := s.ImportProviders(ctx, []ProviderSeed{{ID: "x", Preset: "nope"}}); err == nil {
			t.Fatal("unknown preset accepted")
		}
	})
}

// TestImportProvidersPreservesRenamedName verifies that ImportProviders uses seed.Name only when creating
// a new env provider (or when current.Name is empty), preserving user renames across restarts while still syncing BaseURL and APIKey.
func TestImportProvidersPreservesRenamedName(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		s := New(store, setting.New(store), nil, llm.New(nil, nil))
		seed := ProviderSeed{
			ID:      "env-relay",
			Preset:  "custom-completions",
			Name:    "Env Seed",
			BaseURL: "https://seed-1.example/v1",
			APIKey:  "sk-seed-first-000000",
			Models:  []string{"gpt-4o"},
		}
		if err := s.ImportProviders(ctx, []ProviderSeed{seed}); err != nil {
			t.Fatal(err)
		}
		row, err := s.Provider(ctx, "env-relay")
		if err != nil {
			t.Fatal(err)
		}
		if row.Name != "Env Seed" {
			t.Fatalf("initial import name = %q, want %q", row.Name, "Env Seed")
		}

		if _, err := s.UpdateProvider(ctx, "env-relay", model.ProviderUpdate{Name: new("My Custom Name")}); err != nil {
			t.Fatal(err)
		}
		before, err := s.Provider(ctx, "env-relay")
		if err != nil {
			t.Fatal(err)
		}
		if before.Name != "My Custom Name" {
			t.Fatalf("renamed name = %q, want %q", before.Name, "My Custom Name")
		}

		if err := s.ImportProviders(ctx, []ProviderSeed{seed}); err != nil {
			t.Fatal(err)
		}
		afterSame, err := s.Provider(ctx, "env-relay")
		if err != nil {
			t.Fatal(err)
		}
		if afterSame.Name != "My Custom Name" {
			t.Fatalf("re-import overwrote renamed env provider name: got %q, want %q", afterSame.Name, "My Custom Name")
		}
		if !afterSame.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatal("unchanged re-import rewrote renamed env provider")
		}

		seed.BaseURL = "https://seed-2.example/v1"
		seed.APIKey = "sk-seed-rotated-111111"
		if err := s.ImportProviders(ctx, []ProviderSeed{seed}); err != nil {
			t.Fatal(err)
		}
		afterSync, err := s.Provider(ctx, "env-relay")
		if err != nil {
			t.Fatal(err)
		}
		if afterSync.Name != "My Custom Name" {
			t.Fatalf("connection sync overwrote renamed env provider name: got %q, want %q", afterSync.Name, "My Custom Name")
		}
		if afterSync.BaseURL != seed.BaseURL || afterSync.APIKey != seed.APIKey {
			t.Fatalf("connection sync did not update URL/key: got (%q, %q), want (%q, %q)", afterSync.BaseURL, afterSync.APIKey, seed.BaseURL, seed.APIKey)
		}
	})
}

// TestDiscoverModels compares upstream and local models as new/existing/removed and fills in built-in metadata.
func TestDiscoverModels(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/models" || r.Header.Get("Authorization") != "Bearer form-key" {
				t.Error("unexpected model list request", r.URL.Path, r.Header.Get("Authorization"))
			}
			io.WriteString(w, `{"data":[{"id":"claude-sonnet-4.5"},{"id":"private-model","context_length":32768}]}`)
		}))
		defer upstream.Close()
		s := New(store, setting.New(store), nil, llm.New(nil, nil))
		saved := "saved-key-0000000000"
		if _, err := s.CreateProvider(ctx, "relay", model.ProviderInput{Preset: "custom-completions", BaseURL: upstream.URL, APIKey: &saved, Weight: 1, Models: []llm.ModelConfig{{ID: "claude-sonnet-4.5"}, {ID: "retired", Kind: "llm", ContextWindow: 1000}}}); err != nil {
			t.Fatal(err)
		}
		form := "form-key"
		v, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "relay", APIKey: &form})
		if err != nil {
			t.Fatal(err)
		}
		if len(v.Models) != 2 || v.Models[0].Status != "existing" || !v.Models[0].Known || v.Models[1].Status != "new" || v.Models[1].Known || v.Models[1].Model.ContextWindow != 32768 {
			t.Fatalf("discovery comparison: %+v", v.Models)
		}
		if len(v.Removed) != 1 || v.Removed[0].ID != "retired" {
			t.Fatal("removed models", v.Removed)
		}
		if _, err := s.DiscoverModels(ctx, model.DiscoveryInput{Preset: "bedrock"}); err == nil {
			t.Fatal("preset without model list accepted")
		}
	})
}

// TestModelCheckFailure uses the same adapter, sends one request, and preserves safe errors without exposing upstream secrets.
func TestModelCheckFailure(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		var requests atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.WriteHeader(401)
			io.WriteString(w, "secret-upstream-body")
		}))
		defer upstream.Close()
		s := New(store, setting.New(store), nil, llm.New(nil, nil))
		_, err := s.CreateProvider(t.Context(), "probe", model.ProviderInput{Preset: "custom-responses", BaseURL: upstream.URL, Weight: 1, Models: []llm.ModelConfig{{ID: "test", Kind: "llm", ContextWindow: 8192}}})
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.CheckModel(t.Context(), "test", "")
		if err != nil || result.Success || !strings.Contains(result.Error, "401") || strings.Contains(result.Error, "secret-upstream-body") {
			t.Fatal("unsafe/incorrect probe failure", result, err)
		}
	})
}

// TestWeightedRoutingAcrossCapabilities verifies that alternating capability requirements retain their respective weight ratios.
func TestWeightedRoutingAcrossCapabilities(t *testing.T) {
	t.Parallel()
	cfg := llm.ModelsConfig{Providers: []llm.ProviderConfig{}}
	for _, p := range []struct {
		id     string
		weight int64
		tools  bool
	}{{"a", 1, true}, {"b", 3, false}, {"c", 1, true}} {
		cfg.Providers = append(cfg.Providers, llm.ProviderConfig{ID: p.id, Preset: "openai", Protocol: "openai-responses", HasKey: true, BaseURL: "https://example.test", Weight: p.weight, Models: []llm.ModelConfig{{ID: "gpt-6-astra", ContextWindow: 32768, ToolCalling: new(p.tools)}}})
	}
	s := &Service{}
	textCounts, toolCounts := map[string]int{}, map[string]int{}
	for range 40 {
		for _, need := range []bool{false, true} {
			result, err := s.selectModel(cfg, "gpt-6-astra", llm.Requirements{Kind: "llm", Tools: need})
			if err != nil {
				t.Fatal(err)
			}
			if need {
				toolCounts[result.ProviderID]++
			} else {
				textCounts[result.ProviderID]++
			}
		}
	}
	if textCounts["a"] != 8 || textCounts["b"] != 24 || textCounts["c"] != 8 || toolCounts["a"] != 20 || toolCounts["c"] != 20 || toolCounts["b"] != 0 {
		t.Fatal("capability changes reset weighted routing", textCounts, toolCounts)
	}
}

func TestCreateProviderAutoSetsDefaultModel(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		s := New(store, setting.New(store), nil, llm.New(nil, nil))
		noTools := false
		withTools := true
		if _, err := s.CreateProvider(ctx, "magpie-local", model.ProviderInput{
			Preset: "magpie",
			Weight: 1,
			Models: []llm.ModelConfig{
				{ID: "plain-chat", Kind: llm.KindLLM, ContextWindow: 32768, ToolCalling: &noTools},
				{ID: "smart-chat", Kind: llm.KindLLM, ContextWindow: 128000, ToolCalling: &withTools},
			},
		}); err != nil {
			t.Fatalf("CreateProvider magpie: %v", err)
		}
		got, err := s.DefaultModel(ctx)
		if err != nil {
			t.Fatalf("DefaultModel: %v", err)
		}
		if got != "smart-chat" {
			t.Fatalf("DefaultModel = %q, want smart-chat (first tool-calling llm)", got)
		}

		if _, err := s.CreateProvider(ctx, "second", model.ProviderInput{
			Preset: "ollama",
			Weight: 1,
			Models: []llm.ModelConfig{{ID: "other-model", Kind: llm.KindLLM, ContextWindow: 65536}},
		}); err != nil {
			t.Fatalf("CreateProvider second: %v", err)
		}
		got, err = s.DefaultModel(ctx)
		if err != nil || got != "smart-chat" {
			t.Fatalf("DefaultModel overwritten: got (%q, %v), want smart-chat", got, err)
		}

		if err := s.SetDefaultModel(ctx, ""); err != nil {
			t.Fatalf("clear default: %v", err)
		}
		if _, err := s.CreateProvider(ctx, "no-tools-only", model.ProviderInput{
			Preset: "ollama",
			Weight: 1,
			Models: []llm.ModelConfig{{ID: "basic-llm", Kind: llm.KindLLM, ContextWindow: 32768, ToolCalling: &noTools}},
		}); err != nil {
			t.Fatalf("CreateProvider no-tools-only: %v", err)
		}
		got, err = s.DefaultModel(ctx)
		if err != nil || got != "basic-llm" {
			t.Fatalf("fallback DefaultModel = (%q, %v), want basic-llm", got, err)
		}
	})
}

func TestDiscoverModelsRichMetadataAndAutoLocalMagpie(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		var magpieSawAuth string
		magpieServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if a := r.Header.Get("Authorization"); a != "" {
				magpieSawAuth = a
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1":
				io.WriteString(w, `{"name":"magpie"}`)
			case "/v1/models":
				io.WriteString(w, `{"data":[
					{"id":"acme-unknown-pro","name":"Acme Unknown Pro","kind":"llm","context_window":200000,"max_output_tokens":16384,"reasoning":true,"modalities":{"input":["text","image"]},"tool_call":true},
					{"id":"acme-img","kind":"image"},
					{"id":"text-embedding-3-small"},
					{"id":"whisper-1"}
				]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer magpieServer.Close()

		var newAPISawSavedKey atomic.Value
		newAPIServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, hdr := range []string{"Authorization", "X-Api-Key", "x-goog-api-key"} {
				if v := r.Header.Get(hdr); strings.Contains(v, "sk-saved-secret-000000") {
					newAPISawSavedKey.Store(hdr + "=" + v)
				}
			}
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer sk-newapi-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-New-Api-Version", "0.5.0")
			io.WriteString(w, `{"data":[{"id":"gpt-4o"},{"id":"dall-e-3"}]}`)
		}))
		defer newAPIServer.Close()

		client := llm.New(magpieServer.Client(), nil)
		client.SetLocalMagpieURL(magpieServer.URL + "/v1")
		s := New(store, setting.New(store), nil, client)

		secretKey := "sk-saved-secret-000000"
		if _, err := s.CreateProvider(ctx, "secret-prov", model.ProviderInput{
			Preset:  "openai",
			BaseURL: "https://api.openai.com/v1",
			APIKey:  &secretKey,
			Weight:  1,
		}); err != nil {
			t.Fatalf("CreateProvider secret-prov: %v", err)
		}

		localRes, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "secret-prov", LocalMagpie: true})
		if err != nil {
			t.Fatalf("DiscoverModels localMagpie: %v", err)
		}
		if magpieSawAuth != "" {
			t.Fatalf("localMagpie leaked Authorization header: %q", magpieSawAuth)
		}
		if localRes.DetectedPreset != "magpie" || localRes.DetectedBaseURL != magpieServer.URL+"/v1" {
			t.Fatalf("unexpected localMagpie detection: (%q, %q)", localRes.DetectedPreset, localRes.DetectedBaseURL)
		}
		if len(localRes.Models) != 1 {
			t.Fatalf("expected 1 chat model after filtering, got %d: %+v", len(localRes.Models), localRes.Models)
		}
		got := localRes.Models[0]
		if got.Model.ContextWindow != 200000 || got.Model.MaxOutputTokens != 16384 || got.Model.Thinking == nil || !*got.Model.Thinking || got.Model.ToolCalling == nil || !*got.Model.ToolCalling || got.Model.InputModalities == nil || !slices.Equal(*got.Model.InputModalities, []string{"text", "image"}) {
			t.Fatalf("suggested model missing rich metadata: %+v", got.Model)
		}
		if got.Info.ContextWindow != 200000 || got.Info.MaxOutputTokens != 16384 || !got.Info.Thinking || !got.Info.ToolCalling || !got.Info.Accepts(llm.ModalityImage) {
			t.Fatalf("resolved info missing rich metadata: %+v", got.Info)
		}

		if _, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "secret-prov", Preset: "auto", BaseURL: newAPIServer.URL}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("preset=auto reused saved key for a different baseURL: got err=%v, want ErrInvalidArgument", err)
		}
		if leaked := newAPISawSavedKey.Load(); leaked != nil {
			t.Fatalf("saved key reached newAPIServer: %v", leaked)
		}

		newAPIKey := "sk-newapi-secret"
		autoRes, err := s.DiscoverModels(ctx, model.DiscoveryInput{Preset: "auto", BaseURL: newAPIServer.URL + "/v1/chat/completions", APIKey: &newAPIKey})
		if err != nil {
			t.Fatalf("DiscoverModels auto new-api: %v", err)
		}
		if autoRes.DetectedPreset != "new-api" || autoRes.DetectedBaseURL != newAPIServer.URL+"/v1" {
			t.Fatalf("unexpected auto detection: (%q, %q)", autoRes.DetectedPreset, autoRes.DetectedBaseURL)
		}
		if len(autoRes.Models) != 1 || autoRes.Models[0].Upstream.ID != "gpt-4o" {
			t.Fatalf("unexpected auto models: %+v", autoRes.Models)
		}
	})
}

type failingSettings struct {
	inner     Settings
	failGetAt int
	getCalls  int
	failSet   bool
}

func (f *failingSettings) Get(ctx context.Context, key string) (string, error) {
	f.getCalls++
	if f.failGetAt > 0 && f.getCalls == f.failGetAt {
		return "", errors.ErrInternal.New("injected settings read failure")
	}
	return f.inner.Get(ctx, key)
}

func (f *failingSettings) Set(ctx context.Context, key, value, description string) error {
	if f.failSet {
		return errors.ErrInternal.New("injected settings write failure")
	}
	return f.inner.Set(ctx, key, value, description)
}

// TestCreateProviderRollsBackOnDefaultModelFailure verifies that CreateProvider rolls back the inserted provider
// when reading or writing defaultModelID fails, leaving provider storage and defaultModelID unchanged so retries succeed.
func TestCreateProviderRollsBackOnDefaultModelFailure(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		realSettings := setting.New(store)
		withTools := true
		in := model.ProviderInput{
			Preset: "magpie",
			Weight: 1,
			Models: []llm.ModelConfig{{ID: "smart-chat", Kind: llm.KindLLM, ContextWindow: 128000, ToolCalling: &withTools}},
		}

		fsWrite := &failingSettings{inner: realSettings, failSet: true}
		sWrite := New(store, fsWrite, nil, llm.New(nil, nil))
		if _, err := sWrite.CreateProvider(ctx, "rollback-write", in); err == nil {
			t.Fatal("expected error when defaultModelID write fails")
		}
		if _, err := sWrite.Provider(ctx, "rollback-write"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("provider persisted after defaultModelID write failure: err=%v", err)
		}
		if got, err := sWrite.DefaultModel(ctx); err != nil || got != "" {
			t.Fatalf("defaultModelID changed after write failure: got=(%q, %v)", got, err)
		}

		fsRead := &failingSettings{inner: realSettings, failGetAt: 2}
		sRead := New(store, fsRead, nil, llm.New(nil, nil))
		if _, err := sRead.CreateProvider(ctx, "rollback-read", in); err == nil {
			t.Fatal("expected error when defaultModelID read fails after save")
		}
		if _, err := sRead.Provider(ctx, "rollback-read"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("provider persisted after defaultModelID read failure: err=%v", err)
		}
		if got, err := realSettings.Get(ctx, "defaultModelID"); !errors.Is(err, errors.ErrNotFound) || got != "" {
			t.Fatalf("defaultModelID changed after read failure: got=(%q, %v)", got, err)
		}

		sOK := New(store, realSettings, nil, llm.New(nil, nil))
		if _, err := sOK.CreateProvider(ctx, "rollback-write", in); err != nil {
			t.Fatalf("retry CreateProvider after rollback failed: %v", err)
		}
		if got, err := sOK.DefaultModel(ctx); err != nil || got != "smart-chat" {
			t.Fatalf("DefaultModel after retry = (%q, %v), want smart-chat", got, err)
		}
	})
}

// TestLegacyUnnormalizedBaseURLProviderEditableAndDiscoverable verifies that pre-existing providers stored with trailing slashes
// or endpoint suffixes can still be updated (UI path and tool path) and refreshed without re-entering their API key,
// while changing to a different host still rejects saved-key reuse.
func TestLegacyUnnormalizedBaseURLProviderEditableAndDiscoverable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		const legacyKey = "sk-legacy-secret-123456"

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+legacyKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":[{"id":"gpt-4o"},{"id":"claude-sonnet-4.5"}]}`)
		}))
		defer upstream.Close()

		var otherHits atomic.Int32
		otherServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			otherHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":[{"id":"gpt-4o"}]}`)
		}))
		defer otherServer.Close()

		compatJSON, err := sqltype.EncodeJSON(llm.Compat{})
		if err != nil {
			t.Fatal(err)
		}
		headersJSON, err := sqltype.EncodeJSON([]llm.Header{})
		if err != nil {
			t.Fatal(err)
		}
		modelsJSON, err := sqltype.EncodeJSON([]llm.ModelConfig{{ID: "gpt-4o"}})
		if err != nil {
			t.Fatal(err)
		}
		now := sqltype.NormalizeTime(time.Now())
		legacySlash := model.ModelProvider{
			ID:        "legacy-slash",
			Name:      "Legacy Slash",
			Preset:    "custom-completions",
			Protocol:  llm.ProtocolCompletions,
			BaseURL:   upstream.URL + "/v1/",
			APIKey:    legacyKey,
			Weight:    1,
			Compat:    compatJSON,
			Headers:   headersJSON,
			Models:    modelsJSON,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateModelProvider(ctx, &legacySlash); err != nil {
			t.Fatalf("seed legacy-slash: %v", err)
		}
		legacySuffix := legacySlash
		legacySuffix.ID = "legacy-suffix"
		legacySuffix.Name = "Legacy Suffix"
		legacySuffix.BaseURL = upstream.URL + "/v1/chat/completions"
		if err := store.CreateModelProvider(ctx, &legacySuffix); err != nil {
			t.Fatalf("seed legacy-suffix: %v", err)
		}

		s := New(store, setting.New(store), nil, llm.New(upstream.Client(), nil))

		disc, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "legacy-slash"})
		if err != nil {
			t.Fatalf("DiscoverModels refresh on legacy-slash failed: %v", err)
		}
		if len(disc.Models) != 2 {
			t.Fatalf("DiscoverModels legacy-slash models = %d, want 2", len(disc.Models))
		}
		discSuffix, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "legacy-suffix"})
		if err != nil {
			t.Fatalf("DiscoverModels refresh on legacy-suffix failed: %v", err)
		}
		if len(discSuffix.Models) != 2 {
			t.Fatalf("DiscoverModels legacy-suffix models = %d, want 2", len(discSuffix.Models))
		}

		updatedWeight, err := s.UpdateProvider(ctx, "legacy-slash", model.ProviderUpdate{Weight: new(int64(3))})
		if err != nil {
			t.Fatalf("UpdateProvider weight-only on legacy-slash failed: %v", err)
		}
		if updatedWeight.APIKey != legacyKey || updatedWeight.Weight != 3 || updatedWeight.BaseURL != upstream.URL+"/v1" {
			t.Fatalf("unexpected updated legacy-slash: %+v", updatedWeight)
		}

		toggledModels := []llm.ModelConfig{{ID: "gpt-4o"}, {ID: "claude-sonnet-4.5"}}
		updatedUI, err := s.UpdateProvider(ctx, "legacy-suffix", model.ProviderUpdate{
			Preset:  new("custom-completions"),
			BaseURL: new(upstream.URL + "/v1/chat/completions"),
			Models:  &toggledModels,
		})
		if err != nil {
			t.Fatalf("UpdateProvider model toggle on legacy-suffix failed: %v", err)
		}
		if updatedUI.APIKey != legacyKey || updatedUI.BaseURL != upstream.URL+"/v1" {
			t.Fatalf("unexpected updated legacy-suffix: %+v", updatedUI)
		}

		if _, err := s.UpdateProvider(ctx, "legacy-slash", model.ProviderUpdate{BaseURL: new(otherServer.URL + "/v1")}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("UpdateProvider host change without key: got err=%v, want ErrInvalidArgument", err)
		}
		if _, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "legacy-slash", BaseURL: otherServer.URL + "/v1"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("DiscoverModels host change without key: got err=%v, want ErrInvalidArgument", err)
		}
		if otherHits.Load() != 0 {
			t.Fatalf("saved key guard leaked request to otherServer: hits=%d", otherHits.Load())
		}
	})
}

func TestCheckModelExplicitProviderWithSlashAndColonIDs(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		var gotModels []string
		var mu sync.Mutex
		relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model string `json:"model"`
			}
			_ = json.UnmarshalRead(r.Body, &body)
			mu.Lock()
			gotModels = append(gotModels, "relay:"+body.Model)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"ok","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"OK"}}]}`)
		}))
		defer relaySrv.Close()

		otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model string `json:"model"`
			}
			_ = json.UnmarshalRead(r.Body, &body)
			mu.Lock()
			gotModels = append(gotModels, "other:"+body.Model)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"ok","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"OK"}}]}`)
		}))
		defer otherSrv.Close()

		s := New(store, setting.New(store), nil, llm.New(relaySrv.Client(), nil))
		key := "sk-check-test"
		if _, err := s.CreateProvider(ctx, "relay", model.ProviderInput{
			Preset:  "custom-completions",
			BaseURL: relaySrv.URL,
			APIKey:  &key,
			Weight:  0,
			Models: []llm.ModelConfig{
				{ID: "pie/auto/gpt-6.3-astra", Kind: llm.KindLLM, ContextWindow: 128000},
				{ID: "meta-llama/llama-3.3-70b-instruct:free", Kind: llm.KindLLM, ContextWindow: 131072},
			},
		}); err != nil {
			t.Fatalf("create relay: %v", err)
		}
		if _, err := s.CreateProvider(ctx, "other", model.ProviderInput{
			Preset:  "custom-completions",
			BaseURL: otherSrv.URL,
			APIKey:  &key,
			Weight:  1,
			Models: []llm.ModelConfig{
				{ID: "relay/pie/auto/gpt-6.3-astra", Kind: llm.KindLLM, ContextWindow: 128000},
			},
		}); err != nil {
			t.Fatalf("create other: %v", err)
		}

		if _, err := s.Provider(ctx, "bad/id"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Provider(bad/id) err = %v, want ErrInvalidArgument", err)
		}
		if _, err := s.CheckModel(ctx, "pie/auto/gpt-6.3-astra", "bad/prov"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("CheckModel with invalid providerID err = %v, want ErrInvalidArgument", err)
		}
		res, err := s.CheckModel(ctx, "pie/auto/gpt-6.3-astra", "relay")
		if err != nil || !res.Success || res.ProviderID != "relay" || res.ModelID != "pie/auto/gpt-6.3-astra" {
			t.Fatalf("CheckModel(pie/auto/gpt-6.3-astra, relay) = (%+v, %v), want success on relay", res, err)
		}
		resColon, err := s.CheckModel(ctx, "meta-llama/llama-3.3-70b-instruct:free", "relay")
		if err != nil || !resColon.Success || resColon.ProviderID != "relay" {
			t.Fatalf("CheckModel colon/slash = (%+v, %v), want success on relay", resColon, err)
		}
		if _, err := s.UpdateProvider(ctx, "relay", model.ProviderUpdate{Disabled: new(true)}); err != nil {
			t.Fatalf("disable relay: %v", err)
		}
		resDisabled, err := s.CheckModel(ctx, "pie/auto/gpt-6.3-astra", "relay")
		if err != nil || !resDisabled.Success || resDisabled.ProviderID != "relay" {
			t.Fatalf("CheckModel disabled relay = (%+v, %v), want success on relay", resDisabled, err)
		}
		if _, err := s.CheckModel(ctx, "pie/auto/gpt-6.3-astra", "missing"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("CheckModel missing provider err = %v, want ErrNotFound", err)
		}
		resAuto, err := s.CheckModel(ctx, "relay/pie/auto/gpt-6.3-astra", "")
		if err != nil || !resAuto.Success || resAuto.ProviderID != "other" {
			t.Fatalf("CheckModel bare auto-routed = (%+v, %v), want success on other", resAuto, err)
		}
		if err := s.SetDefaultModel(ctx, "relay/pie/auto/gpt-6.3-astra"); err != nil {
			t.Fatalf("SetDefaultModel slash ID: %v", err)
		}

		wantCalls := []string{
			"relay:pie/auto/gpt-6.3-astra",
			"relay:meta-llama/llama-3.3-70b-instruct:free",
			"relay:pie/auto/gpt-6.3-astra",
			"other:relay/pie/auto/gpt-6.3-astra",
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(gotModels, wantCalls) {
			t.Fatalf("upstream calls = %v, want %v", gotModels, wantCalls)
		}
	})
}

func TestDiscoverModelsPreservesRawUpstreamIDsAndLegacyForwardID(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":[
				{"id":"anthropic/claude-opus-4.5"},
				{"id":"pie/auto/claude-opus-4.5"},
				{"id":"pie/auto/gpt-6.3-astra","name":"GPT-6.3 Astra","context_window":256000},
				{"id":"qwen3:32b"},
				{"id":"gpt-5.2"},
				{"id":"bad model/v1*"},
				{"id":"anthropic/claude-sonnet-4.5"}
			]}`)
		}))
		defer upstream.Close()

		s := New(store, setting.New(store), nil, llm.New(upstream.Client(), nil))
		saved := []llm.ModelConfig{
			{ID: "claude-sonnet-4.5", ForwardID: "anthropic/claude-sonnet-4.5"},
			{ID: "qwen3:32b", ForwardID: "custom/qwen3-override"},
		}
		res, err := s.DiscoverModels(ctx, model.DiscoveryInput{
			Preset:  "magpie",
			BaseURL: upstream.URL + "/v1",
			Models:  &saved,
		})
		if err != nil {
			t.Fatalf("DiscoverModels: %v", err)
		}

		byUpstream := map[string]model.DiscoveredModel{}
		for _, item := range res.Models {
			byUpstream[item.Upstream.ID] = item
		}

		opus := byUpstream["anthropic/claude-opus-4.5"]
		if opus.Status != "new" || !opus.Known || opus.Model.ID != "anthropic/claude-opus-4.5" || opus.Model.ForwardID != "" {
			t.Fatalf("anthropic/claude-opus-4.5 model mismatch: %+v", opus)
		}
		if opus.Info.ID != "anthropic/claude-opus-4.5" || opus.Info.Name != "Claude Opus 4.5" || opus.Info.ContextWindow == 0 || !opus.Info.Thinking || !opus.Info.ToolCalling || !opus.Info.Accepts(llm.ModalityImage) {
			t.Fatalf("anthropic/claude-opus-4.5 info mismatch: %+v", opus.Info)
		}

		pieOpus := byUpstream["pie/auto/claude-opus-4.5"]
		if pieOpus.Status != "new" || !pieOpus.Known || pieOpus.Model.ID != "pie/auto/claude-opus-4.5" || pieOpus.Model.ForwardID != "" || pieOpus.Info.Name != "Claude Opus 4.5" {
			t.Fatalf("pie/auto/claude-opus-4.5 mismatch: %+v", pieOpus)
		}

		astra := byUpstream["pie/auto/gpt-6.3-astra"]
		if astra.Status != "new" || astra.Known || astra.Model.ID != "pie/auto/gpt-6.3-astra" || astra.Model.ForwardID != "" || astra.Model.Name != "GPT-6.3 Astra" {
			t.Fatalf("pie/auto/gpt-6.3-astra model mismatch: %+v", astra)
		}
		if astra.Info.ID != "pie/auto/gpt-6.3-astra" || astra.Info.Name != "GPT-6.3 Astra" || astra.Info.ContextWindow != 256000 {
			t.Fatalf("pie/auto/gpt-6.3-astra info mismatch: %+v", astra.Info)
		}

		gpt52 := byUpstream["gpt-5.2"]
		if gpt52.Status != "new" || !gpt52.Known || gpt52.Model.ID != "gpt-5.2" || gpt52.Model.ForwardID != "" || gpt52.Info.Name != "GPT-5.2" {
			t.Fatalf("gpt-5.2 mismatch: %+v", gpt52)
		}

		qwen := byUpstream["qwen3:32b"]
		if qwen.Status != "new" || qwen.Model.ID != "qwen3:32b-2" || qwen.Model.ForwardID != "qwen3:32b" {
			t.Fatalf("qwen3:32b collision mismatch: %+v", qwen)
		}

		bad := byUpstream["bad model/v1*"]
		if bad.Status != "new" || !llm.ValidModelID(bad.Model.ID) || bad.Model.ForwardID != "bad model/v1*" {
			t.Fatalf("invalid upstream fallback mismatch: %+v", bad)
		}

		legacy := byUpstream["anthropic/claude-sonnet-4.5"]
		if legacy.Status != "existing" || legacy.Model.ID != "claude-sonnet-4.5" || legacy.Model.ForwardID != "anthropic/claude-sonnet-4.5" {
			t.Fatalf("legacy ForwardID existing match mismatch: %+v", legacy)
		}
	})
}

func TestAutoClearDefaultModelOnProviderChanges(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		s := New(store, setting.New(store), nil, llm.New(nil, nil))
		key := "sk-clear-default"
		modelID := "pie/auto/gpt-6.3-astra"
		otherModel := "qwen3:32b"
		baseModels := []llm.ModelConfig{
			{ID: modelID, Kind: llm.KindLLM, ContextWindow: 128000},
			{ID: otherModel, Kind: llm.KindLLM, ContextWindow: 32768},
		}

		seedSole := func(id string) {
			t.Helper()
			if _, err := s.CreateProvider(ctx, id, model.ProviderInput{
				Preset:  "custom-completions",
				BaseURL: "https://relay.example.test/v1",
				APIKey:  &key,
				Weight:  1,
				Models:  baseModels,
			}); err != nil {
				t.Fatalf("create %s: %v", id, err)
			}
			if err := s.SetDefaultModel(ctx, modelID); err != nil {
				t.Fatalf("SetDefaultModel(%s): %v", modelID, err)
			}
		}

		seedSole("p-disable")
		if _, err := s.UpdateProvider(ctx, "p-disable", model.ProviderUpdate{Disabled: new(true)}); err != nil {
			t.Fatalf("disable sole provider: %v", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != "" {
			t.Fatalf("DefaultModel after disable = (%q, %v), want empty", got, err)
		}
		if err := s.DeleteProvider(ctx, "p-disable"); err != nil {
			t.Fatalf("cleanup p-disable: %v", err)
		}

		seedSole("p-weight")
		if _, err := s.UpdateProvider(ctx, "p-weight", model.ProviderUpdate{Weight: new(int64(0))}); err != nil {
			t.Fatalf("zero-weight sole provider: %v", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != "" {
			t.Fatalf("DefaultModel after weight=0 = (%q, %v), want empty", got, err)
		}
		if err := s.DeleteProvider(ctx, "p-weight"); err != nil {
			t.Fatalf("cleanup p-weight: %v", err)
		}

		seedSole("p-remove-model")
		remaining := []llm.ModelConfig{{ID: otherModel, Kind: llm.KindLLM, ContextWindow: 32768}}
		if _, err := s.UpdateProvider(ctx, "p-remove-model", model.ProviderUpdate{Models: &remaining}); err != nil {
			t.Fatalf("remove default model from provider: %v", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != "" {
			t.Fatalf("DefaultModel after removing model = (%q, %v), want empty", got, err)
		}
		if err := s.DeleteProvider(ctx, "p-remove-model"); err != nil {
			t.Fatalf("cleanup p-remove-model: %v", err)
		}

		seedSole("p-delete")
		if err := s.DeleteProvider(ctx, "p-delete"); err != nil {
			t.Fatalf("delete sole provider: %v", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != "" {
			t.Fatalf("DefaultModel after delete = (%q, %v), want empty", got, err)
		}

		seedSole("p-invalid")
		beforeInvalid, err := s.Provider(ctx, "p-invalid")
		if err != nil {
			t.Fatalf("read p-invalid before invalid update: %v", err)
		}
		badModels := []llm.ModelConfig{{ID: "/invalid-model", Kind: llm.KindLLM, ContextWindow: 128000}}
		if _, err := s.UpdateProvider(ctx, "p-invalid", model.ProviderUpdate{
			Name:     new("Should Not Persist"),
			Disabled: new(true),
			Weight:   new(int64(9)),
			Models:   &badModels,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid update err = %v, want ErrInvalidArgument", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != modelID {
			t.Fatalf("DefaultModel changed on rejected update: got (%q, %v), want %q", got, err, modelID)
		}
		afterInvalid, err := s.Provider(ctx, "p-invalid")
		if err != nil {
			t.Fatalf("read p-invalid after invalid update: %v", err)
		}
		if afterInvalid.ID != beforeInvalid.ID ||
			afterInvalid.Name != beforeInvalid.Name ||
			afterInvalid.Preset != beforeInvalid.Preset ||
			afterInvalid.Protocol != beforeInvalid.Protocol ||
			afterInvalid.BaseURL != beforeInvalid.BaseURL ||
			afterInvalid.APIKey != beforeInvalid.APIKey ||
			afterInvalid.Disabled != beforeInvalid.Disabled ||
			afterInvalid.Weight != beforeInvalid.Weight ||
			afterInvalid.Source != beforeInvalid.Source ||
			!bytes.Equal(afterInvalid.Compat.Bytes(), beforeInvalid.Compat.Bytes()) ||
			!bytes.Equal(afterInvalid.Headers.Bytes(), beforeInvalid.Headers.Bytes()) ||
			!bytes.Equal(afterInvalid.Models.Bytes(), beforeInvalid.Models.Bytes()) ||
			!afterInvalid.CreatedAt.Equal(beforeInvalid.CreatedAt) ||
			!afterInvalid.UpdatedAt.Equal(beforeInvalid.UpdatedAt) {
			t.Fatalf("p-invalid mutated on rejected update:\ngot:  %+v\nwant: %+v", afterInvalid, beforeInvalid)
		}
		gotInvalidModels, err := afterInvalid.Models.Decode[[]llm.ModelConfig]()
		if err != nil {
			t.Fatalf("decode p-invalid models after rejected update: %v", err)
		}
		if !reflect.DeepEqual(gotInvalidModels, baseModels) {
			t.Fatalf("p-invalid models after rejected update = %+v, want %+v", gotInvalidModels, baseModels)
		}

		if _, err := s.CreateProvider(ctx, "p-backup", model.ProviderInput{
			Preset:  "custom-completions",
			BaseURL: "https://backup.example.test/v1",
			APIKey:  &key,
			Weight:  1,
			Models:  baseModels,
		}); err != nil {
			t.Fatalf("create p-backup: %v", err)
		}
		if _, err := s.UpdateProvider(ctx, "p-invalid", model.ProviderUpdate{Disabled: new(true)}); err != nil {
			t.Fatalf("disable one of two providers: %v", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != modelID {
			t.Fatalf("DefaultModel cleared while backup still active: got (%q, %v), want %q", got, err, modelID)
		}
		if err := s.DeleteProvider(ctx, "p-invalid"); err != nil {
			t.Fatalf("delete disabled p-invalid: %v", err)
		}

		injected := errors.ErrInternal.New("injected settings failure")
		failSettings := true
		if err := h.Write().Callback().Create().Before("gorm:create").Register("test:fail-default-clear", func(tx *gorm.DB) {
			if failSettings && tx.Statement.Table == "settings" {
				tx.AddError(injected)
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}

		if _, err := s.UpdateProvider(ctx, "p-backup", model.ProviderUpdate{Disabled: new(true)}); !errors.Is(err, injected) {
			t.Fatalf("UpdateProvider rollback err = %v, want injected", err)
		}
		if row, err := s.Provider(ctx, "p-backup"); err != nil || row.Disabled {
			t.Fatalf("provider updated despite transaction rollback: disabled=%v err=%v", row.Disabled, err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != modelID {
			t.Fatalf("DefaultModel changed despite UpdateProvider rollback: got (%q, %v), want %q", got, err, modelID)
		}

		if err := s.DeleteProvider(ctx, "p-backup"); !errors.Is(err, injected) {
			t.Fatalf("DeleteProvider rollback err = %v, want injected", err)
		}
		if _, err := s.Provider(ctx, "p-backup"); err != nil {
			t.Fatalf("provider deleted despite transaction rollback: err=%v", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != modelID {
			t.Fatalf("DefaultModel changed despite DeleteProvider rollback: got (%q, %v), want %q", got, err, modelID)
		}

		failSettings = false
		if err := s.DeleteProvider(ctx, "p-backup"); err != nil {
			t.Fatalf("DeleteProvider retry after rollback failed: %v", err)
		}
		if got, err := s.DefaultModel(ctx); err != nil || got != "" {
			t.Fatalf("DefaultModel after retry delete = (%q, %v), want empty", got, err)
		}
	})
}

// TestDiscoverModelsRespectsPresetAndSavedCompat verifies that DiscoverModels resolves capabilities
// using preset.Compat for new presets and the saved provider's Compat for existing providers.
func TestDiscoverModelsRespectsPresetAndSavedCompat(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/models" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"deepseek-v4-flash"}]}`)
		}))
		defer upstream.Close()

		s := New(store, setting.New(store), nil, llm.New(upstream.Client(), nil))
		key := "sk-deepseek-test-key"

		disc, err := s.DiscoverModels(ctx, model.DiscoveryInput{
			Preset:  "deepseek",
			BaseURL: upstream.URL,
			APIKey:  &key,
		})
		if err != nil {
			t.Fatalf("DiscoverModels(deepseek): %v", err)
		}
		if len(disc.Models) != 1 {
			t.Fatalf("DiscoverModels(deepseek) count = %d, want 1", len(disc.Models))
		}
		wantDeepSeek := []string{"off", "high"}
		if !slices.Equal(disc.Models[0].Info.ReasoningLevels, wantDeepSeek) {
			t.Fatalf("discovered deepseek reasoningLevels = %v, want %v", disc.Models[0].Info.ReasoningLevels, wantDeepSeek)
		}

		dsPreset, _ := llm.PresetFor("deepseek")
		if _, err := s.CreateProvider(ctx, "ds", model.ProviderInput{
			Preset:  "deepseek",
			BaseURL: upstream.URL,
			APIKey:  &key,
			Compat:  dsPreset.Compat,
			Weight:  1,
			Models:  []llm.ModelConfig{disc.Models[0].Model},
		}); err != nil {
			t.Fatalf("CreateProvider(ds): %v", err)
		}
		avail, err := s.Model(ctx, "deepseek-v4-flash")
		if err != nil {
			t.Fatalf("Model(deepseek-v4-flash): %v", err)
		}
		if len(avail.Providers) != 1 || !slices.Equal(avail.Providers[0].Info.ReasoningLevels, wantDeepSeek) {
			t.Fatalf("saved deepseek connection reasoningLevels = %+v, want %v", avail.Providers, wantDeepSeek)
		}

		if _, err := s.CreateProvider(ctx, "custom-compat", model.ProviderInput{
			Preset:  "custom-completions",
			BaseURL: upstream.URL,
			APIKey:  &key,
			Compat:  llm.Compat{ThinkingFormat: "thinking-type"},
			Weight:  1,
		}); err != nil {
			t.Fatalf("CreateProvider(custom-compat): %v", err)
		}
		redisc, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "custom-compat"})
		if err != nil {
			t.Fatalf("DiscoverModels(custom-compat): %v", err)
		}
		if len(redisc.Models) != 1 || !slices.Equal(redisc.Models[0].Info.ReasoningLevels, wantDeepSeek) {
			t.Fatalf("rediscovered custom-compat reasoningLevels = %+v, want %v", redisc.Models, wantDeepSeek)
		}

		if _, err := s.UpdateProvider(ctx, "ds", model.ProviderUpdate{Compat: &llm.Compat{}}); err != nil {
			t.Fatalf("UpdateProvider(ds clear compat): %v", err)
		}
		cleared, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "ds"})
		if err != nil {
			t.Fatalf("DiscoverModels(ds cleared): %v", err)
		}
		wantCatalog := []string{"low", "high", "max"}
		if len(cleared.Models) != 1 || !slices.Equal(cleared.Models[0].Info.ReasoningLevels, wantCatalog) {
			t.Fatalf("rediscovered ds with cleared compat reasoningLevels = %+v, want %v", cleared.Models, wantCatalog)
		}
	})
}

// TestDiscoverModelsBackfillsExistingMetadataWithoutOverwritingOverrides verifies that DiscoverModels
// backfills missing upstream fast/reasoningLevels metadata onto existing saved models while keeping
// explicit user overrides untouched.
func TestDiscoverModelsBackfillsExistingMetadataWithoutOverwritingOverrides(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[
				{
					"id":"magpie-auto",
					"name":"Magpie Auto",
					"context_window":200000,
					"max_output_tokens":16384,
					"reasoning":true,
					"reasoning_levels":["none","low","medium","high","xhigh"],
					"service_tiers":[{"id":"priority","name":"Fast"}]
				},
				{
					"id":"magpie-custom",
					"name":"Magpie Custom",
					"context_window":200000,
					"max_output_tokens":16384,
					"reasoning":true,
					"reasoning_levels":["none","low","medium","high","xhigh"],
					"service_tiers":[{"id":"priority","name":"Fast"}]
				}
			]}`)
		}))
		defer upstream.Close()

		s := New(store, setting.New(store), nil, llm.New(upstream.Client(), nil))
		no := false
		yes := true
		customLevels := []string{"low", "high"}
		if _, err := s.CreateProvider(ctx, "mp", model.ProviderInput{
			Preset:  "magpie",
			BaseURL: upstream.URL,
			Weight:  1,
			Models: []llm.ModelConfig{
				{ID: "magpie-auto", ContextWindow: 128000},
				{ID: "magpie-custom", ContextWindow: 65536, Thinking: &yes, Fast: &no, ReasoningLevels: &customLevels},
			},
		}); err != nil {
			t.Fatalf("CreateProvider(mp): %v", err)
		}

		disc, err := s.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: "mp"})
		if err != nil {
			t.Fatalf("DiscoverModels(mp): %v", err)
		}
		if len(disc.Models) != 2 {
			t.Fatalf("DiscoverModels(mp) count = %d, want 2", len(disc.Models))
		}

		byID := map[string]model.DiscoveredModel{}
		for _, item := range disc.Models {
			byID[item.Model.ID] = item
		}

		autoItem := byID["magpie-auto"]
		wantBackfilledLevels := []string{"off", "low", "medium", "high", "xhigh"}
		if autoItem.Status != "existing" {
			t.Fatalf("magpie-auto status = %q, want existing", autoItem.Status)
		}
		if autoItem.Model.Fast == nil || !*autoItem.Model.Fast {
			t.Fatalf("magpie-auto Model.Fast = %v, want true", autoItem.Model.Fast)
		}
		if autoItem.Model.ReasoningLevels == nil || !slices.Equal(*autoItem.Model.ReasoningLevels, wantBackfilledLevels) {
			t.Fatalf("magpie-auto Model.ReasoningLevels = %v, want %v", autoItem.Model.ReasoningLevels, wantBackfilledLevels)
		}
		if autoItem.Model.ContextWindow != 128000 {
			t.Fatalf("magpie-auto Model.ContextWindow = %d, want preserved 128000", autoItem.Model.ContextWindow)
		}
		if !autoItem.Info.Fast || !slices.Equal(autoItem.Info.ReasoningLevels, wantBackfilledLevels) {
			t.Fatalf("magpie-auto Info = (fast=%v, levels=%v), want (true, %v)", autoItem.Info.Fast, autoItem.Info.ReasoningLevels, wantBackfilledLevels)
		}

		customItem := byID["magpie-custom"]
		if customItem.Status != "existing" {
			t.Fatalf("magpie-custom status = %q, want existing", customItem.Status)
		}
		if customItem.Model.Fast == nil || *customItem.Model.Fast {
			t.Fatalf("magpie-custom Model.Fast = %v, want preserved false", customItem.Model.Fast)
		}
		if customItem.Model.ReasoningLevels == nil || !slices.Equal(*customItem.Model.ReasoningLevels, customLevels) {
			t.Fatalf("magpie-custom Model.ReasoningLevels = %v, want preserved %v", customItem.Model.ReasoningLevels, customLevels)
		}
		if customItem.Model.ContextWindow != 65536 {
			t.Fatalf("magpie-custom Model.ContextWindow = %d, want preserved 65536", customItem.Model.ContextWindow)
		}
		if customItem.Info.Fast || !slices.Equal(customItem.Info.ReasoningLevels, customLevels) {
			t.Fatalf("magpie-custom Info = (fast=%v, levels=%v), want (false, %v)", customItem.Info.Fast, customItem.Info.ReasoningLevels, customLevels)
		}
	})
}

func TestResolveModelPinningWeightedFallbackAndPreferences(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		s := New(store, setting.New(store), nil, nil)
		key := "test-key"
		levels := []string{"off", "low", "medium", "high"}
		for _, p := range []struct {
			id      string
			weight  int64
			fast    bool
			baseURL string
		}{
			{"p1", 1, true, "https://p1.example.test/v1"},
			{"p2", 3, false, "https://p2.example.test/v1"},
		} {
			fast := p.fast
			if _, err := s.CreateProvider(ctx, p.id, model.ProviderInput{
				Preset:  "openai",
				BaseURL: p.baseURL,
				APIKey:  &key,
				Weight:  p.weight,
				Compat:  llm.Compat{DefaultReasoning: "low"},
				Models: []llm.ModelConfig{{
					ID:              "shared",
					ForwardID:       "upstream-shared",
					ContextWindow:   128000,
					ToolCalling:     new(true),
					Thinking:        new(true),
					ReasoningLevels: &levels,
					Fast:            &fast,
				}},
			}); err != nil {
				t.Fatalf("CreateProvider %s: %v", p.id, err)
			}
		}

		for range 5 {
			got, err := s.ResolveModel(ctx, ModelSelectOptions{
				Ref:            "shared",
				PinnedProvider: "p1",
				Needs:          llm.Requirements{Kind: llm.KindLLM, Tools: true},
				Preferences: llm.ExecutionPreferences{
					Reasoning:         "max",
					OverrideReasoning: true,
					Fast:              true,
				},
			})
			if err != nil {
				t.Fatalf("ResolveModel pinned p1: %v", err)
			}
			if got.ProviderID != "p1" || got.Reasoning != "high" || !got.Fast {
				t.Fatalf("ResolveModel pinned p1 = (provider:%q reasoning:%q fast:%v), want (p1, high, true)", got.ProviderID, got.Reasoning, got.Fast)
			}
		}

		gotDefaultOnly, err := s.ResolveModel(ctx, ModelSelectOptions{
			Ref:            "shared",
			PinnedProvider: "p1",
			Needs:          llm.Requirements{Kind: llm.KindLLM, Tools: true},
			Preferences: llm.ExecutionPreferences{
				Reasoning:         "high",
				OverrideReasoning: false,
				Fast:              false,
			},
		})
		if err != nil {
			t.Fatalf("ResolveModel default-only: %v", err)
		}
		if gotDefaultOnly.Reasoning != "low" || gotDefaultOnly.Fast {
			t.Fatalf("ResolveModel default-only = (reasoning:%q fast:%v), want (low, false)", gotDefaultOnly.Reasoning, gotDefaultOnly.Fast)
		}

		counts := map[string]int{}
		for range 40 {
			got, err := s.ResolveModel(ctx, ModelSelectOptions{
				Ref:            "shared",
				PinnedProvider: "missing-provider",
				Needs:          llm.Requirements{Kind: llm.KindLLM, Tools: true},
			})
			if err != nil {
				t.Fatalf("ResolveModel fallback: %v", err)
			}
			counts[got.ProviderID]++
		}
		if counts["p1"] != 10 || counts["p2"] != 30 {
			t.Fatalf("fallback weighted counts = %v, want p1:10 p2:30", counts)
		}

		if _, err := s.UpdateProvider(ctx, "p1", model.ProviderUpdate{Disabled: new(true)}); err != nil {
			t.Fatalf("disable p1: %v", err)
		}
		fallback, err := s.ResolveModel(ctx, ModelSelectOptions{
			Ref:            "shared",
			PinnedProvider: "p1",
			Needs:          llm.Requirements{Kind: llm.KindLLM, Tools: true},
			Preferences: llm.ExecutionPreferences{
				Reasoning:         "medium",
				OverrideReasoning: true,
				Fast:              true,
			},
		})
		if err != nil {
			t.Fatalf("ResolveModel disabled pin fallback: %v", err)
		}
		if fallback.ProviderID != "p2" || fallback.Reasoning != "medium" || fallback.Fast {
			t.Fatalf("fallback after disabling p1 = (provider:%q reasoning:%q fast:%v), want (p2, medium, false)", fallback.ProviderID, fallback.Reasoning, fallback.Fast)
		}
	})
}

func TestValidateModelRefAndIsResolvedAvailable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		s := New(store, setting.New(store), nil, nil)
		key := "test-key"
		for _, p := range []struct {
			id      string
			weight  int64
			baseURL string
		}{
			{"p1", 1, "https://shared.example.test/v1"},
			{"p2", 3, "https://shared.example.test/v1"},
		} {
			if _, err := s.CreateProvider(ctx, p.id, model.ProviderInput{
				Preset:  "openai",
				BaseURL: p.baseURL,
				APIKey:  &key,
				Weight:  p.weight,
				Models: []llm.ModelConfig{
					{ID: "plain", ForwardID: "upstream-plain", ContextWindow: 128000, ToolCalling: new(true), Thinking: new(false)},
					{ID: "no-tools", ContextWindow: 128000, ToolCalling: new(false), Thinking: new(false)},
				},
			}); err != nil {
				t.Fatalf("CreateProvider %s: %v", p.id, err)
			}
		}

		if err := s.ValidateModelRef(ctx, "", "high", llm.Requirements{Kind: llm.KindLLM, Tools: true}); err != nil {
			t.Fatalf("ValidateModelRef empty ref with valid reasoning: %v", err)
		}
		if err := s.ValidateModelRef(ctx, "", "ultra", llm.Requirements{Kind: llm.KindLLM, Tools: true}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("ValidateModelRef invalid reasoning err = %v, want ErrInvalidArgument", err)
		}
		if err := s.ValidateModelRef(ctx, "plain", "high", llm.Requirements{Kind: llm.KindLLM, Tools: true}); err != nil {
			t.Fatalf("ValidateModelRef non-thinking model with high reasoning must succeed: %v", err)
		}
		if err := s.ValidateModelRef(ctx, "no-tools", "high", llm.Requirements{Kind: llm.KindLLM, Tools: true}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("ValidateModelRef no-tools err = %v, want ErrNotFound", err)
		}
		if err := s.ValidateModelRef(ctx, "missing", "high", llm.Requirements{Kind: llm.KindLLM, Tools: true}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("ValidateModelRef missing err = %v, want ErrNotFound", err)
		}

		frozen, err := s.ResolveModel(ctx, ModelSelectOptions{
			Ref:            "plain",
			PinnedProvider: "p1",
			Needs:          llm.Requirements{Kind: llm.KindLLM, Tools: true},
		})
		if err != nil {
			t.Fatalf("ResolveModel p1/plain: %v", err)
		}

		counts := map[string]int{}
		for range 40 {
			if err := s.ValidateModelRef(ctx, "plain", "high", llm.Requirements{Kind: llm.KindLLM, Tools: true}); err != nil {
				t.Fatalf("ValidateModelRef inside weighted loop: %v", err)
			}
			ok, err := s.IsResolvedAvailable(ctx, frozen, llm.Requirements{Kind: llm.KindLLM, Tools: true})
			if err != nil || !ok {
				t.Fatalf("IsResolvedAvailable(matching) = (%v, %v), want (true, nil)", ok, err)
			}
			picked, err := s.SelectModel(ctx, "plain", llm.Requirements{Kind: llm.KindLLM, Tools: true})
			if err != nil {
				t.Fatalf("SelectModel: %v", err)
			}
			counts[picked.ProviderID]++
		}
		if counts["p1"] != 10 || counts["p2"] != 30 {
			t.Fatalf("ValidateModelRef / IsResolvedAvailable perturbed weighted counts: %v", counts)
		}

		for _, tc := range []struct {
			name   string
			mutate func(*llm.ResolvedModel)
		}{
			{"providerID", func(m *llm.ResolvedModel) { m.ProviderID = "p3" }},
			{"forwardID", func(m *llm.ResolvedModel) { m.ForwardID = "other-upstream" }},
			{"protocol", func(m *llm.ResolvedModel) { m.Protocol = llm.ProtocolCompletions }},
			{"baseURL", func(m *llm.ResolvedModel) { m.BaseURL = "https://changed.example.test/v1" }},
		} {
			copyFrozen := frozen
			tc.mutate(&copyFrozen)
			ok, err := s.IsResolvedAvailable(ctx, copyFrozen, llm.Requirements{Kind: llm.KindLLM, Tools: true})
			if err != nil || ok {
				t.Fatalf("IsResolvedAvailable mismatch %s = (%v, %v), want (false, nil)", tc.name, ok, err)
			}
		}

		if _, err := s.UpdateProvider(ctx, "p1", model.ProviderUpdate{Disabled: new(true)}); err != nil {
			t.Fatalf("disable p1: %v", err)
		}
		if ok, err := s.IsResolvedAvailable(ctx, frozen, llm.Requirements{Kind: llm.KindLLM, Tools: true}); err != nil || ok {
			t.Fatalf("IsResolvedAvailable with p1 disabled while p2 shares forwardID/protocol/baseURL = (%v, %v), want (false, nil)", ok, err)
		}
		if _, err := s.UpdateProvider(ctx, "p1", model.ProviderUpdate{Disabled: new(false)}); err != nil {
			t.Fatalf("re-enable p1: %v", err)
		}

		s.mu.Lock()
		done := make(chan error, 1)
		go func() {
			if err := s.ValidateModelRef(ctx, "plain", "high", llm.Requirements{Kind: llm.KindLLM, Tools: true}); err != nil {
				done <- err
				return
			}
			ok, err := s.IsResolvedAvailable(ctx, frozen, llm.Requirements{Kind: llm.KindLLM, Tools: true})
			if err != nil {
				done <- err
				return
			}
			if !ok {
				done <- errors.ErrInternal.New("expected available while ai.mu held")
				return
			}
			done <- nil
		}()
		select {
		case err := <-done:
			s.mu.Unlock()
			if err != nil {
				t.Fatalf("lock-free ValidateModelRef/IsResolvedAvailable while ai.mu held failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			s.mu.Unlock()
			t.Fatal("ValidateModelRef or IsResolvedAvailable blocked on ai.mu")
		}
	})
}
