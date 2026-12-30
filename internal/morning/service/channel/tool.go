package channel

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"github.com/santhosh-tekuri/jsonschema/v6"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// BeforeSendHook intercepts message.send before queueing or network delivery.
type BeforeSendHook interface {
	BeforeSend(context.Context, model.BeforeSendInput) (model.BeforeSendResult, error)
}

// SetBeforeSendHook wires the plugin hook runner for message.before_send.
func (service *Service) SetBeforeSendHook(hook BeforeSendHook) {
	service.mu.Lock()
	service.beforeSend = hook
	service.mu.Unlock()
}

// ToolConfig holds startup policy validated by conf; the assembly layer converts all durations.
type ToolConfig struct {
	// SyncCooldown is the minimum interval between reconciliations after invalidation; zero means 30 seconds. Assembly leaves it unset; only tests supply shorter durations.
	SyncCooldown   time.Duration
	Timeout        time.Duration
	TimeoutMax     time.Duration
	RetentionDays  int
	RetentionCount int
}

type cachedTool struct {
	spec   channelclient.ToolSpec
	schema *jsonschema.Schema
}
type toolCache struct {
	items          []cachedTool
	failure        string
	refreshing     bool
	pendingRefresh bool
	refresher      *binding
}

// Start repairs leftover state before any calls, then owns the log cleanup goroutine.
func (service *Service) Start(ctx context.Context) error {
	service.startMu.Lock()
	defer service.startMu.Unlock()
	service.mu.Lock()
	if service.started || service.closed {
		service.mu.Unlock()
		return errors.ErrConflict
	}
	service.wg.Add(1)
	service.mu.Unlock()
	defer service.wg.Done()
	if err := service.store.InterruptToolCalls(ctx); err != nil {
		return err
	}
	service.mu.Lock()
	if service.closed {
		service.mu.Unlock()
		return errors.ErrConflict
	}
	service.started = true
	lifetime, cancel := context.WithCancel(ctx)
	service.wg.Go(func() {
		defer cancel()
		stop := context.AfterFunc(service.toolContext, cancel)
		defer stop()
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			if err := service.store.CleanToolCalls(lifetime, time.Now(), service.toolConfig.RetentionDays, service.toolConfig.RetentionCount); err != nil && lifetime.Err() == nil {
				xlog.WithError(zerolog.Ctx(ctx).Error(), err).Msg("clean tool calls failed")
			}
			select {
			case <-service.stop:
				return
			case <-lifetime.Done():
				return
			case <-ticker.C:
			}
		}
	})
	service.mu.Unlock()
	if service.channelDisabled.Load() != nil {
		service.StartOfflineMonitoring(ctx)
	}
	return nil
}

// StartOfflineMonitoring arms startup sustained-offline timers once for registered enabled local channels that are not yet online.
// Call it after persisted disabled-channel state (such as LocalAgents) has been restored so startup never races settings loads.
func (service *Service) StartOfflineMonitoring(ctx context.Context) {
	if service == nil {
		return
	}
	service.mu.Lock()
	if service.closed || service.offlineMonitorStarted {
		service.mu.Unlock()
		return
	}
	service.mu.Unlock()

	localChannels := service.listStartupLocalChannels(ctx)
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.closed || service.offlineMonitorStarted {
		return
	}
	service.offlineMonitorStarted = true
	now := time.Now().UTC()
	for _, chID := range localChannels {
		if b := service.bindings[chID]; b == nil || !b.online {
			service.scheduleOfflineLocked(chID, now)
		}
	}
}

func (service *Service) listStartupLocalChannels(ctx context.Context) []base.ChannelID {
	if service.store == nil {
		return nil
	}
	localID, err := service.localMorning(ctx)
	if err != nil {
		return nil
	}
	var (
		out   []base.ChannelID
		after string
	)
	for {
		rows, err := service.store.Channels(ctx, model.Page{After: after, Limit: 500}, nil)
		if err != nil || len(rows) == 0 {
			break
		}
		for _, row := range rows {
			if row.MorningID == localID && row.ChannelType != "morning" && !service.isChannelDisabled(ctx, row.ID) {
				out = append(out, row.ID)
			}
		}
		if len(rows) < 500 {
			break
		}
		after = string(rows[len(rows)-1].ID)
	}
	return out
}

