package ai

import (
	"cmp"
	"context"
	stderrors "errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Models assembles resolution input from independent resources without maintaining a second full configuration.
func (s *Service) Models(ctx context.Context) (llm.ModelsConfig, error) {
	cfg := llm.ModelsConfig{Providers: []llm.ProviderConfig{}}
	var err error
	cfg.Default, err = s.DefaultModel(ctx)
	if err != nil {
		return cfg, err
	}
	rows, err := s.store.ModelProviders(ctx)
	if err != nil {
		return cfg, err
	}
	for _, row := range rows {
		p, err := providerConfig(row)
		if err != nil {
			return cfg, err
		}
		cfg.Providers = append(cfg.Providers, p)
	}
	return cfg, nil
}

// ProviderKey returns the provider's current key for model request authentication headers; it never enters execution snapshots or logs.
// Keyless runs can use their frozen address; a saved key is never sent if the snapshot URL or protocol differs from the current one.
func (s *Service) ProviderKey(ctx context.Context, m llm.ResolvedModel) (string, error) {
	if m.ProviderID == "" {
		return "", nil
	}
	row, err := s.store.ModelProvider(ctx, m.ProviderID)
	if err != nil {
		return "", err
	}
	if row.APIKey != "" && (row.BaseURL != m.BaseURL || row.Protocol != m.Protocol) {
		return "", errors.ErrConflict.New("Provider address changed after this execution resolved its model; the current key is not sent to the previous address")
	}
	return row.APIKey, nil
}

// DefaultModel returns the business default model; empty means unconfigured.
func (s *Service) DefaultModel(ctx context.Context) (string, error) {
	if s.settings == nil {
		return "", nil
	}
	value, err := s.settings.Get(ctx, "defaultModelID")
	if errors.Is(err, errors.ErrNotFound) {
		return "", nil
	}
	return value, err
}

// SetDefaultModel updates only the default reference, leaving saved Automation configurations and in-flight Runs unchanged.
func (s *Service) SetDefaultModel(ctx context.Context, id string) error {
	unlock := s.lockMu(ctx)
	defer unlock()
	if id != "" && !llm.ValidModelID(id) {
		return errors.ErrInvalidArgument.New("Default model must be a logical model ID")
	}
	cfg, err := s.Models(ctx)
	if err != nil {
		return err
	}
	cfg.Default = id
	if err := cfg.Validate(); err != nil {
		return err
	}
	return s.settings.Set(ctx, "defaultModelID", id, "Default logical model for new executions")
}

// Providers returns independent provider resources.
func (s *Service) Providers(ctx context.Context) ([]model.ModelProvider, error) {
	return s.store.ModelProviders(ctx)
}

// Provider reads the specified connection.
func (s *Service) Provider(ctx context.Context, id string) (model.ModelProvider, error) {
	if !llm.ValidProviderID(id) {
		return model.ModelProvider{}, errors.ErrInvalidArgument.New("Invalid provider ID")
	}
	return s.store.ModelProvider(ctx, id)
}

func providerConfig(row model.ModelProvider) (llm.ProviderConfig, error) {
	p := llm.ProviderConfig{ID: row.ID, Name: row.Name, Preset: row.Preset, Protocol: row.Protocol, BaseURL: row.BaseURL, HasKey: row.APIKey != "", Disabled: row.Disabled, Weight: row.Weight}
	var err error
	if p.Compat, err = row.Compat.Decode[llm.Compat](); err != nil {
		return p, err
	}
	if p.Headers, err = row.Headers.Decode[[]llm.Header](); err != nil {
		return p, err
	}
	p.Models, err = row.Models.Decode[[]llm.ModelConfig]()
	return p, err
}

// providerRow assembles an entity from input; the preset determines the protocol and supplies its default URL when omitted.
func providerRow(id string, in model.ProviderInput, key string) (model.ModelProvider, llm.ProviderConfig, error) {
	preset, ok := llm.PresetFor(in.Preset)
	if !ok {
		return model.ModelProvider{}, llm.ProviderConfig{}, errors.ErrInvalidArgument.New("Unknown provider preset")
	}
	if in.BaseURL == "" && len(preset.BaseURLs) > 0 {
		in.BaseURL = preset.BaseURLs[0]
	}
	in.BaseURL = llm.NormalizeBaseURL(in.BaseURL, preset.ID)
	if in.APIKey != nil {
		key = strings.TrimSpace(*in.APIKey)
	}
	if in.Headers == nil {
		in.Headers = []llm.Header{}
	}
	if in.Models == nil {
		in.Models = []llm.ModelConfig{}
	}
	row := model.ModelProvider{ID: id, Name: cmp.Or(strings.TrimSpace(in.Name), preset.Name), Preset: preset.ID, Protocol: preset.Protocol, BaseURL: strings.TrimSpace(in.BaseURL), APIKey: key, Disabled: in.Disabled, Weight: in.Weight}
	var err error
	if row.Compat, err = sqltype.EncodeJSON(in.Compat); err != nil {
		return row, llm.ProviderConfig{}, err
	}
	if row.Headers, err = sqltype.EncodeJSON(in.Headers); err != nil {
		return row, llm.ProviderConfig{}, err
	}
	if row.Models, err = sqltype.EncodeJSON(in.Models); err != nil {
		return row, llm.ProviderConfig{}, err
	}
	p, err := providerConfig(row)
	return row, p, err
}

// providerInput returns all writable fields of a saved provider, keeping its key unchanged.
func providerInput(p llm.ProviderConfig) model.ProviderInput {
	return model.ProviderInput{Name: p.Name, Preset: p.Preset, BaseURL: p.BaseURL, Compat: p.Compat, Disabled: p.Disabled, Weight: p.Weight, Headers: p.Headers, Models: p.Models}
}

// CreateProvider creates a provider without overwriting a duplicate reference name.
// When no instance default model is configured yet, it selects the provider's first executable tool-calling LLM model
// (or falls back to its first executable LLM model).
func (s *Service) CreateProvider(ctx context.Context, id string, in model.ProviderInput) (model.ModelProvider, error) {
	unlock := s.lockMu(ctx)
	defer unlock()
	row, err := s.saveProvider(ctx, id, in, nil, "")
	if err != nil {
		return row, err
	}
	if err := s.maybeAutoSetDefaultModel(ctx, row); err != nil {
		if rollbackErr := s.store.DeleteModelProvider(context.WithoutCancel(ctx), row.ID); rollbackErr != nil {
			err = stderrors.Join(err, rollbackErr)
		}
		s.routes = nil
		return model.ModelProvider{}, err
	}
	return row, nil
}

func (s *Service) maybeAutoSetDefaultModel(ctx context.Context, row model.ModelProvider) error {
	current, err := s.DefaultModel(ctx)
	if err != nil || current != "" {
		return err
	}
	if row.Disabled || row.Weight == 0 {
		return nil
	}
	p, err := providerConfig(row)
	if err != nil {
		return err
	}
	cfg, err := s.Models(ctx)
	if err != nil {
		return err
	}
	fallback := ""
	for _, m := range p.Models {
		resolved, err := cfg.ProviderModel(p, m)
		if err != nil || resolved.Info.Kind != llm.KindLLM {
			continue
		}
		if _, err := cfg.Candidates(m.ID, llm.Requirements{Kind: llm.KindLLM}); err != nil {
			continue
		}
		if resolved.Info.ToolCalling {
			return s.settings.Set(ctx, "defaultModelID", m.ID, "Default logical model for new executions")
		}
		if fallback == "" {
			fallback = m.ID
		}
	}
	if fallback != "" {
		return s.settings.Set(ctx, "defaultModelID", fallback, "Default logical model for new executions")
	}
	return nil
}

// validateConfigWithDefaultCleanup validates cfg; when cfg.Default is set and loses all executable LLM candidates
// (ErrNotFound), it clears cfg.Default, validates the remaining configuration, and reports clearDefault=true so the
// caller persists both changes atomically. Any other validation error is returned unchanged without clearing default.
func validateConfigWithDefaultCleanup(cfg llm.ModelsConfig) (clearDefault bool, err error) {
	if cfg.Default != "" {
		if _, candErr := cfg.Candidates(cfg.Default, llm.Requirements{Kind: llm.KindLLM}); candErr != nil {
			if errors.Is(candErr, errors.ErrNotFound) {
				cfg.Default = ""
				clearDefault = true
			} else {
				return false, candErr
			}
		}
	}
	if err := cfg.Validate(); err != nil {
		return false, err
	}
	return clearDefault, nil
}

// saveProvider validates the complete configuration before saving; an empty old means creation. The caller holds s.mu.
// Changing the preset or URL requires replacing or explicitly clearing any saved key; it belongs to the original upstream.
func (s *Service) saveProvider(ctx context.Context, id string, in model.ProviderInput, old *model.ModelProvider, source string) (model.ModelProvider, error) {
	cfg, err := s.Models(ctx)
	if err != nil {
		return model.ModelProvider{}, err
	}
	key := ""
	if old != nil {
		key = old.APIKey
	}
	row, p, err := providerRow(id, in, key)
	if err != nil {
		return row, err
	}
	if old != nil && in.APIKey == nil && old.APIKey != "" && (row.Preset != old.Preset || row.BaseURL != llm.NormalizeBaseURL(old.BaseURL, old.Preset)) {
		return row, errors.ErrInvalidArgument.New("Changing the provider preset or baseURL requires entering the API key again or clearing it")
	}
	row.Source = source
	index := slices.IndexFunc(cfg.Providers, func(v llm.ProviderConfig) bool { return v.ID == id })
	switch {
	case old == nil && index >= 0:
		return row, errors.ErrConflict.New("Provider ID already exists")
	case index >= 0:
		cfg.Providers[index] = p
	default:
		cfg.Providers = append(cfg.Providers, p)
	}
	clearDefault := false
	if old == nil {
		if err := cfg.Validate(); err != nil {
			return row, err
		}
	} else {
		clearDefault, err = validateConfigWithDefaultCleanup(cfg)
		if err != nil {
			return row, err
		}
	}
	now := sqltype.NormalizeTime(time.Now())
	row.UpdatedAt = now
	if old == nil {
		row.CreatedAt = now
		err = s.store.CreateModelProvider(ctx, &row)
	} else {
		row.CreatedAt = old.CreatedAt
		if clearDefault {
			err = s.store.UpdateModelProviderClearingDefault(ctx, &row)
		} else {
			err = s.store.UpdateModelProvider(ctx, &row)
		}
	}
	if err != nil {
		return row, err
	}
	db.RunAfterCommit(ctx, func() {
		s.routes = nil
	})
	return s.store.ModelProvider(ctx, id)
}

// UpdateProvider updates supplied fields; if the change leaves the default model without executable candidates,
// defaultModelID is cleared atomically. Connection fields imported from the environment are read-only.
// Changing presets resets compatibility options; changing protocols also drops protocol-specific model settings unless the update supplies replacements.
func (s *Service) UpdateProvider(ctx context.Context, id string, u model.ProviderUpdate) (model.ModelProvider, error) {
	unlock := s.lockMu(ctx)
	defer unlock()
	row, err := s.Provider(ctx, id)
	if err != nil {
		return row, err
	}
	if row.Source == "env" && (u.Preset != nil || u.BaseURL != nil || u.APIKey != nil) {
		return row, errors.ErrInvalidArgument.New("Provider imported from MORNING_MODEL_PROVIDERS: change preset, baseURL and apiKey in the environment")
	}
	p, err := providerConfig(row)
	if err != nil {
		return row, err
	}
	in := providerInput(p)
	if u.Name != nil {
		if strings.TrimSpace(*u.Name) == "" {
			return row, errors.ErrInvalidArgument.New("Provider name cannot be empty")
		}
		in.Name = *u.Name
	}
	if u.Preset != nil && *u.Preset != in.Preset {
		preset, ok := llm.PresetFor(*u.Preset)
		if !ok {
			return row, errors.ErrInvalidArgument.New("Unknown provider preset")
		}
		if preset.Protocol != p.Protocol {
			in.Models = protocolNeutral(in.Models)
		}
		in.Preset, in.Compat = preset.ID, preset.Compat
	}
	if u.BaseURL != nil {
		in.BaseURL = *u.BaseURL
	}
	in.APIKey = u.APIKey
	if u.Compat != nil {
		in.Compat = *u.Compat
	}
	if u.Disabled != nil {
		in.Disabled = *u.Disabled
	}
	if u.Weight != nil {
		in.Weight = *u.Weight
	}
	if u.Headers != nil {
		in.Headers = *u.Headers
	}
	if u.Models != nil {
		in.Models = *u.Models
	}
	return s.saveProvider(ctx, id, in, &row, row.Source)
}

// DeleteProvider physically deletes a provider; if it was the last executable candidate for defaultModelID,
// defaultModelID is cleared atomically. Providers imported from the environment are recreated on the next startup.
func (s *Service) DeleteProvider(ctx context.Context, id string) error {
	unlock := s.lockMu(ctx)
	defer unlock()
	if _, err := s.Provider(ctx, id); err != nil {
		return err
	}
	cfg, err := s.Models(ctx)
	if err != nil {
		return err
	}
	cfg.Providers = slices.DeleteFunc(cfg.Providers, func(p llm.ProviderConfig) bool { return p.ID == id })
	clearDefault, err := validateConfigWithDefaultCleanup(cfg)
	if err != nil {
		return err
	}
	if clearDefault {
		err = s.store.DeleteModelProviderClearingDefault(ctx, id)
	} else {
		err = s.store.DeleteModelProvider(ctx, id)
	}
	if err == nil {
		db.RunAfterCommit(ctx, func() {
			s.routes = nil
		})
	}
	return err
}

// ProviderSeed is a provider from environment variables, imported by ID.
type ProviderSeed struct {
	ID      string
	Preset  string
	Name    string
	BaseURL string
	APIKey  string
	Models  []string
}

// ImportProviders imports environment providers by ID on every startup: create missing ones, otherwise overwrite preset, URL, and key while preserving any existing name,
// and add missing models listed in the environment. Preserve models added and capabilities edited in the UI. Identical configurations cause no writes.
// Previously imported providers absent from the environment are retained and become managed through the UI.
func (s *Service) ImportProviders(ctx context.Context, seeds []ProviderSeed) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	for _, seed := range seeds {
		if seen[seed.ID] {
			return errors.ErrInvalidArgument.New("MORNING_MODEL_PROVIDERS contains duplicate provider IDs")
		}
		seen[seed.ID] = true
		preset, ok := llm.PresetFor(seed.Preset)
		if !ok {
			return errors.ErrInvalidArgument.Newf("MORNING_MODEL_PROVIDERS provider %q has an unknown preset", seed.ID)
		}
		row, err := s.store.ModelProvider(ctx, seed.ID)
		if err != nil && !errors.Is(err, errors.ErrNotFound) {
			return err
		}
		key := seed.APIKey
		in := model.ProviderInput{Name: seed.Name, Preset: seed.Preset, BaseURL: seed.BaseURL, APIKey: &key, Compat: preset.Compat, Weight: 1}
		var old *model.ModelProvider
		if err == nil {
			p, err := providerConfig(row)
			if err != nil {
				return err
			}
			current := providerInput(p)
			in.Compat, in.Disabled, in.Weight, in.Headers, in.Models = current.Compat, current.Disabled, current.Weight, current.Headers, current.Models
			if preset.ID != p.Preset {
				in.Compat = preset.Compat
			}
			if preset.Protocol != p.Protocol {
				in.Models = protocolNeutral(in.Models)
			}
			in.Name = cmp.Or(current.Name, seed.Name)
			old = &row
		}
		taken := modelIDs(in.Models)
		for _, id := range seed.Models {
			if !slices.ContainsFunc(in.Models, func(m llm.ModelConfig) bool { return m.ID == id || m.ForwardID == id }) {
				in.Models = append(in.Models, suggestedModel(id, taken))
			}
		}
		if old != nil && unchanged(*old, in, preset) {
			continue
		}
		if _, err := s.saveProvider(ctx, seed.ID, in, old, "env"); err != nil {
			return errors.Wrap(err, "import MORNING_MODEL_PROVIDERS provider "+seed.ID)
		}
	}
	rows, err := s.store.ModelProviders(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Source != "env" || seen[row.ID] {
			continue
		}
		row.Source, row.UpdatedAt = "", sqltype.NormalizeTime(time.Now())
		if err := s.store.UpdateModelProvider(ctx, &row); err != nil {
			return err
		}
	}
	return nil
}

