package file

import (
	"container/list"
	"context"
	"strings"
	"sync"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

const (
	defaultLocatedCacheCap = 4096
	defaultLocatedCacheTTL = 3 * time.Minute
)

type locatedEntry struct {
	fileID    string
	channelID base.ChannelID
	expiresAt time.Time
}

// locatedCache is a bounded in-memory LRU cache mapping fileID -> ChannelID for read-only /files/* lookups.
// It never stores signed URLs or expiration timestamps, and never replaces persisted ownership in the files table.
type locatedCache struct {
	mu              sync.Mutex
	cap             int
	ttl             time.Duration
	invalidationGen uint64
	lru             *list.List
	entries         map[string]*list.Element
	byChannel       map[base.ChannelID]map[string]struct{}
	now             func() time.Time
}

func newLocatedCache(capacity int, ttl time.Duration) *locatedCache {
	if capacity <= 0 {
		capacity = defaultLocatedCacheCap
	}
	if ttl <= 0 {
		ttl = defaultLocatedCacheTTL
	}
	return &locatedCache{
		cap:       capacity,
		ttl:       ttl,
		lru:       list.New(),
		entries:   make(map[string]*list.Element),
		byChannel: make(map[base.ChannelID]map[string]struct{}),
		now:       time.Now,
	}
}

func (c *locatedCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.invalidationGen
}

func (c *locatedCache) get(fileID string) (base.ChannelID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[fileID]
	if !ok {
		return "", false
	}
	entry := elem.Value.(*locatedEntry)
	if !c.now().Before(entry.expiresAt) {
		c.removeElemLocked(elem)
		return "", false
	}
	c.lru.MoveToFront(elem)
	return entry.channelID, true
}

func (c *locatedCache) put(fileID string, channelID base.ChannelID, startGen uint64) {
	if fileID == "" || channelID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.invalidationGen != startGen {
		return
	}
	if existing, ok := c.entries[fileID]; ok {
		c.removeElemLocked(existing)
	}
	elem := c.lru.PushFront(&locatedEntry{
		fileID:    fileID,
		channelID: channelID,
		expiresAt: c.now().Add(c.ttl),
	})
	c.entries[fileID] = elem
	if c.byChannel[channelID] == nil {
		c.byChannel[channelID] = make(map[string]struct{})
	}
	c.byChannel[channelID][fileID] = struct{}{}
	for c.lru.Len() > c.cap {
		c.removeElemLocked(c.lru.Back())
	}
}

func (c *locatedCache) evictChannel(channelID base.ChannelID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invalidationGen++
	ids := c.byChannel[channelID]
	for fileID := range ids {
		if elem, ok := c.entries[fileID]; ok {
			c.lru.Remove(elem)
			delete(c.entries, fileID)
		}
	}
	delete(c.byChannel, channelID)
}

func (c *locatedCache) evictFileIfOwner(fileID string, channelID base.ChannelID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[fileID]
	if !ok {
		return
	}
	entry := elem.Value.(*locatedEntry)
	if channelID != "" && entry.channelID != channelID {
		return
	}
	c.removeElemLocked(elem)
}

func (c *locatedCache) removeElemLocked(elem *list.Element) {
	entry := elem.Value.(*locatedEntry)
	c.lru.Remove(elem)
	delete(c.entries, entry.fileID)
	if ids := c.byChannel[entry.channelID]; ids != nil {
		delete(ids, entry.fileID)
		if len(ids) == 0 {
			delete(c.byChannel, entry.channelID)
		}
	}
}

func (s *Service) locatedCache() *locatedCache {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.located == nil {
		s.located = newLocatedCache(defaultLocatedCacheCap, defaultLocatedCacheTTL)
	}
	return s.located
}

// EvictLocatedOwner removes a cached read location for fileID when it still points to channelID (or unconditionally if channelID is empty).
func (s *Service) EvictLocatedOwner(fileID base.FileID, channelID base.ChannelID) {
	if fileID == "" {
		return
	}
	s.mu.Lock()
	lc := s.located
	rc := s.ranges
	s.mu.Unlock()
	if lc != nil {
		lc.evictFileIfOwner(string(fileID), channelID)
	}
	if rc != nil && channelID != "" {
		rc.evictScopeFile(rangeMetaKey{scope: "ch:" + string(channelID), fileID: fileID})
	}
}

func locatedFileRow(ref mediaref.Reference, chID base.ChannelID, fromCache bool) *model.File {
	now := sqltype.NormalizeTime(time.Now())
	row := &model.File{
		ID:               base.FileID(ref.FileID),
		Role:             model.FileRoleKnown,
		ChannelID:        chID,
		Name:             ref.Name,
		Size:             -1,
		Located:          true,
		LocatedFromCache: fromCache,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if ref.Ext != "" {
		row.Ext = "." + ref.Ext
	}
	return row
}

type locateFlightResult struct {
	file    *model.File
	failure string
}

// LookupForRead locates a file for read-only /files/* serving (GET/HEAD) without altering persisted ownership semantics.
// Authoritative rows in the files table always take precedence over the bounded in-memory location cache.
// Concurrent misses for the same FileID coalesce via singleflight under a request-cancel-isolated discovery timeout.
func (s *Service) LookupForRead(ctx context.Context, raw string) (*model.File, error) {
	if !strings.HasPrefix(raw, "media://") {
		return s.Lookup(ctx, raw, "")
	}
	ref, parseErr := mediaref.Parse(raw)
	if parseErr != nil {
		return nil, errors.ErrInvalidArgument
	}
	_, forwarded := ctx.Value(fileQueryKey{}).(model.FileQuery)
	partial := forwarded || len(linkcontext.Visited(ctx)) > 0
	if partial {
		return s.Lookup(ctx, raw, "")
	}

	// 1. Persisted DB ownership always wins.
	row, err := s.db.File(ctx, base.FileID(ref.FileID))
	if err == nil {
		return row, nil
	}
	if !errors.Is(err, errors.ErrNotFound) {
		return nil, err
	}

	// 2. Bounded in-memory LRU cache (ChannelID only; never signed URLs).
	if chID, ok := s.locatedCache().get(ref.FileID); ok {
		return locatedFileRow(ref, chID, true), nil
	}

	// 3. Negative cache check before discovery.
	if s.missing(ref.FileID, false) {
		return nil, errors.ErrNotFound
	}

	// 4. Coalesce concurrent discovery per ref.FileID.
	ch := s.locateFlights.DoChan(ref.FileID, func() (any, error) {
		workParent := context.WithoutCancel(ctx)
		if s.ctx != nil {
			var stopCancel context.CancelFunc
			workParent, stopCancel = context.WithCancel(workParent)
			stopAfter := context.AfterFunc(s.ctx, stopCancel)
			defer func() {
				stopAfter()
				stopCancel()
			}()
		}
		workCtx, cancel := s.queryContext(workParent)
		defer cancel()

		// Recheck authoritative DB, memory cache, and negative cache inside the singleflight leader.
		row, err := s.db.File(workCtx, base.FileID(ref.FileID))
		if err == nil {
			return &locateFlightResult{file: row}, nil
		}
		if !errors.Is(err, errors.ErrNotFound) {
			return nil, err
		}
		if chID, ok := s.locatedCache().get(ref.FileID); ok {
			return &locateFlightResult{file: locatedFileRow(ref, chID, true)}, nil
		}
		if s.missing(ref.FileID, false) {
			return &locateFlightResult{failure: model.FileErrorNotFound}, nil
		}

		if (s.channels != nil || s.links != nil) && model.FileDiscoveryAdmissionFrom(workCtx) != nil {
			release, err := model.FileDiscoveryAdmissionFrom(workCtx)(workCtx)
			if err != nil {
				return nil, err
			}
			defer release()
		}

		startGen := s.locatedCache().generation()
		var owner model.FileOwner
		if s.channels != nil {
			owners, err := s.channels.DiscoverFiles(workCtx, []mediaref.Reference{ref}, "")
			if err != nil {
				return nil, err
			}
			if len(owners) != 1 {
				return nil, errors.ErrUpstream
			}
			owner = owners[0]
		} else {
			owner.Error = model.FileErrorNotFound
		}

		var location model.FileLocation
		if owner.ChannelID == "" && s.links != nil {
			q := workCtx.Value(fileQueryKey{}).(model.FileQuery)
			q.Refs = []string{ref.String()}
			found, err := s.links.DiscoverFiles(workCtx, q)
			if err != nil {
				owner.Error = model.FileErrorOffline
			} else {
				if len(found) != 1 {
					return nil, errors.ErrUpstream
				}
				location = found[0]
				if found[0].Error == model.FileErrorOffline {
					owner.Error = model.FileErrorOffline
				}
			}
		}

		if location.Found {
			return &locateFlightResult{
				file:    &model.File{ID: base.FileID(ref.FileID), Role: model.FileRoleKnown, RemoteID: location.InstanceID, Size: -1},
				failure: location.Error,
			}, nil
		}
		if owner.ChannelID == "" {
			failure := owner.Error
			if failure == "" {
				failure = model.FileErrorOffline
			}
			if failure == model.FileErrorNotFound {
				s.missing(ref.FileID, true)
			}
			return &locateFlightResult{failure: failure}, nil
		}

		// Cache ONLY confirmed, non-probed, non-error ChannelID owners.
		if !owner.Probed && owner.Error == "" && owner.ChannelID != "" {
			s.locatedCache().put(ref.FileID, owner.ChannelID, startGen)
		}
		return &locateFlightResult{
			file:    locatedFileRow(ref, owner.ChannelID, false),
			failure: owner.Error,
		}, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		lr := res.Val.(*locateFlightResult)
		if lr.failure != "" {
			return nil, resolutionError(lr.failure)
		}
		copied := *lr.file
		if copied.Located {
			copied.Name = ref.Name
			if ref.Ext != "" {
				copied.Ext = "." + ref.Ext
			} else {
				copied.Ext = ""
			}
		}
		return &copied, nil
	}
}
