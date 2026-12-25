// Package main implements genmodels, generating internal/llm/known_models.go from model catalog sources.
//
// Each source converts its catalog to shared entry values; sources are merged in order, with the first source for a model ID taking precedence.
// Later sources fill only missing windows, output limits, names, input categories, reasoning levels, and fast-mode capability.
// Generated data is only a baseline; provider model declarations can still override it at runtime.
//
// Usage:
//
//	go run ./scripts/genmodels/main.go                                              # Fetch all sources over the network.
//	go run ./scripts/genmodels/main.go openrouter=existing models.dev=api.json.gz   # Offline refresh from existing baseline + local models.dev snapshot.
package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/vibeidle/morning/internal/llm"
)

const targetFile = "internal/llm/known_models.go"

// source is a model catalog source.
type source struct {
	// name identifies the source for command-line file overrides and generated comments.
	name string
	// url is the network fetch address.
	url string
	// parse converts raw data to shared entries; ID is a logical name without a provider prefix.
	parse func(data []byte) ([]entry, error)
}

// sources is ordered by priority; append new sources to fill models or fields missing from earlier sources.
var sources = []source{
	{name: "openrouter", url: "https://openrouter.ai/api/v1/models", parse: parseOpenRouter},
	{name: "models.dev", url: "https://models.dev/api.json", parse: parseModelsDev},
}

// entry is source-neutral model data.
type entry struct {
	id              string
	name            string
	contextWindow   int64
	maxOutput       int64
	thinking        bool
	reasoningLevels []string
	fast            bool
	toolCalling     bool
	structured      bool
	inputModalities []string
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "genmodels: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	files := map[string]string{}
	for _, arg := range args {
		name, path, ok := strings.Cut(arg, "=")
		if !ok || !slices.ContainsFunc(sources, func(s source) bool { return s.name == name }) {
			return fmt.Errorf("argument %q must be <source>=<file>, source one of %s", arg, sourceNames())
		}
		files[name] = path
	}
	merged, stats, err := buildCatalog(files)
	if err != nil {
		return err
	}
	code := renderCatalog(merged)
	if err := os.WriteFile(targetFile, []byte(code), 0o644); err != nil {
		return err
	}
	fmt.Printf("Generated %s with %d models (%d with reasoningLevels, %d with fast, %d existing enriched by models.dev).\n",
		targetFile, len(merged), stats.withReasoningLevels, stats.withFast, stats.enrichedByModelsDev)
	return nil
}

type catalogStats struct {
	withReasoningLevels int
	withFast            int
	enrichedByModelsDev int
}

var datedSuffix = regexp.MustCompile(`(-\d{8}|-\d{4}-\d{2}-\d{2}|-\d{2}-\d{2}|-latest|@\d{8})$`)

// alignExistingID finds an already-merged entry matching id via exact match, version-dot normalization,
// or undated stem so models.dev entries enrich existing OpenRouter models without creating duplicates.
func alignExistingID(index map[string]int, id string) (int, bool) {
	if i, ok := index[id]; ok {
		return i, true
	}
	dotted := llm.VersionDots(id)
	if i, ok := index[dotted]; ok {
		return i, true
	}
	noDate := datedSuffix.ReplaceAllString(dotted, "")
	if noDate != dotted {
		if i, ok := index[noDate]; ok {
			return i, true
		}
	}
	return -1, false
}

