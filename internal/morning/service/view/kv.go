package view

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/xlog"
)

type parsedPluginKVScope struct {
	pkg       string
	kind      string // "legacy", "shared", "user"
	viewerKey string
}

func parsePluginKVScope(rest string) (parsedPluginKVScope, bool) {
	if id.ValidPackageName(rest) {
		return parsedPluginKVScope{pkg: rest, kind: "legacy"}, true
	}
	pkg, suffix, ok := strings.Cut(rest, ":")
	if !ok || !id.ValidPackageName(pkg) {
		return parsedPluginKVScope{}, false
	}
	if suffix == "shared" {
		return parsedPluginKVScope{pkg: pkg, kind: "shared"}, true
	}
	if viewerKey, isUser := strings.CutPrefix(suffix, "u:"); isUser {
		if viewerKey == "" || strings.ContainsAny(viewerKey, ":\x00\r\n ") {
			return parsedPluginKVScope{}, false
		}
		return parsedPluginKVScope{pkg: pkg, kind: "user", viewerKey: viewerKey}, true
	}
	return parsedPluginKVScope{}, false
}

func (s *Service) resolvePluginVisibility(ctx context.Context, name string) (string, error) {
	if vs := model.ViewScopeFromContext(ctx); vs != nil && vs.Kind == model.ViewScopeKindPlugin && vs.ID == name && vs.Manifest != nil {
		if vs.PackageRow != nil {
			return vs.PackageRow.EffectiveVisibility(*vs.Manifest), nil
		}
		return vs.Manifest.EffectiveVisibility(), nil
	}
	if s.pluginVisibility != nil {
		return s.pluginVisibility(ctx, name)
	}
	if s.store != nil {
		row, err := s.store.PluginPackage(ctx, name)
		if err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				return model.PluginVisibilityAdmin, nil
			}
			return "", err
		}
		if !row.Enabled {
			return model.PluginVisibilityAdmin, nil
		}
		manifest, err := row.Manifest.Decode[model.PluginManifest]()
		if err != nil {
			return model.PluginVisibilityAdmin, nil
		}
		return row.EffectiveVisibility(manifest), nil
	}
	return model.PluginVisibilityAdmin, nil
}

