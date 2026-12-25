package channel

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	maxFederatedSearchConcurrency  = 8
	defaultSearchSourceTimeout     = 10 * time.Second
	defaultFederatedSearchLimit    = 20
	maxFederatedSearchLimit        = 100
	maxSearchCursorBytes           = 8192
	federatedSearchDeadlineMargin  = 500 * time.Millisecond
	federatedSearchMinMarginWindow = 2 * time.Second
)

type multiSessionCursorEntry struct {
	SessionID string `json:"s"`
	Direction string `json:"d,omitempty"`
	Token     string `json:"k,omitempty"`
	PageLimit int    `json:"fl,omitempty"`
	Skip      int    `json:"o,omitempty"`
	Done      bool   `json:"e,omitempty"`
}

type federatedSearchCursor struct {
	Version      int                       `json:"v"`
	ChannelID    base.ChannelID            `json:"c"`
	Mode         string                    `json:"m"`
	Direction    string                    `json:"d,omitempty"`
	SessionID    string                    `json:"s,omitempty"`
	SubsessionID string                    `json:"t,omitempty"`
	Token        string                    `json:"k,omitempty"`
	Multi        bool                      `json:"ms,omitempty"`
	Sessions     []multiSessionCursorEntry `json:"ss,omitempty"`
}

type multiSessionStream struct {
	sessionID string
	pageDir   string
	pageToken string
	pageLimit int
	pageSkip  int
	buf       []model.Message
	nextDir   string
	nextToken string
	loaded    bool
	done      bool
}

type multiSessionPage struct {
	items     []model.Message
	nextDir   string
	nextToken string
}

type channelSearchOutcome struct {
	channelID  base.ChannelID
	group      *model.MessageSearchGroup
	live       bool
	backup     bool
	unsearched *model.UnsearchedChannel
	err        error
}

type channelSearchTarget struct {
	channel           model.Channel
	remote            bool
	allowedSessionIDs []string
}

// SearchChannelMessages executes a Channel-first search scoped to one Channel, supporting Admin, scoped API Key, and InstanceLink callers.
func (s *Service) SearchChannelMessages(ctx context.Context, id base.ChannelID, q model.MessageSearchQuery) (model.MessageSearchResult, error) {
	if err := id.Validate(); err != nil {
		return emptySearchResult(), err
	}
	if p := auth.FromContext(ctx); p != nil && !p.CanReadChannel(string(id)) {
		return emptySearchResult(), errors.ErrPermissionDenied
	}
	q.ChannelIDs = []base.ChannelID{id}
	q.Cursor = nil
	normalized, err := normalizeMessageSearchQuery(q, false)
	if err != nil {
		return emptySearchResult(), err
	}
	row, remote, err := s.remoteRow(ctx, id)
	if err != nil {
		return emptySearchResult(), err
	}
	searchCtx, cancel := searchDeadlineContext(ctx)
	defer cancel()
	outcome := s.searchOneChannel(searchCtx, channelSearchTarget{channel: row, remote: remote}, normalized, "")
	if outcome.err != nil {
		return emptySearchResult(), outcome.err
	}
	return buildSearchResult([]channelSearchOutcome{outcome}), nil
}

// SearchMessages executes Channel-first federated message search across authorized Channels with mandatory blind-spot disclosure.
func (s *Service) SearchMessages(ctx context.Context, q model.MessageSearchQuery) (model.MessageSearchResult, error) {
	principal := auth.FromContext(ctx)
	if principal != nil && principal.Kind == auth.InstanceLink {
		return emptySearchResult(), errors.ErrPermissionDenied.New("Instance links cannot query global message search.")
	}
	normalized, err := normalizeMessageSearchQuery(q, true)
	if err != nil {
		return emptySearchResult(), err
	}
	targets, err := s.resolveSearchTargets(ctx, principal, normalized)
	if err != nil {
		return emptySearchResult(), err
	}
	if len(targets) == 0 {
		return emptySearchResult(), nil
	}
	lockedMode := ""
	if normalized.Cursor != nil {
		lockedMode = normalized.Cursor.Mode
		normalized.After = normalized.Cursor.After
	}

	searchCtx, cancel := searchDeadlineContext(ctx)
	defer cancel()

	outcomes := make([]channelSearchOutcome, len(targets))
	if len(targets) == 1 {
		outcomes[0] = s.searchOneChannel(searchCtx, targets[0], normalized, lockedMode)
		if outcomes[0].err != nil {
			return emptySearchResult(), outcomes[0].err
		}
		return buildSearchResult(outcomes), nil
	}

	sem := make(chan struct{}, maxFederatedSearchConcurrency)
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func(idx int, tgt channelSearchTarget) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-searchCtx.Done():
				outcomes[idx] = unsearchedOutcome(tgt.channel.ID, model.MessageSearchUnsearchedTimeout, "Search timed out before querying Channel.")
				return
			}
			out := s.searchOneChannel(searchCtx, tgt, normalized, "")
			if out.err != nil {
				out = classifySearchFailure(tgt.channel.ID, out.err)
			} else if !out.live && !out.backup && out.unsearched == nil {
				out = unsearchedOutcome(tgt.channel.ID, model.MessageSearchUnsearchedSourceError, "Channel search returned no result.")
			}
			outcomes[idx] = out
		}(i, target)
	}
	wg.Wait()
	return buildSearchResult(outcomes), nil
}

func emptySearchResult() model.MessageSearchResult {
	return model.MessageSearchResult{
		Groups: []model.MessageSearchGroup{},
		Coverage: model.MessageSearchCoverage{
			LiveSearchedChannels:   []base.ChannelID{},
			BackupSearchedChannels: []base.ChannelID{},
			UnsearchedChannels:     []model.UnsearchedChannel{},
		},
	}
}

