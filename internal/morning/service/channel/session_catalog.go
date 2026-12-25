package channel

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	onlineSessionCatalogTTL          = 60 * time.Second
	onlineSessionCatalogPageSize     = 500
	onlineSessionCatalogMaxPages     = 10
	onlineSessionCatalogFetchTimeout = 15 * time.Second
	onlineSessionFilterConcurrency   = 4
	maxCatalogEpochRetries           = 4
)

type channelPendingActivity struct {
	knownTimes      map[string]time.Time
	unownedSessions map[string]bool
	explicitTargets map[string]model.Session
}

type channelSessionCatalogSlot struct {
	epoch       uint64
	fetchedAt   time.Time
	complete    bool
	bySessionID map[string]model.Session
	byContact   map[string][]string
	byGroup     map[string][]string
}

type onlineSessionCatalog struct {
	mu       sync.RWMutex
	epochs   map[base.ChannelID]uint64
	slots    map[base.ChannelID]*channelSessionCatalogSlot
	pending  map[base.ChannelID]*channelPendingActivity
	scanning map[base.ChannelID]int
	sf       singleflight.Group
}

func newOnlineSessionCatalog() *onlineSessionCatalog {
	return &onlineSessionCatalog{
		epochs:   make(map[base.ChannelID]uint64),
		slots:    make(map[base.ChannelID]*channelSessionCatalogSlot),
		pending:  make(map[base.ChannelID]*channelPendingActivity),
		scanning: make(map[base.ChannelID]int),
	}
}

func lightweightCatalogSession(sess model.Session) model.Session {
	return model.Session{
		ID:              sess.ID,
		ChannelID:       sess.ChannelID,
		ContactID:       sess.ContactID,
		GroupID:         sess.GroupID,
		Name:            sess.Name,
		AvatarURL:       sess.AvatarURL,
		LastMessageTime: sess.LastMessageTime,
	}
}

func (c *onlineSessionCatalog) InvalidateChannel(id base.ChannelID) {
	if c == nil || id == "" {
		return
	}
	c.mu.Lock()
	c.epochs[id]++
	delete(c.slots, id)
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *onlineSessionCatalog) LookupSession(id base.ChannelID, sessionID string) (model.Session, bool) {
	if c == nil || id == "" || sessionID == "" {
		return model.Session{}, false
	}
	c.mu.RLock()
	ep := c.epochs[id]
	slot := c.slots[id]
	if slot == nil || slot.epoch != ep || time.Since(slot.fetchedAt) >= onlineSessionCatalogTTL {
		c.mu.RUnlock()
		return model.Session{}, false
	}
	sess, ok := slot.bySessionID[sessionID]
	c.mu.RUnlock()
	return sess, ok
}

func (c *onlineSessionCatalog) ChannelEpoch(id base.ChannelID) uint64 {
	if c == nil || id == "" {
		return 0
	}
	c.mu.RLock()
	ep := c.epochs[id]
	c.mu.RUnlock()
	return ep
}

func appendUniqueString(list []string, val string) []string {
	if slices.Contains(list, val) {
		return list
	}
	return append(list, val)
}

func removeString(list []string, val string) []string {
	idx := slices.Index(list, val)
	if idx < 0 {
		return list
	}
	return slices.Delete(list, idx, idx+1)
}

func indexSessionIntoSlot(slot *channelSessionCatalogSlot, sess model.Session) {
	if prev, ok := slot.bySessionID[sess.ID]; ok {
		if prev.GroupID != "" && prev.GroupID != sess.GroupID {
			slot.byGroup[prev.GroupID] = removeString(slot.byGroup[prev.GroupID], sess.ID)
		}
		if prev.GroupID == "" && prev.ContactID != "" && (sess.GroupID != "" || prev.ContactID != sess.ContactID) {
			slot.byContact[prev.ContactID] = removeString(slot.byContact[prev.ContactID], sess.ID)
		}
		if sess.Name == "" {
			sess.Name = prev.Name
		}
		if sess.AvatarURL == "" {
			sess.AvatarURL = prev.AvatarURL
		}
		if sess.LastMessageTime.IsZero() || (!prev.LastMessageTime.IsZero() && prev.LastMessageTime.After(sess.LastMessageTime)) {
			sess.LastMessageTime = prev.LastMessageTime
		}
	}
	light := lightweightCatalogSession(sess)
	slot.bySessionID[light.ID] = light
	if light.GroupID != "" {
		slot.byGroup[light.GroupID] = appendUniqueString(slot.byGroup[light.GroupID], light.ID)
	} else if light.ContactID != "" {
		slot.byContact[light.ContactID] = appendUniqueString(slot.byContact[light.ContactID], light.ID)
	}
}