// protocolNeutral removes structured output modes and provider parameters specific to the old protocol so the new protocol can infer them.
func protocolNeutral(models []llm.ModelConfig) []llm.ModelConfig {
	out := slices.Clone(models)
	for i := range out {
		out[i].SchemaMode, out[i].Parameters = "", []llm.ModelParameter{}
	}
	return out
}

// unchanged reports whether an environment import would change the saved provider.
func unchanged(row model.ModelProvider, in model.ProviderInput, preset llm.Preset) bool {
	next, _, err := providerRow(row.ID, in, row.APIKey)
	if err != nil {
		return false
	}
	return row.Source == "env" && row.Name == next.Name && row.Preset == preset.ID && row.BaseURL == next.BaseURL && row.APIKey == next.APIKey && string(row.Models.Bytes()) == string(next.Models.Bytes()) && string(row.Compat.Bytes()) == string(next.Compat.Bytes())
}

// suggestedModel suggests a model declaration by upstream name, preserving valid upstream IDs verbatim (with empty ForwardID)
// so catalog matching decorates capabilities without rewriting IDs. Only invalid upstream strings are minimally sanitized,
// and collisions with taken IDs append -2/-3 while preserving the exact upstream ID in ForwardID.
func suggestedModel(upstream string, taken map[string]bool) llm.ModelConfig {
	base := llm.SuggestedModelID(upstream)
	id := base
	for i := 2; taken[id]; i++ {
		id = base + "-" + strconv.Itoa(i)
	}
	taken[id] = true
	m := llm.ModelConfig{ID: id, ForwardID: upstream}
	if m.ForwardID == m.ID {
		m.ForwardID = ""
	}
	return m
}

