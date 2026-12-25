package http

import (
	"encoding/json/v2"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// modalities outputs a non-nil category list so inputModalities in responses is always an array, never null.
func modalities(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

func modelInfoResp(m llm.ModelInfo) ModelInfoResp {
	return ModelInfoResp{ID: m.ID, Name: m.Name, Kind: m.Kind, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens, Thinking: m.Thinking, ReasoningLevels: modalities(m.ReasoningLevels), Fast: m.Fast, InputModalities: modalities(m.InputModalities), Streaming: m.Streaming, ToolCalling: m.ToolCalling, StructuredOutput: m.StructuredOutput, Assumed: modalities(m.Assumed)}
}
func availableModelResp(v model.AvailableModel) AvailableModelResp {
	out := AvailableModelResp{Info: modelInfoResp(v.Info), Providers: []ModelConnectionResp{}}
	for _, p := range v.Providers {
		out.Providers = append(out.Providers, ModelConnectionResp{ProviderID: p.ProviderID, ProviderName: p.ProviderName, Disabled: p.Disabled, Weight: p.Weight, Info: modelInfoResp(p.Info)})
	}
	return out
}
func providerModels(items []ProviderModelConfig) ([]llm.ModelConfig, error) {
	result := make([]llm.ModelConfig, 0, len(items))
	for _, m := range items {
		item := llm.ModelConfig{CustomTools: m.CustomTools, ID: m.ID, Name: m.Name, ForwardID: m.ForwardID, Kind: m.Kind, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens, Thinking: m.Thinking, ReasoningLevels: m.ReasoningLevels, Fast: m.Fast, InputModalities: m.InputModalities, Streaming: m.Streaming, ToolCalling: m.ToolCalling, SchemaMode: m.SchemaMode, Reasoning: m.Reasoning, Parameters: []llm.ModelParameter{}}
		for _, v := range m.Parameters {
			raw, err := json.Marshal(v.Value)
			if err != nil {
				return nil, err
			}
			item.Parameters = append(item.Parameters, llm.ModelParameter{Name: v.Name, Value: raw})
		}
		result = append(result, item)
	}
	return result, nil
}
func providerModelResp(m llm.ModelConfig) ProviderModelConfig {
	v := ProviderModelConfig{CustomTools: m.CustomTools, ID: m.ID, Name: m.Name, ForwardID: m.ForwardID, Kind: m.Kind, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens, Thinking: m.Thinking, ReasoningLevels: m.ReasoningLevels, Fast: m.Fast, InputModalities: m.InputModalities, Streaming: m.Streaming, ToolCalling: m.ToolCalling, SchemaMode: m.SchemaMode, Reasoning: m.Reasoning, Parameters: []ModelParameterValue{}}
	for _, p := range m.Parameters {
		v.Parameters = append(v.Parameters, ModelParameterValue{Name: p.Name, Value: p.Value})
	}
	return v
}
func providerHeaders(items []ModelHeader) []llm.Header {
	out := make([]llm.Header, 0, len(items))
	for _, h := range items {
		out = append(out, llm.Header{Name: h.Name, Value: h.Value})
	}
	return out
}
func modelCompat(c ModelCompat) llm.Compat {
	return llm.Compat{ThinkingFormat: c.ThinkingFormat, DefaultReasoning: c.DefaultReasoning, ReplayReasoning: c.ReplayReasoning, ThinkingNoForcedTool: c.ThinkingNoForcedTool, SchemaMode: c.SchemaMode, DisablePromptCacheKey: c.DisablePromptCacheKey}
}
func modelCompatResp(c llm.Compat) ModelCompat {
	return ModelCompat{ThinkingFormat: c.ThinkingFormat, DefaultReasoning: c.DefaultReasoning, ReplayReasoning: c.ReplayReasoning, ThinkingNoForcedTool: c.ThinkingNoForcedTool, SchemaMode: c.SchemaMode, DisablePromptCacheKey: c.DisablePromptCacheKey}
}
func modelProviderResp(row model.ModelProvider) (ModelProviderResp, error) {
	out := ModelProviderResp{ID: row.ID, Name: row.Name, Preset: row.Preset, Protocol: row.Protocol, BaseURL: row.BaseURL, APIKey: model.MaskKey(row.APIKey), Disabled: row.Disabled, Weight: row.Weight, Source: row.Source, Headers: []ModelHeader{}, Models: []ProviderModelConfig{}, CreatedAt: row.CreatedAt.Local(), UpdatedAt: row.UpdatedAt.Local()}
	compat, err := row.Compat.Decode[llm.Compat]()
	if err != nil {
		return out, err
	}
	out.Compat = modelCompatResp(compat)
	headers, err := row.Headers.Decode[[]llm.Header]()
	if err != nil {
		return out, err
	}
	for _, h := range headers {
		out.Headers = append(out.Headers, ModelHeader{Name: h.Name, Value: h.Value})
	}
	models, err := row.Models.Decode[[]llm.ModelConfig]()
	if err != nil {
		return out, err
	}
	for _, m := range models {
		out.Models = append(out.Models, providerModelResp(m))
	}
	return out, nil
}
func sendProvider(c *gin.Context, row model.ModelProvider, err error) {
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out, err := modelProviderResp(row)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, out)
}

// handleModels queries available models.
//
//	@Summary		List available models
//	@Description	Administrator only; aggregate all configured providers by logical ID, including disabled providers' declarations. No network probing occurs, and past probe failures do not hide models. Return built-in information and each provider's effective capabilities.
//	@ID				listModels
//	@Tags			Model
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ModelsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/models [get]
func (s *Service) handleModels(c *gin.Context) {
	rows, err := s.ai.AvailableModels(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := ModelsResp{Items: []AvailableModelResp{}}
	for _, r := range rows {
		out.Items = append(out.Items, availableModelResp(r))
	}
	basehttp.Success(c, out)
}

// handleModel gets model capabilities.
//
//	@Summary		Get model capabilities
//	@Description	Administrator only. Read built-in or provider-declared model information without making a request. Public information comes from the built-in catalog; execution uses the selected provider's effective capabilities.
//	@ID				getModel
//	@Tags			Model
//	@Produce		json
//	@Param			id		path		string	true	"Resource semantic ID"
//	@Success		200		{object}	SuccessResp[AvailableModelResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/models/{id} [get]
func (s *Service) handleModel(c *gin.Context) {
	raw := strings.TrimPrefix(c.Param("id"), "/")
	id, err := url.PathUnescape(raw)
	if err != nil || id == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid model ID"))
		return
	}
	row, err := s.ai.Model(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, availableModelResp(row))
}

// handleModelPresets lists provider presets.
//
//	@Summary		List model provider presets
//	@Description	Administrator only; return built-in presets: protocol, candidate URLs, whether a key is required, whether model listing is supported, and compatibility option defaults. Adding a provider adds only a preset, not a protocol.
//	@ID				listModelPresets
//	@Tags			Model
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ModelPresetsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/modelpresets [get]
func (s *Service) handleModelPresets(c *gin.Context) {
	out := ModelPresetsResp{Items: []ModelPresetResp{}}
	for _, p := range s.ai.Presets() {
		out.Items = append(out.Items, ModelPresetResp{ID: p.ID, Name: p.Name, Protocol: p.Protocol, BaseURLs: append([]string{}, p.BaseURLs...), KeyRequired: p.KeyRequired, CanListModels: p.ModelList != "", Compat: modelCompatResp(p.Compat)})
	}
	basehttp.Success(c, out)
}

// handleModelDiscovery gets the upstream model list.
//
//	@Summary		Get the upstream model list
//	@Description	Administrator only; make one model-list GET to the provider without calling generation or incurring model charges, with a 30-second timeout and no persistence. providerID selects a saved provider; form fields can override unsaved edits. When omitted, use the form's preset, URL, and key. Return new/existing status, built-in information matches, and suggested model declarations; removed contains configured models absent from upstream. The server accesses the supplied URL.
//	@ID				discoverModels
//	@Tags			Model
//	@Produce		json
//	@Accept			json
//	@Param			body	body		ModelDiscoveryReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[ModelDiscoveryResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/model-discovery [post]
func (s *Service) handleModelDiscovery(c *gin.Context) {
	var req ModelDiscoveryReq
	if !readConfigJSON(c, &req) {
		return
	}
	if !req.LocalMagpie && req.ProviderID == "" && req.Preset == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Expected providerID, preset, or localMagpie"))
		return
	}
	in := model.DiscoveryInput{ProviderID: req.ProviderID, Preset: req.Preset, BaseURL: req.BaseURL, APIKey: req.APIKey, LocalMagpie: req.LocalMagpie}
	if req.Models != nil {
		models, err := providerModels(*req.Models)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		in.Models = &models
	}
	v, err := s.ai.DiscoverModels(c.Request.Context(), in)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := ModelDiscoveryResp{DetectedPreset: v.DetectedPreset, DetectedBaseURL: v.DetectedBaseURL, Items: []DiscoveredModelResp{}, Removed: []ProviderModelConfig{}}
	for _, m := range v.Models {
		out.Items = append(out.Items, DiscoveredModelResp{UpstreamModelID: m.Upstream.ID, UpstreamName: m.Upstream.Name, Status: m.Status, Known: m.Known, Model: providerModelResp(m.Model), Info: modelInfoResp(m.Info)})
	}
	for _, m := range v.Removed {
		out.Removed = append(out.Removed, providerModelResp(m))
	}
	basehttp.Success(c, out)
}

