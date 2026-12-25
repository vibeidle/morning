package channel

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/publicnet"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// source pins a query to the current connection for the persisted Channel.
func (s *Service) source(ctx context.Context, id base.ChannelID) (*channelclient.Client, error) {
	if _, err := s.store.Channel(ctx, string(id)); err != nil {
		return nil, err
	}
	return s.GetClient(id)
}

// refreshContact fetches and stores the current contact.
func (s *Service) refreshContact(ctx context.Context, id base.ChannelID, key string) (model.Contact, error) {
	if model.ToolCallerFrom(ctx).Kind == "" {
		ctx = model.WithToolCaller(ctx, "internal", "directory")
	}
	if err := s.requireTool(id, channelclient.ToolContactGet); err != nil {
		return model.Contact{}, err
	}
	client, err := s.source(ctx, id)
	if err != nil {
		return model.Contact{}, err
	}
	value, err := client.GetContact(ctx, key)
	if err != nil {
		return model.Contact{}, err
	}
	v, err := ContactValue(value, id)
	if err != nil {
		return v, sourceError(err)
	}
	if v.ID != key {
		return v, errors.ErrUpstream.New("Contact ID differs from requested ID")
	}
	if err = s.store.SaveContact(ctx, v); err == nil {
		s.wakeBackup(id)
	}
	return v, err
}

// refreshGroup fetches source group metadata and all members and atomically replaces the cache.
func (s *Service) refreshGroup(ctx context.Context, id base.ChannelID, key string) (model.Group, error) {
	if model.ToolCallerFrom(ctx).Kind == "" {
		ctx = model.WithToolCaller(ctx, "internal", "directory")
	}
	if err := s.requireTool(id, channelclient.ToolGroupGet); err != nil {
		return model.Group{}, err
	}
	client, err := s.source(ctx, id)
	if err != nil {
		return model.Group{}, err
	}
	value, err := client.GetGroup(ctx, key)
	if err != nil {
		return model.Group{}, err
	}
	v, err := GroupValue(value, id)
	if err != nil {
		return model.Group{}, sourceError(err)
	}
	members := make([]model.GroupMember, 0, len(value.Members))
	for _, member := range value.Members {
		m, err := GroupMemberValue(member, id, value.ID)
		if err != nil {
			return model.Group{}, sourceError(err)
		}
		members = append(members, m)
	}
	if v.ID != key {
		return model.Group{}, errors.ErrUpstream.New("Group ID differs from requested ID")
	}
	seen := make(map[string]bool, len(members))
	for _, m := range members {
		if seen[m.ContactID] {
			return model.Group{}, errors.ErrUpstream.New("Duplicate group member")
		}
		seen[m.ContactID] = true
	}
	if err = s.store.SaveGroup(ctx, v, members); err == nil {
		s.wakeBackup(id)
	}
	return v, err
}

func (s *Service) remoteGetSession(ctx context.Context, id base.ChannelID, key string) (model.Session, error) {
	obsEpoch, obsSeq := s.sessionTargets.BeginObservation(id)
	var value jsontext.Value
	var backup bool
	if err := s.remoteSourceJSON(ctx, id, remotePath(id, "sessions", key), nil, &value, &backup); err != nil {
		return model.Session{}, err
	}
	session, err := remoteSessionValue(value, id)
	if err == nil && session.ID != key {
		return model.Session{}, errors.ErrUpstream.New("Remote Channel returned a different session")
	}
	session.FromBackup = backup
	if err == nil && !backup {
		s.sessionTargets.Observe(id, session.ID, session.GroupID, session.ContactID, true, obsEpoch, obsSeq)
	}
	return session, err
}

// GetSession returns a scoped internal session; it does not enable archiving.
func (s *Service) GetSession(ctx context.Context, id base.ChannelID, key string) (model.Session, error) {
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.Session{}, err
	} else if remote {
		return s.remoteGetSession(ctx, id, key)
	}
	client, err := s.GetClient(id)
	if err != nil {
		return s.backupSession(ctx, id, key, err)
	}
	obsEpoch, obsSeq := s.sessionTargets.BeginObservation(id)
	value, err := client.GetSession(ctx, key)
	if err != nil {
		return s.backupSession(ctx, id, key, err)
	}
	v, err := SessionValue(value, id)
	if err != nil {
		return v, sourceError(err)
	}
	s.sessionTargets.Observe(id, v.ID, v.GroupID, v.ContactID, true, obsEpoch, obsSeq)
	rows := []model.Session{v}
	err = s.sessionProgress(ctx, id, rows)
	return rows[0], err
}

// offlineSourceError treats only connection failures as offline; source business errors retain their original classification.
func offlineSourceError(err error) bool {
	if report := errors.Describe(err); report != nil && report.Code == "channel.action_required" {
		return false
	}
	if errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrUpstreamTimeout) {
		return true
	}
	_, transport := errors.AsType[*url.Error](err)
	return transport
}

func (s *Service) remoteListSessions(ctx context.Context, id base.ChannelID, after, before, filter string, limit int) (model.SessionPage, error) {
	query := remotePage(after, before, limit)
	if filter != "" {
		query.Set("filter", filter)
	}
	obsEpoch, obsSeq := s.sessionTargets.BeginObservation(id)
	var page struct {
		Items      []jsontext.Value `json:"items"`
		Pagination base.Pagination  `json:"pagination"`
		Total      *int64           `json:"total"`
	}
	var backup bool
	if err := s.remoteSourceJSON(ctx, id, remotePath(id, "sessions"), query, &page, &backup); err != nil {
		return model.SessionPage{}, err
	}
	result := model.SessionPage{Items: []model.Session{}, Pagination: page.Pagination, Total: page.Total, FromBackup: backup}
	for _, v := range page.Items {
		row, err := remoteSessionValue(v, id)
		if err != nil {
			return model.SessionPage{}, sourceError(err)
		}
		row.FromBackup = backup
		if !backup {
			s.sessionTargets.Observe(id, row.ID, row.GroupID, row.ContactID, true, obsEpoch, obsSeq)
		}
		result.Items = append(result.Items, row)
	}
	return result, nil
}

