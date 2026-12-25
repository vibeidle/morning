package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
)

type stubInboxAccounts struct {
	principals map[string]*auth.Principal
}

func (a stubInboxAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if p, ok := a.principals[subject]; ok {
		return p, nil
	}
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true, AllChannels: true}, nil
}

type stubInboxChannels struct {
	channels []model.Channel
	sessions map[base.ChannelID][]model.Session
	messages map[string][]model.Message
}

func (s *stubInboxChannels) ListChannels(_ context.Context, _ model.Page) ([]model.Channel, error) {
	return s.channels, nil
}

func (s *stubInboxChannels) ListSessions(_ context.Context, id base.ChannelID, _, _, _ string, limit int) (model.SessionPage, error) {
	items := s.sessions[id]
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return model.SessionPage{Items: items}, nil
}

func (s *stubInboxChannels) ListMessages(_ context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{Items: s.messages[string(id)+"\x00"+q.SessionID]}, nil
}

func TestInboxUnansweredMentions(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	ch1 := base.ChannelID("ch_work")
	ch2 := base.ChannelID("ch_private")

	channels := &stubInboxChannels{
		channels: []model.Channel{
			{ID: ch1, ChannelType: "discord", Name: "Work"},
			{ID: ch2, ChannelType: "telegram", Name: "Private"},
		},
		sessions: map[base.ChannelID][]model.Session{
			ch1: {
				{ID: "sess_unanswered", ChannelID: ch1, Name: "Core Team", LastMessageTime: now.Add(-10 * time.Minute)},
				{ID: "sess_answered", ChannelID: ch1, Name: "Design Group", LastMessageTime: now.Add(-5 * time.Minute)},
			},
			ch2: {
				{ID: "sess_secret", ChannelID: ch2, Name: "Secret Room", LastMessageTime: now.Add(-2 * time.Minute)},
			},
		},
		messages: map[string][]model.Message{
			string(ch1) + "\x00sess_unanswered": {
				{
					ID:            "m_old_answered",
					ChannelID:     ch1,
					SessionID:     "sess_unanswered",
					SenderID:      "u_bob",
					SenderName:    "Bob",
					IsMentionSelf: true,
					Time:          now.Add(-2 * time.Hour),
					Content:       "@me earlier question",
				},
				{
					ID:         "m_self_reply",
					ChannelID:  ch1,
					SessionID:  "sess_unanswered",
					SenderID:   "u_self",
					SenderName: "Me",
					IsSelf:     true,
					Time:       now.Add(-90 * time.Minute),
					Content:    "Done!",
				},
				{
					ID:            "m_pending_mention",
					ChannelID:     ch1,
					SessionID:     "sess_unanswered",
					SenderID:      "u_alice",
					SenderName:    "Alice",
					IsMentionSelf: true,
					Time:          now.Add(-15 * time.Minute),
					Content:       "@me can you approve the Q4 budget today?",
				},
				{
					ID:            "m_other_chatter",
					ChannelID:     ch1,
					SessionID:     "sess_unanswered",
					SenderID:      "u_charlie",
					SenderName:    "Charlie",
					IsMentionSelf: false,
					Time:          now.Add(-10 * time.Minute),
					Content:       "Following along",
				},
			},
			string(ch1) + "\x00sess_answered": {
				{
					ID:            "m_mentioned",
					ChannelID:     ch1,
					SessionID:     "sess_answered",
					SenderID:      "u_dave",
					SenderName:    "Dave",
					IsMentionSelf: true,
					Time:          now.Add(-20 * time.Minute),
					Content:       "@me please review mockups",
				},
				{
					ID:         "m_replied_by_self",
					ChannelID:  ch1,
					SessionID:  "sess_answered",
					SenderID:   "u_self",
					SenderName: "Me",
					IsSelf:     true,
					Time:       now.Add(-5 * time.Minute),
					Content:    "Looks great, approved!",
				},
			},
			string(ch2) + "\x00sess_secret": {
				{
					ID:            "m_secret_mention",
					ChannelID:     ch2,
					SessionID:     "sess_secret",
					SenderID:      "u_eve",
					SenderName:    "Eve",
					IsMentionSelf: true,
					Time:          now.Add(-2 * time.Minute),
					Content:       "@me confidential ping",
				},
			},
		},
	}

	accounts := stubInboxAccounts{
		principals: map[string]*auth.Principal{
			auth.LocalAdmin: {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true, AllChannels: true},
			"key_work_only": {
				Subject:  "key_work_only",
				Kind:     auth.APIKey,
				APIKeyID: "key_work_only",
				ChannelPermissions: []base.ChannelPermission{
					{ChannelID: string(ch1), ReadOnly: true},
				},
			},
		},
	}

	op := entryByID(t, InboxEntries(accounts, channels), "inbox.unanswered_mentions")

	adminCtx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true})
	rawOut, err := op.Execute(adminCtx, agenttool.ResolvedTool{ID: "inbox.unanswered_mentions"}, jsontext.Value(`{"lookbackHours":24,"limit":10}`))
	if err != nil {
		t.Fatalf("admin call failed: %v", err)
	}
	var out unansweredMentionsOutput
	if err := json.Unmarshal([]byte(rawOut), &out); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if len(out.Items) != 2 {
		t.Fatalf("admin unanswered count = %d (%+v), want 2", len(out.Items), out.Items)
	}
	wantSecretURI := uri.FormatMessageURI(string(ch2), "sess_secret", "m_secret_mention")
	wantWorkURI := uri.FormatMessageURI(string(ch1), "sess_unanswered", "m_pending_mention")
	if out.Items[0].MessageURI != wantSecretURI || out.Items[1].MessageURI != wantWorkURI {
		t.Fatalf("admin items = [%s, %s], want [%s, %s]", out.Items[0].MessageURI, out.Items[1].MessageURI, wantSecretURI, wantWorkURI)
	}
	if out.Items[1].SessionURI != uri.FormatSessionURI(string(ch1), "sess_unanswered") {
		t.Fatalf("sessionURI = %q", out.Items[1].SessionURI)
	}
	if out.Items[1].SenderName != "Alice" {
		t.Fatalf("senderName = %q, want Alice", out.Items[1].SenderName)
	}

	keyCtx := WithAccess(t.Context(), Access{Subject: "key_work_only"})
	rawKeyOut, err := op.Execute(keyCtx, agenttool.ResolvedTool{ID: "inbox.unanswered_mentions"}, jsontext.Value(`{"lookbackHours":24}`))
	if err != nil {
		t.Fatalf("partial key call failed: %v", err)
	}
	var keyOut unansweredMentionsOutput
	if err := json.Unmarshal([]byte(rawKeyOut), &keyOut); err != nil {
		t.Fatalf("decode key output: %v", err)
	}
	if len(keyOut.Items) != 1 || keyOut.Items[0].MessageURI != wantWorkURI {
		t.Fatalf("partial key items = %+v, want only %s", keyOut.Items, wantWorkURI)
	}
}