func buildCatalog(files map[string]string) ([]entry, catalogStats, error) {
	var merged []entry
	index := map[string]int{}
	var stats catalogStats
	for sourceIdx, s := range sources {
		var (
			entries []entry
			err     error
		)
		if s.name == "openrouter" && files[s.name] == "existing" {
			fmt.Printf("%s: using existing internal/llm catalog baseline\n", s.name)
			entries = existingBaselineEntries()
		} else {
			data, loadErr := load(s, files[s.name])
			if loadErr != nil {
				return nil, stats, fmt.Errorf("%s: %w", s.name, loadErr)
			}
			entries, err = s.parse(data)
			if err != nil {
				return nil, stats, fmt.Errorf("%s: %w", s.name, err)
			}
		}
		for _, e := range entries {
			var (
				i  int
				ok bool
			)
			if sourceIdx == 0 {
				// Preserve every distinct ID and its limits in the primary source; only exact duplicates merge.
				i, ok = index[e.id]
			} else {
				i, ok = alignExistingID(index, e.id)
			}
			if ok {
				before := merged[i]
				merged[i] = fill(merged[i], e)
				if s.name == "models.dev" && (len(before.reasoningLevels) != len(merged[i].reasoningLevels) || before.fast != merged[i].fast) {
					stats.enrichedByModelsDev++
				}
				continue
			}
			index[e.id] = len(merged)
			merged = append(merged, e)
		}
		fmt.Printf("%s: %d models\n", s.name, len(entries))
	}
	slices.SortFunc(merged, func(a, b entry) int { return strings.Compare(a.id, b.id) })
	for _, e := range merged {
		if len(e.reasoningLevels) > 0 {
			stats.withReasoningLevels++
		}
		if e.fast {
			stats.withFast++
		}
	}
	return merged, stats, nil
}

func existingBaselineEntries() []entry {
	catalog := llm.Catalog()
	entries := make([]entry, 0, len(catalog))
	for _, m := range catalog {
		entries = append(entries, entry{
			id:              m.ID,
			name:            m.Name,
			contextWindow:   m.ContextWindow,
			maxOutput:       m.MaxOutputTokens,
			thinking:        m.Thinking,
			toolCalling:     m.ToolCalling,
			structured:      m.StructuredOutput,
			inputModalities: slices.Clone(m.InputModalities),
		})
	}
	return entries
}

func renderCatalog(merged []entry) string {
	var out strings.Builder
	out.WriteString("// Code generated by go run ./scripts/genmodels/main.go; DO NOT EDIT.\n")
	out.WriteString("//\n")
	out.WriteString("// Sources in priority order: " + sourceNames() + "; only compilable baseline data is included,\n")
	out.WriteString("// and provider model declarations take precedence over this table.\n\n")
	out.WriteString("package llm\n\n")
	out.WriteString("// knownModels contains built-in model data indexed by model ID.\n")
	out.WriteString("var knownModels = []ModelInfo{\n")
	for _, e := range merged {
		fmt.Fprintf(&out, "\t{ID: %q, Name: %q, Kind: %q, ContextWindow: %d, MaxOutputTokens: %d, Thinking: %t, ReasoningLevels: %s, Fast: %t, InputModalities: %s, Streaming: true, ToolCalling: %t, StructuredOutput: %t},\n",
			e.id, e.name, "llm", e.contextWindow, e.maxOutput, e.thinking, stringSliceLiteral(e.reasoningLevels), e.fast, modalityLiteral(e.inputModalities), e.toolCalling, e.structured)
	}
	out.WriteString("}\n")
	return out.String()
}

// fill supplies only fields missing from the higher-priority entry; boolean capabilities such as thinking/toolCalling/structured
// cannot distinguish unknown from unsupported and are not merged, while reasoningLevels and fast enrich existing entries.
func fill(have, more entry) entry {
	if have.name == "" {
		have.name = more.name
	}
	if have.contextWindow == 0 {
		have.contextWindow = more.contextWindow
	}
	if have.maxOutput == 0 {
		have.maxOutput = more.maxOutput
	}
	if len(have.inputModalities) == 0 {
		have.inputModalities = more.inputModalities
	}
	if have.thinking && len(have.reasoningLevels) == 0 && len(more.reasoningLevels) > 0 {
		have.reasoningLevels = more.reasoningLevels
	}
	if !have.fast && more.fast {
		have.fast = true
	}
	return have
}

func sourceNames() string {
	names := make([]string, 0, len(sources))
	for _, s := range sources {
		names = append(names, s.name)
	}
	return strings.Join(names, ", ")
}