func (service *Service) refreshTools(ctx context.Context, channelID base.ChannelID, b *binding, client *channelclient.Client) error {
	specs, err := client.ListTools(ctx)
	cache := toolCache{items: make([]cachedTool, 0, len(specs))}
	if err != nil && !errors.Is(err, channelclient.ErrToolsInvalid) {
		return err
	}
	if err != nil {
		report := errors.Describe(err)
		cache.failure = cmp.Or(report.Detail, report.Message)
	}
	seen := make(map[string]bool)
	for index, spec := range specs {
		fixed, schema, failure := channelclient.CompileTool(spec)
		if failure != nil || seen[spec.Name] {
			path := "/name"
			if failure != nil {
				path = errors.Describe(failure).Detail
			}
			cache.failure = fmt.Sprintf("Invalid tool declaration at /items/%d%s.", index, path)
			break
		}
		seen[spec.Name] = true
		cache.items = append(cache.items, cachedTool{spec: fixed, schema: schema})
	}
	if cache.failure != "" {
		cache.items = []cachedTool{}
		zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)).Str("toolsError", cache.failure).Msg("invalid Channel tools")
	}
	slices.SortFunc(cache.items, func(first, second cachedTool) int { return strings.Compare(first.spec.Name, second.spec.Name) })
	if b == nil {
		return nil
	}
	defer service.Invalidate(string(channelID))
	b.commit.Lock()
	defer b.commit.Unlock()
	service.mu.Lock()
	current := !service.closed && service.bindings[channelID] == b && b.client == client && b.ctx.Err() == nil
	if current {
		prev := service.tools[channelID]
		if prev.refresher == b {
			cache.refreshing = prev.refreshing
			cache.pendingRefresh = prev.pendingRefresh
			cache.refresher = prev.refresher
		}
		service.tools[channelID] = cache
		service.notifyAdvertisements()
	}
	service.mu.Unlock()
	if current && service.store != nil {
		service.persistToolsSnapshot(ctx, channelID, cache)
	}
	return nil
}

func (service *Service) persistToolsSnapshot(ctx context.Context, channelID base.ChannelID, cache toolCache) {
	var snapshot []model.ChannelToolSnapshot
	if cache.failure == "" && len(cache.items) > 0 {
		snapshot = make([]model.ChannelToolSnapshot, 0, len(cache.items))
		for _, item := range cache.items {
			snapshot = append(snapshot, model.ChannelToolSnapshot{
				Name:           item.spec.Name,
				Title:          item.spec.Title,
				Description:    item.spec.Description,
				InputSchema:    slices.Clone(item.spec.InputSchema),
				OutputSchema:   slices.Clone(item.spec.OutputSchema),
				TimeoutSeconds: item.spec.TimeoutSeconds,
				ReadOnly:       item.spec.ReadOnly,
				Stream:         item.spec.Stream,
			})
		}
	}
	row, err := service.store.Channel(ctx, string(channelID))
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("channelID", string(channelID)).Msg("read Channel tools snapshot failed")
		return
	}
	if stored, err := row.DecodeToolsSnapshot(); err == nil && reflect.DeepEqual(stored, snapshot) {
		return
	}
	if err := service.store.SetChannelToolsSnapshot(ctx, channelID, snapshot); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("channelID", string(channelID)).Msg("save Channel tools snapshot failed")
	}
}

// refreshToolsAsync reloads declarations in the background. A failed transport is logged and keeps the last valid
// declarations without recording a failure; only a source's own invalid declaration replaces them.
func (service *Service) refreshToolsAsync(channelID base.ChannelID) {
	service.mu.Lock()
	binding := service.bindings[channelID]
	cache := service.tools[channelID]
	if service.closed || binding == nil || !binding.ready {
		service.mu.Unlock()
		return
	}
	if cache.refreshing && cache.refresher == binding {
		cache.pendingRefresh = true
		service.tools[channelID] = cache
		service.mu.Unlock()
		return
	}
	cache.refreshing = true
	cache.pendingRefresh = false
	cache.refresher = binding
	service.tools[channelID] = cache
	client := binding.client
	service.wg.Go(func() {
		for {
			ctx, cancel := context.WithTimeout(binding.ctx, service.timeout)
			err := service.refreshTools(ctx, channelID, binding, client)
			cancel()
			if err != nil {
				xlog.WithError(zerolog.Ctx(binding.ctx).Error(), err).Str("channelID", string(channelID)).Msg("refresh Channel tools failed")
			} else {
				service.mu.Lock()
				current := service.bindings[channelID] == binding
				service.mu.Unlock()
				if current {
					service.refreshResources(binding.ctx, channelID, binding, client)
				}
			}
			service.mu.Lock()
			if service.closed || service.bindings[channelID] != binding || binding.ctx.Err() != nil {
				if c, ok := service.tools[channelID]; ok && c.refresher == binding {
					c.refreshing = false
					c.pendingRefresh = false
					c.refresher = nil
					service.tools[channelID] = c
				}
				service.mu.Unlock()
				return
			}
			c := service.tools[channelID]
			if c.refresher != binding {
				service.mu.Unlock()
				return
			}
			if !c.pendingRefresh {
				c.refreshing = false
				c.refresher = nil
				service.tools[channelID] = c
				service.mu.Unlock()
				return
			}
			c.pendingRefresh = false
			service.tools[channelID] = c
			service.mu.Unlock()
		}
	})
	service.mu.Unlock()
}

