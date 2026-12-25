package file

import (
	"container/list"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

const MaxResolveRefs = 100
const resolveURLSeconds = 3600

// ChannelFiles separates owner discovery from reading a known owner's files.
type ChannelFiles interface {
	ResolveFiles(context.Context, base.ChannelID, []mediaref.Reference) ([]model.FileAddress, error)
	DiscoverFiles(context.Context, []mediaref.Reference, base.ChannelID) ([]model.FileOwner, error)
	GetFile(context.Context, base.ChannelID, string, mediaref.Reference, http.Header) (*http.Response, error)
	OpenFile(context.Context, base.ChannelID, mediaref.Reference) (*http.Response, error)
	LocalFile(context.Context, string) (string, int64, string, error)
}

type missingFile struct {
	id    string
	until time.Time
}

func (s *Service) missing(key string, record bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.misses == nil {
		s.misses = list.New()
		s.missingIDs = make(map[string]*list.Element)
	}
	if e := s.missingIDs[key]; e != nil {
		if time.Now().Before(e.Value.(missingFile).until) {
			s.misses.MoveToFront(e)
			return true
		}
		delete(s.missingIDs, key)
		s.misses.Remove(e)
	}
	if record {
		e := s.misses.PushFront(missingFile{key, time.Now().Add(30 * time.Second)})
		s.missingIDs[key] = e
		if s.misses.Len() > 1024 {
			e := s.misses.Back()
			delete(s.missingIDs, e.Value.(missingFile).id)
			s.misses.Remove(e)
		}
	}
	return false
}

// Lookup finds the row for a stable reference. source is the Channel that delivered the reference, if known:
// it is asked first, and only its own positive answer is registered as the file's owner.
func (s *Service) Lookup(ctx context.Context, raw string, source base.ChannelID) (*model.File, error) {
	rows, failures, err := s.lookup(ctx, []string{raw}, source, true, nil)
	if err != nil {
		return nil, err
	}
	if failures[0] != "" {
		return nil, resolutionError(failures[0])
	}
	return rows[0], nil
}

func resolutionError(reason string) error {
	switch reason {
	case model.FileErrorNotFound:
		return errors.ErrNotFound
	case model.FileErrorInvalid:
		return errors.ErrInvalidArgument
	default:
		return errors.ErrUnavailable
	}
}

// lookup reuses a single row for concurrent lookups of the same public URL. A pending owner claims the ID but cannot serve its bytes yet.
// Ownership is registered only when the hint is the reference's source and that source answers; every other answer
// locates the file for this lookup only. A search that inherited link ancestry is partial and never touches the negative cache.
func (s *Service) lookup(ctx context.Context, refs []string, hint base.ChannelID, source bool, discovered []model.FileAddress) ([]*model.File, []string, error) {
	_, forwarded := ctx.Value(fileQueryKey{}).(model.FileQuery)
	partial := forwarded || len(linkcontext.Visited(ctx)) > 0
	ctx, cancel := s.queryContext(ctx)
	defer cancel()
	if len(refs) > MaxResolveRefs {
		return nil, nil, errors.ErrInvalidArgument
	}
	rows := make([]*model.File, len(refs))
	failures := make([]string, len(refs))
	var unknown []mediaref.Reference
	var indexes []int
	for i, raw := range refs {
		var row *model.File
		var err error
		if !strings.HasPrefix(raw, "media://") {
			if base.ValidateMediaURL(raw) != nil {
				failures[i] = model.FileErrorInvalid
				continue
			}
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
			unlock := s.lock(base.FileID(digest))
			row, err = s.db.KnownURL(ctx, digest)
			if errors.Is(err, errors.ErrNotFound) {
				now := sqltype.NormalizeTime(time.Now())
				row = &model.File{ID: base.NewFileID(), Role: model.FileRoleKnown, URL: raw, URLDigest: digest, Size: -1, CreatedAt: now, UpdatedAt: now}
				err = s.db.CreateFile(ctx, row)
			}
			unlock()
		} else {
			ref, parseErr := mediaref.Parse(raw)
			if parseErr != nil {
				failures[i] = model.FileErrorInvalid
				continue
			}
			row, err = s.db.File(ctx, base.FileID(ref.FileID))
			if errors.Is(err, errors.ErrNotFound) {
				if !partial && s.missing(ref.FileID, false) {
					failures[i] = model.FileErrorNotFound
					continue
				}
				unknown = append(unknown, ref)
				indexes = append(indexes, i)
				continue
			}
		}
		if err != nil {
			return nil, nil, err
		}
		rows[i] = row
	}
	if len(unknown) != 0 {
		if (s.channels != nil || s.links != nil) && model.FileDiscoveryAdmissionFrom(ctx) != nil {
			release, err := model.FileDiscoveryAdmissionFrom(ctx)(ctx)
			if err != nil {
				return nil, nil, err
			}
			defer release()
		}
		owners := make([]model.FileOwner, len(unknown))
		if s.channels != nil {
			var err error
			owners, err = s.channels.DiscoverFiles(ctx, unknown, hint)
			if err != nil {
				return nil, nil, err
			}
			if len(owners) != len(unknown) {
				return nil, nil, errors.ErrUpstream
			}
		} else {
			for i := range owners {
				owners[i].Error = model.FileErrorNotFound
			}
		}
		locations := make([]model.FileLocation, len(unknown))
		if s.links != nil {
			q := ctx.Value(fileQueryKey{}).(model.FileQuery)
			var pending []int
			q.Refs = nil
			for i, owner := range owners {
				if owner.ChannelID == "" {
					pending = append(pending, i)
					q.Refs = append(q.Refs, unknown[i].String())
				}
			}
			if len(pending) > 0 {
				found, err := s.links.DiscoverFiles(ctx, q)
				if err != nil {
					for _, i := range pending {
						owners[i].Error = model.FileErrorOffline
					}
				} else {
					if len(found) != len(pending) {
						return nil, nil, errors.ErrUpstream
					}
					for j, i := range pending {
						locations[i] = found[j]
						if found[j].Error == model.FileErrorOffline {
							owners[i].Error = model.FileErrorOffline
						}
					}
				}
			}
		}
		for j, ref := range unknown {
			i, owner := indexes[j], owners[j]
			if location := locations[j]; location.Found {
				rows[i] = &model.File{ID: base.FileID(ref.FileID), Role: model.FileRoleKnown, RemoteID: location.InstanceID, Size: -1}
				failures[i] = location.Error
				continue
			}
			if owner.ChannelID == "" {
				failures[i] = owner.Error
				if failures[i] == "" {
					failures[i] = model.FileErrorOffline
				}
				if !partial && failures[i] == model.FileErrorNotFound {
					s.missing(ref.FileID, true)
				}
				continue
			}
			now := sqltype.NormalizeTime(time.Now())
			row := &model.File{ID: base.FileID(ref.FileID), Role: model.FileRoleKnown, ChannelID: owner.ChannelID, Name: ref.Name, Size: -1, CreatedAt: now, UpdatedAt: now}
			if ref.Ext != "" {
				row.Ext = "." + ref.Ext
			}
			if source && owner.ChannelID == hint && !owner.Probed {
				unlock := s.lock(row.ID)
				existing, err := s.db.File(ctx, row.ID)
				if errors.Is(err, errors.ErrNotFound) {
					err = s.db.CreateFile(ctx, row)
				} else if err == nil {
					row = existing
				}
				unlock()
				if err != nil {
					return nil, nil, err
				}
			} else {
				row.Located = true
			}
			rows[i] = row
			if discovered != nil {
				target := owner.URL
				if target == "" {
					target = "/files/" + ref.FilePath()
				}
				discovered[i] = model.FileAddress{Ref: refs[i], URL: target, ExpiresAt: owner.ExpiresAt, Error: owner.Error}
			}
			failures[i] = owner.Error
		}
	}
	return rows, failures, nil
}

// Resolve converts references to fresh addresses. It never stores signed URLs.
func (s *Service) Resolve(ctx context.Context, refs []string) ([]model.FileAddress, error) {
	return s.ResolveWithOptions(ctx, refs, model.ResolveOptions{})
}

// ResolveWithOptions allows the trusted local transport to request verified absolute paths or keep relative instance URLs.
func (s *Service) ResolveWithOptions(ctx context.Context, refs []string, opts model.ResolveOptions) ([]model.FileAddress, error) {
	discovered := make([]model.FileAddress, len(refs))
	rows, failures, err := s.lookup(ctx, refs, opts.OwnerHint, false, discovered)
	if err != nil {
		return nil, err
	}
	return s.resolveAddresses(ctx, refs, rows, failures, discovered, opts)
}

func (s *Service) resolveAddresses(ctx context.Context, refs []string, rows []*model.File, failures []string, discovered []model.FileAddress, opts model.ResolveOptions) ([]model.FileAddress, error) {
	out := make([]model.FileAddress, len(refs))
	groups := map[base.ChannelID][]int{}
	for i, raw := range refs {
		out[i] = model.FileAddress{Ref: raw, Error: failures[i]}
		if failures[i] != "" {
			continue
		}
		f := rows[i]
		remote, err := s.remoteFile(ctx, f)
		if err != nil {
			return nil, err
		}
		if f.RemoteID != "" {
			ref, _ := mediaref.Parse(raw)
			out[i].URL = "/files/" + ref.FilePath()
			continue
		}
		if opts.Local && !remote && !f.Located {
			out[i].LocalPath, err = s.LocalPath(ctx, f, raw)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if f.ChannelID == "" && f.URL != "" && !errors.Is(err, errors.ErrInvalidArgument) && !errors.Is(err, errors.ErrNotFound) {
					out[i].Error = model.FileErrorUnavailable
				} else {
					out[i].Error = fileFailure(err)
				}
			}
			continue
		}
		if f.Role == model.FileRoleKnown {
			if discovered[i].Ref != "" {
				out[i] = discovered[i]
				continue
			}
			if f.URL != "" {
				out[i].URL = f.URL
				continue
			}
			ref, _ := mediaref.Parse(raw)
			if reader, e := s.OpenLocal(ctx, f); e != nil {
				return nil, e
			} else if reader != nil {
				reader.Close()
				out[i].URL = "/files/" + ref.FilePath()
				continue
			}
			if s.channels == nil || f.ChannelID == "" {
				out[i].Error = model.FileErrorOffline
				continue
			}
			groups[f.ChannelID] = append(groups[f.ChannelID], i)
			continue
		}
		if f.Status != model.FileStatusSuccess {
			if f.URL != "" {
				if validateSourceURL(f.URL) != nil {
					out[i].URL = "/files/" + string(f.ID)
				} else {
					out[i].URL = f.URL
				}
			} else if f.Status == model.FileStatusPending {
				out[i].Error = model.FileErrorPending
			} else {
				out[i].Error = model.FileErrorNotFound
			}
			continue
		}
		ref, _ := mediaref.Parse(raw)
		if st := s.storage.GetBackend(f.PrimaryStorageID); st != nil && st.Type() == storage.TypeLocal {
			out[i].URL = "/files/" + ref.FilePath()
		} else {
			out[i].URL, out[i].ExpiresAt, err = s.storage.DownloadAddress(ctx, f, f.PrimaryStorageID, resolveURLSeconds)
			if err != nil {
				return nil, err
			}
		}
	}
	// One request per known owner; resolve groups independently, without bounding local downloads by a tool timeout.
	type resolvedGroup struct {
		indexes   []int
		addresses []model.FileAddress
		err       error
	}
	completed := make(chan resolvedGroup, len(groups))
	slots := make(chan struct{}, 8)
	for owner, indexes := range groups {
		go func() {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				completed <- resolvedGroup{err: ctx.Err()}
				return
			}
			defer func() { <-slots }()
			batch := make([]mediaref.Reference, len(indexes))
			for j, i := range indexes {
				batch[j], _ = mediaref.Parse(refs[i])
			}
			callCtx := ctx
			cancel := func() {}
			if s.channelTimeout > 0 {
				callCtx, cancel = context.WithTimeout(ctx, s.channelTimeout)
			}
			defer cancel()
			addresses, err := s.channels.ResolveFiles(callCtx, owner, batch)
			completed <- resolvedGroup{indexes, addresses, err}
		}()
	}
	for range groups {
		group := <-completed
		if group.err != nil {
			for _, i := range group.indexes {
				out[i].Error = model.FileErrorOffline
			}
			continue
		}
		if len(group.addresses) != len(group.indexes) {
			return nil, errors.ErrUpstream
		}
		for j, i := range group.indexes {
			out[i].URL, out[i].ExpiresAt, out[i].Error = group.addresses[j].URL, group.addresses[j].ExpiresAt, group.addresses[j].Error
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !opts.RelativeURL && s.publicURL != "" {
		for i := range out {
			if strings.HasPrefix(out[i].URL, "/") {
				out[i].URL = s.publicURL + out[i].URL
			}
		}
	}
	return out, nil
}

func fileFailure(err error) string {
	if errors.Is(err, errors.ErrInvalidArgument) {
		return model.FileErrorInvalid
	}
	if errors.Is(err, errors.ErrNotFound) {
		return model.FileErrorNotFound
	}
	return model.FileErrorOffline
}
