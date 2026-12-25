// Package entity owns deterministic identity observations and cross-channel directory reads.
package entity

import (
	"context"
	"crypto/rand"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Service shares the application's source directory and deterministic identity boundary.
type Service struct {
	store            *db.Store
	labels           *Labels
	channels         IdentityChannelReader
	workspaceContent WorkspaceContentReader
	runLiveness      RunLivenessReader
	cursorSecret     []byte
	mu               sync.RWMutex
	labelObservers   []func()
}

// SetChannelReader injects read-only channel history, session, file, and 30-day stats access.
func (s *Service) SetChannelReader(r IdentityChannelReader) {
	if s != nil {
		s.channels = r
	}
}

// SetWorkspaceContentReader injects read-only workspace backlink projection for /identities/content.
func (s *Service) SetWorkspaceContentReader(r WorkspaceContentReader) {
	if s != nil {
		s.workspaceContent = r
	}
}

// SetRunLivenessReader injects unified Run liveness filtering for /identities/content.
func (s *Service) SetRunLivenessReader(r RunLivenessReader) {
	if s != nil {
		s.runLiveness = r
	}
}

// New composes deterministic identity and cross-channel directory operations; no background worker is needed.
func New(store *db.Store) *Service {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	s := &Service{
		store:        store,
		labels:       NewLabels(store),
		cursorSecret: secret,
	}
	if store != nil {
		store.OnChannelLabelsChanged(func(ev db.ChannelLabelChange) {
			s.labels.HandleChannelChange(context.Background(), ev)
		})
	}
	return s
}

// InitializeLabels synchronously hydrates the shared unified Labels snapshot before rule consumers start.
func (s *Service) InitializeLabels(ctx context.Context) error {
	if s == nil || s.labels == nil {
		return nil
	}
	return s.labels.Initialize(ctx)
}

// Labels returns the single shared unified Labels component consumed by Automations and Webhooks.
func (s *Service) Labels() *Labels {
	if s == nil {
		return nil
	}
	return s.labels
}

// WithAtomicApprovalLock acquires the shared Labels write lock before an outer morning.db write transaction
// begins for atomic identity.annotate approvals.
func (s *Service) WithAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.labels == nil {
		return fn(ctx)
	}
	return s.labels.WithAtomicApprovalLock(ctx, fn)
}

// OnLabelsChanged registers a callback invoked immediately after any identity label mutation commits.
func (s *Service) OnLabelsChanged(fn func()) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.labelObservers = append(s.labelObservers, fn)
	s.mu.Unlock()
}

func (s *Service) notifyLabelsChanged() {
	s.mu.RLock()
	observers := append([]func(){}, s.labelObservers...)
	s.mu.RUnlock()
	for _, fn := range observers {
		fn()
	}
}

// Get returns merged live directory metadata and any persisted observation for rawURI without writing.
func (s *Service) Get(ctx context.Context, rawURI string) (model.IdentityDetails, error) {
	if _, _, err := uri.NormalizeIdentityURI(rawURI); err != nil {
		return model.IdentityDetails{}, errors.ErrInvalidArgument.New(err.Error())
	}
	return s.store.Identity(ctx, rawURI)
}

// UpdateNote replaces an identity's summary note with note_source = "human".
func (s *Service) UpdateNote(ctx context.Context, rawURI, note string) (model.IdentityDetails, error) {
	if _, _, err := uri.NormalizeIdentityURI(rawURI); err != nil {
		return model.IdentityDetails{}, errors.ErrInvalidArgument.New(err.Error())
	}
	if err := model.ValidateIdentityNote(note); err != nil {
		return model.IdentityDetails{}, err
	}
	return s.store.UpsertIdentityNote(ctx, rawURI, note, model.IdentityNoteSourceHuman)
}

// Annotate updates note, labels, pinned state, and/or profileOverrides for one or more identity URIs (1..200).
func (s *Service) Annotate(ctx context.Context, in model.IdentityAnnotateInput) ([]model.IdentityDetails, error) {
	res, err := s.AnnotateWithResult(ctx, in)
	if err != nil {
		return nil, err
	}
	return res.Details, nil
}