type paginatedInboxChannels struct {
	channels []model.Channel
	sessions map[base.ChannelID][]model.Session
	messages map[string][]model.Message
}

func (s *paginatedInboxChannels) ListChannels(_ context.Context, _ model.Page) ([]model.Channel, error) {
	return s.channels, nil
}

func (s *paginatedInboxChannels) ListSessions(_ context.Context, id base.ChannelID, _, _, _ string, limit int) (model.SessionPage, error) {
	items := s.sessions[id]
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return model.SessionPage{Items: items}, nil
}

func (s *paginatedInboxChannels) ListMessages(_ context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	all := s.messages[string(id)+"\x00"+q.SessionID]
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	reverse := q.Before != "" || (q.After == "" && q.Start == "")
	if reverse {
		end := len(all)
		if q.Before != "" && q.Before != "END" {
			idx, err := strconv.Atoi(strings.TrimPrefix(q.Before, "idx:"))
			if err == nil && idx >= 0 && idx <= len(all) {
				end = idx
			}
		}
		start := max(0, end-limit)
		page := make([]model.Message, end-start)
		copy(page, all[start:end])
		var pag base.Pagination
		if start > 0 {
			pag.HasMoreBefore = true
			pag.BeforeCursor = fmt.Sprintf("idx:%d", start)
		}
		if end < len(all) {
			pag.HasMoreAfter = true
			pag.AfterCursor = fmt.Sprintf("idx:%d", end)
		}
		return model.MessagePage{Items: page, Pagination: pag}, nil
	}
	start := 0
	if q.After != "" {
		idx, err := strconv.Atoi(strings.TrimPrefix(q.After, "idx:"))
		if err == nil && idx >= 0 && idx <= len(all) {
			start = idx
		}
	}
	end := min(len(all), start+limit)
	page := make([]model.Message, end-start)
	copy(page, all[start:end])
	var pag base.Pagination
	if start > 0 {
		pag.HasMoreBefore = true
		pag.BeforeCursor = fmt.Sprintf("idx:%d", start)
	}
	if end < len(all) {
		pag.HasMoreAfter = true
		pag.AfterCursor = fmt.Sprintf("idx:%d", end)
	}
	return model.MessagePage{Items: page, Pagination: pag}, nil
}

