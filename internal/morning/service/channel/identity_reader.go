package channel

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

const (
	maxOnlineSessionFetches       = 12
	onlineMessageFetchConcurrency = 4
	maxOnlineMessagePages         = 20
	onlineStatsCacheTTL           = 60 * time.Second
	onlineStatsCacheMaxItems      = 4096
)

type identityStatsCacheKey struct {
	channelID base.ChannelID
	kind      string
	sourceID  string
}

type identityStatsCacheEntry struct {
	count     int64
	approx    bool
	fetchedAt time.Time
}

type identityStatsCache struct {
	mu      sync.RWMutex
	entries map[identityStatsCacheKey]identityStatsCacheEntry
	gen     map[base.ChannelID]uint64
}

func newIdentityStatsCache() *identityStatsCache {
	return &identityStatsCache{
		entries: make(map[identityStatsCacheKey]identityStatsCacheEntry),
		gen:     make(map[base.ChannelID]uint64),
	}
}

func (c *identityStatsCache) Invalidate(channelID base.ChannelID, sessionID, groupID, contactID, senderID string) {
	if c == nil || channelID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == nil {
		c.gen = make(map[base.ChannelID]uint64)
	}
	c.gen[channelID]++
	if len(c.entries) == 0 {
		return
	}
	if (sessionID == "" && groupID == "" && contactID == "" && senderID == "") || (groupID == "" && contactID == "") {
		for k := range c.entries {
			if k.channelID == channelID {
				delete(c.entries, k)
			}
		}
		return
	}
	if groupID != "" {
		delete(c.entries, identityStatsCacheKey{channelID: channelID, kind: model.IdentityKindGroup, sourceID: groupID})
	}
	if contactID != "" {
		delete(c.entries, identityStatsCacheKey{channelID: channelID, kind: model.IdentityKindContact, sourceID: contactID})
	}
	if senderID != "" {
		delete(c.entries, identityStatsCacheKey{channelID: channelID, kind: model.IdentityKindContact, sourceID: senderID})
	}
}

func (c *identityStatsCache) Get(channelID base.ChannelID, kind, sourceID string) (identityStatsCacheEntry, uint64, bool) {
	if c == nil || channelID == "" || sourceID == "" {
		return identityStatsCacheEntry{}, 0, false
	}
	c.mu.RLock()
	gen := c.gen[channelID]
	entry, ok := c.entries[identityStatsCacheKey{channelID: channelID, kind: kind, sourceID: sourceID}]
	c.mu.RUnlock()
	if !ok || time.Since(entry.fetchedAt) >= onlineStatsCacheTTL {
		return identityStatsCacheEntry{}, gen, false
	}
	return entry, gen, true
}

func (c *identityStatsCache) Set(channelID base.ChannelID, kind, sourceID string, count int64, approx bool, startGen uint64) {
	if c == nil || channelID == "" || sourceID == "" {
		return
	}
	c.mu.Lock()
	if c.gen[channelID] != startGen {
		c.mu.Unlock()
		return
	}
	if c.entries == nil {
		c.entries = make(map[identityStatsCacheKey]identityStatsCacheEntry)
	}
	if len(c.entries) >= onlineStatsCacheMaxItems {
		clear(c.entries)
	}
	c.entries[identityStatsCacheKey{channelID: channelID, kind: kind, sourceID: sourceID}] = identityStatsCacheEntry{
		count:     count,
		approx:    approx,
		fetchedAt: time.Now(),
	}
	c.mu.Unlock()
}

// IdentitySessionIDs resolves session IDs for one account using backup-only or backup-first with online fallback.
func (s *Service) IdentitySessionIDs(ctx context.Context, req model.IdentitySessionIDsRequest) (model.IdentitySessionIDsResult, error) {
	var res model.IdentitySessionIDsResult
	var sessionIDs []string
	var idxPending bool
	exists, readErr := s.ReadBackup(ctx, req.ChannelID, func(h *database.Handle, idx db.BackupIndexState) error {
		var err error
		sessionIDs, idxPending, err = db.BackupSessionIDsForIdentity(ctx, h, idx, req.ChannelID, req.Kind, req.SourceID)
		return err
	})
	if readErr != nil {
		return res, readErr
	}
	if !exists {
		res.Coverage.Unbacked = true
		if req.BackupOnly {
			return res, nil
		}
		if s.IsOnline(req.ChannelID) {
			targetKey := model.SessionTargetKey{Kind: req.Kind, SourceID: req.SourceID}
			resolved, complete, onlineErr := s.ResolveIdentitySessionsOnline(ctx, req.ChannelID, []model.SessionTargetQuery{
				{Kind: req.Kind, SourceID: req.SourceID},
			})
			for _, sess := range resolved[targetKey] {
				res.SessionIDs = append(res.SessionIDs, sess.ID)
			}
			if onlineErr != nil || !complete {
				res.Coverage.UnknownBindings = true
			}
		} else {
			res.Coverage.UnknownBindings = true
		}
		return res, nil
	}
	if idxPending {
		res.Coverage.IndexPending = true
		res.Coverage.UnknownBindings = true
		return res, nil
	}
	res.SessionIDs = sessionIDs
	return res, nil
}

