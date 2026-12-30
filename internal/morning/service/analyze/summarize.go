package analyze

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// SummarizeInput aliases model.AnalyzeSummarizeInput for package callers.
type SummarizeInput = model.AnalyzeSummarizeInput

// Summarize admits a one-off background Run using the agent executor and the built-in analyze-summary Skill.
// Callers supply the legal OriginKind (model.RunOriginAPI for HTTP, chatOrigin for Chat) and OneOff stays nil
// so Chat-originated Runs automatically create chat_run_deliveries and wake Chat upon completion.
func (s *Service) Summarize(ctx context.Context, subject string, origin model.RunOrigin, in SummarizeInput) (execution.Run, error) {
	if s.channels == nil || s.admissions == nil {
		return execution.Run{}, errors.ErrUnavailable.New("Analyze summarize service is unavailable")
	}
	if subject == "" {
		return execution.Run{}, errors.ErrUnauthenticated
	}
	if err := in.ChannelID.Validate(); err != nil {
		return execution.Run{}, err
	}
	if !base.ValidKey(in.SessionID) {
		return execution.Run{}, errors.ErrInvalidArgument.New("sessionID is required")
	}
	if origin.Kind == "" || origin.Kind == "manual" {
		return execution.Run{}, errors.ErrInvalidArgument.New("OriginKind must be api or chat")
	}
	if origin.Subject == "" {
		origin.Subject = subject
	}

	endTime := time.Now()
	if strings.TrimSpace(in.End) != "" {
		parsed, err := parseISOTime(in.End, true)
		if err != nil {
			return execution.Run{}, errors.ErrInvalidArgument.Wrap(err, "Invalid end time")
		}
		endTime = parsed
	}
	startTime := endTime.AddDate(0, 0, -7)
	if strings.TrimSpace(in.Start) != "" {
		parsed, err := parseISOTime(in.Start, false)
		if err != nil {
			return execution.Run{}, errors.ErrInvalidArgument.Wrap(err, "Invalid start time")
		}
		startTime = parsed
	}
	if endTime.Before(startTime) {
		return execution.Run{}, errors.ErrInvalidArgument.New("end must not precede start")
	}

	ch, err := s.channels.GetChannel(ctx, string(in.ChannelID))
	if err != nil {
		return execution.Run{}, err
	}
	channelName := cmp.Or(strings.TrimSpace(ch.Alias), strings.TrimSpace(ch.Name), strings.TrimSpace(ch.DisplayName), ch.AccountID, string(ch.ID))

	sessionName := in.SessionID
	entityURI := ""
	if sess, sErr := s.channels.GetSession(ctx, in.ChannelID, in.SessionID); sErr == nil {
		if name := strings.TrimSpace(sess.Name); name != "" {
			sessionName = name
		}
		switch {
		case sess.GroupID != "":
			entityURI = uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, sess.GroupID)
		case sess.ContactID != "":
			entityURI = uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, sess.ContactID)
		}
	}
	if entityURI == "" {
		if gl, ok := s.channels.(GroupLookup); ok {
			if grp, gErr := gl.GetGroup(ctx, string(ch.ID), in.SessionID, false); gErr == nil {
				entityURI = uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, grp.ID)
				if sessionName == in.SessionID && strings.TrimSpace(grp.Name) != "" {
					sessionName = strings.TrimSpace(grp.Name)
				}
			}
		}
	}
	if entityURI == "" {
		if cl, ok := s.channels.(ContactLookup); ok {
			if ct, cErr := cl.GetContact(ctx, string(ch.ID), in.SessionID, false); cErr == nil {
				entityURI = uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, ct.ID)
				if sessionName == in.SessionID {
					if name := cmp.Or(strings.TrimSpace(ct.Remark), strings.TrimSpace(ct.DisplayName), strings.TrimSpace(ct.Name)); name != "" {
						sessionName = name
					}
				}
			}
		}
	}

	permissionMode := morningtool.PermissionModeFrom(ctx)
	if permissionMode != "" {
		normalized, normErr := model.NormalizeChatPermissionMode(permissionMode)
		if normErr != nil {
			return execution.Run{}, normErr
		}
		permissionMode = normalized
	}
	prompt := buildSummarizePrompt(ch.ID, channelName, in.SessionID, sessionName, entityURI, startTime, endTime, strings.TrimSpace(in.Focus), normalizeSummarizeLanguage(in.Language))
	runID := base.NewRunID()
	cfg := model.RunConfig{
		Name:           fmt.Sprintf("Analyze Summary · %s", sessionName),
		Subject:        subject,
		Origin:         origin,
		RunKind:        model.RunKindAnalysis,
		PermissionMode: permissionMode,
		Action: &model.AutomationAction{
			Kind:      "agent",
			Prompt:    "/" + string(SkillAnalyzeSummaryID) + "\n\n" + prompt,
			Model:     strings.TrimSpace(in.Model),
			Reasoning: "medium",
			MaxSteps:  64,
		},
		Sessions:    []model.SessionRef{{ChannelID: in.ChannelID, SessionID: in.SessionID}},
		MaxSteps:    64,
		MaxParallel: 8,
		EndAt:       endTime.UTC(),
	}
	rawCfg, err := sqltype.EncodeJSON(cfg)
	if err != nil {
		return execution.Run{}, err
	}
	row, err := s.admissions.AdmitOneOff(ctx, model.RunAssignment{
		ID:         runID,
		Lane:       string(runID),
		Subject:    subject,
		OriginKind: origin.Kind,
		Config:     rawCfg,
	}, nil)
	if err != nil {
		return execution.Run{}, err
	}
	return row.Run(), nil
}

