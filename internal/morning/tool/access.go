// Package tool exposes morning domain operations to Agents; hosts inject identity, which is never read from model arguments.
package tool

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"reflect"
	"slices"

	"github.com/vibeidle/morning/internal/base/auth"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Access is the execution scope determined by the host, not tool arguments or editable Automation configuration.
type Access struct {
	RequestKey   string
	ParentRunID  base.RunID
	ParentOneOff *model.OneOffRun
	// RunID, AutomationID, BotID, Trigger, and TriggerSnapshot carry host-owned Run provenance for outbound governance.
	RunID           base.RunID
	AutomationID    base.TaskID
	BotID           base.BotID
	Trigger         model.OutboxTrigger
	TriggerSnapshot *model.OutboxTriggerSnapshot
	// ChatSessionID and ChatMessageID are supplied only by the interactive management Chat host.
	TopicREADMETokens int64
	ChatSessionID     string
	ChatMessageID     string
	global            bool
	viewerCallable    bool
	principal         *auth.Principal
	ExecutionID       string
	// Subject is the principal represented by this execution; validity is rechecked on every call.
	Subject string
	// Management is true only for trusted management entry points, never ordinary Automations.
	Management bool
	// ExcludeExternalMCP is a host-only flag that hides and denies all downstream external MCP servers and mcp.* tools.
	ExcludeExternalMCP bool

	// Sessions contains concrete sessions already frozen by business execution; empty does not mean all sessions.
	Sessions []model.SessionRef
	// ReplyTo is the default recipient session when management Chat creates one-off work; empty means no automatic fill.
	ReplyTo model.SessionRef
}

type accessKey struct{}

func WithRequestKey(ctx context.Context, key string) context.Context {
	a, _ := ctx.Value(accessKey{}).(Access)
	a.RequestKey = key
	return context.WithValue(ctx, accessKey{}, a)
}

// WithAccess supplies identity from the execution host and copies session lists to prevent external changes during calls.
func WithAccess(ctx context.Context, value Access) context.Context {
	ctx = model.WithToolCaller(ctx, "agent_run", value.ExecutionID)
	value.viewerCallable = false
	value.Sessions = slices.Clone(value.Sessions)
	return context.WithValue(ctx, accessKey{}, value)
}

// WithViewerCallableAccess supplies host-verified non-admin viewerCallable execution identity with Management forced false.
func WithViewerCallableAccess(ctx context.Context, value Access) context.Context {
	ctx = model.WithToolCaller(ctx, "agent_run", value.ExecutionID)
	value.Management = false
	value.viewerCallable = true
	value.Sessions = slices.Clone(value.Sessions)
	return context.WithValue(ctx, accessKey{}, value)
}

// Accounts reads only current principal identity, never caching permissions from Run startup.
type Accounts interface {
	Get(context.Context, string) (*auth.Principal, error)
}

type apiKeyAccounts func(context.Context, base.APIKeyID) (*model.APIKey, error)

// APIKeyAccounts resolves local_admin and active API-key subjects using the shared auth principal projection.
func APIKeyAccounts(lookup func(context.Context, base.APIKeyID) (*model.APIKey, error)) Accounts {
	return apiKeyAccounts(lookup)
}

func (lookup apiKeyAccounts) Get(ctx context.Context, subject string) (*auth.Principal, error) {
	if subject == auth.LocalAdmin {
		return &auth.Principal{Subject: subject, Kind: subject}, nil
	}
	id := base.APIKeyID(subject)
	if err := id.Validate(); err != nil {
		return nil, errors.ErrUnauthenticated
	}
	key, err := lookup(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return nil, errors.ErrUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	if !key.IsActive() {
		return nil, errors.ErrUnauthenticated
	}
	grants, err := key.ChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return nil, err
	}
	return auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
		ID:                  string(key.ID),
		Admin:               key.Admin,
		AllChannels:         key.AllChannels,
		AllChannelsReadOnly: key.AllChannelsReadOnly,
		ChannelAccess:       key.ChannelAccess,
		MorningAccess:       key.MorningAccess,
		LibraryRead:         key.LibraryRead,
		ChannelPermissions:  grants,
	}), nil
}

