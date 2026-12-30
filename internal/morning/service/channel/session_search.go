package channel

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	defaultSessionSearchLimit        = 50
	maxSessionSearchLimit            = 100
	maxSessionSearchQueryBytes       = 4096
	sessionSearchOnlinePageLimit     = 100
	sessionSearchOnlineFetchTimeout  = 3 * time.Second
	sessionSearchOnlineResolveCap    = 10
	sessionSearchResolvePerTargetCap = 3
)

type sessionSearchCandidate struct {
	item       model.SessionSearchItem
	matchRank  int
	sourceRank int
}

func sessionSearchSourcePriority(source string) int {
	switch source {
	case model.SessionSearchSourceOnline:
		return 0
	case model.SessionSearchSourceBackup:
		return 1
	default:
		return 2
	}
}

func sessionKindFromIDs(groupID, contactID string) string {
	if groupID != "" {
		return model.IdentityKindGroup
	}
	if contactID != "" {
		return model.IdentityKindContact
	}
	return ""
}

func sessionMatchRank(qLower, id, name, remark, content string) (int, bool) {
	if qLower == "" {
		return 0, true
	}
	idLower := strings.ToLower(id)
	nameLower := strings.ToLower(name)
	remarkLower := strings.ToLower(remark)
	contentLower := strings.ToLower(content)
	if idLower == qLower || nameLower == qLower {
		return 0, true
	}
	if strings.HasPrefix(nameLower, qLower) || strings.HasPrefix(remarkLower, qLower) || strings.HasPrefix(idLower, qLower) {
		return 1, true
	}
	if strings.Contains(nameLower, qLower) || strings.Contains(remarkLower, qLower) || strings.Contains(idLower, qLower) {
		return 2, true
	}
	if strings.Contains(contentLower, qLower) {
		return 3, true
	}
	return 4, false
}

func mergeSessionCandidate(byID map[string]*sessionSearchCandidate, item model.SessionSearchItem, matchRank int) {
	if item.ID == "" {
		return
	}
	srcRank := sessionSearchSourcePriority(item.Source)
	existing, ok := byID[item.ID]
	if !ok {
		byID[item.ID] = &sessionSearchCandidate{
			item:       item,
			matchRank:  matchRank,
			sourceRank: srcRank,
		}
		return
	}
	if matchRank < existing.matchRank {
		existing.matchRank = matchRank
	}
	if srcRank < existing.sourceRank {
		existing.sourceRank = srcRank
		existing.item.Source = item.Source
		if item.Name != "" {
			existing.item.Name = item.Name
		}
		if item.Content != "" {
			existing.item.Content = item.Content
		}
	} else {
		if existing.item.Name == "" && item.Name != "" {
			existing.item.Name = item.Name
		}
		if existing.item.Content == "" && item.Content != "" {
			existing.item.Content = item.Content
		}
	}
	if existing.item.Remark == "" && item.Remark != "" {
		existing.item.Remark = item.Remark
	}
	if existing.item.Kind == "" && item.Kind != "" {
		existing.item.Kind = item.Kind
	}
	if item.LastMessageTime.After(existing.item.LastMessageTime) {
		existing.item.LastMessageTime = item.LastMessageTime
	}
}

func identityMapKey(kind, sourceID string) string {
	return kind + "\x00" + sourceID
}

func recordIdentitySession(mapped map[string][]string, groupID, contactID, sessionID string) {
	if sessionID == "" {
		return
	}
	if groupID != "" {
		key := identityMapKey(model.IdentityKindGroup, groupID)
		mapped[key] = appendUniqueString(mapped[key], sessionID)
		return
	}
	if contactID != "" {
		key := identityMapKey(model.IdentityKindContact, contactID)
		mapped[key] = appendUniqueString(mapped[key], sessionID)
	}
}