func (c *onlineSessionCatalog) ObserveSession(id base.ChannelID, sess model.Session, epoch uint64) {
	if c == nil || id == "" || sess.ID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.epochs[id] != epoch {
		return
	}
	slot := c.slots[id]
	if slot == nil || slot.epoch != epoch || time.Since(slot.fetchedAt) >= onlineSessionCatalogTTL {
		return
	}
	indexSessionIntoSlot(slot, sess)
}

func (c *onlineSessionCatalog) recordPendingActivityLocked(id base.ChannelID, sessionID, groupID, contactID, sessionName string, ts time.Time) {
	pend := c.pending[id]
	if pend == nil {
		pend = &channelPendingActivity{
			knownTimes:      make(map[string]time.Time),
			unownedSessions: make(map[string]bool),
			explicitTargets: make(map[string]model.Session),
		}
		c.pending[id] = pend
	}
	if !ts.IsZero() {
		if prev, ok := pend.knownTimes[sessionID]; !ok || ts.After(prev) {
			pend.knownTimes[sessionID] = ts
		}
	}
	if groupID != "" || contactID != "" {
		delete(pend.unownedSessions, sessionID)
		prev := pend.explicitTargets[sessionID]
		if !prev.LastMessageTime.IsZero() && prev.LastMessageTime.After(ts) {
			ts = prev.LastMessageTime
		}
		if sessionName == "" {
			sessionName = prev.Name
		}
		pend.explicitTargets[sessionID] = model.Session{
			ID:              sessionID,
			ChannelID:       id,
			GroupID:         groupID,
			ContactID:       contactID,
			Name:            sessionName,
			LastMessageTime: ts,
		}
	} else {
		if _, hasExplicit := pend.explicitTargets[sessionID]; !hasExplicit {
			pend.unownedSessions[sessionID] = true
		}
	}
}

func (c *onlineSessionCatalog) ObserveEvent(id base.ChannelID, sessionID, groupID, contactID, sessionName string, ts time.Time) {
	if c == nil || id == "" || sessionID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ep := c.epochs[id]
	slot := c.slots[id]
	if slot == nil || slot.epoch != ep || time.Since(slot.fetchedAt) >= onlineSessionCatalogTTL {
		if c.scanning[id] > 0 {
			c.recordPendingActivityLocked(id, sessionID, groupID, contactID, sessionName, ts)
		}
		return
	}
	if prev, ok := slot.bySessionID[sessionID]; ok {
		if groupID == "" && contactID == "" {
			if prev.GroupID == "" && prev.ContactID == "" {
				c.epochs[id]++
				delete(c.slots, id)
				delete(c.pending, id)
				return
			}
			groupID = prev.GroupID
			contactID = prev.ContactID
		}
		indexSessionIntoSlot(slot, model.Session{
			ID:              sessionID,
			ChannelID:       id,
			GroupID:         groupID,
			ContactID:       contactID,
			Name:            sessionName,
			LastMessageTime: ts,
		})
		return
	}
	if groupID != "" || contactID != "" {
		indexSessionIntoSlot(slot, model.Session{
			ID:              sessionID,
			ChannelID:       id,
			GroupID:         groupID,
			ContactID:       contactID,
			Name:            sessionName,
			LastMessageTime: ts,
		})
		return
	}
	c.epochs[id]++
	delete(c.slots, id)
	delete(c.pending, id)
}

func (c *onlineSessionCatalog) readSlotTargets(slot *channelSessionCatalogSlot, targets []model.SessionTargetQuery) (map[model.SessionTargetKey][]model.Session, bool) {
	out := make(map[model.SessionTargetKey][]model.Session, len(targets))
	for _, t := range targets {
		key := model.SessionTargetKey(t)
		if _, done := out[key]; done {
			continue
		}
		var ids []string
		if t.Kind == model.IdentityKindGroup {
			ids = slot.byGroup[t.SourceID]
		} else {
			ids = slot.byContact[t.SourceID]
		}
		if len(ids) == 0 {
			out[key] = nil
			continue
		}
		matched := make([]model.Session, 0, len(ids))
		for _, sid := range ids {
			if sess, ok := slot.bySessionID[sid]; ok {
				matched = append(matched, sess)
			}
		}
		slices.SortFunc(matched, compareSessionDesc)
		out[key] = matched
	}
	return out, slot.complete
}