func TestInboxUnansweredMentionsBackwardPaginationAndTruncation(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	chID := base.ChannelID("ch_busy")
	baseTime := now.Add(-12 * time.Hour)

	makeThread := func(sessionID string, withSelfReply bool) []model.Message {
		msgs := make([]model.Message, 700)
		for i := range msgs {
			id := fmt.Sprintf("m%04d", i+1)
			m := model.Message{
				ID:         id,
				ChannelID:  chID,
				SessionID:  sessionID,
				SenderID:   "u_member",
				SenderName: "Member",
				Time:       baseTime.Add(time.Duration(i) * time.Minute),
				Content:    "chatter " + id,
			}
			if i+1 == 10 || i+1 == 650 {
				m.IsMentionSelf = true
				m.Content = "@me need review " + id
			}
			if withSelfReply && i+1 == 600 {
				m.IsSelf = true
				m.SenderID = "u_self"
				m.SenderName = "Me"
				m.Content = "Replied!"
			}
			msgs[i] = m
		}
		return msgs
	}

	accounts := stubInboxAccounts{
		principals: map[string]*auth.Principal{
			auth.LocalAdmin: {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true, AllChannels: true},
		},
	}

	channelsReplied := &paginatedInboxChannels{
		channels: []model.Channel{{ID: chID, ChannelType: "discord", Name: "Busy Group"}},
		sessions: map[base.ChannelID][]model.Session{
			chID: {{ID: "sess_replied", ChannelID: chID, Name: "Engineering", LastMessageTime: now.Add(-time.Minute)}},
		},
		messages: map[string][]model.Message{
			string(chID) + "\x00sess_replied": makeThread("sess_replied", true),
		},
	}
	opReplied := entryByID(t, InboxEntries(accounts, channelsReplied), "inbox.unanswered_mentions")
	adminCtx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true})
	rawOut, err := opReplied.Execute(adminCtx, agenttool.ResolvedTool{ID: "inbox.unanswered_mentions"}, jsontext.Value(`{"lookbackHours":72,"limit":20}`))
	if err != nil {
		t.Fatalf("busy group call failed: %v", err)
	}
	var out unansweredMentionsOutput
	if err := json.Unmarshal([]byte(rawOut), &out); err != nil {
		t.Fatalf("decode busy group output: %v", err)
	}
	wantRecentURI := uri.FormatMessageURI(string(chID), "sess_replied", "m0650")
	if out.Total != 1 || len(out.Items) != 1 || out.Items[0].MessageURI != wantRecentURI {
		t.Fatalf("busy group items = %+v (total=%d), want only %s", out.Items, out.Total, wantRecentURI)
	}
	if len(out.Warnings) != 0 {
		t.Fatalf("unexpected warnings when IsSelf ended backward scan cleanly: %v", out.Warnings)
	}

	channelsTrunc := &paginatedInboxChannels{
		channels: []model.Channel{{ID: chID, ChannelType: "discord", Name: "Busy Group"}},
		sessions: map[base.ChannelID][]model.Session{
			chID: {{ID: "sess_trunc", ChannelID: chID, Name: "Firehose", LastMessageTime: now.Add(-time.Minute)}},
		},
		messages: map[string][]model.Message{
			string(chID) + "\x00sess_trunc": makeThread("sess_trunc", false),
		},
	}
	opTrunc := entryByID(t, InboxEntries(accounts, channelsTrunc), "inbox.unanswered_mentions")
	rawTrunc, err := opTrunc.Execute(adminCtx, agenttool.ResolvedTool{ID: "inbox.unanswered_mentions"}, jsontext.Value(`{"lookbackHours":72,"limit":20}`))
	if err != nil {
		t.Fatalf("truncated group call failed: %v", err)
	}
	var truncOut unansweredMentionsOutput
	if err := json.Unmarshal([]byte(rawTrunc), &truncOut); err != nil {
		t.Fatalf("decode truncated group output: %v", err)
	}
	wantTruncRecent := uri.FormatMessageURI(string(chID), "sess_trunc", "m0650")
	if len(truncOut.Items) != 1 || truncOut.Items[0].MessageURI != wantTruncRecent {
		t.Fatalf("truncated group items = %+v, want newest mention %s", truncOut.Items, wantTruncRecent)
	}
	if len(truncOut.Warnings) != 1 || !strings.Contains(truncOut.Warnings[0], "scan capped at 500") {
		t.Fatalf("truncated group warnings = %v, want 1 cap warning", truncOut.Warnings)
	}
}