// ListSessions keeps the source cursor while importing every item into morning.
// An empty filter retains offline backup fallback; a nonempty filter requires an online source and returns 503 when offline.
func (s *Service) ListSessions(ctx context.Context, id base.ChannelID, after, before, filter string, limit int) (model.SessionPage, error) {
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.SessionPage{}, err
	} else if remote {
		return s.remoteListSessions(ctx, id, after, before, filter, limit)
	}
	if after == "END" || limit < 0 || limit > 500 || len(after) > 8192 || len(before) > 8192 || after != "" && before != "" {
		return model.SessionPage{}, errors.ErrInvalidArgument
	}
	parsed, err := channelclient.ParseSessionFilter(filter)
	if err != nil {
		return model.SessionPage{}, err
	}
	client, err := s.GetClient(id)
	if err != nil {
		if !parsed.Empty() {
			return model.SessionPage{}, model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "Channel is offline; a session filter requires the source.")
		}
		return s.backupSessions(ctx, id, after, before, limit, err)
	}
	if !parsed.Empty() {
		if err := s.validateSessionFilter(id, filter); err != nil {
			return model.SessionPage{}, err
		}
	}
	sourceAfter, err := backupCursor(after, false)
	sourceBefore := ""
	if err == nil {
		sourceBefore, err = backupCursor(before, false)
	}
	if err != nil {
		return model.SessionPage{}, err
	}
	obsEpoch, obsSeq := s.sessionTargets.BeginObservation(id)
	page, err := client.ListSessions(ctx, sourceAfter, sourceBefore, parsed, limit)
	if err != nil {
		if !parsed.Empty() {
			if offlineSourceError(err) {
				return model.SessionPage{}, model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "Channel is offline; a session filter requires the source.")
			}
			return model.SessionPage{}, err
		}
		return s.backupSessions(ctx, id, after, before, limit, err)
	}
	result := model.SessionPage{Items: make([]model.Session, 0, len(page.Items)), Pagination: pagePagination(page.Pagination, false), Total: page.Total}
	for _, v := range page.Items {
		item, err := SessionValue(v, id)
		if err != nil {
			return model.SessionPage{}, sourceError(err)
		}
		s.sessionTargets.Observe(id, item.ID, item.GroupID, item.ContactID, true, obsEpoch, obsSeq)
		result.Items = append(result.Items, item)
	}
	s.recordSessionActivities(ctx, id, result.Items)
	return result, s.sessionProgress(ctx, id, result.Items)
}

func (s *Service) remoteListMessages(ctx context.Context, id base.ChannelID, selfID string, q model.MessageQuery) (model.MessagePage, error) {
	if q.Keyword != "" && q.Source == "" && s.IsOnline(id) {
		return model.MessagePage{}, errors.ErrInvalidArgument.New("The source does not support keyword filtering; use the Channel's search tool.")
	}
	query := remotePage(q.After, q.Before, q.Limit)
	for k, v := range map[string]string{"subsessionID": q.SubsessionID, "start": q.Start, "end": q.End, "type": q.Type, "senderID": q.SenderID, "keyword": q.Keyword, "source": q.Source} {
		if v != "" {
			query.Set(k, v)
		}
	}
	var page struct {
		ChannelID *base.ChannelID `json:"channelID"`
		Items     []struct {
			channelclient.MessageResp
			ChannelID *base.ChannelID `json:"channelID"`
		} `json:"items"`
		Pagination base.Pagination `json:"pagination"`
		Total      *int64          `json:"total"`
	}
	var backup bool
	if err := s.remoteSourceJSON(ctx, id, remotePath(id, "sessions", q.SessionID, "messages"), query, &page, &backup); err != nil {
		return model.MessagePage{}, err
	}
	if page.ChannelID != nil && *page.ChannelID != id {
		return model.MessagePage{}, errors.ErrUpstream.New("Remote message page belongs to another Channel")
	}
	messages := channelclient.MessagePage{Items: make([]channelclient.MessageResp, len(page.Items)), Total: page.Total}
	for index, item := range page.Items {
		if item.ChannelID != nil && *item.ChannelID != id {
			return model.MessagePage{}, errors.ErrUpstream.New("Remote message belongs to another Channel")
		}
		if item.SessionID != q.SessionID || item.SubsessionID != q.SubsessionID {
			return model.MessagePage{}, errors.ErrUpstream.New("Remote message belongs to another session")
		}
		messages.Items[index] = item.MessageResp
	}
	result, err := messagePageValue(messages, id, selfID)
	result.FromBackup = backup
	result.Pagination = page.Pagination
	return result, err
}