func authorize(ctx context.Context, accounts Accounts, management bool) (Access, error) {
	a, ok := ctx.Value(accessKey{}).(Access)
	if !ok || a.Subject == "" {
		return a, errors.ErrUnauthenticated
	}
	if err := ctx.Err(); err != nil {
		return a, err
	}
	u, err := accounts.Get(ctx, a.Subject)
	if err != nil {
		return a, err
	}
	if u == nil {
		return a, errors.ErrUnauthenticated
	}
	a.principal = u

	if management && !a.Management {
		return a, errors.ErrPermissionDenied.New("Tool requires current permission from a trusted execution")
	}
	a.global = a.Management && a.principal.IsAdmin()

	return a, nil
}

func (a Access) session(ctx context.Context, channels interface {
	GetChannel(context.Context, string) (model.Channel, error)
}, ref model.SessionRef) error {
	if err := ref.ChannelID.Validate(); err != nil {
		return err
	}
	if !base.ValidKey(ref.SessionID) {
		return errors.ErrInvalidArgument.New("A source session ID is required")
	}
	if a.principal != nil && a.principal.Kind == auth.APIKey && !a.principal.IsAdmin() {
		_, err := channels.GetChannel(ctx, string(ref.ChannelID))
		if err != nil {
			return err
		}
		if !a.principal.CanReadChannel(string(ref.ChannelID)) {
			return errors.ErrPermissionDenied
		}
	}
	if vs := model.ViewScopeFromContext(ctx); vs != nil && !vs.CanReadChannel(string(ref.ChannelID)) {
		return errors.ErrPermissionDenied
	}
	if !a.Management && !slices.Contains(a.Sessions, ref) {
		return errors.ErrPermissionDenied.New("Session is outside this execution's selected input")
	}

	return nil
}

// entry keeps argument decoding and current-user authorization identical across application tools.
func entry[T any](accounts Accounts, definition agenttool.ToolDefinition, invoke func(context.Context, Access, T) (any, error)) agenttool.Entry {
	return checkedEntry(accounts, definition, nil, invoke)
}

// checkedEntry runs check before the write starts, so a missing target it reports is a no-effect, correctable failure.
func checkedEntry[T any](accounts Accounts, definition agenttool.ToolDefinition, check func(context.Context, Access, T) error, invoke func(context.Context, Access, T) (any, error)) agenttool.Entry {
	if bytes.Contains(definition.InputSchema, []byte(`"channelID"`)) {
		definition.Description += " Channel parameters accept [morning/]channel references by ID, alias or owner name; source tool arguments remain unchanged."
	}
	return agenttool.Entry{Definition: definition, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
		agenttool.PreWrite(ctx)
		a, err := authorize(ctx, accounts, definition.ManagementOnly)
		if err != nil {
			return "", err
		}
		if definition.ManagementOnly && !a.global {
			return "", errors.ErrPermissionDenied.New("Global management requires the morning chat entry")
		}
		var input T
		if err := json.Unmarshal(raw, &input, json.RejectUnknownMembers(true)); err != nil {
			return "", agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid tool arguments; check the declared field names and types"))
		}
		if resolver, ok := accounts.(interface {
			resolveArguments(context.Context, *auth.Principal, any) error
		}); ok {
			if err := resolver.resolveArguments(ctx, a.principal, &input); err != nil {
				return "", agenttool.Correctable(err)
			}
		}
		if check != nil {
			if err := check(ctx, a, input); err != nil {
				return "", err
			}
		}
		agenttool.MarkWriteStarted(ctx)
		value, callErr := invoke(ctx, a, input)
		if callErr != nil {
			partial, ok := value.(partialResult)
			if !ok {
				if definition.ReadOnly {
					callErr = agenttool.Correctable(callErr)
				}
				return "", callErr
			}
			value = partial.Value
		}
		encoded, err := json.Marshal(value, base.LocalTimes)
		if err != nil {
			return "", stderrors.Join(callErr, err)
		}
		return string(encoded), callErr
	}}
}

