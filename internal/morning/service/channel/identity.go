package channel

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Morning returns this instance's persistent identity.
func (s *Service) Morning(ctx context.Context) (model.Morning, error) { return s.store.Morning(ctx) }

// RenameMorning changes the local instance name; the entry point requires administration.
func (s *Service) RenameMorning(ctx context.Context, name string) (model.Morning, error) {
	if !model.ValidReferenceName(name) {
		return model.Morning{}, errors.ErrInvalidArgument.New("Name must be nonempty, at most 1024 bytes, and cannot contain /.")
	}
	row, err := s.store.RenameMorning(ctx, name)
	if err == nil {
		db.RunAfterUnlock(ctx, func() {
			s.mu.Lock()
			s.notifyAdvertisements()
			s.mu.Unlock()
		})
	}
	return row, err
}

// UpdateChannel edits administrator-owned fields without changing source metadata.
func (s *Service) UpdateChannel(ctx context.Context, id base.ChannelID, changes model.ChannelChanges) (model.Channel, error) {
	if changes.Name == nil && changes.Alias == nil && changes.Comment == nil && changes.MessageBackupEnabled == nil {
		return model.Channel{}, errors.ErrInvalidArgument.New("No channel fields to update.")
	}
	if changes.Name != nil && !model.ValidReferenceName(*changes.Name) {
		return model.Channel{}, errors.ErrInvalidArgument.New("Channel name must be nonempty, at most 1024 UTF-8 bytes, and cannot contain /.")
	}
	if changes.Alias != nil && !model.ValidAlias(*changes.Alias) {
		return model.Channel{}, errors.ErrInvalidArgument.New("Alias must be at most 1024 UTF-8 bytes, cannot contain /, and cannot be an instance or Channel ID.")
	}
	if changes.Comment != nil && (!utf8.ValidString(*changes.Comment) || strings.ContainsRune(*changes.Comment, 0)) {
		return model.Channel{}, errors.ErrInvalidArgument.New("Invalid comment.")
	}
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.Channel{}, err
	} else if remote && (changes.Name != nil || changes.MessageBackupEnabled != nil) {
		return model.Channel{}, errors.ErrPermissionDenied.New("Remote names and backup settings cannot be changed here.")
	}
	row, err := s.store.UpdateChannelNames(ctx, id, changes)
	if err != nil {
		return row, err
	}
	if changes.Name != nil {
		s.mu.Lock()
		s.notifyAdvertisements()
		s.mu.Unlock()
	}
	if changes.MessageBackupEnabled != nil {
		return s.UpdateMessageBackup(ctx, id, *changes.MessageBackupEnabled)
	}
	return row, nil
}

// ReassignChannelID moves a local Channel to a fresh longer short ChannelID while keeping historical
// references on the old ID untouched, disconnects any active binding, and notifies link advertisements.
func (s *Service) ReassignChannelID(ctx context.Context, id base.ChannelID) (model.Channel, error) {
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.Channel{}, err
	} else if remote {
		return model.Channel{}, errors.ErrPermissionDenied.New("Only local Channels can be reassigned a new ID.")
	}
	created, err := s.store.ReassignLocalChannelID(ctx, id)
	if err != nil {
		return model.Channel{}, err
	}
	s.mu.Lock()
	oldBinding := s.bindings[id]
	delete(s.bindings, id)
	delete(s.tools, id)
	s.notifyAdvertisements()
	s.mu.Unlock()
	if oldBinding != nil {
		if oldBinding.cancel != nil {
			oldBinding.cancel()
		}
		if oldBinding.session != nil {
			_ = oldBinding.session.Close()
		}
	}
	return created, nil
}

