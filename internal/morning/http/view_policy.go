package http

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

type viewPolicyKey struct {
	Method string
	Path   string
}

type viewScopeChecker func(c *gin.Context, scope *model.ViewScope) error

type viewPolicyRule struct {
	Method       string
	Path         string
	ScopeChecker viewScopeChecker
}

// viewPolicyRules is the single authoritative Go default-deny allowlist for all HTTP requests carrying X-Morning-View.
// Every allowlisted route MUST declare a non-nil ScopeChecker; any route absent from this list returns 403.
var viewPolicyRules = []viewPolicyRule{
	{Method: http.MethodGet, Path: "/api/v1/channels", ScopeChecker: checkViewChannelList},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/tasks", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/tools", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/tools/:name", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/contacts", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/contacts/:contactID", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/groups", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/groups/:groupID", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/groups/:groupID/members", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/sessions", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/sessions/:sessionID", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/sessions/:sessionID/messages", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/sessions/:sessionID/messages/estimate", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/messages", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/messages/search", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/sessions/:sessionID/messages/:messageID", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/sessions/:sessionID/messages/:messageID/context", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/sessions/:sessionID/messages/:messageID/submessages", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodGet, Path: "/api/v1/channels/:channelID/sessions/:sessionID/subsessions/:subID", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodPost, Path: "/api/v1/channels/:channelID/messages", ScopeChecker: checkViewChannelParamWrite},
	{Method: http.MethodPost, Path: "/api/v1/channels/:channelID/sync", ScopeChecker: checkViewChannelParamWrite},
	{Method: http.MethodPost, Path: "/api/v1/channels/:channelID/sessions/:sessionID/cancel", ScopeChecker: checkViewChannelParamWrite},
	{Method: http.MethodPost, Path: "/api/v1/outbox", ScopeChecker: checkViewOutboxCreate},

	{Method: http.MethodGet, Path: "/api/v1/views/channel/:channelID/file", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodPost, Path: "/api/v1/views/channel/:channelID/call", ScopeChecker: checkViewChannelParamRead},
	{Method: http.MethodPost, Path: "/api/v1/views/plugin/:name/call", ScopeChecker: checkViewOwnPlugin},
	{Method: http.MethodGet, Path: "/api/v1/views/plugin/:name/config", ScopeChecker: checkViewOwnPlugin},
	{Method: http.MethodGet, Path: "/api/v1/views/kv", ScopeChecker: checkViewKVQueryScope(false)},
	{Method: http.MethodPut, Path: "/api/v1/views/kv", ScopeChecker: checkViewKVBodyWrite},
	{Method: http.MethodPatch, Path: "/api/v1/views/kv", ScopeChecker: checkViewKVBodyWrite},
	{Method: http.MethodDelete, Path: "/api/v1/views/kv", ScopeChecker: checkViewKVQueryScope(true)},
	{Method: http.MethodPost, Path: "/api/v1/fileaction/upload", ScopeChecker: checkViewUpload},

	{Method: http.MethodGet, Path: "/api/v1/workspace/tables/:id", ScopeChecker: checkViewTableParamRead},
	{Method: http.MethodPost, Path: "/api/v1/workspace/tables/:id/rows/query", ScopeChecker: checkViewTableParamRead},
	{Method: http.MethodPost, Path: "/api/v1/workspace/tables/:id/rows/window", ScopeChecker: checkViewTableParamRead},
	{Method: http.MethodPost, Path: "/api/v1/workspace/tables/:id/rows", ScopeChecker: checkViewTableParamWrite},
	{Method: http.MethodPatch, Path: "/api/v1/workspace/tables/:id/rows", ScopeChecker: checkViewTableParamWrite},
	{Method: http.MethodPost, Path: "/api/v1/workspace/tables/:id/rows/delete", ScopeChecker: checkViewTableParamWrite},
	{Method: http.MethodGet, Path: "/api/v1/workspace/files", ScopeChecker: checkViewWorkspaceFileRead},
	{Method: http.MethodPost, Path: "/api/v1/workspace/search", ScopeChecker: checkViewWorkspaceSearch},
	{Method: http.MethodGet, Path: "/api/v1/directory", ScopeChecker: checkViewDirectory},
	{Method: http.MethodGet, Path: "/api/v1/directory/summary", ScopeChecker: checkViewDirectory},
	{Method: http.MethodGet, Path: "/api/v1/identities/references", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodGet, Path: "/api/v1/identities/avatar", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodGet, Path: "/api/v1/identities/detail", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodGet, Path: "/api/v1/identities/stats", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodGet, Path: "/api/v1/identities/groups", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodGet, Path: "/api/v1/identities/messages", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodGet, Path: "/api/v1/identities/sessions", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodGet, Path: "/api/v1/identities/content", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodGet, Path: "/api/v1/identities/relations", ScopeChecker: checkViewIdentityURI},
	{Method: http.MethodPost, Path: "/api/v1/messages/search", ScopeChecker: checkViewMessageSearch},
}