// Tools returns complete declarations and their offline projection; sources not yet connected after restart fall back to their persisted snapshot.
func (service *Service) Tools(ctx context.Context, channelID base.ChannelID) ([]model.ChannelTool, bool, string, error) {
	if _, remote, err := service.remoteRow(ctx, channelID); err != nil {
		return nil, false, "", err
	} else if remote {
		for _, row := range service.remoteCatalog() {
			if row.Channel.ID == channelID {
				tools := slices.DeleteFunc(slices.Clone(row.Tools), func(tool model.ChannelTool) bool {
					p := auth.FromContext(ctx)
					return p != nil && !p.CanCallTool(string(channelID), tool.ReadOnly)
				})
				return tools, row.Online, row.ToolsError, nil
			}
		}
		return []model.ChannelTool{}, false, "", nil
	}

	row, err := service.store.Channel(ctx, string(channelID))
	if err != nil {
		return nil, false, "", err
	}
	online := service.IsOnline(channelID)
	service.mu.Lock()
	cache, inMemory := service.tools[channelID]
	service.mu.Unlock()
	if inMemory {
		items := make([]model.ChannelTool, 0, len(cache.items))
		for _, tool := range cache.items {
			if p := auth.FromContext(ctx); p != nil && !p.CanCallTool(string(channelID), tool.spec.ReadOnly) {
				continue
			}
			items = append(items, toolValue(channelID, tool.spec, online))
		}
		return items, online, cache.failure, nil
	}
	snapshot, err := row.DecodeToolsSnapshot()
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(channelID)).Msg("decode Channel tools snapshot failed")
		return []model.ChannelTool{}, false, "", nil
	}
	items := make([]model.ChannelTool, 0, len(snapshot))
	for _, snap := range snapshot {
		if p := auth.FromContext(ctx); p != nil && (!p.CanReadChannel(string(channelID)) || !p.CanCallTool(string(channelID), snap.ReadOnly)) {
			continue
		}
		items = append(items, snapshotToolValue(channelID, snap))
	}
	return items, false, "", nil
}

func toolValue(channelID base.ChannelID, spec channelclient.ToolSpec, online bool) model.ChannelTool {
	return model.ChannelTool{ChannelID: channelID, Name: spec.Name, Title: spec.Title, Description: spec.Description, InputSchema: slices.Clone(spec.InputSchema), OutputSchema: slices.Clone(spec.OutputSchema), TimeoutSeconds: spec.TimeoutSeconds, ReadOnly: spec.ReadOnly, Stream: spec.Stream, Online: online}
}

func snapshotToolValue(channelID base.ChannelID, snap model.ChannelToolSnapshot) model.ChannelTool {
	return model.ChannelTool{ChannelID: channelID, Name: snap.Name, Title: snap.Title, Description: snap.Description, InputSchema: slices.Clone(snap.InputSchema), OutputSchema: slices.Clone(snap.OutputSchema), TimeoutSeconds: snap.TimeoutSeconds, ReadOnly: snap.ReadOnly, Stream: snap.Stream, Online: false}
}

