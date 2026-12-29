package model

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestRunAssignmentRunSessionFallback(t *testing.T) {
	t.Parallel()

	ch1 := base.NewChannelID()
	ch2 := base.NewChannelID()

	encodeCfg := func(t *testing.T, cfg RunConfig) sqltype.JSON {
		t.Helper()
		raw, err := sqltype.EncodeJSON(cfg)
		if err != nil {
			t.Fatalf("EncodeJSON: %v", err)
		}
		return raw
	}

	t.Run("non_chat_single_session_backfills_when_origin_session_empty", func(t *testing.T) {
		raw := encodeCfg(t, RunConfig{
			Subject:  "local_admin",
			Origin:   RunOrigin{Kind: RunOriginAPI, Subject: "local_admin"},
			Sessions: []SessionRef{{ChannelID: ch1, SessionID: "s_1"}},
		})
		row := RunAssignment{
			ID:         base.NewRunID(),
			OriginKind: RunOriginAPI,
			Config:     raw,
		}
		run := row.Run()
		if run.ChannelID != string(ch1) || run.SessionID != "s_1" {
			t.Fatalf("Run() session = (%q, %q), want (%q, %q)", run.ChannelID, run.SessionID, ch1, "s_1")
		}
	})

	t.Run("non_chat_explicit_origin_takes_precedence", func(t *testing.T) {
		raw := encodeCfg(t, RunConfig{
			Subject:  "local_admin",
			Origin:   RunOrigin{Kind: RunOriginMessage, Subject: "local_admin", ChannelID: ch1, SessionID: "origin_sess"},
			Sessions: []SessionRef{{ChannelID: ch2, SessionID: "other_sess"}},
		})
		row := RunAssignment{
			ID:         base.NewRunID(),
			OriginKind: RunOriginMessage,
			Config:     raw,
		}
		run := row.Run()
		if run.ChannelID != string(ch1) || run.SessionID != "origin_sess" {
			t.Fatalf("Run() session = (%q, %q), want (%q, %q)", run.ChannelID, run.SessionID, ch1, "origin_sess")
		}
	})

	t.Run("non_chat_multi_or_zero_sessions_stays_empty", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			sessions []SessionRef
		}{
			{name: "zero", sessions: nil},
			{name: "multiple", sessions: []SessionRef{{ChannelID: ch1, SessionID: "s_1"}, {ChannelID: ch2, SessionID: "s_2"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw := encodeCfg(t, RunConfig{
					Subject:  "local_admin",
					Origin:   RunOrigin{Kind: RunOriginAPI, Subject: "local_admin"},
					Sessions: tc.sessions,
				})
				row := RunAssignment{
					ID:         base.NewRunID(),
					OriginKind: RunOriginAPI,
					Config:     raw,
				}
				run := row.Run()
				if run.ChannelID != "" || run.SessionID != "" {
					t.Fatalf("Run() session = (%q, %q), want empty", run.ChannelID, run.SessionID)
				}
			})
		}
	})

	t.Run("chat_origin_never_backfills_and_preserves_chat_wake_origin", func(t *testing.T) {
		cfg := RunConfig{
			Subject:  "local_admin",
			Origin:   RunOrigin{Kind: RunOriginChat, Subject: "local_admin", SessionID: "chat_sess_1"},
			Sessions: []SessionRef{{ChannelID: ch1, SessionID: "s_1"}},
		}
		raw := encodeCfg(t, cfg)
		row := RunAssignment{
			ID:         base.NewRunID(),
			OriginKind: RunOriginChat,
			Config:     raw,
		}
		run := row.Run()
		if run.ChannelID != "" || run.SessionID != "" {
			t.Fatalf("Chat Run() leaked session = (%q, %q), want empty", run.ChannelID, run.SessionID)
		}
		wake := cfg.ChatWakeOrigin()
		if wake.Kind != RunOriginChat || wake.ChannelID != "" || wake.SessionID != "chat_sess_1" {
			t.Fatalf("ChatWakeOrigin() = %+v, want chat wake for chat_sess_1 with empty ChannelID", wake)
		}
	})
}