// partialResult explicitly marks execution or admission facts that may be reported on failure; an external action may already have had effects.
type partialResult struct {
	// Value holds execution facts that must persist even on failure.
	Value any
}

// ChannelResolver is the shared reference boundary for all Agent Channel parameters.
type ChannelResolver interface {
	ResolveChannel(context.Context, string, *auth.Principal) (model.Channel, error)
}

type resolvingAccounts struct {
	Accounts
	resolver ChannelResolver
}

// WithChannelResolver resolves typed Channel parameters after decoding and before domain validation.
func WithChannelResolver(accounts Accounts, resolver ChannelResolver) Accounts {
	return resolvingAccounts{Accounts: accounts, resolver: resolver}
}

// resolveArguments resolves typed Channel parameters but treats raw JSON and source tool arguments as opaque.
func (a resolvingAccounts) resolveArguments(ctx context.Context, principal *auth.Principal, input any) error {
	var visit func(reflect.Value, bool) error
	visit = func(v reflect.Value, channel bool) error {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			return visit(v.Elem(), channel)
		}
		if v.Type() == reflect.TypeFor[base.ChannelID]() || channel && v.Kind() == reflect.String {
			if v.String() == "" {
				return nil
			}
			row, err := a.resolver.ResolveChannel(ctx, v.String(), principal)
			if err != nil {
				return err
			}
			v.SetString(string(row.ID))
			return nil
		}
		switch v.Kind() {
		case reflect.Struct:
			for i := range v.NumField() {
				if !v.Field(i).CanSet() {
					continue
				}
				field := v.Type().Field(i)
				if err := visit(v.Field(i), field.Tag.Get("json") == "channelID" || field.Tag.Get("json") == "channelID,omitempty"); err != nil {
					return err
				}
			}
		case reflect.Slice:
			if v.Type().Elem().Kind() == reflect.Uint8 {
				return nil
			}
			for i := range v.Len() {
				if err := visit(v.Index(i), false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return visit(reflect.ValueOf(input), false)
}

// runtimeKey is host-only execution provenance, never supplied by tool arguments.
type runtimeKey struct{}

type pluginFunctionContextKey struct{}

// WithPluginFunctionContext marks ctx as executing inside an installed plugin function.
func WithPluginFunctionContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, pluginFunctionContextKey{}, true)
}

// InPluginFunction reports whether ctx is executing inside an installed plugin function.
func InPluginFunction(ctx context.Context) bool {
	v, _ := ctx.Value(pluginFunctionContextKey{}).(bool)
	return v
}

func (a Access) readSession(ctx context.Context, channels interface {
	GetChannel(context.Context, string) (model.Channel, error)
}, ref model.SessionRef) error {
	if ctx.Value(runtimeKey{}) != true {
		return a.session(ctx, channels, ref)
	}
	if a.principal == nil {
		return errors.ErrPermissionDenied.New("Runtime source reads require a principal with current Channel grants")
	}
	if err := ref.ChannelID.Validate(); err != nil {
		return err
	}
	if !base.ValidKey(ref.SessionID) {
		return errors.ErrInvalidArgument
	}
	if !a.principal.CanReadChannel(string(ref.ChannelID)) {
		return errors.ErrPermissionDenied
	}
	if vs := model.ViewScopeFromContext(ctx); vs != nil && !vs.CanReadChannel(string(ref.ChannelID)) {
		return errors.ErrPermissionDenied
	}
	_, err := channels.GetChannel(ctx, string(ref.ChannelID))
	return err
}

type runtimeCallKey struct{}

// RuntimeCallContext binds the host's audit identity to the underlying Channel call.
func RuntimeCallContext(ctx context.Context, id base.ToolCallID) context.Context {
	ctx = model.WithToolCaller(ctx, "script_call", string(id))
	return context.WithValue(ctx, runtimeCallKey{}, id)
}
func hostCallID(ctx context.Context) base.ToolCallID {
	if id, ok := ctx.Value(runtimeCallKey{}).(base.ToolCallID); ok {
		return id
	}
	return base.NewToolCallID()
}