// modelIDs returns declared logical names so new model suggestions can avoid them.
func modelIDs(models []llm.ModelConfig) map[string]bool {
	taken := make(map[string]bool, len(models))
	for _, m := range models {
		taken[m.ID] = true
	}
	return taken
}

// Presets returns built-in provider presets.
func (s *Service) Presets() []llm.Preset { return llm.Presets() }

func applyUpstreamMetadata(m *llm.ModelConfig, u llm.UpstreamModel, known bool, knownInfo llm.ModelInfo) {
	if u.ReasoningLevels != nil && m.ReasoningLevels == nil {
		levels := slices.Clone(*u.ReasoningLevels)
		m.ReasoningLevels = &levels
	}
	if u.Fast != nil && m.Fast == nil {
		v := *u.Fast
		m.Fast = &v
	}
	if known {
		if knownInfo.ContextWindow == 0 && u.ContextWindow > 0 && m.ContextWindow == 0 {
			m.ContextWindow = u.ContextWindow
		}
		if knownInfo.MaxOutputTokens == 0 && u.MaxOutputTokens > 0 && m.MaxOutputTokens == 0 {
			m.MaxOutputTokens = u.MaxOutputTokens
		}
		return
	}
	if u.Name != "" && m.Name == "" {
		m.Name = u.Name
	}
	if u.ContextWindow > 0 && m.ContextWindow == 0 {
		m.ContextWindow = u.ContextWindow
	}
	if u.MaxOutputTokens > 0 && m.MaxOutputTokens == 0 {
		m.MaxOutputTokens = u.MaxOutputTokens
	}
	if u.Thinking != nil && m.Thinking == nil {
		v := *u.Thinking
		m.Thinking = &v
	}
	if u.InputModalities != nil && m.InputModalities == nil {
		mods := slices.Clone(*u.InputModalities)
		m.InputModalities = &mods
	}
	if u.ToolCalling != nil && m.ToolCalling == nil {
		v := *u.ToolCalling
		m.ToolCalling = &v
	}
}

