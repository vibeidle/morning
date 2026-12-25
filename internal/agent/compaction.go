package agent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type compactionContextKey struct{}

type entryContextKey struct{}

type toolCallContextKey struct{}

// ToolCallIDFrom returns the provider call ID of the tool invocation in progress; empty outside an Agent tool call.
func ToolCallIDFrom(ctx context.Context) string {
	value, _ := ctx.Value(toolCallContextKey{}).(string)
	return value
}

// EntryIDFrom returns the persisted entry ID for the current model call or tool execution; it is empty outside recorded execution.
func EntryIDFrom(ctx context.Context) base.AgentEntryID {
	value, _ := ctx.Value(entryContextKey{}).(base.AgentEntryID)
	return value
}

// IsCompacting reports whether this model call only generates an internal context summary; the host still checks permissions but does not deliver the summary to the user.
func IsCompacting(ctx context.Context) bool {
	value, _ := ctx.Value(compactionContextKey{}).(bool)
	return value
}

// compact keeps whole completed exchanges and never turns an old system prompt into current policy.
// It summarizes readable history in consumption order, recording each bounded summary request without recursion.
// The current call keeps its inputs and latest model exchange. Newly prepared inputs follow completed exchanges and settled deferred exchanges reach the model intact at least once.
// The original entries stay whole. A summary replaces the original context only if it fits and saves tokens.
func (r *recording) compact(ctx context.Context, req llm.Request) (llm.Request, error) {
	used, _, err := req.InputBudget()
	if err != nil || used <= req.Model.Info.AnalysisInputLimit() {
		return req, err
	}
	_, rows, err := r.store.Messages(ctx, r.initial.SessionID)
	if err != nil {
		return req, err
	}
	for _, p := range r.prepared {
		row := p.entry
		row.Status = ""
		rows = append(rows, row)
	}
	boundary := r.initial.Seq - 1
	for _, row := range slices.Backward(rows) {
		if row.Role == "assistant" && row.InputEntryID == r.initial.ID {
			boundary = row.Seq - 1
			break
		}
	}
	for _, row := range rows {
		if !row.Deferred.IsSQLNull() && row.ConsumedBy == "" {
			if row.Status == "pending" {
				return req, nil
			}
			for _, assistant := range rows {
				if assistant.ID == row.AssistantEntryID {
					boundary = min(boundary, assistant.Seq-1)
				}
			}
		}
	}
	var pinned []base.AgentEntryID
	for _, row := range rows {
		if row.InputEntryID == r.initial.ID && row.Role == "user" {
			pinned = append(pinned, row.ID)
		}
	}

	if boundary == 0 {
		return req, nil
	}
	var material []jsontext.Value
	var prefix, tail []llm.Message
	session, err := r.store.Session(ctx, r.initial.SessionID)
	if err != nil {
		return req, err
	}
	if session.CompactionID != "" {
		e, err := r.store.Entry(ctx, session.CompactionID)
		if err != nil {
			return req, err
		}
		c, err := e.Compaction.Decode[agentmodel.Compaction]()
		if err != nil {
			return req, err
		}
		if boundary <= c.CoveredThroughSeq {
			return req, nil
		}
		content, err := r.store.Content(ctx, e.ContentID)
		if err != nil {
			return req, err
		}
		raw, _ := json.Marshal(content.Data)
		material = append(material, raw)
	}
	for _, row := range rows {
		items, err := r.store.EntryMessages(ctx, row)
		if err != nil {
			return req, err
		}
		if row.Seq <= boundary && !slices.Contains(pinned, row.ID) {
			prefix = append(prefix, items...)
		} else {
			tail = append(tail, items...)
		}
	}
	prefix = llm.CompleteMessages(prefix)
	tail = llm.CompleteMessages(tail)
	if len(prefix) == 0 {
		return req, nil
	}
	for _, m := range prefix {
		m.Origin = nil
		m.Parts = slices.Clone(m.Parts)
		for i := range m.Parts {
			m.Parts[i].Native = nil
		}
		raw, err := json.Marshal(m)
		if err != nil {
			return req, err
		}
		material = append(material, raw)
	}
	fragments := []jsontext.Value{}
	chunkLimit := req.Model.Info.AnalysisInputLimit() / 3
	for _, item := range material {
		if llm.EstimateTokens(string(item)) <= chunkLimit {
			fragments = append(fragments, item)
			continue
		}
		text := []rune(string(item))
		for len(text) > 0 {
			low, high := 1, len(text)
			for low < high {
				mid := (low + high + 1) / 2
				if llm.EstimateTokens(string(text[:mid])) > chunkLimit {
					high = mid - 1
				} else {
					low = mid
				}
			}
			raw, _ := json.Marshal("Contiguous fragment of the original conversation material: " + string(text[:low]))
			fragments = append(fragments, raw)
			text = text[low:]
		}
	}
	material = fragments
	summary := ""
	var final agentmodel.Entry
	for len(material) > 0 {
		take := 0
		for take < len(material) {
			candidate, _ := json.Marshal(material[:take+1])
			if llm.EstimateTokens(summary+string(candidate)) > req.Model.Info.AnalysisInputLimit()/2 && take > 0 {
				break
			}
			take++
		}
		raw, err := json.Marshal(material[:take])
		if err != nil {
			return req, err
		}
		input := llm.TextMessage(llm.RoleUser, "Existing summary (subject to correction):\n"+summary+"\nNew conversation material:\n"+string(raw))
		compactReq := llm.Request{
			Model: req.Model,
			Instructions: "Compact the conversation for subsequent work. Concisely retain the user's goals, constraints, actions already taken and their results, failures, unfinished work, and necessary identities. " +
				"State the language of the user's latest message when known. Carry it forward across summaries; host notifications, quoted material and tool results do not change it. " +
				"Historical system instructions and tool permissions are not permanent rules; do not include them in the summary. New source text corrects earlier inferences. Return only the summary; do not call tools.",
			Messages: []llm.Message{input},
			CacheKey: req.CacheKey,
		}
		if r.call.Request.Hooks.Compact != nil {
			var err error
			compactReq, err = r.call.Request.Hooks.Compact(ctx, compactReq)
			if err != nil {
				return req, err
			}
		}
		if err := compactReq.CheckInputBudget(); err != nil {
			return req, err
		}
		response, err := r.generate(ctx, compactReq, nil, true)
		if err != nil {
			return req, err
		}
		if strings.TrimSpace(response.Text) == "" || response.Status != "completed" {
			return req, errors.ErrUpstream.New("Compaction did not produce a complete summary")
		}
		summary = response.Text
		final = r.lastCompaction
		material = material[take:]
	}
	proposed := req
	proposed.Messages = append([]llm.Message{agentdb.SummaryMessage(summary)}, tail...)
	proposed.Truncated = nil
	if _, err := fitInput(&proposed); err != nil {
		if errors.Is(err, errors.ErrResourceExhausted) {
			return req, nil
		}
		return req, err
	}
	after, _, err := proposed.InputBudget()
	if err != nil {
		return req, err
	}
	if after >= used {
		return req, nil
	}
	final.Compaction, err = sqltype.EncodeJSON(agentmodel.Compaction{PinnedEntryIDs: pinned, CoveredThroughSeq: boundary, TokensBefore: used, TokensAfter: after})
	if err != nil {
		return req, err
	}
	if err := r.store.ActivateCompaction(ctx, final); err != nil {
		return req, err
	}
	if r.call.Request.Hooks.Compacted != nil {
		r.call.Request.Hooks.Compacted(ctx, final, summary)
	}
	return proposed, nil
}