var viewPolicyIndex = func() map[viewPolicyKey]viewPolicyRule {
	index := make(map[viewPolicyKey]viewPolicyRule, len(viewPolicyRules))
	for _, rule := range viewPolicyRules {
		index[viewPolicyKey{Method: rule.Method, Path: rule.Path}] = rule
	}
	return index
}()

func parseMorningViewHeader(raw string) (kind, targetID string, err error) {
	if ch, ok := strings.CutPrefix(raw, "channel:"); ok {
		if base.ChannelID(ch).Validate() != nil {
			return "", "", errors.ErrInvalidArgument.New("X-Morning-View channel ID is invalid")
		}
		return model.ViewScopeKindChannel, ch, nil
	}
	if pkg, ok := strings.CutPrefix(raw, "plugin:"); ok {
		if !id.ValidPackageName(pkg) {
			return "", "", errors.ErrInvalidArgument.New("X-Morning-View plugin name is invalid")
		}
		return model.ViewScopeKindPlugin, pkg, nil
	}
	return "", "", errors.ErrInvalidArgument.New("X-Morning-View must be channel:<channelID> or plugin:<package>")
}

func parseMorningViewScopeHeader(raw string) (model.ViewSlotScope, error) {
	var scope model.ViewSlotScope
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return scope, nil
	}
	for part := range strings.SplitSeq(raw, ";") {
		token := strings.TrimSpace(part)
		if token == "" {
			return model.ViewSlotScope{}, errors.ErrInvalidArgument.New("X-Morning-View-Scope contains an empty segment")
		}
		key, val, ok := strings.Cut(token, "=")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !ok || key == "" || val == "" {
			return model.ViewSlotScope{}, errors.ErrInvalidArgument.New("X-Morning-View-Scope entries must use key=value syntax")
		}
		switch key {
		case "table":
			if scope.HasTable {
				return model.ViewSlotScope{}, errors.ErrInvalidArgument.New("Duplicate table constraint in X-Morning-View-Scope")
			}
			nodeID := base.WorkspaceNodeID(val)
			if nodeID.Validate() != nil {
				return model.ViewSlotScope{}, errors.ErrInvalidArgument.New("Invalid table ID in X-Morning-View-Scope")
			}
			scope.HasTable = true
			scope.TableID = nodeID
		case "write":
			if scope.HasWrite {
				return model.ViewSlotScope{}, errors.ErrInvalidArgument.New("Duplicate write constraint in X-Morning-View-Scope")
			}
			switch val {
			case "0", "false":
				scope.HasWrite = true
				scope.Writable = false
			case "1", "true":
				scope.HasWrite = true
				scope.Writable = true
			default:
				return model.ViewSlotScope{}, errors.ErrInvalidArgument.New("X-Morning-View-Scope write must be 0, 1, false, or true")
			}
		default:
			return model.ViewSlotScope{}, errors.ErrInvalidArgument.New("Unsupported X-Morning-View-Scope parameter: " + key)
		}
	}
	return scope, nil
}

