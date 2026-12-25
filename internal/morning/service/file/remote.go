package file

import (
	"context"
	"crypto/rand"
	"net/http"
	"slices"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// LinkedFiles discovers locations and reads bytes on either direction of a live link.
type LinkedFiles interface {
	DiscoverFiles(context.Context, model.FileQuery) ([]model.FileLocation, error)
	GetFile(context.Context, base.MorningID, string, mediaref.Reference, http.Header) (*http.Response, error)
}

// SetLinks binds instance discovery before accepting requests.
func (s *Service) SetLinks(links LinkedFiles) { s.links = links }

type fileQueryKey struct{}

// queryContext gives the whole lookup one deadline, including local Channel discovery.
func (s *Service) queryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Value(fileQueryKey{}).(model.FileQuery); ok {
		return ctx, func() {}
	}
	timeout := s.channelTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	deadline, _ := ctx.Deadline()
	visited := linkcontext.Visited(ctx)
	if !slices.Contains(visited, s.instanceID) {
		visited = append(visited, s.instanceID)
	}
	q := model.FileQuery{ID: rand.Text(), Visited: visited, Deadline: deadline}
	return context.WithValue(ctx, fileQueryKey{}, q), cancel
}

// QueryFiles answers once per query ID until its deadline; partial searches never enter the negative cache.
func (s *Service) QueryFiles(ctx context.Context, q model.FileQuery) ([]model.FileLocation, error) {
	if q.ID == "" || len(q.ID) > 128 || q.Deadline.IsZero() || len(q.Refs) == 0 || len(q.Refs) > MaxResolveRefs || len(q.Visited) == 0 {
		return nil, errors.ErrInvalidArgument
	}
	for _, instance := range q.Visited {
		if instance.Validate() != nil {
			return nil, errors.ErrInvalidArgument
		}
	}
	for _, raw := range q.Refs {
		if _, err := mediaref.Parse(raw); err != nil {
			return nil, errors.ErrInvalidArgument
		}
	}
	out := make([]model.FileLocation, len(q.Refs))
	for i := range out {
		out[i].Error = model.FileErrorNotFound
	}
	now := time.Now()
	s.mu.Lock()
	if s.seenQueries == nil {
		s.seenQueries = make(map[string]time.Time)
	}
	for key, until := range s.seenQueries {
		if !now.Before(until) {
			delete(s.seenQueries, key)
		}
	}
	_, seen := s.seenQueries[q.ID]
	if !seen && now.Before(q.Deadline) {
		s.seenQueries[q.ID] = q.Deadline
	}
	s.mu.Unlock()
	if seen || slices.Contains(q.Visited, s.instanceID) {
		return out, nil
	}
	if !now.Before(q.Deadline) {
		for i := range out {
			out[i].Error = model.FileErrorOffline
		}
		return out, nil
	}
	q.Visited = append(slices.Clone(q.Visited), s.instanceID)
	ctx, cancel := context.WithDeadline(ctx, q.Deadline)
	defer cancel()
	ctx = context.WithValue(linkcontext.WithVisited(ctx, q.Visited), fileQueryKey{}, q)
	discovered := make([]model.FileAddress, len(q.Refs))
	rows, failures, err := s.lookup(ctx, q.Refs, "", false, discovered)
	if err != nil {
		return nil, err
	}
	addresses, err := s.resolveAddresses(ctx, q.Refs, rows, failures, discovered, model.ResolveOptions{})
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i] = model.FileLocation{Found: rows[i] != nil, Error: addresses[i].Error}
	}
	return out, nil
}

const channelLocalityTTL = 30 * time.Second

func (s *Service) localInstanceID(ctx context.Context) (base.MorningID, error) {
	s.mu.Lock()
	id := s.instanceID
	s.mu.Unlock()
	if id != "" {
		return id, nil
	}
	local, err := s.db.Morning(ctx)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.instanceID == "" {
		s.instanceID = local.ID
	}
	id = s.instanceID
	s.mu.Unlock()
	return id, nil
}

func (s *Service) remoteFile(ctx context.Context, f *model.File) (bool, error) {
	if f.RemoteID != "" {
		return true, nil
	}
	if f.ChannelID == "" {
		return false, nil
	}
	now := time.Now()
	s.mu.Lock()
	if cached, ok := s.channelRemote[f.ChannelID]; ok && now.Before(cached.expiresAt) {
		s.mu.Unlock()
		return cached.remote, nil
	}
	s.mu.Unlock()
	owner, err := s.db.Channel(ctx, string(f.ChannelID))
	if errors.Is(err, errors.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	localID, err := s.localInstanceID(ctx)
	if err != nil {
		return false, err
	}
	isRemote := owner.MorningID != localID
	s.mu.Lock()
	if s.channelRemote == nil {
		s.channelRemote = make(map[base.ChannelID]channelLocality)
	}
	s.channelRemote[f.ChannelID] = channelLocality{remote: isRemote, expiresAt: now.Add(channelLocalityTTL)}
	s.mu.Unlock()
	return isRemote, nil
}