func buildSearchResult(outcomes []channelSearchOutcome) model.MessageSearchResult {
	result := emptySearchResult()
	for _, out := range outcomes {
		if out.err != nil && out.unsearched == nil && !out.live && !out.backup && out.channelID != "" {
			out = classifySearchFailure(out.channelID, out.err)
		}
		if out.group != nil {
			result.Groups = append(result.Groups, *out.group)
		}
		if out.live {
			result.Coverage.LiveSearchedChannels = append(result.Coverage.LiveSearchedChannels, out.channelID)
		}
		if out.backup {
			result.Coverage.BackupSearchedChannels = append(result.Coverage.BackupSearchedChannels, out.channelID)
		}
		if out.unsearched != nil {
			result.Coverage.UnsearchedChannels = append(result.Coverage.UnsearchedChannels, *out.unsearched)
		}
	}
	slices.SortFunc(result.Groups, func(a, b model.MessageSearchGroup) int {
		return strings.Compare(string(a.ChannelID), string(b.ChannelID))
	})
	slices.SortFunc(result.Coverage.LiveSearchedChannels, func(a, b base.ChannelID) int {
		return strings.Compare(string(a), string(b))
	})
	slices.SortFunc(result.Coverage.BackupSearchedChannels, func(a, b base.ChannelID) int {
		return strings.Compare(string(a), string(b))
	})
	slices.SortFunc(result.Coverage.UnsearchedChannels, func(a, b model.UnsearchedChannel) int {
		return strings.Compare(string(a.ChannelID), string(b.ChannelID))
	})
	return result
}

func normalizeMessageSearchQuery(q model.MessageSearchQuery, federated bool) (model.MessageSearchQuery, error) {
	if q.Keyword == "" || utf8.RuneCountInString(q.Keyword) > 4096 {
		return q, errors.ErrInvalidArgument.New("keyword must be between 1 and 4096 characters.")
	}
	if q.Source == "" {
		q.Source = model.MessageSearchSourceAuto
	}
	switch q.Source {
	case model.MessageSearchSourceAuto, model.MessageSearchSourceLive, model.MessageSearchSourceBackup:
	default:
		return q, errors.ErrInvalidArgument.New("source must be auto, live, or backup.")
	}
	if q.Limit < 0 || q.Limit > maxFederatedSearchLimit {
		return q, errors.ErrInvalidArgument.New("limit must be between 1 and 100.")
	}
	q.Limit = cmp.Or(q.Limit, defaultFederatedSearchLimit)
	if q.SessionID != "" && !base.ValidKey(q.SessionID) {
		return q, errors.ErrInvalidArgument.New("Invalid sessionID.")
	}
	if q.SubsessionID != "" && !base.ValidKey(q.SubsessionID) {
		return q, errors.ErrInvalidArgument.New("Invalid subsessionID.")
	}
	if q.SenderID != "" && !base.ValidKey(q.SenderID) {
		return q, errors.ErrInvalidArgument.New("Invalid senderID.")
	}
	if q.Type != "" && !base.ValidKey(q.Type) {
		return q, errors.ErrInvalidArgument.New("Invalid message type.")
	}
	if len(q.After) > maxSearchCursorBytes || q.After == "END" {
		return q, errors.ErrInvalidArgument.New("Invalid search cursor.")
	}
	start, end, err := (channelclient.MessageQuery{Start: q.Start, End: q.End}).TimeRange()
	if err != nil {
		return q, errors.ErrInvalidArgument.New(err.Error())
	}
	if q.Start != "" {
		q.Start = start.Format(time.RFC3339Nano)
	}
	if q.End != "" {
		q.End = end.Format(time.RFC3339Nano)
	}

	if len(q.ChannelIDs) > 0 {
		seen := make(map[base.ChannelID]bool, len(q.ChannelIDs))
		deduped := make([]base.ChannelID, 0, len(q.ChannelIDs))
		for _, id := range q.ChannelIDs {
			if err := id.Validate(); err != nil {
				return q, errors.ErrInvalidArgument.New("Invalid channelID.")
			}
			if !seen[id] {
				seen[id] = true
				deduped = append(deduped, id)
			}
		}
		q.ChannelIDs = deduped
	}

	if q.Cursor != nil {
		if !federated {
			return q, errors.ErrInvalidArgument.New("cursor is only supported on global message search.")
		}
		if err := q.Cursor.ChannelID.Validate(); err != nil {
			return q, errors.ErrInvalidArgument.New("Invalid cursor.channelID.")
		}
		if q.Cursor.Mode != model.MessageSearchModeLive && q.Cursor.Mode != model.MessageSearchModeBackup {
			return q, errors.ErrInvalidArgument.New("cursor.mode must be live or backup.")
		}
		if q.Cursor.After == "" || len(q.Cursor.After) > maxSearchCursorBytes || q.Cursor.After == "END" {
			return q, errors.ErrInvalidArgument.New("Invalid cursor.after.")
		}
		if q.After != "" {
			return q, errors.ErrInvalidArgument.New("after and cursor cannot both be set.")
		}
		if len(q.ChannelIDs) > 1 || len(q.ChannelIDs) == 1 && q.ChannelIDs[0] != q.Cursor.ChannelID {
			return q, errors.ErrInvalidArgument.New("cursor requires at most one matching channelID.")
		}
		if q.Source != model.MessageSearchSourceAuto && q.Source != q.Cursor.Mode {
			return q, errors.ErrInvalidArgument.New("cursor.mode conflicts with source.")
		}
	}

	if q.SubsessionID != "" {
		singleChannel := len(q.ChannelIDs) == 1 || q.Cursor != nil
		if q.SessionID == "" || !singleChannel {
			return q, errors.ErrInvalidArgument.New("subsessionID requires a single channelID and sessionID.")
		}
	}
	return q, nil
}

func (s *Service) resolveSearchTargets(ctx context.Context, principal *auth.Principal, q model.MessageSearchQuery) ([]channelSearchTarget, error) {
	viewScope := model.ViewScopeFromContext(ctx)
	if viewScope != nil && !viewScope.HasAnyChannelAccess() {
		return nil, errors.ErrPermissionDenied.New("View scope has no channel search permission.")
	}
	var localMorningID base.MorningID
	if local, err := s.store.Morning(ctx); err == nil {
		localMorningID = local.ID
	} else if !errors.Is(err, errors.ErrNotFound) {
		return nil, err
	}

	enabledSet, err := s.store.EnabledChannelIDSet(ctx)
	if err != nil {
		return nil, err
	}

	if q.EnforceSessions {
		return s.resolveFrozenSearchTargets(ctx, principal, localMorningID, q)
	}

	if q.Cursor != nil {
		id := q.Cursor.ChannelID
		if (principal != nil && !principal.CanReadChannel(string(id))) || (viewScope != nil && !viewScope.CanReadChannel(string(id))) {
			return nil, errors.ErrPermissionDenied
		}
		row, err := s.store.Channel(ctx, string(id))
		if err != nil {
			return nil, err
		}
		if !enabledSet[row.ID] {
			return nil, errors.ErrNotFound
		}
		return []channelSearchTarget{{channel: row, remote: localMorningID != "" && row.MorningID != localMorningID}}, nil
	}

	if len(q.ChannelIDs) > 0 {
		targets := make([]channelSearchTarget, 0, len(q.ChannelIDs))
		for _, id := range q.ChannelIDs {
			if (principal != nil && !principal.CanReadChannel(string(id))) || (viewScope != nil && !viewScope.CanReadChannel(string(id))) {
				return nil, errors.ErrPermissionDenied
			}
			row, err := s.store.Channel(ctx, string(id))
			if err != nil {
				return nil, err
			}
			if !enabledSet[row.ID] {
				return nil, errors.ErrNotFound
			}
			targets = append(targets, channelSearchTarget{channel: row, remote: localMorningID != "" && row.MorningID != localMorningID})
		}
		return targets, nil
	}

	channels, err := s.store.AllChannels(ctx)
	if err != nil {
		return nil, err
	}
	targets := make([]channelSearchTarget, 0, len(channels))
	for _, ch := range channels {
		if !enabledSet[ch.ID] {
			continue
		}
		if (principal != nil && !principal.CanReadChannel(string(ch.ID))) || (viewScope != nil && !viewScope.CanReadChannel(string(ch.ID))) {
			continue
		}
		targets = append(targets, channelSearchTarget{channel: ch, remote: localMorningID != "" && ch.MorningID != localMorningID})
	}
	return targets, nil
}