func TestInboxUnansweredMentionsExcludesRetiredOpenCodeChannel(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	chOC := base.ChannelID("ch_legacy_opencode")
	chDC := base.ChannelID("ch_discord")

	channels := &stubInboxChannels{
		channels: []model.Channel{
			{ID: chOC, ChannelType: base.ChannelTypeOpenCode, Name: "OpenCode"},
			{ID: chDC, ChannelType: "discord", Name: "Discord"},
		},
		sessions: map[base.ChannelID][]model.Session{
			chOC: {{ID: "sess_oc", ChannelID: chOC, Name: "Legacy OpenCode Session", LastMessageTime: now.Add(-2 * time.Minute)}},
			chDC: {{ID: "sess_dc", ChannelID: chDC, Name: "Team Chat", LastMessageTime: now.Add(-5 * time.Minute)}},
		},
		messages: map[string][]model.Message{
			string(chOC) + "\x00sess_oc": {{
				ID:            "m_oc_mention",
				ChannelID:     chOC,
				SessionID:     "sess_oc",
				SenderID:      "agent:opencode",
				SenderName:    "OpenCode",
				IsMentionSelf: true,
				Time:          now.Add(-2 * time.Minute),
				Content:       "@me historical opencode mention must be ignored",
			}},
			string(chDC) + "\x00sess_dc": {{
				ID:            "m_dc_mention",
				ChannelID:     chDC,
				SessionID:     "sess_dc",
				SenderID:      "u_alice",
				SenderName:    "Alice",
				IsMentionSelf: true,
				Time:          now.Add(-5 * time.Minute),
				Content:       "@me please review",
			}},
		},
	}
	accounts := stubInboxAccounts{
		principals: map[string]*auth.Principal{
			auth.LocalAdmin: {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true, AllChannels: true},
		},
	}
	op := entryByID(t, InboxEntries(accounts, channels), "inbox.unanswered_mentions")
	adminCtx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true})
	rawOut, err := op.Execute(adminCtx, agenttool.ResolvedTool{ID: "inbox.unanswered_mentions"}, jsontext.Value(`{"lookbackHours":24,"limit":20}`))
	if err != nil {
		t.Fatalf("inbox.unanswered_mentions failed: %v", err)
	}
	var out unansweredMentionsOutput
	if err := json.Unmarshal([]byte(rawOut), &out); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	wantURI := uri.FormatMessageURI(string(chDC), "sess_dc", "m_dc_mention")
	if out.Total != 1 || len(out.Items) != 1 || out.Items[0].MessageURI != wantURI {
		t.Fatalf("items = %+v (total=%d), want only %s (retired opencode channel must be excluded)", out.Items, out.Total, wantURI)
	}
}
