package plugin

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	maxPluginEventDataBytes   = 64 << 10 // 64 KiB
	maxPluginEventDepth       = 3        // depth >= 3 rejects emit (layer 4 blocked)
	pluginEventRateWindow     = time.Minute
	pluginEventRateLimit      = 60
	pluginEventPruneThreshold = 64
	defaultEventsListLimit    = 50
	maxEventsListLimit        = 200
)

var pluginEventNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ErrEventDepthExceeded is returned when a chained plugin event reaches the maximum nesting depth (3).
var ErrEventDepthExceeded = errors.Define("event_depth_exceeded", errors.ResourceExhausted, "Plugin event depth limit (3) exceeded", "Stop recursive event chaining.")

// PluginEventPublisher is implemented by the Event Hub to persist plugin events with depth and broadcast them.
type PluginEventPublisher interface {
	PublishPluginEvent(context.Context, event.Event, int) (int64, error)
}

func (s *Service) allowPluginEventEmit(pkg string, now time.Time) bool {
	s.eventEmitMu.Lock()
	defer s.eventEmitMu.Unlock()
	if s.eventEmits == nil {
		s.eventEmits = map[string][]time.Time{}
	}
	cutoff := now.Add(-pluginEventRateWindow)
	if len(s.eventEmits) > pluginEventPruneThreshold {
		for other, times := range s.eventEmits {
			if other == pkg {
				continue
			}
			if !slices.ContainsFunc(times, func(ts time.Time) bool { return ts.After(cutoff) }) {
				delete(s.eventEmits, other)
			}
		}
	}
	entries := s.eventEmits[pkg]
	kept := entries[:0]
	for _, ts := range entries {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= pluginEventRateLimit {
		s.eventEmits[pkg] = kept
		return false
	}
	s.eventEmits[pkg] = append(kept, now)
	return true
}

func (s *Service) clearPluginEventEmits(pkg string) {
	s.eventEmitMu.Lock()
	delete(s.eventEmits, pkg)
	s.eventEmitMu.Unlock()
}

func currentEventDepth(ctx context.Context) int {
	depth := 0
	if policy := morningtool.RunPolicyFrom(ctx); policy != nil {
		if gov := policy.ToGovernance(); gov != nil && gov.EventDepth > depth {
			depth = gov.EventDepth
		}
	}
	return depth
}

// ResolveEvents handles morning.events.emit(name, data) and morning.events.list(query?) for installed/built-in plugins.
func (s *Service) ResolveEvents(ctx context.Context, name string, args jsontext.Value) (runtime.Operation, error) {
	pkg := pluginCallerPackage(ctx)
	if pkg == "" {
		return runtime.Operation{}, agenttool.Deny("events operations require an installed plugin function or hook")
	}

	readOnly := name == "events.list"
	op := runtime.Operation{ReadOnly: readOnly}
	if err := s.catalog.CheckCall(ctx, name, readOnly); err != nil {
		return op, err
	}

	switch name {
	case "events.emit":
		var in struct {
			Name string         `json:"name"`
			Data jsontext.Value `json:"data"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid events.emit arguments"))
		}
		if !pluginEventNamePattern.MatchString(in.Name) {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("events.emit name must match ^[a-z0-9][a-z0-9._-]{0,63}$"))
		}
		payload := bytes.TrimSpace(in.Data)
		if len(payload) == 0 {
			payload = jsontext.Value(`{}`)
		}
		if !jsontext.Value(payload).IsValid() || payload[0] != '{' {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("events.emit data must be a valid JSON object"))
		}
		if len(payload) > maxPluginEventDataBytes {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("events.emit data exceeds 64 KiB limit"))
		}
		fullType := "plugin." + pkg + "." + in.Name
		if !model.EventTriggerType(fullType) {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Reserved event name: " + fullType))
		}

		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			clock := s.now
			if clock == nil {
				clock = time.Now
			}
			now := clock().UTC()

			depth := currentEventDepth(ctx)
			if depth >= maxPluginEventDepth {
				s.RecordLog(pkg, model.PluginLogEntry{
					Source:    "events",
					Level:     "warn",
					Frame:     "events.emit",
					Message:   fmt.Sprintf("Rejected %s: event_depth_exceeded (depth=%d)", fullType, depth),
					Timestamp: now,
				})
				return nil, agenttool.Correctable(ErrEventDepthExceeded)
			}

			if !s.allowPluginEventEmit(pkg, now) {
				s.RecordLog(pkg, model.PluginLogEntry{
					Source:    "events",
					Level:     "warn",
					Frame:     "events.emit",
					Message:   fmt.Sprintf("Rejected %s: rate limit exceeded (max %d/min)", fullType, pluginEventRateLimit),
					Timestamp: now,
				})
				return nil, agenttool.Correctable(errors.ErrResourceExhausted.New("Plugin event emit rate limit exceeded (max 60 per minute)"))
			}

			nextDepth := depth + 1
			ev := event.Event{
				Type:       fullType,
				Time:       now,
				Data:       jsontext.Value(payload),
				Visibility: model.PluginVisibilityAdmin,
			}

			var seq int64
			if pub, ok := s.publisher.(PluginEventPublisher); ok && pub != nil {
				var err error
				seq, err = pub.PublishPluginEvent(context.WithoutCancel(ctx), ev, nextDepth)
				if err != nil {
					s.RecordLog(pkg, model.PluginLogEntry{
						Source:    "events",
						Level:     "error",
						Frame:     "events.emit",
						Message:   fmt.Sprintf("Failed to emit %s: %s", fullType, errors.Describe(err).Message),
						Timestamp: now,
					})
					return nil, err
				}
			} else if s.store != nil {
				parsedData, err := sqltype.ParseJSON(payload)
				if err != nil {
					return nil, agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid event JSON"))
				}
				ref := model.EventLog{
					Type:      fullType,
					ChannelID: "",
					SessionID: model.EventSessionID(payload),
					Data:      parsedData,
					Depth:     nextDepth,
					Time:      now,
				}
				if err := s.store.AppendEvent(context.WithoutCancel(ctx), &ref); err != nil {
					return nil, err
				}
				seq = ref.Sequence
				if s.publisher != nil {
					_, _ = s.publisher.Publish(context.WithoutCancel(ctx), ev)
				}
			}

			s.RecordLog(pkg, model.PluginLogEntry{
				Source:    "events",
				Level:     "info",
				Frame:     "events.emit",
				Message:   fmt.Sprintf("Emitted %s (seq=%d, depth=%d)", fullType, seq, nextDepth),
				Timestamp: now,
			})

			return json.Marshal(struct {
				OK       bool      `json:"ok"`
				Type     string    `json:"type"`
				Sequence int64     `json:"sequence"`
				Depth    int       `json:"depth"`
				Time     time.Time `json:"time"`
			}{
				OK:       true,
				Type:     fullType,
				Sequence: seq,
				Depth:    nextDepth,
				Time:     now,
			})
		}
		return op, nil

	case "events.list":
		var in struct {
			Types     []string `json:"types,omitempty"`
			ChannelID string   `json:"channelID,omitempty"`
			AfterSeq  int64    `json:"afterSeq,omitempty"`
			Limit     int      `json:"limit,omitempty"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid events.list arguments"))
		}
		if in.AfterSeq < 0 {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("afterSeq must not be negative"))
		}
		limit := in.Limit
		if limit == 0 {
			limit = defaultEventsListLimit
		}
		if limit < 1 || limit > maxEventsListLimit {
			return op, agenttool.Correctable(errors.ErrInvalidArgument.New("limit must be between 1 and 200"))
		}

		scope := activePluginScopeFrom(ctx)
		hasChannelsRead := scope != nil && scope.effectivePerms.Has(model.PluginPermChannelsRead)
		principal := auth.FromContext(ctx)

		var channelID base.ChannelID
		if in.ChannelID != "" {
			channelID = base.ChannelID(in.ChannelID)
			if err := channelID.Validate(); err != nil {
				return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid channelID"))
			}
			if !hasChannelsRead {
				return op, missingPermissionError(scope, model.PluginPermChannelsRead, "events.list")
			}
			if principal == nil || !principal.CanReadChannel(string(channelID)) {
				return op, agenttool.Deny("Channel is outside caller read scope")
			}
		}

		var filteredTypes []string
		if len(in.Types) > 0 {
			filteredTypes = make([]string, 0, len(in.Types))
			for _, t := range in.Types {
				if t == "" || t == model.MessageCreated {
					continue
				}
				filteredTypes = append(filteredTypes, t)
			}
			if len(filteredTypes) == 0 {
				op.Invoke = func(context.Context, *runtime.State, string) (jsontext.Value, error) {
					return jsontext.Value(`{"items":[],"hasMore":false}`), nil
				}
				return op, nil
			}
		}

		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			if s.store == nil {
				return jsontext.Value(`{"items":[],"hasMore":false}`), nil
			}
			type eventItem struct {
				Sequence  int64          `json:"sequence"`
				Type      string         `json:"type"`
				ChannelID string         `json:"channelID,omitempty"`
				SessionID string         `json:"sessionID,omitempty"`
				Data      jsontext.Value `json:"data"`
				Depth     int            `json:"depth"`
				Time      time.Time      `json:"time"`
			}
			collected := make([]eventItem, 0, limit)
			cursor := in.AfterSeq
			hasMore := false

			for !hasMore {
				batchLimit := min(max((limit+1)-len(collected), 32), maxEventsListLimit)
				rows, err := s.store.ListEventsForPlugin(ctx, db.PluginEventListOptions{
					Types:           filteredTypes,
					ChannelID:       channelID,
					OnlyChannelless: !hasChannelsRead && channelID == "",
					AfterSeq:        cursor,
					Limit:           batchLimit,
				})
				if err != nil {
					return nil, err
				}
				if len(rows) == 0 {
					break
				}
				for _, row := range rows {
					cursor = row.Sequence
					if row.ChannelID != "" && (principal == nil || !principal.CanReadChannel(string(row.ChannelID))) {
						continue
					}
					if len(collected) == limit {
						hasMore = true
						break
					}
					rawData := jsontext.Value(row.Data.Bytes())
					if len(rawData) == 0 {
						rawData = jsontext.Value(`{}`)
					}
					collected = append(collected, eventItem{
						Sequence:  row.Sequence,
						Type:      row.Type,
						ChannelID: string(row.ChannelID),
						SessionID: row.SessionID,
						Data:      rawData,
						Depth:     row.Depth,
						Time:      row.Time,
					})
				}
				if len(rows) < batchLimit {
					break
				}
			}

			var nextAfterSeq int64
			if len(collected) > 0 {
				nextAfterSeq = collected[len(collected)-1].Sequence
			}
			return json.Marshal(struct {
				Items        []eventItem `json:"items"`
				NextAfterSeq int64       `json:"nextAfterSeq,omitempty"`
				HasMore      bool        `json:"hasMore"`
			}{
				Items:        collected,
				NextAfterSeq: nextAfterSeq,
				HasMore:      hasMore,
			})
		}
		return op, nil

	default:
		return runtime.Operation{}, errors.ErrNotFound
	}
}