// SearchTools shares keyword AND matching and stable ordering with the Channel tool listing.
func (service *Service) SearchTools(ctx context.Context, channelID base.ChannelID, query string) ([]model.ChannelTool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	service.mu.Lock()
	items := []model.ChannelTool{}
	seen := make(map[base.ChannelID]bool, len(service.tools))
	keywords := strings.Fields(strings.ToLower(query))
	for key, cache := range service.tools {
		seen[key] = true
		if channelID != "" && channelID != key {
			continue
		}
		binding := service.bindings[key]
		online := !service.closed && binding != nil && binding.ready && binding.alive()
		for _, tool := range cache.items {
			matches := true
			for _, keyword := range keywords {
				if !strings.Contains(strings.ToLower(tool.spec.Name), keyword) && !strings.Contains(strings.ToLower(tool.spec.Title), keyword) && !strings.Contains(strings.ToLower(tool.spec.Description), keyword) {
					matches = false
					break
				}
			}
			if p := auth.FromContext(ctx); p != nil && !p.CanCallTool(string(key), tool.spec.ReadOnly) {
				continue
			}
			if matches {
				items = append(items, toolValue(key, tool.spec, online))
			}
		}
	}
	service.mu.Unlock()
	if service.store != nil {
		if local, err := service.store.Morning(ctx); err == nil {
			var fallbackRows []model.Channel
			if channelID != "" {
				if !seen[channelID] {
					if row, err := service.store.Channel(ctx, string(channelID)); err == nil && row.MorningID == local.ID {
						fallbackRows = []model.Channel{row}
					}
				}
			} else if rows, err := service.store.AllChannels(ctx); err == nil {
				for _, row := range rows {
					if row.MorningID == local.ID && !seen[row.ID] {
						fallbackRows = append(fallbackRows, row)
					}
				}
			}
			p := auth.FromContext(ctx)
			for _, row := range fallbackRows {
				if p != nil && !p.CanReadChannel(string(row.ID)) {
					continue
				}
				snapshot, err := row.DecodeToolsSnapshot()
				if err != nil {
					xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(row.ID)).Msg("decode Channel tools snapshot failed")
					continue
				}
				for _, snap := range snapshot {
					if p != nil && !p.CanCallTool(string(row.ID), snap.ReadOnly) {
						continue
					}
					matches := true
					for _, keyword := range keywords {
						if !strings.Contains(strings.ToLower(snap.Name), keyword) && !strings.Contains(strings.ToLower(snap.Title), keyword) && !strings.Contains(strings.ToLower(snap.Description), keyword) {
							matches = false
							break
						}
					}
					if matches {
						items = append(items, snapshotToolValue(row.ID, snap))
					}
				}
			}
		}
	}
	var enabledSet map[base.ChannelID]bool
	if service.store != nil {
		enabledSet, _ = service.store.EnabledChannelIDSet(ctx)
	}
	for _, row := range service.remoteCatalog() {
		id := row.Channel.ID
		if channelID != "" && channelID != id {
			continue
		}
		if enabledSet != nil && !enabledSet[id] {
			continue
		}
		if p := auth.FromContext(ctx); p != nil && !p.CanReadChannel(string(id)) {
			continue
		}
		for _, tool := range row.Tools {
			if p := auth.FromContext(ctx); p != nil && !p.CanCallTool(string(id), tool.ReadOnly) {
				continue
			}
			matches := true
			for _, keyword := range keywords {
				if !strings.Contains(strings.ToLower(tool.Name+" "+tool.Title+" "+tool.Description), keyword) {
					matches = false
					break
				}
			}
			if matches {
				items = append(items, tool)
			}
		}
	}
	slices.SortFunc(items, func(first, second model.ChannelTool) int {
		return cmp.Or(strings.Compare(string(first.ChannelID), string(second.ChannelID)), strings.Compare(first.Name, second.Name))
	})
	return items, nil
}

// ToolTimeoutMax returns the instance's maximum timeout for tool JSON calls.
func (service *Service) ToolTimeoutMax() time.Duration { return service.toolConfig.TimeoutMax }

