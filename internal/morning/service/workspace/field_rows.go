package workspace

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type definitionLabels struct{ *readProjection }

func (p definitionLabels) RowTitle(id base.WorkspaceNodeID, rid base.WorkspaceRowID) (string, bool, error) {
	row, ok, err := p.Row(id, rid)
	if err != nil || !ok {
		return "", ok, err
	}
	snap, err := p.Table(id)
	if err != nil {
		return "", false, err
	}
	title, err := snap.Title(row, p)
	return title, true, err
}

func (p *fieldPlan) scanRows(visit func(model.WorkspaceRow) error) error {
	var marker base.WorkspaceRowID
	for {
		rows, err := p.unit.QueryWorkspaceRows("r.table_id=? AND r.id>?", []any{p.current.ID(), marker}, "r.id", 1000)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := visit(row); err != nil {
				return err
			}
			marker = row.ID
		}
		if len(rows) < 1000 {
			return nil
		}
	}
}

func (p *fieldPlan) decodeLiveCells(row model.WorkspaceRow) (cells, error) {
	raw, err := row.Values.Decode[cells]()
	if err != nil {
		return nil, err
	}
	return p.current.liveCells(raw), nil
}

func (p *fieldPlan) collectOptions(step *fieldStep) error {
	names := map[string]bool{}
	for _, opt := range step.to.Config.Options {
		names[opt.Name] = true
	}
	added := map[string]model.TableOption{}
	size := 0
	err := p.scanRows(func(row model.WorkspaceRow) error {
		values, err := p.decodeLiveCells(row)
		if err != nil {
			return err
		}
		for _, old := range p.steps {
			if _, err := p.transform(old, row, values); err != nil {
				return err
			}
		}
		var name string
		raw := values[step.from.ID]
		if raw.Kind() == '"' {
			if err := json.Unmarshal(raw, &name); err != nil {
				return err
			}
			if table.ExactOptionName(name) && !names[name] && added[name].ID == "" {
				option := model.TableOption{ID: base.WorkspaceOptionID(p.allocate("opt")), Name: name, Color: "default"}
				added[name] = option
				encoded, err := json.Marshal(option)
				if err != nil {
					return err
				}
				size += len(encoded)
				if size > table.MaxDefinitionBytes {
					return model.WorkspaceLimit("definition", "bytes", size, table.MaxDefinitionBytes)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(added)) {
		step.to.Config.Options = append(step.to.Config.Options, added[name])
	}
	return nil
}

type cellEffect struct {
	before, after   jsontext.Value
	reason          string
	stored, changed bool
}

func (p *fieldPlan) transform(step fieldStep, row model.WorkspaceRow, values cells) (cellEffect, error) {
	var effect cellEffect
	if step.from.ID == "" {
		return effect, nil
	}
	id := step.from.ID
	var err error
	effect.before, err = step.conversion.Before(values, row)
	if err != nil {
		return effect, err
	}
	_, effect.stored = values[id]
	effect.after = effect.before
	switch step.action {
	case "removeField":
		effect.after = nil
		effect.reason = "remove_field"
		effect.changed = effect.stored || table.AuditKind(step.from.Kind)
		delete(values, id)
	case "removeOption", "mergeOption":
		if !effect.stored || effect.before.Kind() == 'n' {
			break
		}
		if step.from.Kind == "select" {
			var selected base.WorkspaceOptionID
			if err = json.Unmarshal(effect.before, &selected); err != nil {
				return effect, err
			}
			original := selected
			for _, m := range step.merges {
				if selected == m.from {
					selected = m.into
				}
			}
			if slices.Contains(step.removed, selected) {
				effect.after = nil
				effect.changed = true
				effect.reason = "remove_option"
				delete(values, id)
			} else if selected != original {
				effect.changed = true
				effect.reason = "merge_option"
				effect.after, err = json.Marshal(selected)
				values[id] = effect.after
			}
		} else {
			var selected []base.WorkspaceOptionID
			if err = json.Unmarshal(effect.before, &selected); err != nil {
				return effect, err
			}
			rewritten := make([]base.WorkspaceOptionID, 0, len(selected))
			seen := make(map[base.WorkspaceOptionID]bool, len(selected))
			removedAny := false
			for _, opt := range selected {
				for _, m := range step.merges {
					if opt == m.from {
						opt = m.into
					}
				}
				if slices.Contains(step.removed, opt) {
					removedAny = true
					continue
				}
				if !seen[opt] {
					seen[opt] = true
					rewritten = append(rewritten, opt)
				}
			}
			if !slices.Equal(rewritten, selected) {
				effect.changed = true
				if removedAny {
					effect.reason = "remove_option"
				} else {
					effect.reason = "merge_option"
				}
				effect.after, err = json.Marshal(rewritten)
				values[id] = effect.after
			}
		}
	case "convertField":
		if table.AuditKind(step.to.Kind) {
			effect.changed = step.from.Kind != step.to.Kind
			effect.reason = "audit_takeover"
			delete(values, id)
			break
		}
		effect.after, effect.reason, err = step.conversion.Value(effect.before, p.unit, definitionLabels{adminProjection(p.unit)}, step.at.AppendToken("to"))
		if err != nil {
			return effect, err
		}
		strongChanged := (step.from.Kind == "relation") != (step.to.Kind == "relation") ||
			step.from.Kind == "relation" && step.from.Config.Table != step.to.Config.Table ||
			(step.from.Kind == "file") != (step.to.Kind == "file") ||
			(step.from.Kind != step.to.Kind && (isWorkspaceRefFieldKind(step.from.Kind) || isWorkspaceRefFieldKind(step.to.Kind)))
		effect.changed = !bytes.Equal(effect.before, effect.after) || table.AuditKind(step.from.Kind) ||
			strongChanged && (effect.before != nil && effect.before.Kind() != 'n' || effect.after != nil && effect.after.Kind() != 'n')
		if effect.after == nil {
			delete(values, id)
		} else {
			values[id] = effect.after
		}
	}
	return effect, err
}

func countCell(counts *model.ImpactCounts, step fieldStep, e cellEffect) {
	counts.Rows++
	if e.stored {
		counts.Stored++
	}
	switch {
	case e.before == nil:
		counts.Missing++
	case e.before.Kind() == 'n':
		counts.Null++
	default:
		if string(e.before) != `""` && string(e.before) != "[]" {
			counts.NonEmpty++
		}
		if step.action == "convertField" {
			if table.AuditKind(step.to.Kind) && !table.AuditKind(step.from.Kind) || !table.AuditKind(step.to.Kind) && e.after == nil {
				counts.Unconvertible++
			} else {
				counts.Convertible++
			}
		}
	}
	if e.changed {
		counts.AffectedRows++
	}
	if step.action == "removeField" && e.stored || step.action == "removeOption" && e.changed && e.reason == "remove_option" {
		counts.ClearCount++
	}
	if step.action == "convertField" {
		if table.AuditKind(step.to.Kind) {
			if step.from.Kind != step.to.Kind {
				counts.TakeoverCount++
			}
			if e.stored {
				counts.ClearCount++
			}
		} else if e.before != nil && e.before.Kind() != 'n' && e.after == nil {
			counts.ClearCount++
		}
	}
}

func addCellCounts(total *model.ImpactCounts, c model.ImpactCounts) {
	total.Missing += c.Missing
	total.Null += c.Null
	total.Stored += c.Stored
	total.NonEmpty += c.NonEmpty
	total.Convertible += c.Convertible
	total.Unconvertible += c.Unconvertible
	total.ClearCount += c.ClearCount
	total.TakeoverCount += c.TakeoverCount
}

type rankedSample struct {
	priority, op int
	sample       model.ImpactSample
}

func sampleValue(value jsontext.Value) (jsontext.Value, bool) {
	if len(value) <= 2048 {
		return value, false
	}
	text := string(value)
	runes := []rune(text)
	raw, _ := json.Marshal(string(runes[:min(len(runes), 512)]))
	return raw, true
}

func (p *fieldPlan) blocker(err error, row base.WorkspaceRowID) error {
	failure := business(err)
	if failure == nil || failure.Code == "storage_error" {
		return err
	}
	issue := *failure
	issue.RowID = row
	parts := strings.Split(strings.TrimPrefix(issue.FieldPath, "/"), "/")
	if parts[0] == "fields" && len(parts) > 1 {
		if idx, err := strconv.Atoi(parts[1]); err == nil && idx >= 0 && idx < len(p.definition.Fields) {
			issue.FieldID = p.definition.Fields[idx].ID
		}
	}
	for index, step := range slices.Backward(p.steps) {

		if issue.FieldID != "" && (issue.FieldID == step.from.ID || issue.FieldID == step.to.ID) {
			issue.OperationIndex = new(index)
			member := "field"
			if step.action == "convertField" {
				member = "to"
			} else if len(step.optionIDs) > 0 {
				member = "optionOps"
			}
			issue.FieldPath = string(step.at.AppendToken(member))
			break
		}
		if step.action == "tableSettings" && slices.Contains([]string{"indexes", "fullText", "primary", "name", "description"}, parts[0]) {
			issue.OperationIndex = new(index)
			issue.FieldPath = string(step.at) + issue.FieldPath
			break
		}
	}
	if !strings.HasPrefix(issue.FieldPath, "/ops") {
		issue.FieldPath = "/ops"
	}
	p.impact.Blockers = append(p.impact.Blockers, issue)
	return nil
}

func resolveSelectOptionOps(step fieldStep) (map[base.WorkspaceOptionID]base.WorkspaceOptionID, []base.WorkspaceOptionID) {
	merges := map[base.WorkspaceOptionID]base.WorkspaceOptionID{}
	var removed []base.WorkspaceOptionID
	for _, opt := range step.from.Config.Options {
		cur := opt.ID
		for _, m := range step.merges {
			if cur == m.from {
				cur = m.into
			}
		}
		if slices.Contains(step.removed, cur) {
			removed = append(removed, opt.ID)
		} else if cur != opt.ID {
			merges[opt.ID] = cur
		}
	}
	return merges, removed
}

func (p *fieldPlan) isPureO1Drop() bool {
	hasDrop := false
	for _, step := range p.steps {
		switch step.action {
		case "removeField":
			hasDrop = true
		case "dropTable", "convertField", "removeOption", "mergeOption":
			return false
		default:
			if step.to.Kind == "number" && step.to.Config.Format == "integer" && step.from.Config.Format != "integer" {
				return false
			}
		}
	}
	return hasDrop
}

func (p *fieldPlan) isChunkedSQLStep() bool {
	if len(p.steps) != 1 || p.titleChange {
		return false
	}
	step := p.steps[0]
	switch step.action {
	case "convertField":
		if step.from.Kind == "text" && step.to.Kind == "number" {
			return true
		}
		if step.from.Kind == "select" && step.to.Kind == "text" {
			return true
		}
		if step.from.Kind == "number" && step.to.Kind == "text" && step.from.Config.Format == "" && step.from.Config.Decimals == nil {
			return true
		}
	case "mergeOption", "removeOption":
		if step.from.Kind == "select" {
			return true
		}
	}
	return false
}

func (p *fieldPlan) prepareExecution(commit, force bool) error {
	if !commit || p.next == nil || len(p.impact.Blockers) > 0 {
		return p.measure(false)
	}
	if p.isPureO1Drop() {
		if !force {
			hasData := false
			for _, step := range p.steps {
				if step.action != "removeField" {
					continue
				}
				found, err := p.unit.WorkspaceFieldHasStoredValues(p.current.ID(), step.from.ID)
				if err != nil {
					return err
				}
				if found {
					hasData = true
					break
				}
			}
			if hasData {
				return p.measure(false)
			}
		}
		p.o1DropOnly = true
		return nil
	}
	if p.isChunkedSQLStep() {
		step := p.steps[0]
		if step.action == "convertField" && step.from.Kind == "text" && step.to.Kind == "number" {
			complex, err := p.unit.HasComplexTextToNumber(p.current.ID(), step.from.ID)
			if err != nil {
				return err
			}
			if complex {
				return p.measure(true)
			}
		}
		if step.action == "convertField" && step.from.Kind == "number" && step.to.Kind == "text" {
			risk, err := p.unit.HasScientificRiskNumber(p.current.ID(), step.from.ID)
			if err != nil {
				return err
			}
			if risk {
				return p.measure(true)
			}
		}
		if !force {
			switch step.action {
			case "convertField":
				if step.from.Kind == "text" && step.to.Kind == "number" {
					lossy, err := p.unit.HasUnconvertibleTextToNumber(p.current.ID(), step.from.ID, step.to.Config.Format == "integer")
					if err != nil {
						return err
					}
					if lossy {
						return p.measure(false)
					}
				}
			case "removeOption":
				_, removed := resolveSelectOptionOps(step)
				lossy, err := p.unit.HasRemovedSelectOptionRows(p.current.ID(), step.from.ID, removed)
				if err != nil {
					return err
				}
				if lossy {
					return p.measure(false)
				}
			}
		}
		p.chunkedSQL = true
		return nil
	}
	return p.measure(true)
}

func (p *fieldPlan) executeChunkedSQL() (bool, error) {
	step := p.steps[0]
	tableID := p.current.ID()
	actor := p.unit.actor.Principal
	switch step.action {
	case "convertField":
		switch {
		case step.from.Kind == "text" && step.to.Kind == "number":
			return p.unit.ConvertTextToNumberChunked(tableID, step.from.ID, step.to.Config.Format == "integer", actor)
		case step.from.Kind == "select" && step.to.Kind == "text":
			return p.unit.ConvertSelectToTextChunked(tableID, step.from.ID, step.from.Config.Options, actor)
		case step.from.Kind == "number" && step.to.Kind == "text":
			return p.unit.ConvertPlainNumberToTextChunked(tableID, step.from.ID, actor)
		}
	case "mergeOption", "removeOption":
		merges, removed := resolveSelectOptionOps(step)
		return p.unit.RewriteSelectOptionsChunked(tableID, step.from.ID, merges, removed, actor)
	}
	return false, nil
}

func (p *fieldPlan) measure(commit bool) error {
	var samples []rankedSample
	consider := func(index int, rid base.WorkspaceRowID, e cellEffect, priority int) {
		if len(samples) == 5 && samples[4].priority <= priority {
			return
		}
		before, cutBefore := sampleValue(e.before)
		after, cutAfter := sampleValue(e.after)
		s := model.ImpactSample{RowID: rid, Before: before, After: after, BeforeMissing: e.before == nil, AfterMissing: e.after == nil, Reason: e.reason, Truncated: cutBefore || cutAfter}
		samples = append(samples, rankedSample{priority, index, s})
		slices.SortStableFunc(samples, func(a, b rankedSample) int {
			return cmp.Or(cmp.Compare(a.priority, b.priority), cmp.Compare(a.sample.RowID, b.sample.RowID), cmp.Compare(a.op, b.op))
		})
		if len(samples) > 5 {
			samples = samples[:5]
		}
	}
	needsRows := p.titleChange && len(p.steps) > 1
	for _, step := range p.steps {
		needsRows = needsRows || step.action == "dropTable" || step.action == "removeField" || step.action == "convertField" || step.action == "removeOption" || step.action == "mergeOption" || step.to.Kind == "number" && step.to.Config.Format == "integer" && step.from.Config.Format != "integer"
	}
	if !needsRows {
		count, err := p.unit.WorkspaceRowCount("r.table_id=?", []any{p.current.ID()})
		p.impact.Counts.Rows = int(count)
		return err
	}
	err := p.scanRows(func(row model.WorkspaceRow) error {
		p.impact.Counts.Rows++
		if p.steps[0].action == "dropTable" {
			values, err := p.decodeLiveCells(row)
			if err != nil {
				return err
			}
			a := &p.impact.Actions[0].Counts
			a.Rows++
			a.Stored += len(values)
			for _, f := range p.definition.Fields {
				raw, err := p.current.StoredCell(f.ID, values, row)
				if err != nil {
					return err
				}
				switch {
				case raw == nil:
					a.Missing++
				case raw.Kind() == 'n':
					a.Null++
				case string(raw) != `""` && string(raw) != "[]":
					a.NonEmpty++
				}
			}
			a.AffectedRows++
			p.impact.Counts.AffectedRows++
			consider(0, row.ID, cellEffect{before: row.Values.Bytes(), reason: "drop_table"}, 0)
			return nil
		}
		values, err := p.decodeLiveCells(row)
		if err != nil {
			return err
		}
		effects := make([]cellEffect, len(p.steps))
		for index, step := range p.steps {
			e, err := p.transform(step, row, values)
			if err != nil {
				if err := p.blocker(err, row.ID); err != nil {
					return err
				}
			}
			effects[index] = e
		}
		cleared := false
		stored, err := sqltype.EncodeJSON(values)
		if err != nil {
			return err
		}
		if p.next != nil {
			_, err = p.next.ValidateRow(stored.Bytes(), p.unit, "/ops")
			if err != nil {
				if err = p.blocker(err, row.ID); err != nil {
					return err
				}
			}
		}
		valueChanged := !bytes.Equal(stored.Bytes(), row.Values.Bytes())
		if p.next != nil && p.titleChange {
			labels := definitionLabels{adminProjection(p.unit)}
			candidate := row
			candidate.Values = stored
			var primary model.TableFieldInfo
			if p.primary != "" {
				primary, err = p.next.Field(p.primary, "")
				if err != nil {
					return err
				}
			}
			if !(valueChanged && primary.Kind == "updatedAt") {
				if valueChanged {
					candidate.UpdatedBy = p.unit.actor.Principal
				}
				_, err = p.next.Title(candidate, labels)
				if err != nil {
					return err
				}
			}
		}
		affected := false
		var before, after cells
		seen := map[base.WorkspaceFieldID]bool{}
		rowPriority := 3
		rowReason := ""
		for index, step := range p.steps {
			e := effects[index]
			switch step.action {
			case "convertField", "removeField", "removeOption", "mergeOption":
			default:
				continue
			}
			if step.action == "convertField" && table.AuditKind(step.to.Kind) {
				e.after, err = step.conversion.AuditProjection(row, valueChanged, p.unit.actor.Principal)
				if err != nil {
					return err
				}
			}
			counts := &p.impact.Actions[index].Counts
			beforeClear := counts.ClearCount
			countCell(counts, step, e)
			cleared = cleared || counts.ClearCount > beforeClear
			affected = affected || e.changed
			priority := 2
			if e.changed {
				priority = 1
				if e.reason != "" && e.reason != "display_snapshot" {
					priority = 0
				}
			}
			if e.changed || step.action == "convertField" {
				if len(p.steps) == 1 {
					consider(index, row.ID, e, priority)
				} else {
					if before == nil {
						before, after = cells{}, cells{}
					}
					id := step.from.ID
					if !seen[id] && e.before != nil {
						before[id] = e.before
					}
					seen[id] = true
					if e.after == nil {
						delete(after, id)
					} else {
						after[id] = e.after
					}
					if priority < rowPriority {
						rowPriority, rowReason = priority, e.reason
					}
				}
			}
		}
		if cleared {
			p.clearRows++
		}
		if before != nil && (len(samples) < 5 || samples[4].priority > rowPriority) {
			prior, err := json.Marshal(before, json.Deterministic(true))
			if err != nil {
				return err
			}
			proposed, err := json.Marshal(after, json.Deterministic(true))
			if err != nil {
				return err
			}
			consider(0, row.ID, cellEffect{before: prior, after: proposed, reason: rowReason}, rowPriority)
		}
		if affected {
			p.impact.Counts.AffectedRows++
		}
		if p.next == nil {
			return nil
		}
		if commit && (valueChanged || affected && p.edgeChange()) {
			p.needsBatchRewrite = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, action := range p.impact.Actions {
		addCellCounts(&p.impact.Counts, action.Counts)
	}
	p.impact.RequiresClear = p.impact.Counts.ClearCount > 0
	for _, sample := range samples {
		p.impact.Samples = append(p.impact.Samples, sample.sample)
	}
	return nil
}

func (p *fieldPlan) edgeChange() bool {
	for _, step := range p.steps {
		if step.from.Kind == "relation" || step.from.Kind == "file" || isWorkspaceRefFieldKind(step.from.Kind) ||
			step.to.Kind == "relation" || step.to.Kind == "file" || isWorkspaceRefFieldKind(step.to.Kind) {
			return true
		}
	}
	return false
}

// persistRowsBatch rewrites complex schema changes in 1,000-row batches using UpdateRowsBatch and batch side-table updates (zero temp table).
func (p *fieldPlan) persistRowsBatch() error {
	now := sqltype.NormalizeTime(time.Now())
	tableID := p.current.ID()
	edgeChanged := p.edgeChange()
	var marker base.WorkspaceRowID
	for {
		rows, err := p.unit.QueryWorkspaceRows("r.table_id=? AND r.id>?", []any{tableID, marker}, "r.id", 1000)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		var updatedRows []model.WorkspaceRow
		var sideTableRows []model.WorkspaceRow
		for _, row := range rows {
			marker = row.ID
			values, err := p.decodeLiveCells(row)
			if err != nil {
				return err
			}
			affected := false
			for _, step := range p.steps {
				e, err := p.transform(step, row, values)
				if err != nil {
					return err
				}
				if e.changed {
					affected = true
				}
			}
			stored, err := sqltype.EncodeJSON(values)
			if err != nil {
				return err
			}
			valueChanged := !bytes.Equal(stored.Bytes(), row.Values.Bytes())
			if !valueChanged && !(affected && edgeChanged) {
				continue
			}
			if valueChanged {
				row.Values = stored
				row.Revision++
				row.UpdatedAt = now
				row.UpdatedBy = p.unit.actor.Principal
				updatedRows = append(updatedRows, row)
				p.rewritten = true
			}
			sideTableRows = append(sideTableRows, row)
		}
		if len(updatedRows) > 0 {
			if err := p.unit.UpdateRowsBatch(tableID, updatedRows); err != nil {
				return err
			}
		}
		if len(sideTableRows) > 0 {
			rowIDs := make([]base.WorkspaceRowID, len(sideTableRows))
			sourceIDs := make([]string, len(sideTableRows))
			var members []model.WorkspaceMember
			var edges []model.WorkspaceRelation
			var identityRefs []model.WorkspaceIdentityRef
			for i, row := range sideTableRows {
				rowIDs[i] = row.ID
				sourceIDs[i] = string(row.ID)
				indexes, err := p.next.Indexes(row)
				if err != nil {
					return err
				}
				for fid, projection := range indexes {
					for _, m := range projection.Members {
						members = append(members, model.WorkspaceMember{TableID: tableID, FieldID: fid, RowID: row.ID, ValueDigest: MemberDigest(m)})
					}
					for _, edge := range projection.Edges {
						edges = append(edges, model.WorkspaceRelation{SourceID: string(row.ID), SourceTableID: tableID, FieldID: fid, NodeID: edge.NodeID, RowID: edge.RowID})
					}
					for _, uri := range projection.IdentityRefs {
						identityRefs = append(identityRefs, model.WorkspaceIdentityRef{IdentityURI: uri, NodeID: tableID, FieldID: fid, RowID: row.ID})
					}
				}
			}
			if err := p.unit.ReplaceWorkspaceMembersBatch(rowIDs, members); err != nil {
				return err
			}
			if err := p.unit.ReplaceWorkspaceRowIdentityRefsBatch(tableID, rowIDs, identityRefs, false); err != nil {
				return err
			}
			if err := p.unit.ReplaceRelationsBatch(sourceIDs, edges, false); err != nil {
				return err
			}
		}
		if len(rows) < 1000 {
			return nil
		}
	}
}
