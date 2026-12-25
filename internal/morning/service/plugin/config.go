package plugin

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"maps"
	"slices"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const redactedConfigValue = "[REDACTED]"

var errPluginNotConfigurable = stderrors.New("plugin does not declare configuration")

func effectiveConfigSchema(m model.PluginManifest) jsontext.Value {
	if len(m.ConfigSchema) > 0 {
		return slices.Clone(m.ConfigSchema)
	}
	if len(m.Config) > 0 {
		return jsontext.Value(`{"type":"object"}`)
	}
	return nil
}

func publicConfigKeys(schema jsontext.Value) map[string]bool {
	if len(schema) == 0 {
		return nil
	}
	var doc struct {
		Properties map[string]jsontext.Value `json:"properties"`
	}
	if json.Unmarshal(schema, &doc) != nil || len(doc.Properties) == 0 {
		return nil
	}
	var keys map[string]bool
	for key, rawProp := range doc.Properties {
		var prop struct {
			Public    bool `json:"x-morning-public"`
			WriteOnly bool `json:"writeOnly"`
		}
		if json.Unmarshal(rawProp, &prop) == nil && prop.Public && !prop.WriteOnly {
			if keys == nil {
				keys = map[string]bool{}
			}
			keys[key] = true
		}
	}
	return keys
}

func sensitiveConfigKeys(schema jsontext.Value) map[string]bool {
	if len(schema) == 0 {
		return nil
	}
	var doc struct {
		Properties map[string]jsontext.Value `json:"properties"`
	}
	if json.Unmarshal(schema, &doc) != nil || len(doc.Properties) == 0 {
		return nil
	}
	var keys map[string]bool
	for key, rawProp := range doc.Properties {
		var prop struct {
			WriteOnly bool `json:"writeOnly"`
		}
		if json.Unmarshal(rawProp, &prop) == nil && prop.WriteOnly {
			if keys == nil {
				keys = map[string]bool{}
			}
			keys[key] = true
		}
	}
	return keys
}

func schemaPropertyInfo(schema jsontext.Value) (declared map[string]bool, rejectAdditional bool) {
	if len(bytes.TrimSpace(schema)) == 0 {
		return nil, false
	}
	var doc struct {
		Properties           map[string]jsontext.Value `json:"properties"`
		AdditionalProperties jsontext.Value            `json:"additionalProperties"`
	}
	if json.Unmarshal(schema, &doc) != nil {
		return nil, false
	}
	if len(doc.Properties) > 0 {
		declared = make(map[string]bool, len(doc.Properties))
		for k := range doc.Properties {
			declared[k] = true
		}
	}
	if bytes.Equal(bytes.TrimSpace(doc.AdditionalProperties), []byte("false")) {
		rejectAdditional = true
	}
	return declared, rejectAdditional
}

// projectConfigMap applies A1 projection:
// - Keys in sensitive that are NOT declared in schema.properties are hidden from the projected view.
// - When schema has additionalProperties: false, ALL keys not declared in schema.properties are hidden.
// Hidden keys are returned separately so PUT /config can preserve them in user_config.
func projectConfigMap(values map[string]jsontext.Value, schema jsontext.Value, sensitive map[string]bool) (projected map[string]jsontext.Value, hidden map[string]jsontext.Value) {
	if len(values) == 0 {
		return map[string]jsontext.Value{}, nil
	}
	declared, rejectAdditional := schemaPropertyInfo(schema)
	projected = make(map[string]jsontext.Value, len(values))
	for k, v := range values {
		isDeclared := declared[k]
		if !isDeclared && (sensitive[k] || rejectAdditional) {
			if hidden == nil {
				hidden = map[string]jsontext.Value{}
			}
			hidden[k] = v
			continue
		}
		projected[k] = v
	}
	return projected, hidden
}

func decodeConfigObject(raw []byte) (map[string]jsontext.Value, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]jsontext.Value{}, nil
	}
	var values map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &values); err != nil || values == nil {
		return nil, errors.ErrInvalidArgument.New("Plugin configuration must be a JSON object")
	}
	return values, nil
}

func mergeConfigMaps(defaults, overrides map[string]jsontext.Value) map[string]jsontext.Value {
	merged := maps.Clone(defaults)
	if merged == nil {
		merged = map[string]jsontext.Value{}
	}
	maps.Copy(merged, overrides)
	return merged
}