func (c *onlineSessionCatalog) LookupTargets(id base.ChannelID, targets []model.SessionTargetQuery) (map[model.SessionTargetKey][]model.Session, bool, bool) {
	if c == nil || id == "" {
		return nil, false, false
	}
	c.mu.RLock()
	ep := c.epochs[id]
	slot := c.slots[id]
	if slot == nil || slot.epoch != ep || time.Since(slot.fetchedAt) >= onlineSessionCatalogTTL {
		c.mu.RUnlock()
		return nil, false, false
	}
	out, complete := c.readSlotTargets(slot, targets)
	c.mu.RUnlock()
	return out, complete, true
}

func (c *onlineSessionCatalog) getOrLoadTargets(ctx context.Context, s *Service, id base.ChannelID, targets []model.SessionTargetQuery) (map[model.SessionTargetKey][]model.Session, bool, error) {
	for range maxCatalogEpochRetries {
		c.mu.RLock()
		ep := c.epochs[id]
		slot := c.slots[id]
		if slot != nil && slot.epoch == ep && time.Since(slot.fetchedAt) < onlineSessionCatalogTTL {
			out, complete := c.readSlotTargets(slot, targets)
			c.mu.RUnlock()
			return out, complete, nil
		}
		c.mu.RUnlock()

		sfKey := fmt.Sprintf("%s:%d", id, ep)
		ch := c.sf.DoChan(sfKey, func() (any, error) {
			return s.loadOnlineSessionCatalog(id, ep)
		})
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case res := <-ch:
			if res.Err != nil {
				if ctx.Err() == nil && c.ChannelEpoch(id) != ep {
					continue
				}
				return nil, false, res.Err
			}
			if c.ChannelEpoch(id) != ep {
				continue
			}
			if out, complete, hit := c.LookupTargets(id, targets); hit {
				return out, complete, nil
			}
			loadedSlot, ok := res.Val.(*channelSessionCatalogSlot)
			if !ok || loadedSlot == nil {
				return nil, false, errors.ErrUnavailable
			}
			out, complete := c.readSlotTargets(loadedSlot, targets)
			return out, complete, nil
		}
	}
	return nil, false, errors.ErrUnavailable
}

func authorizeChannelReadOnly(ctx context.Context, id base.ChannelID) error {
	p := auth.FromContext(ctx)
	if p == nil {
		return nil
	}
	if p.Kind == auth.InstanceLink {
		return errors.ErrPermissionDenied.New("Instance links cannot perform read-only channel queries here.")
	}
	if !p.IsAdmin() && (!p.CanReadChannel(string(id)) || !p.CanCallTool(string(id), true)) {
		return errors.ErrPermissionDenied
	}
	return nil
}

func (s *Service) catalogBaseContext() context.Context {
	if s != nil && s.toolContext != nil {
		return s.toolContext
	}
	return context.Background()
}

