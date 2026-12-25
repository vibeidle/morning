package plugin

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// KVService provides authorized access to kv_store with view.kv_changed event publishing.
type KVService interface {
	GetKV(context.Context, string, string) (model.KVEntry, error)
	ListKVPage(context.Context, string, model.KVListOptions) (model.KVListResult, error)
	PutKV(context.Context, string, string, string, int64) (model.KVEntry, error)
	PutKVOverwrite(context.Context, string, string, string) (model.KVEntry, error)
	PatchKV(context.Context, string, []model.KVPatchOp) ([]model.KVPatchItemResult, error)
	DeleteKV(context.Context, string, string, int64) (model.KVEntry, error)
}

// SetKV connects the shared view KV service for morning.kv.* host operations.
func (s *Service) SetKV(kv KVService) {
	s.mu.Lock()
	s.kv = kv
	s.mu.Unlock()
}

func (s *Service) kvService() KVService {
	s.mu.Lock()
	kv := s.kv
	s.mu.Unlock()
	return kv
}

type kvEntryJSON struct {
	Key       string    `json:"key"`
	Value     string    `json:"value"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func toKVEntryJSON(e model.KVEntry) kvEntryJSON {
	return kvEntryJSON{
		Key:       e.Key,
		Value:     e.Value,
		Revision:  e.Revision,
		UpdatedAt: e.UpdatedAt,
	}
}

func resolvePluginKVScope(ctx context.Context, pkg, rawScope string) (string, error) {
	scopeOpt := strings.TrimSpace(rawScope)
	switch scopeOpt {
	case "", "shared":
		return "plugin:" + pkg + ":shared", nil
	case "user":
		snapshot, ok := ctx.Value(packageKey{}).(model.PluginSnapshot)
		if !ok || snapshot.ServerHandler == "" {
			return "", agenttool.Correctable(errors.ErrInvalidArgument.New(`kv scope "user" is only available in ui.server handlers`))
		}
		viewerKey := auth.ViewerKey(auth.FromContext(ctx))
		if viewerKey == "" {
			return "", agenttool.Deny("Cannot resolve viewer identity for user KV scope")
		}
		return "plugin:" + pkg + ":u:" + viewerKey, nil
	default:
		return "", agenttool.Correctable(errors.ErrInvalidArgument.New(`kv scope must be "shared" or "user"`))
	}
}

func wrapKVAuthError(err error) error {
	if err == nil {
		return nil
	}
	switch errors.Describe(err).Kind {
	case errors.PermissionDenied:
		return agenttool.Deny(errors.Describe(err).Message)
	case errors.InvalidArgument, errors.ResourceExhausted:
		return agenttool.Correctable(err)
	default:
		return err
	}
}

// ResolveKV handles morning.kv.{get,list,set,patch,delete} for installed/built-in plugins.
func (s *Service) ResolveKV(ctx context.Context, name string, args jsontext.Value) (runtime.Operation, error) {
	pkg := pluginCallerPackage(ctx)
	if pkg == "" {
		return runtime.Operation{}, agenttool.Deny("kv operations require an installed plugin function or hook")
	}
	kvSvc := s.kvService()
	if kvSvc == nil {
		return runtime.Operation{}, errors.ErrUnavailable.New("KV store is unavailable")
	}

	readOnly := name == "kv.get" || name == "kv.list"
	op := runtime.Operation{ReadOnly: readOnly}
	if err := s.catalog.CheckCall(ctx, name, readOnly); err != nil {
		return op, err
	}

	var clearWrite bool
	op.ClearWriteAttempted = func() bool { return clearWrite }

	switch name {
	case "kv.get":
		var in struct {
			Key   string `json:"key"`
			Scope string `json:"scope,omitempty"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil || in.Key == "" {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid kv.get arguments"))
		}
		kvScope, err := resolvePluginKVScope(ctx, pkg, in.Scope)
		if err != nil {
			return op, err
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			entry, err := kvSvc.GetKV(ctx, kvScope, in.Key)
			if errors.Is(err, errors.ErrNotFound) {
				return jsontext.Value("null"), nil
			}
			if err != nil {
				return nil, wrapKVAuthError(err)
			}
			return json.Marshal(toKVEntryJSON(entry))
		}
		return op, nil

	case "kv.list":
		var in struct {
			Prefix string `json:"prefix,omitempty"`
			Limit  int    `json:"limit,omitempty"`
			Cursor string `json:"cursor,omitempty"`
			Scope  string `json:"scope,omitempty"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid kv.list arguments"))
		}
		kvScope, err := resolvePluginKVScope(ctx, pkg, in.Scope)
		if err != nil {
			return op, err
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			res, err := kvSvc.ListKVPage(ctx, kvScope, model.KVListOptions{
				Prefix: in.Prefix,
				Limit:  in.Limit,
				Cursor: in.Cursor,
			})
			if err != nil {
				return nil, wrapKVAuthError(err)
			}
			items := make([]kvEntryJSON, 0, len(res.Items))
			for _, row := range res.Items {
				items = append(items, toKVEntryJSON(row))
			}
			return json.Marshal(struct {
				Items      []kvEntryJSON `json:"items"`
				NextCursor string        `json:"nextCursor,omitempty"`
				Truncated  bool          `json:"truncated"`
			}{
				Items:      items,
				NextCursor: res.NextCursor,
				Truncated:  res.Truncated,
			})
		}
		return op, nil

	case "kv.set":
		var in struct {
			Key              string `json:"key"`
			Value            string `json:"value"`
			ExpectedRevision *int64 `json:"expectedRevision,omitempty"`
			Scope            string `json:"scope,omitempty"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil || in.Key == "" {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid kv.set arguments"))
		}
		if in.ExpectedRevision != nil && *in.ExpectedRevision < 0 {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("expectedRevision must not be negative"))
		}
		kvScope, err := resolvePluginKVScope(ctx, pkg, in.Scope)
		if err != nil {
			return op, err
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			var (
				entry model.KVEntry
				err   error
			)
			if in.ExpectedRevision == nil {
				entry, err = kvSvc.PutKVOverwrite(ctx, kvScope, in.Key, in.Value)
			} else {
				entry, err = kvSvc.PutKV(ctx, kvScope, in.Key, in.Value, *in.ExpectedRevision)
			}
			if errors.Is(err, errors.ErrConflict) {
				clearWrite = true
				var cur *kvEntryJSON
				if entry.Revision > 0 {
					c := toKVEntryJSON(entry)
					cur = &c
				}
				return json.Marshal(struct {
					OK      bool         `json:"ok"`
					Current *kvEntryJSON `json:"current"`
				}{OK: false, Current: cur})
			}
			if err != nil {
				return nil, wrapKVAuthError(err)
			}
			return json.Marshal(struct {
				OK        bool      `json:"ok"`
				Key       string    `json:"key"`
				Value     string    `json:"value"`
				Revision  int64     `json:"revision"`
				UpdatedAt time.Time `json:"updatedAt"`
			}{
				OK:        true,
				Key:       entry.Key,
				Value:     entry.Value,
				Revision:  entry.Revision,
				UpdatedAt: entry.UpdatedAt,
			})
		}
		return op, nil

	case "kv.patch":
		var in struct {
			Ops []struct {
				Op               string `json:"op,omitempty"`
				Key              string `json:"key"`
				Value            string `json:"value,omitempty"`
				ExpectedRevision int64  `json:"expectedRevision,omitempty"`
			} `json:"ops"`
			Scope string `json:"scope,omitempty"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil || len(in.Ops) == 0 {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid kv.patch arguments"))
		}
		kvScope, err := resolvePluginKVScope(ctx, pkg, in.Scope)
		if err != nil {
			return op, err
		}
		ops := make([]model.KVPatchOp, len(in.Ops))
		for i, item := range in.Ops {
			ops[i] = model.KVPatchOp{
				Op:               cmp.Or(item.Op, "set"),
				Key:              item.Key,
				Value:            item.Value,
				ExpectedRevision: item.ExpectedRevision,
			}
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			results, err := kvSvc.PatchKV(ctx, kvScope, ops)
			if err != nil {
				return nil, wrapKVAuthError(err)
			}
			type patchItem struct {
				Key      string       `json:"key"`
				OK       bool         `json:"ok"`
				Version  int64        `json:"version,omitempty"`
				Conflict bool         `json:"conflict,omitempty"`
				Current  *kvEntryJSON `json:"current,omitempty"`
				Error    string       `json:"error,omitempty"`
			}
			items := make([]patchItem, len(results))
			for i, r := range results {
				item := patchItem{
					Key:      r.Key,
					OK:       r.OK,
					Version:  r.Version,
					Conflict: r.Conflict,
					Error:    r.Error,
				}
				if r.Current != nil {
					cur := toKVEntryJSON(*r.Current)
					item.Current = &cur
				}
				items[i] = item
			}
			return json.Marshal(struct {
				Items []patchItem `json:"items"`
			}{Items: items})
		}
		return op, nil

	case "kv.delete":
		var in struct {
			Key              string `json:"key"`
			ExpectedRevision *int64 `json:"expectedRevision,omitempty"`
			Scope            string `json:"scope,omitempty"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil || in.Key == "" {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid kv.delete arguments"))
		}
		var expected int64
		if in.ExpectedRevision != nil {
			if *in.ExpectedRevision < 0 {
				return op, agenttool.Correctable(errors.ErrInvalidArgument.New("expectedRevision must not be negative"))
			}
			expected = *in.ExpectedRevision
		}
		kvScope, err := resolvePluginKVScope(ctx, pkg, in.Scope)
		if err != nil {
			return op, err
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			entry, err := kvSvc.DeleteKV(ctx, kvScope, in.Key, expected)
			if errors.Is(err, errors.ErrConflict) {
				clearWrite = true
				var cur *kvEntryJSON
				if entry.Revision > 0 {
					c := toKVEntryJSON(entry)
					cur = &c
				}
				return json.Marshal(struct {
					OK      bool         `json:"ok"`
					Current *kvEntryJSON `json:"current"`
				}{OK: false, Current: cur})
			}
			if errors.Is(err, errors.ErrNotFound) {
				clearWrite = true
				if expected > 0 {
					return json.Marshal(struct {
						OK      bool         `json:"ok"`
						Current *kvEntryJSON `json:"current"`
					}{OK: false, Current: nil})
				}
				return json.Marshal(struct {
					OK      bool `json:"ok"`
					Deleted bool `json:"deleted"`
				}{OK: true, Deleted: false})
			}
			if err != nil {
				return nil, wrapKVAuthError(err)
			}
			return json.Marshal(struct {
				OK       bool   `json:"ok"`
				Deleted  bool   `json:"deleted"`
				Key      string `json:"key"`
				Revision int64  `json:"revision"`
			}{
				OK:       true,
				Deleted:  true,
				Key:      entry.Key,
				Revision: entry.Revision,
			})
		}
		return op, nil

	default:
		return runtime.Operation{}, errors.ErrNotFound
	}
}