// AnnotateWithResult executes a single-transaction annotate mutation under Labels.mu.Lock (zero commit-to-match window)
// and returns updated identity details along with all actually written URIs (including scope=all siblings).
func (s *Service) AnnotateWithResult(ctx context.Context, in model.IdentityAnnotateInput) (model.IdentityAnnotateResult, error) {
	if len(in.URIs) == 0 {
		return model.IdentityAnnotateResult{}, errors.ErrInvalidArgument.New("At least one identity URI is required")
	}
	if len(in.URIs) > model.MaxIdentityAnnotateBatch {
		return model.IdentityAnnotateResult{}, errors.ErrInvalidArgument.Newf("At most %d identity URIs may be annotated per call", model.MaxIdentityAnnotateBatch)
	}
	if !in.HasEffectiveMutation() {
		return model.IdentityAnnotateResult{}, errors.ErrInvalidArgument.New("At least one of note, addLabels, removeLabels, pinned, or profileOverrides is required")
	}
	if in.Note != nil {
		if err := model.ValidateIdentityNote(*in.Note); err != nil {
			return model.IdentityAnnotateResult{}, err
		}
	}
	addLabels, err := model.NormalizeIdentityLabels(in.AddLabels)
	if err != nil {
		return model.IdentityAnnotateResult{}, err
	}
	removeLabels, err := model.NormalizeIdentityLabels(in.RemoveLabels)
	if err != nil {
		return model.IdentityAnnotateResult{}, err
	}

	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = model.IdentityNoteSourceHuman
	}
	in.AddLabels = addLabels
	in.RemoveLabels = removeLabels
	in.Source = source

	var res model.IdentityAnnotateResult
	if s.labels != nil {
		res, err = s.labels.AnnotateUnderLock(ctx, in)
	} else {
		res, err = s.store.AnnotateIdentities(ctx, in)
	}
	if err != nil {
		return model.IdentityAnnotateResult{}, err
	}
	if len(addLabels) > 0 || len(removeLabels) > 0 {
		db.RunAfterUnlock(ctx, func() {
			s.notifyLabelsChanged()
		})
	}
	return res, nil
}

// ListLabels returns distinct labels and counts visible to the caller's authorized Channels.
func (s *Service) ListLabels(ctx context.Context, principal *auth.Principal) ([]model.IdentityLabelSummary, error) {
	if principal == nil {
		return nil, errors.ErrUnauthenticated
	}
	if principal.Kind == auth.InstanceLink {
		return nil, errors.ErrPermissionDenied.New("Instance links cannot list identity labels")
	}
	if principal.IsAdmin() {
		return s.store.ListAllLabels(ctx, nil)
	}
	channels, err := s.store.AllChannels(ctx)
	if err != nil {
		return nil, err
	}
	enabledSet, err := s.store.EnabledChannelIDSet(ctx)
	if err != nil {
		return nil, err
	}
	allowed := make([]base.ChannelID, 0, len(channels))
	for _, ch := range channels {
		if enabledSet[ch.ID] && principal.CanReadChannel(string(ch.ID)) {
			allowed = append(allowed, ch.ID)
		}
	}
	return s.store.ListAllLabels(ctx, allowed)
}

type directoryStateReader interface {
	BatchDirectoryStates(context.Context, []model.Channel) (map[base.ChannelID]model.ChannelDirectoryState, error)
}