// enforceViewPolicy is the Layer 1 default-deny middleware for all view-originated API calls.
// Requests without X-Morning-View (and without X-Morning-View-Scope) pass through unchanged.
func (s *Service) enforceViewPolicy(c *gin.Context) {
	rawView := c.GetHeader("X-Morning-View")
	rawScope := c.GetHeader("X-Morning-View-Scope")
	if rawView == "" {
		if rawScope != "" {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("X-Morning-View-Scope requires X-Morning-View"))
			return
		}
		c.Next()
		return
	}

	kind, targetID, err := parseMorningViewHeader(rawView)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	slotScope, err := parseMorningViewScopeHeader(rawScope)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}

	principal := auth.FromContext(c.Request.Context())
	if principal == nil {
		basehttp.Fail(c, errors.ErrPermissionDenied.New("Authenticated principal is required for view requests"))
		return
	}

	scope := &model.ViewScope{
		Kind:      kind,
		ID:        targetID,
		Principal: principal,
		SlotScope: slotScope,
	}

	switch kind {
	case model.ViewScopeKindChannel:
		if !principal.CanReadChannel(targetID) {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("This channel is outside the credential scope"))
			return
		}
	case model.ViewScopeKindPlugin:
		if !principal.IsAdmin() && !principal.CanViewWorkspacePlugins() {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("Workspace view access is required for plugin view requests"))
			return
		}
		if s.pluginViews == nil {
			basehttp.Fail(c, errors.ErrUnavailable.New("Plugin views are unavailable"))
			return
		}
		pkg, err := s.pluginViews.ResolveViewPackage(c.Request.Context(), targetID)
		if err != nil {
			if !principal.IsAdmin() && (errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable)) {
				basehttp.Fail(c, errors.ErrPermissionDenied.New("Administrator access is required for this plugin"))
				return
			}
			basehttp.Fail(c, err)
			return
		}
		if !principal.IsAdmin() && pkg.Row.EffectiveVisibility(pkg.Manifest) != model.PluginVisibilityWorkspace {
			basehttp.Fail(c, errors.ErrPermissionDenied.New("Administrator access is required for this plugin"))
			return
		}
		row := pkg.Row
		manifest := pkg.Manifest
		scope.PackageRow = &row
		scope.Manifest = &manifest
		scope.Permissions = pkg.Permissions
		scope.TemplateTableIDs = pkg.TemplateTableIDs
	}

	rule, allowed := viewPolicyIndex[viewPolicyKey{Method: c.Request.Method, Path: c.FullPath()}]
	if !allowed || rule.ScopeChecker == nil {
		basehttp.Fail(c, errors.ErrPermissionDenied.New("This endpoint is not accessible from a view"))
		return
	}
	if err := rule.ScopeChecker(c, scope); err != nil {
		if _, isWorkspace := err.(*model.WorkspaceError); isWorkspace {
			workspaceError(c, err)
			return
		}
		basehttp.Fail(c, err)
		return
	}

	c.Request = c.Request.WithContext(model.WithViewScope(c.Request.Context(), scope))
	c.Next()
}

func checkViewChannelList(_ *gin.Context, scope *model.ViewScope) error {
	if scope == nil || scope.Principal == nil {
		return errors.ErrPermissionDenied
	}
	return nil
}

func checkViewChannelParamRead(c *gin.Context, scope *model.ViewScope) error {
	if !scope.CanReadChannel(c.Param("channelID")) {
		return errors.ErrPermissionDenied.New("Channel is outside the view scope")
	}
	return nil
}

func checkViewChannelParamWrite(c *gin.Context, scope *model.ViewScope) error {
	if !scope.CanWriteChannel(c.Param("channelID")) {
		return errors.ErrPermissionDenied.New("Channel write is outside the view scope")
	}
	return nil
}

func checkViewOutboxCreate(_ *gin.Context, scope *model.ViewScope) error {
	if !scope.SlotWritable() {
		return errors.ErrPermissionDenied.New("View slot scope is read-only")
	}
	if scope.Kind != model.ViewScopeKindPlugin {
		return errors.ErrPermissionDenied.New("Outbox draft creation is only permitted for plugin views")
	}
	if !scope.HasPermission(model.PluginPermChannelsWrite) {
		return errors.ErrPermissionDenied.New("Plugin requires channels.write permission")
	}
	return nil
}

func checkViewOwnPlugin(c *gin.Context, scope *model.ViewScope) error {
	if scope.Kind != model.ViewScopeKindPlugin || scope.ID != c.Param("name") {
		return errors.ErrPermissionDenied.New("View may access only its own plugin endpoints")
	}
	return nil
}

func checkViewKVScopeMatch(kvScope string, scope *model.ViewScope) error {
	if kvScope == "" {
		return nil
	}
	if kvScope == "admin" {
		return errors.ErrPermissionDenied.New("Views cannot access global admin KV scope")
	}
	switch scope.Kind {
	case model.ViewScopeKindChannel:
		if kvScope != "channel:"+scope.ID {
			return errors.ErrPermissionDenied.New("Channel view may access only its own channel KV scope")
		}
	case model.ViewScopeKindPlugin:
		prefix := "plugin:" + scope.ID
		if kvScope != prefix && kvScope != prefix+":shared" && !strings.HasPrefix(kvScope, prefix+":u:") {
			return errors.ErrPermissionDenied.New("Plugin view may access only its own plugin KV scope")
		}
		if viewerKey, isUser := strings.CutPrefix(kvScope, prefix+":u:"); isUser {
			callerKey := auth.ViewerKey(scope.Principal)
			if callerKey == "" || viewerKey != callerKey {
				return errors.ErrPermissionDenied.New("Private KV scope must match the caller's viewerKey")
			}
		}
	default:
		return errors.ErrPermissionDenied
	}
	return nil
}

func checkViewKVQueryScope(write bool) viewScopeChecker {
	return func(c *gin.Context, scope *model.ViewScope) error {
		if write && !scope.SlotWritable() {
			return errors.ErrPermissionDenied.New("View slot scope is read-only")
		}
		return checkViewKVScopeMatch(c.Query("scope"), scope)
	}
}