// authorizeScope maps a scope to its owner:
// - "admin" and legacy "plugin:<name>" belong to administrators.
// - "plugin:<name>:shared" is writable only by administrators and readable by authorized viewers of workspace-visible packages.
// - "plugin:<name>:u:<viewerKey>" is strictly isolated to the caller whose canonical ViewerKey equals <viewerKey> (Admin maps to "admin").
// - "channel:<id>" belongs to principals holding that Channel's grant (read for reads, read-write for writes).
// When a ViewScope is active, requests are additionally bound to their owning view and slot writability.
func (s *Service) authorizeScope(ctx context.Context, scope string, write bool) error {
	if scope == "" || len(scope) > model.KVMaxScopeBytes || !utf8.ValidString(scope) || strings.ContainsRune(scope, 0) {
		return errors.ErrInvalidArgument.New("scope must be 1 to 256 bytes of UTF-8.")
	}
	p := auth.FromContext(ctx)
	vs := model.ViewScopeFromContext(ctx)
	if vs != nil && write && !vs.SlotWritable() {
		return errors.ErrPermissionDenied.New("View slot scope is read-only.")
	}

	switch {
	case scope == "admin":
		if vs != nil {
			return errors.ErrPermissionDenied.New("Views cannot access global admin KV scope.")
		}
		if !p.IsAdmin() {
			return errors.ErrPermissionDenied.New("Administrator access is required for this scope.")
		}
		return nil

	case strings.HasPrefix(scope, "plugin:"):
		parsed, ok := parsePluginKVScope(strings.TrimPrefix(scope, "plugin:"))
		if !ok {
			return errors.ErrInvalidArgument.New("Invalid plugin scope.")
		}
		if vs != nil && (vs.Kind != model.ViewScopeKindPlugin || vs.ID != parsed.pkg) {
			return errors.ErrPermissionDenied.New("KV scope does not match the active plugin view.")
		}
		switch parsed.kind {
		case "legacy":
			if !p.IsAdmin() {
				return errors.ErrPermissionDenied.New("Administrator access is required for this scope.")
			}
			return nil
		case "shared":
			if write {
				if !p.IsAdmin() {
					return errors.ErrPermissionDenied.New("Only administrators may write shared plugin KV.")
				}
				return nil
			}
			if p.IsAdmin() {
				return nil
			}
			if !p.CanViewWorkspacePlugins() {
				return errors.ErrPermissionDenied.New("Workspace view access is required for this scope.")
			}
			vis, err := s.resolvePluginVisibility(ctx, parsed.pkg)
			if err != nil {
				return err
			}
			if vis != model.PluginVisibilityWorkspace {
				return errors.ErrPermissionDenied.New("Administrator access is required for this plugin.")
			}
			return nil
		case "user":
			callerKey := auth.ViewerKey(p)
			if callerKey == "" || parsed.viewerKey != callerKey {
				return errors.ErrPermissionDenied.New("Private KV scope must match the caller's viewerKey.")
			}
			if p.IsAdmin() {
				return nil
			}
			if !p.CanViewWorkspacePlugins() {
				return errors.ErrPermissionDenied.New("Workspace view access is required for this scope.")
			}
			vis, err := s.resolvePluginVisibility(ctx, parsed.pkg)
			if err != nil {
				return err
			}
			if vis != model.PluginVisibilityWorkspace {
				return errors.ErrPermissionDenied.New("Administrator access is required for this plugin.")
			}
			return nil
		}

	case strings.HasPrefix(scope, "channel:"):
		channel := base.ChannelID(strings.TrimPrefix(scope, "channel:"))
		if channel.Validate() != nil {
			return errors.ErrInvalidArgument.New("Invalid Channel scope.")
		}
		if vs != nil && (vs.Kind != model.ViewScopeKindChannel || vs.ID != string(channel)) {
			return errors.ErrPermissionDenied.New("KV scope does not match the active channel view.")
		}
		if p == nil || (write && !p.CanWriteChannel(string(channel))) || (!write && !p.CanReadChannel(string(channel))) {
			return errors.ErrPermissionDenied.New("This channel is outside the credential scope.")
		}
		return nil

	default:
		return errors.ErrInvalidArgument.New(`scope must be "admin", "plugin:<name>[:shared|:u:<viewerKey>]" or "channel:<channelID>".`)
	}
	return errors.ErrPermissionDenied
}

func validKey(key string) error {
	if key == "" || len(key) > model.KVMaxKeyBytes || !utf8.ValidString(key) || strings.ContainsRune(key, 0) {
		return errors.ErrInvalidArgument.New("key must be 1 to 256 bytes of UTF-8.")
	}
	return nil
}

func validPrefixOrCursor(label, value string) error {
	if value == "" {
		return nil
	}
	if len(value) > model.KVMaxKeyBytes || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return errors.ErrInvalidArgument.New(label + " must be at most 256 bytes of UTF-8 without NUL characters.")
	}
	return nil
}

func validValue(value string) error {
	if len(value) > model.KVMaxValueBytes {
		return errors.ErrInvalidArgument.New("value exceeds 65536 bytes.")
	}
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return errors.ErrInvalidArgument.New("value must be UTF-8 text without NUL characters.")
	}
	return nil
}

// GetKV reads one key.
func (s *Service) GetKV(ctx context.Context, scope, key string) (model.KVEntry, error) {
	if err := s.authorizeScope(ctx, scope, false); err != nil {
		return model.KVEntry{}, err
	}
	if err := validKey(key); err != nil {
		return model.KVEntry{}, err
	}
	return s.store.KVEntry(ctx, scope, key)
}

// ListKV lists a scope ordered by key; truncated reports more than model.KVListLimit entries.
func (s *Service) ListKV(ctx context.Context, scope string) ([]model.KVEntry, bool, error) {
	res, err := s.ListKVPage(ctx, scope, model.KVListOptions{})
	if err != nil {
		return nil, false, err
	}
	return res.Items, res.Truncated, nil
}

