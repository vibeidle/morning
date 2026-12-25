package analyze

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"sync"

	zlog "github.com/rs/zerolog/log"
	"github.com/santhosh-tekuri/jsonschema/v6"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	taxonomyMaxTotalOptions = 12
	taxonomyMaxPromptLabels = 200
)

const taxonomyOutputSchemaRaw = `{
  "type": "object",
  "properties": {
    "fields": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "field": {"type": "string"},
          "mappings": {
            "type": "array",
            "items": {
              "type": "object",
              "properties": {
                "source": {"type": "string"},
                "action": {"type": "string", "enum": ["existing", "new", "fallback"]},
                "target": {"type": "string"}
              },
              "required": ["source", "action", "target"],
              "additionalProperties": false
            }
          }
        },
        "required": ["field", "mappings"],
        "additionalProperties": false
      }
    }
  },
  "required": ["fields"],
  "additionalProperties": false
}`

var (
	taxonomySchemaOnce     sync.Once
	taxonomyCompiledSchema *jsonschema.Schema
	taxonomySchemaErr      error
)

func getTaxonomyCompiledSchema() (*jsonschema.Schema, error) {
	taxonomySchemaOnce.Do(func() {
		taxonomyCompiledSchema, taxonomySchemaErr = agenttool.CompileSchema(jsontext.Value(taxonomyOutputSchemaRaw))
	})
	return taxonomyCompiledSchema, taxonomySchemaErr
}

type taxonomyLabelCount struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

type taxonomyFieldInput struct {
	Field           string               `json:"field"`
	Description     string               `json:"description,omitempty"`
	ExistingOptions []string             `json:"existingOptions"`
	FallbackOption  string               `json:"fallbackOption,omitempty"`
	MaxNewOptions   int                  `json:"maxNewOptions"`
	NewLabels       []taxonomyLabelCount `json:"newLabels"`
}

type taxonomyInput struct {
	Table  string               `json:"table"`
	Fields []taxonomyFieldInput `json:"fields"`
}

type taxonomyMappingOutput struct {
	Source string `json:"source"`
	Action string `json:"action"`
	Target string `json:"target"`
}

type taxonomyFieldOutput struct {
	Field    string                  `json:"field"`
	Mappings []taxonomyMappingOutput `json:"mappings"`
}

type taxonomyOutput struct {
	Fields []taxonomyFieldOutput `json:"fields"`
}

type resolvedFieldTaxonomy struct {
	mapping       map[string]string // rawLabel -> canonical target ("" means drop/omit)
	addedOptions  []string          // sorted newly approved canonical option names
	convergedFrom int               // distinct raw labels consolidated
	existingLower map[string]string // lower(existingOption) -> existingOption
}