// DiscoverModels compares the upstream model list with local configuration using read-only GET requests, without calling the generation endpoint.
// A saved key cannot be reused for a different URL or preset. LocalMagpie probes the fixed local Magpie address without using any saved provider key.
func (s *Service) DiscoverModels(ctx context.Context, in model.DiscoveryInput) (model.Discovery, error) {
	result := model.Discovery{Models: []model.DiscoveredModel{}, Removed: []llm.ModelConfig{}}
	var saved []llm.ModelConfig
	key := ""
	if in.Models != nil {
		saved = *in.Models
	}
	discoverCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var (
		preset         llm.Preset
		upstream       []llm.UpstreamModel
		err            error
		existingPreset string
		existingCompat *llm.Compat
	)
	switch {
	case in.LocalMagpie:
		found, detectErr := s.client.DiscoverLocalMagpie(discoverCtx)
		if detectErr != nil {
			return result, detectErr
		}
		preset, _ = llm.PresetFor(found.DetectedPreset)
		in.BaseURL = found.DetectedBaseURL
		result.DetectedPreset = found.DetectedPreset
		result.DetectedBaseURL = found.DetectedBaseURL
		upstream = found.Models
	default:
		if in.ProviderID != "" {
			row, err := s.Provider(ctx, in.ProviderID)
			if err != nil {
				return result, err
			}
			p, err := providerConfig(row)
			if err != nil {
				return result, err
			}
			existingPreset = p.Preset
			compat := p.Compat
			existingCompat = &compat
			in.Preset = cmp.Or(in.Preset, p.Preset)
			rawBase := cmp.Or(strings.TrimSpace(in.BaseURL), p.BaseURL)
			normalizedBase := llm.NormalizeBaseURL(rawBase, in.Preset)
			if in.Models == nil {
				saved = p.Models
			}
			if in.APIKey == nil && row.APIKey != "" && (in.Preset != p.Preset || normalizedBase != llm.NormalizeBaseURL(p.BaseURL, p.Preset)) {
				return result, errors.ErrInvalidArgument.New("Discovering a different preset or baseURL requires entering the API key")
			}
			in.BaseURL = rawBase
			key = row.APIKey
		}
		if in.APIKey != nil {
			key = strings.TrimSpace(*in.APIKey)
		}
		if in.Preset == "auto" {
			found, detectErr := s.client.AutoDiscover(discoverCtx, in.BaseURL, key)
			if detectErr != nil {
				return result, detectErr
			}
			var ok bool
			preset, ok = llm.PresetFor(found.DetectedPreset)
			if !ok {
				return result, errors.ErrInvalidArgument.New("Unknown provider preset")
			}
			in.BaseURL = found.DetectedBaseURL
			result.DetectedPreset = found.DetectedPreset
			result.DetectedBaseURL = found.DetectedBaseURL
			upstream = found.Models
		} else {
			var ok bool
			preset, ok = llm.PresetFor(in.Preset)
			if !ok {
				return result, errors.ErrInvalidArgument.New("Unknown provider preset")
			}
			if in.BaseURL == "" && len(preset.BaseURLs) > 0 {
				in.BaseURL = preset.BaseURLs[0]
			}
			in.BaseURL = llm.NormalizeBaseURL(in.BaseURL, preset.ID)
			probe := llm.ProviderConfig{ID: "probe", Preset: preset.ID, Protocol: preset.Protocol, BaseURL: in.BaseURL}
			if err := probe.Validate(); err != nil {
				return result, err
			}
			upstream, err = s.client.Discover(discoverCtx, preset, in.BaseURL, key)
			if err != nil {
				return result, err
			}
			result.DetectedPreset = preset.ID
			result.DetectedBaseURL = in.BaseURL
		}
	}

	compat := preset.Compat
	if existingCompat != nil && preset.ID == existingPreset {
		compat = *existingCompat
	}
	probe := llm.ProviderConfig{ID: "probe", Preset: preset.ID, Protocol: preset.Protocol, BaseURL: in.BaseURL, Compat: compat}
	present := map[string]bool{}
	taken := modelIDs(saved)
	for _, u := range upstream {
		present[u.ID] = true
		item := model.DiscoveredModel{Upstream: u, Status: "existing"}
		index := slices.IndexFunc(saved, func(m llm.ModelConfig) bool { return cmp.Or(m.ForwardID, m.ID) == u.ID })
		if index >= 0 {
			item.Model = saved[index]
		} else {
			item.Status, item.Model = "new", suggestedModel(u.ID, taken)
		}
		knownInfo, known := llm.CatalogMatch(u.ID)
		item.Known = known
		applyUpstreamMetadata(&item.Model, u, known, knownInfo)
		if resolved, err := (llm.ModelsConfig{}).ProviderModel(probe, item.Model); err == nil {
			item.Info = resolved.Info
		} else {
			item.Info = llm.Info(item.Model.ID)
		}
		result.Models = append(result.Models, item)
	}
	for _, m := range saved {
		if !present[cmp.Or(m.ForwardID, m.ID)] {
			result.Removed = append(result.Removed, m)
		}
	}
	return result, nil
}

