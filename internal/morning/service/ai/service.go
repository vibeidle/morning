// Package ai manages shared instance model configuration, Skills, and tool instances without holding session or execution state.
package ai

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Settings provides the persisted settings needed for model configuration.
type Settings interface {
	Get(context.Context, string) (string, error)
	Set(context.Context, string, string, string) error
}

// ExternalSkillProvider lists live read-only external Skills (from enabled plugins or Channels).
type ExternalSkillProvider func(context.Context) ([]model.Skill, error)

// Service resolves execution resources centrally; API or management tool entry points authorize writes.
type Service struct {
	store           *db.Store
	settings        Settings
	tools           *tool.Registry
	mu              sync.Mutex
	skillMu         sync.Mutex
	builtinMu       sync.RWMutex
	builtinSkills   map[base.SkillID]model.Skill
	pluginSkills    ExternalSkillProvider
	allPluginSkills ExternalSkillProvider
	channelSkills   ExternalSkillProvider
	routes          map[routeKey]*weightedRoute
	client          *llm.Client
}

// New injects initialized instance resources.
func New(store *db.Store, settings Settings, tools *tool.Registry, client *llm.Client) *Service {
	return &Service{
		store:         store,
		settings:      settings,
		tools:         tools,
		builtinSkills: make(map[base.SkillID]model.Skill),
		client:        client,
	}
}

type (
	atomicMuHeldKey      struct{}
	atomicSkillMuHeldKey struct{}
)

// WithAtomicApprovalLock acquires s.mu before an outer morning.db write transaction begins so atomic
// pending-action approval for model.provider, httptool.save, and system.set defaults follows the
// global lock order (Service.mu -> morning.db WriteTx).
func (s *Service) WithAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || ctx.Value(atomicMuHeldKey{}) == s {
		return fn(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return fn(context.WithValue(ctx, atomicMuHeldKey{}, s))
}

// WithSkillAtomicApprovalLock acquires s.skillMu before an outer morning.db write transaction begins
// for atomic skill.save approvals.
func (s *Service) WithSkillAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || ctx.Value(atomicSkillMuHeldKey{}) == s {
		return fn(ctx)
	}
	s.skillMu.Lock()
	defer s.skillMu.Unlock()
	return fn(context.WithValue(ctx, atomicSkillMuHeldKey{}, s))
}

func (s *Service) lockMu(ctx context.Context) func() {
	if ctx.Value(atomicMuHeldKey{}) == s {
		return func() {}
	}
	s.mu.Lock()
	return s.mu.Unlock
}

func (s *Service) lockSkillMu(ctx context.Context) func() {
	if ctx.Value(atomicSkillMuHeldKey{}) == s {
		return func() {}
	}
	s.skillMu.Lock()
	return s.skillMu.Unlock
}

// RegisterBuiltinSkill registers a built-in default Skill definition in memory.
func (s *Service) RegisterBuiltinSkill(def model.Skill) {
	def.Source = model.SkillSourceBuiltin
	def.Disabled = false
	def.Overridden = false
	def.ReadOnly = false
	def.CreatedAt = time.Time{}
	def.UpdatedAt = time.Time{}
	s.builtinMu.Lock()
	if s.builtinSkills == nil {
		s.builtinSkills = make(map[base.SkillID]model.Skill)
	}
	s.builtinSkills[def.ID] = def
	s.builtinMu.Unlock()
}

// SetExternalSkills connects external read-only Skill providers for plugins and Channels.
func (s *Service) SetExternalSkills(pluginSkills, channelSkills ExternalSkillProvider) {
	s.builtinMu.Lock()
	s.pluginSkills = pluginSkills
	s.channelSkills = channelSkills
	s.builtinMu.Unlock()
}

// SetAllPluginSkills connects the provider that includes skills from disabled plugins (used by M3 Skill Detach).
func (s *Service) SetAllPluginSkills(provider ExternalSkillProvider) {
	s.builtinMu.Lock()
	s.allPluginSkills = provider
	s.builtinMu.Unlock()
}