func (s *Service) resolveFrozenSearchTargets(ctx context.Context, principal *auth.Principal, localMorningID base.MorningID, q model.MessageSearchQuery) ([]channelSearchTarget, error) {
	allowedByChannel := make(map[base.ChannelID][]string)
	channelOrder := make([]base.ChannelID, 0)
	for _, ref := range q.AllowedSessions {
		if ref.ChannelID.Validate() != nil || !base.ValidKey(ref.SessionID) {
			continue
		}
		if principal != nil && !principal.CanReadChannel(string(ref.ChannelID)) {
			continue
		}
		if _, exists := allowedByChannel[ref.ChannelID]; !exists {
			channelOrder = append(channelOrder, ref.ChannelID)
		}
		if !slices.Contains(allowedByChannel[ref.ChannelID], ref.SessionID) {
			allowedByChannel[ref.ChannelID] = append(allowedByChannel[ref.ChannelID], ref.SessionID)
		}
	}
	slices.SortFunc(channelOrder, func(a, b base.ChannelID) int {
		return strings.Compare(string(a), string(b))
	})
	for _, id := range channelOrder {
		slices.Sort(allowedByChannel[id])
	}

	var selectedIDs []base.ChannelID
	switch {
	case q.Cursor != nil:
		sessions, ok := allowedByChannel[q.Cursor.ChannelID]
		if !ok {
			return nil, errors.ErrPermissionDenied.New("Channel is outside this execution's selected input")
		}
		if q.SessionID != "" && !slices.Contains(sessions, q.SessionID) {
			return nil, errors.ErrPermissionDenied.New("Session is outside this execution's selected input")
		}
		selectedIDs = []base.ChannelID{q.Cursor.ChannelID}
	case len(q.ChannelIDs) > 0:
		selectedIDs = make([]base.ChannelID, 0, len(q.ChannelIDs))
		for _, id := range q.ChannelIDs {
			sessions, ok := allowedByChannel[id]
			if !ok {
				return nil, errors.ErrPermissionDenied.New("Channel is outside this execution's selected input")
			}
			if q.SessionID != "" && !slices.Contains(sessions, q.SessionID) {
				return nil, errors.ErrPermissionDenied.New("Session is outside this execution's selected input")
			}
			selectedIDs = append(selectedIDs, id)
		}
	case q.SessionID != "":
		for _, id := range channelOrder {
			if slices.Contains(allowedByChannel[id], q.SessionID) {
				selectedIDs = append(selectedIDs, id)
			}
		}
		if len(selectedIDs) == 0 {
			return nil, errors.ErrPermissionDenied.New("Session is outside this execution's selected input")
		}
	default:
		selectedIDs = channelOrder
	}

	targets := make([]channelSearchTarget, 0, len(selectedIDs))
	for _, id := range selectedIDs {
		row, err := s.store.Channel(ctx, string(id))
		if err != nil {
			return nil, err
		}
		sessions := allowedByChannel[id]
		if q.SessionID != "" {
			sessions = []string{q.SessionID}
		}
		targets = append(targets, channelSearchTarget{
			channel:           row,
			remote:            localMorningID != "" && row.MorningID != localMorningID,
			allowedSessionIDs: sessions,
		})
	}
	return targets, nil
}

func (s *Service) perSourceSearchTimeout() time.Duration {
	if s.searchSourceTimeout > 0 {
		return s.searchSourceTimeout
	}
	if s.timeout > 0 && s.timeout < defaultSearchSourceTimeout {
		return s.timeout
	}
	return defaultSearchSourceTimeout
}

func searchDeadlineContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return ctx, func() {}
	}
	remaining := time.Until(deadline)
	if remaining > federatedSearchMinMarginWindow {
		return context.WithDeadline(ctx, deadline.Add(-federatedSearchDeadlineMargin))
	}
	return ctx, func() {}
}

func (s *Service) searchOneChannel(ctx context.Context, target channelSearchTarget, q model.MessageSearchQuery, lockedMode string) channelSearchOutcome {
	id := target.channel.ID
	effectiveQ := q
	if len(target.allowedSessionIDs) == 1 && effectiveQ.SessionID == "" {
		effectiveQ.SessionID = target.allowedSessionIDs[0]
	}

	var decoded federatedSearchCursor
	var cursorPtr *federatedSearchCursor
	hasCursor := false
	if effectiveQ.After != "" {
		var err error
		decoded, err = decodeSearchCursor(effectiveQ.After, id, effectiveQ.SessionID, effectiveQ.SubsessionID, lockedMode, target.remote, target.allowedSessionIDs)
		if err != nil {
			return errOutcome(id, err)
		}
		if effectiveQ.Source != model.MessageSearchSourceAuto && effectiveQ.Source != decoded.Mode {
			return errOutcome(id, errors.ErrInvalidArgument.New("Cursor mode conflicts with source."))
		}
		hasCursor = true
		lockedMode = decoded.Mode
		cursorPtr = &decoded
	}

	if target.remote {
		return s.searchRemoteChannel(ctx, target, effectiveQ, lockedMode, hasCursor, cursorPtr)
	}

	if hasCursor {
		return s.searchLocalChannelWithCursor(ctx, target, effectiveQ, decoded)
	}

	return s.searchLocalChannelFresh(ctx, target, effectiveQ)
}

