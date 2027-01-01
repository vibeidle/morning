package plugin

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"slices"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	maxViewPostPayloadBytes = 256 << 10
	viewPostWindow          = 10 * time.Second
	viewPostLimit           = 200
	viewPostPruneThreshold  = 64
)

var viewPostEventPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// PluginCallerPackage returns the active plugin package name for the current execution context, or empty.
func (s *Service) PluginCallerPackage(ctx context.Context) string {
	return pluginCallerPackage(ctx)
}

func pluginCallerPackage(ctx context.Context) string {
	if scope, ok := ctx.Value(execKey{}).(execScope); ok && scope.name != "" {
		return scope.name
	}
	if snapshot, ok := ctx.Value(packageKey{}).(model.PluginSnapshot); ok && snapshot.Package != "" {
		return snapshot.Package
	}
	return ""
}

func (s *Service) allowViewPost(pkg string, now time.Time) bool {
	s.viewPostMu.Lock()
	defer s.viewPostMu.Unlock()
	if s.viewPosts == nil {
		s.viewPosts = map[string][]time.Time{}
	}
	cutoff := now.Add(-viewPostWindow)
	if len(s.viewPosts) > viewPostPruneThreshold {
		for other, times := range s.viewPosts {
			if other == pkg {
				continue
			}
			if !slices.ContainsFunc(times, func(ts time.Time) bool { return ts.After(cutoff) }) {
				delete(s.viewPosts, other)
			}
		}
	}
	entries := s.viewPosts[pkg]
	kept := entries[:0]
	for _, ts := range entries {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= viewPostLimit {
		s.viewPosts[pkg] = kept
		return false
	}
	s.viewPosts[pkg] = append(kept, now)
	return true
}

func (s *Service) clearViewPosts(pkg string) {
	s.viewPostMu.Lock()
	delete(s.viewPosts, pkg)
	s.viewPostMu.Unlock()
}

// ResolveViewPost handles morning.views.post(event, payload) from installed/built-in plugin functions and hooks.
// Pushing a view notification is read-only with respect to persisted business state, so readOnly functions may call it.
func (s *Service) ResolveViewPost(ctx context.Context, name string, args jsontext.Value) (runtime.Operation, error) {
	if name != "views.post" {
		return runtime.Operation{}, errors.ErrNotFound
	}
	pkg := pluginCallerPackage(ctx)
	if pkg == "" {
		return runtime.Operation{}, errors.ErrPermissionDenied.New("views.post requires an installed plugin function or hook")
	}
	op := runtime.Operation{ReadOnly: true}
	if err := s.catalog.CheckCall(ctx, name, true); err != nil {
		return op, err
	}
	var in struct {
		Event   string         `json:"event"`
		Payload jsontext.Value `json:"payload"`
	}
	invalid := agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid views.post arguments"))
	if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
		return op, invalid
	}
	if !viewPostEventPattern.MatchString(in.Event) {
		return op, agenttool.Correctable(errors.ErrInvalidArgument.New("views.post event must match ^[a-zA-Z0-9._-]{1,64}$"))
	}
	payload := bytes.TrimSpace(in.Payload)
	if len(payload) == 0 {
		payload = jsontext.Value("null")
	} else if !jsontext.Value(payload).IsValid() {
		return op, agenttool.Correctable(errors.ErrInvalidArgument.New("views.post payload must be valid JSON"))
	} else if len(payload) > maxViewPostPayloadBytes {
		return op, agenttool.Correctable(errors.ErrInvalidArgument.New("views.post payload exceeds 256 KiB"))
	}
	op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
		clock := s.now
		if clock == nil {
			clock = time.Now
		}
		now := clock().UTC()
		if !s.allowViewPost(pkg, now) {
			return nil, errors.ErrResourceExhausted.New("Plugin view post rate limit exceeded (max 200 per 10s)")
		}
		encoded, err := json.Marshal(struct {
			Plugin string         `json:"plugin"`
			Event  string         `json:"event"`
			Data   jsontext.Value `json:"data"`
		}{
			Plugin: pkg,
			Event:  in.Event,
			Data:   jsontext.Value(payload),
		})
		if err != nil {
			return nil, err
		}
		if s.publisher != nil {
			if _, err := s.publisher.Publish(context.WithoutCancel(ctx), event.Event{
				Type:       event.PluginViewEvent,
				Time:       now,
				Data:       jsontext.Value(encoded),
				Visibility: model.PluginVisibilityAdmin,
			}); err != nil {
				return nil, err
			}
		}
		return jsontext.Value(`{"ok":true}`), nil
	}
	return op, nil
}