func marshalConfigMap(values map[string]jsontext.Value) (jsontext.Value, error) {
	if len(values) == 0 {
		return jsontext.Value(`{}`), nil
	}
	encoded, err := json.Marshal(values, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return jsontext.Value(encoded), nil
}

func jsonStringValue(raw jsontext.Value) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", false
	}
	return text, true
}

func maskConfigForView(values map[string]jsontext.Value, sensitive map[string]bool) (jsontext.Value, error) {
	if len(values) == 0 {
		return jsontext.Value(`{}`), nil
	}
	masked := maps.Clone(values)
	for key := range sensitive {
		raw, ok := masked[key]
		if !ok {
			continue
		}
		text, isStr := jsonStringValue(raw)
		if !isStr || text == "" {
			continue
		}
		encoded, err := json.Marshal(model.MaskKey(text))
		if err != nil {
			return nil, err
		}
		masked[key] = jsontext.Value(encoded)
	}
	return marshalConfigMap(masked)
}

// effectiveConfigProjected returns the effective config after A1 projection (dropping undeclared
// historical secrets and, when additionalProperties:false, all undeclared keys).
func effectiveConfigProjected(schema, manifestConfig jsontext.Value, userConfig sqltype.JSON, sensitive map[string]bool) (jsontext.Value, error) {
	schemaDefaults := schemaDefaultValues(schema)
	manifestDefaults, err := decodeConfigObject(manifestConfig)
	if err != nil {
		return nil, err
	}
	overrides, err := decodeConfigObject(userConfig.Bytes())
	if err != nil {
		return nil, err
	}
	merged := mergeConfigMaps(mergeConfigMaps(schemaDefaults, manifestDefaults), overrides)
	projected, _ := projectConfigMap(merged, schema, sensitive)
	return marshalConfigMap(projected)
}

func stripSensitiveConfigKeys(effective jsontext.Value, sensitive map[string]bool) (jsontext.Value, error) {
	if len(sensitive) == 0 {
		return effective, nil
	}
	values, err := decodeConfigObject(effective)
	if err != nil {
		return nil, err
	}
	changed := false
	for key := range sensitive {
		if _, ok := values[key]; ok {
			delete(values, key)
			changed = true
		}
	}
	if !changed {
		return effective, nil
	}
	return marshalConfigMap(values)
}

func redactConfigForAudit(effective jsontext.Value, sensitive map[string]bool) (jsontext.Value, error) {
	if len(sensitive) == 0 {
		return effective, nil
	}
	values, err := decodeConfigObject(effective)
	if err != nil {
		return nil, err
	}
	changed := false
	for key := range sensitive {
		if _, ok := values[key]; ok {
			values[key] = jsontext.Value(`"` + redactedConfigValue + `"`)
			changed = true
		}
	}
	if !changed {
		return effective, nil
	}
	return marshalConfigMap(values)
}

func sensitiveConfigValues(effective jsontext.Value, sensitive map[string]bool) ([]string, error) {
	if len(sensitive) == 0 {
		return nil, nil
	}
	values, err := decodeConfigObject(effective)
	if err != nil {
		return nil, err
	}
	var secrets []string
	for key := range sensitive {
		if text, ok := jsonStringValue(values[key]); ok && text != "" {
			secrets = append(secrets, text)
		}
	}
	return secrets, nil
}

func (s *Service) buildPluginConfigView(ctx context.Context, row model.PluginPackage, manifest model.PluginManifest) (model.PluginConfig, error) {
	schemaDefaults := schemaDefaultValues(manifest.ConfigSchema)
	manifestDefaults, err := decodeConfigObject(manifest.Config)
	if err != nil {
		return model.PluginConfig{}, err
	}
	combinedDefaults := mergeConfigMaps(schemaDefaults, manifestDefaults)
	overrides, err := decodeConfigObject(row.UserConfig.Bytes())
	if err != nil {
		return model.PluginConfig{}, err
	}
	sensitive := mergedSensitiveKeys(row, manifest.ConfigSchema)
	projectedEffective, _ := projectConfigMap(mergeConfigMaps(combinedDefaults, overrides), manifest.ConfigSchema, sensitive)
	projectedDefaults, _ := projectConfigMap(combinedDefaults, manifest.ConfigSchema, sensitive)
	maskedEffective, err := maskConfigForView(projectedEffective, sensitive)
	if err != nil {
		return model.PluginConfig{}, err
	}
	maskedDefaults, err := maskConfigForView(projectedDefaults, sensitive)
	if err != nil {
		return model.PluginConfig{}, err
	}
	needsConfig, missing := s.evaluateConfigState(ctx, row, manifest)
	externalDomains := s.resolveExternalDomains(row)
	return model.PluginConfig{
		Name:            row.Name,
		Config:          maskedEffective,
		Defaults:        maskedDefaults,
		Schema:          effectiveConfigSchema(manifest),
		Overridden:      len(overrides) > 0,
		ConfigVersion:   computeConfigVersion(row.UserConfig),
		NeedsConfig:     needsConfig,
		MissingConfig:   missing,
		ExternalDomains: externalDomains,
	}, nil
}

