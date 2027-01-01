// Package tool registers and executes tools and validates their JSON schemas.
package tool

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// Entry is an implementation registered during assembly; it does not load code from configuration.
type Entry struct {
	// Definition contains fixed capabilities and the template schema.
	Definition ToolDefinition
	// Resolve builds an instance from a template; it is unset for capabilities requiring no configuration.
	Resolve func(id, name, description string, config jsontext.Value) (ResolvedTool, error)
	// ParseInput validates raw text without side effects; custom registrations must supply it.
	ParseInput func(string) error
	// ValidateArgs optionally performs stateless semantic argument validation after JSON Schema checks
	// and before approval card creation or execution.
	ValidateArgs func(jsontext.Value) error
	// Execute runs a resolved tool; business implementations must recheck actual authorization using the call context.
	Execute func(context.Context, ResolvedTool, jsontext.Value) (string, error)
	// WithAtomicLock, when set, acquires any service mutex or semaphore that must precede an outer
	// morning.db write transaction during atomic pending-action approval (global lock order: Service.mu -> DB WriteTx).
	WithAtomicLock func(ctx context.Context, fn func(context.Context) error) error
	// IsAtomic, when set, reports whether invoking this tool with args mutates morning.db exclusively
	// and can execute inside an atomic pending-action approval transaction.
	IsAtomic func(args jsontext.Value) bool
}

// Registry stores capabilities registered during assembly and is read-only at runtime; implementation order matches display order.
type Registry struct {
	entries         []Entry
	internalToAlias map[string]string
	aliasToInternal map[string]string
}

// NewRegistry checks duplicate IDs and required metadata; runtime changes are forbidden after registration.
func NewRegistry(entries []Entry) (*Registry, error) {
	r := &Registry{
		internalToAlias: map[string]string{},
		aliasToInternal: map[string]string{},
	}
	if err := r.Register(entries...); err != nil {
		return nil, err
	}
	return r, nil
}

// Register appends definitions only during single-threaded application assembly and must finish before callers start.
// Modify the catalog only after the entire batch passes validation; runtime registration and replacement are unsupported.
func (r *Registry) Register(entries ...Entry) error {
	seen := make(map[string]bool)
	seenAliases := make(map[string]string)
	for _, entry := range r.entries {
		seen[entry.Definition.ID] = true
		if !entry.Definition.RequiresConfig {
			alias := strings.ReplaceAll(entry.Definition.ID, ".", "_")
			seenAliases[alias] = entry.Definition.ID
		}
	}
	validated := make([]Entry, 0, len(entries))
	newAliases := make(map[string]string, len(entries))
	for _, entry := range entries {
		d := entry.Definition
		if !id.ValidToolName(d.ID) || d.ID == llm.SchemaToolName || seen[d.ID] || d.TimeoutSeconds <= 0 || entry.Execute == nil {
			return errors.ErrInvalidArgument.New("Invalid or duplicate tool definition")
		}
		seen[d.ID] = true
		if !d.RequiresConfig {
			alias := strings.ReplaceAll(d.ID, ".", "_")
			if existing, ok := seenAliases[alias]; ok && existing != d.ID {
				return errors.ErrInvalidArgument.New("Tool alias collision between " + existing + " and " + d.ID)
			}
			seenAliases[alias] = d.ID
			newAliases[d.ID] = alias
		}
		if d.Kind != "" && d.Kind != llm.ToolFunction && d.Kind != llm.ToolCustom {
			return errors.ErrInvalidArgument.New("Invalid tool kind")
		}
		if d.Kind == llm.ToolCustom && entry.ParseInput == nil {
			return errors.ErrInvalidArgument.New("Custom tools require a raw input parser")
		}
		if d.RequiresConfig {
			if entry.Resolve == nil {
				return errors.ErrInvalidArgument.New("Tool template resolver is required")
			}
			if _, err := CompileSchema(d.ConfigSchema); err != nil {
				return err
			}
		} else if d.Kind != llm.ToolCustom {
			if _, err := CompileSchema(d.InputSchema); err != nil {
				return err
			}
		}
		entry.Definition = cloneDefinition(d)
		validated = append(validated, entry)
	}
	r.entries = append(r.entries, validated...)
	if r.internalToAlias == nil {
		r.internalToAlias = map[string]string{}
	}
	if r.aliasToInternal == nil {
		r.aliasToInternal = map[string]string{}
	}
	for internal, alias := range newAliases {
		r.internalToAlias[internal] = alias
		r.aliasToInternal[alias] = internal
	}
	return nil
}

