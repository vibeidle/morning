package tool

import (
	"context"
	"strings"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Analyzer provides chunked map extraction and one-off agent-backed summarization for catalog tools.
type Analyzer interface {
	Map(context.Context, model.AnalyzeMapInput) (model.AnalyzeMapOutput, error)
	Summarize(context.Context, string, model.RunOrigin, model.AnalyzeSummarizeInput) (execution.Run, error)
}

// AnalyzeChannels verifies Channel existence and read access for analyze.map.
type AnalyzeChannels interface {
	GetChannel(context.Context, string) (model.Channel, error)
}

const analyzeMapSchema = `{"type":"object","properties":{"channelID":{"type":"string"},"sessionID":{"type":"string"},"sessions":{"type":"array","items":{"type":"object","properties":{"channelID":{"type":"string"},"sessionID":{"type":"string"}},"required":["channelID","sessionID"],"additionalProperties":false}},"start":{"type":"string"},"end":{"type":"string"},"startMsgID":{"type":"string"},"afterMsgID":{"type":"string"},"endMsgID":{"type":"string"},"grain":{"type":"string","enum":["session","day","week","month"]},"timezone":{"type":"string"},"prompt":{"type":"string"},"schema":{"type":"object"},"table":{"type":"string"},"fields":{"type":"array","items":{"type":"string"}},"set":{"type":"object"},"match":{"type":"array","items":{"type":"string"}},"model":{"type":"string"},"maxConcurrency":{"type":"integer"},"contextOverlap":{"type":"integer"}},"required":["start","end","prompt"],"additionalProperties":false}`

const analyzeSummarizeSchema = `{"type":"object","properties":{"channelID":{"type":"string"},"sessionID":{"type":"string"},"start":{"type":"string"},"end":{"type":"string"},"focus":{"type":"string"},"model":{"type":"string"}},"required":["channelID","sessionID"],"additionalProperties":false}`

// AnalyzeEntries registers analyze.map and analyze.summarize in the built-in tool catalog.
func AnalyzeEntries(accounts Accounts, analyzer Analyzer, channels AnalyzeChannels) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin(
			"analyze.map",
			"Execute chunked session analysis",
			"Partition messages in [start, end] for one session (channelID+sessionID) or 1..100 sessions (sessions[], requires table) into Transcript v2 chunks or calendar/session buckets (grain: session|day|week|month) and run parallel LLM extraction. Supports deterministic set placeholders ($unit.messageCount, $unit.activeSenderCount, $unit.topSender, $bucket.date, $bucket.start, $session.uri, $session.identityURI), key-matched upsert via match, update-only fields backfill, closed select normalization, single-value message anchors, and bounded sampleItems + fieldStats.",
			false,
			false,
			1800,
			analyzeMapSchema,
			"chunk", "extract", "batch", "transcript", "table", "parallel",
		), func(ctx context.Context, a Access, in model.AnalyzeMapInput) (any, error) {
			if analyzer == nil {
				return nil, errors.ErrUnavailable.New("Analyze service is unavailable")
			}
			hasSingle := strings.TrimSpace(string(in.ChannelID)) != "" || strings.TrimSpace(in.SessionID) != ""
			hasMulti := len(in.Sessions) > 0
			if hasSingle && hasMulti {
				return nil, errors.ErrInvalidArgument.New("channelID/sessionID and sessions are mutually exclusive")
			}
			if !hasSingle && !hasMulti {
				return nil, errors.ErrInvalidArgument.New("either channelID+sessionID or sessions is required")
			}
			if hasMulti {
				if len(in.Sessions) > model.MaxMapSessions {
					return nil, errors.ErrInvalidArgument.Newf("sessions supports at most %d entries", model.MaxMapSessions)
				}
				for _, ref := range in.Sessions {
					if err := ref.ChannelID.Validate(); err != nil {
						return nil, err
					}
					if !base.ValidKey(ref.SessionID) {
						return nil, errors.ErrInvalidArgument.New("each session entry requires a valid sessionID")
					}
					if channels != nil {
						if err := a.readSession(ctx, channels, model.SessionRef(ref)); err != nil {
							return nil, err
						}
					}
				}
			} else if channels != nil {
				if err := a.readSession(ctx, channels, model.SessionRef{ChannelID: in.ChannelID, SessionID: in.SessionID}); err != nil {
					return nil, err
				}
			}
			if table := strings.TrimSpace(in.Table); table != "" {
				if !a.principal.IsAdmin() {
					return nil, errors.ErrPermissionDenied
				}
				if strings.HasPrefix(table, "/") {
					if err := validateWorkspacePath(table); err != nil {
						return nil, workspaceToolError(err, false)
					}
				} else if base.WorkspaceNodeID(table).Validate() != nil {
					return nil, workspaceToolError(model.WorkspaceFailure("invalid_field", "Expected an absolute virtual path"), false)
				}
			}
			ctx = workspaceContext(ctx, a)
			return analyzer.Map(ctx, in)
		}),
		entry(accounts, builtin(
			"analyze.summarize",
			"Start session summary Run",
			"Admit a one-off background agent Run using the editable analyze-summary Skill to analyze [start, end] (default last 7 days), update Library entity tables, and write a summary report. Returns the admitted Run ID immediately; the chat wakes automatically when it finishes, so do not poll.",
			false,
			true,
			15,
			analyzeSummarizeSchema,
			"summary", "report", "session", "run", "library", "collections",
		), func(ctx context.Context, a Access, in model.AnalyzeSummarizeInput) (any, error) {
			if analyzer == nil {
				return nil, errors.ErrUnavailable.New("Analyze service is unavailable")
			}
			origin := chatOrigin(a)
			origin.ToolEntryID = agent.EntryIDFrom(ctx)
			run, err := analyzer.Summarize(ctx, a.Subject, origin, in)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"runID":      run.ID,
				"id":         run.ID,
				"status":     run.Status,
				"originKind": run.OriginKind,
				"title":      run.Title,
			}, nil
		}),
	}
}