func (s *Service) searchLocalChannelWithCursor(ctx context.Context, target channelSearchTarget, q model.MessageSearchQuery, cursor federatedSearchCursor) channelSearchOutcome {
	id := target.channel.ID
	if cursor.Mode == model.MessageSearchModeLive {
		if !s.IsOnline(id) || !s.declares(id, channelclient.ToolMessageSearch) {
			return errOutcome(id, errors.ErrConflict.New("Live search source is no longer available for this cursor; restart search."))
		}
		group, err := s.searchLiveChannel(ctx, target, q, &cursor)
		if err != nil {
			if offlineSourceError(err) || errors.Is(err, base.ErrToolNotFound) {
				return errOutcome(id, errors.ErrConflict.New("Live search source is no longer available for this cursor; restart search."))
			}
			return errOutcome(id, err)
		}
		return channelSearchOutcome{channelID: id, group: &group, live: true}
	}
	if !s.hasLocalBackup(ctx, id) {
		return errOutcome(id, errors.ErrConflict.New("Local backup is no longer available for this cursor; restart search."))
	}
	group, err := s.searchBackupChannel(ctx, target, q, cursor.Token)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return errOutcome(id, errors.ErrConflict.New("Local backup is no longer available for this cursor; restart search."))
		}
		return errOutcome(id, err)
	}
	return channelSearchOutcome{channelID: id, group: &group, backup: true}
}

func (s *Service) searchLocalChannelFresh(ctx context.Context, target channelSearchTarget, q model.MessageSearchQuery) channelSearchOutcome {
	id := target.channel.ID
	online := s.IsOnline(id)
	declaresSearch := online && s.declares(id, channelclient.ToolMessageSearch)
	hasBackup := s.hasLocalBackup(ctx, id)

	switch q.Source {
	case model.MessageSearchSourceLive:
		if !online {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedOfflineNoBackup, "")
		}
		if !declaresSearch {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceUnsupported, "")
		}
		group, err := s.searchLiveChannel(ctx, target, q, nil)
		if err != nil {
			return classifySearchFailure(id, err)
		}
		return liveOutcome(group)

	case model.MessageSearchSourceBackup:
		if !hasBackup {
			if !online {
				return unsearchedOutcome(id, model.MessageSearchUnsearchedOfflineNoBackup, "")
			}
			return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceUnsupported, "")
		}
		group, err := s.searchBackupChannel(ctx, target, q, "")
		if err != nil {
			return classifySearchFailure(id, err)
		}
		return backupOutcome(group)

	default:
		if online && declaresSearch {
			group, err := s.searchLiveChannel(ctx, target, q, nil)
			if err == nil {
				return liveOutcome(group)
			}
			if hasBackup {
				backupGroup, backupErr := s.searchBackupChannel(ctx, target, q, "")
				if backupErr == nil {
					backupGroup.DegradedFrom = model.MessageSearchModeLive
					return backupOutcome(backupGroup)
				}
				return classifySearchFailure(id, backupErr)
			}
			return classifySearchFailure(id, err)
		}
		if hasBackup {
			group, err := s.searchBackupChannel(ctx, target, q, "")
			if err != nil {
				return classifySearchFailure(id, err)
			}
			return backupOutcome(group)
		}
		if !online {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedOfflineNoBackup, "")
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceUnsupported, "")
	}
}

func liveOutcome(group model.MessageSearchGroup) channelSearchOutcome {
	if len(group.Items) == 0 && !group.Pagination.HasMore {
		return channelSearchOutcome{channelID: group.ChannelID, live: true}
	}
	return channelSearchOutcome{channelID: group.ChannelID, group: &group, live: true}
}

func backupOutcome(group model.MessageSearchGroup) channelSearchOutcome {
	if len(group.Items) == 0 && !group.Pagination.HasMore && group.DegradedFrom == "" {
		return channelSearchOutcome{channelID: group.ChannelID, backup: true}
	}
	return channelSearchOutcome{channelID: group.ChannelID, group: &group, backup: true}
}

func unsearchedOutcome(id base.ChannelID, reason, detail string) channelSearchOutcome {
	return channelSearchOutcome{
		channelID: id,
		unsearched: &model.UnsearchedChannel{
			ChannelID: id,
			Reason:    reason,
			Error:     detail,
		},
	}
}

func errOutcome(id base.ChannelID, err error) channelSearchOutcome {
	return channelSearchOutcome{
		channelID: id,
		err:       err,
	}
}

func classifySearchFailure(id base.ChannelID, err error) channelSearchOutcome {
	if isSearchTimeout(err) {
		return unsearchedOutcome(id, model.MessageSearchUnsearchedTimeout, searchErrorText(err))
	}
	return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, searchErrorText(err))
}

func isSearchTimeout(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errors.ErrUpstreamTimeout) || errors.Is(err, errors.ErrDeadlineExceeded)
}

func searchErrorText(err error) string {
	if err == nil {
		return ""
	}
	report := errors.Describe(err)
	return cmp.Or(report.Detail, report.Message)
}

func (s *Service) hasLocalBackup(ctx context.Context, id base.ChannelID) bool {
	if s.backups == nil {
		return false
	}
	_, release, err := s.backups.read(ctx, id)
	if err != nil {
		return false
	}
	release()
	return true
}

func nextLiveCursor(page channelclient.MessagePage, dir string) (string, string) {
	switch dir {
	case "b":
		if page.Pagination.HasMoreBefore && page.Pagination.BeforeCursor != "" {
			return "b", page.Pagination.BeforeCursor
		}
	case "a":
		if page.Pagination.HasMoreAfter && page.Pagination.AfterCursor != "" {
			return "a", page.Pagination.AfterCursor
		}
	default:
		if page.Pagination.HasMoreBefore && page.Pagination.BeforeCursor != "" {
			return "b", page.Pagination.BeforeCursor
		}
		if page.Pagination.HasMoreAfter && page.Pagination.AfterCursor != "" {
			return "a", page.Pagination.AfterCursor
		}
	}
	return "", ""
}