func (s *Service) resolveDirectoryChannels(ctx context.Context, principal *auth.Principal, filterChannelID base.ChannelID, filterMorningID base.MorningID) (localIDs, orphanIDs []base.ChannelID, excluded []model.DirectoryExcludedChannel, activeChannels []model.Channel, found bool, err error) {
	viewScope := model.ViewScopeFromContext(ctx)
	var localMorningID base.MorningID
	if local, mErr := s.store.Morning(ctx); mErr == nil {
		localMorningID = local.ID
	} else if !errors.Is(mErr, errors.ErrNotFound) {
		return nil, nil, nil, nil, false, mErr
	}

	enabledSet, eErr := s.store.EnabledChannelIDSet(ctx)
	if eErr != nil && !errors.Is(eErr, errors.ErrNotFound) {
		return nil, nil, nil, nil, false, eErr
	}
	syncStates, sErr := s.store.AllChannelSyncStates(ctx)
	if sErr != nil && !errors.Is(sErr, errors.ErrNotFound) {
		return nil, nil, nil, nil, false, sErr
	}
	tombstones, tErr := s.store.AllChannelTombstones(ctx)
	if tErr != nil && !errors.Is(tErr, errors.ErrNotFound) {
		return nil, nil, nil, nil, false, tErr
	}
	tombByID := make(map[base.ChannelID]model.ChannelTombstone, len(tombstones))
	for _, t := range tombstones {
		tombByID[t.ChannelID] = t
	}

	hasSyncedDir := func(chID base.ChannelID) bool {
		if st, ok := syncStates[chID]; ok && st.LastAppliedSeq > 0 {
			return true
		}
		ok, hErr := s.store.HasChannelDirectory(ctx, chID)
		return hErr == nil && ok
	}

	canViewScopeChannel := func(chID string) bool {
		if viewScope == nil {
			return true
		}
		if viewScope.Kind == model.ViewScopeKindPlugin {
			return viewScope.CanReadPeople()
		}
		return viewScope.CanReadChannel(chID)
	}
	canViewChannel := func(chID string) bool {
		return principal.CanReadChannel(chID) && canViewScopeChannel(chID)
	}
	excluded = []model.DirectoryExcludedChannel{}
	seenOrphan := make(map[base.ChannelID]bool)
	addOrphan := func(id base.ChannelID) {
		if !seenOrphan[id] {
			seenOrphan[id] = true
			orphanIDs = append(orphanIDs, id)
		}
	}

	if filterChannelID != "" {
		if !canViewChannel(string(filterChannelID)) {
			return nil, nil, nil, nil, false, errors.ErrPermissionDenied
		}
		ch, cErr := s.store.Channel(ctx, string(filterChannelID))
		if errors.Is(cErr, errors.ErrNotFound) {
			if tomb, ok := tombByID[filterChannelID]; ok {
				if filterMorningID == "" || tomb.OriginMorningID == filterMorningID {
					addOrphan(tomb.ChannelID)
					return localIDs, orphanIDs, excluded, nil, true, nil
				}
			}
			return nil, nil, excluded, nil, false, nil
		}
		if cErr != nil {
			return nil, nil, nil, nil, false, cErr
		}
		if filterMorningID != "" && ch.MorningID != filterMorningID {
			return nil, nil, excluded, nil, false, nil
		}
		if enabledSet != nil && !enabledSet[ch.ID] {
			if _, hasTomb := tombByID[ch.ID]; hasTomb {
				addOrphan(ch.ID)
				return localIDs, orphanIDs, excluded, nil, true, nil
			}
			return nil, nil, excluded, nil, false, nil
		}
		activeChannels = append(activeChannels, ch)
		addOrphan(ch.ID)
		if localMorningID != "" && ch.MorningID != localMorningID && !hasSyncedDir(ch.ID) {
			excluded = append(excluded, model.DirectoryExcludedChannel{
				ChannelID: ch.ID,
				Reason:    model.DirectoryExcludedReasonRemote,
			})
		} else {
			localIDs = append(localIDs, ch.ID)
		}
		return localIDs, orphanIDs, excluded, activeChannels, true, nil
	}

	channels, cErr := s.store.AllChannels(ctx)
	if cErr != nil {
		return nil, nil, nil, nil, false, cErr
	}
	for _, ch := range channels {
		if filterMorningID != "" && ch.MorningID != filterMorningID {
			continue
		}
		if enabledSet != nil && !enabledSet[ch.ID] {
			if _, hasTomb := tombByID[ch.ID]; hasTomb && (principal.IsAdmin() || principal.CanReadChannel(string(ch.ID))) && canViewScopeChannel(string(ch.ID)) {
				addOrphan(ch.ID)
			}
			continue
		}
		if !canViewChannel(string(ch.ID)) {
			continue
		}
		activeChannels = append(activeChannels, ch)
		addOrphan(ch.ID)
		if localMorningID != "" && ch.MorningID != localMorningID && !hasSyncedDir(ch.ID) {
			excluded = append(excluded, model.DirectoryExcludedChannel{
				ChannelID: ch.ID,
				Reason:    model.DirectoryExcludedReasonRemote,
			})
		} else {
			localIDs = append(localIDs, ch.ID)
		}
	}
	for _, tomb := range tombstones {
		if filterMorningID != "" && tomb.OriginMorningID != filterMorningID {
			continue
		}
		if !principal.IsAdmin() && !principal.CanReadChannel(string(tomb.ChannelID)) {
			continue
		}
		if !canViewScopeChannel(string(tomb.ChannelID)) {
			continue
		}
		addOrphan(tomb.ChannelID)
	}
	return localIDs, orphanIDs, excluded, activeChannels, len(localIDs) > 0 || len(orphanIDs) > 0, nil
}