// ListRuntimeKV returns shared KV summaries (plugin:<pkg>:shared) for administrator runtime inspection.
func (s *Service) ListRuntimeKV(ctx context.Context, name string, limit int) ([]model.PluginRuntimeKVEntry, error) {
	if _, _, err := s.adminContext(ctx); err != nil {
		return nil, err
	}
	if !id.ValidPackageName(name) {
		return nil, errors.ErrInvalidArgument.New("Invalid plugin package name: " + name)
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > model.KVListLimit {
		limit = model.KVListLimit
	}
	if s.store == nil {
		return []model.PluginRuntimeKVEntry{}, nil
	}
	rows, err := s.store.KVEntriesPage(ctx, "plugin:"+name+":shared", model.KVListOptions{Limit: limit})
	if err != nil {
		return nil, err
	}
	const maxPreviewRunes = 200
	out := make([]model.PluginRuntimeKVEntry, 0, len(rows))
	for _, r := range rows {
		preview := r.Value
		if runes := []rune(preview); len(runes) > maxPreviewRunes {
			preview = string(runes[:maxPreviewRunes]) + "..."
		}
		out = append(out, model.PluginRuntimeKVEntry{
			Key:          r.Key,
			Revision:     r.Revision,
			ValuePreview: preview,
			ValueBytes:   len(r.Value),
			UpdatedAt:    r.UpdatedAt,
		})
	}
	return out, nil
}