// resolveFieldTaxonomyPlan deterministically validates and bounds the LLM consolidation output for one field.
// Invariants enforced:
//   - Existing options are strictly read-only (never renamed or deleted).
//   - At most maxNew = max(0, 12 - len(existingOptions)) new canonical options may be introduced.
//   - Every non-empty target belongs to existingOptions ∪ approvedNew.
//   - Invalid, excess, or unmapped sources fall back cleanly to fallbackOption (or "" if none),
//     except 0-preset open columns where high-frequency unmapped labels (count >= 2) may promote within maxNew.
func resolveFieldTaxonomyPlan(
	existingOptions []string,
	fallbackOption string,
	rawHistogram map[string]int,
	llmMappings []taxonomyMappingOutput,
) resolvedFieldTaxonomy {
	existingByLower := make(map[string]string, len(existingOptions))
	for _, opt := range existingOptions {
		trimmed := strings.TrimSpace(opt)
		if trimmed != "" {
			existingByLower[strings.ToLower(trimmed)] = opt
		}
	}
	fallback := ""
	if trimmedFB := strings.TrimSpace(fallbackOption); trimmedFB != "" {
		if canon, ok := existingByLower[strings.ToLower(trimmedFB)]; ok {
			fallback = canon
		}
	}

	rawByLower := make(map[string][]string, len(rawHistogram))
	rawSources := make([]string, 0, len(rawHistogram))
	for src, cnt := range rawHistogram {
		if cnt <= 0 {
			continue
		}
		rawSources = append(rawSources, src)
		l := strings.ToLower(strings.TrimSpace(src))
		rawByLower[l] = append(rawByLower[l], src)
	}
	slices.SortFunc(rawSources, func(a, b string) int {
		if rawHistogram[a] != rawHistogram[b] {
			return cmp.Compare(rawHistogram[b], rawHistogram[a])
		}
		return cmp.Compare(a, b)
	})

	maxNew := max(0, taxonomyMaxTotalOptions-len(existingOptions))

	proposed := make(map[string]taxonomyMappingOutput, len(llmMappings))
	for _, m := range llmMappings {
		src := strings.TrimSpace(m.Source)
		if src == "" {
			continue
		}
		if _, exact := rawHistogram[src]; exact {
			if _, seen := proposed[src]; !seen {
				proposed[src] = m
			}
			continue
		}
		if matches := rawByLower[strings.ToLower(src)]; len(matches) > 0 {
			for _, orig := range matches {
				if _, seen := proposed[orig]; !seen {
					proposed[orig] = m
				}
			}
		}
	}

	finalMap := make(map[string]string, len(rawSources))
	pendingNewBySource := map[string]string{}
	newTargetFreq := map[string]int{}
	newTargetName := map[string]string{}

	for _, src := range rawSources {
		m, has := proposed[src]
		if !has {
			continue
		}
		action := strings.ToLower(strings.TrimSpace(m.Action))
		target := strings.TrimSpace(m.Target)
		switch action {
		case "existing":
			if canon, ok := existingByLower[strings.ToLower(target)]; ok {
				finalMap[src] = canon
			} else {
				finalMap[src] = fallback
			}
		case "fallback":
			finalMap[src] = fallback
		case "new":
			cleaned, valid := sanitizeSelectLabel(target)
			if !valid {
				finalMap[src] = fallback
				continue
			}
			lower := strings.ToLower(cleaned)
			if canon, ok := existingByLower[lower]; ok {
				finalMap[src] = canon
				continue
			}
			pendingNewBySource[src] = lower
			newTargetFreq[lower] += rawHistogram[src]
			if _, exists := newTargetName[lower]; !exists {
				newTargetName[lower] = cleaned
			}
		default:
			finalMap[src] = fallback
		}
	}

	type cand struct {
		lower string
		name  string
		freq  int
	}
	cands := make([]cand, 0, len(newTargetFreq))
	for lower, freq := range newTargetFreq {
		cands = append(cands, cand{lower: lower, name: newTargetName[lower], freq: freq})
	}
	slices.SortFunc(cands, func(a, b cand) int {
		if a.freq != b.freq {
			return cmp.Compare(b.freq, a.freq)
		}
		return cmp.Compare(a.name, b.name)
	})
	approvedNew := map[string]string{}
	for _, c := range cands {
		if len(approvedNew) >= maxNew {
			break
		}
		approvedNew[c.lower] = c.name
	}
	for src, lower := range pendingNewBySource {
		if canon, ok := approvedNew[lower]; ok {
			finalMap[src] = canon
		} else {
			finalMap[src] = fallback
		}
	}

	for _, src := range rawSources {
		if _, mapped := finalMap[src]; mapped {
			continue
		}
		if len(existingOptions) == 0 && len(approvedNew) < maxNew && rawHistogram[src] >= 2 {
			if cleaned, valid := sanitizeSelectLabel(src); valid {
				lower := strings.ToLower(cleaned)
				if canon, ok := approvedNew[lower]; ok {
					finalMap[src] = canon
				} else {
					approvedNew[lower] = cleaned
					finalMap[src] = cleaned
				}
				continue
			}
		}
		finalMap[src] = fallback
	}

	usedNew := map[string]bool{}
	for _, tgt := range finalMap {
		if tgt == "" {
			continue
		}
		lower := strings.ToLower(tgt)
		if canon, ok := approvedNew[lower]; ok {
			usedNew[canon] = true
		}
	}
	addedOptions := make([]string, 0, len(usedNew))
	for name := range usedNew {
		addedOptions = append(addedOptions, name)
	}
	slices.Sort(addedOptions)

	return resolvedFieldTaxonomy{
		mapping:       finalMap,
		addedOptions:  addedOptions,
		convergedFrom: len(rawSources),
		existingLower: existingByLower,
	}
}