func (s *Service) loadDirectoryStates(ctx context.Context, channels []model.Channel) map[base.ChannelID]model.ChannelDirectoryState {
	if len(channels) == 0 {
		return nil
	}
	if reader, ok := s.channels.(directoryStateReader); ok {
		if states, err := reader.BatchDirectoryStates(ctx, channels); err == nil {
			return states
		}
	}
	syncStates, err := s.store.AllChannelSyncStates(ctx)
	if err != nil {
		return nil
	}
	out := make(map[base.ChannelID]model.ChannelDirectoryState, len(channels))
	for _, ch := range channels {
		st := syncStates[ch.ID]
		status := model.DirectorySyncStatusIdle
		if st.LastAppliedSeq > 0 {
			status = model.DirectorySyncStatusSynced
		}
		var syncedAt *time.Time
		if !st.SyncedAt.IsZero() {
			t := st.SyncedAt.UTC()
			syncedAt = &t
		}
		out[ch.ID] = model.ChannelDirectoryState{
			Status:         status,
			LastSyncedAt:   syncedAt,
			OwnerMorningID: st.OwnerMorningID,
			SyncEpoch:      st.SyncEpoch,
			Seq:            st.LastAppliedSeq,
		}
	}
	return out
}

// DirectorySummary returns aggregated counts, channel breakdown, unified labels, pinned items,
// and pending merge suggestion count for the People & Groups secondary rail, scoped to authorized channels.
func (s *Service) DirectorySummary(ctx context.Context, principal *auth.Principal, collapsePersons bool, includeMembers bool) (model.DirectorySummary, error) {
	if principal == nil {
		return model.DirectorySummary{}, errors.ErrUnauthenticated
	}
	if principal.Kind == auth.InstanceLink {
		return model.DirectorySummary{}, errors.ErrPermissionDenied.New("Instance links cannot query the cross-channel directory")
	}
	localIDs, orphanIDs, _, activeChannels, found, err := s.resolveDirectoryChannels(ctx, principal, "", "")
	if err != nil {
		return model.DirectorySummary{}, err
	}
	if !found {
		return model.DirectorySummary{
			Channels: []model.DirectorySummaryChannel{},
			Labels:   []model.IdentityLabelSummary{},
			Pinned:   []model.DirectorySummaryPinned{},
		}, nil
	}
	onlineMap := make(map[base.ChannelID]bool, len(localIDs)+len(orphanIDs))
	if s.channels != nil {
		for _, id := range localIDs {
			onlineMap[id] = s.channels.IsOnline(id)
		}
		for _, id := range orphanIDs {
			if _, ok := onlineMap[id]; !ok {
				onlineMap[id] = s.channels.IsOnline(id)
			}
		}
	}
	summary, err := s.store.DirectorySummary(ctx, localIDs, orphanIDs, principal.IsAdmin(), collapsePersons, includeMembers, onlineMap)
	if err != nil {
		return model.DirectorySummary{}, err
	}
	dirStates := s.loadDirectoryStates(ctx, activeChannels)
	for i := range summary.Channels {
		if st, ok := dirStates[summary.Channels[i].ChannelID]; ok {
			summary.Channels[i].DirectoryStatus = st.Status
			summary.Channels[i].LastSyncedAt = st.LastSyncedAt
		}
	}
	return summary, nil
}