func TestPrimaryReportIndexAndHasPrimaryReport(t *testing.T) {
	t.Parallel()

	node1 := base.NewWorkspaceNodeID()
	node2 := base.NewWorkspaceNodeID()
	node3 := base.NewWorkspaceNodeID()

	cases := []struct {
		name      string
		outputs   []RunOutput
		wantIndex int
		wantHas   bool
	}{
		{
			name:      "empty",
			outputs:   nil,
			wantIndex: -1,
			wantHas:   false,
		},
		{
			name: "analyze_index_only",
			outputs: []RunOutput{
				{NodeID: node1, Kind: "document", Path: "/collections/Telegram/LongGroup/ANALYZE"},
			},
			wantIndex: -1,
			wantHas:   false,
		},
		{
			name: "analyze_md_case_insensitive_only",
			outputs: []RunOutput{
				{NodeID: node1, Kind: "document", Path: "/collections/Telegram/LongGroup/analyze.md"},
				{NodeID: node2, Kind: "table", Path: "/collections/Telegram/LongGroup/topics", Inserted: 5},
			},
			wantIndex: -1,
			wantHas:   false,
		},
		{
			name: "analyze_uppercase_md_only",
			outputs: []RunOutput{
				{NodeID: node1, Kind: "document", Path: "/collections/Telegram/LongGroup/ANALYZE.MD"},
			},
			wantIndex: -1,
			wantHas:   false,
		},
		{
			name: "analyze_mixed_case_md_only",
			outputs: []RunOutput{
				{NodeID: node1, Kind: "document", Path: "/collections/Telegram/LongGroup/aNaLyZe.Md"},
			},
			wantIndex: -1,
			wantHas:   false,
		},
		{
			name: "analyze_then_formal_report",
			outputs: []RunOutput{
				{NodeID: node1, Kind: "document", Path: "/collections/Telegram/LongGroup/ANALYZE"},
				{NodeID: node2, Kind: "document", Path: "/collections/Telegram/LongGroup/reports/2026-12-29_summary"},
			},
			wantIndex: 1,
			wantHas:   true,
		},
		{
			name: "formal_report_then_analyze_update",
			outputs: []RunOutput{
				{NodeID: node1, Kind: "document", Path: "/collections/Telegram/LongGroup/reports/2026-12-29_summary"},
				{NodeID: node2, Kind: "document", Path: "/collections/Telegram/LongGroup/ANALYZE"},
			},
			wantIndex: 0,
			wantHas:   true,
		},
		{
			name: "formal_report_then_uppercase_and_mixed_case_analyze_md_update",
			outputs: []RunOutput{
				{NodeID: node1, Kind: "document", Path: "/collections/Telegram/LongGroup/reports/2026-12-29_summary"},
				{NodeID: node2, Kind: "document", Path: "/collections/Telegram/LongGroup/ANALYZE.MD"},
				{NodeID: node3, Kind: "document", Path: "/collections/Telegram/LongGroup/aNaLyZe.Md"},
			},
			wantIndex: 0,
			wantHas:   true,
		},
		{
			name: "multiple_formal_reports_selects_latest",
			outputs: []RunOutput{
				{NodeID: node1, Kind: "document", Path: "/collections/Telegram/LongGroup/ANALYZE"},
				{NodeID: node2, Kind: "document", Path: "/collections/Telegram/LongGroup/reports/draft"},
				{NodeID: node3, Kind: "document", Path: "/collections/Telegram/LongGroup/reports/final"},
			},
			wantIndex: 2,
			wantHas:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := PrimaryReportIndex(tc.outputs); got != tc.wantIndex {
				t.Fatalf("PrimaryReportIndex() = %d, want %d", got, tc.wantIndex)
			}
			if got := HasPrimaryReport(tc.outputs); got != tc.wantHas {
				t.Fatalf("HasPrimaryReport() = %v, want %v", got, tc.wantHas)
			}
		})
	}
}