func (s *Service) loadOnlineSessionCatalog(id base.ChannelID, epoch uint64) (*channelSessionCatalogSlot, error) {
	if s == nil || id == "" {
		return nil, errors.ErrUnavailable
	}
	if !s.declares(id, channelclient.ToolSessionList) {
		return nil, errors.ErrInvalidArgument.New("Channel does not declare session.list.")
	}
	loadCtx, cancel := context.WithTimeout(s.catalogBaseContext(), onlineSessionCatalogFetchTimeout)
	defer cancel()
	loadCtx = auth.WithPrincipal(loadCtx, &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true})

	s.sessionCatalog.mu.Lock()
	s.sessionCatalog.scanning[id]++
	s.sessionCatalog.mu.Unlock()
	defer func() {
		s.sessionCatalog.mu.Lock()
		if s.sessionCatalog.scanning[id] > 1 {
			s.sessionCatalog.scanning[id]--
		} else {
			delete(s.sessionCatalog.scanning, id)
			delete(s.sessionCatalog.pending, id)
		}
		s.sessionCatalog.mu.Unlock()
	}()

	slot := &channelSessionCatalogSlot{
		epoch:       epoch,
		fetchedAt:   time.Now(),
		complete:    false,
		bySessionID: make(map[string]model.Session),
		byContact:   make(map[string][]string),
		byGroup:     make(map[string][]string),
	}
	after := ""
	seenCursors := make(map[string]bool)
	for range onlineSessionCatalogMaxPages {
		page, listErr := s.ListSessionsReadOnly(loadCtx, id, after, "", onlineSessionCatalogPageSize)
		if listErr != nil {
			return nil, listErr
		}
		for _, item := range page.Items {
			indexSessionIntoSlot(slot, item)
		}
		nextAfter := page.Pagination.AfterCursor
		if !page.Pagination.HasMoreAfter || nextAfter == "" || nextAfter == after || seenCursors[nextAfter] {
			slot.complete = !page.Pagination.HasMoreAfter
			break
		}
		seenCursors[nextAfter] = true
		after = nextAfter
	}
	slot.fetchedAt = time.Now()
	s.sessionCatalog.mu.Lock()
	if s.sessionCatalog.epochs[id] == epoch {
		missedUnowned := false
		if pend := s.sessionCatalog.pending[id]; pend != nil {
			for _, explicitSess := range pend.explicitTargets {
				indexSessionIntoSlot(slot, explicitSess)
			}
			for sid := range pend.unownedSessions {
				existing, ok := slot.bySessionID[sid]
				if !ok || (existing.GroupID == "" && existing.ContactID == "") {
					missedUnowned = true
					break
				}
			}
			for sid, pts := range pend.knownTimes {
				if existing, ok := slot.bySessionID[sid]; ok {
					if pts.After(existing.LastMessageTime) {
						existing.LastMessageTime = pts
						slot.bySessionID[sid] = existing
					}
				}
			}
			delete(s.sessionCatalog.pending, id)
		}
		if missedUnowned {
			slot.complete = false
			s.sessionCatalog.epochs[id]++
		} else {
			s.sessionCatalog.slots[id] = slot
		}
	}
	s.sessionCatalog.mu.Unlock()
	return slot, nil
}

// GetSessionReadOnly fetches a single online Channel session purely read-only without writing tool_calls or activity rows.
// declared=false indicates the Channel does not declare session.get and no upstream RPC was issued.
func (s *Service) GetSessionReadOnly(ctx context.Context, id base.ChannelID, sessionID string) (model.Session, bool, error) {
	if s == nil || id == "" {
		return model.Session{}, false, errors.ErrUnavailable
	}
	if err := authorizeChannelReadOnly(ctx, id); err != nil {
		return model.Session{}, false, err
	}
	if !base.ValidKey(sessionID) {
		return model.Session{}, false, errors.ErrInvalidArgument
	}
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.Session{}, false, err
	} else if remote {
		if !s.declares(id, channelclient.ToolSessionGet) {
			return model.Session{}, false, nil
		}
		catalogEpoch := s.sessionCatalog.ChannelEpoch(id)
		item, err := s.remoteGetSession(ctx, id, sessionID)
		if err != nil {
			return model.Session{}, true, err
		}
		if !item.FromBackup {
			s.sessionCatalog.ObserveSession(id, item, catalogEpoch)
		}
		return item, true, nil
	}
	if !s.declares(id, channelclient.ToolSessionGet) {
		return model.Session{}, false, nil
	}
	client, err := s.GetClient(id)
	if err != nil {
		return model.Session{}, true, err
	}
	catalogEpoch := s.sessionCatalog.ChannelEpoch(id)
	obsEpoch, obsSeq := s.sessionTargets.BeginObservation(id)
	raw, err := client.GetSession(withSkipToolLog(ctx), sessionID)
	if err != nil {
		return model.Session{}, true, err
	}
	item, err := SessionValue(raw, id)
	if err != nil {
		return model.Session{}, true, sourceError(err)
	}
	s.sessionTargets.Observe(id, item.ID, item.GroupID, item.ContactID, true, obsEpoch, obsSeq)
	s.sessionCatalog.ObserveSession(id, item, catalogEpoch)
	return item, true, nil
}