func (service *Service) ToolCallTimeout(channelID base.ChannelID, name string) time.Duration {
	for _, row := range service.remoteCatalog() {
		if row.Channel.ID == channelID {
			for _, tool := range row.Tools {
				if tool.Name == name {
					return service.toolTimeout(channelclient.ToolSpec{TimeoutSeconds: tool.TimeoutSeconds})
				}
			}
		}
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	for _, tool := range service.tools[channelID].items {
		if tool.spec.Name == name {
			return service.toolTimeout(tool.spec)
		}
	}
	return service.toolConfig.Timeout
}

func (service *Service) toolTimeout(spec channelclient.ToolSpec) time.Duration {
	if spec.TimeoutSeconds > 0 {
		if time.Duration(spec.TimeoutSeconds) > service.toolConfig.TimeoutMax/time.Second {
			return service.toolConfig.TimeoutMax
		}
		return time.Duration(spec.TimeoutSeconds) * time.Second
	}
	return service.toolConfig.Timeout
}

// CallTool logs one call; public writes survive caller cancellation once message.send has acquired its slot.
func (service *Service) CallTool(ctx context.Context, request model.ToolInvocation, emit func(model.ToolFrame) error) (jsontext.Value, error) {
	return service.callTool(ctx, ctx, request, emit)
}

// callTool grants internal FileID discovery and resolution access to file.resolve alone, independent of Channel data permissions.
// Only the owner can detach a send after acquiring its slot; caller retains cancellation during forwarding, including for streams.
// ctx may have a separate timeout for a stream that was already sent.
func (service *Service) callTool(caller, ctx context.Context, request model.ToolInvocation, emit func(model.ToolFrame) error) (result jsontext.Value, failure error) {
	if request.CallerKind == "" && request.CallerID == "" {
		caller := model.ToolCallerFrom(ctx)
		request.CallerKind, request.CallerID = caller.Kind, caller.ID
		if (request.CallerKind == "" || request.CallerID == "") && ctx != nil {
			if p := auth.FromContext(ctx); p != nil {
				switch {
				case p.APIKeyID != "":
					request.CallerKind, request.CallerID = "apikey", p.APIKeyID
				case p.Kind != "" && p.Subject != "":
					request.CallerKind, request.CallerID = p.Kind, p.Subject
				}
			}
		}
	}
	if request.CallerKind == "" || request.CallerID == "" {
		return nil, errors.ErrInternal.New("Channel tool caller identity is missing.")
	}
	if request.CallID == "" {
		request.CallID = base.NewToolCallID()
	}
	if err := request.CallID.Validate(); err != nil {
		return nil, err
	}
	if len(request.Arguments) == 0 {
		request.Arguments = jsontext.Value(`{}`)
	}
	service.mu.Lock()
	bound := service.bindings[request.ChannelID] != nil
	remotes := service.remotes
	service.mu.Unlock()
	remote := false
	var err error
	if remotes != nil && !bound {
		_, remote, err = service.remoteRow(ctx, request.ChannelID)
		if err != nil {
			return nil, err
		}
	}
	var remoteCache toolCache
	if remote {
		tools, online, _, err := service.Tools(ctx, request.ChannelID)
		if err != nil {
			return nil, agenttool.PreDispatchError(err)
		}
		if !online {
			return nil, agenttool.PreDispatchError(model.ErrChannelOffline.Wrap(errors.ErrUnavailable, ""))
		}
		for _, tool := range tools {
			spec, schema, err := channelclient.CompileTool(channelclient.ToolSpec{Name: tool.Name, Title: tool.Title, Description: tool.Description, InputSchema: tool.InputSchema, OutputSchema: tool.OutputSchema, TimeoutSeconds: tool.TimeoutSeconds, ReadOnly: tool.ReadOnly, Stream: tool.Stream})
			if err != nil {
				return nil, agenttool.PreDispatchError(errors.ErrUpstream)
			}
			remoteCache.items = append(remoteCache.items, cachedTool{spec: spec, schema: schema})
		}
		if !slices.ContainsFunc(remoteCache.items, func(t cachedTool) bool { return t.spec.Name == request.Name }) {
			return nil, agenttool.PreDispatchError(errors.ErrPermissionDenied.New("Remote Channel does not grant this tool."))
		}
	}
	service.mu.Lock()
	if service.closed {
		service.mu.Unlock()
		return nil, agenttool.PreDispatchError(errors.ErrUnavailable)
	}
	service.wg.Add(1)
	cache := service.tools[request.ChannelID]
	if remote {
		cache = remoteCache
	}
	var tool cachedTool
	for _, item := range cache.items {
		if item.spec.Name == request.Name {
			tool = item
			break
		}
	}
	service.mu.Unlock()
	defer service.wg.Done()
	fileCapability := request.Name == channelclient.ToolFileResolve && request.CallerKind == "internal" && (request.CallerID == "file.lookup" || request.CallerID == "file.resolve")
	if p := auth.FromContext(ctx); !fileCapability && p != nil && !p.IsAdmin() && (tool.schema == nil || !p.CanCallTool(string(request.ChannelID), tool.spec.ReadOnly)) {
		return nil, errors.ErrPermissionDenied
	}
	if request.Name == channelclient.ToolMessageSend {
		if model.InBeforeSendHook(ctx) {
			return nil, errors.ErrPermissionDenied.New("message.send is unavailable inside message.before_send hooks")
		}
		service.mu.Lock()
		hook := service.beforeSend
		service.mu.Unlock()
		freeze := model.BeforeSendFreezeFrom(ctx)
		if hook != nil || freeze != nil {
			var sendReq channelclient.SendReq
			if err := json.Unmarshal(request.Arguments, &sendReq); err != nil {
				return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid message.send arguments")
			}
			rawContents, err := json.Marshal(sendReq.Contents)
			if err != nil {
				return nil, err
			}
			finalContentsJSON := rawContents
			hookRevision := ""
			if hook != nil {
				via := model.ToolViaFrom(ctx)
				if via == "" && (request.CallerKind == "link" || request.CallerKind == auth.InstanceLink) {
					via = "link"
				}
				res, err := hook.BeforeSend(ctx, model.BeforeSendInput{
					ChannelID:       string(request.ChannelID),
					ChannelType:     service.channelType(ctx, request.ChannelID, remote),
					SessionID:       sendReq.SessionID,
					SubsessionID:    sendReq.SubsessionID,
					Contents:        rawContents,
					CallerKind:      request.CallerKind,
					CallerID:        request.CallerID,
					OutboxID:        model.OutboxIDFrom(ctx),
					Via:             via,
					AnchorMessageID: sendReq.AnchorMessageID,
					Options:         sendReq.Options,
				})
				if err != nil {
					return nil, err
				}
				hookRevision = res.HookRevision
				if res.Replaced {
					var nextContents []channelclient.SendContent
					if err := json.Unmarshal(res.Contents, &nextContents); err != nil {
						return nil, errors.ErrInvalidArgument.Wrap(err, "message.before_send produced invalid contents")
					}
					sendReq.Contents = nextContents
					if err := channelclient.ValidateSendRequest(sendReq); err != nil {
						return nil, errors.ErrInvalidArgument.Wrap(err, "message.before_send produced invalid send request")
					}
					encoded, err := json.Marshal(sendReq)
					if err != nil {
						return nil, err
					}
					if len(encoded) > 1<<20 {
						return nil, errors.ErrContentTooLarge.New("message.before_send payload exceeds 1 MiB limit")
					}
					finalContentsJSON, err = json.Marshal(sendReq.Contents)
					if err != nil {
						return nil, err
					}
					request.Arguments = encoded
				}
			}
			if freeze != nil {
				if err := freeze(ctx, finalContentsJSON, hookRevision); err != nil {
					return nil, err
				}
			}
		}
	}
	send := !remote && request.Name == channelclient.ToolMessageSend
	var ready <-chan struct{}
	var deadline time.Time
	if send {
		var release func()
		ready, release = service.enqueueSend(request.ChannelID)
		defer release()
		if !request.Stream {
			deadline = time.Now().Add(service.toolTimeout(tool.spec))
		}
	} else if request.Name != channelclient.ToolMessageSend && request.Detach && !tool.spec.ReadOnly {
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	if remote && request.Name == channelclient.ToolMessageSend {
		stop := context.AfterFunc(caller, cancel)
		defer stop()
	}
	stop := context.AfterFunc(service.toolContext, cancel)
	defer stop()
	defer cancel()
	skipToolLog := ctx.Value(skipToolLogKey{}) == true
	if skipToolLog {
		if cache.failure != "" {
			return nil, errors.ErrUnavailable.New("Channel tool declarations are unavailable.")
		}
		if tool.schema == nil {
			if cache.refreshing {
				return nil, errors.ErrUnavailable.New("Channel tools are being refreshed.")
			}
			return nil, base.ErrToolNotFound
		}
		if !tool.spec.ReadOnly {
			return nil, errors.ErrPermissionDenied.New("Read-only channel call requires a read-only tool.")
		}
	}
	row := model.ToolCall{ID: request.CallID, ChannelID: request.ChannelID, Name: request.Name, CallerKind: request.CallerKind, CallerID: request.CallerID, Arguments: truncateToolText(request.Arguments), ArgumentsSize: int64(len(request.Arguments)), Status: "running", Stream: request.Stream, StartedAt: time.Now()}
	var insertErr error
	if !skipToolLog {
		insertErr = service.store.InsertToolCall(ctx, &row)
		if insertErr != nil {
			if errors.Is(insertErr, errors.ErrConflict) {
				return nil, agenttool.PreDispatchError(errors.ErrConflict)
			}
			xlog.WithError(zerolog.Ctx(ctx).Error(), insertErr).Msg("insert tool call failed")
		}
	}
	frames := 0
	lastEvent := ""
	var lastData jsontext.Value
	defer func() {
		if skipToolLog || insertErr != nil {
			return
		}
		row.FinishedAt = time.Now()
		row.DurationMs = time.Since(row.StartedAt).Milliseconds()
		row.Status = "succeeded"
		if failure != nil {
			report := errors.Describe(failure)
			row.Status, row.ErrorCode, row.Error = "failed", report.Code, cmp.Or(report.Detail, report.Message)
		}
		if request.Stream {
			summary, _ := json.Marshal(struct {
				Frames    int            `json:"frames"`
				LastEvent string         `json:"lastEvent"`
				Data      jsontext.Value `json:"data"`
			}{frames, lastEvent, lastData})
			row.Result = truncateToolText(summary)
		} else {
			row.Result, row.ResultSize = truncateToolText(result), int64(len(result))
		}
		finish, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer finishCancel()
		if err := service.store.FinishToolCall(finish, row); err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Error(), err).Msg("finish tool call failed")
		}
	}()
	if send {
		waiting := ctx
		if !deadline.IsZero() {
			var cancelWait context.CancelFunc
			waiting, cancelWait = context.WithDeadline(ctx, deadline)
			defer cancelWait()
		}
		if err := waitSend(waiting, caller, ready); err != nil {
			return nil, agenttool.PreDispatchError(err)
		}
		if request.Detach {
			ctx, cancel = context.WithCancel(context.WithoutCancel(ctx))
			stop := context.AfterFunc(service.toolContext, cancel)
			defer stop()
			defer cancel()
		}
		if !deadline.IsZero() {
			ctx, cancel = context.WithDeadline(ctx, deadline)
			defer cancel()
		}
	}
	var client *channelclient.Client
	if remote {
		client = channelclient.New(remoteTransport{remotes, request.ChannelID}, service.timeout)
	} else {
		client, err = service.source(ctx, request.ChannelID)
	}
	if request.CallerKind == "internal" && request.CallerID == "probe" {
		service.mu.Lock()
		if binding := service.bindings[request.ChannelID]; binding != nil && binding.connecting {
			client, err = binding.client, nil
		}
		service.mu.Unlock()
	}
	if err != nil {
		return nil, agenttool.PreDispatchError(err)
	}
	pinned, typed := ctx.Value(internalClientKey{}).(*channelclient.Client)
	if typed && client != pinned {
		return nil, agenttool.PreDispatchError(errors.ErrConflict.New("Channel connection changed before tool execution."))
	}
	if cache.failure != "" {
		return nil, agenttool.PreDispatchError(errors.ErrUnavailable.New("Channel tool declarations are unavailable."))
	}
	if tool.schema == nil {
		if cache.refreshing {
			return nil, agenttool.PreDispatchError(errors.ErrUnavailable.New("Channel tools are being refreshed."))
		}
		return nil, agenttool.PreDispatchError(base.ErrToolNotFound)
	}
	if request.Stream && !tool.spec.Stream || request.Name == channelclient.ToolSyncPull && !request.Stream {
		return nil, agenttool.PreDispatchError(errors.ErrInvalidArgument.New("Unsupported stream mode."))
	}
	if request.Name == channelclient.ToolSessionList {
		filter, found, err := sessionListFilter(request.Arguments)
		if err != nil {
			return nil, agenttool.PreDispatchError(errors.ErrInvalidArgument.New("Invalid filter."))
		}
		if found {
			if !typed {
				if _, err := channelclient.NormalizeFilter(filter); err != nil {
					return nil, agenttool.PreDispatchError(err)
				}
			}
			if err := channelclient.ValidateSessionAssociations(tool.schema, filter); err != nil {
				return nil, agenttool.PreDispatchError(err)
			}
		}
	}
	if err := channelclient.ValidateArguments(tool.schema, request.Arguments); err != nil {
		return nil, agenttool.PreDispatchError(err)
	}
	if !request.Stream && !send {
		ctx, cancel = context.WithTimeout(ctx, service.toolTimeout(tool.spec))
		defer cancel()
	}
	agenttool.MarkWriteStarted(ctx)
	result, failure = client.CallTool(ctx, channelclient.ToolRequest{CallID: string(request.CallID), Name: request.Name, Arguments: request.Arguments, Stream: request.Stream, ReadOnly: tool.spec.ReadOnly}, func(frame channelclient.ToolFrame) error {
		if frame.ID > 0 {
			frames++
			lastEvent, lastData = frame.Event, frame.Data
			row.ResultSize += int64(len(frame.Data))
		}
		if emit != nil {
			return emit(model.ToolFrame{ID: frame.ID, Event: frame.Event, Data: frame.Data})
		}
		return nil
	})
	if errors.Is(failure, base.ErrToolNotFound) {
		service.refreshToolsAsync(request.ChannelID)
	}
	return result, failure
}