// ListMessages scopes source history to morning before any business consumer sees it.
func (s *Service) ListMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	if q.Source != "" && q.Source != "backup" {
		return model.MessagePage{}, errors.ErrInvalidArgument.New("source must be backup.")
	}
	if row, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.MessagePage{}, err
	} else if remote {
		return s.remoteListMessages(ctx, id, row.SelfID, q)
	}
	if q.After == "END" || !base.ValidKey(q.SessionID) || q.SubsessionID != "" && !base.ValidKey(q.SubsessionID) || q.Limit < 0 || q.Limit > 500 || len(q.After) > 8192 || len(q.Before) > 8192 || q.After != "" && q.Before != "" || q.SenderID != "" && !base.ValidKey(q.SenderID) || q.Type != "" && !base.ValidKey(q.Type) || utf8.RuneCountInString(q.Keyword) > 4096 {
		return model.MessagePage{}, errors.ErrInvalidArgument
	}
	if q.Source == "backup" {
		return s.directBackupMessages(ctx, id, q)
	}
	request := channelclient.MessageQuery{SessionID: q.SessionID, SubsessionID: q.SubsessionID, Start: q.Start, End: q.End, After: q.After, Before: q.Before, Limit: q.Limit, Type: q.Type, SenderID: q.SenderID}
	client, selfID, err := s.clientWithSelfID(id)
	if err != nil {
		return s.backupMessages(ctx, id, q, err)
	}
	if q.Keyword != "" {
		return model.MessagePage{}, errors.ErrInvalidArgument.New("The source does not support keyword filtering; use the Channel's search tool.")
	}
	request.After, err = backupCursor(q.After, false)
	if err == nil {
		request.Before, err = backupCursor(q.Before, false)
	}
	if err != nil {
		return model.MessagePage{}, err
	}
	page, err := client.ListMessages(ctx, request)
	if err != nil {
		return s.backupMessages(ctx, id, q, err)
	}
	return messagePageValue(page, id, selfID)
}

// messagePageValue converts a source page and adds trusted Channel ownership; the caller still wraps cursors by source.
func messagePageValue(page channelclient.MessagePage, id base.ChannelID, selfID string) (model.MessagePage, error) {
	result := model.MessagePage{Items: make([]model.Message, 0, len(page.Items)), Pagination: pagePagination(page.Pagination, false), Total: page.Total}
	for _, v := range page.Items {
		item, err := MessageValue(v, id, selfID)
		if err != nil {
			return model.MessagePage{}, sourceError(err)
		}
		result.Items = append(result.Items, item)
	}
	if err := validatePageSubsessionGraph(result.Items); err != nil {
		return model.MessagePage{}, err
	}
	return result, nil
}

// validatePageSubsessionGraph rejects multiple anchors for one child and subsession cycles within the same source page.
func validatePageSubsessionGraph(items []model.Message) error {
	anchors := make(map[string]string, len(items))
	parents := make(map[string]string)
	for _, item := range items {
		if item.Subsessions.IsSQLNull() {
			continue
		}
		summaries, err := item.DecodeSubsessions()
		if err != nil {
			return invalidSubsessionGraph(err)
		}
		for _, summary := range summaries {
			if previous, ok := anchors[summary.ID]; ok && previous != item.ID {
				return invalidSubsessionGraph(errors.ErrUpstream.New("Channel declared one child thread under multiple anchors."))
			}
			anchors[summary.ID] = item.ID
			parents[summary.ID] = item.SubsessionID
		}
	}
	for child := range parents {
		seen := make(map[string]bool)
		for current := child; current != ""; {
			if seen[current] {
				return invalidSubsessionGraph(errors.ErrUpstream.New("Channel returned a cyclic subsession graph."))
			}
			seen[current] = true
			next, ok := parents[current]
			if !ok {
				break
			}
			current = next
		}
	}
	return nil
}

// GetMessage reads one native message into the same internal model as stored messages.
func (s *Service) GetMessage(ctx context.Context, id base.ChannelID, sessionID, key string) (model.Message, error) {
	if row, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.Message{}, err
	} else if remote {
		var value channelclient.MessageResp
		if err := s.remoteJSON(ctx, id, remotePath(id, "sessions", sessionID, "messages", key), nil, &value); err != nil {
			return model.Message{}, err
		}
		return MessageValue(value, id, row.SelfID)
	}
	client, selfID, err := s.clientWithSelfID(id)
	if err != nil {
		return s.backupMessage(ctx, id, sessionID, key, err)
	}
	value, err := client.GetMessage(ctx, sessionID, key)
	if err != nil {
		return s.backupMessage(ctx, id, sessionID, key, err)
	}
	v, err := MessageValue(value, id, selfID)
	return v, sourceError(err)
}

const (
	maxMessageContextWindow = 50
	maxContextPages         = 20
	contextSkipPageLimit    = 50
)