// BuiltinAlias returns the underscore alias for a registered built-in tool ID.
func (r *Registry) BuiltinAlias(internal string) (string, bool) {
	if r == nil {
		return "", false
	}
	alias, ok := r.internalToAlias[internal]
	return alias, ok
}

// ResolveBuiltinAlias maps an underscore alias back to its registered built-in tool ID.
func (r *Registry) ResolveBuiltinAlias(alias string) (string, bool) {
	if r == nil {
		return "", false
	}
	internal, ok := r.aliasToInternal[alias]
	return internal, ok
}

// NormalizeBuiltinName resolves a built-in underscore alias to its canonical internal name; exact internal names win.
func (r *Registry) NormalizeBuiltinName(name string) string {
	if r == nil || name == "" {
		return name
	}
	if r.Contains(name) {
		return name
	}
	if internal, ok := r.aliasToInternal[name]; ok {
		return internal
	}
	return name
}

// Definitions returns the display catalog without instance configuration or credentials.
func (r *Registry) Definitions() []ToolDefinition {
	result := make([]ToolDefinition, 0, len(r.entries))
	for _, entry := range r.entries {
		result = append(result, cloneDefinition(entry.Definition))
	}
	return result
}

// Contains reports whether a name is already occupied by a built-in capability or template.
func (r *Registry) Contains(name string) bool {
	for _, e := range r.entries {
		if e.Definition.ID == name {
			return true
		}
	}
	return false
}

// Resolve resolves a built-in tool or template instance; a template name cannot directly identify an executable instance.
func (r *Registry) Resolve(name, definitionID, title, description string, config jsontext.Value) (ResolvedTool, error) {
	if !id.ValidToolName(name) || name == llm.SchemaToolName {
		return ResolvedTool{}, errors.ErrInvalidArgument.New("Invalid tool ID")
	}
	for _, e := range r.entries {
		if e.Definition.ID != definitionID {
			continue
		}
		d := cloneDefinition(e.Definition)
		if !d.RequiresConfig {
			if name != d.ID || len(config) > 0 {
				return ResolvedTool{}, errors.ErrInvalidArgument.New("Builtin tools do not accept instance configuration")
			}
			return ResolvedTool{Kind: d.Kind, Format: d.Format, ID: d.ID, DefinitionID: d.ID, Name: d.Name, Description: d.Description, InputSchema: append(jsontext.Value(nil), d.InputSchema...), ManagementOnly: d.ManagementOnly, ReadOnly: d.ReadOnly, TimeoutSeconds: d.TimeoutSeconds}, nil
		}
		if name == d.ID && len(config) == 0 {
			return ResolvedTool{}, errors.ErrInvalidArgument.New("Tool template requires a configured instance")
		}
		if r.Contains(name) {
			return ResolvedTool{}, errors.ErrConflict.New("Tool ID is reserved by a builtin definition")
		}
		schema, err := CompileSchema(d.ConfigSchema)
		if err != nil {
			return ResolvedTool{}, err
		}
		if err := ValidateJSON(schema, config); err != nil {
			return ResolvedTool{}, err
		}
		t, err := e.Resolve(name, title, description, config)
		if err != nil {
			return ResolvedTool{}, err
		}
		t.ManagementOnly = d.ManagementOnly
		t.Kind, t.Format = d.Kind, d.Format
		return t, nil
	}
	return ResolvedTool{}, errors.ErrNotFound.New("Tool implementation is not registered")
}