func checkViewKVBodyWrite(_ *gin.Context, scope *model.ViewScope) error {
	if !scope.SlotWritable() {
		return errors.ErrPermissionDenied.New("View slot scope is read-only")
	}
	return nil
}

func checkViewUpload(_ *gin.Context, scope *model.ViewScope) error {
	if !scope.SlotWritable() {
		return errors.ErrPermissionDenied.New("View slot scope is read-only")
	}
	switch scope.Kind {
	case model.ViewScopeKindChannel:
		if !scope.CanWriteChannel(scope.ID) {
			return errors.ErrPermissionDenied.New("Channel upload is outside the view scope")
		}
		return nil
	case model.ViewScopeKindPlugin:
		if !scope.Principal.IsAdmin() {
			return errors.ErrPermissionDenied.New("Non-admin plugin views cannot upload files")
		}
		return nil
	default:
		return errors.ErrPermissionDenied
	}
}

func checkViewTableParamRead(c *gin.Context, scope *model.ViewScope) error {
	nodeID := base.WorkspaceNodeID(c.Param("id"))
	if nodeID.Validate() != nil {
		return nil
	}
	if !scope.CanReadTable(nodeID) {
		return model.BindingRequiredError(nodeID)
	}
	return nil
}

func checkViewTableParamWrite(c *gin.Context, scope *model.ViewScope) error {
	nodeID := base.WorkspaceNodeID(c.Param("id"))
	if nodeID.Validate() != nil {
		return nil
	}
	if !scope.CanReadTable(nodeID) {
		return model.BindingRequiredError(nodeID)
	}
	if !scope.CanWriteTable(nodeID) {
		return errors.ErrPermissionDenied.New("View slot scope does not permit table writes")
	}
	return nil
}

func checkViewWorkspaceFileRead(c *gin.Context, scope *model.ViewScope) error {
	if rawID := c.Query("nodeID"); rawID != "" {
		nodeID := base.WorkspaceNodeID(rawID)
		if nodeID.Validate() == nil && !scope.CanReadTable(nodeID) {
			return model.BindingRequiredError(nodeID)
		}
	}
	return nil
}

func checkViewWorkspaceSearch(_ *gin.Context, scope *model.ViewScope) error {
	if !scope.Principal.CanReadWorkspace() {
		return errors.ErrPermissionDenied.New("Workspace read permission is required")
	}
	return nil
}

func checkViewDirectory(c *gin.Context, scope *model.ViewScope) error {
	if scope.Kind == model.ViewScopeKindPlugin {
		if !scope.CanReadPeople() {
			return errors.ErrPermissionDenied.New("Plugin requires people.read permission")
		}
		if chID := c.Query("channelID"); chID != "" && !scope.Principal.CanReadChannel(chID) {
			return errors.ErrPermissionDenied.New("Channel is outside the credential scope")
		}
		return nil
	}
	if chID := c.Query("channelID"); chID != "" && !scope.CanReadChannel(chID) {
		return errors.ErrPermissionDenied.New("Channel is outside the view scope")
	}
	return nil
}

func checkViewIdentityURI(c *gin.Context, scope *model.ViewScope) error {
	if scope.Kind == model.ViewScopeKindPlugin {
		if !scope.CanReadPeople() {
			return errors.ErrPermissionDenied.New("Plugin requires people.read permission")
		}
		path := c.FullPath()
		if (path == "/api/v1/identities/messages" || path == "/api/v1/identities/content") && !scope.HasPermission(model.PluginPermChannelsRead) {
			return errors.ErrPermissionDenied.New("Plugin requires channels.read permission")
		}
		rawURI := strings.TrimSpace(c.Query("uri"))
		if rawURI != "" {
			if _, ref, err := uri.NormalizeIdentityURI(rawURI); err == nil && !scope.Principal.CanReadChannel(ref.ChannelID) {
				return errors.ErrPermissionDenied.New("Identity channel is outside the credential scope")
			}
		}
		return nil
	}
	rawURI := strings.TrimSpace(c.Query("uri"))
	if rawURI == "" {
		return nil
	}
	_, ref, err := uri.NormalizeIdentityURI(rawURI)
	if err != nil {
		return nil
	}
	if !scope.CanReadChannel(ref.ChannelID) {
		return errors.ErrPermissionDenied.New("Identity channel is outside the view scope")
	}
	return nil
}

func checkViewMessageSearch(_ *gin.Context, scope *model.ViewScope) error {
	if !scope.HasAnyChannelAccess() {
		return errors.ErrPermissionDenied.New("View scope has no channel search permission")
	}
	return nil
}