func (s *Service) externalProviders() (ExternalSkillProvider, ExternalSkillProvider) {
	s.builtinMu.RLock()
	p, c := s.pluginSkills, s.channelSkills
	s.builtinMu.RUnlock()
	return p, c
}

func (s *Service) allPluginSkillProvider() ExternalSkillProvider {
	s.builtinMu.RLock()
	p := s.allPluginSkills
	if p == nil {
		p = s.pluginSkills
	}
	s.builtinMu.RUnlock()
	return p
}

func (s *Service) loadExternalSkills(ctx context.Context) (map[base.SkillID]model.Skill, error) {
	pluginProvider, channelProvider := s.externalProviders()
	out := make(map[base.SkillID]model.Skill)
	collect := func(provider ExternalSkillProvider) error {
		if provider == nil {
			return nil
		}
		items, err := provider(ctx)
		if err != nil {
			return err
		}
		for _, item := range items {
			if item.ID.IsBare() || item.ID.Validate() != nil {
				continue
			}
			item.ReadOnly = true
			item.Overridden = false
			item.Disabled = false
			item.CreatedAt = time.Time{}
			item.UpdatedAt = time.Time{}
			out[item.ID] = item
		}
		return nil
	}
	if err := collect(pluginProvider); err != nil {
		return nil, err
	}
	if err := collect(channelProvider); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) lookupExternalSkill(ctx context.Context, id base.SkillID) (model.Skill, error) {
	src, _, _, ok := base.ParseExternalSkillID(id)
	if !ok {
		return model.Skill{}, errors.ErrNotFound
	}
	pluginProvider, channelProvider := s.externalProviders()
	var provider ExternalSkillProvider
	switch src {
	case model.SkillSourcePlugin:
		provider = pluginProvider
	case model.SkillSourceChannel:
		provider = channelProvider
	default:
		return model.Skill{}, errors.ErrNotFound
	}
	if provider == nil {
		return model.Skill{}, errors.ErrNotFound
	}
	items, err := provider(ctx)
	if err != nil {
		return model.Skill{}, err
	}
	for _, item := range items {
		if item.ID == id {
			item.ReadOnly = true
			item.Overridden = false
			item.Disabled = false
			item.CreatedAt = time.Time{}
			item.UpdatedAt = time.Time{}
			return item, nil
		}
	}
	return model.Skill{}, errors.ErrNotFound
}

func (s *Service) lookupBuiltinSkill(id base.SkillID) (model.Skill, bool) {
	s.builtinMu.RLock()
	def, ok := s.builtinSkills[id]
	s.builtinMu.RUnlock()
	return def, ok
}

func (s *Service) snapshotBuiltinSkills() map[base.SkillID]model.Skill {
	s.builtinMu.RLock()
	out := make(map[base.SkillID]model.Skill, len(s.builtinSkills))
	maps.Copy(out, s.builtinSkills)
	s.builtinMu.RUnlock()
	return out
}

func normalizeSkill(row model.Skill, def model.Skill, isBuiltin bool) model.Skill {
	row.ReadOnly = false
	if isBuiltin {
		row.Source = model.SkillSourceBuiltin
		row.Overridden = row.Name != def.Name || row.Description != def.Description || row.Content != def.Content
		return row
	}
	if row.Source == "" {
		row.Source = model.SkillSourceUser
	}
	row.Overridden = false
	return row
}

func applyExternalOverlay(ext model.Skill, overlay model.Skill) model.Skill {
	ext.Disabled = overlay.Disabled
	ext.UpdatedAt = overlay.UpdatedAt
	ext.ReadOnly = true
	ext.Overridden = false
	return ext
}

// EnsureBuiltinSkillSource normalizes a legacy DB overlay row's source column to builtin.
func (s *Service) EnsureBuiltinSkillSource(ctx context.Context, id base.SkillID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	if _, ok := s.lookupBuiltinSkill(id); !ok {
		return nil
	}
	return s.store.EnsureSkillSource(ctx, id, model.SkillSourceBuiltin)
}

