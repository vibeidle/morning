package agent

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/llm"
)

const toolTruncation = "The tool result exceeded the model input budget and was truncated; the full result remains in the tool call record. Narrow the query or use pagination. Do not treat a fragment as complete evidence."

// fitInput truncates only plain-text tool results, preserving original messages, call identities, signatures, and call/result pairs.
// The execution adapter has already saved full tool results; model call records retain the actual truncated input.
// After each cut it rechecks the full request. Oversized media needs upstream chunking or a larger model window.
func fitInput(req *llm.Request) (bool, error) {
	used, limit, err := req.InputBudget()
	if err != nil || used <= limit {
		return false, err
	}
	type candidate struct {
		index int
		cost  int64
		text  string
	}
	var candidates []candidate
	for i, m := range req.Messages {
		if m.Role != llm.RoleTool || len(m.Parts) != 1 || m.Parts[0].Type != llm.PartText {
			continue
		}
		cost, err := req.MessageTokens(m)
		if err != nil {
			return false, err
		}
		candidates = append(candidates, candidate{i, cost, m.Parts[0].Text})
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return cmp.Compare(b.cost, a.cost) })
	changed := false
	for _, c := range candidates {
		if slices.Contains(req.Truncated, c.index) {
			c.text = strings.TrimSuffix(c.text, "\n["+toolTruncation+"]")
		}
		target := max(0, c.cost-(used-limit)-8)
		encode := func(n int) (llm.Message, int64, error) {
			for n > 0 && n < len(c.text) && !utf8.RuneStart(c.text[n]) {
				n--
			}
			m := req.Messages[c.index]
			m.Parts = []llm.Part{{Type: llm.PartText, Text: c.text[:n] + "\n[" + toolTruncation + "]"}}
			cost, err := req.MessageTokens(m)
			return m, cost, err
		}
		best, bestCost, err := encode(0)
		if err != nil {
			return changed, err
		}
		for low, high := 0, len(c.text); low < high; {
			mid := low + (high-low+1)/2
			m, cost, err := encode(mid)
			if err != nil {
				return changed, err
			}
			if cost <= target {
				low, best, bestCost = mid, m, cost
			} else {
				high = mid - 1
			}
		}
		if bestCost >= c.cost {
			continue
		}
		req.Messages = slices.Clone(req.Messages)
		req.Messages[c.index] = best
		if !slices.Contains(req.Truncated, c.index) {
			req.Truncated = append(req.Truncated, c.index)
		}
		changed = true
		used, limit, err = req.InputBudget()
		if err != nil || used <= limit {
			return changed, err
		}
	}
	return changed, req.CheckInputBudget()
}