// EstimateMessagesReadOnly invokes message.estimate purely read-only without writing tool_calls or falling back to local backup.
// declared=false indicates the Channel does not declare message.estimate and no upstream RPC was issued.
func (s *Service) EstimateMessagesReadOnly(ctx context.Context, id base.ChannelID, q model.MessageEstimateQuery) (model.MessageEstimate, bool, error) {
	if s == nil || id == "" {
		return model.MessageEstimate{}, false, errors.ErrUnavailable
	}
	if err := authorizeChannelReadOnly(ctx, id); err != nil {
		return model.MessageEstimate{}, false, err
	}
	if err := validateEstimateQuery(q); err != nil {
		return model.MessageEstimate{}, false, err
	}
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.MessageEstimate{}, false, err
	} else if remote {
		if !s.declares(id, channelclient.ToolMessageEstimate) {
			return model.MessageEstimate{}, false, nil
		}
		estRes, err := s.remoteEstimateMessages(ctx, id, q)
		if err != nil {
			return model.MessageEstimate{}, true, err
		}
		if !estRes.Declared {
			return model.MessageEstimate{}, false, nil
		}
		return estRes.Estimate, true, nil
	}
	if !s.declares(id, channelclient.ToolMessageEstimate) {
		return model.MessageEstimate{}, false, nil
	}
	client, err := s.GetClient(id)
	if err != nil {
		return model.MessageEstimate{}, true, err
	}
	value, err := client.EstimateMessages(withSkipToolLog(ctx), channelclient.MessageEstimateQuery{
		SessionID:    q.SessionID,
		SubsessionID: q.SubsessionID,
		Start:        q.Start,
		End:          q.End,
		G:            q.G,
	})
	if err != nil {
		return model.MessageEstimate{}, true, err
	}
	items := make([]model.MessageEstimateItem, len(value.Items))
	for i, item := range value.Items {
		items[i] = model.MessageEstimateItem{
			Start:     item.Start,
			End:       item.End,
			Messages:  item.Messages,
			TextBytes: item.TextBytes,
			Types:     item.Types,
			Tokens:    item.Tokens,
		}
	}
	return model.MessageEstimate{
		G:     value.G,
		Start: value.Start,
		End:   value.End,
		Total: model.MessageEstimateCounts{
			Messages:  value.Total.Messages,
			TextBytes: value.Total.TextBytes,
			Tokens:    value.Total.Tokens,
			Types:     value.Total.Types,
		},
		Items: items,
	}, true, nil
}

func sessionMatchesIdentityTarget(sess model.Session, kind, sourceID string) bool {
	if kind == model.IdentityKindGroup {
		return sess.GroupID == sourceID
	}
	return sess.GroupID == "" && sess.ContactID == sourceID
}

func targetFilterString(kind, sourceID string) string {
	if kind == model.IdentityKindGroup {
		raw, err := json.Marshal(map[string]string{"groupID": sourceID})
		if err == nil {
			return string(raw)
		}
		return ""
	}
	raw, err := json.Marshal(map[string]string{"contactID": sourceID})
	if err == nil {
		return string(raw)
	}
	return ""
}

func (s *Service) listIdentitySessionsFiltered(ctx context.Context, id base.ChannelID, kind, sourceID, activeFilter string, limit int) ([]model.Session, bool, error) {
	const maxPages = 50
	const pageSize = 100
	after := ""
	seen := make(map[string]bool)
	matched := make([]model.Session, 0, min(limit, 16))
	for range maxPages {
		page, err := s.ListSessionsReadOnly(ctx, id, after, activeFilter, pageSize)
		if err != nil {
			return matched, false, err
		}
		for _, sess := range page.Items {
			if seen[sess.ID] {
				continue
			}
			if !sessionMatchesIdentityTarget(sess, kind, sourceID) {
				continue
			}
			seen[sess.ID] = true
			matched = append(matched, sess)
		}
		hasMorePages := page.Pagination.HasMoreAfter && page.Pagination.AfterCursor != "" && page.Pagination.AfterCursor != after
		if limit > 0 && len(matched) > limit {
			slices.SortFunc(matched, compareSessionDesc)
			return matched[:limit], false, nil
		}
		if limit > 0 && len(matched) == limit && hasMorePages {
			slices.SortFunc(matched, compareSessionDesc)
			return matched[:limit], false, nil
		}
		if !hasMorePages {
			slices.SortFunc(matched, compareSessionDesc)
			return matched, true, nil
		}
		after = page.Pagination.AfterCursor
	}
	slices.SortFunc(matched, compareSessionDesc)
	return matched, false, nil
}