// Skills queries shared instance Skills, merging DB rows, built-in defaults, and external plugin/Channel Skills.
func (s *Service) Skills(ctx context.Context, page model.Page) ([]model.Skill, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	rows, err := s.store.AllSkills(ctx)
	if err != nil {
		return nil, err
	}
	builtins := s.snapshotBuiltinSkills()
	externals, err := s.loadExternalSkills(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[base.SkillID]model.Skill, len(rows)+len(builtins)+len(externals))
	maps.Copy(byID, builtins)
	maps.Copy(byID, externals)
	for _, row := range rows {
		if row.Source == model.SkillSourcePlugin || row.Source == model.SkillSourceChannel || !row.ID.IsBare() {
			if ext, ok := externals[row.ID]; ok {
				byID[row.ID] = applyExternalOverlay(ext, row)
			}
			continue
		}
		def, isBuiltin := builtins[row.ID]
		byID[row.ID] = normalizeSkill(row, def, isBuiltin)
	}
	result := make([]model.Skill, 0, len(byID))
	for id, row := range byID {
		if (page.After == "" || string(id) > page.After) && (page.Before == "" || page.Before == database.KeyPageEnd || string(id) < page.Before) {
			result = append(result, row)
		}
	}
	slices.SortFunc(result, func(a, b model.Skill) int { return cmp.Compare(a.ID, b.ID) })
	if page.Before != "" {
		return result[max(0, len(result)-limit):], nil
	}
	return result[:min(limit, len(result))], nil
}

// Skill reads one Skill by canonical ID, merging DB overlays with built-in or external live definitions.
func (s *Service) Skill(ctx context.Context, id base.SkillID) (model.Skill, error) {
	if err := id.Validate(); err != nil {
		return model.Skill{}, err
	}
	if !id.IsBare() {
		ext, err := s.lookupExternalSkill(ctx, id)
		if err != nil {
			return model.Skill{}, err
		}
		overlay, err := s.store.Skill(ctx, id)
		if err == nil {
			return applyExternalOverlay(ext, overlay), nil
		}
		if errors.Is(err, errors.ErrNotFound) {
			return ext, nil
		}
		return model.Skill{}, err
	}
	def, isBuiltin := s.lookupBuiltinSkill(id)
	row, err := s.store.Skill(ctx, id)
	if err == nil {
		if row.Source == model.SkillSourcePlugin || row.Source == model.SkillSourceChannel {
			return model.Skill{}, errors.ErrNotFound
		}
		return normalizeSkill(row, def, isBuiltin), nil
	}
	if errors.Is(err, errors.ErrNotFound) && isBuiltin {
		return def, nil
	}
	return model.Skill{}, err
}

// CreateSkill creates a named Skill with a bare semantic ID and nonempty body.
func (s *Service) CreateSkill(ctx context.Context, row *model.Skill) error {
	if !row.ID.IsBare() {
		return errors.ErrInvalidArgument.New("Invalid skill ID")
	}
	if _, isBuiltin := s.lookupBuiltinSkill(row.ID); isBuiltin {
		return errors.ErrConflict.New("Skill ID is reserved by a builtin skill")
	}
	if strings.TrimSpace(row.Name) == "" || strings.TrimSpace(row.Content) == "" {
		return errors.ErrInvalidArgument.New("Skill name and content are required")
	}
	if row.Source == "" {
		row.Source = model.SkillSourceUser
	} else if row.Source != model.SkillSourceUser && row.Source != model.SkillSourceAgent {
		return errors.ErrInvalidArgument.New("Skill source must be user or agent")
	}
	row.Overridden = false
	row.ReadOnly = false
	return s.store.CreateSkill(ctx, row)
}

