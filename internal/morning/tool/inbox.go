package tool

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// InboxChannels supplies channel, session, and message listing needed by inbox.unanswered_mentions.
type InboxChannels interface {
	ListChannels(context.Context, model.Page) ([]model.Channel, error)
	ListSessions(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error)
	ListMessages(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error)
}

type unansweredMentionsInput struct {
	ChannelIDs            []base.ChannelID `json:"channelIDs"`
	LookbackHours         int              `json:"lookbackHours"`
	Limit                 int              `json:"limit"`
	MaxSessionsPerChannel int              `json:"maxSessionsPerChannel"`
}

// UnansweredMentionItem represents one recent @-mention of self with no subsequent IsSelf reply in the same session.
type UnansweredMentionItem struct {
	MessageURI  string `json:"messageURI"`
	SessionURI  string `json:"sessionURI"`
	ChannelID   string `json:"channelID"`
	ChannelName string `json:"channelName"`
	SessionID   string `json:"sessionID"`
	SessionName string `json:"sessionName"`
	MessageID   string `json:"messageID"`
	SenderID    string `json:"senderID"`
	SenderName  string `json:"senderName"`
	Snippet     string `json:"snippet"`
	Time        string `json:"time"`
}

type unansweredMentionsOutput struct {
	Items           []UnansweredMentionItem `json:"items"`
	Total           int                     `json:"total"`
	ScannedChannels int                     `json:"scannedChannels"`
	Warnings        []string                `json:"warnings,omitempty"`
}

const (
	defaultInboxLookbackHours = 72
	maxInboxLookbackHours     = 720
	defaultInboxLimit         = 30
	maxInboxLimit             = 100
	defaultMaxInboxSessions   = 15
	maxInboxSessions          = 50
	maxInboxMessagePages      = 5
	inboxMessagePageLimit     = 100
	maxMentionSnippetRunes    = 240
)

const unansweredMentionsSchema = `{"type":"object","properties":{"channelIDs":{"type":"array","items":{"type":"string"}},"lookbackHours":{"type":"integer","minimum":1,"maximum":720},"limit":{"type":"integer","minimum":1,"maximum":100},"maxSessionsPerChannel":{"type":"integer","minimum":1,"maximum":50}},"additionalProperties":false}`

// InboxEntries exposes read-only inbox triage tools across authorized channels.
func InboxEntries(accounts Accounts, channels InboxChannels) []agenttool.Entry {
	unanswered := builtin(
		"inbox.unanswered_mentions",
		"Find unanswered mentions",
		"Surface messages across authorized Channels where IsMentionSelf is true and no subsequent IsSelf reply exists in the same conversation.",
		true,
		false,
		30,
		unansweredMentionsSchema,
		"inbox", "mentions", "unanswered", "triage", "reply", "attention",
	)
	return []agenttool.Entry{
		entry(accounts, unanswered, func(ctx context.Context, a Access, in unansweredMentionsInput) (any, error) {
			if channels == nil {
				return nil, errors.ErrUnavailable.New("Channel service is not configured")
			}
			return findUnansweredMentions(ctx, a, channels, in)
		}),
	}
}