// GetPluginRuntime returns read-only runtime telemetry (recent emitted plugin events, sanitized HTTP records, and shared KV entries)
// for the named plugin package (admin only).
func (s *Service) GetPluginRuntime(ctx context.Context, name string, limit int) (model.PluginRuntimeOverview, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginRuntimeOverview{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginRuntimeOverview{}, errors.ErrInvalidArgument.New("Invalid plugin package name: " + name)
	}
	if _, err := s.packageRow(ctx, name); err != nil {
		return model.PluginRuntimeOverview{}, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	eventsOut := []model.PluginRuntimeEvent{}
	if s.store != nil {
		rows, err := s.store.ListRecentPluginEvents(ctx, name, limit)
		if err != nil {
			return model.PluginRuntimeOverview{}, err
		}
		for _, r := range rows {
			rawData := jsontext.Value(r.Data.Bytes())
			if len(rawData) == 0 {
				rawData = jsontext.Value(`{}`)
			}
			eventsOut = append(eventsOut, model.PluginRuntimeEvent{
				Sequence: r.Sequence,
				Type:     r.Type,
				Data:     rawData,
				Depth:    r.Depth,
				Time:     r.Time,
			})
		}
	}

	httpOut, err := s.ListHTTPRecords(ctx, name, limit)
	if err != nil {
		return model.PluginRuntimeOverview{}, err
	}
	kvOut, err := s.ListRuntimeKV(ctx, name, limit)
	if err != nil {
		return model.PluginRuntimeOverview{}, err
	}
	return model.PluginRuntimeOverview{
		Name:   name,
		Events: eventsOut,
		HTTP:   httpOut,
		KV:     kvOut,
	}, nil
}