func (s *Service) searchLiveChannel(ctx context.Context, target channelSearchTarget, q model.MessageSearchQuery, cursor *federatedSearchCursor) (model.MessageSearchGroup, error) {
	id := target.channel.ID
	srcCtx, cancel := context.WithTimeout(ctx, s.perSourceSearchTimeout())
	defer cancel()
	if model.ToolCallerFrom(srcCtx).Kind == "" {
		srcCtx = model.WithToolCaller(srcCtx, "internal", "message.search")
	}
	client, selfID, err := s.clientWithSelfID(id)
	if err != nil {
		return model.MessageSearchGroup{}, err
	}

	if len(target.allowedSessionIDs) > 1 && q.SessionID == "" {
		return s.searchLiveMultiSessions(srcCtx, client, id, selfID, target.allowedSessionIDs, q, cursor)
	}

	dir, rawToken := "", ""
	if cursor != nil {
		dir, rawToken = cursor.Direction, cursor.Token
	}

	req := channelclient.MessageSearchQuery{
		Keyword:      q.Keyword,
		SessionID:    q.SessionID,
		SubsessionID: q.SubsessionID,
		SenderID:     q.SenderID,
		Start:        q.Start,
		End:          q.End,
		Type:         q.Type,
		Limit:        q.Limit,
	}
	if rawToken != "" {
		if dir == "b" {
			req.Before = rawToken
		} else {
			req.After = rawToken
		}
	} else if q.Start != "" {
		req.Before = "END"
	}
	page, err := client.SearchMessages(srcCtx, req)
	if err != nil {
		if srcCtx.Err() == context.DeadlineExceeded {
			return model.MessageSearchGroup{}, errors.ErrUpstreamTimeout.Wrap(err, "Channel message.search timed out.")
		}
		return model.MessageSearchGroup{}, err
	}
	converted, err := messagePageValue(page, id, selfID)
	if err != nil {
		return model.MessageSearchGroup{}, err
	}
	slices.SortFunc(converted.Items, compareMergedMessages)

	nextDir, nextToken := nextLiveCursor(page, dir)
	pagination := model.MessageSearchPagination{}
	if nextToken != "" {
		pagination.HasMore = true
		pagination.AfterCursor = encodeSearchCursor(federatedSearchCursor{
			Version:      1,
			ChannelID:    id,
			Mode:         model.MessageSearchModeLive,
			Direction:    nextDir,
			SessionID:    q.SessionID,
			SubsessionID: q.SubsessionID,
			Token:        nextToken,
		})
	}
	return model.MessageSearchGroup{
		ChannelID:      id,
		Mode:           model.MessageSearchModeLive,
		MatchSemantics: model.MessageSearchMatchLiteralSubstring,
		Items:          converted.Items,
		Pagination:     pagination,
	}, nil
}

func compareMergedMessages(a, b model.Message) int {
	if !a.Time.Equal(b.Time) {
		if a.Time.After(b.Time) {
			return -1
		}
		return 1
	}
	if c := strings.Compare(a.SessionID, b.SessionID); c != 0 {
		return c
	}
	return strings.Compare(b.ID, a.ID)
}

func runMultiSessionMerge(
	sessionIDs []string,
	limit int,
	cursor *federatedSearchCursor,
	fetch func(sid, dir, token string, pageLimit int) (multiSessionPage, *channelSearchOutcome, error),
) ([]model.Message, []multiSessionCursorEntry, bool, *channelSearchOutcome, error) {
	streams := make([]multiSessionStream, len(sessionIDs))
	if cursor != nil {
		for i, entry := range cursor.Sessions {
			streams[i] = multiSessionStream{
				sessionID: entry.SessionID,
				pageDir:   entry.Direction,
				pageToken: entry.Token,
				pageLimit: entry.PageLimit,
				pageSkip:  entry.Skip,
				done:      entry.Done,
			}
		}
	} else {
		for i, sid := range sessionIDs {
			streams[i] = multiSessionStream{
				sessionID: sid,
				pageLimit: limit,
			}
		}
	}

	ensureHead := func(st *multiSessionStream) (*channelSearchOutcome, error) {
		for !st.done {
			if !st.loaded {
				fetchLimit := cmp.Or(st.pageLimit, limit)
				page, early, err := fetch(st.sessionID, st.pageDir, st.pageToken, fetchLimit)
				if early != nil || err != nil {
					return early, err
				}
				slices.SortFunc(page.items, compareMergedMessages)
				st.pageLimit = fetchLimit
				st.buf = page.items
				st.nextDir = page.nextDir
				st.nextToken = page.nextToken
				st.loaded = true
				if len(st.buf) == 0 && st.nextToken != "" {
					st.pageDir = st.nextDir
					st.pageToken = st.nextToken
					st.pageSkip = 0
					st.pageLimit = limit
					st.loaded = false
					return nil, nil
				}
			}
			if st.pageSkip < len(st.buf) {
				return nil, nil
			}
			if st.nextToken == "" {
				st.done = true
				st.pageDir, st.pageToken, st.pageSkip, st.pageLimit = "", "", 0, 0
				return nil, nil
			}
			st.pageDir = st.nextDir
			st.pageToken = st.nextToken
			st.pageSkip = 0
			st.pageLimit = limit
			st.buf = nil
			st.loaded = false
		}
		return nil, nil
	}

	for i := range streams {
		if early, err := ensureHead(&streams[i]); early != nil || err != nil {
			return nil, nil, false, early, err
		}
	}

	all := make([]model.Message, 0, limit)
	for len(all) < limit {
		best := -1
		for i := range streams {
			st := &streams[i]
			if st.done || !st.loaded || st.pageSkip >= len(st.buf) {
				continue
			}
			if best == -1 || compareMergedMessages(st.buf[st.pageSkip], streams[best].buf[streams[best].pageSkip]) < 0 {
				best = i
			}
		}
		if best == -1 {
			break
		}
		st := &streams[best]
		all = append(all, st.buf[st.pageSkip])
		st.pageSkip++
		if st.pageSkip >= len(st.buf) {
			if st.nextToken == "" {
				st.done = true
				st.pageDir, st.pageToken, st.pageSkip, st.pageLimit = "", "", 0, 0
			} else {
				st.pageDir = st.nextDir
				st.pageToken = st.nextToken
				st.pageSkip = 0
				st.pageLimit = limit
				st.buf = nil
				st.loaded = false
				if len(all) < limit {
					if early, err := ensureHead(st); early != nil || err != nil {
						return nil, nil, false, early, err
					}
				}
			}
		}
	}

	hasMore := false
	entries := make([]multiSessionCursorEntry, len(streams))
	for i := range streams {
		st := &streams[i]
		if st.done {
			entries[i] = multiSessionCursorEntry{
				SessionID: st.sessionID,
				Done:      true,
			}
			continue
		}
		hasMore = true
		entries[i] = multiSessionCursorEntry{
			SessionID: st.sessionID,
			Direction: st.pageDir,
			Token:     st.pageToken,
			PageLimit: cmp.Or(st.pageLimit, limit),
			Skip:      st.pageSkip,
		}
	}
	return all, entries, hasMore, nil, nil
}