func findUnansweredMentions(ctx context.Context, a Access, channels InboxChannels, in unansweredMentionsInput) (unansweredMentionsOutput, error) {
	lookbackHours := in.LookbackHours
	if lookbackHours <= 0 {
		lookbackHours = defaultInboxLookbackHours
	}
	if lookbackHours > maxInboxLookbackHours {
		lookbackHours = maxInboxLookbackHours
	}
	limit := in.Limit
	if limit <= 0 {
		limit = defaultInboxLimit
	}
	if limit > maxInboxLimit {
		limit = maxInboxLimit
	}
	maxSessions := in.MaxSessionsPerChannel
	if maxSessions <= 0 {
		maxSessions = defaultMaxInboxSessions
	}
	if maxSessions > maxInboxSessions {
		maxSessions = maxInboxSessions
	}

	var allowSet map[base.ChannelID]bool
	if len(in.ChannelIDs) > 0 {
		allowSet = make(map[base.ChannelID]bool, len(in.ChannelIDs))
		for _, chID := range in.ChannelIDs {
			if err := chID.Validate(); err != nil {
				return unansweredMentionsOutput{}, errors.ErrInvalidArgument.New("Invalid channelID: " + string(chID))
			}
			allowSet[chID] = true
		}
	}

	allChannels, err := listAllAuthorizedChannels(ctx, a, channels, allowSet)
	if err != nil {
		return unansweredMentionsOutput{}, err
	}

	since := time.Now().UTC().Add(-time.Duration(lookbackHours) * time.Hour)

	type rankedMention struct {
		item UnansweredMentionItem
		at   time.Time
	}
	var found []rankedMention
	var warnings []string

	for _, ch := range allChannels {
		if ctx.Err() != nil {
			return unansweredMentionsOutput{}, ctx.Err()
		}
		if base.IsLocalAgentChannelType(ch.ChannelType) {
			continue
		}
		sessPage, err := channels.ListSessions(ctx, ch.ID, "", "", "", maxSessions)
		if err != nil {
			warnings = append(warnings, string(ch.ID)+": "+err.Error())
			continue
		}
		chName := cmp.Or(ch.Alias, ch.Name, string(ch.ID))
		var activeSessions []model.Session
		for _, sess := range sessPage.Items {
			if !sess.LastMessageTime.IsZero() && sess.LastMessageTime.UTC().Before(since) {
				continue
			}
			activeSessions = append(activeSessions, sess)
		}
		var mu sync.Mutex
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for _, sess := range activeSessions {
			if ctx.Err() != nil {
				break
			}
			sem <- struct{}{}
			wg.Go(func() {
				defer func() { <-sem }()
				if ctx.Err() != nil {
					return
				}
				msgs, truncated, err := readRecentSessionMessages(ctx, channels, ch.ID, sess.ID, since)
				if err != nil {
					mu.Lock()
					warnings = append(warnings, string(ch.ID)+"/"+sess.ID+": "+err.Error())
					mu.Unlock()
					return
				}
				var localWarn string
				if truncated {
					localWarn = fmt.Sprintf("%s/%s: scan capped at %d recent messages before reaching lookback window start", ch.ID, sess.ID, maxInboxMessagePages*inboxMessagePageLimit)
				}
				unanswered := extractUnansweredMentions(msgs, since)
				var localFound []rankedMention
				for _, m := range unanswered {
					localFound = append(localFound, rankedMention{
						at: m.Time.UTC(),
						item: UnansweredMentionItem{
							MessageURI:  uri.FormatMessageURI(string(ch.ID), sess.ID, m.ID),
							SessionURI:  uri.FormatSessionURI(string(ch.ID), sess.ID),
							ChannelID:   string(ch.ID),
							ChannelName: chName,
							SessionID:   sess.ID,
							SessionName: cmp.Or(sess.Name, m.SessionName, sess.ID),
							MessageID:   m.ID,
							SenderID:    m.SenderID,
							SenderName:  cmp.Or(m.SenderName, m.SenderID),
							Snippet:     truncateSnippet(m.Content, maxMentionSnippetRunes),
							Time:        formatMentionTime(m.Time),
						},
					})
				}
				mu.Lock()
				if localWarn != "" {
					warnings = append(warnings, localWarn)
				}
				found = append(found, localFound...)
				mu.Unlock()
			})
		}
		wg.Wait()
		if ctx.Err() != nil {
			return unansweredMentionsOutput{}, ctx.Err()
		}
	}

	slices.SortFunc(found, func(left, right rankedMention) int {
		if !left.at.Equal(right.at) {
			if left.at.After(right.at) {
				return -1
			}
			return 1
		}
		return strings.Compare(right.item.MessageURI, left.item.MessageURI)
	})

	total := len(found)
	if len(found) > limit {
		found = found[:limit]
	}
	items := make([]UnansweredMentionItem, len(found))
	for i, f := range found {
		items[i] = f.item
	}
	return unansweredMentionsOutput{
		Items:           items,
		Total:           total,
		ScannedChannels: len(allChannels),
		Warnings:        warnings,
	}, nil
}

func listAllAuthorizedChannels(ctx context.Context, a Access, channels InboxChannels, allowSet map[base.ChannelID]bool) ([]model.Channel, error) {
	var out []model.Channel
	after := ""
	for {
		rows, err := channels.ListChannels(ctx, model.Page{After: after, Limit: 100})
		if err != nil {
			return nil, err
		}
		for _, ch := range rows {
			if allowSet != nil && !allowSet[ch.ID] {
				continue
			}
			if !a.principal.CanReadChannel(string(ch.ID)) {
				continue
			}
			out = append(out, ch)
		}
		if len(rows) < 100 {
			break
		}
		next := string(rows[len(rows)-1].ID)
		if next == after {
			break
		}
		after = next
	}
	return out, nil
}

func readRecentSessionMessages(ctx context.Context, channels InboxChannels, chID base.ChannelID, sessionID string, since time.Time) ([]model.Message, bool, error) {
	var all []model.Message
	seen := map[string]bool{}
	seenCursors := map[string]bool{}
	before := "END"
	truncated := false
	for pageIdx := range maxInboxMessagePages {
		page, err := channels.ListMessages(ctx, chID, model.MessageQuery{
			SessionID: sessionID,
			Before:    before,
			Limit:     inboxMessagePageLimit,
		})
		if err != nil {
			return nil, false, err
		}
		reachedSince := false
		sawSelf := false
		for _, m := range page.Items {
			if !m.Time.IsZero() && m.Time.UTC().Before(since) {
				reachedSince = true
				continue
			}
			if seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			all = append(all, m)
			if m.IsSelf {
				sawSelf = true
			}
		}
		if reachedSince || sawSelf || len(page.Items) == 0 {
			break
		}
		if !page.Pagination.HasMoreBefore || page.Pagination.BeforeCursor == "" || seenCursors[page.Pagination.BeforeCursor] {
			break
		}
		if pageIdx == maxInboxMessagePages-1 {
			truncated = true
			break
		}
		seenCursors[page.Pagination.BeforeCursor] = true
		before = page.Pagination.BeforeCursor
	}
	slices.SortFunc(all, func(left, right model.Message) int {
		if !left.Time.Equal(right.Time) {
			if left.Time.Before(right.Time) {
				return -1
			}
			return 1
		}
		return strings.Compare(left.ID, right.ID)
	})
	return all, truncated, nil
}

// extractUnansweredMentions returns messages with IsMentionSelf=true that have no subsequent IsSelf=true reply
// in the same session, ordered from newest to oldest.
func extractUnansweredMentions(sortedAsc []model.Message, since time.Time) []model.Message {
	var out []model.Message
	for _, m := range slices.Backward(sortedAsc) {

		if m.IsSelf {
			break
		}
		if !m.IsMentionSelf {
			continue
		}
		if !m.Time.IsZero() && m.Time.UTC().Before(since) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func truncateSnippet(content string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(content)), " ")
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	return string(runes[:maxRunes-1]) + "…"
}

func formatMentionTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