// ResolveChannel matches a reference among Channels on which the principal holds a tool.
// A nil principal is a trusted internal caller; execution hosts enforce their own session scope.
func (s *Service) ResolveChannel(ctx context.Context, ref string, principal *auth.Principal) (model.Channel, error) {
	parts := strings.Split(ref, "/")
	if len(parts) > 2 || slices.Contains(parts, "") {
		return model.Channel{}, errors.ErrInvalidArgument.New("Expected [morning/]channel.")
	}
	var morningID base.MorningID
	if len(parts) == 2 {
		mornings, err := s.store.Mornings(ctx)
		if err != nil {
			return model.Channel{}, err
		}
		for _, value := range []func(model.Morning) string{func(v model.Morning) string { return string(v.ID) }, func(v model.Morning) string { return v.Alias }, func(v model.Morning) string { return v.Name }} {
			ids := []string{}
			for _, row := range mornings {
				if value(row) == parts[0] {
					ids = append(ids, string(row.ID))
					morningID = row.ID
				}
			}
			if len(ids) > 1 {
				if principal != nil && !principal.IsAdmin() {
					return model.Channel{}, errors.ErrConflict.New("Ambiguous instance reference")
				}
				slices.Sort(ids)
				return model.Channel{}, errors.ErrConflict.New("Ambiguous instance reference: " + strings.Join(ids, ", "))
			}
			if len(ids) == 1 {
				break
			}
		}
		if morningID == "" {
			return model.Channel{}, missingChannelReference(ref)
		}
	}
	enabledSet, err := s.store.EnabledChannelIDSet(ctx)
	if err != nil {
		return model.Channel{}, err
	}
	var rows []model.Channel
	page := model.Page{Limit: 500}
	for {
		batch, err := s.store.Channels(ctx, page, s.visibleChannelIDs(principal))
		if err != nil {
			return model.Channel{}, err
		}
		for _, row := range batch {
			if !enabledSet[row.ID] {
				continue
			}
			if len(parts) == 1 || row.MorningID == morningID {
				rows = append(rows, row)
			}
		}
		if len(batch) < page.Limit {
			break
		}
		page.After = string(batch[len(batch)-1].ID)
	}
	row, err := matchChannel(parts[len(parts)-1], rows)
	if errors.Is(err, errors.ErrNotFound) {
		return row, missingChannelReference(ref)
	}
	return row, err
}

// Report only the caller's bounded input, never whether a hidden Channel exists.
func missingChannelReference(ref string) error {
	ref = strings.ToValidUTF8(ref, "�")
	runes := []rune(ref)
	if len(runes) > 128 {
		ref = string(runes[:128]) + "…"
	}
	return errors.ErrNotFound.New(fmt.Sprintf("Channel reference %q is unavailable; use channel.list to find an accessible Channel reference", ref))
}

func matchChannel(ref string, rows []model.Channel) (model.Channel, error) {
	for _, value := range []func(model.Channel) string{
		func(c model.Channel) string { return string(c.ID) },
		func(c model.Channel) string { return c.Alias },
		func(c model.Channel) string { return c.Name },
	} {
		var matches []model.Channel
		for _, row := range rows {
			if value(row) == ref {
				matches = append(matches, row)
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			ids := make([]string, len(matches))
			for i, row := range matches {
				ids[i] = string(row.ID)
			}
			slices.Sort(ids)
			return model.Channel{}, errors.ErrConflict.New("Ambiguous Channel reference: " + strings.Join(ids, ", "))
		}
	}
	return model.Channel{}, errors.ErrNotFound
}

func (s *Service) visibleChannelIDs(p *auth.Principal) []string {
	if p == nil || p.IsAdmin() {
		return nil
	}
	ids := []string{}
	for _, row := range s.remoteCatalog() {
		for _, tool := range row.Tools {
			if p.CanCallTool(string(row.Channel.ID), tool.ReadOnly) {
				ids = append(ids, string(row.Channel.ID))
				break
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, cache := range s.tools {
		for _, tool := range cache.items {
			if p.CanCallTool(string(id), tool.spec.ReadOnly) {
				ids = append(ids, string(id))
				break
			}
		}
	}
	return ids
}

// ChannelMorning returns the owning instance of a Channel for public display.
func (s *Service) ChannelMorning(ctx context.Context, id base.MorningID) (model.Morning, error) {
	rows, err := s.store.Mornings(ctx)
	if err != nil {
		return model.Morning{}, err
	}
	for _, row := range rows {
		if row.ID == id {
			return row, nil
		}
	}
	return model.Morning{}, errors.ErrNotFound
}
