package task

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) sessions(ctx context.Context, rules []model.SessionRules) ([]model.SessionRef, error) {
	needsLabels := false
	for _, rule := range rules {
		if len(rule.Labels) > 0 {
			needsLabels = true
			break
		}
	}
	if needsLabels {
		if err := s.ReloadLabels(ctx); err != nil {
			return nil, err
		}
	}
	lookup := s.labelLookup()
	result := []model.SessionRef{}
	seen := make(map[model.SessionRef]bool)
	add := func(channelID base.ChannelID, id string) {
		ref := model.SessionRef{ChannelID: channelID, SessionID: id}
		if !seen[ref] {
			seen[ref] = true
			result = append(result, ref)
		}
	}
	for _, rule := range rules {
		if len(rule.SessionIDs) > 0 {
			for _, id := range rule.SessionIDs {
				if s.sessionTargets.MatchesRule(rule, rule.ChannelID, id, lookup) {
					add(rule.ChannelID, id)
				}
			}
			continue
		}
		cursor := ""
		cursors := make(map[string]bool)
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			obsEpoch, obsSeq := s.sessionTargets.BeginObservation(rule.ChannelID)
			page, err := s.channels.ListSessions(ctx, rule.ChannelID, cursor, "", "", 500)
			if err != nil {
				return nil, err
			}
			next := ""
			if page.Pagination.HasMoreAfter {
				next = page.Pagination.AfterCursor
				if len(page.Items) == 0 || next == "" || next == cursor || cursors[next] {
					return nil, channelclient.InvalidPagination(errors.ErrUpstream.New("Channel repeated a session cursor"))
				}
			}
			for _, session := range page.Items {
				if session.ChannelID != rule.ChannelID || !base.ValidKey(session.ID) {
					return nil, errors.ErrUpstream.New("Channel returned an invalid source session")
				}
				fromBackup := page.FromBackup || session.FromBackup
				if s.sessionTargets != nil {
					if fromBackup {
						if s.sessionTargets.MatchesRuleFromBackup(rule, rule.ChannelID, session.ID, lookup) {
							add(rule.ChannelID, session.ID)
						}
					} else {
						s.sessionTargets.Observe(rule.ChannelID, session.ID, session.GroupID, session.ContactID, true, obsEpoch, obsSeq)
						if s.sessionTargets.MatchesRule(rule, rule.ChannelID, session.ID, lookup) {
							add(rule.ChannelID, session.ID)
						}
					}
				} else if !fromBackup && rule.MatchesWithLabels(model.SessionRef{ChannelID: rule.ChannelID, SessionID: session.ID}, session.GroupID, session.ContactID, lookup) {
					add(rule.ChannelID, session.ID)
				} else if fromBackup && len(rule.Labels) == 0 && rule.Matches(model.SessionRef{ChannelID: rule.ChannelID, SessionID: session.ID}) {
					add(rule.ChannelID, session.ID)
				}
			}
			if next == "" {
				break
			}
			cursors[next] = true
			cursor = next
		}
	}
	return result, nil
}

func (s *Service) execute(ctx context.Context, run execution.Run, flow *workflow.Flow) (outcome workflow.Outcome, err error) {
	ctx = model.WithToolCaller(ctx, "agent_run", string(run.ID))
	collector := model.NewRunCollector()
	ctx = model.WithRunCollector(ctx, collector)
	s.registerCollector(run.ID, collector)
	cleanup := func() {
		s.unregisterCollector(run.ID)
	}
	handedOff := false
	defer func() {
		if !handedOff {
			cleanup()
		}
	}()
	cfg, err := run.Config.Decode[model.RunConfig]()
	if err != nil {
		return workflow.Outcome{}, errors.ErrInternal.New("Stored run configuration is invalid")
	}
	if cfg.Action != nil {
		switch cfg.Action.Kind {
		case "script":
			outcome, err = s.executeScript(ctx, run, flow, cfg)
		case "agent":
			outcome, err = s.executeAgent(ctx, run, flow, cfg)
		default:
			outcome, err = s.executeInstalled(ctx, run, flow, cfg)
		}
	} else {
		outcome, err = s.executeInstalled(ctx, run, flow, cfg)
	}
	outputs := collector.Outputs()
	hasPrimaryReport := model.HasPrimaryReport(outputs)
	botID := cmp.Or(run.BotID, string(cfg.BotID))
	outcome.RunKind = model.ClassifyRunKind(cmp.Or(outcome.RunKind, run.RunKind), botID, run.AutomationID, cfg)
	outcome.HasPrimaryReport = hasPrimaryReport
	outcome.SearchText = s.buildTerminalRunSearchText(ctx, run, cfg, outcome, err, outputs)
	outcome.Cleanup = cleanup
	handedOff = true
	return outcome, err
}