func (s *Service) consolidateTableTaxonomy(
	ctx context.Context,
	resolved llm.ResolvedModel,
	st *tableWriteState,
	out *MapOutput,
) {
	if st == nil || st.tbl == nil || !st.hasPendingRawLabels() {
		return
	}
	if ctx.Err() != nil {
		st.consolidationDegraded = true
		return
	}

	var targetFields []model.TableFieldInfo
	fieldInputs := make([]taxonomyFieldInput, 0)
	for _, f := range st.tbl.fields {
		if !f.Writable || (f.Kind != "select" && f.Kind != "multiSelect") {
			continue
		}
		acc := st.fieldStats[f.Name]
		if acc == nil || len(acc.rawLabels) == 0 {
			continue
		}
		existing := make([]string, 0, len(f.Config.Options))
		for _, opt := range f.Config.Options {
			existing = append(existing, opt.Name)
		}
		labels := make([]taxonomyLabelCount, 0, len(acc.rawLabels))
		for lbl, cnt := range acc.rawLabels {
			if cnt > 0 {
				labels = append(labels, taxonomyLabelCount{Label: lbl, Count: cnt})
			}
		}
		if len(labels) == 0 {
			continue
		}
		slices.SortFunc(labels, func(a, b taxonomyLabelCount) int {
			if a.Count != b.Count {
				return cmp.Compare(b.Count, a.Count)
			}
			return cmp.Compare(a.Label, b.Label)
		})
		if len(labels) > taxonomyMaxPromptLabels {
			labels = labels[:taxonomyMaxPromptLabels]
		}
		targetFields = append(targetFields, f)
		fieldInputs = append(fieldInputs, taxonomyFieldInput{
			Field:           f.Name,
			Description:     strings.TrimSpace(f.Description),
			ExistingOptions: existing,
			FallbackOption:  findFallbackOption(f),
			MaxNewOptions:   max(0, taxonomyMaxTotalOptions-len(existing)),
			NewLabels:       labels,
		})
	}
	if len(targetFields) == 0 {
		return
	}

	consolidateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitWriteTimeout)
	defer cancel()

	payloadRaw, err := json.Marshal(taxonomyInput{
		Table:  st.tbl.path,
		Fields: fieldInputs,
	})
	if err != nil {
		st.consolidationDegraded = true
		return
	}

	instructions := "You are consolidating divergent category labels emitted during parallel chunk extraction for a Morning Library table. " +
		"For each field in the input JSON, map EVERY entry in newLabels to one of: " +
		"(1) action=\"existing\" with target equal to an exact string from existingOptions whenever semantically fitting (strongly preferred); " +
		"(2) action=\"new\" with a concise canonical new label (<= 24 chars, same language as the table) ONLY when multiple rows share a genuine recurring theme not covered by existingOptions, strictly respecting maxNewOptions; " +
		"(3) action=\"fallback\" with target equal to fallbackOption (or \"\" if fallbackOption is empty) for rare one-off or ambiguous labels. " +
		"NEVER rename or delete existingOptions. Return valid JSON matching the schema only."

	resp, err := s.callTaxonomyConsolidator(consolidateCtx, resolved, instructions, string(payloadRaw))
	if resp.Usage != nil && out != nil {
		out.Stats.Usage = addLLMUsage(out.Stats.Usage, resp.Usage)
	}
	if err != nil {
		xlog.WithError(zlog.Warn().Str("table", st.tbl.path), err).Msg("Stage B taxonomy consolidation LLM call failed; preserving Stage A rows")
		st.consolidationDegraded = true
		return
	}

	parsed, err := parseTaxonomyResponse(resp.Text)
	if err != nil {
		xlog.WithError(zlog.Warn().Str("table", st.tbl.path), err).Msg("Stage B taxonomy consolidation output invalid; preserving Stage A rows")
		st.consolidationDegraded = true
		return
	}

	llmByField := make(map[string][]taxonomyMappingOutput, len(parsed.Fields))
	for _, fo := range parsed.Fields {
		key := strings.ToLower(strings.TrimSpace(fo.Field))
		if key != "" {
			llmByField[key] = fo.Mappings
		}
	}

	plans := make(map[string]resolvedFieldTaxonomy, len(targetFields))
	fieldsByName := make(map[string]model.TableFieldInfo, len(targetFields))
	for i, f := range targetFields {
		fi := fieldInputs[i]
		acc := st.fieldStats[f.Name]
		plans[f.Name] = resolveFieldTaxonomyPlan(fi.ExistingOptions, fi.FallbackOption, acc.rawLabels, llmByField[strings.ToLower(f.Name)])
		fieldsByName[f.Name] = f
	}

	type rowUpdate struct {
		Row base.WorkspaceRowID       `json:"row"`
		Set map[string]jsontext.Value `json:"set"`
	}
	type statTransition struct {
		rowID     base.WorkspaceRowID
		fieldName string
		oldVals   []string
		newVals   []string
		encoded   jsontext.Value
	}

	var updates []rowUpdate
	var transitions []statTransition

	for _, rowID := range st.pendingRowOrder {
		pendingFields := st.pendingRawLabels[rowID]
		if len(pendingFields) == 0 {
			continue
		}
		setMap := map[string]jsontext.Value{}
		for fieldName, rawList := range pendingFields {
			f, ok := fieldsByName[fieldName]
			if !ok {
				continue
			}
			plan := plans[fieldName]
			oldVals := st.stageASelectValues[rowID][fieldName]

			var newVals []string
			if f.Kind == "select" {
				if len(rawList) > 0 {
					if mapped := plan.mapping[rawList[0]]; mapped != "" {
						newVals = []string{mapped}
					}
				}
			} else {
				seen := map[string]bool{}
				for _, entry := range rawList {
					target := ""
					if canon, isExisting := plan.existingLower[strings.ToLower(strings.TrimSpace(entry))]; isExisting {
						target = canon
					} else if mapped, ok := plan.mapping[entry]; ok {
						target = mapped
					}
					if target != "" && !seen[target] {
						seen[target] = true
						newVals = append(newVals, target)
					}
				}
			}

			if len(newVals) == 0 || slices.Equal(oldVals, newVals) {
				continue
			}
			var encoded jsontext.Value
			var mErr error
			if f.Kind == "select" {
				encoded, mErr = json.Marshal(newVals[0])
			} else {
				encoded, mErr = json.Marshal(newVals)
			}
			if mErr != nil {
				continue
			}
			setMap[fieldName] = encoded
			transitions = append(transitions, statTransition{
				rowID:     rowID,
				fieldName: fieldName,
				oldVals:   oldVals,
				newVals:   newVals,
				encoded:   encoded,
			})
		}
		if len(setMap) > 0 {
			updates = append(updates, rowUpdate{Row: rowID, Set: setMap})
		}
	}

	if len(updates) > 0 {
		if err := s.execUpdateBatchesWithOptions(consolidateCtx, st, updates, true, false); err != nil {
			xlog.WithError(zlog.Warn().Str("table", st.tbl.path).Int("rows", len(updates)), err).Msg("Stage B taxonomy row update failed; preserving Stage A rows")
			st.consolidationDegraded = true
			return
		}
	}

	updatedSamples := map[base.WorkspaceRowID]map[string]jsontext.Value{}
	for _, tr := range transitions {
		acc := st.ensureStat(tr.fieldName)
		if len(tr.oldVals) == 0 && len(tr.newVals) > 0 {
			acc.filled++
			if dec := st.stageASelectUnmatched[tr.rowID][tr.fieldName]; dec > 0 {
				acc.unmatched = max(0, acc.unmatched-dec)
			}
		} else if len(tr.oldVals) > 0 && len(tr.newVals) == 0 {
			acc.filled = max(0, acc.filled-1)
		}
		if acc.options == nil {
			acc.options = map[string]int{}
		}
		for _, ov := range tr.oldVals {
			if acc.options[ov] > 1 {
				acc.options[ov]--
			} else {
				delete(acc.options, ov)
			}
		}
		for _, nv := range tr.newVals {
			acc.options[nv]++
		}
		if updatedSamples[tr.rowID] == nil {
			updatedSamples[tr.rowID] = map[string]jsontext.Value{}
		}
		updatedSamples[tr.rowID][tr.fieldName] = tr.encoded
	}

	for fieldName, plan := range plans {
		acc := st.ensureStat(fieldName)
		acc.convergedFrom = plan.convergedFrom
		acc.addedOptions = plan.addedOptions
	}

	for i := range st.sampleEntries {
		entry := &st.sampleEntries[i]
		patch, ok := updatedSamples[entry.rowID]
		if !ok {
			continue
		}
		maps.Copy(entry.row, patch)
		if raw, err := json.Marshal(compactSampleItem(entry.row, entry.contacts, st.tbl)); err == nil && i < len(st.sampleItems) {
			st.sampleItems[i] = raw
		}
	}

	st.consolidationApplied = true
}