// ListKVPage lists a scope ordered by key with optional prefix filtering and cursor pagination.
func (s *Service) ListKVPage(ctx context.Context, scope string, opts model.KVListOptions) (model.KVListResult, error) {
	if err := s.authorizeScope(ctx, scope, false); err != nil {
		return model.KVListResult{}, err
	}
	if err := validPrefixOrCursor("prefix", opts.Prefix); err != nil {
		return model.KVListResult{}, err
	}
	if err := validPrefixOrCursor("cursor", opts.Cursor); err != nil {
		return model.KVListResult{}, err
	}
	limit := opts.Limit
	if limit == 0 {
		limit = model.KVListLimit
	}
	if limit < 0 || limit > model.KVListLimit {
		return model.KVListResult{}, errors.ErrInvalidArgument.New("limit must be between 1 and 1000.")
	}
	rows, err := s.store.KVEntriesPage(ctx, scope, model.KVListOptions{
		Prefix: opts.Prefix,
		Cursor: opts.Cursor,
		Limit:  limit + 1,
	})
	if err != nil {
		return model.KVListResult{}, err
	}
	if len(rows) > limit {
		page := rows[:limit]
		return model.KVListResult{
			Items:      page,
			NextCursor: page[len(page)-1].Key,
			Truncated:  true,
		}, nil
	}
	return model.KVListResult{Items: rows}, nil
}

// PutKV writes with compare-and-set: expected 0 creates an absent key, expected n replaces revision n.
// A failed condition returns ErrConflict with the current entry (zero when absent).
func (s *Service) PutKV(ctx context.Context, scope, key, value string, expected int64) (model.KVEntry, error) {
	if err := s.authorizeScope(ctx, scope, true); err != nil {
		return model.KVEntry{}, err
	}
	if err := validKey(key); err != nil {
		return model.KVEntry{}, err
	}
	if err := validValue(value); err != nil {
		return model.KVEntry{}, err
	}
	if expected < 0 {
		return model.KVEntry{}, errors.ErrInvalidArgument.New("expectedRevision must not be negative.")
	}
	now := s.now().UTC()
	entry, err := s.store.PutKVWithQuota(ctx, scope, key, value, expected, s.effectiveMaxScopeBytes(), now)
	if err != nil {
		return entry, err
	}
	s.publishKVChanged(ctx, scope, key, entry.Revision, false, now)
	return entry, nil
}

// PutKVOverwrite unconditionally creates or replaces a key, incrementing revision and emitting view.kv_changed.
func (s *Service) PutKVOverwrite(ctx context.Context, scope, key, value string) (model.KVEntry, error) {
	if err := s.authorizeScope(ctx, scope, true); err != nil {
		return model.KVEntry{}, err
	}
	if err := validKey(key); err != nil {
		return model.KVEntry{}, err
	}
	if err := validValue(value); err != nil {
		return model.KVEntry{}, err
	}
	now := s.now().UTC()
	entry, err := s.store.PutKVOverwriteWithQuota(ctx, scope, key, value, s.effectiveMaxScopeBytes(), now)
	if err != nil {
		return entry, err
	}
	s.publishKVChanged(ctx, scope, key, entry.Revision, false, now)
	return entry, nil
}

// DeleteKV removes a key; expected n > 0 deletes only revision n.
func (s *Service) DeleteKV(ctx context.Context, scope, key string, expected int64) (model.KVEntry, error) {
	if err := s.authorizeScope(ctx, scope, true); err != nil {
		return model.KVEntry{}, err
	}
	if err := validKey(key); err != nil {
		return model.KVEntry{}, err
	}
	if expected < 0 {
		return model.KVEntry{}, errors.ErrInvalidArgument.New("expectedRevision must not be negative.")
	}
	entry, err := s.store.DeleteKV(ctx, scope, key, expected)
	if err != nil {
		return entry, err
	}
	s.publishKVChanged(ctx, scope, key, entry.Revision, true, s.now().UTC())
	return entry, nil
}