// GetMessageContext fetches one target message together with up to before/after surrounding messages
// in chronological order, preserving bidirectional cursors and backup provenance.
func (s *Service) GetMessageContext(ctx context.Context, channelID, sessionID, messageID string, before, after int) (model.MessageContext, error) {
	id := base.ChannelID(channelID)
	if err := id.Validate(); err != nil {
		return model.MessageContext{}, errors.ErrInvalidArgument.New("Invalid channelID.")
	}
	if !base.ValidKey(sessionID) || !base.ValidKey(messageID) {
		return model.MessageContext{}, errors.ErrInvalidArgument.New("Invalid sessionID or messageID.")
	}
	if before < 0 || before > maxMessageContextWindow || after < 0 || after > maxMessageContextWindow {
		return model.MessageContext{}, errors.ErrInvalidArgument.New("before and after must be between 0 and 50.")
	}
	target, err := s.GetMessage(ctx, id, sessionID, messageID)
	if err != nil {
		return model.MessageContext{}, err
	}
	out := model.MessageContext{
		Target:     target,
		Items:      []model.Message{target},
		FromBackup: target.FromBackup,
	}
	if target.Time.IsZero() || (before == 0 && after == 0) {
		return out, nil
	}

	source := ""
	if target.FromBackup {
		source = "backup"
	}
	targetTime := target.Time.UTC().Format(time.RFC3339Nano)

	var beforeItems []model.Message
	var lastBeforePage model.MessagePage
	if before > 0 {
		beforeEnd := ""
		if nextSec := target.Time.UTC().Add(time.Second); nextSec.Year() <= 9999 {
			beforeEnd = nextSec.Format(time.RFC3339Nano)
		}
		beforeSource := source
		prevCursor := "END"
		limit := before + 1
		seenBefore := make(map[string]bool, before)
		seenCursors := map[string]bool{}
		for range maxContextPages {
			page, err := s.ListMessages(ctx, id, model.MessageQuery{
				SessionID:    sessionID,
				SubsessionID: target.SubsessionID,
				End:          beforeEnd,
				Before:       prevCursor,
				Limit:        limit,
				Source:       beforeSource,
			})
			if err != nil {
				return model.MessageContext{}, err
			}
			out.FromBackup = out.FromBackup || page.FromBackup
			if page.FromBackup {
				beforeSource = "backup"
			}
			prevCount := len(beforeItems)
			pageBefore := collectContextSide(page.Items, target, -1, seenBefore)
			if prevCount == 0 && len(pageBefore) > before {
				overshoot := len(pageBefore) - before
				alignLimit := len(page.Items) - overshoot
				if alignLimit > 0 {
					alignPage, err := s.ListMessages(ctx, id, model.MessageQuery{
						SessionID:    sessionID,
						SubsessionID: target.SubsessionID,
						End:          beforeEnd,
						Before:       prevCursor,
						Limit:        alignLimit,
						Source:       beforeSource,
					})
					if err != nil {
						return model.MessageContext{}, err
					}
					out.FromBackup = out.FromBackup || alignPage.FromBackup
					beforeItems = collectContextSide(alignPage.Items, target, -1, make(map[string]bool, before))
					if len(beforeItems) > before {
						beforeItems = beforeItems[len(beforeItems)-before:]
					}
					lastBeforePage = alignPage
				} else {
					beforeItems = pageBefore[overshoot:]
					lastBeforePage = page
				}
				break
			}
			beforeItems = append(beforeItems, pageBefore...)
			lastBeforePage = page
			if len(beforeItems) >= before || !page.Pagination.HasMoreBefore || page.Pagination.BeforeCursor == "" {
				break
			}
			cursor := page.Pagination.BeforeCursor
			if seenCursors[cursor] {
				break
			}
			seenCursors[cursor] = true
			prevCursor = cursor
			if len(beforeItems) > 0 || (len(page.Items) > 0 && compareContextMessages(page.Items[0], target) == 0) {
				limit = before - len(beforeItems)
			} else {
				limit = min(max(before+1, contextSkipPageLimit), 500)
			}
		}
		slices.SortFunc(beforeItems, compareContextMessages)
		if len(beforeItems) > before {
			beforeItems = beforeItems[len(beforeItems)-before:]
		}
	}

	var afterItems []model.Message
	var lastForwardPage model.MessagePage
	if after > 0 {
		forwardSource := source
		prevCursor := ""
		limit := after + 1
		seenAfter := make(map[string]bool, after)
		seenCursors := map[string]bool{}
		for range maxContextPages {
			page, err := s.ListMessages(ctx, id, model.MessageQuery{
				SessionID:    sessionID,
				SubsessionID: target.SubsessionID,
				Start:        targetTime,
				After:        prevCursor,
				Limit:        limit,
				Source:       forwardSource,
			})
			if err != nil {
				return model.MessageContext{}, err
			}
			out.FromBackup = out.FromBackup || page.FromBackup
			if page.FromBackup {
				forwardSource = "backup"
			}
			prevCount := len(afterItems)
			pageAfter := collectContextSide(page.Items, target, 1, seenAfter)
			if prevCount == 0 && len(pageAfter) > after {
				overshoot := len(pageAfter) - after
				alignLimit := len(page.Items) - overshoot
				if alignLimit > 0 {
					alignPage, err := s.ListMessages(ctx, id, model.MessageQuery{
						SessionID:    sessionID,
						SubsessionID: target.SubsessionID,
						Start:        targetTime,
						After:        prevCursor,
						Limit:        alignLimit,
						Source:       forwardSource,
					})
					if err != nil {
						return model.MessageContext{}, err
					}
					out.FromBackup = out.FromBackup || alignPage.FromBackup
					afterItems = collectContextSide(alignPage.Items, target, 1, make(map[string]bool, after))
					if len(afterItems) > after {
						afterItems = afterItems[:after]
					}
					lastForwardPage = alignPage
				} else {
					afterItems = pageAfter[:after]
					lastForwardPage = page
				}
				break
			}
			afterItems = append(afterItems, pageAfter...)
			lastForwardPage = page
			if len(afterItems) >= after || !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor == "" {
				break
			}
			cursor := page.Pagination.AfterCursor
			if seenCursors[cursor] {
				break
			}
			seenCursors[cursor] = true
			prevCursor = cursor
			if len(afterItems) > 0 || (len(page.Items) > 0 && compareContextMessages(page.Items[len(page.Items)-1], target) == 0) {
				limit = after - len(afterItems)
			} else {
				limit = min(max(after+1, contextSkipPageLimit), 500)
			}
		}
		slices.SortFunc(afterItems, compareContextMessages)
		if len(afterItems) > after {
			afterItems = afterItems[:after]
		}
	}

	out.Items = mergeUniqueContextMessages(beforeItems, afterItems, target)
	if before > 0 && len(beforeItems) > 0 && len(lastBeforePage.Items) > 0 && lastBeforePage.Items[0].ID == beforeItems[0].ID && lastBeforePage.Pagination.HasMoreBefore && lastBeforePage.Pagination.BeforeCursor != "" {
		out.BeforeCursor = lastBeforePage.Pagination.BeforeCursor
	}
	if after > 0 && len(afterItems) > 0 && len(lastForwardPage.Items) > 0 && lastForwardPage.Items[len(lastForwardPage.Items)-1].ID == afterItems[len(afterItems)-1].ID && lastForwardPage.Pagination.HasMoreAfter && lastForwardPage.Pagination.AfterCursor != "" {
		out.AfterCursor = lastForwardPage.Pagination.AfterCursor
	}
	return out, nil
}