// SearchDirectory returns deduplicated people and groups across the caller's readable local and synced remote Channels
// plus valued orphaned identities, ordered by the requested sort mode and disclosing unsynced remote Channels in coverage.
func (s *Service) SearchDirectory(ctx context.Context, principal *auth.Principal, q model.DirectoryQuery, page model.Page) (model.DirectoryResult, error) {
	if principal == nil {
		return model.DirectoryResult{}, errors.ErrUnauthenticated
	}
	if principal.Kind == auth.InstanceLink {
		return model.DirectoryResult{}, errors.ErrPermissionDenied.New("Instance links cannot query the cross-channel directory")
	}
	if !model.ValidIdentityKind(q.Kind) || len(q.Keyword) > 4096 {
		return model.DirectoryResult{}, errors.ErrInvalidArgument
	}
	if !model.ValidDirectorySort(q.Sort) {
		return model.DirectoryResult{}, errors.ErrInvalidArgument.New("Invalid directory sort")
	}
	if !model.ValidArchiveReason(q.ArchiveReason) {
		return model.DirectoryResult{}, errors.ErrInvalidArgument.New("Invalid archive reason")
	}
	normLabels, err := model.NormalizeIdentityLabels(q.Labels)
	if err != nil {
		return model.DirectoryResult{}, err
	}
	if q.ChannelID != "" {
		if err := q.ChannelID.Validate(); err != nil {
			return model.DirectoryResult{}, err
		}
	}
	if q.MorningID != "" {
		if err := q.MorningID.Validate(); err != nil {
			return model.DirectoryResult{}, err
		}
	}
	if _, err := page.PageSize(); err != nil {
		return model.DirectoryResult{}, err
	}

	localIDs, orphanIDs, excluded, activeChannels, found, err := s.resolveDirectoryChannels(ctx, principal, q.ChannelID, q.MorningID)
	if err != nil {
		return model.DirectoryResult{}, err
	}
	dirStates := s.loadDirectoryStates(ctx, activeChannels)
	for i := range excluded {
		if st, ok := dirStates[excluded[i].ChannelID]; ok {
			excluded[i].DirectoryStatus = st.Status
		}
	}
	isAdmin := principal.IsAdmin()
	filter := model.DirectoryFilter{
		LocalChannelIDs:  localIDs,
		OrphanChannelIDs: orphanIDs,
		MorningID:        q.MorningID,
		ArchiveReason:    q.ArchiveReason,
		Kind:             q.Kind,
		Keyword:          q.Keyword,
		IncludeMembers:   q.IncludeMembers,
		Recorded:         q.Recorded,
		MatchNote:        isAdmin,
		Labels:           normLabels,
		CollapsePersons:  q.CollapsePersons,
		Sort:             model.NormalizeDirectorySort(q.Sort),
		StrangersOnly:    q.StrangersOnly,
		FriendsOnly:      q.FriendsOnly,
		Archived:         q.Archived,
		Pinned:           q.Pinned,
	}
	if page.After != "" {
		if _, err := model.DecodeCrossDirectoryCursor(page.After, filter); err != nil {
			return model.DirectoryResult{}, errors.ErrInvalidArgument
		}
	}
	if page.Before != "" && page.Before != model.KeyPageEnd {
		if _, err := model.DecodeCrossDirectoryCursor(page.Before, filter); err != nil {
			return model.DirectoryResult{}, errors.ErrInvalidArgument
		}
	}
	if !found {
		return model.DirectoryResult{
			Items:    []model.DirectoryEntry{},
			Total:    0,
			Coverage: model.DirectoryCoverage{ExcludedChannels: excluded},
			Filter:   filter,
		}, nil
	}

	items, total, err := s.store.SearchDirectoryWithTotal(ctx, filter, page)
	if err != nil {
		return model.DirectoryResult{}, err
	}
	for i := range items {
		if !isAdmin {
			items[i].NotePreview = ""
		}
		if s.channels != nil {
			items[i].ChannelOnline = s.channels.IsOnline(items[i].ChannelID)
		}
		if st, ok := dirStates[items[i].ChannelID]; ok {
			items[i].DirectoryStatus = st.Status
			items[i].LastSyncedAt = st.LastSyncedAt
		}
	}
	return model.DirectoryResult{
		Items:    items,
		Total:    total,
		Coverage: model.DirectoryCoverage{ExcludedChannels: excluded},
		Filter:   filter,
	}, nil
}