// handleProviders queries model providers.
//
//	@Summary		List model providers
//	@Description	Administrator only; list all model providers sorted by reference name; keys are masked except for the first and last four characters; no network probing occurs.
//	@ID				listModelProviders
//	@Tags			Model
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ModelProvidersResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/modelproviders [get]
func (s *Service) handleProviders(c *gin.Context) {
	rows, err := s.ai.Providers(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := ModelProvidersResp{Items: []ModelProviderResp{}}
	for _, row := range rows {
		v, err := modelProviderResp(row)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		out.Items = append(out.Items, v)
	}
	basehttp.Success(c, out)
}

// handleProvider gets a model provider.
//
//	@Summary		Get a model provider
//	@Description	Administrator only. Read the specified provider configuration; return only masked keys; model capability declarations apply only to that provider.
//	@ID				getModelProvider
//	@Tags			Model
//	@Produce		json
//	@Param			id		path		string	true	"Resource semantic ID"
//	@Success		200		{object}	SuccessResp[ModelProviderResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/modelproviders/{id} [get]
func (s *Service) handleProvider(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	row, err := s.ai.Provider(c.Request.Context(), id)
	sendProvider(c, row, err)
}

// handleCreateProvider creates a model provider.
//
//	@Summary		Create a model provider
//	@Description	Administrator only; create a model provider; duplicate reference names return a conflict. The preset determines the protocol; omitted baseURL and compat use preset defaults; omitted weight defaults to 1, while 0 excludes automatic routing. apiKey is stored in plaintext but returned only masked; models cannot execute if the preset requires a missing key. Models may be declared before capabilities are supplied, but cannot execute without a known window. Top-level null is rejected.
//	@ID				createModelProvider
//	@Tags			Model
//	@Produce		json
//	@Accept			json
//	@Param			body	body		CreateModelProviderReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[ModelProviderResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/modelproviders [post]
func (s *Service) handleCreateProvider(c *gin.Context) {
	var req CreateModelProviderReq
	if !readConfigJSON(c, &req) {
		return
	}
	models, err := providerModels(req.Models)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	preset, ok := llm.PresetFor(req.Preset)
	if !ok {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Unknown provider preset"))
		return
	}
	in := model.ProviderInput{Name: req.Name, Preset: req.Preset, BaseURL: req.BaseURL, APIKey: &req.APIKey, Compat: preset.Compat, Disabled: req.Disabled, Weight: 1, Headers: providerHeaders(req.Headers), Models: models}
	if req.Compat != nil {
		in.Compat = modelCompat(*req.Compat)
	}
	if req.Weight != nil {
		in.Weight = *req.Weight
	}
	row, err := s.ai.CreateProvider(c.Request.Context(), req.ID, in)
	sendProvider(c, row, err)
}

// handleUpdateProvider updates a model provider.
//
//	@Summary		Update a model provider
//	@Description	Administrator only; omitted top-level fields are preserved and zero values replace; supplied models/headers arrays and compat objects replace the whole value; top-level null is rejected. Omitted apiKey preserves the value, while an empty string clears it. Providers imported from environment variables cannot change preset, baseURL, or apiKey. In-flight Runs are unaffected; if the update leaves the default model without executable candidates, defaultModelID is cleared automatically. weight=0 permits explicit selection; disabled=true prohibits ordinary execution.
//	@ID				updateModelProvider
//	@Tags			Model
//	@Produce		json
//	@Param			id	path	string	true	"Resource semantic ID"
//	@Accept			json
//	@Param			body	body		UpdateModelProviderReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[ModelProviderResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/modelproviders/{id} [put]
func (s *Service) handleUpdateProvider(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	var req UpdateModelProviderReq
	if !readConfigJSON(c, &req) {
		return
	}
	update := model.ProviderUpdate{Name: req.Name, Preset: req.Preset, BaseURL: req.BaseURL, APIKey: req.APIKey, Disabled: req.Disabled, Weight: req.Weight}
	if req.Compat != nil {
		compat := modelCompat(*req.Compat)
		update.Compat = &compat
	}
	if req.Headers != nil {
		items := providerHeaders(*req.Headers)
		update.Headers = &items
	}
	if req.Models != nil {
		items, err := providerModels(*req.Models)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		update.Models = &items
	}
	row, err := s.ai.UpdateProvider(c.Request.Context(), id, update)
	sendProvider(c, row, err)
}

// handleDeleteProvider deletes a model provider.
//
//	@Summary		Delete a model provider
//	@Description	Administrator only. Physically delete; if deleting the provider leaves the default model without remaining candidates, defaultModelID is cleared automatically. Launched Runs continue with frozen configuration; later calls cannot read the deleted provider's key. Providers imported from environment variables are recreated on the next startup.
//	@ID				deleteModelProvider
//	@Tags			Model
//	@Produce		json
//	@Param			id		path		string	true	"Resource semantic ID"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/modelproviders/{id} [delete]
func (s *Service) handleDeleteProvider(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	if err := s.ai.DeleteProvider(c.Request.Context(), id); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleModelCheck tests model connectivity.
//
//	@Summary		Run a model connectivity check
//	@Description	Administrator only. Make one minimal generation call, potentially incurring charges, with a 30-second timeout, no retry, no Task/Run creation, and no configuration update. A specified providerID can test a disabled provider; otherwise use weighted routing. success in the 200 response indicates the test result, with a safe error on failure; success does not prove all capability declarations are accurate.
//	@ID				checkModel
//	@Tags			Model
//	@Produce		json
//	@Accept			json
//	@Param			body	body		ModelCheckReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[ModelCheckResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/model-check [post]
func (s *Service) handleModelCheck(c *gin.Context) {
	var req ModelCheckReq
	if !readConfigJSON(c, &req) {
		return
	}
	if !llm.ValidModelID(req.ModelID) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Expected logical modelID"))
		return
	}
	if req.ProviderID != "" && !llm.ValidProviderID(req.ProviderID) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid provider ID"))
		return
	}
	v, err := s.ai.CheckModel(c.Request.Context(), req.ModelID, req.ProviderID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, ModelCheckResp{ModelID: v.ModelID, ProviderID: v.ProviderID, Success: v.Success, DurationMilliseconds: v.DurationMilliseconds, Error: v.Error})
}