// Execute calls the registered implementation; management/readOnly come from the host, never model arguments.
// It resolves permissions again from the registered implementation and frozen configuration before each call.
func (r *Registry) Execute(ctx context.Context, t ResolvedTool, args jsontext.Value, management, readOnly bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	for _, entry := range r.entries {
		if entry.Definition.ID != t.DefinitionID {
			continue
		}
		resolved, err := r.Resolve(t.ID, t.DefinitionID, t.Name, t.Description, t.Config)
		if err != nil {
			return "", err
		}
		if resolved.ManagementOnly && !management || readOnly && !resolved.ReadOnly {
			return "", errors.ErrPermissionDenied.New("Tool is not permitted in this execution")
		}
		if resolved.Kind == llm.ToolCustom {
			var input string
			if args.Kind() != '"' || json.Unmarshal(args, &input) != nil {
				return "", Correctable(errors.ErrInvalidArgument.New("Custom tool input must be a JSON string"))
			}
			if err := entry.ParseInput(input); err != nil {
				return "", Correctable(err)
			}
		} else {
			schema, err := CompileSchema(resolved.InputSchema)
			if err != nil {
				return "", err
			}
			if err := ValidateJSON(schema, args); err != nil {
				if !resolved.ReadOnly {
					return "", PreWriteFailure(PreDispatchError(err), resolved.InputSchema)
				}
				return "", err
			}
			if entry.ValidateArgs != nil {
				if err := entry.ValidateArgs(args); err != nil {
					if !resolved.ReadOnly {
						return "", PreWriteFailure(PreDispatchError(err), resolved.InputSchema)
					}
					return "", err
				}
			}
		}
		callCtx, cancel := context.WithTimeout(ctx, time.Duration(resolved.TimeoutSeconds)*time.Second)
		defer cancel()
		if err := callCtx.Err(); err != nil {
			return "", err
		}
		var cursor *WriteCursor
		if !resolved.ReadOnly {
			callCtx, cursor = TrackWrite(callCtx)
		}
		result, err := entry.Execute(callCtx, resolved, args)
		if err == nil {
			err = callCtx.Err()
		}
		if err != nil && (cursor.BeforeWrite() || isArgumentFailure(err)) && callCtx.Err() == nil {
			err = PreWriteFailure(err, resolved.InputSchema)
		}
		return result, err
	}
	return "", errors.ErrNotFound.New("Tool implementation is not registered")
}

// WithAtomicLock acquires any registered service mutex/semaphore for definitionID before running fn.
func (r *Registry) WithAtomicLock(ctx context.Context, definitionID string, fn func(context.Context) error) error {
	if r != nil {
		for _, e := range r.entries {
			if e.Definition.ID == definitionID && e.WithAtomicLock != nil {
				return e.WithAtomicLock(ctx, fn)
			}
		}
	}
	return fn(ctx)
}

// IsAtomic reports whether definitionID is registered as an atomic morning.db write tool for args.
func (r *Registry) IsAtomic(definitionID string, args jsontext.Value) bool {
	if r != nil {
		for _, e := range r.entries {
			if e.Definition.ID == definitionID && e.IsAtomic != nil {
				return e.IsAtomic(args)
			}
		}
	}
	return false
}

// ValidateArgs runs any stateless semantic argument validator registered on definitionID.
func (r *Registry) ValidateArgs(definitionID string, args jsontext.Value) error {
	if r != nil {
		for _, e := range r.entries {
			if e.Definition.ID == definitionID && e.ValidateArgs != nil {
				return e.ValidateArgs(args)
			}
		}
	}
	return nil
}

func cloneDefinition(d ToolDefinition) ToolDefinition {
	if d.Format != nil {
		d.Format = new(*d.Format)
	}
	d.Tags = slices.Clone(d.Tags)
	d.ConfigSchema = bytes.Clone(d.ConfigSchema)
	d.InputSchema = bytes.Clone(d.InputSchema)
	return d
}

// Builtins returns base tools without application dependencies; the morning assembly layer registers business tools separately.
func Builtins(httpTool *HTTP) []Entry {
	return []Entry{
		{Definition: ToolDefinition{ID: "httptool", Name: "HTTP endpoint", Description: "Send arguments to the configured fixed HTTP endpoint.", RequiresConfig: true, TimeoutSeconds: 15, ConfigSchema: jsontext.Value(`{"type":"object","properties":{"url":{"type":"string"},"method":{"enum":["GET","POST","PUT","PATCH","DELETE"]},"headers":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"value":{"type":"string"}},"required":["name","value"],"additionalProperties":false}},"credentialRef":{"type":"string","description":"Environment variable name; execution requires it to be allowed by MORNING_CREDENTIAL_REFS in the deployment."},"inputSchema":{"type":"object"},"readOnly":{"type":"boolean"},"timeoutSeconds":{"type":"integer","minimum":0}},"required":["url","method","inputSchema","readOnly"],"additionalProperties":false}`)}, Resolve: func(id, name, description string, raw jsontext.Value) (ResolvedTool, error) {
			var cfg HTTPToolConfig
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return ResolvedTool{}, errors.ErrInvalidArgument.New("Invalid HTTP tool configuration")
			}
			return ResolveHTTP(id, name, description, cfg)
		}, Execute: httpTool.Execute},
	}
}