// UpdateSkill updates only supplied top-level fields, managing built-in and external overlay rows transparently.
func (s *Service) UpdateSkill(ctx context.Context, id base.SkillID, name, description, content *string, disabled *bool) (model.Skill, error) {
	if err := id.Validate(); err != nil {
		return model.Skill{}, err
	}
	unlock := s.lockSkillMu(ctx)
	defer unlock()

	if !id.IsBare() {
		ext, err := s.lookupExternalSkill(ctx, id)
		if err != nil {
			return model.Skill{}, err
		}
		if name != nil || description != nil || content != nil {
			return model.Skill{}, errors.ErrInvalidArgument.New("External skills are read-only; only disabled can be toggled.")
		}
		if disabled == nil {
			return s.Skill(ctx, id)
		}
		if !*disabled {
			if err := s.store.DeleteSkill(ctx, id); err != nil && !errors.Is(err, errors.ErrNotFound) {
				return ext, err
			}
			return ext, nil
		}
		_, err = s.store.Skill(ctx, id)
		switch {
		case err == nil:
			if err := s.store.UpdateSkill(ctx, id, map[string]any{
				"source":      ext.Source,
				"disabled":    true,
				"name":        "",
				"description": "",
				"content":     "",
			}); err != nil {
				return ext, err
			}
		case errors.Is(err, errors.ErrNotFound):
			overlay := model.Skill{
				ID:       id,
				Source:   ext.Source,
				Disabled: true,
			}
			if err := s.store.CreateSkill(ctx, &overlay); err != nil {
				return ext, err
			}
		default:
			return ext, err
		}
		return s.Skill(ctx, id)
	}

	def, isBuiltin := s.lookupBuiltinSkill(id)
	if isBuiltin {
		existing, err := s.store.Skill(ctx, id)
		hasOverlay := err == nil
		if err != nil && !errors.Is(err, errors.ErrNotFound) {
			return model.Skill{}, err
		}
		current := def
		if hasOverlay {
			current = normalizeSkill(existing, def, true)
		}
		if name == nil && description == nil && content == nil && disabled == nil {
			return current, nil
		}
		next := current
		if name != nil {
			if strings.TrimSpace(*name) == "" {
				return current, errors.ErrInvalidArgument.New("Skill name is required")
			}
			next.Name = *name
		}
		if description != nil {
			next.Description = *description
		}
		if content != nil {
			if strings.TrimSpace(*content) == "" {
				return current, errors.ErrInvalidArgument.New("Skill content is required")
			}
			next.Content = *content
		}
		if disabled != nil {
			next.Disabled = *disabled
		}
		matchesDefault := next.Name == def.Name && next.Description == def.Description && next.Content == def.Content
		if matchesDefault && !next.Disabled {
			if hasOverlay {
				if err := s.store.DeleteSkill(ctx, id); err != nil && !errors.Is(err, errors.ErrNotFound) {
					return current, err
				}
			}
			return def, nil
		}
		if !hasOverlay {
			overlay := model.Skill{
				ID:          id,
				Name:        next.Name,
				Description: next.Description,
				Content:     next.Content,
				Source:      model.SkillSourceBuiltin,
				Disabled:    next.Disabled,
			}
			if err := s.store.CreateSkill(ctx, &overlay); err != nil {
				return current, err
			}
			return s.Skill(ctx, id)
		}
		fields := map[string]any{
			"name":        next.Name,
			"description": next.Description,
			"content":     next.Content,
			"source":      model.SkillSourceBuiltin,
			"disabled":    next.Disabled,
		}
		if err := s.store.UpdateSkill(ctx, id, fields); err != nil {
			return current, err
		}
		return s.Skill(ctx, id)
	}

	row, err := s.Skill(ctx, id)
	if err != nil {
		return row, err
	}
	fields := map[string]any{}
	if name != nil {
		if strings.TrimSpace(*name) == "" {
			return row, errors.ErrInvalidArgument.New("Skill name is required")
		}
		fields["name"] = *name
	}
	if description != nil {
		fields["description"] = *description
	}
	if content != nil {
		if strings.TrimSpace(*content) == "" {
			return row, errors.ErrInvalidArgument.New("Skill content is required")
		}
		fields["content"] = *content
	}
	if disabled != nil {
		fields["disabled"] = *disabled
	}
	if len(fields) == 0 {
		return row, nil
	}
	if err := s.store.UpdateSkill(ctx, id, fields); err != nil {
		return row, err
	}
	return s.Skill(ctx, id)
}