// openRouterProviders lists source prefixes included in built-in data; other community or reseller entries are not logical model baselines.
var openRouterProviders = map[string]bool{
	"openai":     true,
	"anthropic":  true,
	"google":     true,
	"deepseek":   true,
	"meta-llama": true,
	"mistralai":  true,
	"x-ai":       true,
	"qwen":       true,
	"cohere":     true,
	"typesafe":   true,
}

func parseOpenRouter(data []byte) ([]entry, error) {
	var resp struct {
		Data []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			ContextLen   int64  `json:"context_length"`
			Architecture struct {
				InputModalities []string `json:"input_modalities"`
			} `json:"architecture"`
			TopProvider struct {
				MaxCompletionTokens int64 `json:"max_completion_tokens"`
			} `json:"top_provider"`
			SupportedParams []string `json:"supported_parameters"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("parse JSON: %w", err)
	}
	seen := make(map[string]bool)
	var entries []entry
	for _, m := range resp.Data {
		provider, bare, ok := strings.Cut(m.ID, "/")
		if !ok || !openRouterProviders[provider] || strings.Contains(bare, ":") || seen[bare] {
			continue
		}
		// Entries with neither a window nor an output limit have no usable data and are skipped.
		if m.ContextLen == 0 && m.TopProvider.MaxCompletionTokens == 0 {
			continue
		}
		seen[bare] = true
		entries = append(entries, entry{
			id:            bare,
			name:          llm.CleanModelName(m.Name),
			contextWindow: m.ContextLen,
			maxOutput:     m.TopProvider.MaxCompletionTokens,
			// response_format may support only json_object, as in the official DeepSeek API; only structured_outputs indicates JSON Schema.
			structured:      slices.Contains(m.SupportedParams, "structured_outputs"),
			thinking:        slices.Contains(m.SupportedParams, "reasoning") || slices.Contains(m.SupportedParams, "include_reasoning"),
			toolCalling:     slices.Contains(m.SupportedParams, "tools"),
			inputModalities: m.Architecture.InputModalities,
		})
	}
	return entries, nil
}

// modelsDevProviders lists direct official vendor namespaces imported from models.dev in deterministic order.
var modelsDevProviders = []string{
	"openai",
	"anthropic",
	"google",
	"deepseek",
	"xai",
	"mistral",
	"alibaba",
	"cohere",
}

type modelsDevProvider struct {
	Models map[string]modelsDevModel `json:"models"`
}

type modelsDevModel struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Type             string `json:"type"`
	Reasoning        bool   `json:"reasoning"`
	ReasoningOptions []struct {
		Type   string   `json:"type"`
		Values []string `json:"values"`
	} `json:"reasoning_options"`
	ToolCall         bool `json:"tool_call"`
	StructuredOutput bool `json:"structured_output"`
	Limit            struct {
		Context int64 `json:"context"`
		Output  int64 `json:"output"`
	} `json:"limit"`
	Modalities struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Experimental *struct {
		Modes map[string]struct {
			Provider *struct {
				Body map[string]any `json:"body"`
			} `json:"provider"`
		} `json:"modes"`
	} `json:"experimental"`
}

func parseModelsDev(data []byte) ([]entry, error) {
	var catalog map[string]modelsDevProvider
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil, fmt.Errorf("parse JSON: %w", err)
	}
	seen := make(map[string]bool)
	var entries []entry
	for _, vendor := range modelsDevProviders {
		p, ok := catalog[vendor]
		if !ok {
			continue
		}
		ids := make([]string, 0, len(p.Models))
		for id := range p.Models {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, rawID := range ids {
			m := p.Models[rawID]
			id := m.ID
			if id == "" {
				id = rawID
			}
			if strings.ContainsAny(id, "/:") {
				continue
			}
			if m.Type != "" && m.Type != "chat" && m.Type != "text" && m.Type != "llm" {
				continue
			}
			if m.Limit.Context == 0 && m.Limit.Output == 0 {
				continue
			}
			if len(m.Modalities.Output) > 0 && !slices.Contains(m.Modalities.Output, "text") {
				continue
			}
			normID := llm.VersionDots(id)
			// Skip dated snapshots if the undated sibling already exists in the same vendor map.
			if noDate := datedSuffix.ReplaceAllString(id, ""); noDate != id {
				if _, hasUndated := p.Models[noDate]; hasUndated {
					continue
				}
			}
			if seen[normID] {
				continue
			}
			seen[normID] = true
			entries = append(entries, entry{
				id:              normID,
				name:            llm.CleanModelName(m.Name),
				contextWindow:   m.Limit.Context,
				maxOutput:       m.Limit.Output,
				thinking:        m.Reasoning,
				reasoningLevels: modelsDevReasoningLevels(m),
				fast:            modelsDevHasFast(m),
				toolCalling:     m.ToolCall,
				structured:      m.StructuredOutput,
				inputModalities: normalizeModelsDevModalities(m.Modalities.Input),
			})
		}
	}
	return entries, nil
}

func modelsDevReasoningLevels(m modelsDevModel) []string {
	if !m.Reasoning {
		return nil
	}
	var effortValues []string
	hasToggleOrBudget := false
	for _, opt := range m.ReasoningOptions {
		switch strings.ToLower(strings.TrimSpace(opt.Type)) {
		case "effort":
			effortValues = append(effortValues, opt.Values...)
		case "toggle", "budget_tokens":
			hasToggleOrBudget = true
		}
	}
	if len(effortValues) > 0 {
		return llm.NormalizeReasoningLevels(effortValues)
	}
	if hasToggleOrBudget {
		return []string{"off", "low", "medium", "high"}
	}
	return nil
}

func modelsDevHasFast(m modelsDevModel) bool {
	if m.Experimental == nil {
		return false
	}
	fastMode, ok := m.Experimental.Modes["fast"]
	if !ok || fastMode.Provider == nil || len(fastMode.Provider.Body) == 0 {
		return false
	}
	if tier, _ := fastMode.Provider.Body["service_tier"].(string); strings.EqualFold(strings.TrimSpace(tier), "priority") {
		return true
	}
	if speed, _ := fastMode.Provider.Body["speed"].(string); strings.EqualFold(strings.TrimSpace(speed), "fast") {
		return true
	}
	return false
}

func normalizeModelsDevModalities(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "text":
			out = append(out, "text")
		case "image":
			out = append(out, "image")
		case "pdf", "file", "document":
			out = append(out, "file")
		case "audio":
			out = append(out, "audio")
		case "video":
			out = append(out, "video")
		}
	}
	return out
}

func stringSliceLiteral(items []string) string {
	if len(items) == 0 {
		return "nil"
	}
	quoted := make([]string, 0, len(items))
	for _, item := range items {
		quoted = append(quoted, fmt.Sprintf("%q", item))
	}
	return "[]string{" + strings.Join(quoted, ", ") + "}"
}

// modalityLiteral emits normalized input category literals in a fixed order for stable comparisons of generated output.
func modalityLiteral(modalities []string) string {
	known := make([]string, 0, len(modalities))
	for _, m := range supportedModalities {
		if slices.Contains(modalities, m) {
			known = append(known, m)
		}
	}
	return stringSliceLiteral(known)
}

// supportedModalities lists all model input categories, matching the OpenRouter vocabulary.
var supportedModalities = []string{"text", "image", "file", "audio", "video"}

func load(s source, file string) ([]byte, error) {
	if file != "" {
		fmt.Printf("%s: using file %s\n", s.name, file)
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(strings.ToLower(file), ".gz") {
			return gunzipBytes(raw)
		}
		return raw, nil
	}
	fmt.Printf("%s: fetching %s ...\n", s.name, s.url)
	resp, err := http.Get(s.url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func gunzipBytes(raw []byte) ([]byte, error) {
	r, err := gzip.NewReader(strings.NewReader(string(raw)))
	if err != nil {
		return nil, fmt.Errorf("gunzip: %w", err)
	}
	defer r.Close()
	return io.ReadAll(r)
}