func compareContextMessages(a, b model.Message) int {
	if !a.Time.Equal(b.Time) {
		if a.Time.Before(b.Time) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func mergeUniqueContextMessages(before, forward []model.Message, target model.Message) []model.Message {
	byID := make(map[string]model.Message, len(before)+len(forward)+1)
	for _, m := range before {
		if _, exists := byID[m.ID]; !exists {
			byID[m.ID] = m
		}
	}
	for _, m := range forward {
		if _, exists := byID[m.ID]; !exists {
			byID[m.ID] = m
		}
	}
	byID[target.ID] = target
	out := make([]model.Message, 0, len(byID))
	for _, m := range byID {
		out = append(out, m)
	}
	slices.SortFunc(out, compareContextMessages)
	return out
}

func collectContextSide(items []model.Message, target model.Message, dir int, seen map[string]bool) []model.Message {
	var out []model.Message
	for _, m := range items {
		if m.ID == target.ID || seen[m.ID] {
			continue
		}
		cmp := compareContextMessages(m, target)
		if (dir < 0 && cmp < 0) || (dir > 0 && cmp > 0) {
			seen[m.ID] = true
			out = append(out, m)
		}
	}
	return out
}

// GetSubsession queries the source online and refreshes existing backups; offline, it reads backup rows and falls back to the anchor summary when no row exists.
func (s *Service) GetSubsession(ctx context.Context, id base.ChannelID, sessionID, subsessionID string) (model.Subsession, bool, error) {
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.Subsession{}, false, err
	} else if remote {
		var value channelclient.SubsessionResp
		if err := s.remoteJSON(ctx, id, remotePath(id, "sessions", sessionID, "subsessions", subsessionID), nil, &value); err != nil {
			return model.Subsession{}, false, err
		}
		row, err := SubsessionValue(value, id)
		return row, false, err
	}
	if !base.ValidKey(sessionID) || !base.ValidKey(subsessionID) {
		return model.Subsession{}, false, errors.ErrInvalidArgument
	}
	client, err := s.GetClient(id)
	if err == nil {
		value, callErr := client.GetSubsession(ctx, sessionID, subsessionID)
		if callErr == nil {
			row, convertErr := SubsessionValue(value, id)
			if convertErr != nil {
				return model.Subsession{}, false, sourceError(convertErr)
			}
			if err = s.saveBackupSubsession(ctx, id, row); err != nil {
				return model.Subsession{}, false, sourceError(err)
			}
			return row, false, nil
		}
		err = callErr
	}
	return s.backupSubsession(ctx, id, sessionID, subsessionID, err)
}

// SubsessionValue adds trusted Channel ownership and converts a source subsession snapshot.
func SubsessionValue(value channelclient.SubsessionResp, id base.ChannelID) (model.Subsession, error) {
	if len(value.Name) > model.MaxSubsessionNameBytes || !validFields(value.Name, value.Content) || value.ReplyCount < 0 || base.ValidateTime(&value.LastReplyTime) != nil {
		return model.Subsession{}, errors.ErrUpstream.New("Invalid Channel subsession fields.")
	}
	payload, err := optionalJSON(value.Payload)
	if err != nil {
		return model.Subsession{}, err
	}
	return model.Subsession{ChannelID: id, SessionID: value.SessionID, ID: value.ID, AnchorMessageID: value.AnchorMessageID, Name: value.Name, ReplyCount: int64(value.ReplyCount), LastReplyTime: sqltype.NormalizeTime(value.LastReplyTime), Content: value.Content, Payload: payload}, nil
}

// GetFile reads /files from the specified Channel, preserving descriptive suffixes and query strings; offline GET/HEAD falls back to downloaded backups.
// It returns 2xx, 304, 416, or 302 with a validated Location; callers close Body and follow redirects themselves when bytes are needed.
// Losing the selected connection before receiving headers also permits the offline fallback.
func (s *Service) GetFile(ctx context.Context, id base.ChannelID, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	if base.FileID(ref.FileID).Validate() != nil || (method != http.MethodGet && method != http.MethodHead) {
		return nil, errors.ErrInvalidArgument
	}
	client, remote, err := s.fileClient(ctx, id, true)
	if err != nil {
		if remote {
			return nil, err
		}
		return s.backupFile(ctx, id, ref.FileID, method, header, err)
	}
	response, err := client.GetFile(ctx, method, ref, header)
	if err != nil {
		if remote {
			if errors.Is(err, errors.ErrUnavailable) {
				return nil, errors.ErrUnavailable
			}
			return nil, err
		}
		if transport, ok := errors.AsType[*url.Error](err); ok && errors.Is(err, errors.ErrUpstream) {
			if current, lookupErr := s.GetClient(id); lookupErr != nil || current != client {
				err = errors.ErrUnavailable.Wrap(transport, "Channel disconnected during file read.")
			}
		}
		return s.backupFile(ctx, id, ref.FileID, method, header, err)
	}
	return response, nil
}

// redirectClient connects only to public addresses when following Channel 302 responses, carrying no morning or Channel credentials.
var redirectClient = publicnet.Client(time.Minute, nil)

// OpenFile reads complete Channel file bytes: the public client safely follows at most five HTTPS redirects after a 302,
// accepting only a 200 body as content, never saving redirect bodies as files. Callers close the returned Body.
func (s *Service) OpenFile(ctx context.Context, id base.ChannelID, ref mediaref.Reference) (*http.Response, error) {
	response, err := s.GetFile(ctx, id, http.MethodGet, ref, nil)
	if err != nil {
		return nil, err
	}
	for redirects := 0; response.StatusCode == http.StatusFound; redirects++ {
		target := response.Header.Get("Location")
		response.Body.Close()
		if redirects >= 5 || !channelclient.ValidRedirect(target) {
			return nil, errors.ErrUpstream.New("Invalid file redirect.")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, errors.ErrUpstream.New("Invalid file redirect.")
		}
		if response, err = publicnet.DoWithIdleTimeout(redirectClient, req, time.Minute); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.ErrUpstream.Wrap(err, "File download failed.")
		}
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, errors.ErrUpstream.New(fmt.Sprintf("File HTTP status %d", response.StatusCode))
	}
	return response, nil
}