// ResetSkill restores a built-in Skill's editable fields to defaults while preserving its disabled state.
func (s *Service) ResetSkill(ctx context.Context, id base.SkillID) (model.Skill, error) {
	if err := id.Validate(); err != nil {
		return model.Skill{}, err
	}
	unlock := s.lockSkillMu(ctx)
	defer unlock()

	def, isBuiltin := s.lookupBuiltinSkill(id)
	if !isBuiltin {
		if !id.IsBare() {
			if _, err := s.lookupExternalSkill(ctx, id); err != nil {
				return model.Skill{}, err
			}
			return model.Skill{}, errors.ErrInvalidArgument.New("Only builtin skills can be reset")
		}
		if _, err := s.store.Skill(ctx, id); err != nil {
			return model.Skill{}, err
		}
		return model.Skill{}, errors.ErrInvalidArgument.New("Only builtin skills can be reset")
	}

	existing, err := s.store.Skill(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return def, nil
	}
	if err != nil {
		return model.Skill{}, err
	}
	if !existing.Disabled {
		if err := s.store.DeleteSkill(ctx, id); err != nil && !errors.Is(err, errors.ErrNotFound) {
			return model.Skill{}, err
		}
		return def, nil
	}
	fields := map[string]any{
		"name":        def.Name,
		"description": def.Description,
		"content":     def.Content,
		"source":      model.SkillSourceBuiltin,
		"disabled":    true,
	}
	if err := s.store.UpdateSkill(ctx, id, fields); err != nil {
		return model.Skill{}, err
	}
	return s.Skill(ctx, id)
}

// DeleteSkill physically deletes a non-builtin, non-external Skill; later reference resolution fails explicitly.
func (s *Service) DeleteSkill(ctx context.Context, id base.SkillID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	if _, isBuiltin := s.lookupBuiltinSkill(id); isBuiltin {
		return errors.ErrInvalidArgument.New("Builtin skills cannot be deleted")
	}
	if !id.IsBare() {
		if _, err := s.lookupExternalSkill(ctx, id); err != nil {
			return err
		}
		return errors.ErrInvalidArgument.New("External skills cannot be deleted")
	}
	return s.store.DeleteSkill(ctx, id)
}

func truncateSkillBaseID(raw string, maxLen int) string {
	if len(raw) <= maxLen {
		return raw
	}
	return strings.TrimRight(raw[:maxLen], "-_")
}

