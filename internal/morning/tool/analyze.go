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

// Analyzer provides chunked map extraction, hierarchical table reduction, and one-off agent-backed summarization for catalog tools.
type Analyzer interface {
	Map(context.Context, model.AnalyzeMapInput) (model.AnalyzeMapOutput, error)
	Reduce(context.Context, model.AnalyzeReduceInput) (model.AnalyzeReduceOutput, error)
	Summarize(context.Context, string, model.RunOrigin, model.AnalyzeSummarizeInput) (execution.Run, error)
}

// AnalyzeChannels verifies Channel existence and read access for analyze.map.
type AnalyzeChannels interface {
	GetChannel(context.Context, string) (model.Channel, error)
}

const analyzeMapSchema = `{"type":"object","properties":{"channelID":{"type":"string"},"sessionID":{"type":"string"},"sessions":{"type":"array","items":{"type":"object","properties":{"channelID":{"type":"string"},"sessionID":{"type":"string"}},"required":["channelID","sessionID"],"additionalProperties":false}},"start":{"type":"string"},"end":{"type":"string"},"startMsgID":{"type":"string"},"afterMsgID":{"type":"string"},"endMsgID":{"type":"string"},"grain":{"type":"string","enum":["session","day","week","month"]},"timezone":{"type":"string"},"prompt":{"type":"string"},"schema":{"type":"object"},"table":{"type":"string"},"fields":{"type":"array","items":{"type":"string"}},"set":{"type":"object"},"match":{"type":"array","items":{"type":"string"}},"ledger":{"type":"string","description":"Optional existing ledger table virtual path or WorkspaceNodeID (create via table.create first; host auto-adds missing columns) for host-managed half-open incremental range diffing and auto-bookkeeping (single-session free mode with table only; incompatible with grain, sessions, fields, or msgID bounds)"},"force":{"type":"boolean","description":"Ignore historical ledger coverage and re-extract full [start, end] (may produce duplicate rows; host does not auto-delete old rows)"},"model":{"type":"string"},"maxConcurrency":{"type":"integer"},"contextOverlap":{"type":"integer"}},"required":["start","end","prompt"],"additionalProperties":false}`

const analyzeReduceSchema = `{"type":"object","properties":{"table":{"type":"string","description":"Target Library table virtual path (/collections/...) or WorkspaceNodeID"},"prompt":{"type":"string","description":"Synthesis focus, domain criteria, and output language"},"filter":{"type":"object","description":"Optional standard table.query typed filter to slice rows (use and(gte, lte) for inclusive date windows)"},"groupByField":{"type":"string","description":"Optional column name to cluster related rows (e.g. $thread.root column); omit on flat chats to rank rows directly by weightField"},"weightField":{"type":"string","description":"Optional numeric column name used to rank clusters or flat rows (e.g. $thread.messageCount or $row.participantCount)"},"maxEvents":{"type":"integer","description":"Target maximum consolidated Event Cards (default 20, range 5..40)"},"topClusterAudit":{"type":"integer","description":"Number of top-ranked clusters to explicitly audit (default 30, range 0..50)"},"model":{"type":"string","description":"Optional model override"}},"required":["table","prompt"],"additionalProperties":false}`

const analyzeSummarizeSchema = `{"type":"object","properties":{"channelID":{"type":"string"},"sessionID":{"type":"string"},"start":{"type":"string"},"end":{"type":"string"},"focus":{"type":"string"},"model":{"type":"string"},"language":{"type":"string","description":"Optional BCP-47 locale or output language (e.g. zh-Hans, en); defaults to app/request language"}},"required":["channelID","sessionID"],"additionalProperties":false}`