func (s *Service) resolveExternalDomains(row model.PluginPackage) []string {
	domainSet := map[string]bool{}
	for _, d := range decodeApprovedCapabilities(row.ApprovedCapabilitiesJSON).Domains {
		if d != "" {
			domainSet[d] = true
		}
	}
	if b, err := s.readBundleRaw(row); err == nil {
		scanRes := scanBundle(b)
		for _, d := range ExtractCapabilities(b, "", scanRes, nil).Domains {
			if d != "" {
				domainSet[d] = true
			}
		}
	}
	if len(domainSet) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(domainSet))
}

func (s *Service) configTarget(ctx context.Context, name string) (model.PluginPackage, model.PluginManifest, *builtinPackage, map[string]struct{}, error) {
	admitted, err := s.admitCall(ctx, name, false)
	if err != nil {
		return model.PluginPackage{}, model.PluginManifest{}, nil, nil, err
	}
	defer admitted.release()
	active, reserved, _, err := s.builtins()
	if err != nil {
		return model.PluginPackage{}, model.PluginManifest{}, nil, nil, err
	}
	row, err := s.packageRow(admitted.ctx, name)
	if err != nil {
		return model.PluginPackage{}, model.PluginManifest{}, nil, nil, admittedCause(admitted.ctx, err)
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		return model.PluginPackage{}, model.PluginManifest{}, nil, nil, err
	}
	if row.Enabled && row.IsLiveDirectory() {
		if updatedRow, live, err := s.acceptedBundleEntry(admitted.ctx, row, functionEntry{}, admitted.cached, admitted.gen); err == nil {
			row = updatedRow
			manifest = live.bundle.Manifest
		}
	}
	var embedded *builtinPackage
	if pkg, ok := active[name]; ok {
		embedded = &pkg
	}
	return row, manifest, embedded, reserved, nil
}

// ViewConfig returns role-filtered configuration for a plugin view without ever exposing writeOnly keys.
// Non-administrators receive only keys explicitly marked x-morning-public: true on workspace-visible packages.
func (s *Service) ViewConfig(ctx context.Context, name string) (model.PluginViewConfig, error) {
	ctx, principal, err := s.viewCallerContext(ctx)
	if err != nil {
		return model.PluginViewConfig{}, err
	}
	row, manifest, _, _, err := s.configTarget(ctx, name)
	if err != nil {
		if !principal.IsAdmin() && (errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable)) {
			return model.PluginViewConfig{}, errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
		}
		return model.PluginViewConfig{}, err
	}
	if !row.Enabled {
		return model.PluginViewConfig{}, errors.ErrPermissionDenied.New("Plugin is disabled")
	}
	if !principal.IsAdmin() && row.EffectiveVisibility(manifest) != model.PluginVisibilityWorkspace {
		return model.PluginViewConfig{}, errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
	}
	if row.IsLiveDirectory() {
		s.renewWatch(name)
	}
	schemaDefaults := schemaDefaultValues(manifest.ConfigSchema)
	defaults, err := decodeConfigObject(manifest.Config)
	if err != nil {
		return model.PluginViewConfig{}, err
	}
	overrides, err := decodeConfigObject(row.UserConfig.Bytes())
	if err != nil {
		return model.PluginViewConfig{}, err
	}
	sensitive := mergedSensitiveKeys(row, manifest.ConfigSchema)
	merged, _ := projectConfigMap(mergeConfigMaps(mergeConfigMaps(schemaDefaults, defaults), overrides), manifest.ConfigSchema, sensitive)
	needsConfig, _ := s.evaluateConfigState(ctx, row, manifest)
	for key := range sensitive {
		delete(merged, key)
	}
	if !principal.IsAdmin() {
		public := publicConfigKeys(manifest.ConfigSchema)
		for key := range merged {
			if !public[key] {
				delete(merged, key)
			}
		}
	}
	encoded, err := marshalConfigMap(merged)
	if err != nil {
		return model.PluginViewConfig{}, err
	}
	var templates map[string]string
	if s.store != nil && len(manifest.Templates) > 0 {
		_ = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
			bindings, bErr := tx.PluginTemplates(row.Name, "")
			if bErr != nil || len(bindings) == 0 {
				return bErr
			}
			templates = make(map[string]string, len(bindings))
			for _, tb := range bindings {
				if tb.TableNodeID != "" {
					templates[tb.Template] = string(tb.TableNodeID)
				}
			}
			return nil
		})
	}
	return model.PluginViewConfig{Name: row.Name, Config: encoded, Templates: templates, NeedsConfig: needsConfig}, nil
}