// sourceError marks source validation failures as upstream errors, retaining their original cause.
// An already classified upstream error keeps its safe field detail.
func sourceError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, model.ErrInvalidSubsessionGraph) {
		return invalidSubsessionGraph(err)
	}
	if errors.Is(err, errors.ErrUpstream) {
		return err
	}
	return errors.ErrUpstream.Wrap(err, "Invalid Channel data.")
}

// GetChannel returns morning's persisted Channel identity, hiding unenabled remote Channels.
func (s *Service) GetChannel(ctx context.Context, id string) (model.Channel, error) {
	ch, err := s.store.Channel(ctx, id)
	if err != nil {
		return model.Channel{}, err
	}
	enabled, err := s.store.IsChannelEnabled(ctx, ch)
	if err != nil {
		return model.Channel{}, err
	}
	if !enabled {
		return model.Channel{}, errors.ErrNotFound
	}
	return ch, nil
}

// GetRawChannel returns morning's persisted Channel row without applying the remote enablement filter.
// Callers must enforce admin + detached authorization before exposing unenabled remote Channels.
func (s *Service) GetRawChannel(ctx context.Context, id string) (model.Channel, error) {
	return s.store.Channel(ctx, id)
}

// ListChannelsIncludingIDs lists visible Channels and, for unrestricted admin callers, also includes extraIDs
// (used to surface detached disabled/undecided remote Channels on admin management views).
func (s *Service) ListChannelsIncludingIDs(ctx context.Context, page model.Page, extraIDs map[base.ChannelID]bool) ([]model.Channel, error) {
	p := auth.FromContext(ctx)
	if len(extraIDs) == 0 || p == nil || !p.IsAdmin() || model.ViewScopeFromContext(ctx) != nil {
		return s.ListChannels(ctx, page)
	}
	enabledSet, err := s.store.EnabledChannelIDSet(ctx)
	if err != nil {
		return nil, err
	}
	allowed := make([]string, 0, len(enabledSet)+len(extraIDs))
	seen := make(map[base.ChannelID]bool, len(enabledSet)+len(extraIDs))
	for id := range enabledSet {
		seen[id] = true
		allowed = append(allowed, string(id))
	}
	for id := range extraIDs {
		if !seen[id] {
			seen[id] = true
			allowed = append(allowed, string(id))
		}
	}
	if len(allowed) == 0 {
		return []model.Channel{}, nil
	}
	return s.store.Channels(ctx, page, allowed)
}

// ListChannels lists cached Channel resources independently of connection state, excluding unenabled remote Channels.
func (s *Service) ListChannels(ctx context.Context, page model.Page) ([]model.Channel, error) {
	enabledSet, err := s.store.EnabledChannelIDSet(ctx)
	if err != nil {
		return nil, err
	}
	filterEnabled := func(candidates []string) []string {
		if candidates == nil {
			out := make([]string, 0, len(enabledSet))
			for id := range enabledSet {
				out = append(out, string(id))
			}
			return out
		}
		out := make([]string, 0, len(candidates))
		for _, id := range candidates {
			if enabledSet[base.ChannelID(id)] {
				out = append(out, id)
			}
		}
		return out
	}

	if vs := model.ViewScopeFromContext(ctx); vs != nil {
		switch vs.Kind {
		case model.ViewScopeKindChannel:
			if !vs.CanReadChannel(vs.ID) || !enabledSet[base.ChannelID(vs.ID)] {
				return []model.Channel{}, nil
			}
			return s.store.Channels(ctx, page, []string{vs.ID})
		case model.ViewScopeKindPlugin:
			if !vs.HasPermission(model.PluginPermChannelsRead) {
				return []model.Channel{}, nil
			}
			allowed := filterEnabled(s.visibleChannelIDs(vs.Principal))
			if len(allowed) == 0 {
				return []model.Channel{}, nil
			}
			return s.store.Channels(ctx, page, allowed)
		}
	}
	allowed := filterEnabled(s.visibleChannelIDs(auth.FromContext(ctx)))
	if len(allowed) == 0 {
		return []model.Channel{}, nil
	}
	return s.store.Channels(ctx, page, allowed)
}