func (s *Service) buildTerminalRunSearchText(ctx context.Context, run execution.Run, cfg model.RunConfig, outcome workflow.Outcome, runErr error, outputs []model.RunOutput) string {
	parts := make([]string, 0, 12)
	parts = append(parts, run.Title, cfg.Name)

	summary := strings.TrimSpace(outcome.Summary)
	if summary == "" {
		var resultContent *trace.Content
		if len(outcome.Result) > 0 && outcome.Result.IsValid() {
			resultContent = &trace.Content{Format: "json", Data: string(outcome.Result)}
		}
		errMsg := ""
		status := outcome.Status
		if runErr != nil {
			status = "failed"
			report := errors.Describe(runErr)
			errMsg = cmp.Or(report.Detail, report.Message)
		}
		summary = workflowdb.ExtractRunSummary(status, errMsg, resultContent)
	}
	parts = append(parts, summary)

	botID := cmp.Or(run.BotID, string(cfg.BotID))
	if botID != "" && s.store != nil {
		if botRow, bErr := s.store.Bot(ctx, base.BotID(botID)); bErr == nil {
			parts = append(parts, botRow.Name, botRow.Slug)
		}
	}

	approxBytes := 0
	for _, p := range parts {
		approxBytes += len(p) + 1
	}

	if s.store != nil {
		addSessionName := func(channelID base.ChannelID, sessionID string) {
			if channelID == "" || sessionID == "" {
				return
			}
			if grp, gErr := s.store.Group(ctx, string(channelID), sessionID); gErr == nil {
				if name := model.SessionDisplayName(grp.Remark, grp.DisplayName, grp.Name); name != "" {
					parts = append(parts, name)
					approxBytes += len(name) + 1
					return
				}
			}
			if ct, cErr := s.store.Contact(ctx, string(channelID), sessionID); cErr == nil {
				if name := model.SessionDisplayName(ct.Remark, ct.DisplayName, ct.Name); name != "" {
					parts = append(parts, name)
					approxBytes += len(name) + 1
				}
			}
		}
		if cfg.Origin.ChannelID != "" && cfg.Origin.SessionID != "" {
			addSessionName(cfg.Origin.ChannelID, cfg.Origin.SessionID)
		}
		for _, ref := range cfg.Sessions {
			if approxBytes >= model.MaxRunSearchTextBytes {
				break
			}
			addSessionName(ref.ChannelID, ref.SessionID)
		}
	}

	for _, out := range outputs {
		if approxBytes >= model.MaxRunSearchTextBytes {
			break
		}
		if out.Path != "" {
			name := model.ArtifactDisplayName(out.Path, out.Kind)
			parts = append(parts, name)
			approxBytes += len(name) + 1
		}
	}
	if len(parts) == 0 && run.SearchText != "" {
		return run.SearchText
	}
	return model.AssembleRunSearchText(parts...)
}

func marshalRunFacts(collector *model.RunCollector) jsontext.Value {
	facts := collector.Facts()
	raw, err := json.Marshal(facts)
	if err != nil {
		return nil
	}
	return raw
}