// DetachSkill copies an external plugin Skill into an editable user-owned Skill (with a bare ID <=64 bytes)
// and disables the original plugin skill overlay in one single transaction (M3).
// Allowed even when the owning plugin is currently disabled.
func (s *Service) DetachSkill(ctx context.Context, id base.SkillID) (model.PluginSkillDetachResult, error) {
	if err := id.Validate(); err != nil {
		return model.PluginSkillDetachResult{}, err
	}
	src, pkgName, localKey, ok := base.ParseExternalSkillID(id)
	if !ok || src != model.SkillSourcePlugin {
		return model.PluginSkillDetachResult{}, errors.ErrInvalidArgument.New("Only plugin skills can be detached")
	}
	unlock := s.lockSkillMu(ctx)
	defer unlock()

	provider := s.allPluginSkillProvider()
	if provider == nil {
		return model.PluginSkillDetachResult{}, errors.ErrUnavailable.New("Plugin skill provider is unavailable")
	}
	items, err := provider(ctx)
	if err != nil {
		return model.PluginSkillDetachResult{}, err
	}
	var ext model.Skill
	found := false
	for _, item := range items {
		if item.ID == id {
			ext = item
			found = true
			break
		}
	}
	if !found {
		return model.PluginSkillDetachResult{}, errors.ErrNotFound.New("Plugin skill not found: " + string(id))
	}

	builtins := s.snapshotBuiltinSkills()
	existingRows, err := s.store.AllSkills(ctx)
	if err != nil {
		return model.PluginSkillDetachResult{}, err
	}
	taken := make(map[base.SkillID]bool, len(builtins)+len(existingRows))
	for k := range builtins {
		taken[k] = true
	}
	for _, r := range existingRows {
		taken[r.ID] = true
	}

	baseCandidate := localKey
	if base.SkillID(baseCandidate).Validate() != nil || !base.SkillID(baseCandidate).IsBare() {
		baseCandidate = pkgName + "-" + localKey
	}
	baseCandidate = truncateSkillBaseID(baseCandidate, 64)
	var chosen base.SkillID
	for i := range 1000 {
		candStr := baseCandidate
		if i > 0 {
			suffix := fmt.Sprintf("-%d", i+1)
			candStr = truncateSkillBaseID(baseCandidate, 64-len(suffix)) + suffix
		}
		cand := base.SkillID(candStr)
		if cand.IsBare() && cand.Validate() == nil && !taken[cand] {
			chosen = cand
			break
		}
	}
	if chosen == "" {
		return model.PluginSkillDetachResult{}, errors.ErrConflict.New("Unable to allocate unique detached skill ID")
	}

	copyRow := model.Skill{
		ID:          chosen,
		Name:        cmp.Or(strings.TrimSpace(ext.Name), string(chosen)),
		Description: ext.Description,
		Content:     ext.Content,
		Source:      model.SkillSourceUser,
		Disabled:    false,
	}
	if err := s.store.DetachPluginSkill(ctx, &copyRow, id, time.Now()); err != nil {
		return model.PluginSkillDetachResult{}, err
	}
	return model.PluginSkillDetachResult{
		Skill:              copyRow,
		DisabledOriginalID: id,
	}, nil
}

// Templates lists only configuration templates that can create tools.
func (s *Service) Templates() []tool.ToolDefinition {
	result := []tool.ToolDefinition{}
	for _, d := range s.tools.Definitions() {
		if d.RequiresConfig {
			result = append(result, d)
		}
	}
	return result
}

