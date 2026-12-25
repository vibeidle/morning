package tool

import (
	"context"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
)

// Models manages model resources; HTTP and Chat share the same domain service.
type Models interface {
	AvailableModels(context.Context) ([]model.AvailableModel, error)
	Model(context.Context, string) (model.AvailableModel, error)
	Presets() []llm.Preset
	DiscoverModels(context.Context, model.DiscoveryInput) (model.Discovery, error)
	Providers(context.Context) ([]model.ModelProvider, error)
	CreateProvider(context.Context, string, model.ProviderInput) (model.ModelProvider, error)
	UpdateProvider(context.Context, string, model.ProviderUpdate) (model.ModelProvider, error)
	DeleteProvider(context.Context, string) error
	DefaultModel(context.Context) (string, error)
	SetDefaultModel(context.Context, string) error
	CheckModel(context.Context, string, string) (model.ModelCheck, error)
}

// ModelEntries manages independent providers and logical model capabilities without accessing raw credentials.
func ModelEntries(accounts Accounts, models Models) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("model.list", "List models and providers", "kind models (default) lists configured logical models with per-provider capabilities plus the built-in catalog IDs; kind model reads one modelID; kind providers lists providers with masked keys; kind presets lists provider presets (protocol, default URLs, whether a key is needed); kind discover asks saved providerID's upstream for its model list and marks new and removed declarations without saving.", true, true, 30, object(`"kind":`+enum("models", "model", "providers", "presets", "discover")+`,"modelID":{"type":"string"},"providerID":{"type":"string"}`), "llm", "providers", "presets", "capabilities", "discover", "catalog"), func(ctx context.Context, _ Access, in modelInput) (any, error) {
			if in.Kind != "model" && in.ModelID != "" || in.Kind != "discover" && in.ProviderID != "" {
				return nil, agenttool.ArgumentFailure("modelID applies to kind model and providerID to kind discover")
			}
			switch in.Kind {
			case "", "models":
				rows, err := models.AvailableModels(ctx)
				catalog := []catalogItem{}
				for _, m := range llm.Catalog() {
					catalog = append(catalog, catalogItem{ID: m.ID, Name: m.Name})
				}
				return struct {
					Items   []model.AvailableModel `json:"items"`
					Catalog []catalogItem          `json:"catalog"`
				}{rows, catalog}, err
			case "model":
				return models.Model(ctx, in.ModelID)
			case "providers":
				rows, err := models.Providers(ctx)
				if err != nil {
					return nil, err
				}
				out := []providerView{}
				for _, row := range rows {
					v, err := providerOutput(row)
					if err != nil {
						return nil, err
					}
					out = append(out, v)
				}
				return out, nil
			case "presets":
				out := []map[string]any{}
				for _, p := range models.Presets() {
					out = append(out, map[string]any{"id": p.ID, "name": p.Name, "protocol": p.Protocol, "baseURLs": p.BaseURLs, "keyRequired": p.KeyRequired})
				}
				return out, nil
			case "discover":
				if in.ProviderID == "" {
					return nil, agenttool.ArgumentFailure("discover needs providerID")
				}
				found, err := models.DiscoverModels(ctx, model.DiscoveryInput{ProviderID: in.ProviderID})
				if err != nil {
					return nil, err
				}
				items := []map[string]any{}
				for _, m := range found.Models {
					items = append(items, map[string]any{"modelID": m.Model.ID, "status": m.Status, "known": m.Known})
				}
				removed := []string{}
				for _, m := range found.Removed {
					removed = append(removed, m.ID)
				}
				return map[string]any{"models": items, "removed": removed}, nil
			}
			return nil, invalidOp(in.Kind)
		}),
		entry(accounts, builtin("model.check", "Check model connectivity", "Make one real call to modelID, which may incur a charge, with a 30-second timeout and no retry; providerID may select a disabled connection. Changes no configuration.", true, true, 35, object(`"modelID":{"type":"string"},"providerID":{"type":"string"}`, "modelID"), "test", "ping", "connectivity", "verify", "llm"), func(ctx context.Context, _ Access, in modelInput) (any, error) {
			if !llm.ValidModelID(in.ModelID) {
				return nil, agenttool.ArgumentFailure("Expected logical modelID")
			}
			if in.ProviderID != "" && !llm.ValidProviderID(in.ProviderID) {
				return nil, agenttool.ArgumentFailure("Invalid provider ID")
			}
			return models.CheckModel(ctx, in.ModelID, in.ProviderID)
		}),
		withAtomicLock(entry(accounts, builtin("model.provider", "Create, update or delete model provider", "op create adds provider id from a preset (see model.list kind presets; weight defaults to 1); op update changes only supplied fields, replacing models, headers and compat in full, and changing preset or baseURL makes the user re-enter the key; op delete clears defaultModelID automatically when the default model loses every candidate. Never accepts keys: ask the user to enter them on the Models page or through ask_user. models items are {modelID, upstreamModelID, name, contextWindow, maxOutputTokens, reasoning}.", false, true, 15, object(`"op":`+enum("create", "update", "delete")+`,"id":{"type":"string"},"preset":{"type":"string"},"name":{"type":"string"},"baseURL":{"type":"string"},"compat":{"type":"object"},"disabled":{"type":"boolean"},"weight":{"type":"integer","minimum":0},"headers":{"type":"array"},"models":{"type":"array"}`, "op", "id"), "llm", "openai", "anthropic", "endpoint", "provider", "configure"), func(ctx context.Context, _ Access, in providerInput) (any, error) {
			switch in.Op {
			case "create":
				preset, ok := llm.PresetFor(in.Preset)
				if !ok {
					return nil, agenttool.ArgumentFailure("Unknown provider preset")
				}
				v := model.ProviderInput{Preset: in.Preset, Compat: preset.Compat, Weight: 1, Headers: in.Headers, Models: in.Models}
				if in.Name != nil {
					v.Name = *in.Name
				}
				if in.BaseURL != nil {
					v.BaseURL = *in.BaseURL
				}
				if in.Compat != nil {
					v.Compat = *in.Compat
				}
				if in.Disabled != nil {
					v.Disabled = *in.Disabled
				}
				if in.Weight != nil {
					v.Weight = *in.Weight
				}
				row, err := models.CreateProvider(ctx, in.ID, v)
				if err != nil {
					return nil, err
				}
				return providerOutput(row)
			case "update":
				if in.Preset != "" {
					if _, ok := llm.PresetFor(in.Preset); !ok {
						return nil, agenttool.ArgumentFailure("Unknown provider preset")
					}
				}
				u := model.ProviderUpdate{Name: in.Name, Preset: nilIfEmpty(in.Preset), BaseURL: in.BaseURL, Compat: in.Compat, Disabled: in.Disabled, Weight: in.Weight}
				if in.Headers != nil {
					u.Headers = &in.Headers
				}
				if in.Models != nil {
					u.Models = &in.Models
				}
				if u == (model.ProviderUpdate{}) {
					return nil, agenttool.ArgumentFailure("update needs at least one field")
				}
				row, err := models.UpdateProvider(ctx, in.ID, u)
				if err != nil {
					return nil, err
				}
				return providerOutput(row)
			case "delete":
				if in.Preset != "" || in.Name != nil || in.BaseURL != nil || in.Compat != nil || in.Disabled != nil || in.Weight != nil || in.Headers != nil || in.Models != nil {
					return nil, agenttool.ArgumentFailure("delete takes id only")
				}
				return map[string]any{"id": in.ID, "deleted": true}, models.DeleteProvider(ctx, in.ID)
			}
			return nil, invalidOp(in.Op)
		}), models, "create", "update", "delete"),
	}
}