func (s *Service) searchLiveMultiSessions(ctx context.Context, client *channelclient.Client, id base.ChannelID, selfID string, sessionIDs []string, q model.MessageSearchQuery, cursor *federatedSearchCursor) (model.MessageSearchGroup, error) {
	all, entries, hasMore, _, err := runMultiSessionMerge(sessionIDs, q.Limit, cursor, func(sid, dir, token string, pageLimit int) (multiSessionPage, *channelSearchOutcome, error) {
		req := channelclient.MessageSearchQuery{
			Keyword:   q.Keyword,
			SessionID: sid,
			SenderID:  q.SenderID,
			Start:     q.Start,
			End:       q.End,
			Type:      q.Type,
			Limit:     pageLimit,
		}
		if token != "" {
			if dir == "b" {
				req.Before = token
			} else {
				req.After = token
			}
		} else if q.Start != "" {
			req.Before = "END"
		}
		page, callErr := client.SearchMessages(ctx, req)
		if callErr != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return multiSessionPage{}, nil, errors.ErrUpstreamTimeout.Wrap(callErr, "Channel message.search timed out.")
			}
			return multiSessionPage{}, nil, callErr
		}
		converted, convErr := messagePageValue(page, id, selfID)
		if convErr != nil {
			return multiSessionPage{}, nil, convErr
		}
		slices.SortFunc(converted.Items, compareMergedMessages)
		nextDir, nextTok := nextLiveCursor(page, dir)
		return multiSessionPage{
			items:     converted.Items,
			nextDir:   nextDir,
			nextToken: nextTok,
		}, nil, nil
	})
	if err != nil {
		return model.MessageSearchGroup{}, err
	}

	pagination := model.MessageSearchPagination{}
	if hasMore {
		encoded, encErr := encodeSearchCursorChecked(federatedSearchCursor{
			Version:   1,
			ChannelID: id,
			Mode:      model.MessageSearchModeLive,
			Multi:     true,
			Sessions:  entries,
		})
		if encErr != nil {
			return model.MessageSearchGroup{}, encErr
		}
		pagination.HasMore = true
		pagination.AfterCursor = encoded
	}
	return model.MessageSearchGroup{
		ChannelID:      id,
		Mode:           model.MessageSearchModeLive,
		MatchSemantics: model.MessageSearchMatchLiteralSubstring,
		Items:          all,
		Pagination:     pagination,
	}, nil
}

func (s *Service) searchBackupChannel(ctx context.Context, target channelSearchTarget, q model.MessageSearchQuery, rawToken string) (model.MessageSearchGroup, error) {
	id := target.channel.ID
	if s.backups == nil {
		return model.MessageSearchGroup{}, errors.ErrNotFound
	}
	srcCtx, cancel := context.WithTimeout(ctx, s.perSourceSearchTimeout())
	defer cancel()
	e, release, err := s.backups.read(srcCtx, id)
	if err != nil {
		return model.MessageSearchGroup{}, err
	}
	defer release()

	backupQuery := model.BackupMessageSearchQuery{
		Keyword:      q.Keyword,
		SessionID:    q.SessionID,
		SubsessionID: q.SubsessionID,
		SenderID:     q.SenderID,
		Start:        q.Start,
		End:          q.End,
		Type:         q.Type,
		After:        rawToken,
		Limit:        q.Limit,
	}
	if len(target.allowedSessionIDs) > 1 && q.SessionID == "" {
		backupQuery.SessionIDs = target.allowedSessionIDs
	}
	page, err := db.New(e.handle).SearchBackupMessages(srcCtx, id, backupQuery)
	if err != nil {
		if srcCtx.Err() == context.DeadlineExceeded {
			return model.MessageSearchGroup{}, errors.ErrUpstreamTimeout.Wrap(err, "Backup message search timed out.")
		}
		return model.MessageSearchGroup{}, err
	}
	asOf, err := db.BackupAsOf(srcCtx, e.handle)
	if err != nil && srcCtx.Err() == nil {
		asOf = time.Time{}
	}
	if asOf.IsZero() {
		if info, statErr := os.Stat(filepath.Join(e.dir, "db", "backup.db")); statErr == nil {
			asOf = info.ModTime().UTC()
		}
	}
	var backupAsOf *time.Time
	if !asOf.IsZero() {
		v := asOf.UTC()
		backupAsOf = &v
	}
	pagination := model.MessageSearchPagination{HasMore: page.HasMore}
	if page.HasMore && page.AfterCursor != "" {
		pagination.AfterCursor = encodeSearchCursor(federatedSearchCursor{
			Version:      1,
			ChannelID:    id,
			Mode:         model.MessageSearchModeBackup,
			SessionID:    q.SessionID,
			SubsessionID: q.SubsessionID,
			Token:        page.AfterCursor,
		})
	}
	return model.MessageSearchGroup{
		ChannelID:      id,
		Mode:           model.MessageSearchModeBackup,
		MatchSemantics: model.MessageSearchMatchLiteralSubstring,
		BackupAsOf:     backupAsOf,
		Items:          page.Items,
		Pagination:     pagination,
	}, nil
}