func (service *Service) channelType(ctx context.Context, channelID base.ChannelID, remote bool) string {
	if remote {
		if row, ok, err := service.remoteRow(ctx, channelID); err == nil && ok {
			return row.ChannelType
		}
		return ""
	}
	service.mu.Lock()
	if binding := service.bindings[channelID]; binding != nil && binding.info.ChannelType != "" {
		chType := binding.info.ChannelType
		service.mu.Unlock()
		return chType
	}
	service.mu.Unlock()
	if service.store != nil {
		if row, err := service.store.Channel(ctx, string(channelID)); err == nil {
			return row.ChannelType
		}
	}
	return ""
}

const (
	maxToolTextBytes            = 64 << 10
	maxToolPaginationBytes      = 4 << 10
	toolPaginationSummaryPrefix = "\n...[truncated] pagination="
)

func truncateToolText(raw []byte) string {
	if len(raw) <= maxToolTextBytes {
		return string(raw)
	}
	if pagination := extractCompactToolPagination(raw); len(pagination) > 0 {
		suffix := buildToolPaginationSuffix(pagination)
		prefix := truncateUTF8Bytes(raw, maxToolTextBytes-len(suffix))
		var b strings.Builder
		b.Grow(len(prefix) + len(suffix))
		b.Write(prefix)
		b.WriteString(suffix)
		return b.String()
	}
	return string(truncateUTF8Bytes(raw, maxToolTextBytes))
}