// PatchKV executes up to model.KVMaxBatchOps independent CAS operations in a single transaction,
// allowing partial success and coalescing all succeeded keys into one view.kv_changed event.
func (s *Service) PatchKV(ctx context.Context, scope string, ops []model.KVPatchOp) ([]model.KVPatchItemResult, error) {
	if err := s.authorizeScope(ctx, scope, true); err != nil {
		return nil, err
	}
	if len(ops) == 0 || len(ops) > model.KVMaxBatchOps {
		return nil, errors.ErrInvalidArgument.New("ops must contain between 1 and 200 operations.")
	}
	normalized := make([]model.KVPatchOp, len(ops))
	for i, op := range ops {
		if err := validKey(op.Key); err != nil {
			return nil, err
		}
		if op.ExpectedRevision < 0 {
			return nil, errors.ErrInvalidArgument.New("expectedRevision must not be negative.")
		}
		kind := op.Op
		if kind == "" {
			kind = "set"
		}
		switch kind {
		case "set":
			if err := validValue(op.Value); err != nil {
				return nil, err
			}
		case "delete":
		default:
			return nil, errors.ErrInvalidArgument.New("op must be set or delete.")
		}
		normalized[i] = model.KVPatchOp{
			Op:               kind,
			Key:              op.Key,
			Value:            op.Value,
			ExpectedRevision: op.ExpectedRevision,
		}
	}
	now := s.now().UTC()
	results, err := s.store.PatchKV(ctx, scope, normalized, s.effectiveMaxScopeBytes(), now)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(results))
	changedKeys := make([]string, 0, len(results))
	for _, r := range results {
		if !r.OK {
			continue
		}
		if _, dup := seen[r.Key]; dup {
			continue
		}
		seen[r.Key] = struct{}{}
		changedKeys = append(changedKeys, r.Key)
	}
	if len(changedKeys) > 0 {
		s.publishKVBatchChanged(ctx, scope, changedKeys, now)
	}
	return results, nil
}

func (s *Service) effectiveMaxScopeBytes() int64 {
	if s.maxScopeBytes > 0 {
		return s.maxScopeBytes
	}
	return model.KVMaxScopeTotalBytes
}

func (s *Service) publishKVEvent(ctx context.Context, scope string, data []byte, at time.Time, logKey string) {
	ev := event.Event{
		Type:       event.ViewKVChanged,
		Time:       at,
		Data:       jsontext.Value(data),
		Visibility: model.PluginVisibilityAdmin,
	}
	if channelID, ok := strings.CutPrefix(scope, "channel:"); ok {
		ev.ChannelID = channelID
		ev.Visibility = ""
	} else if rest, ok := strings.CutPrefix(scope, "plugin:"); ok {
		if parsed, valid := parsePluginKVScope(rest); valid {
			switch parsed.kind {
			case "shared":
				if vis, err := s.resolvePluginVisibility(ctx, parsed.pkg); err == nil && vis == model.PluginVisibilityWorkspace {
					ev.Visibility = model.PluginVisibilityWorkspace
				}
			case "user":
				ev.ViewerKey = parsed.viewerKey
				if parsed.viewerKey == "admin" {
					ev.Visibility = model.PluginVisibilityAdmin
				} else if vis, err := s.resolvePluginVisibility(ctx, parsed.pkg); err == nil && vis == model.PluginVisibilityWorkspace {
					ev.Visibility = model.PluginVisibilityWorkspace
				}
			}
		}
	}
	if _, err := s.publisher.Publish(context.WithoutCancel(ctx), ev); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("scope", scope).Str("key", logKey), err).Msg("View KV change event publish failed")
	}
}

func (s *Service) publishKVChanged(ctx context.Context, scope, key string, revision int64, deleted bool, at time.Time) {
	if s.publisher == nil {
		return
	}
	payload := struct {
		Scope    string   `json:"scope"`
		Key      string   `json:"key"`
		Keys     []string `json:"keys"`
		Revision int64    `json:"revision"`
		Deleted  bool     `json:"deleted,omitempty"`
	}{
		Scope:    scope,
		Key:      key,
		Keys:     []string{key},
		Revision: revision,
		Deleted:  deleted,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("scope", scope).Str("key", key), err).Msg("View KV change event encoding failed")
		return
	}
	s.publishKVEvent(ctx, scope, data, at, key)
}

func (s *Service) publishKVBatchChanged(ctx context.Context, scope string, keys []string, at time.Time) {
	if s.publisher == nil || len(keys) == 0 {
		return
	}
	payload := struct {
		Scope string   `json:"scope"`
		Keys  []string `json:"keys"`
	}{
		Scope: scope,
		Keys:  keys,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("scope", scope), err).Msg("View KV batch change event encoding failed")
		return
	}
	s.publishKVEvent(ctx, scope, data, at, keys[0])
}