// providerView is a provider returned by management tools, with only a masked key.
type providerView struct {
	// ID is the reference name.
	ID string `json:"id"`
	// Name is the display name.
	Name string `json:"name"`
	// Preset is the provider preset.
	Preset string `json:"preset"`
	// Protocol is the protocol determined by the preset.
	Protocol string `json:"protocol"`
	// BaseURL is the upstream URL.
	BaseURL string `json:"baseURL"`
	// APIKey is the key mask; empty means unconfigured.
	APIKey string `json:"apiKey"`
	// Compat contains compatibility options.
	Compat llm.Compat `json:"compat"`
	// Disabled indicates disabled status.
	Disabled bool `json:"disabled"`
	// Weight is the routing weight.
	Weight int64 `json:"weight"`
	// Headers contains additional request headers.
	Headers []llm.Header `json:"headers"`
	// Models contains model declarations.
	Models []llm.ModelConfig `json:"models"`
	// Source is empty for UI-created providers or env for environment imports.
	Source string `json:"source"`
}

func providerOutput(row model.ModelProvider) (providerView, error) {
	v := providerView{ID: row.ID, Name: row.Name, Preset: row.Preset, Protocol: row.Protocol, BaseURL: row.BaseURL, APIKey: model.MaskKey(row.APIKey), Disabled: row.Disabled, Weight: row.Weight, Source: row.Source}
	var err error
	if v.Compat, err = row.Compat.Decode[llm.Compat](); err != nil {
		return v, err
	}
	if v.Headers, err = row.Headers.Decode[[]llm.Header](); err != nil {
		return v, err
	}
	v.Models, err = row.Models.Decode[[]llm.ModelConfig]()
	return v, err
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// catalogItem limits the built-in list in model.list to IDs and names so full capability metadata does not fill the conversation context.
type catalogItem struct {
	// ID is the logical model ID.
	ID string `json:"id"`
	// Name is the display name.
	Name string `json:"name"`
}

type modelInput struct {
	// Kind selects the model.list view.
	Kind string `json:"kind"`
	// ModelID is the logical model ID.
	ModelID string `json:"modelID"`
	// ProviderID optionally selects a provider.
	ProviderID string `json:"providerID"`
}

// providerInput holds shared creation and update tool arguments; omitted fields retain their old values on update.
type providerInput struct {
	// Op selects the model.provider action.
	Op string `json:"op"`
	// ID is the provider reference name.
	ID string `json:"id"`
	// Preset is the provider preset.
	Preset string `json:"preset"`
	// Name is the display name.
	Name *string `json:"name"`
	// BaseURL is the upstream URL; omission uses the preset default or preserves the current value.
	BaseURL *string `json:"baseURL"`
	// Compat is the complete compatibility configuration.
	Compat *llm.Compat `json:"compat"`
	// Disabled indicates disabled status.
	Disabled *bool `json:"disabled"`
	// Weight is the routing weight.
	Weight *int64 `json:"weight"`
	// Headers contains the complete request headers.
	Headers []llm.Header `json:"headers"`
	// Models contains the complete model declarations.
	Models []llm.ModelConfig `json:"models"`
}