func normalizeSummarizeLanguage(raw string) string {
	for part := range strings.SplitSeq(raw, ",") {
		tag, _, _ := strings.Cut(part, ";")
		tag = strings.TrimSpace(tag)
		if tag == "" || tag == "*" {
			continue
		}
		norm := strings.ReplaceAll(tag, "_", "-")
		lower := strings.ToLower(norm)
		switch {
		case lower == "zh-hant" || strings.HasPrefix(lower, "zh-hant-") || lower == "zh-tw" || lower == "zh-hk" || lower == "zh-mo":
			return "Traditional Chinese (\u7e41\u9ad4\u4e2d\u6587)"
		case lower == "zh" || strings.HasPrefix(lower, "zh-"):
			return "Simplified Chinese (\u7b80\u4f53\u4e2d\u6587)"
		case lower == "en" || strings.HasPrefix(lower, "en-"):
			return "English"
		default:
			return norm
		}
	}
	return ""
}

func buildSummarizePrompt(channelID base.ChannelID, channelName, sessionID, sessionName, entityURI string, start, end time.Time, focus, language string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Run a one-off analysis summary for the following session:\n")
	fmt.Fprintf(&sb, "- Channel: %s (channelID: %s)\n", channelName, channelID)
	fmt.Fprintf(&sb, "- Session: %s (sessionID: %s)\n", sessionName, sessionID)
	if entityURI != "" {
		fmt.Fprintf(&sb, "- Canonical Entity URI: %s\n", entityURI)
	}
	fmt.Fprintf(&sb, "- Target time window: %s to %s (local: %s to %s)\n",
		start.UTC().Format(time.RFC3339),
		end.UTC().Format(time.RFC3339),
		start.Local().Format("2006-01-02 15:04"),
		end.Local().Format("2006-01-02 15:04"),
	)
	fmt.Fprintf(&sb, "- Default Library directory (if no ANALYZE document exists yet): /collections/%s/%s\n", sanitizePathSegment(channelName), sanitizePathSegment(sessionName))
	if language != "" {
		fmt.Fprintf(&sb, "- Output language: %s (Morning app language; use this for ALL new table names, column names, prompt outputs, and the final Markdown report unless Extra focus explicitly requests another language)\n", language)
	} else {
		sb.WriteString("- Output language: match the user request language (ignore this English wrapper prompt); if unspecified, follow existing ANALYZE/table language or fall back to the dominant chat language\n")
	}
	if focus != "" {
		fmt.Fprintf(&sb, "- Extra focus: %s\n", focus)
	}
	sb.WriteString("\nFollow the analyze-summary Skill methodology directly via `call` using the tool signatures documented in the Skill (skip exploratory `search` calls): sample messages first to fit the conversation, reuse a dateless perspective table (never date-named tables) with deterministic `set` placeholders (including `$row.participantCount` for flat group chats), run `analyze.map` with `table` and `ledger` for host-managed incremental range diffing (skipping Map if `skipped: true`, or re-running once with `ledger` on recoverable gaps), call `table.aggregate` with the window `filter` (`and(gte, lte)`) first to count windowed rows, read all windowed rows via `table.query` with that `filter` when windowed rows `<= 40` or call `analyze.reduce` directly via `call` with that `filter` when windowed rows `> 40` (omitting `groupByField` and passing `weightField` on flat chats), write a deep Event-Card Markdown report under `{dir}/reports/`, and backfill the ledger row using the returned `ledgerKey` after `committed: true`.")
	return sb.String()
}

func sanitizePathSegment(s string) string {
	clean := strings.TrimSpace(s)
	clean = strings.ReplaceAll(clean, "/", "_")
	clean = strings.ReplaceAll(clean, "\\", "_")
	if clean == "" {
		return "unknown"
	}
	return clean
}