// ListContacts lists synced contacts, which remain readable when the source is offline.
func (s *Service) ListContacts(ctx context.Context, id string, q model.ContactFilter) ([]model.Contact, int64, error) {
	if _, remote, err := s.remoteRow(ctx, base.ChannelID(id)); err != nil {
		return nil, 0, err
	} else if remote {
		return s.remoteContacts(ctx, base.ChannelID(id), q)
	}
	return s.store.Contacts(ctx, id, q)
}

// GetContact reads a synced contact by Channel and source key.
func (s *Service) GetContact(ctx context.Context, id, key string, flush bool) (model.Contact, error) {
	if _, remote, err := s.remoteRow(ctx, base.ChannelID(id)); err != nil {
		return model.Contact{}, err
	} else if remote {
		var value channelclient.ContactResp
		query := url.Values{}
		if flush {
			query.Set("flush", "true")
		}
		if err := s.remoteJSON(ctx, base.ChannelID(id), remotePath(base.ChannelID(id), "contacts", key), query, &value); err != nil {
			return model.Contact{}, err
		}
		return ContactValue(value, base.ChannelID(id))
	}
	if flush {
		return s.refreshContact(ctx, base.ChannelID(id), key)
	}
	return s.store.Contact(ctx, id, key)
}

// GetContactDetail reads a synced contact and its synced group memberships, using one remote request for linked Channels.
func (s *Service) GetContactDetail(ctx context.Context, id, key string, flush bool) (model.Contact, []model.ContactGroup, error) {
	if _, remote, err := s.remoteRow(ctx, base.ChannelID(id)); err != nil {
		return model.Contact{}, nil, err
	} else if remote {
		var payload struct {
			channelclient.ContactResp
			Groups []struct {
				GroupID   string `json:"groupID"`
				GroupName string `json:"groupName"`
				NickName  string `json:"nickName"`
			} `json:"groups"`
		}
		query := url.Values{}
		if flush {
			query.Set("flush", "true")
		}
		if err := s.remoteJSON(ctx, base.ChannelID(id), remotePath(base.ChannelID(id), "contacts", key), query, &payload); err != nil {
			return model.Contact{}, nil, err
		}
		contact, err := ContactValue(payload.ContactResp, base.ChannelID(id))
		if err != nil {
			return model.Contact{}, nil, err
		}
		rows := make([]model.ContactGroup, len(payload.Groups))
		for i, g := range payload.Groups {
			rows[i] = model.ContactGroup{GroupID: g.GroupID, GroupName: g.GroupName, NickName: g.NickName}
		}
		return contact, rows, nil
	}
	var value model.Contact
	var err error
	if flush {
		value, err = s.refreshContact(ctx, base.ChannelID(id), key)
	} else {
		value, err = s.store.Contact(ctx, id, key)
	}
	if err != nil {
		return model.Contact{}, nil, err
	}
	groups, err := s.store.ContactGroups(ctx, id, key)
	if err != nil {
		return model.Contact{}, nil, err
	}
	return value, groups, nil
}

// ListGroups lists cached groups for the Channel.
func (s *Service) ListGroups(ctx context.Context, id string, q model.GroupFilter) ([]model.Group, int64, error) {
	if _, remote, err := s.remoteRow(ctx, base.ChannelID(id)); err != nil {
		return nil, 0, err
	} else if remote {
		return s.remoteGroups(ctx, base.ChannelID(id), q)
	}
	return s.store.Groups(ctx, id, q)
}

// GetGroup returns cached group metadata.
func (s *Service) GetGroup(ctx context.Context, id, key string, flush bool) (model.Group, error) {
	if _, remote, err := s.remoteRow(ctx, base.ChannelID(id)); err != nil {
		return model.Group{}, err
	} else if remote {
		var value channelclient.GroupResp
		query := url.Values{}
		if flush {
			query.Set("flush", "true")
		}
		if err := s.remoteJSON(ctx, base.ChannelID(id), remotePath(base.ChannelID(id), "groups", key), query, &value); err != nil {
			return model.Group{}, err
		}
		return GroupValue(value, base.ChannelID(id))
	}
	if flush {
		return s.refreshGroup(ctx, base.ChannelID(id), key)
	}
	return s.store.Group(ctx, id, key)
}

// ListGroupMembers reads cached group membership.
func (s *Service) ListGroupMembers(ctx context.Context, id, group, key string, q model.Page, flush bool) ([]model.GroupMember, int64, error) {
	if _, remote, err := s.remoteRow(ctx, base.ChannelID(id)); err != nil {
		return nil, 0, err
	} else if remote {
		return s.remoteMembers(ctx, base.ChannelID(id), group, key, q, flush)
	}
	if flush {
		if _, err := s.refreshGroup(ctx, base.ChannelID(id), group); err != nil {
			return nil, 0, err
		}
	}
	return s.store.Members(ctx, id, group, key, q)
}