// ResolveIdentitySessionsOnline resolves online sessions for one or more contact/group targets purely read-only.
// Channels declaring contactID/groupID session filters query server-side concurrently; channels without those filters
// share a singleflight 60s in-memory session catalog, using session.get only for get-only channels or truncated supplements.
func (s *Service) ResolveIdentitySessionsOnline(ctx context.Context, id base.ChannelID, targets []model.SessionTargetQuery) (map[model.SessionTargetKey][]model.Session, bool, error) {
	if s == nil || id == "" {
		return nil, false, errors.ErrUnavailable
	}
	if err := authorizeChannelReadOnly(ctx, id); err != nil {
		return nil, false, err
	}
	if _, _, err := s.remoteRow(ctx, id); err != nil {
		return nil, false, err
	}
	if len(targets) == 0 {
		return map[model.SessionTargetKey][]model.Session{}, true, nil
	}

	dedup := make([]model.SessionTargetQuery, 0, len(targets))
	seen := make(map[model.SessionTargetKey]bool, len(targets))
	for _, t := range targets {
		if t.SourceID == "" || (t.Kind != model.IdentityKindContact && t.Kind != model.IdentityKindGroup) {
			continue
		}
		k := model.SessionTargetKey(t)
		if !seen[k] {
			seen[k] = true
			dedup = append(dedup, t)
		}
	}
	if len(dedup) == 0 {
		return map[model.SessionTargetKey][]model.Session{}, true, nil
	}

	allFilterable := true
	filters := make([]string, len(dedup))
	for i, t := range dedup {
		f := targetFilterString(t.Kind, t.SourceID)
		if f == "" || s.validateSessionFilter(id, f) != nil {
			allFilterable = false
			break
		}
		filters[i] = f
	}
	if allFilterable {
		out := make(map[model.SessionTargetKey][]model.Session, len(dedup))
		var outMu sync.Mutex
		allComplete := true
		eg, egCtx := errgroup.WithContext(ctx)
		eg.SetLimit(onlineSessionFilterConcurrency)
		for i, t := range dedup {
			target := t
			filter := filters[i]
			eg.Go(func() error {
				rows, complete, err := s.listIdentitySessionsFiltered(egCtx, id, target.Kind, target.SourceID, filter, 0)
				if err != nil {
					return err
				}
				outMu.Lock()
				out[model.SessionTargetKey(target)] = rows
				if !complete {
					allComplete = false
				}
				outMu.Unlock()
				return nil
			})
		}
		if err := eg.Wait(); err != nil {
			return nil, false, err
		}
		return out, allComplete, nil
	}

	if !s.declares(id, channelclient.ToolSessionList) && s.declares(id, channelclient.ToolSessionGet) {
		out := make(map[model.SessionTargetKey][]model.Session, len(dedup))
		for _, target := range dedup {
			sess, declared, err := s.GetSessionReadOnly(ctx, id, target.SourceID)
			if declared && err == nil && sessionMatchesIdentityTarget(sess, target.Kind, target.SourceID) {
				out[model.SessionTargetKey(target)] = []model.Session{sess}
				continue
			}
			if err != nil && !errors.Is(err, errors.ErrNotFound) && !errors.Is(err, errors.ErrInvalidArgument) {
				if offlineSourceError(err) {
					return nil, false, err
				}
			}
		}
		return out, false, nil
	}

	out, complete, err := s.sessionCatalog.getOrLoadTargets(ctx, s, id, dedup)
	if err != nil || complete || !s.declares(id, channelclient.ToolSessionGet) {
		return out, complete, err
	}
	for _, target := range dedup {
		key := model.SessionTargetKey(target)
		existing := out[key]
		if slices.ContainsFunc(existing, func(sess model.Session) bool { return sess.ID == target.SourceID }) {
			continue
		}
		sess, declared, getErr := s.GetSessionReadOnly(ctx, id, target.SourceID)
		if declared && getErr == nil && sessionMatchesIdentityTarget(sess, target.Kind, target.SourceID) {
			merged := append(slices.Clone(existing), sess)
			slices.SortFunc(merged, compareSessionDesc)
			out[key] = merged
		}
	}
	return out, false, nil
}

// OnChannelInvalidated registers a callback notified when a Channel disconnects, is removed, or changes connection.
func (s *Service) OnChannelInvalidated(fn func(base.ChannelID)) {
	if s == nil || fn == nil {
		return
	}
	s.invalidateObserversMu.Lock()
	s.invalidateObservers = append(s.invalidateObservers, fn)
	s.invalidateObserversMu.Unlock()
}

func (s *Service) notifyChannelInvalidated(id base.ChannelID) {
	if s == nil || id == "" {
		return
	}
	s.invalidateObserversMu.RLock()
	observers := slices.Clone(s.invalidateObservers)
	s.invalidateObserversMu.RUnlock()
	for _, fn := range observers {
		fn(id)
	}
}

func (s *Service) invalidateChannelCaches(id base.ChannelID) {
	if s == nil || id == "" {
		return
	}
	s.sessionTargets.InvalidateChannel(id)
	s.sessionCatalog.InvalidateChannel(id)
	s.identityStats.Invalidate(id, "", "", "", "")
	s.notifyChannelInvalidated(id)
}
