package model

import (
	"context"
	"fmt"
	"maps"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
)

const (
	ViewScopeKindChannel = "channel"
	ViewScopeKindPlugin  = "plugin"
)

// ViewSlotScope carries optional host-bound slot restrictions from X-Morning-View-Scope.
type ViewSlotScope struct {
	HasTable bool
	TableID  base.WorkspaceNodeID
	HasWrite bool
	Writable bool
}

// ViewScope captures the verified caller view or plugin identity and effective permission scope
// injected by Layer 1 HTTP view policy middleware or EnterPlugin and enforced by Layer 2 services.
type ViewScope struct {
	Kind             string
	ID               string
	Principal        *auth.Principal
	SlotScope        ViewSlotScope
	PackageRow       *PluginPackage
	Manifest         *PluginManifest
	Permissions      PluginPermissionSet
	TemplateTableIDs map[base.WorkspaceNodeID]bool
}

type viewScopeContextKey struct{}

// WithViewScope attaches an immutable copy of scope to ctx.
func WithViewScope(ctx context.Context, scope *ViewScope) context.Context {
	if scope == nil {
		return ctx
	}
	cp := *scope
	if scope.TemplateTableIDs != nil {
		cp.TemplateTableIDs = maps.Clone(scope.TemplateTableIDs)
	}
	if scope.Permissions != nil {
		cp.Permissions = maps.Clone(scope.Permissions)
	}
	return context.WithValue(ctx, viewScopeContextKey{}, &cp)
}

// WithoutViewScope strips any active ViewScope from ctx (used when the host enters a plugin hook).
func WithoutViewScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, viewScopeContextKey{}, nil)
}

// ViewScopeFromContext retrieves the active ViewScope if the request originated from a view or plugin.
func ViewScopeFromContext(ctx context.Context) *ViewScope {
	scope, _ := ctx.Value(viewScopeContextKey{}).(*ViewScope)
	return scope
}

// HasPermission reports whether a plugin ViewScope holds perm (accounting for implied read permissions).
// Channel views always return false.
func (s *ViewScope) HasPermission(perm string) bool {
	if s == nil || s.Kind != ViewScopeKindPlugin {
		return false
	}
	return s.Permissions.Has(perm)
}

// SlotWritable reports whether writes are allowed by the slot scope constraint.
// When X-Morning-View-Scope specifies write=0/false, writes are denied even for own template tables.
func (s *ViewScope) SlotWritable() bool {
	if s == nil {
		return false
	}
	return !s.SlotScope.HasWrite || s.SlotScope.Writable
}

// CanReadChannel reports whether this view scope may read the named Channel.
// Channel views remain locked to their bound Channel.
// Plugin views/scopes check channels.read permission intersected with ViewerPrincipal.CanReadChannel.
func (s *ViewScope) CanReadChannel(channelID string) bool {
	if s == nil || s.Principal == nil || channelID == "" {
		return false
	}
	switch s.Kind {
	case ViewScopeKindChannel:
		return channelID == s.ID && s.Principal.CanReadChannel(channelID)
	case ViewScopeKindPlugin:
		return s.HasPermission(PluginPermChannelsRead) && s.Principal.CanReadChannel(channelID)
	default:
		return false
	}
}

// CanWriteChannel reports whether this view scope may write to the named Channel.
func (s *ViewScope) CanWriteChannel(channelID string) bool {
	if s == nil || s.Principal == nil || channelID == "" || !s.SlotWritable() {
		return false
	}
	switch s.Kind {
	case ViewScopeKindChannel:
		return channelID == s.ID && s.Principal.CanWriteChannel(channelID)
	case ViewScopeKindPlugin:
		return s.HasPermission(PluginPermChannelsWrite) && s.Principal.CanWriteChannel(channelID)
	default:
		return false
	}
}

// HasAnyChannelAccess reports whether this view scope can read at least one Channel.
func (s *ViewScope) HasAnyChannelAccess() bool {
	if s == nil || s.Principal == nil {
		return false
	}
	switch s.Kind {
	case ViewScopeKindChannel:
		return s.Principal.CanReadChannel(s.ID)
	case ViewScopeKindPlugin:
		if !s.HasPermission(PluginPermChannelsRead) {
			return false
		}
		return s.Principal.IsAdmin() || s.Principal.AllChannels || len(s.Principal.ChannelPermissions) > 0
	default:
		return false
	}
}

// CanReadTable reports whether tableID is within this view's effective table scope.
// Own plugin template tables are always readable; library.read unlocks all workspace tables.
func (s *ViewScope) CanReadTable(tableID base.WorkspaceNodeID) bool {
	if s == nil || tableID == "" || s.Principal == nil || !s.Principal.CanReadWorkspace() {
		return false
	}
	if s.SlotScope.HasTable && s.SlotScope.TableID == tableID {
		return true
	}
	if s.Kind == ViewScopeKindPlugin && (s.TemplateTableIDs[tableID] || s.HasPermission(PluginPermLibraryRead)) {
		return true
	}
	return false
}

// CanWriteTable reports whether tableID may be written by this view scope.
// Own plugin template tables are always writable in writable slots by admins; library.write unlocks all workspace tables.
func (s *ViewScope) CanWriteTable(tableID base.WorkspaceNodeID) bool {
	if s == nil || tableID == "" || !s.SlotWritable() || s.Principal == nil || !s.Principal.IsAdmin() {
		return false
	}
	if s.SlotScope.HasTable && s.SlotScope.TableID == tableID {
		return true
	}
	if s.Kind == ViewScopeKindPlugin && (s.TemplateTableIDs[tableID] || s.HasPermission(PluginPermLibraryWrite)) {
		return true
	}
	return false
}

// CanReadDocuments reports whether this view scope may search and read Markdown documents in Library.
func (s *ViewScope) CanReadDocuments() bool {
	if s == nil || s.Principal == nil || !s.Principal.CanReadWorkspace() {
		return false
	}
	return s.Kind == ViewScopeKindPlugin && s.HasPermission(PluginPermLibraryRead)
}

// CanWriteWorkspace reports whether this view scope may create or edit arbitrary Library tables/documents.
func (s *ViewScope) CanWriteWorkspace() bool {
	if s == nil || !s.SlotWritable() || s.Principal == nil || !s.Principal.IsAdmin() {
		return false
	}
	return s.Kind == ViewScopeKindPlugin && s.HasPermission(PluginPermLibraryWrite)
}

// CanReadPeople reports whether this view scope may read directory/entity/person records.
func (s *ViewScope) CanReadPeople() bool {
	if s == nil || s.Principal == nil {
		return false
	}
	switch s.Kind {
	case ViewScopeKindChannel:
		return s.Principal.CanReadChannel(s.ID)
	case ViewScopeKindPlugin:
		return s.HasPermission(PluginPermPeopleRead)
	default:
		return false
	}
}

// CanWritePeople reports whether this view scope may mutate person/identity records.
func (s *ViewScope) CanWritePeople() bool {
	if s == nil || !s.SlotWritable() || s.Principal == nil || !s.Principal.IsAdmin() {
		return false
	}
	return s.Kind == ViewScopeKindPlugin && s.HasPermission(PluginPermPeopleWrite)
}

// BindingRequiredError returns the dedicated workspace scope error carrying code "binding_required" and the table ID.
func BindingRequiredError(tableID base.WorkspaceNodeID) *WorkspaceError {
	return &WorkspaceError{
		Code:    "binding_required",
		Message: fmt.Sprintf("Table %s is outside the view's authorized scope", tableID),
		TableID: tableID,
	}
}