// ListGroupMemberViews reads enriched group members with optional pinyin keyword and friend/stranger filters.
// Mixing flush=true with keyword or filter is rejected with 400 InvalidArgument; default and filtered paths are strictly read-only.
func (s *Service) ListGroupMemberViews(ctx context.Context, id, group, contactID, keyword, filter string, q model.Page, flush bool) ([]model.GroupMemberView, int64, error) {
	if p := auth.FromContext(ctx); p != nil && p.Kind == auth.InstanceLink {
		return nil, 0, errors.ErrPermissionDenied.New("Instance links cannot query enhanced group members")
	}
	kw := strings.TrimSpace(keyword)
	flt := strings.TrimSpace(filter)
	if flt != "" && flt != "all" && flt != "friend" && flt != "stranger" {
		return nil, 0, errors.ErrInvalidArgument.New("filter must be all, friend, or stranger")
	}
	if len(kw) > 4096 {
		return nil, 0, errors.ErrInvalidArgument.New("keyword exceeds maximum length")
	}
	if flush && (kw != "" || flt != "") {
		return nil, 0, errors.ErrInvalidArgument.New("flush=1 cannot be combined with keyword or filter")
	}
	if _, remote, err := s.remoteRow(ctx, base.ChannelID(id)); err != nil {
		return nil, 0, err
	} else if remote {
		return s.remoteMemberViews(ctx, base.ChannelID(id), group, contactID, kw, flt, q, flush)
	}
	if flush {
		if _, err := s.refreshGroup(ctx, base.ChannelID(id), group); err != nil {
			return nil, 0, err
		}
	}
	return s.store.GroupMemberViews(ctx, id, group, contactID, kw, flt, q)
}

// GetContactGroups reads only the currently synced member directory without triggering a group refresh.
func (s *Service) GetContactGroups(ctx context.Context, id, key string) ([]model.ContactGroup, error) {
	if _, remote, err := s.remoteRow(ctx, base.ChannelID(id)); err != nil {
		return nil, err
	} else if remote {
		var value struct {
			Groups []struct {
				GroupID   string `json:"groupID"`
				GroupName string `json:"groupName"`
				NickName  string `json:"nickName"`
			} `json:"groups"`
		}
		if err := s.remoteJSON(ctx, base.ChannelID(id), remotePath(base.ChannelID(id), "contacts", key), nil, &value); err != nil {
			return nil, err
		}
		rows := make([]model.ContactGroup, len(value.Groups))
		for i, g := range value.Groups {
			rows[i] = model.ContactGroup{GroupID: g.GroupID, GroupName: g.GroupName, NickName: g.NickName}
		}
		return rows, nil
	}
	return s.store.ContactGroups(ctx, id, key)
}

// ListSubmessages reads submessages on demand: built-in Channels use the business database, external Channels proxy online, and offline reads do not use backups.
func (s *Service) ListSubmessages(ctx context.Context, id base.ChannelID, q model.SubmessageQuery) (model.SubmessagePage, error) {
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.SubmessagePage{}, err
	} else if remote {
		var page channelclient.SubmessagePage
		if err := s.remoteJSON(ctx, id, remotePath(id, "sessions", q.SessionID, "messages", q.MessageID, "submessages"), remotePage(q.After, q.Before, q.Limit), &page); err != nil {
			return model.SubmessagePage{}, err
		}
		result, err := submessagePageValue(page)
		result.Pagination = page.Pagination
		return result, err
	}
	if q.After == "END" || q.Limit < 0 || q.Limit > 500 || len(q.After) > 8192 || len(q.Before) > 8192 || q.After != "" && q.Before != "" || !base.ValidKey(q.SessionID) || !base.ValidKey(q.MessageID) {
		return model.SubmessagePage{}, errors.ErrInvalidArgument
	}
	client, err := s.GetClient(id)
	if err != nil {
		return model.SubmessagePage{}, model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "Channel is offline; external submessages are not stored on the server.")
	}
	after, err := backupCursor(q.After, false)
	if err != nil {
		return model.SubmessagePage{}, err
	}
	before, err := backupCursor(q.Before, false)
	if err != nil {
		return model.SubmessagePage{}, err
	}
	page, err := client.ListSubmessages(ctx, q.SessionID, q.MessageID, after, before, q.Limit)
	if err != nil {
		return model.SubmessagePage{}, err
	}
	return submessagePageValue(page)
}

// submessagePageValue converts source blocks to internal values without persisting source data; cursors retain source scope.
func submessagePageValue(page channelclient.SubmessagePage) (model.SubmessagePage, error) {
	result := model.SubmessagePage{Items: make([]model.Submessage, 0, len(page.Items)), Pagination: pagePagination(page.Pagination, false), Total: page.Total}
	for _, item := range page.Items {
		if !model.ValidSubmessageType(item.Type) || !model.ValidSubmessageStatus(item.Status) {
			return model.SubmessagePage{}, errors.ErrUpstream.New("Channel returned an invalid submessage type or status.")
		}
		media, err := sqltype.EncodeJSON(defaultSlice(item.Media))
		if err != nil {
			return model.SubmessagePage{}, err
		}
		mentions, err := sqltype.EncodeJSON(defaultSlice(item.Mentions))
		if err != nil {
			return model.SubmessagePage{}, err
		}
		data, err := optionalJSON(item.Data)
		if err != nil {
			return model.SubmessagePage{}, err
		}
		payload, err := optionalJSON(item.Payload)
		if err != nil {
			return model.SubmessagePage{}, err
		}
		result.Items = append(result.Items, model.Submessage{ID: item.ID, Position: int64(item.Position), Step: item.Step, SenderID: item.SenderID, SenderName: item.SenderName, Time: item.Time, Type: item.Type, Status: item.Status, Content: item.Content, Media: media, Mentions: mentions, Data: data, Payload: payload, Truncated: item.Truncated})
	}
	return result, nil
}

func defaultSlice[T any](value []T) []T {
	if value == nil {
		return []T{}
	}
	return value
}

func optionalJSON(raw jsontext.Value) (sqltype.JSON, error) {
	if len(raw) == 0 {
		return sqltype.JSON{}, nil
	}
	return sqltype.ParseJSON(raw)
}