// Tools merges built-in and configured tools with shared ID pagination; templates are excluded.
func (s *Service) Tools(ctx context.Context, page model.Page) ([]model.ToolResource, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	rows, err := s.store.Tools(ctx, page)
	if err != nil {
		return nil, err
	}
	result := make([]model.ToolResource, 0, len(rows))
	for _, row := range rows {
		v, err := s.toolResource(row, false)
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	for _, d := range s.tools.Definitions() {
		if !d.RequiresConfig && d.ID > page.After && (page.Before == "" || page.Before == database.KeyPageEnd || d.ID < page.Before) {
			v, err := s.Tool(ctx, base.ToolID(d.ID))
			if err != nil {
				return nil, err
			}
			result = append(result, v)
		}
	}
	slices.SortFunc(result, func(a, b model.ToolResource) int { return cmp.Compare(a.Tool.ID, b.Tool.ID) })
	if page.Before != "" {
		return result[max(0, len(result)-limit):], nil
	}
	return result[:min(limit, len(result))], nil
}

// Tool retrieves an executable tool; templates cannot be queried as tools.
// Registered builtins may use dotted names such as doc.edit; only configured instances follow base.ToolID.
func (s *Service) Tool(ctx context.Context, id base.ToolID) (model.ToolResource, error) {
	if err := id.Validate(); err != nil && !s.tools.Contains(string(id)) {
		return model.ToolResource{}, err
	}
	for _, d := range s.tools.Definitions() {
		if d.ID == string(id) {
			if d.RequiresConfig {
				return model.ToolResource{}, errors.ErrNotFound
			}
			resource, err := s.toolResource(model.Tool{ID: id, Name: d.Name, Description: d.Description}, true)
			resource.Domain = d.Domain
			return resource, err
		}
	}
	row, err := s.store.Tool(ctx, id)
	if err != nil {
		return model.ToolResource{}, err
	}
	return s.toolResource(row, false)
}

func (s *Service) toolResource(row model.Tool, builtin bool) (model.ToolResource, error) {
	implementation := row.Template
	config := row.Config.Bytes()
	if builtin {
		implementation = string(row.ID)
		config = nil
	}
	resolved, err := s.tools.Resolve(string(row.ID), implementation, row.Name, row.Description, config)
	if err != nil {
		return model.ToolResource{}, err
	}
	return model.ToolResource{Kind: resolved.Kind, Format: resolved.Format, Tool: row, Builtin: builtin, InputSchema: resolved.InputSchema, ReadOnly: resolved.ReadOnly, ManagementOnly: resolved.ManagementOnly, TimeoutSeconds: resolved.TimeoutSeconds}, nil
}

// CreateTool validates template configuration and naming conflicts before saving the instance.
func (s *Service) CreateTool(ctx context.Context, row *model.Tool) error {
	row.Name = cmp.Or(row.Name, string(row.ID))
	if err := s.validateTool(row); err != nil {
		return err
	}
	return s.store.CreateTool(ctx, row)
}

// UpdateTool preserves the stable ID and implementation template; a supplied Config replaces that field completely.
func (s *Service) UpdateTool(ctx context.Context, id base.ToolID, name, description *string, config *jsontext.Value) (model.Tool, error) {
	if s.tools.Contains(string(id)) {
		return model.Tool{}, errors.ErrInvalidArgument.New("Builtin tools cannot be modified")
	}
	unlock := s.lockMu(ctx)
	defer unlock()
	row, err := s.store.Tool(ctx, id)
	if err != nil {
		return row, err
	}
	fields := map[string]any{}
	if name != nil {
		row.Name = *name
		fields["name"] = *name
	}
	if description != nil {
		row.Description = *description
		fields["description"] = *description
	}
	if config != nil {
		row.Config, err = sqltype.ParseJSON(*config)
		if err != nil {
			return row, err
		}
		fields["config"] = row.Config
	}
	if len(fields) == 0 {
		return row, nil
	}
	if err := s.validateTool(&row); err != nil {
		return row, err
	}
	if err := s.store.UpdateTool(ctx, id, fields); err != nil {
		return row, err
	}
	return s.store.Tool(ctx, id)
}

// DeleteTool deletes only configured instances, never registered definitions.
func (s *Service) DeleteTool(ctx context.Context, id base.ToolID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	if s.tools.Contains(string(id)) {
		return errors.ErrInvalidArgument.New("Builtin tools cannot be deleted")
	}
	return s.store.DeleteTool(ctx, id)
}

func (s *Service) validateTool(row *model.Tool) error {
	if err := row.ID.Validate(); err != nil {
		return err
	}
	if s.tools.Contains(string(row.ID)) {
		return errors.ErrConflict.New("Tool ID is reserved by a builtin definition")
	}
	if strings.TrimSpace(row.Name) == "" {
		return errors.ErrInvalidArgument.New("Tool name is required")
	}
	_, err := s.tools.Resolve(string(row.ID), row.Template, row.Name, row.Description, row.Config.Bytes())
	return err
}

// ResolveTool returns a full snapshot for execution configuration assembly rather than a persisted entity.
func (s *Service) ResolveTool(ctx context.Context, id base.ToolID) (tool.ResolvedTool, error) {
	if s.tools.Contains(string(id)) {
		return s.tools.Resolve(string(id), string(id), "", "", nil)
	}
	row, err := s.store.Tool(ctx, id)
	if err != nil {
		return tool.ResolvedTool{}, err
	}
	return s.tools.Resolve(string(id), row.Template, row.Name, row.Description, row.Config.Bytes())
}

// ResolveSkills concatenates Skills in explicit reference order without guessing by name or automatically appending global memory.
func (s *Service) ResolveSkills(ctx context.Context, ids []base.SkillID) (string, error) {
	var text strings.Builder
	seen := make(map[base.SkillID]bool)
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		row, err := s.Skill(ctx, id)
		if err != nil {
			return "", err
		}
		if row.Disabled {
			continue
		}
		if text.Len() > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString(row.Content)
	}
	return text.String(), nil
}