// handleBusinessSettings gets business system settings.
//
//	@Summary		Get business system settings
//	@Description	Administrator only; return business defaults without credentials or signing keys.
//	@ID				getBusinessSettings
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[BusinessSettingsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/settings [get]
func (s *Service) handleBusinessSettings(c *gin.Context) {
	ctx := c.Request.Context()
	id, err := s.ai.DefaultModel(ctx)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, BusinessSettingsResp{DefaultModelID: id})
}

// handleUpdateBusinessSettings updates business system settings.
//
//	@Summary		Update business system settings
//	@Description	Administrator only. defaultModelID is a logical model name; omission preserves it, an empty string clears it, and null is rejected. Saving validates configuration only, without network access.
//	@ID				updateBusinessSettings
//	@Tags			System
//	@Produce		json
//	@Accept			json
//	@Param			body	body		UpdateBusinessSettingsReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[BusinessSettingsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/settings [put]
func (s *Service) handleUpdateBusinessSettings(c *gin.Context) {
	var req UpdateBusinessSettingsReq
	if !readConfigJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	if req.DefaultModelID != nil {
		if err := s.ai.SetDefaultModel(ctx, *req.DefaultModelID); err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	s.handleBusinessSettings(c)
}

// handleToolTemplates queries tool templates.
//
//	@Summary		List tool templates
//	@Description	Administrator only. Read-only configuration template catalog, excluding built-in tools that need no configuration. Templates are not executable; reference a template ID and provide config when creating a Tool.
//	@ID				listToolTemplates
//	@Tags			Tool
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ToolTemplatesResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/tooltemplates [get]
func (s *Service) handleToolTemplates(c *gin.Context) {
	out := ToolTemplatesResp{Items: []ToolTemplateResp{}}
	for _, d := range s.ai.Templates() {
		out.Items = append(out.Items, templateResp(d))
	}
	basehttp.Success(c, out)
}

// handleToolTemplate gets a tool template.
//
//	@Summary		Get a tool template
//	@Description	Administrator only. Read the configSchema needed to create a tool; runtime inputSchema is derived from tool configuration and available through /tools/:id.
//	@ID				getToolTemplate
//	@Tags			Tool
//	@Produce		json
//	@Param			id		path		string	true	"Resource semantic ID"
//	@Success		200		{object}	SuccessResp[ToolTemplateResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request field"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"Resource or connection meeting capability requirements not found"
//	@Failure		409		{object}	basehttp.Response	"Resource ID conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/tooltemplates/{id} [get]
func (s *Service) handleToolTemplate(c *gin.Context) {
	id, ok := aiPath(c)
	if !ok {
		return
	}
	for _, d := range s.ai.Templates() {
		if d.ID == id {
			basehttp.Success(c, templateResp(d))
			return
		}
	}
	basehttp.Fail(c, errors.ErrNotFound)
}