func (s *Service) remoteSearchSessions(ctx context.Context, id base.ChannelID, q string, limit int) (model.SessionSearchResult, error) {
	query := url.Values{}
	if q != "" {
		query.Set("q", q)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	var payload struct {
		Items []struct {
			ID              string    `json:"id"`
			Name            string    `json:"name"`
			Remark          string    `json:"remark"`
			Kind            string    `json:"kind"`
			LastMessageTime time.Time `json:"lastMessageTime"`
			Content         string    `json:"content"`
			Source          string    `json:"source"`
		} `json:"items"`
		Total   *int64 `json:"total"`
		HasMore bool   `json:"hasMore"`
	}
	if err := s.remoteJSON(ctx, id, remotePath(id, "sessions", "search"), query, &payload); err != nil {
		return model.SessionSearchResult{}, err
	}
	items := make([]model.SessionSearchItem, 0, len(payload.Items))
	for _, row := range payload.Items {
		if row.ID == "" {
			continue
		}
		source := cmp.Or(row.Source, model.SessionSearchSourceOnline)
		items = append(items, model.SessionSearchItem{
			ID:              row.ID,
			Name:            row.Name,
			Remark:          row.Remark,
			Kind:            row.Kind,
			LastMessageTime: row.LastMessageTime,
			Content:         row.Content,
			Source:          source,
		})
	}
	return model.SessionSearchResult{
		Items:   items,
		Total:   payload.Total,
		HasMore: payload.HasMore,
	}, nil
}

// SearchSessions performs lightweight single-channel session lookup across backup sessions, L1 directory contacts/groups,
// and a bounded online first-page fallback when local results are empty or insufficient.
func (s *Service) SearchSessions(ctx context.Context, id base.ChannelID, q string, limit int) (model.SessionSearchResult, error) {
	if err := id.Validate(); err != nil {
		return model.SessionSearchResult{}, err
	}
	if limit == 0 {
		limit = defaultSessionSearchLimit
	}
	if limit < 1 || limit > maxSessionSearchLimit || len(q) > maxSessionSearchQueryBytes {
		return model.SessionSearchResult{}, errors.ErrInvalidArgument
	}
	_, remote, err := s.remoteRow(ctx, id)
	if err != nil {
		return model.SessionSearchResult{}, err
	}
	qTrim := strings.TrimSpace(q)
	if remote {
		if res, rErr := s.remoteSearchSessions(ctx, id, qTrim, limit); rErr == nil {
			return res, nil
		}
	}

	qLower := strings.ToLower(qTrim)
	byID := make(map[string]*sessionSearchCandidate, limit)
	mappedIdentities := make(map[string][]string)

	var backupHasMore bool
	var backupHandle *database.Handle
	var backupIdx db.BackupIndexState
	var releaseBackup func()

	if !remote && s.backups != nil {
		if e, release, bErr := s.backups.read(ctx, id); bErr == nil {
			backupHandle = e.handle
			releaseBackup = release
			defer releaseBackup()

			backupRows, more, sErr := db.SearchBackupSessions(ctx, backupHandle, id, qTrim, limit)
			if sErr == nil {
				backupHasMore = more
				for _, sess := range backupRows {
					rank, ok := sessionMatchRank(qLower, sess.ID, sess.Name, "", sess.Content)
					if !ok {
						rank = 2
					}
					recordIdentitySession(mappedIdentities, sess.GroupID, sess.ContactID, sess.ID)
					mergeSessionCandidate(byID, model.SessionSearchItem{
						ID:              sess.ID,
						Name:            sess.Name,
						Kind:            sessionKindFromIDs(sess.GroupID, sess.ContactID),
						LastMessageTime: sess.LastMessageTime,
						Content:         sess.Content,
						Source:          model.SessionSearchSourceBackup,
					}, rank)
				}
			}
			if probed, pErr := db.ProbeBackupIndexes(ctx, backupHandle); pErr == nil {
				backupIdx = probed
			}
		}
	}

	var onlineClient *channelclient.Client
	var onlineHasMore bool
	if !remote {
		if client, cErr := s.GetClient(id); cErr == nil {
			onlineClient = client
			needOnline := qTrim == "" || len(byID) < limit
			if needOnline {
				onlineLimit := limit
				if qTrim != "" {
					onlineLimit = sessionSearchOnlinePageLimit
				}
				fetchCtx, cancel := context.WithTimeout(ctx, sessionSearchOnlineFetchTimeout)
				if model.ToolCallerFrom(fetchCtx).Kind == "" {
					fetchCtx = model.WithToolCaller(fetchCtx, "internal", "session.search")
				}
				page, lErr := client.ListSessions(fetchCtx, "", "", channelclient.SessionFilter{}, onlineLimit)
				cancel()
				if lErr == nil {
					onlineHasMore = page.Pagination.HasMoreAfter
					for _, raw := range page.Items {
						sess, vErr := SessionValue(raw, id)
						if vErr != nil {
							continue
						}
						recordIdentitySession(mappedIdentities, sess.GroupID, sess.ContactID, sess.ID)
						rank, ok := sessionMatchRank(qLower, sess.ID, sess.Name, "", sess.Content)
						if !ok {
							continue
						}
						mergeSessionCandidate(byID, model.SessionSearchItem{
							ID:              sess.ID,
							Name:            sess.Name,
							Kind:            sessionKindFromIDs(sess.GroupID, sess.ContactID),
							LastMessageTime: sess.LastMessageTime,
							Content:         sess.Content,
							Source:          model.SessionSearchSourceOnline,
						}, rank)
					}
				}
			}
		}
	}

	var dirHasMore bool
	if s.store != nil {
		dirItems, dirTotal, dErr := s.store.SearchDirectoryWithTotal(ctx, model.DirectoryFilter{
			LocalChannelIDs: []base.ChannelID{id},
			Keyword:         qTrim,
			IncludeMembers:  false,
			CollapsePersons: false,
			MatchNote:       false,
			Sort:            model.DirectorySortActivity,
		}, model.Page{Limit: limit})
		if dErr == nil {
			dirHasMore = dirTotal > len(dirItems)
			var warmTargets map[model.SessionTargetKey][]model.Session
			if s.sessionCatalog != nil && len(dirItems) > 0 {
				queries := make([]model.SessionTargetQuery, 0, len(dirItems))
				for _, entry := range dirItems {
					if entry.SourceID != "" && (entry.Kind == model.IdentityKindGroup || entry.Kind == model.IdentityKindContact) {
						queries = append(queries, model.SessionTargetQuery{Kind: entry.Kind, SourceID: entry.SourceID})
					}
				}
				if resolved, _, ok := s.sessionCatalog.LookupTargets(id, queries); ok {
					warmTargets = resolved
				}
			}

			type unresolvedDirEntry struct {
				entry model.DirectoryEntry
				rank  int
			}
			var unresolved []unresolvedDirEntry

			for _, entry := range dirItems {
				if entry.SourceID == "" || (entry.Kind != model.IdentityKindGroup && entry.Kind != model.IdentityKindContact) {
					continue
				}
				rank, ok := sessionMatchRank(qLower, entry.SourceID, entry.Name, entry.Remark, "")
				if !ok {
					rank = 2
				}
				var lastTime time.Time
				if entry.LastActivityAt != nil {
					lastTime = *entry.LastActivityAt
				}

				resolvedIDs := mappedIdentities[identityMapKey(entry.Kind, entry.SourceID)]
				if len(resolvedIDs) == 0 && warmTargets != nil {
					for _, sess := range warmTargets[model.SessionTargetKey{Kind: entry.Kind, SourceID: entry.SourceID}] {
						resolvedIDs = appendUniqueString(resolvedIDs, sess.ID)
						mergeSessionCandidate(byID, model.SessionSearchItem{
							ID:              sess.ID,
							Name:            cmp.Or(sess.Name, entry.Name),
							Remark:          entry.Remark,
							Kind:            entry.Kind,
							LastMessageTime: sess.LastMessageTime,
							Source:          model.SessionSearchSourceOnline,
						}, rank)
					}
				}
				if len(resolvedIDs) == 0 && backupHandle != nil {
					if bSessions, idxPending, bErr := db.BackupSessionsForIdentity(ctx, backupHandle, backupIdx, id, entry.Kind, entry.SourceID, sessionSearchResolvePerTargetCap); bErr == nil && !idxPending {
						for _, sess := range bSessions {
							resolvedIDs = appendUniqueString(resolvedIDs, sess.ID)
							mergeSessionCandidate(byID, model.SessionSearchItem{
								ID:              sess.ID,
								Name:            cmp.Or(sess.Name, entry.Name),
								Remark:          entry.Remark,
								Kind:            entry.Kind,
								LastMessageTime: sess.LastMessageTime,
								Content:         sess.Content,
								Source:          model.SessionSearchSourceBackup,
							}, rank)
						}
					}
				}
				if len(resolvedIDs) > 0 {
					for _, sid := range resolvedIDs {
						mergeSessionCandidate(byID, model.SessionSearchItem{
							ID:              sid,
							Name:            entry.Name,
							Remark:          entry.Remark,
							Kind:            entry.Kind,
							LastMessageTime: lastTime,
							Source:          model.SessionSearchSourceDirectory,
						}, rank)
					}
					continue
				}
				if onlineClient != nil && qTrim != "" && len(unresolved) < sessionSearchOnlineResolveCap {
					unresolved = append(unresolved, unresolvedDirEntry{entry: entry, rank: rank})
				}
			}

			if len(unresolved) > 0 && onlineClient != nil {
				resolveCtx, cancel := context.WithTimeout(ctx, sessionSearchOnlineFetchTimeout)
				if model.ToolCallerFrom(resolveCtx).Kind == "" {
					resolveCtx = model.WithToolCaller(resolveCtx, "internal", "session.search")
				}
				var mu sync.Mutex
				eg, egCtx := errgroup.WithContext(resolveCtx)
				eg.SetLimit(onlineSessionFilterConcurrency)
				for _, target := range unresolved {
					entry := target.entry
					rank := target.rank
					filterRaw := targetFilterString(entry.Kind, entry.SourceID)
					if filterRaw != "" && s.validateSessionFilter(id, filterRaw) == nil {
						parsedFilter, pErr := channelclient.ParseSessionFilter(filterRaw)
						if pErr != nil {
							continue
						}
						eg.Go(func() error {
							page, lErr := onlineClient.ListSessions(egCtx, "", "", parsedFilter, sessionSearchResolvePerTargetCap)
							if lErr != nil {
								return nil
							}
							var matched []model.Session
							for _, raw := range page.Items {
								sess, vErr := SessionValue(raw, id)
								if vErr != nil || !sessionMatchesIdentityTarget(sess, entry.Kind, entry.SourceID) {
									continue
								}
								matched = append(matched, sess)
							}
							if len(matched) == 0 {
								return nil
							}
							mu.Lock()
							for _, sess := range matched {
								mergeSessionCandidate(byID, model.SessionSearchItem{
									ID:              sess.ID,
									Name:            cmp.Or(sess.Name, entry.Name),
									Remark:          entry.Remark,
									Kind:            entry.Kind,
									LastMessageTime: sess.LastMessageTime,
									Content:         sess.Content,
									Source:          model.SessionSearchSourceOnline,
								}, rank)
							}
							mu.Unlock()
							return nil
						})
					} else if s.declares(id, channelclient.ToolSessionGet) {
						eg.Go(func() error {
							raw, gErr := onlineClient.GetSession(egCtx, entry.SourceID)
							if gErr != nil {
								return nil
							}
							sess, vErr := SessionValue(raw, id)
							if vErr != nil || !sessionMatchesIdentityTarget(sess, entry.Kind, entry.SourceID) {
								return nil
							}
							mu.Lock()
							mergeSessionCandidate(byID, model.SessionSearchItem{
								ID:              sess.ID,
								Name:            cmp.Or(sess.Name, entry.Name),
								Remark:          entry.Remark,
								Kind:            entry.Kind,
								LastMessageTime: sess.LastMessageTime,
								Content:         sess.Content,
								Source:          model.SessionSearchSourceOnline,
							}, rank)
							mu.Unlock()
							return nil
						})
					}
				}
				_ = eg.Wait()
				cancel()
			}
		}
	}

	candidates := make([]*sessionSearchCandidate, 0, len(byID))
	for _, cand := range byID {
		candidates = append(candidates, cand)
	}
	slices.SortFunc(candidates, func(a, b *sessionSearchCandidate) int {
		if qTrim != "" && a.matchRank != b.matchRank {
			return cmp.Compare(a.matchRank, b.matchRank)
		}
		aZero, bZero := a.item.LastMessageTime.IsZero(), b.item.LastMessageTime.IsZero()
		if aZero != bZero {
			if aZero {
				return 1
			}
			return -1
		}
		if !aZero && !a.item.LastMessageTime.Equal(b.item.LastMessageTime) {
			if a.item.LastMessageTime.After(b.item.LastMessageTime) {
				return -1
			}
			return 1
		}
		if a.sourceRank != b.sourceRank {
			return cmp.Compare(a.sourceRank, b.sourceRank)
		}
		return cmp.Compare(a.item.ID, b.item.ID)
	})

	anySourceTruncated := backupHasMore || dirHasMore || onlineHasMore
	hasMore := len(candidates) > limit || anySourceTruncated
	var total *int64
	if !anySourceTruncated {
		n := int64(len(candidates))
		total = &n
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	items := make([]model.SessionSearchItem, 0, len(candidates))
	for _, cand := range candidates {
		items = append(items, cand.item)
	}
	return model.SessionSearchResult{
		Items:   items,
		Total:   total,
		HasMore: hasMore,
	}, nil
}