// AnalyzeEntries registers analyze.map, analyze.reduce, and analyze.summarize in the built-in tool catalog.
func AnalyzeEntries(accounts Accounts, analyzer Analyzer, channels AnalyzeChannels) []agenttool.Entry {
	return []agenttool.Entry{
		checkedEntry(accounts, builtin(
			"analyze.map",
			"Execute chunked session analysis",
			"Partition messages in [start, end] for one session (channelID+sessionID) or 1..100 sessions (sessions[], requires table) into Transcript v2 chunks or calendar/session buckets (grain: session|day|week|month) and run parallel LLM extraction. Supports deterministic set placeholders ($anchor.date, $row.participantCount, $thread.root, $thread.messageCount, $thread.senderCount, $unit.messageCount, $unit.activeSenderCount, $unit.topSender, $bucket.date, $bucket.start, $session.uri, $session.identityURI), key-matched upsert via match, update-only fields backfill, closed select normalization, primary message anchors plus multi-anchor message[] evidence columns, and bounded sampleItems + fieldStats. Pass an existing ledger table (create via table.create first; host auto-adds missing columns; single-session free mode with table; incompatible with grain, sessions, fields, or msgID bounds) for host-managed half-open incremental range diffing and auto-bookkeeping (when incremental ranges are reused, stats/runTotals/topSenders/totalRows reflect only newly mapped ranges and small windows may have smaller $thread.messageCount; pass force:true to ignore ledger and re-extract, which may create duplicate rows because host does not delete old rows).",
			false,
			false,
			1800,
			analyzeMapSchema,
			"chunk", "extract", "batch", "transcript", "table", "parallel",
		), func(ctx context.Context, a Access, in model.AnalyzeMapInput) error {
			if analyzer == nil {
				return errors.ErrUnavailable.New("Analyze service is unavailable")
			}
			hasSingle := strings.TrimSpace(string(in.ChannelID)) != "" || strings.TrimSpace(in.SessionID) != ""
			hasMulti := len(in.Sessions) > 0
			if hasSingle && hasMulti {
				return errors.ErrInvalidArgument.New("channelID/sessionID and sessions are mutually exclusive")
			}
			if !hasSingle && !hasMulti {
				return errors.ErrInvalidArgument.New("either channelID+sessionID or sessions is required")
			}
			if hasMulti {
				if len(in.Sessions) > model.MaxMapSessions {
					return errors.ErrInvalidArgument.Newf("sessions supports at most %d entries", model.MaxMapSessions)
				}
				for _, ref := range in.Sessions {
					if err := ref.ChannelID.Validate(); err != nil {
						return err
					}
					if !base.ValidKey(ref.SessionID) {
						return errors.ErrInvalidArgument.New("each session entry requires a valid sessionID")
					}
					if channels != nil {
						if err := a.readSession(ctx, channels, model.SessionRef(ref)); err != nil {
							return err
						}
					}
				}
			} else if channels != nil {
				if err := a.readSession(ctx, channels, model.SessionRef{ChannelID: in.ChannelID, SessionID: in.SessionID}); err != nil {
					return err
				}
			}
			table := strings.TrimSpace(in.Table)
			if table != "" {
				if !a.principal.IsAdmin() {
					return errors.ErrPermissionDenied
				}
				if strings.HasPrefix(table, "/") {
					if err := validateWorkspacePath(table); err != nil {
						return workspaceToolError(err, false)
					}
				} else if base.WorkspaceNodeID(table).Validate() != nil {
					return workspaceToolError(model.WorkspaceFailure("invalid_field", "Expected an absolute virtual path"), false)
				}
			}
			if ledger := strings.TrimSpace(in.Ledger); ledger != "" {
				if !a.principal.IsAdmin() {
					return errors.ErrPermissionDenied
				}
				if strings.HasPrefix(ledger, "/") {
					if err := validateWorkspacePath(ledger); err != nil {
						return workspaceToolError(err, false)
					}
				} else if base.WorkspaceNodeID(ledger).Validate() != nil {
					return workspaceToolError(model.WorkspaceFailure("invalid_field", "Expected an absolute virtual path"), false)
				}
				if table == "" {
					return errors.ErrInvalidArgument.New("table is required when ledger is specified")
				}
				if hasMulti {
					return errors.ErrInvalidArgument.New("ledger is only supported in single-session mode (omit sessions)")
				}
				if strings.TrimSpace(in.Grain) != "" {
					return errors.ErrInvalidArgument.New("ledger is only supported in free-extraction mode (omit grain)")
				}
				if strings.TrimSpace(in.StartMsgID) != "" || strings.TrimSpace(in.AfterMsgID) != "" || strings.TrimSpace(in.EndMsgID) != "" {
					return errors.ErrInvalidArgument.New("ledger cannot be combined with startMsgID, afterMsgID, or endMsgID")
				}
				if len(in.Fields) > 0 {
					return errors.ErrInvalidArgument.New("ledger cannot be combined with fields backfill")
				}
				if ledger == table {
					return errors.ErrInvalidArgument.New("ledger cannot reference the same table as target table")
				}
			}
			return nil
		}, func(ctx context.Context, a Access, in model.AnalyzeMapInput) (any, error) {
			ctx = workspaceContext(ctx, a)
			out, err := analyzer.Map(ctx, in)
			if err != nil {
				if !agenttool.IsCorrectable(err) {
					err = workspaceToolError(err, true)
				}
				return nil, err
			}
			return out, nil
		}),
		entry(accounts, builtin(
			"analyze.reduce",
			"Execute hierarchical table reduction",
			"Read 100% of rows from a Library table (with optional typed filter such as and(gte, lte) for inclusive date window slicing), cluster related rows via groupByField and reply union-find (or omit groupByField on flat chats to rank rows directly by weightField), rank by peak weightField, and run host-orchestrated Stage 1 batch extraction + Stage 2 consolidation with short handles (zero hallucinated URIs) to produce Event Cards, omitted Top-N cluster audit, and host coverage (including candidatesCondensed and candidatesDropped).",
			true,
			false,
			1800,
			analyzeReduceSchema,
			"reduce", "synthesize", "table", "cluster", "events", "hierarchical", "report",
		), func(ctx context.Context, a Access, in model.AnalyzeReduceInput) (any, error) {
			if analyzer == nil {
				return nil, errors.ErrUnavailable.New("Analyze service is unavailable")
			}
			if !a.principal.IsAdmin() {
				return nil, errors.ErrPermissionDenied
			}
			table := strings.TrimSpace(in.Table)
			if table == "" {
				return nil, workspaceToolError(model.WorkspaceFailure("invalid_field", "table is required"), false)
			}
			if strings.HasPrefix(table, "/") {
				if err := validateWorkspacePath(table); err != nil {
					return nil, workspaceToolError(err, false)
				}
			} else if base.WorkspaceNodeID(table).Validate() != nil {
				return nil, workspaceToolError(model.WorkspaceFailure("invalid_field", "Expected an absolute virtual path"), false)
			}
			ctx = workspaceContext(ctx, a)
			out, err := analyzer.Reduce(ctx, in)
			if err != nil {
				return nil, workspaceToolError(err, false)
			}
			return out, nil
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