// AvailableModels aggregates declared logical models without probing upstreams.
func (s *Service) AvailableModels(ctx context.Context) ([]model.AvailableModel, error) {
	cfg, err := s.Models(ctx)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, p := range cfg.Providers {
		for _, m := range p.Models {
			ids = append(ids, m.ID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	result := make([]model.AvailableModel, 0, len(ids))
	for _, id := range ids {
		item, err := modelInfo(cfg, id)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

// modelInfo uses the first resolved connection's kind and capabilities for models not in the built-in catalog.
func modelInfo(cfg llm.ModelsConfig, id string) (model.AvailableModel, error) {
	item := model.AvailableModel{Info: llm.Info(id), Providers: []model.ModelConnection{}}
	for _, p := range cfg.Providers {
		for _, m := range p.Models {
			if m.ID == id {
				r, err := cfg.ProviderModel(p, m)
				if err != nil {
					return item, err
				}
				item.Providers = append(item.Providers, model.ModelConnection{ProviderID: p.ID, ProviderName: p.Name, Disabled: p.Disabled, Weight: p.Weight, Info: r.Info})
			}
		}
	}
	if item.Info.Kind == "" && len(item.Providers) > 0 {
		item.Info = item.Providers[0].Info
	}
	return item, nil
}

// Model reads model metadata from the built-in catalog or provider declarations.
func (s *Service) Model(ctx context.Context, id string) (model.AvailableModel, error) {
	if !llm.ValidModelID(id) {
		return model.AvailableModel{}, errors.ErrInvalidArgument.New("Invalid model ID")
	}
	cfg, err := s.Models(ctx)
	if err != nil {
		return model.AvailableModel{}, err
	}
	item, err := modelInfo(cfg, id)
	if err != nil {
		return item, err
	}
	if len(item.Providers) == 0 && item.Info.Kind == "" {
		return item, errors.ErrNotFound
	}
	return item, nil
}

// routeKey distinguishes capability requirements so alternating candidate sets do not repeatedly reset accumulated weights.
type routeKey struct {
	modelID string
	needs   llm.Requirements
}

type weightedRoute struct {
	weights []int64
	ids     []string
	current []int64
}

// ModelSelectOptions aliases model.ModelSelectOptions for callers using the ai package directly.
type ModelSelectOptions = model.ModelSelectOptions

// ResolveModel selects an executable model under s.lockMu with optional provider pinning and weighted routing,
// releases the lock before returning, and applies execution preferences onto the resolved snapshot.
func (s *Service) ResolveModel(ctx context.Context, opts ModelSelectOptions) (llm.ResolvedModel, error) {
	resolved, err := s.selectModelWithPin(ctx, opts.Ref, opts.PinnedProvider, opts.Needs)
	if err != nil {
		return llm.ResolvedModel{}, err
	}
	return llm.ApplyExecutionPreferences(resolved, opts.Preferences), nil
}

// ValidateModelRef validates reasoning syntax and, when ref is non-empty, checks that an executable candidate exists
// without acquiring s.mu (preventing SQLite WriteTx -> ai.mu AB-BA deadlocks) and without advancing weighted routing state.
// Thinking capability is intentionally not enforced here; non-thinking models degrade reasoning safely at execution time.
func (s *Service) ValidateModelRef(ctx context.Context, ref, reasoning string, needs llm.Requirements) error {
	if !llm.ValidReasoning(reasoning) {
		return errors.ErrInvalidArgument.New("Reasoning must be empty, off, minimal, low, medium, high, xhigh or max")
	}
	if ref == "" {
		return nil
	}
	cfg, err := s.Models(ctx)
	if err != nil {
		return err
	}
	_, err = cfg.Candidates(ref, needs)
	return err
}

// IsResolvedAvailable reports whether frozen still matches a live executable candidate satisfying needs
// by exact ProviderID, ForwardID, Protocol, and BaseURL without acquiring s.mu or advancing weighted routing state.
func (s *Service) IsResolvedAvailable(ctx context.Context, frozen llm.ResolvedModel, needs llm.Requirements) (bool, error) {
	cfg, err := s.Models(ctx)
	if err != nil {
		return false, err
	}
	candidates, err := cfg.Candidates(frozen.ModelID, needs)
	if err != nil {
		return false, nil
	}
	return slices.ContainsFunc(candidates, func(candidate llm.ResolvedModel) bool {
		return candidate.ProviderID == frozen.ProviderID &&
			candidate.ForwardID == frozen.ForwardID &&
			candidate.Protocol == frozen.Protocol &&
			candidate.BaseURL == frozen.BaseURL
	}), nil
}

// SelectModel filters by capability and selects by weight when launching a Run; configuration-only validation does not call this method.
func (s *Service) SelectModel(ctx context.Context, ref string, needs llm.Requirements) (llm.ResolvedModel, error) {
	return s.selectModelWithPin(ctx, ref, "", needs)
}

func (s *Service) selectModelWithPin(ctx context.Context, ref, pinnedProvider string, needs llm.Requirements) (llm.ResolvedModel, error) {
	unlock := s.lockMu(ctx)
	defer unlock()
	cfg, err := s.Models(ctx)
	if err != nil {
		return llm.ResolvedModel{}, err
	}
	candidates, err := cfg.Candidates(ref, needs)
	if err != nil {
		return llm.ResolvedModel{}, err
	}
	if pinnedProvider != "" {
		for _, candidate := range candidates {
			if candidate.ProviderID == pinnedProvider {
				return candidate, nil
			}
		}
	}
	return s.selectCandidate(cfg, candidates, needs), nil
}

// Decide answers one pre-analysis question for a message Automation's decision gate.
// The reference may select a decision model (systemone) or a regular llm model (as a substitute); empty uses the instance default.
// The resolved model kind determines the call path; the consumer lets work proceed on call failure.
func (s *Service) Decide(ctx context.Context, modelID, instructions string, state map[string]string) (llm.Decision, error) {
	s.mu.Lock()
	cfg, err := s.Models(ctx)
	var resolved llm.ResolvedModel
	if err == nil {
		resolved, err = s.selectModel(cfg, modelID, llm.Requirements{})
	}
	s.mu.Unlock()
	if err != nil {
		return llm.Decision{}, err
	}
	return s.DecideResolved(ctx, resolved, instructions, state)
}

// DecideResolved uses already frozen model parameters for a recorded method call.
func (s *Service) DecideResolved(ctx context.Context, resolved llm.ResolvedModel, instructions string, state map[string]string) (llm.Decision, error) {
	if resolved.Info.Kind == llm.KindDecision {
		return s.client.Decide(ctx, resolved, state, instructions)
	}
	return s.client.Score(ctx, resolved, state, instructions)
}

func (s *Service) selectModel(cfg llm.ModelsConfig, ref string, needs llm.Requirements) (llm.ResolvedModel, error) {
	candidates, err := cfg.Candidates(ref, needs)
	if err != nil {
		return llm.ResolvedModel{}, err
	}
	return s.selectCandidate(cfg, candidates, needs), nil
}

func (s *Service) selectCandidate(cfg llm.ModelsConfig, candidates []llm.ResolvedModel, needs llm.Requirements) llm.ResolvedModel {
	if len(candidates) == 1 {
		return candidates[0]
	}
	ids := []string{}
	weights := []int64{}
	for _, c := range candidates {
		ids = append(ids, c.ProviderID)
		for _, p := range cfg.Providers {
			if p.ID == c.ProviderID {
				weights = append(weights, p.Weight)
				break
			}
		}
	}
	if s.routes == nil {
		s.routes = make(map[routeKey]*weightedRoute)
	}
	key := routeKey{modelID: candidates[0].Info.ID, needs: needs}
	state := s.routes[key]
	if state == nil || !slices.Equal(ids, state.ids) || !slices.Equal(weights, state.weights) {
		state = &weightedRoute{ids: ids, weights: weights, current: make([]int64, len(ids))}
		s.routes[key] = state
	}
	var total int64
	best := 0
	for i, w := range weights {
		state.current[i] += w
		total += w
		if state.current[i] > state.current[best] {
			best = i
		}
	}
	state.current[best] -= total
	return candidates[best]
}

// CheckModel sends one minimal model request; an explicit providerID can check a disabled or zero-weight connection.
// It probes a resolved decision model through Decide, never through the generation endpoint.
func (s *Service) CheckModel(ctx context.Context, modelID, providerID string) (model.ModelCheck, error) {
	start := time.Now()
	result := model.ModelCheck{ModelID: modelID}
	s.mu.Lock()
	cfg, err := s.Models(ctx)
	var resolved llm.ResolvedModel
	if err == nil {
		if providerID != "" {
			resolved, err = cfg.ResolveProviderModel(providerID, modelID, true)
		} else if !llm.ValidModelID(modelID) {
			err = errors.ErrInvalidArgument.New("Invalid model ID")
		} else {
			resolved, err = s.selectModel(cfg, modelID, llm.Requirements{})
		}
	}
	s.mu.Unlock()
	if err != nil {
		return result, err
	}
	result.ProviderID = resolved.ProviderID
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if resolved.Info.Kind == llm.KindDecision {
		_, err = s.client.Decide(checkCtx, resolved, map[string]string{"text": "ping"}, "Is this a test?")
	} else {
		_, err = s.client.Generate(checkCtx, llm.Request{Model: resolved, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "Reply with OK.")}}, nil)
	}
	result.Success = err == nil
	result.DurationMilliseconds = time.Since(start).Milliseconds()
	if err != nil {
		report := errors.Describe(err)
		result.Error = report.Message
		if report.Detail != "" {
			result.Error += " " + report.Detail
		}
	}
	return result, nil
}
