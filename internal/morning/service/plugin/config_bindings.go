package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	bindingFormatTable   = "morning-table"
	bindingFormatChannel = "morning-channel"
	bindingFormatField   = "morning-field"
)

type configFieldSpec struct {
	Alias    string `json:"alias"`
	Title    string `json:"title,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Required bool   `json:"required,omitempty"`
}

type configBindingSpec struct {
	Key           string
	Kind          string
	IsArray       bool
	Required      bool
	InvalidSchema bool
	FieldKind     string
	Fields        []configFieldSpec
	RawSchema     jsontext.Value
}

type parsedConfigBinding struct {
	Key        string
	Kind       string
	ResourceID string
	Fields     map[string]string
}

type tableBindingValue struct {
	Table  string            `json:"table"`
	Fields map[string]string `json:"fields,omitempty"`
}

type fieldBindingValue struct {
	Table string `json:"table"`
	Field string `json:"field"`
}

func validateNoNestedWriteOnly(schema jsontext.Value) error {
	if len(bytes.TrimSpace(schema)) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(schema, &root); err != nil {
		return nil
	}
	var walk func(node any, depth int, allowWriteOnly bool) error
	walk = func(node any, depth int, allowWriteOnly bool) error {
		switch v := node.(type) {
		case map[string]any:
			if wo, ok := v["writeOnly"].(bool); ok && wo && !allowWriteOnly {
				return errors.ErrInvalidArgument.New("writeOnly is only supported on top-level configSchema properties")
			}
			for key, child := range v {
				if depth == 0 && key == "properties" {
					if props, ok := child.(map[string]any); ok {
						for _, propSchema := range props {
							if err := walk(propSchema, depth+1, true); err != nil {
								return err
							}
						}
					}
					continue
				}
				if err := walk(child, depth+1, false); err != nil {
					return err
				}
			}
		case []any:
			for _, item := range v {
				if err := walk(item, depth+1, false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(root, 0, false)
}

func stripTopLevelRequired(schema jsontext.Value) jsontext.Value {
	if len(bytes.TrimSpace(schema)) == 0 {
		return schema
	}
	var doc map[string]jsontext.Value
	if err := json.Unmarshal(schema, &doc); err != nil || doc == nil {
		return schema
	}
	if _, hasReq := doc["required"]; !hasReq {
		return schema
	}
	delete(doc, "required")
	encoded, err := json.Marshal(doc, json.Deterministic(true))
	if err != nil {
		return schema
	}
	return jsontext.Value(encoded)
}

func schemaDefaultValues(schema jsontext.Value) map[string]jsontext.Value {
	if len(bytes.TrimSpace(schema)) == 0 {
		return map[string]jsontext.Value{}
	}
	var doc struct {
		Properties map[string]jsontext.Value `json:"properties"`
	}
	if json.Unmarshal(schema, &doc) != nil || len(doc.Properties) == 0 {
		return map[string]jsontext.Value{}
	}
	defaults := map[string]jsontext.Value{}
	for key, rawProp := range doc.Properties {
		var prop map[string]jsontext.Value
		if json.Unmarshal(rawProp, &prop) != nil {
			continue
		}
		if defVal, ok := prop["default"]; ok && len(bytes.TrimSpace(defVal)) > 0 {
			defaults[key] = slices.Clone(defVal)
		}
	}
	return defaults
}

func parseConfigBindingSpecs(schema jsontext.Value) (map[string]configBindingSpec, error) {
	specs := map[string]configBindingSpec{}
	if len(bytes.TrimSpace(schema)) == 0 {
		return specs, nil
	}
	var doc struct {
		Required   []string                  `json:"required"`
		Properties map[string]jsontext.Value `json:"properties"`
	}
	if err := json.Unmarshal(schema, &doc); err != nil || len(doc.Properties) == 0 {
		return specs, nil
	}
	requiredSet := make(map[string]bool, len(doc.Required))
	for _, r := range doc.Required {
		requiredSet[r] = true
	}
	for key, rawProp := range doc.Properties {
		var prop struct {
			Type      string            `json:"type"`
			Format    string            `json:"format"`
			FieldKind string            `json:"x-morning-field-kind"`
			Fields    []configFieldSpec `json:"x-morning-fields"`
			Items     *struct {
				Type   string `json:"type"`
				Format string `json:"format"`
			} `json:"items"`
		}
		if err := json.Unmarshal(rawProp, &prop); err != nil {
			continue
		}
		var spec configBindingSpec
		switch prop.Format {
		case bindingFormatTable, bindingFormatField:
			spec = configBindingSpec{
				Key:           key,
				Kind:          prop.Format,
				Required:      requiredSet[key],
				InvalidSchema: prop.Type != "" && prop.Type != "object",
				FieldKind:     prop.FieldKind,
				Fields:        prop.Fields,
				RawSchema:     slices.Clone(rawProp),
			}
		case bindingFormatChannel:
			spec = configBindingSpec{
				Key:           key,
				Kind:          bindingFormatChannel,
				Required:      requiredSet[key],
				InvalidSchema: prop.Type != "" && prop.Type != "string",
				RawSchema:     slices.Clone(rawProp),
			}
		default:
			if prop.Items != nil && prop.Items.Format == bindingFormatChannel {
				spec = configBindingSpec{
					Key:           key,
					Kind:          bindingFormatChannel,
					IsArray:       true,
					Required:      requiredSet[key],
					InvalidSchema: (prop.Type != "" && prop.Type != "array") || (prop.Items.Type != "" && prop.Items.Type != "string"),
					RawSchema:     slices.Clone(rawProp),
				}
			}
		}
		if spec.Kind == "" {
			continue
		}
		specs[key] = spec
	}
	return specs, nil
}

func extractBindingsFromValue(key string, spec configBindingSpec, raw jsontext.Value) ([]parsedConfigBinding, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	switch spec.Kind {
	case bindingFormatTable:
		var v tableBindingValue
		if err := json.Unmarshal(trimmed, &v, json.RejectUnknownMembers(true)); err != nil {
			return nil, errors.ErrInvalidArgument.Newf("Binding %s must be an object {\"table\":\"<nodeID>\",\"fields\":{...}}", key)
		}
		if base.WorkspaceNodeID(v.Table).Validate() != nil {
			return nil, errors.ErrInvalidArgument.Newf("Binding %s has invalid table nodeID: %q", key, v.Table)
		}
		return []parsedConfigBinding{{
			Key:        key,
			Kind:       bindingFormatTable,
			ResourceID: v.Table,
			Fields:     maps.Clone(v.Fields),
		}}, nil
	case bindingFormatField:
		var v fieldBindingValue
		if err := json.Unmarshal(trimmed, &v, json.RejectUnknownMembers(true)); err != nil {
			return nil, errors.ErrInvalidArgument.Newf("Binding %s must be an object {\"table\":\"<nodeID>\",\"field\":\"<fieldID>\"}", key)
		}
		if base.WorkspaceNodeID(v.Table).Validate() != nil || v.Field == "" {
			return nil, errors.ErrInvalidArgument.Newf("Binding %s has invalid table or field reference", key)
		}
		return []parsedConfigBinding{{
			Key:        key,
			Kind:       bindingFormatField,
			ResourceID: v.Table,
			Fields:     map[string]string{"field": v.Field},
		}}, nil
	case bindingFormatChannel:
		if spec.IsArray {
			var ids []string
			if err := json.Unmarshal(trimmed, &ids); err != nil {
				return nil, errors.ErrInvalidArgument.Newf("Binding %s must be an array of channel IDs", key)
			}
			out := make([]parsedConfigBinding, 0, len(ids))
			for _, chID := range ids {
				if base.ChannelID(chID).Validate() != nil {
					return nil, errors.ErrInvalidArgument.Newf("Binding %s has invalid channel ID: %q", key, chID)
				}
				out = append(out, parsedConfigBinding{
					Key:        key,
					Kind:       bindingFormatChannel,
					ResourceID: chID,
				})
			}
			return out, nil
		}
		var chID string
		if err := json.Unmarshal(trimmed, &chID); err != nil {
			return nil, errors.ErrInvalidArgument.Newf("Binding %s must be a channel ID string", key)
		}
		if base.ChannelID(chID).Validate() != nil {
			return nil, errors.ErrInvalidArgument.Newf("Binding %s has invalid channel ID: %q", key, chID)
		}
		return []parsedConfigBinding{{
			Key:        key,
			Kind:       bindingFormatChannel,
			ResourceID: chID,
		}}, nil
	default:
		return nil, nil
	}
}

func decodeSecretKeys(raw sqltype.JSON) map[string]bool {
	out := map[string]bool{}
	if len(raw.Bytes()) == 0 {
		return out
	}
	keys, err := raw.Decode[[]string]()
	if err != nil {
		return out
	}
	for _, k := range keys {
		if k != "" {
			out[k] = true
		}
	}
	return out
}

// reconcileSecretKeys enforces A1 monotonic writeOnly tracking without deleting user_config values:
// secret_keys_json = historical ∪ prevSchema.writeOnly ∪ nextSchema.writeOnly (only grows; cleared only on explicit reset or uninstall).
// user_config is NEVER mutated so rollbacks and re-upgrades retain secrets safely while projection hides undeclared keys.
func reconcileSecretKeys(prevSchema, nextSchema jsontext.Value, userConfig, secretKeys sqltype.JSON) (sqltype.JSON, sqltype.JSON, bool, error) {
	union := decodeSecretKeys(secretKeys)
	for k := range sensitiveConfigKeys(prevSchema) {
		union[k] = true
	}
	for k := range sensitiveConfigKeys(nextSchema) {
		union[k] = true
	}
	nextKeysSlice := slices.Sorted(maps.Keys(union))
	var nextSecretJSON sqltype.JSON
	var err error
	if len(nextKeysSlice) > 0 {
		nextSecretJSON, err = sqltype.EncodeJSON(nextKeysSlice)
		if err != nil {
			return userConfig, secretKeys, false, err
		}
	}
	changed := !bytes.Equal(bytes.TrimSpace(nextSecretJSON.Bytes()), bytes.TrimSpace(secretKeys.Bytes()))
	return userConfig, nextSecretJSON, changed, nil
}

func computeConfigVersion(userConfig sqltype.JSON) string {
	sum := sha256.New()
	u := bytes.TrimSpace(userConfig.Bytes())
	if len(u) == 0 {
		u = []byte("{}")
	}
	sum.Write(u)
	return hex.EncodeToString(sum.Sum(nil))[:16]
}

type evaluatedBindingKey struct {
	bindings []parsedConfigBinding
	missing  bool
}

func (s *Service) evaluateBindingKey(ctx context.Context, key string, spec configBindingSpec, specs map[string]configBindingSpec, overrides map[string]jsontext.Value) evaluatedBindingKey {
	rawVal, inUser := overrides[key]
	if spec.InvalidSchema {
		return evaluatedBindingKey{missing: inUser || spec.Required}
	}
	if !inUser {
		return evaluatedBindingKey{missing: spec.Required}
	}
	if len(bytes.TrimSpace(spec.RawSchema)) > 0 {
		compiled, err := agenttool.CompileSchema(spec.RawSchema)
		if err != nil || agenttool.ValidateJSON(compiled, rawVal) != nil {
			return evaluatedBindingKey{missing: true}
		}
	}
	parsed, pErr := extractBindingsFromValue(key, spec, rawVal)
	if pErr != nil {
		return evaluatedBindingKey{missing: true}
	}
	if len(parsed) == 0 {
		return evaluatedBindingKey{missing: spec.Required}
	}
	if s != nil && s.validateBindingResources(ctx, parsed, specs) != nil {
		return evaluatedBindingKey{missing: true}
	}
	return evaluatedBindingKey{
		bindings: parsed,
		missing:  false,
	}
}

func (s *Service) validateBindingResources(ctx context.Context, bindings []parsedConfigBinding, specs map[string]configBindingSpec) error {
	if len(bindings) == 0 || s.store == nil {
		return nil
	}
	for _, b := range bindings {
		if b.Kind == bindingFormatChannel {
			if _, err := s.store.Channel(ctx, b.ResourceID); err != nil {
				return errors.ErrInvalidArgument.Wrap(err, "Configured channel does not exist: "+b.ResourceID)
			}
		}
	}
	return s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		for _, b := range bindings {
			spec := specs[b.Key]
			switch b.Kind {
			case bindingFormatTable:
				nodeID := base.WorkspaceNodeID(b.ResourceID)
				node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: nodeID}})
				if err != nil {
					return errors.ErrInvalidArgument.Wrap(missingTarget(err), "Configured table does not exist: "+b.ResourceID)
				}
				if node.Kind != "table" {
					return errors.ErrInvalidArgument.New("Configured workspace node is not a table: " + b.ResourceID)
				}
				if len(spec.Fields) > 0 || len(b.Fields) > 0 {
					defRow, err := tx.Definition(nodeID)
					if err != nil {
						return errors.ErrInvalidArgument.Wrap(err, "Cannot read table schema: "+b.ResourceID)
					}
					def, err := defRow.Definition.Decode[model.TableDefinition]()
					if err != nil {
						return err
					}
					byID := make(map[string]model.TableField, len(def.Fields))
					for _, f := range def.Fields {
						byID[string(f.ID)] = f
					}
					specByAlias := make(map[string]configFieldSpec, len(spec.Fields))
					for _, sf := range spec.Fields {
						specByAlias[sf.Alias] = sf
						mappedID := b.Fields[sf.Alias]
						if sf.Required && mappedID == "" {
							return errors.ErrInvalidArgument.Newf("Config %s requires field mapping for alias %q", b.Key, sf.Alias)
						}
						if mappedID != "" {
							col, exists := byID[mappedID]
							if !exists {
								return errors.ErrInvalidArgument.Newf("Config %s field %q (%s) does not exist in table %s", b.Key, sf.Alias, mappedID, b.ResourceID)
							}
							if sf.Kind != "" && col.Kind != sf.Kind {
								return errors.ErrInvalidArgument.Newf("Config %s field %q has kind %q, want %q", b.Key, sf.Alias, col.Kind, sf.Kind)
							}
						}
					}
					for alias, mappedID := range b.Fields {
						if _, declared := specByAlias[alias]; !declared {
							if _, exists := byID[mappedID]; !exists {
								return errors.ErrInvalidArgument.Newf("Config %s field %q (%s) does not exist in table %s", b.Key, alias, mappedID, b.ResourceID)
							}
						}
					}
				}
			case bindingFormatField:
				nodeID := base.WorkspaceNodeID(b.ResourceID)
				node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: nodeID}})
				if err != nil {
					return errors.ErrInvalidArgument.Wrap(missingTarget(err), "Configured field table does not exist: "+b.ResourceID)
				}
				if node.Kind != "table" {
					return errors.ErrInvalidArgument.New("Configured field node is not a table: " + b.ResourceID)
				}
				defRow, err := tx.Definition(nodeID)
				if err != nil {
					return errors.ErrInvalidArgument.Wrap(err, "Cannot read table schema: "+b.ResourceID)
				}
				def, err := defRow.Definition.Decode[model.TableDefinition]()
				if err != nil {
					return err
				}
				fieldID := b.Fields["field"]
				found := false
				for _, f := range def.Fields {
					if string(f.ID) == fieldID {
						if spec.FieldKind != "" && f.Kind != spec.FieldKind {
							return errors.ErrInvalidArgument.Newf("Config %s field %q has kind %q, want %q", b.Key, fieldID, f.Kind, spec.FieldKind)
						}
						found = true
						break
					}
				}
				if !found {
					return errors.ErrInvalidArgument.Newf("Config %s field %q does not exist in table %s", b.Key, fieldID, b.ResourceID)
				}
			}
		}
		return nil
	})
}

func (s *Service) evaluateConfigState(ctx context.Context, row model.PluginPackage, manifest model.PluginManifest) (bool, []string) {
	if !manifest.Configurable() {
		return false, nil
	}
	var missing []string
	sensitive := mergedSensitiveKeys(row, manifest.ConfigSchema)
	effective, err := effectiveConfigProjected(manifest.ConfigSchema, manifest.Config, row.UserConfig, sensitive)
	if err != nil {
		return true, []string{"config"}
	}
	if len(manifest.ConfigSchema) > 0 {
		compiled, cErr := agenttool.CompileSchema(manifest.ConfigSchema)
		if cErr != nil || agenttool.ValidateJSON(compiled, effective) != nil {
			missing = append(missing, "schema")
		}
	}
	specs, _ := parseConfigBindingSpecs(manifest.ConfigSchema)
	overrides, _ := decodeConfigObject(row.UserConfig.Bytes())
	for _, key := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[key]
		res := s.evaluateBindingKey(ctx, key, spec, specs, overrides)
		if res.missing {
			missing = append(missing, key)
		}
	}
	return len(missing) > 0, missing
}

// SetConfigFromTool executes plugin.configure on behalf of an Agent tool.
func (s *Service) SetConfigFromTool(ctx context.Context, name string, rawConfig jsontext.Value, reset bool) (model.PluginConfig, error) {
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return model.PluginConfig{}, err
	}
	if !access.Management {
		return model.PluginConfig{}, errors.ErrPermissionDenied
	}
	if err := checkPluginWriteCaller(ctx, access); err != nil {
		return model.PluginConfig{}, err
	}
	return s.setConfig(ctx, name, rawConfig, reset)
}

// PatchConfig applies an incremental key-level configuration update with optimistic locking (ifMatchConfigVersion).
func (s *Service) PatchConfig(ctx context.Context, name string, patch model.PluginConfigPatch) (model.PluginConfig, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginConfig{}, err
	}
	if len(bytes.TrimSpace(patch.Config)) > 0 && (!patch.Config.IsValid() || patch.Config.Kind() != '{') {
		return model.PluginConfig{}, errors.ErrInvalidArgument.New("Patch config must be a JSON object")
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
		return model.PluginConfig{}, errors.ErrInvalidArgument.New("Plugin does not declare configuration")
	}
	currentVersion := computeConfigVersion(row.UserConfig)
	if patch.IfMatchConfigVersion != "" && patch.IfMatchConfigVersion != currentVersion {
		return model.PluginConfig{}, errors.ErrConflict.New("Plugin configuration version mismatch; reload and retry")
	}

	schemaDefaults := schemaDefaultValues(manifest.ConfigSchema)
	manifestDefaults, err := decodeConfigObject(manifest.Config)
	if err != nil {
		return model.PluginConfig{}, err
	}
	combinedDefaults := mergeConfigMaps(schemaDefaults, manifestDefaults)
	prevOverrides, err := decodeConfigObject(row.UserConfig.Bytes())
	if err != nil {
		return model.PluginConfig{}, err
	}
	prevEffective := mergeConfigMaps(combinedDefaults, prevOverrides)
	nextOverrides := maps.Clone(prevOverrides)
	if nextOverrides == nil {
		nextOverrides = map[string]jsontext.Value{}
	}
	for _, key := range patch.Unset {
		delete(nextOverrides, key)
	}
	sensitive := mergedSensitiveKeys(row, manifest.ConfigSchema)
	if len(bytes.TrimSpace(patch.Config)) > 0 {
		delta, err := decodeConfigObject(patch.Config)
		if err != nil {
			return model.PluginConfig{}, err
		}
		for key, val := range delta {
			if sensitive[key] {
				if prevStr, hasPrev := jsonStringValue(prevEffective[key]); hasPrev && prevStr != "" {
					if incomingStr, ok := jsonStringValue(val); ok && incomingStr == model.MaskKey(prevStr) {
						continue
					}
				}
			}
			nextOverrides[key] = val
		}
	}

	projectedEffective, _ := projectConfigMap(mergeConfigMaps(combinedDefaults, nextOverrides), manifest.ConfigSchema, sensitive)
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

	specs, err := parseConfigBindingSpecs(manifest.ConfigSchema)
	if err != nil {
		return model.PluginConfig{}, err
	}
	var allConfiguredBindings []parsedConfigBinding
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
		allConfiguredBindings = append(allConfiguredBindings, parsed...)
	}
	if err := s.validateBindingResources(ctx, allConfiguredBindings, specs); err != nil {
		return model.PluginConfig{}, err
	}

	var nextUserConfig sqltype.JSON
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
	nextUserConfig, nextSecretKeys, _, err := reconcileSecretKeys(manifest.ConfigSchema, manifest.ConfigSchema, nextUserConfig, row.SecretKeysJSON)
	if err != nil {
		return model.PluginConfig{}, err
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
			} else if computeConfigVersion(current.UserConfig) != currentVersion || (row.Digest != "" && current.Digest != row.Digest) {
				return errors.ErrConflict.New("Plugin or configuration changed concurrently; reload and retry")
			}
		} else {
			current, err := tx.PluginPackage(name)
			if err != nil {
				return err
			}
			if current.Digest != row.Digest || computeConfigVersion(current.UserConfig) != currentVersion {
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