func (s *Service) searchRemoteChannel(ctx context.Context, target channelSearchTarget, q model.MessageSearchQuery, lockedMode string, hasCursor bool, cursor *federatedSearchCursor) channelSearchOutcome {
	id := target.channel.ID
	if p := auth.FromContext(ctx); p != nil && !p.CanReadChannel(string(id)) {
		return errOutcome(id, errors.ErrPermissionDenied)
	}
	remotes := s.remoteChannels()
	if remotes == nil {
		if hasCursor {
			return errOutcome(id, errors.ErrConflict.New("Remote Channel is no longer available for this cursor; restart search."))
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedOfflineNoBackup, "Remote link is unavailable.")
	}
	if len(target.allowedSessionIDs) > 1 && q.SessionID == "" {
		return s.searchRemoteMultiSessions(ctx, target, q, lockedMode, cursor)
	}

	srcCtx, cancel := context.WithTimeout(ctx, s.perSourceSearchTimeout())
	defer cancel()
	query := url.Values{}
	query.Set("keyword", q.Keyword)
	for k, v := range map[string]string{
		"sessionID":    q.SessionID,
		"subsessionID": q.SubsessionID,
		"senderID":     q.SenderID,
		"start":        q.Start,
		"end":          q.End,
		"type":         q.Type,
		"source":       q.Source,
		"after":        q.After,
	} {
		if v != "" {
			query.Set(k, v)
		}
	}
	if q.Limit > 0 {
		query.Set("limit", strconv.Itoa(q.Limit))
	}
	req, err := http.NewRequestWithContext(srcCtx, http.MethodGet, "http://link"+remotePath(id, "messages", "search")+"?"+query.Encode(), nil)
	if err != nil {
		return errOutcome(id, err)
	}
	response, err := remotes.RemoteRequest(srcCtx, id, "", req)
	if err != nil {
		if hasCursor {
			return errOutcome(id, errors.ErrConflict.New("Remote Channel search source is no longer available for this cursor; restart search."))
		}
		if isSearchTimeout(err) || srcCtx.Err() == context.DeadlineExceeded {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedTimeout, searchErrorText(err))
		}
		if errors.Is(err, errors.ErrUnavailable) {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedOfflineNoBackup, searchErrorText(err))
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, searchErrorText(err))
	}
	defer response.Body.Close()

	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusNotImplemented:
		if hasCursor {
			return errOutcome(id, errors.ErrConflict.New("Remote Channel no longer supports this search cursor."))
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedRemoteUnsupported, "")
	case http.StatusConflict:
		return errOutcome(id, errors.ErrConflict.New("Remote search source changed; restart search."))
	case http.StatusBadRequest:
		if hasCursor {
			return errOutcome(id, errors.ErrInvalidArgument.New("Invalid remote search cursor or query."))
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Remote Channel rejected search query.")
	case http.StatusForbidden:
		return errOutcome(id, errors.ErrPermissionDenied)
	case http.StatusServiceUnavailable:
		if hasCursor {
			return errOutcome(id, errors.ErrConflict.New("Remote Channel is unavailable for this cursor."))
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedOfflineNoBackup, "")
	case http.StatusGatewayTimeout:
		if hasCursor {
			return errOutcome(id, errors.ErrConflict.New("Remote Channel timed out for this cursor."))
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedTimeout, "")
	default:
		if hasCursor {
			return errOutcome(id, errors.ErrUpstream)
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Remote Channel search failed.")
	}

	raw, err := io.ReadAll(io.LimitReader(response.Body, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		if hasCursor {
			return errOutcome(id, errors.ErrUpstream)
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Cannot read remote Channel search response.")
	}
	var envelope struct {
		Code *string        `json:"code"`
		Data jsontext.Value `json:"data"`
	}
	var payload struct {
		Groups []struct {
			ChannelID      base.ChannelID `json:"channelID"`
			Mode           string         `json:"mode"`
			MatchSemantics string         `json:"matchSemantics"`
			BackupAsOf     *time.Time     `json:"backupAsOf"`
			DegradedFrom   string         `json:"degradedFrom"`
			Items          []struct {
				channelclient.MessageResp
				ChannelID *base.ChannelID `json:"channelID"`
			} `json:"items"`
			Pagination struct {
				AfterCursor string `json:"afterCursor"`
				HasMore     bool   `json:"hasMore"`
			} `json:"pagination"`
		} `json:"groups"`
		Coverage struct {
			LiveSearchedChannels   []base.ChannelID `json:"liveSearchedChannels"`
			BackupSearchedChannels []base.ChannelID `json:"backupSearchedChannels"`
			UnsearchedChannels     []struct {
				ChannelID base.ChannelID `json:"channelID"`
				Reason    string         `json:"reason"`
				Error     string         `json:"error"`
			} `json:"unsearchedChannels"`
		} `json:"coverage"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Code == nil || *envelope.Code != "ok" || json.Unmarshal(envelope.Data, &payload) != nil {
		if hasCursor {
			return errOutcome(id, errors.ErrUpstream)
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Invalid remote Channel search response.")
	}
	if len(payload.Coverage.UnsearchedChannels) > 0 {
		if hasCursor {
			return errOutcome(id, errors.ErrConflict.New("Remote Channel search source is no longer available for this cursor; restart search."))
		}
		u := payload.Coverage.UnsearchedChannels[0]
		return unsearchedOutcome(id, cmp.Or(u.Reason, model.MessageSearchUnsearchedSourceError), u.Error)
	}
	if len(payload.Groups) == 0 {
		live := slices.Contains(payload.Coverage.LiveSearchedChannels, id)
		backup := slices.Contains(payload.Coverage.BackupSearchedChannels, id)
		if live {
			if lockedMode != "" && lockedMode != model.MessageSearchModeLive {
				return errOutcome(id, errors.ErrConflict.New("Remote search source changed; restart search."))
			}
			return channelSearchOutcome{channelID: id, live: true}
		}
		if backup {
			if lockedMode != "" && lockedMode != model.MessageSearchModeBackup {
				return errOutcome(id, errors.ErrConflict.New("Remote search source changed; restart search."))
			}
			return channelSearchOutcome{channelID: id, backup: true}
		}
		if hasCursor {
			return errOutcome(id, errors.ErrConflict.New("Remote Channel search source is no longer available for this cursor; restart search."))
		}
		return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Remote Channel returned empty coverage.")
	}
	g := payload.Groups[0]
	if g.ChannelID != id {
		return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Remote search result belongs to another Channel.")
	}
	if lockedMode != "" && g.Mode != lockedMode {
		return errOutcome(id, errors.ErrConflict.New("Remote search source changed; restart search."))
	}
	items := make([]model.Message, 0, len(g.Items))
	for _, rawItem := range g.Items {
		if rawItem.ChannelID != nil && *rawItem.ChannelID != id {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Remote message belongs to another Channel.")
		}
		if q.SessionID != "" && rawItem.SessionID != q.SessionID {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Remote message belongs to another session.")
		}
		if q.SubsessionID != "" && rawItem.SubsessionID != q.SubsessionID {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Remote message belongs to another subsession.")
		}
		msg, convErr := MessageValue(rawItem.MessageResp, id, target.channel.SelfID)
		if convErr != nil {
			return unsearchedOutcome(id, model.MessageSearchUnsearchedSourceError, "Invalid remote message.")
		}
		if g.Mode == model.MessageSearchModeBackup {
			msg.FromBackup = true
		}
		items = append(items, msg)
	}
	group := model.MessageSearchGroup{
		ChannelID:      id,
		Mode:           g.Mode,
		MatchSemantics: cmp.Or(g.MatchSemantics, model.MessageSearchMatchLiteralSubstring),
		BackupAsOf:     g.BackupAsOf,
		DegradedFrom:   g.DegradedFrom,
		Items:          items,
		Pagination: model.MessageSearchPagination{
			AfterCursor: g.Pagination.AfterCursor,
			HasMore:     g.Pagination.HasMore,
		},
	}
	if g.Mode == model.MessageSearchModeBackup {
		return backupOutcome(group)
	}
	return liveOutcome(group)
}

func (s *Service) searchRemoteMultiSessions(ctx context.Context, target channelSearchTarget, q model.MessageSearchQuery, lockedMode string, cursor *federatedSearchCursor) channelSearchOutcome {
	id := target.channel.ID
	hasCursor := cursor != nil
	if cursor != nil {
		lockedMode = cursor.Mode
	}

	mode := lockedMode
	var degradedFrom string
	var backupAsOf *time.Time

	all, entries, hasMore, early, err := runMultiSessionMerge(target.allowedSessionIDs, q.Limit, cursor, func(sid, _, token string, pageLimit int) (multiSessionPage, *channelSearchOutcome, error) {
		subQ := q
		subQ.SessionID = sid
		subQ.After = token
		subQ.Limit = pageLimit
		if mode != "" {
			subQ.Source = mode
		}
		subTarget := target
		subTarget.allowedSessionIDs = []string{sid}
		out := s.searchRemoteChannel(ctx, subTarget, subQ, mode, hasCursor, nil)
		if out.err != nil || out.unsearched != nil {
			return multiSessionPage{}, &out, nil
		}
		if out.live && mode == "" {
			mode = model.MessageSearchModeLive
		} else if out.backup && mode == "" {
			mode = model.MessageSearchModeBackup
		}
		var gotItems []model.Message
		var nextTok string
		if out.group != nil {
			if out.group.Mode != "" && mode == "" {
				mode = out.group.Mode
			}
			if out.group.BackupAsOf != nil && backupAsOf == nil {
				backupAsOf = out.group.BackupAsOf
			}
			if out.group.DegradedFrom != "" && degradedFrom == "" {
				degradedFrom = out.group.DegradedFrom
			}
			gotItems = out.group.Items
			if out.group.Pagination.HasMore && out.group.Pagination.AfterCursor != "" {
				nextTok = out.group.Pagination.AfterCursor
			}
		}
		return multiSessionPage{
			items:     gotItems,
			nextToken: nextTok,
		}, nil, nil
	})
	if early != nil {
		return *early
	}
	if err != nil {
		return errOutcome(id, err)
	}

	resolvedMode := cmp.Or(mode, model.MessageSearchModeLive)
	pagination := model.MessageSearchPagination{}
	if hasMore {
		encoded, encErr := encodeSearchCursorChecked(federatedSearchCursor{
			Version:   1,
			ChannelID: id,
			Mode:      resolvedMode,
			Multi:     true,
			Sessions:  entries,
		})
		if encErr != nil {
			return errOutcome(id, encErr)
		}
		pagination.HasMore = true
		pagination.AfterCursor = encoded
	}
	group := model.MessageSearchGroup{
		ChannelID:      id,
		Mode:           resolvedMode,
		MatchSemantics: model.MessageSearchMatchLiteralSubstring,
		BackupAsOf:     backupAsOf,
		DegradedFrom:   degradedFrom,
		Items:          all,
		Pagination:     pagination,
	}
	if resolvedMode == model.MessageSearchModeBackup {
		return backupOutcome(group)
	}
	return liveOutcome(group)
}

func encodeSearchCursor(c federatedSearchCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func encodeSearchCursorChecked(c federatedSearchCursor) (string, error) {
	encoded := encodeSearchCursor(c)
	if len(encoded) > maxSearchCursorBytes {
		return "", errors.ErrInvalidArgument.New("Message search cursor exceeds maximum size; narrow sessionID.")
	}
	return encoded, nil
}

func decodeSearchCursor(raw string, channelID base.ChannelID, sessionID, subsessionID, lockedMode string, remote bool, allowedSessions []string) (federatedSearchCursor, error) {
	if len(raw) > maxSearchCursorBytes {
		return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
	}
	var c federatedSearchCursor
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(data, &c) != nil || c.Version != 1 || c.ChannelID != channelID || c.SessionID != sessionID || c.SubsessionID != subsessionID {
		return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
	}
	if c.Mode != model.MessageSearchModeLive && c.Mode != model.MessageSearchModeBackup {
		return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
	}
	if lockedMode != "" && c.Mode != lockedMode {
		return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Cursor mode does not match cursor token.")
	}

	isMulti := len(allowedSessions) > 1 && sessionID == ""
	expectMulti := isMulti && (remote || c.Mode == model.MessageSearchModeLive)
	if c.Multi != expectMulti {
		return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
	}
	if !expectMulti {
		if c.Token == "" || len(c.Sessions) > 0 {
			return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
		}
		if c.Mode == model.MessageSearchModeLive && c.Direction != "a" && c.Direction != "b" {
			return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
		}
		if c.Mode == model.MessageSearchModeBackup && c.Direction != "" {
			return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
		}
		return c, nil
	}

	if c.Token != "" || c.Direction != "" || len(c.Sessions) != len(allowedSessions) {
		return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
	}
	hasRemaining := false
	for i, entry := range c.Sessions {
		if entry.SessionID != allowedSessions[i] {
			return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
		}
		if entry.Done {
			if entry.Token != "" || entry.Direction != "" || entry.Skip != 0 || entry.PageLimit != 0 {
				return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
			}
			continue
		}
		hasRemaining = true
		if entry.Skip < 0 || entry.PageLimit < 1 || entry.PageLimit > maxFederatedSearchLimit {
			return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
		}
		if remote {
			if entry.Direction != "" {
				return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
			}
			continue
		}
		if entry.Token == "" {
			if entry.Direction != "" {
				return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
			}
		} else if entry.Direction != "a" && entry.Direction != "b" {
			return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
		}
	}
	if !hasRemaining {
		return federatedSearchCursor{}, errors.ErrInvalidArgument.New("Invalid message search cursor.")
	}
	return c, nil
}