func extractCompactToolPagination(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var envelope struct {
		Pagination jsontext.Value `json:"pagination"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return nil
	}
	if envelope.Pagination.Kind() != '{' {
		return nil
	}
	compacted := envelope.Pagination.Clone()
	if err := compacted.Compact(); err != nil {
		return nil
	}
	return compacted
}

func buildToolPaginationSuffix(pagination []byte) string {
	if len(pagination) <= maxToolPaginationBytes {
		return toolPaginationSummaryPrefix + string(pagination)
	}
	clipped := truncateUTF8Bytes(pagination, maxToolPaginationBytes-len("..."))
	return toolPaginationSummaryPrefix + string(clipped) + "..."
}

func truncateUTF8Bytes(raw []byte, limit int) []byte {
	if limit <= 0 {
		return nil
	}
	if len(raw) <= limit {
		return raw
	}
	end := limit
	for end > 0 && !utf8.RuneStart(raw[end]) {
		end--
	}
	return raw[:end]
}

// ToolCalls is only for log queries authorized by Operator.
func (service *Service) ToolCalls(ctx context.Context, filter model.ToolCallFilter, page model.Page) ([]model.ToolCall, error) {
	return service.store.ToolCalls(ctx, filter, page)
}

// ToolCall reads a single sensitive log entry.
func (service *Service) ToolCall(ctx context.Context, callID base.ToolCallID) (model.ToolCall, error) {
	return service.store.ToolCall(ctx, callID)
}

// internalClientKey identifies calls built by the typed client and pins them to its connection.
type internalClientKey struct{}

type skipToolLogKey struct{}

func withSkipToolLog(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipToolLogKey{}, true)
}

func (s *Service) declares(id base.ChannelID, name string) bool {
	s.mu.Lock()
	items := s.tools[id].items
	s.mu.Unlock()
	for _, tool := range items {
		if tool.spec.Name == name {
			return true
		}
	}
	for _, row := range s.remoteCatalog() {
		if row.Channel.ID != id {
			continue
		}
		if !row.Online || row.ToolsError != "" {
			return false
		}
		for _, tool := range row.Tools {
			if tool.Name == name {
				return true
			}
		}
		return false
	}
	return false
}

// sessionListFilter extracts the raw filter from arguments JSON, preserving whitespace and duplicate keys for shared validation.
func sessionListFilter(raw jsontext.Value) (jsontext.Value, bool, error) {
	decoder := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(true))
	if _, err := decoder.ReadToken(); err != nil {
		return nil, false, err
	}
	for decoder.PeekKind() != '}' {
		name, err := decoder.ReadToken()
		if err != nil {
			return nil, false, err
		}
		if name.String() == "filter" {
			value, err := decoder.ReadValue()
			if err != nil {
				return nil, false, err
			}
			return value, true, nil
		}
		if err := decoder.SkipValue(); err != nil {
			return nil, false, err
		}
	}
	return nil, false, nil
}

// validateSessionFilter validates a nonempty filter against the current session.list declaration without logging a call.
func (s *Service) validateSessionFilter(id base.ChannelID, filter string) error {
	arguments := make(jsontext.Value, 0, len(filter)+11)
	arguments = append(arguments, `{"filter":`...)
	arguments = append(arguments, filter...)
	arguments = append(arguments, '}')
	s.mu.Lock()
	cache, known := s.tools[id]
	s.mu.Unlock()
	if known {
		if cache.failure != "" {
			return errors.ErrUnavailable
		}
		for _, tool := range cache.items {
			if tool.spec.Name == channelclient.ToolSessionList {
				if err := channelclient.ValidateSessionAssociations(tool.schema, jsontext.Value(filter)); err != nil {
					return err
				}
				return channelclient.ValidateArguments(tool.schema, arguments)
			}
		}
		return errors.ErrInvalidArgument.New("Channel does not declare the requested tool.")
	}
	for _, row := range s.remoteCatalog() {
		if row.Channel.ID != id {
			continue
		}
		if !row.Online || row.ToolsError != "" {
			return errors.ErrUnavailable
		}
		for _, tool := range row.Tools {
			if tool.Name != channelclient.ToolSessionList {
				continue
			}
			_, schema, err := channelclient.CompileTool(channelclient.ToolSpec{
				Name:           tool.Name,
				Title:          tool.Title,
				Description:    tool.Description,
				InputSchema:    tool.InputSchema,
				OutputSchema:   tool.OutputSchema,
				TimeoutSeconds: tool.TimeoutSeconds,
				ReadOnly:       tool.ReadOnly,
				Stream:         tool.Stream,
			})
			if err != nil {
				return errors.ErrUnavailable
			}
			if err := channelclient.ValidateSessionAssociations(schema, jsontext.Value(filter)); err != nil {
				return err
			}
			return channelclient.ValidateArguments(schema, arguments)
		}
		return errors.ErrInvalidArgument.New("Channel does not declare the requested tool.")
	}
	return errors.ErrUnavailable
}

// requireTool distinguishes unknown declarations, offline sources, and standard capabilities absent from valid declarations.
func (s *Service) requireTool(id base.ChannelID, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	binding := s.bindings[id]
	cache, known := s.tools[id]
	if binding == nil || !binding.ready || !binding.alive() {
		return model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "")
	}
	if !known || cache.refreshing || cache.failure != "" {
		return errors.ErrUnavailable
	}
	for _, tool := range cache.items {
		if tool.spec.Name == name {
			return nil
		}
	}
	return errors.ErrInvalidArgument.New("Channel does not declare the requested tool.")
}