func (s *Service) callTaxonomyConsolidator(
	ctx context.Context,
	resolved llm.ResolvedModel,
	instructions string,
	userContent string,
) (llm.Response, error) {
	req := llm.Request{
		Model:        resolved,
		Instructions: instructions,
		Messages:     []llm.Message{llm.TextMessage(llm.RoleUser, userContent)},
		OutputSchema: jsontext.Value(taxonomyOutputSchemaRaw),
		Strict:       true,
		DisableTools: true,
	}
	resp, err := s.llmClient.Generate(ctx, req, nil)
	if err != nil && isStrictUnsupportedErr(err) {
		req.Strict = false
		return s.llmClient.Generate(ctx, req, nil)
	}
	return resp, err
}

func parseTaxonomyResponse(text string) (taxonomyOutput, error) {
	cleaned := stripCodeFence(strings.TrimSpace(text))
	if cleaned == "" {
		return taxonomyOutput{}, llm.ErrOutputSchema.New("Empty taxonomy consolidation response")
	}
	raw := jsontext.Value(cleaned)
	if !raw.IsValid() || raw.Kind() != '{' {
		return taxonomyOutput{}, llm.ErrOutputSchema.New("Taxonomy consolidation response is not a JSON object")
	}
	compiled, err := getTaxonomyCompiledSchema()
	if err != nil {
		return taxonomyOutput{}, err
	}
	if err := agenttool.ValidateJSON(compiled, raw); err != nil {
		return taxonomyOutput{}, errors.ErrInvalidArgument.Wrap(err, "Taxonomy consolidation response failed schema validation")
	}
	var out taxonomyOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return taxonomyOutput{}, llm.ErrOutputSchema.Wrap(err, "Taxonomy consolidation response decode failed")
	}
	return out, nil
}