// GetConfig returns the masked effective configuration, masked defaults and schema for a configurable package.
func (s *Service) GetConfig(ctx context.Context, name string) (model.PluginConfig, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginConfig{}, err
	}
	row, manifest, _, _, err := s.configTarget(ctx, name)
	if err != nil {
		return model.PluginConfig{}, err
	}
	if !manifest.Configurable() {
		return model.PluginConfig{}, errors.ErrInvalidArgument.Wrap(errPluginNotConfigurable, "Plugin does not declare configuration")
	}
	return s.buildPluginConfigView(ctx, row, manifest)
}

// SetConfig validates and persists administrator configuration overrides, or resets them to manifest defaults.
func (s *Service) SetConfig(ctx context.Context, name string, rawConfig jsontext.Value, reset bool) (model.PluginConfig, error) {
	return s.setConfig(ctx, name, rawConfig, reset)
}

func (s *Service) setConfig(ctx context.Context, name string, rawConfig jsontext.Value, reset bool) (model.PluginConfig, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginConfig{}, err
	}
	if reset {
		if len(bytes.TrimSpace(rawConfig)) > 0 {
			return model.PluginConfig{}, errors.ErrInvalidArgument.New("Reset cannot be combined with config")
		}
	} else if len(bytes.TrimSpace(rawConfig)) == 0 || !rawConfig.IsValid() || rawConfig.Kind() != '{' {
		return model.PluginConfig{}, errors.ErrInvalidArgument.New("Plugin configuration must be a JSON object")
	}
	var publishedName, publishedVis string
	defer func() {
		if publishedName != "" {
			s.publishConfigChanged(ctx, publishedName, publishedVis, time.Now())
		}
	}()
	s.transitions.Lock()
	defer s.transitions.Unlock()
	if err := s.recoverPackages(ctx); err != nil {
		return model.PluginConfig{}, err
	}
	row, manifest, embedded, reserved, err := s.configTarget(ctx, name)
	if err != nil {
		return model.PluginConfig{}, err
	}
	if !manifest.Configurable() {
		return model.PluginConfig{}, errors.ErrInvalidArgument.Wrap(errPluginNotConfigurable, "Plugin does not declare configuration")
	}
	baseVersion := computeConfigVersion(row.UserConfig)
	specs, err := parseConfigBindingSpecs(manifest.ConfigSchema)
	if err != nil {
		return model.PluginConfig{}, err
	}
	prevOverrides, err := decodeConfigObject(row.UserConfig.Bytes())
	if err != nil {
		return model.PluginConfig{}, err
	}
	var nextUserConfig sqltype.JSON
	var nextSecretKeys sqltype.JSON
	if reset {
		currentSecrets := slices.Sorted(maps.Keys(sensitiveConfigKeys(manifest.ConfigSchema)))
		if len(currentSecrets) > 0 {
			nextSecretKeys, err = sqltype.EncodeJSON(currentSecrets)
			if err != nil {
				return model.PluginConfig{}, err
			}
		}
	} else {
		schemaDefaults := schemaDefaultValues(manifest.ConfigSchema)
		manifestDefaults, err := decodeConfigObject(manifest.Config)
		if err != nil {
			return model.PluginConfig{}, err
		}
		defaults := mergeConfigMaps(schemaDefaults, manifestDefaults)
		prevEffective := mergeConfigMaps(defaults, prevOverrides)
		nextOverrides, err := decodeConfigObject(rawConfig)
		if err != nil {
			return model.PluginConfig{}, err
		}
		sensitive := mergedSensitiveKeys(row, manifest.ConfigSchema)
		_, hiddenPrev := projectConfigMap(prevOverrides, manifest.ConfigSchema, sensitive)
		for key := range sensitive {
			prevStr, hasPrevStr := jsonStringValue(prevEffective[key])
			incomingRaw, provided := nextOverrides[key]
			keep := !provided
			if !keep && hasPrevStr && prevStr != "" {
				if incomingStr, ok := jsonStringValue(incomingRaw); ok && incomingStr == model.MaskKey(prevStr) {
					keep = true
				}
			}
			if keep {
				if prevUserVal, inUser := prevOverrides[key]; inUser {
					nextOverrides[key] = prevUserVal
				} else {
					delete(nextOverrides, key)
				}
			}
		}
		for k, v := range hiddenPrev {
			if _, provided := nextOverrides[k]; !provided {
				nextOverrides[k] = v
			}
		}

		projectedEffective, _ := projectConfigMap(mergeConfigMaps(defaults, nextOverrides), manifest.ConfigSchema, sensitive)
		effectiveBytes, err := marshalConfigMap(projectedEffective)
		if err != nil {
			return model.PluginConfig{}, err
		}
		if len(manifest.ConfigSchema) > 0 {
			compiled, err := agenttool.CompileSchema(manifest.ConfigSchema)
			if err != nil {
				return model.PluginConfig{}, errors.ErrInvalidArgument.Wrap(err, "Invalid configSchema")
			}
			if err := agenttool.ValidateJSON(compiled, effectiveBytes); err != nil {
				return model.PluginConfig{}, errors.ErrInvalidArgument.Wrap(err, "Invalid plugin configuration")
			}
		}
		var allConfigured []parsedConfigBinding
		for key, spec := range specs {
			rawVal, ok := nextOverrides[key]
			if !ok {
				continue
			}
			if spec.InvalidSchema {
				return model.PluginConfig{}, errors.ErrInvalidArgument.New("Invalid binding schema type for key: " + key)
			}
			parsed, err := extractBindingsFromValue(key, spec, rawVal)
			if err != nil {
				return model.PluginConfig{}, err
			}
			allConfigured = append(allConfigured, parsed...)
		}
		if err := s.validateBindingResources(ctx, allConfigured, specs); err != nil {
			return model.PluginConfig{}, err
		}
		if len(nextOverrides) > 0 {
			overrideBytes, err := marshalConfigMap(nextOverrides)
			if err != nil {
				return model.PluginConfig{}, err
			}
			nextUserConfig, err = sqltype.ParseJSON(overrideBytes)
			if err != nil {
				return model.PluginConfig{}, err
			}
		}
		nextUserConfig, nextSecretKeys, _, err = reconcileSecretKeys(manifest.ConfigSchema, manifest.ConfigSchema, nextUserConfig, row.SecretKeysJSON)
		if err != nil {
			return model.PluginConfig{}, err
		}
	}
	err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		if embedded != nil {
			current, err := tx.PluginPackage(name)
			if errors.Is(err, errors.ErrNotFound) {
				merged, err := mergeBuiltinTx(tx, embedded.row)
				if err != nil {
					return err
				}
				now := sqltype.NormalizeTime(time.Now())
				if merged.CreatedAt.IsZero() {
					merged.CreatedAt = now
				}
				merged.UpdatedAt = now
				if err := tx.SavePlugin(merged, embedded.bundle, reserved); err != nil {
					return err
				}
			} else if err != nil {
				return err
			} else if computeConfigVersion(current.UserConfig) != baseVersion || (row.Digest != "" && current.Digest != row.Digest) {
				return errors.ErrConflict.New("Plugin or configuration changed concurrently; reload and retry")
			}
		} else {
			current, err := tx.PluginPackage(name)
			if err != nil {
				return err
			}
			if current.Digest != row.Digest || computeConfigVersion(current.UserConfig) != baseVersion {
				return errors.ErrConflict.New("Plugin or configuration changed concurrently; reload and retry")
			}
		}
		return tx.SavePluginConfigState(name, nextUserConfig, nextSecretKeys)
	})
	if err != nil {
		return model.PluginConfig{}, err
	}
	row.UserConfig = nextUserConfig
	row.SecretKeysJSON = nextSecretKeys
	publishedName = row.Name
	publishedVis = row.EffectiveVisibility(manifest)
	return s.buildPluginConfigView(ctx, row, manifest)
}