func shouldReplaceIdentitySession(existing, cand model.IdentitySessionItem) bool {
	existingNull := existing.LastMessageTime == nil || existing.LastMessageTime.IsZero()
	candNull := cand.LastMessageTime == nil || cand.LastMessageTime.IsZero()
	if candNull != existingNull {
		return !candNull
	}
	if !candNull && !cand.LastMessageTime.Equal(*existing.LastMessageTime) {
		return cand.LastMessageTime.After(*existing.LastMessageTime)
	}
	return existing.FromBackup && !cand.FromBackup
}

func compareIdentitySessionItemDesc(a, b model.IdentitySessionItem) int {
	aNull := a.LastMessageTime == nil || a.LastMessageTime.IsZero()
	bNull := b.LastMessageTime == nil || b.LastMessageTime.IsZero()
	if aNull != bNull {
		if aNull {
			return 1
		}
		return -1
	}
	if !aNull && !a.LastMessageTime.Equal(*b.LastMessageTime) {
		if a.LastMessageTime.After(*b.LastMessageTime) {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(string(a.ChannelID), string(b.ChannelID)); c != 0 {
		return c
	}
	return cmp.Compare(a.SessionID, b.SessionID)
}

// IdentitySessions merges read-only local backup sessions and online sessions for one channel account.
func (s *Service) IdentitySessions(ctx context.Context, req model.IdentitySessionsRequest) (model.IdentityChannelSessionsResult, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	var res model.IdentityChannelSessionsResult
	var bRows []model.Session
	var idxPending bool
	exists, readErr := s.ReadBackup(ctx, req.ChannelID, func(h *database.Handle, idx db.BackupIndexState) error {
		var err error
		bRows, idxPending, err = db.BackupSessionsForIdentity(ctx, h, idx, req.ChannelID, req.Kind, req.SourceID, limit)
		return err
	})
	if readErr != nil {
		return res, readErr
	}

	indexByID := make(map[string]int)
	addSession := func(sess model.Session, fromBackup bool) {
		kind := "dm"
		if sess.GroupID != "" {
			kind = "group"
		}
		var lmt *time.Time
		if !sess.LastMessageTime.IsZero() {
			t := sess.LastMessageTime.UTC()
			lmt = &t
		}
		cand := model.IdentitySessionItem{
			SessionURI:      uri.FormatSessionURI(string(req.ChannelID), sess.ID),
			ChannelID:       req.ChannelID,
			ChannelType:     req.ChannelType,
			SessionID:       sess.ID,
			Name:            cmp.Or(sess.Name, req.Name, sess.ID),
			AvatarURL:       cmp.Or(sess.AvatarURL, req.AvatarURL),
			Kind:            kind,
			LastMessageTime: lmt,
			Content:         sess.Content,
			FromBackup:      fromBackup,
			ViaAccountURI:   req.IdentityURI,
		}
		if idx, found := indexByID[sess.ID]; found {
			if shouldReplaceIdentitySession(res.Items[idx], cand) {
				res.Items[idx] = cand
			}
			return
		}
		indexByID[sess.ID] = len(res.Items)
		res.Items = append(res.Items, cand)
	}

	isOnline := s.IsOnline(req.ChannelID)
	if !exists {
		if !isOnline {
			res.Coverage.Unbacked = true
		}
	} else if idxPending {
		res.Coverage.IndexPending = true
	} else {
		for _, r := range bRows {
			addSession(r, true)
		}
	}

	if isOnline {
		onlineRows, complete, onlineErr := s.ListIdentitySessionsOnline(ctx, req.ChannelID, req.Kind, req.SourceID, limit)
		for _, sess := range onlineRows {
			addSession(sess, false)
		}
		if onlineErr != nil {
			res.Coverage.Unavailable = true
		} else {
			if !exists {
				res.Coverage.Live = true
			}
			if !complete {
				res.Coverage.Incomplete = true
			}
		}
	}

	slices.SortFunc(res.Items, compareIdentitySessionItemDesc)
	if len(res.Items) > limit {
		res.Items = res.Items[:limit]
	}
	return res, nil
}

type resolvedIdentitySession struct {
	sessionID       string
	senderID        string
	sessionKind     string
	sessionName     string
	lastMessageTime time.Time
}

func sortResolvedIdentitySessions(list []resolvedIdentitySession) {
	slices.SortFunc(list, func(a, b resolvedIdentitySession) int {
		aZero, bZero := a.lastMessageTime.IsZero(), b.lastMessageTime.IsZero()
		if aZero != bZero {
			if aZero {
				return 1
			}
			return -1
		}
		if !aZero && !a.lastMessageTime.Equal(b.lastMessageTime) {
			if a.lastMessageTime.After(b.lastMessageTime) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.sessionID, b.sessionID)
	})
}

func (s *Service) resolveIdentityOnlineCandidates(
	ctx context.Context,
	channelID base.ChannelID,
	kind, sourceID, fallbackName string,
	wantDirect, wantCommonGroups bool,
	commonGroups []model.EntityGroupRef,
) (direct []resolvedIdentitySession, commonGroup []resolvedIdentitySession, complete bool, err error) {
	seenSess := make(map[string]bool)
	if kind == model.IdentityKindGroup {
		if !wantDirect {
			return nil, nil, true, nil
		}
		resolved, comp, sErr := s.ResolveIdentitySessionsOnline(ctx, channelID, []model.SessionTargetQuery{
			{Kind: model.IdentityKindGroup, SourceID: sourceID},
		})
		if sErr != nil {
			return nil, nil, false, sErr
		}
		for _, sess := range resolved[model.SessionTargetKey{Kind: model.IdentityKindGroup, SourceID: sourceID}] {
			if seenSess[sess.ID] {
				continue
			}
			seenSess[sess.ID] = true
			direct = append(direct, resolvedIdentitySession{
				sessionID:       sess.ID,
				senderID:        "",
				sessionKind:     "group",
				sessionName:     cmp.Or(sess.Name, fallbackName),
				lastMessageTime: sess.LastMessageTime,
			})
		}
		return direct, nil, comp, nil
	}

	targets := make([]model.SessionTargetQuery, 0, 1+len(commonGroups))
	groupNames := make(map[string]string, len(commonGroups))
	if wantDirect {
		targets = append(targets, model.SessionTargetQuery{Kind: model.IdentityKindContact, SourceID: sourceID})
	}
	if wantCommonGroups {
		for _, grp := range commonGroups {
			if grp.ID == "" {
				continue
			}
			if _, exists := groupNames[grp.ID]; !exists {
				groupNames[grp.ID] = grp.Name
				targets = append(targets, model.SessionTargetQuery{Kind: model.IdentityKindGroup, SourceID: grp.ID})
			} else if groupNames[grp.ID] == "" && grp.Name != "" {
				groupNames[grp.ID] = grp.Name
			}
		}
	}
	if len(targets) == 0 {
		return nil, nil, true, nil
	}
	resolved, comp, sErr := s.ResolveIdentitySessionsOnline(ctx, channelID, targets)
	if sErr != nil {
		return nil, nil, false, sErr
	}
	if wantDirect {
		for _, sess := range resolved[model.SessionTargetKey{Kind: model.IdentityKindContact, SourceID: sourceID}] {
			if seenSess[sess.ID] {
				continue
			}
			seenSess[sess.ID] = true
			direct = append(direct, resolvedIdentitySession{
				sessionID:       sess.ID,
				senderID:        "",
				sessionKind:     "dm",
				sessionName:     cmp.Or(sess.Name, fallbackName),
				lastMessageTime: sess.LastMessageTime,
			})
		}
	}
	if wantCommonGroups {
		for _, t := range targets {
			if t.Kind != model.IdentityKindGroup {
				continue
			}
			gName := groupNames[t.SourceID]
			for _, gs := range resolved[model.SessionTargetKey{Kind: model.IdentityKindGroup, SourceID: t.SourceID}] {
				if seenSess[gs.ID] {
					continue
				}
				seenSess[gs.ID] = true
				commonGroup = append(commonGroup, resolvedIdentitySession{
					sessionID:       gs.ID,
					senderID:        sourceID,
					sessionKind:     "group",
					sessionName:     cmp.Or(gs.Name, gName),
					lastMessageTime: gs.LastMessageTime,
				})
			}
		}
	}
	return direct, commonGroup, comp, nil
}

func nthNewestMessageTime(rows []db.BackupMessageRow, n int) time.Time {
	slices.SortFunc(rows, func(a, b db.BackupMessageRow) int {
		if a.Message.Time.After(b.Message.Time) {
			return -1
		}
		if a.Message.Time.Before(b.Message.Time) {
			return 1
		}
		return 0
	})
	return rows[n-1].Message.Time
}

func canPruneOnlineCandidates(collected []db.BackupMessageRow, need int, remaining []resolvedIdentitySession) bool {
	if len(remaining) == 0 || len(collected) < need {
		return false
	}
	watermark := nthNewestMessageTime(collected, need)
	for _, cand := range remaining {
		if cand.lastMessageTime.IsZero() || !cand.lastMessageTime.Before(watermark) {
			return false
		}
	}
	return true
}

func (s *Service) fetchOnlineSessionMessages(
	ctx context.Context,
	channelID base.ChannelID,
	sessionID string,
	senderID string,
	sKind string,
	sName string,
	endBound string,
	afterKey *db.BackupMessageCursorKey,
	need int,
) ([]db.BackupMessageRow, bool, bool, error) {
	before := "END"
	seenMsg := make(map[string]bool)
	seenCursors := make(map[string]bool)
	collected := make([]db.BackupMessageRow, 0, min(need, 64))
	hadSuccess := false
	incomplete := false

	for pageIdx := range maxOnlineMessagePages {
		remaining := need - len(collected)
		var pageLimit int
		if remaining > 0 {
			pageLimit = min(remaining+1, 500)
			if afterKey != nil && pageLimit < 50 {
				pageLimit = 50
			}
		} else {
			pageLimit = min(max(need, 50), 500)
		}
		page, err := s.ListMessagesReadOnly(ctx, channelID, model.MessageQuery{
			SessionID: sessionID,
			SenderID:  senderID,
			End:       endBound,
			Before:    before,
			Limit:     pageLimit,
		})
		if err != nil {
			if hadSuccess {
				return collected, true, true, nil
			}
			return nil, false, false, err
		}
		hadSuccess = true
		for _, m := range page.Items {
			if senderID != "" && m.SenderID != senderID {
				continue
			}
			if afterKey != nil && !db.BackupMessageStrictlyAfterDesc(m, *afterKey) {
				continue
			}
			if seenMsg[m.ID] {
				continue
			}
			seenMsg[m.ID] = true
			collected = append(collected, db.BackupMessageRow{
				Message:     m,
				SessionKind: sKind,
				SessionName: cmp.Or(m.SessionName, sName),
			})
		}
		if len(collected) >= need {
			if len(page.Items) == 0 {
				break
			}
			boundaryTime := nthNewestMessageTime(collected, need)
			pageMinTime := page.Items[0].Time
			for _, m := range page.Items[1:] {
				if m.Time.Before(pageMinTime) {
					pageMinTime = m.Time
				}
			}
			if pageMinTime.Before(boundaryTime) {
				break
			}
		}
		if !page.Pagination.HasMoreBefore {
			break
		}
		nextBefore := page.Pagination.BeforeCursor
		if nextBefore == "" || nextBefore == before || seenCursors[nextBefore] {
			incomplete = true
			break
		}
		seenCursors[nextBefore] = true
		before = nextBefore
		if pageIdx == maxOnlineMessagePages-1 {
			incomplete = true
		}
	}
	return collected, hadSuccess, incomplete, nil
}

func (s *Service) fetchAccountOnlineMessages(
	ctx context.Context,
	req model.IdentityMessagesRequest,
	sessionKind string,
	endBound string,
	afterKey *db.BackupMessageCursorKey,
	needPerSession int,
) (rows []db.BackupMessageRow, msgFetchSucceeded bool, anyErr bool, anyIncomplete bool) {
	if req.Kind == model.IdentityKindGroup && sessionKind == "dm" {
		return nil, false, false, false
	}
	wantDirect := req.Kind == model.IdentityKindGroup || sessionKind == "all" || sessionKind == "dm"
	wantCommonGroups := req.Kind != model.IdentityKindGroup && (sessionKind == "all" || sessionKind == "group")

	direct, commonGroup, complete, sErr := s.resolveIdentityOnlineCandidates(
		ctx,
		req.ChannelID,
		req.Kind,
		req.SourceID,
		req.Name,
		wantDirect,
		wantCommonGroups,
		req.CommonGroups,
	)
	if sErr != nil {
		return nil, false, true, false
	}
	if !complete {
		anyIncomplete = true
	}

	candidates := make([]resolvedIdentitySession, 0, len(direct)+len(commonGroup))
	candidates = append(candidates, direct...)
	candidates = append(candidates, commonGroup...)
	if len(candidates) == 0 {
		return nil, false, false, anyIncomplete
	}

	sortResolvedIdentitySessions(candidates)

	fetchCap := min(len(candidates), maxOnlineSessionFetches)
	fetchedCount := 0
	pruned := false

	type batchResult struct {
		fetched []db.BackupMessageRow
		ok      bool
		inc     bool
		err     error
	}

	for start := 0; start < fetchCap; start += onlineMessageFetchConcurrency {
		if start > 0 && canPruneOnlineCandidates(rows, needPerSession, candidates[start:]) {
			pruned = true
			break
		}
		end := min(start+onlineMessageFetchConcurrency, fetchCap)
		batch := candidates[start:end]
		results := make([]batchResult, len(batch))
		var eg errgroup.Group
		for i, cand := range batch {
			idx := i
			c := cand
			eg.Go(func() error {
				fetched, ok, inc, mErr := s.fetchOnlineSessionMessages(
					ctx,
					req.ChannelID,
					c.sessionID,
					c.senderID,
					c.sessionKind,
					c.sessionName,
					endBound,
					afterKey,
					needPerSession,
				)
				results[idx] = batchResult{fetched: fetched, ok: ok, inc: inc, err: mErr}
				return nil
			})
		}
		_ = eg.Wait()
		fetchedCount = end
		for _, r := range results {
			if r.err != nil {
				anyErr = true
				continue
			}
			if r.ok {
				msgFetchSucceeded = true
			}
			if r.inc {
				anyIncomplete = true
			}
			rows = append(rows, r.fetched...)
		}
	}

	if fetchedCount < len(candidates) && !pruned {
		if !canPruneOnlineCandidates(rows, needPerSession, candidates[fetchedCount:]) {
			anyIncomplete = true
		}
	}

	return rows, msgFetchSucceeded, anyErr, anyIncomplete
}

func identityMessageItemFromRow(r db.BackupMessageRow, channelType, viaAccountURI string) model.IdentityMessageItem {
	m := r.Message
	return model.IdentityMessageItem{
		MessageURI:    uri.FormatMessageURI(string(m.ChannelID), m.SessionID, m.ID),
		ChannelID:     m.ChannelID,
		ChannelType:   channelType,
		SessionID:     m.SessionID,
		SessionName:   cmp.Or(r.SessionName, m.SessionName),
		SessionKind:   r.SessionKind,
		MessageID:     m.ID,
		SenderID:      m.SenderID,
		SenderName:    m.SenderName,
		IsSelf:        m.IsSelf,
		Time:          m.Time.UTC(),
		Type:          m.Type,
		Content:       m.Content,
		SubsessionID:  m.SubsessionID,
		ViaAccountURI: viaAccountURI,
		HasMedia:      !m.Media.IsSQLNull() && len(strings.TrimSpace(string(m.Media.Bytes()))) > 2,
	}
}

// IdentityMessages reads messages for one channel account using backup-first with online fallback.
func (s *Service) IdentityMessages(ctx context.Context, req model.IdentityMessagesRequest) (model.IdentityChannelMessagesResult, error) {
	sessionKind := strings.TrimSpace(req.SessionKind)
	if sessionKind == "" {
		sessionKind = "all"
	}
	need := req.Limit
	if need <= 0 {
		need = 31
	}
	var afterKey *db.BackupMessageCursorKey
	if req.After != nil {
		afterKey = &db.BackupMessageCursorKey{
			Time:      req.After.Time.UTC(),
			ChannelID: req.After.ChannelID,
			ID:        req.After.ID,
			SessionID: req.After.SessionID,
		}
	}

	var res model.IdentityChannelMessagesResult
	var rows []db.BackupMessageRow
	var idxPending bool
	exists, readErr := s.ReadBackup(ctx, req.ChannelID, func(h *database.Handle, idx db.BackupIndexState) error {
		var err error
		rows, idxPending, err = db.BackupIdentityMessages(ctx, h, idx, req.ChannelID, req.Kind, req.SourceID, sessionKind, afterKey, need)
		return err
	})
	if readErr != nil {
		return res, readErr
	}
	if !exists {
		if !s.IsOnline(req.ChannelID) {
			res.Coverage.Unbacked = true
			return res, nil
		}
		endBound := ""
		if afterKey != nil {
			endBound = afterKey.Time.UTC().Add(time.Microsecond).Format(time.RFC3339Nano)
		}
		rowsFetched, msgFetchSucceeded, anyErr, anyIncomplete := s.fetchAccountOnlineMessages(
			ctx,
			req,
			sessionKind,
			endBound,
			afterKey,
			need,
		)
		res.Items = make([]model.IdentityMessageItem, 0, len(rowsFetched))
		for _, r := range rowsFetched {
			res.Items = append(res.Items, identityMessageItemFromRow(r, req.ChannelType, req.IdentityURI))
		}
		if msgFetchSucceeded {
			res.Coverage.Live = true
			if anyErr || anyIncomplete {
				res.Coverage.Incomplete = true
			}
		} else if anyErr {
			res.Coverage.Unavailable = true
		} else if anyIncomplete {
			res.Coverage.Incomplete = true
		}
		return res, nil
	}
	if idxPending {
		res.Coverage.IndexPending = true
	}
	res.Items = make([]model.IdentityMessageItem, 0, len(rows))
	for _, r := range rows {
		res.Items = append(res.Items, identityMessageItemFromRow(r, req.ChannelType, req.IdentityURI))
	}
	return res, nil
}

// IdentityFiles extracts backed-up media file items for one channel account purely read-only.
func (s *Service) IdentityFiles(ctx context.Context, req model.IdentityFilesRequest) (model.IdentityFilesResult, error) {
	var res model.IdentityFilesResult
	var rows []db.BackupMessageRow
	var idxPending bool
	exists, readErr := s.ReadBackup(ctx, req.ChannelID, func(h *database.Handle, idx db.BackupIndexState) error {
		var err error
		rows, idxPending, err = db.BackupIdentityFiles(ctx, h, idx, req.ChannelID, req.Kind, req.SourceID)
		return err
	})
	if readErr != nil {
		return res, readErr
	}
	if !exists {
		res.Coverage.Unbacked = true
		return res, nil
	}
	if idxPending {
		res.Coverage.IndexPending = true
	}
	if len(rows) == 0 {
		return res, nil
	}
	slices.SortFunc(rows, db.CompareBackupMessageRowDesc)

	kwLower := strings.ToLower(strings.TrimSpace(req.Keyword))
	seen := make(map[string]bool)
	for _, row := range rows {
		m := row.Message
		if m.Media.IsSQLNull() {
			continue
		}
		var attachments []base.Media
		if err := json.Unmarshal(m.Media.Bytes(), &attachments); err != nil || len(attachments) == 0 {
			continue
		}
		msgURI := uri.FormatMessageURI(string(m.ChannelID), m.SessionID, m.ID)
		for _, att := range attachments {
			if att.URL == "" {
				continue
			}
			var resourceKey string
			if strings.HasPrefix(att.URL, "media://") {
				ref, parseErr := mediaref.Parse(att.URL)
				if parseErr != nil {
					continue
				}
				resourceKey = ref.Key()
			} else {
				if err := base.ValidateMediaURL(att.URL); err != nil {
					continue
				}
				resourceKey = att.URL
			}
			fileName := cmp.Or(strings.TrimSpace(att.Name), resourceKey)
			if kwLower != "" {
				hay := strings.ToLower(fileName + "\n" + att.Name + "\n" + att.MIMEType + "\n" + att.URL + "\n" + row.SessionName)
				if !strings.Contains(hay, kwLower) {
					continue
				}
			}
			if seen[resourceKey] {
				continue
			}
			seen[resourceKey] = true
			res.Items = append(res.Items, model.IdentityContentItem{
				Kind:             model.IdentityContentKindFile,
				ResourceKey:      resourceKey,
				Title:            fileName,
				Subtitle:         cmp.Or(att.MIMEType, row.SessionName),
				Summary:          row.SessionName,
				UpdatedAt:        m.Time.UTC(),
				ViaAccountURIs:   []string{req.IdentityURI},
				SourceMessageURI: msgURI,
				FileURL:          att.URL,
				FileName:         att.Name,
				FileMIMEType:     att.MIMEType,
				FileSize:         att.Size,
				ChannelID:        m.ChannelID,
			})
		}
	}
	return res, nil
}

func (s *Service) countOnlineMessagesRange(ctx context.Context, channelID base.ChannelID, sessionID, senderID string, start, end time.Time) (int64, bool, error) {
	q := model.MessageQuery{
		SessionID: sessionID,
		SenderID:  senderID,
		Start:     start.UTC().Format(time.RFC3339Nano),
		Before:    "END",
		Limit:     500,
	}
	if !end.IsZero() {
		q.End = end.UTC().Format(time.RFC3339Nano)
	}
	page, err := s.ListMessagesReadOnly(ctx, channelID, q)
	if err != nil {
		return 0, false, err
	}
	var cnt int64
	for _, m := range page.Items {
		if senderID != "" && m.SenderID != senderID {
			continue
		}
		if m.Time.Before(start) {
			continue
		}
		if !end.IsZero() && !m.Time.Before(end) {
			continue
		}
		cnt++
	}
	return cnt, page.Pagination.HasMoreBefore, nil
}

func (s *Service) countOnlineSessionMessages30d(ctx context.Context, channelID base.ChannelID, sessionID, senderID string, since, now time.Time) (int64, bool, error) {
	if senderID == "" {
		est, declared, err := s.EstimateMessagesReadOnly(ctx, channelID, model.MessageEstimateQuery{
			SessionID: sessionID,
			Start:     since.UTC().Format(time.RFC3339Nano),
			End:       now.UTC().Format(time.RFC3339Nano),
			G:         "day",
		})
		if declared {
			if err != nil {
				return 0, false, err
			}
			if est.Total.Messages == 0 && len(est.Items) == 0 {
				return 0, false, nil
			}
			if len(est.Items) == 0 {
				if !est.Start.IsZero() && !est.Start.Before(since) {
					return est.Total.Messages, false, nil
				}
				return s.countOnlineMessagesRange(ctx, channelID, sessionID, "", since, time.Time{})
			}
			var total int64
			approx := false
			fallback := false
			for _, bucket := range est.Items {
				if bucket.Messages <= 0 {
					continue
				}
				if bucket.Start.IsZero() || bucket.End.IsZero() || !bucket.End.After(bucket.Start) {
					fallback = true
					break
				}
				if !bucket.End.After(since) {
					continue
				}
				if !bucket.Start.Before(since) {
					total += bucket.Messages
					continue
				}
				exact, hitCap, listErr := s.countOnlineMessagesRange(ctx, channelID, sessionID, "", since, bucket.End)
				if listErr != nil {
					return 0, false, listErr
				}
				total += exact
				if hitCap {
					approx = true
				}
			}
			if !fallback {
				return total, approx, nil
			}
		}
	}
	return s.countOnlineMessagesRange(ctx, channelID, sessionID, senderID, since, time.Time{})
}

func filterFreshCandidates(list []resolvedIdentitySession, since time.Time) []resolvedIdentitySession {
	out := make([]resolvedIdentitySession, 0, len(list))
	for _, c := range list {
		if !c.lastMessageTime.IsZero() && c.lastMessageTime.Before(since) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func (s *Service) computeAccountMessageCount30dOnline(
	ctx context.Context,
	req model.IdentityMessageCount30dRequest,
	since, now time.Time,
	startGen uint64,
) (count int64, approx bool, timedOut bool, err error) {
	var commonGroups []model.EntityGroupRef
	if req.Kind != model.IdentityKindGroup && s.store != nil {
		identityURI := cmp.Or(req.IdentityURI, uri.FormatIdentityURI(string(req.ChannelID), req.Kind, req.SourceID))
		groups, gErr := s.store.IdentityGroups(ctx, []string{identityURI})
		if gErr != nil {
			if ctx.Err() == context.DeadlineExceeded || errors.Is(gErr, context.DeadlineExceeded) {
				return 0, false, true, nil
			}
			return 0, false, false, gErr
		}
		commonGroups = make([]model.EntityGroupRef, 0, len(groups))
		for _, grp := range groups {
			commonGroups = append(commonGroups, model.EntityGroupRef{ID: grp.GroupID, Name: grp.GroupName})
		}
	}

	direct, commonGroup, complete, resErr := s.resolveIdentityOnlineCandidates(
		ctx,
		req.ChannelID,
		req.Kind,
		req.SourceID,
		"",
		true,
		req.Kind != model.IdentityKindGroup,
		commonGroups,
	)
	if resErr != nil {
		if ctx.Err() == context.DeadlineExceeded || errors.Is(resErr, context.DeadlineExceeded) {
			return 0, false, true, nil
		}
		return 0, false, false, resErr
	}
	if !complete {
		approx = true
	}

	directJobs := filterFreshCandidates(direct, since)
	groupJobs := filterFreshCandidates(commonGroup, since)
	sortResolvedIdentitySessions(directJobs)
	sortResolvedIdentitySessions(groupJobs)
	if len(groupJobs) > maxOnlineSessionFetches {
		groupJobs = groupJobs[:maxOnlineSessionFetches]
		approx = true
	}
	jobs := make([]resolvedIdentitySession, 0, len(directJobs)+len(groupJobs))
	jobs = append(jobs, directJobs...)
	jobs = append(jobs, groupJobs...)

	if len(jobs) == 0 {
		s.identityStats.Set(req.ChannelID, req.Kind, req.SourceID, 0, approx, startGen)
		return 0, approx, false, nil
	}

	var mu sync.Mutex
	var total int64
	var anyErr error
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(onlineMessageFetchConcurrency)
	for _, j := range jobs {
		job := j
		eg.Go(func() error {
			n, isApprox, callErr := s.countOnlineSessionMessages30d(egCtx, req.ChannelID, job.sessionID, job.senderID, since, now)
			mu.Lock()
			if callErr != nil {
				if anyErr == nil {
					anyErr = callErr
				}
			} else {
				total += n
				if isApprox {
					approx = true
				}
			}
			mu.Unlock()
			return nil
		})
	}
	_ = eg.Wait()
	if anyErr != nil {
		if ctx.Err() == context.DeadlineExceeded || errors.Is(anyErr, context.DeadlineExceeded) {
			return 0, false, true, nil
		}
		return 0, false, false, anyErr
	}
	s.identityStats.Set(req.ChannelID, req.Kind, req.SourceID, total, approx, startGen)
	return total, approx, false, nil
}

// IdentityMessageCount30d computes 30-day message count for one channel account using backup-first and cached online fallback.
func (s *Service) IdentityMessageCount30d(ctx context.Context, req model.IdentityMessageCount30dRequest) (model.IdentityMessageCount30dResult, error) {
	now := req.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	since := req.Since.UTC()
	if since.IsZero() {
		since = now.AddDate(0, 0, -30)
	}

	var res model.IdentityMessageCount30dResult
	var accCnt int64
	var idxPending bool
	exists, readErr := s.ReadBackup(ctx, req.ChannelID, func(h *database.Handle, idx db.BackupIndexState) error {
		cnt, idxP, bErr := db.BackupMessageCount30d(ctx, h, idx, req.ChannelID, req.Kind, req.SourceID, since)
		if bErr != nil {
			return bErr
		}
		accCnt = cnt
		idxPending = idxP
		return nil
	})
	if readErr != nil {
		return res, readErr
	}
	if exists {
		if idxPending {
			res.Coverage.IndexPending = true
			return res, nil
		}
		res.Count = accCnt
		res.Counted = true
		return res, nil
	}

	res.Coverage.Unbacked = true
	if !s.IsOnline(req.ChannelID) {
		return res, nil
	}
	if err := authorizeChannelReadOnly(ctx, req.ChannelID); err != nil {
		res.Coverage.Unavailable = true
		return res, nil
	}

	entry, startGen, hit := s.identityStats.Get(req.ChannelID, req.Kind, req.SourceID)
	if hit {
		res.Coverage.Live = true
		res.Count = entry.count
		res.Counted = true
		res.Approx = entry.approx
		return res, nil
	}

	onlineCtx := ctx
	var cancel context.CancelFunc
	if req.Budget > 0 {
		onlineCtx, cancel = context.WithTimeout(ctx, req.Budget)
		defer cancel()
	}
	n, approx, timedOut, callErr := s.computeAccountMessageCount30dOnline(onlineCtx, req, since, now, startGen)
	if timedOut {
		res.Coverage.Live = true
		res.Pending = true
		return res, nil
	}
	if callErr != nil {
		res.Coverage.Unavailable = true
		return res, nil
	}
	res.Coverage.Live = true
	res.Count = n
	res.Counted = true
	res.Approx = approx
	return res, nil
}
