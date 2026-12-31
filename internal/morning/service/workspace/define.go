package workspace

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func tagConflict(tag string) error {
	return &model.WorkspaceError{Code: "etag_conflict", Message: "Read the current guard and review the edit", CurrentETag: tag}
}

func (s *Service) EditFields(ctx context.Context, target, raw jsontext.Value, header string) (*model.TableImpact, *model.WorkspaceWriteResult, error) {
	return s.editFields(ctx, target, raw, header, "")
}

// EditField applies a single resource operation and records pointers relative to its submitted input.
func (s *Service) EditField(ctx context.Context, target jsontext.Value, action string, members, conditions map[string]jsontext.Value, header string) (*model.TableImpact, *model.WorkspaceWriteResult, error) {
	members["op"], _ = json.Marshal(action)
	ops, err := json.Marshal([]map[string]jsontext.Value{members})
	if err != nil {
		return nil, nil, err
	}
	conditions["ops"] = ops
	raw, err := json.Marshal(conditions)
	if err != nil {
		return nil, nil, err
	}
	return s.editFields(ctx, target, raw, header, action)
}

func fieldResourcePointer(action string, problem *model.WorkspaceError) {
	if action == "" {
		return
	}
	if path, ok := strings.CutPrefix(problem.FieldPath, "/ops/0/"); ok {
		problem.FieldPath = "/" + path
		if path == "op" || path == "field" && action != "add" {
			problem.FieldPath = ""
		}
	} else if problem.FieldPath == "/ops/0" || problem.FieldPath == "/ops" {
		problem.FieldPath = ""
	}
}

func (s *Service) editFields(ctx context.Context, target, raw jsontext.Value, header, resourceAction string) (*model.TableImpact, *model.WorkspaceWriteResult, error) {
	actor, err := authorizeWrite(ctx)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	inputError := func(err error) error {
		if resourceAction != "" && err != nil {
			if problem := business(err); problem != nil {
				fieldResourcePointer(resourceAction, problem)
				return problem
			}
		}
		return err
	}
	req, ops, previewOnly, err := model.ResolveFieldEdit(raw)
	if err != nil {
		return nil, nil, inputError(err)
	}
	drop := ops[0].Op == "dropTable"
	seed := uuid.NewV7()
	tableMatch := ""
	if req.IfTableMatch != nil {
		tableMatch = *req.IfTableMatch
	}
	intent := []any{actor.Principal, target, req.Ops, req.IfDefinitionETag, tableMatch, req.ExpectedPath}
	var preview *model.TableImpact
	run := func(tx *db.WorkspaceTx, result *model.WorkspaceWriteResult) error {
		if result != nil {
			result.Items[0].Status = "failed"
		}
		id, err := table.ResolveTableRef(target, tx, "/table")
		if err != nil {
			return err
		}
		if vs := model.ViewScopeFromContext(ctx); vs != nil {
			if !vs.CanReadTable(id) {
				return model.BindingRequiredError(id)
			}
			if !vs.CanWriteTable(id) {
				return errors.ErrPermissionDenied.New("View slot scope does not permit table writes")
			}
		}
		node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}})
		if err != nil {
			return err
		}
		location, err := tx.Path(node)
		if err != nil {
			return err
		}
		if req.ExpectedPath != "" && req.ExpectedPath != location {
			return &model.WorkspaceError{Code: "path_conflict", Message: "The observed table path has changed", FieldPath: "/expectedPath"}
		}
		u := transactionTables(tx)
		u.actor = actor
		t, err := u.load(id)
		if err != nil {
			return err
		}
		tableTag := db.WorkspaceETag(node)
		if t.ETag() != req.IfDefinitionETag {
			return tagConflict(t.ETag())
		}
		if req.IfTableMatch != nil && *req.IfTableMatch != tableTag {
			return tagConflict(tableTag)
		}
		plan := fieldPlan{unit: u, node: node, current: t, definition: t.Definition(), seed: seed, impact: model.TableImpact{Kind: "preview", TableID: id, DefinitionETag: t.ETag(), TableETag: tableTag, Path: location}}
		for _, f := range plan.definition.Fields {
			if f.Primary {
				plan.primary = string(f.ID)
			}
		}
		for i, op := range ops {
			if err := plan.addStep(op, i); err != nil {
				if f := business(err); f != nil {
					f.OperationIndex = new(i)
					if result != nil {
						result.Items[0].Status = "not_executed"
						result.Items[i].Status = "failed"
						result.Items[i].Error = f
					}
					return f
				}
				return err
			}
		}
		if err := plan.finishDefinition(drop); err != nil {
			return err
		}
		if err := plan.dependencies(drop); err != nil {
			return err
		}
		for _, step := range plan.steps {
			fid := step.from.ID
			if fid == "" {
				fid = step.to.ID
			}
			plan.impact.Actions = append(plan.impact.Actions, model.ImpactAction{OpIndex: new(len(plan.impact.Actions)), Action: step.action, FieldID: fid})
		}
		if err := plan.prepareExecution(result != nil && !drop, req.Force); err != nil {
			return err
		}
		plan.impact.Action = "editFields"
		if len(ops) == 1 {
			plan.impact.Action = plan.impact.Actions[0].Action
			plan.impact.FieldID = plan.impact.Actions[0].FieldID
			plan.impact.Actions = nil
		}
		if result == nil {
			for index := range plan.impact.Blockers {
				fieldResourcePointer(resourceAction, &plan.impact.Blockers[index])
			}
			preview = &plan.impact
			return nil
		}
		if len(plan.impact.Blockers) > 0 {
			issue := &plan.impact.Blockers[0]
			idx := 0
			if issue.OperationIndex != nil {
				idx = *issue.OperationIndex
			}
			result.Items[0].Status = "not_executed"
			result.Items[idx].Status = "failed"
			result.Items[idx].Error = issue
			return issue
		}
		if plan.impact.RequiresClear && !req.Force {
			issue := model.WorkspaceFailure("force_required", "This edit affects stored values; review the affected rows and retry with force:true")
			impact := plan.impact
			impact.Counts.AffectedRows = plan.clearRows
			issue.Impact = &impact
			return issue
		}
		if drop {
			if err = RefreshDefinitionReads(tx, t.Snapshot, nil, nil); err == nil {
				err = tx.DropWorkspaceTable(node)
			}
			if err == nil {
				result.Items[0].Status, result.Items[0].NodeID = "applied", id
			}
			return err
		}
		return plan.publish(result)
	}
	request, err := EffectiveRequestID(ctx, req.RequestID, header)
	if err != nil {
		return nil, nil, err
	}
	expiry, err := expiration(request)
	if err != nil {
		return nil, nil, err
	}
	if previewOnly {
		if !time.Now().Before(expiry) {
			return nil, nil, model.WorkspaceFailure("expired_request", "Request admission window has expired")
		}
		err = s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error { return run(tx, nil) })
		if err != nil {
			return nil, nil, inputError(err)
		}
		return preview, nil, nil
	}
	items := make([]model.WorkspaceWriteItem, len(ops))
	for index, op := range ops {
		items[index] = model.WorkspaceWriteItem{Action: op.Op, OperationIndex: new(index), Status: "not_executed"}
	}
	var dropAutoTable base.WorkspaceNodeID
	var dropAutoFields []base.WorkspaceFieldID
	result, err := s.commitReceipt(ctx, model.WorkspaceReceipt{Principal: actor.Principal, Operation: "editFields", RequestID: request, ExpiresAt: expiry}, func() (string, error) { return digest([]any{intent, req.Force}) }, items, func(tx *db.WorkspaceTx, result *model.WorkspaceWriteResult) error {
		err := inputError(run(tx, result))
		if err == nil {
			if id, rErr := table.ResolveTableRef(target, tx, "/table"); rErr == nil {
				if drop {
					dropAutoTable = id
				} else {
					for _, item := range result.Items {
						if item.Status == "applied" && (item.Action == "removeField" || item.Action == "convertField") && item.FieldID != "" {
							dropAutoTable = id
							dropAutoFields = append(dropAutoFields, item.FieldID)
						}
					}
				}
			} else if drop && len(result.Items) > 0 && result.Items[0].NodeID != "" {
				dropAutoTable = result.Items[0].NodeID
			}
		}
		return err
	})
	if err == nil && result.Status == "committed" && dropAutoTable != "" {
		tid := dropAutoTable
		fields := slices.Clone(dropAutoFields)
		db.RunAfterUnlock(ctx, func() {
			_ = s.DropTableAutoIndexes(db.WithoutTx(context.WithoutCancel(ctx)), tid, fields...)
		})
	}
	return nil, &result, err
}

func (p *fieldPlan) finishDefinition(drop bool) error {
	if drop {
		return nil
	}
	primary := p.bind(p.primary)
	if primary != "" && p.index(string(primary)) < 0 {
		if err := p.blocker(fieldFailure("/ops", "Unknown primary field"), ""); err != nil {
			return err
		}
	}
	for i := range p.definition.Fields {
		f := &p.definition.Fields[i]
		f.Primary = primary != "" && f.ID == primary
	}
	before := p.current.Definition()
	var oldPrimary base.WorkspaceFieldID
	for _, f := range before.Fields {
		if f.Primary {
			oldPrimary = f.ID
			break
		}
	}
	if oldPrimary != primary {
		p.titleChange = true
	}
	p.definition.FullText = p.bindRefs(p.definition.FullText)
	for i, idx := range p.definition.Indexes {
		p.definition.Indexes[i].Fields = p.bindRefs(idx.Fields)
	}
	for i, step := range p.steps {
		if step.action != "convertField" && step.action != "removeField" {
			continue
		}
		id := step.from.ID
		pos := p.index(string(id))
		if i+1 > p.indexSettings && (pos < 0 || !table.OrderedEligible(p.definition.Fields[pos])) {
			p.definition.Indexes = slices.DeleteFunc(p.definition.Indexes, func(idx model.TableIndex) bool { return slices.Contains(idx.Fields, id) })
		}
		if i+1 > p.textSettings && (pos < 0 || !table.TextEligible(p.definition.Fields[pos])) {
			p.definition.FullText = slices.DeleteFunc(p.definition.FullText, func(fid base.WorkspaceFieldID) bool { return fid == id })
		}
	}
	if p.definition.RecordPage != nil {
		if p.definition.RecordPage.TitleFieldID != "" {
			p.definition.RecordPage.TitleFieldID = p.bind(string(p.definition.RecordPage.TitleFieldID))
		}
		for i := range p.definition.RecordPage.Sections {
			if p.definition.RecordPage.Sections[i].FieldIDs == nil {
				p.definition.RecordPage.Sections[i].FieldIDs = []base.WorkspaceFieldID{}
			} else {
				p.definition.RecordPage.Sections[i].FieldIDs = p.bindRefs(p.definition.RecordPage.Sections[i].FieldIDs)
			}
		}
		sanitize := p.recordPageSettings == 0
		if !sanitize {
			for i, step := range p.steps {
				if i+1 > p.recordPageSettings && (step.action == "convertField" || step.action == "removeField") {
					sanitize = true
					break
				}
			}
		}
		if sanitize {
			table.SanitizeRecordPage(&p.definition)
		}
	}
	stored, err := sqltype.EncodeJSON(p.definition)
	if err != nil {
		return err
	}
	d := p.current.definition
	p.definitionChanged = !bytes.Equal(stored.Bytes(), d.Definition.Bytes()) || p.renames()
	if p.definitionChanged {
		if p.isOptionsAddOnly() {
			d.OptionsRevision++
		} else {
			d.Revision++
		}
	}
	p.next, err = table.Open(d.NodeID, d.ETag(), stored.Bytes())
	if err != nil {
		return p.blocker(err, "")
	}
	p.definition = p.next.Definition()
	return nil
}

func (p *fieldPlan) publish(result *model.WorkspaceWriteResult) error {
	old := p.current.Snapshot
	next := p.next
	tag := old.ETag()
	switch {
	case p.o1DropOnly:
		for _, step := range p.steps {
			if step.action == "removeField" {
				if err := p.unit.DeleteWorkspaceFieldSideTables(old.ID(), step.from.ID); err != nil {
					return err
				}
			}
		}
	case p.chunkedSQL:
		rewritten, err := p.executeChunkedSQL()
		if err != nil {
			return err
		}
		p.rewritten = rewritten
	case p.needsBatchRewrite:
		if err := p.persistRowsBatch(); err != nil {
			return err
		}
		for _, step := range p.steps {
			if step.action == "removeField" {
				if err := p.unit.DeleteWorkspaceFieldSideTables(old.ID(), step.from.ID); err != nil {
					return err
				}
			}
		}
	}
	nextFields := make(map[base.WorkspaceFieldID]string, len(next.Definition().Fields))
	for _, f := range next.Definition().Fields {
		nextFields[f.ID] = f.Kind
	}
	for _, f := range old.Definition().Fields {
		if isWorkspaceRefFieldKind(f.Kind) && !isWorkspaceRefFieldKind(nextFields[f.ID]) {
			if err := p.unit.DeleteWorkspaceFieldIdentityRefs(old.ID(), f.ID); err != nil {
				return err
			}
		}
	}
	descChanged := p.descriptionSet && p.description != p.node.Description
	if descChanged {
		tags := p.node.Tags
		if len(tags.Bytes()) == 0 {
			tags, _ = sqltype.ParseJSON([]byte("[]"))
		}
		if err := p.unit.UpdateNodeMeta(p.node.ID, p.description, tags); err != nil {
			return err
		}
		p.node.Description = p.description
	}
	if p.definitionChanged {
		d := p.current.definition
		var err error
		d.Definition, err = sqltype.EncodeJSON(next.Definition())
		if err != nil {
			return err
		}
		if p.isOptionsAddOnly() {
			d.OptionsRevision++
		} else {
			d.Revision++
		}
		if err = p.unit.UpdateWorkspaceDefinition(d); err != nil {
			return err
		}
		if p.renames() {
			parentDir := path.Dir(p.impact.Path)
			dest := "/" + p.rename
			if parentDir != "/" {
				dest = parentDir + "/" + p.rename
			}
			if _, err = p.unit.SaveNode(p.node, p.node.Content, dest); err != nil {
				return err
			}
		}
		if err = refreshDefinitionReads(p.unit.WorkspaceTx, old, next, p.insertions, p.rewritten && p.rowSearchFieldsTouched(next)); err != nil {
			return err
		}
		tag = d.ETag()
	} else if p.rewritten {
		if err := refreshDefinitionReads(p.unit.WorkspaceTx, old, next, nil, true); err != nil {
			return err
		}
		if err := p.unit.TouchWorkspaceTable(next.ID()); err != nil {
			return err
		}
	} else if descChanged {
		if err := indexTableDescription(p.unit.WorkspaceTx, old); err != nil {
			return err
		}
	}
	for i, step := range p.steps {
		item := &result.Items[i]
		item.Status = "unchanged"
		if step.changed && (p.definitionChanged || p.rewritten || descChanged) {
			item.Status = "applied"
		}
		item.Action, item.NodeID, item.FieldID, item.DefinitionETag, item.OptionIDs = step.action, old.ID(), step.to.ID, tag, step.optionIDs
		if item.FieldID == "" {
			item.FieldID = step.from.ID
		}
	}
	return nil
}

func (p *fieldPlan) rowSearchFieldsTouched(next *table.Snapshot) bool {
	if next == nil {
		return false
	}
	def := next.Definition()
	if len(def.FullText) == 0 {
		return false
	}
	var primary base.WorkspaceFieldID
	for _, f := range def.Fields {
		if !f.Primary {
			continue
		}
		primary = f.ID
		if f.Kind == "updatedAt" || f.Kind == "updatedBy" {
			return true
		}
		break
	}
	for _, step := range p.steps {
		if !step.changed {
			continue
		}
		for _, id := range []base.WorkspaceFieldID{step.from.ID, step.to.ID} {
			if id != "" && (id == primary || slices.Contains(def.FullText, id)) {
				return true
			}
		}
	}
	return false
}

func (p *fieldPlan) dependencies(drop bool) error {
	before := p.current.Definition()
	if p.issued > 0 {
		existing := map[base.WorkspaceOptionID]bool{}
		for _, field := range before.Fields {
			for _, option := range field.Config.Options {
				existing[option.ID] = true
			}
		}
		for _, field := range p.definition.Fields {
			for _, option := range field.Config.Options {
				if !existing[option.ID] {
					p.impact.NewOptions = append(p.impact.NewOptions, option.Name)
				}
			}
		}
	}
	changed := map[base.WorkspaceFieldID]bool{}
	primaryChanged := false
	for _, f := range before.Fields {
		if f.Primary && string(f.ID) != p.primary {
			primaryChanged = true
		}
	}
	for _, f := range p.definition.Fields {
		if f.Primary {
			old, err := p.current.Field(string(f.ID), "")
			if err != nil || !old.Primary {
				primaryChanged = true
			}
		}
	}
	for _, step := range p.steps {
		if step.changed && step.from.ID != "" {
			changed[step.from.ID] = true
		}
		if step.from.Primary && step.changed {
			primaryChanged = true
		}
	}
	oldIndexes := map[string]model.TableIndex{}
	newIndexes := map[string]model.TableIndex{}
	names := map[string]bool{}
	for _, idx := range before.Indexes {
		oldIndexes[idx.Name] = idx
		names[idx.Name] = true
	}
	if !drop {
		for _, idx := range p.definition.Indexes {
			newIndexes[idx.Name] = idx
			names[idx.Name] = true
		}
	}
	oldSpecs, err := orderedIndexMap(p.current.Snapshot)
	if err != nil {
		return err
	}
	nextSpecs, err := orderedIndexMap(p.next)
	if err != nil {
		return err
	}
	sql := p.unit.SQL()
	for _, name := range slices.Sorted(maps.Keys(names)) {
		old, had := oldIndexes[name]
		next, has := newIndexes[name]
		effect := ""
		switch {
		case !has:
			effect = "remove"
		case !had:
			effect = "create"
		case !slices.Equal(old.Fields, next.Fields) || p.next != nil && !sql.OrderedIndexEqual(p.current.ID(), oldSpecs[name], nextSpecs[name]):
			effect = "rebuild"
		case p.next == nil:
			for _, id := range old.Fields {
				if changed[id] {
					effect = "rebuild"
					break
				}
			}
		}
		if effect != "" {
			p.impact.Indexes = append(p.impact.Indexes, model.IndexEffect{Name: name, Effect: effect})
		}
	}
	texts := map[base.WorkspaceFieldID]bool{}
	for _, id := range before.FullText {
		texts[id] = true
	}
	for _, id := range p.definition.FullText {
		texts[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(texts)) {
		effect := ""
		switch {
		case drop || !slices.Contains(p.definition.FullText, id):
			effect = "remove"
		case !slices.Contains(before.FullText, id):
			effect = "add"
		case changed[id]:
			effect = "rebuild"
		}
		if effect != "" {
			p.impact.FullText = append(p.impact.FullText, model.FullTextEffect{FieldID: id, Effect: effect})
		}
	}
	if before.RecordPage != nil {
		surviving := map[base.WorkspaceFieldID]bool{}
		if !drop {
			for _, f := range p.definition.Fields {
				surviving[f.ID] = true
			}
		}
		if before.RecordPage.TitleFieldID != "" && !surviving[before.RecordPage.TitleFieldID] {
			p.impact.RecordPage = append(p.impact.RecordPage, model.RecordPageEffect{
				Part:    "titleFieldID",
				FieldID: before.RecordPage.TitleFieldID,
				Effect:  "clear",
			})
		}
		for _, sec := range before.RecordPage.Sections {
			for _, fid := range sec.FieldIDs {
				if !surviving[fid] {
					p.impact.RecordPage = append(p.impact.RecordPage, model.RecordPageEffect{
						Part:      "section",
						SectionID: sec.ID,
						FieldID:   fid,
						Effect:    "remove",
					})
				}
			}
		}
	}
	if drop || primaryChanged {
		edges, err := p.unit.IncomingTableEdges(p.current.ID())
		if err != nil {
			return err
		}
		seen := map[model.TableDependent]bool{}
		for _, edge := range edges {
			reason := "file_reference"
			if edge.SourceID == string(edge.SourceTableID) {
				reason = "relation_declaration"
			} else if edge.RowID != "" {
				reason = "row_reference"
			}
			if !drop && reason != "relation_declaration" {
				continue
			}
			dep := model.TableDependent{TableID: edge.SourceTableID, FieldID: edge.FieldID, Reason: reason}
			if !seen[dep] {
				p.impact.Dependents = append(p.impact.Dependents, dep)
				seen[dep] = true
			}
		}
		if drop && len(edges) > 0 {
			p.impact.Blockers = append(p.impact.Blockers, model.WorkspaceError{Code: "reference_in_use", Message: "Unlink surviving strong references and relation declarations before dropping the table", FieldPath: "/ops/0"})
		}
	}
	views, err := p.unit.TableViews(p.current.ID())
	if err != nil {
		return err
	}
	for _, stored := range views {
		read, err := storedView(stored)
		if err != nil {
			return err
		}
		v := read.View
		if drop {
			p.impact.Views = append(p.impact.Views, model.ViewEffect{ID: v.ID, Name: v.Name, Part: "view", Effect: "remove"})
			continue
		}
		var issues []model.ViewIssue
		if p.next != nil {
			nextView := v
			cleanupViewOptionalFields(&nextView, p.definition.Fields)
			issues, err = viewDiagnostics(p.unit, &writeTable{Snapshot: p.next}, nextView, p.current.Snapshot)
			if err != nil {
				return err
			}
			if len(issues) > 0 && len(read.Issues) == 0 {
				read.Issues, err = viewDiagnostics(p.unit, p.current, v, p.current.Snapshot)
				if err != nil {
					return err
				}
			}
		}
		add := func(part string, id base.WorkspaceFieldID, effect string) {
			p.impact.Views = append(p.impact.Views, model.ViewEffect{ID: v.ID, Name: v.Name, Part: part, FieldID: id, Effect: effect})
		}
		if len(p.insertions) > 0 || len(before.Fields) != len(p.definition.Fields) {
			order := definitionViewOrder(v.FieldOrder, p.definition.Fields, p.insertions)
			for _, id := range v.FieldOrder {
				if !slices.Contains(order, id) {
					add("layout", id, "remove")
				}
			}
			for _, id := range order {
				if !slices.Contains(v.FieldOrder, id) {
					add("layout", id, "insert")
				}
			}
		}
		for _, part := range []string{"filter", "sort", "groupByFieldID", "dateFieldID", "endDateFieldID", "coverFieldID"} {
			effects := map[base.WorkspaceFieldID]string{}
			switch part {
			case "filter":
				for id := range changed {
					if filterUses(v.Filter, id) {
						effects[id] = "retain"
					}
				}
			case "sort":
				for _, order := range v.Sort {
					id := base.WorkspaceFieldID(order.Field)
					if changed[id] {
						effects[id] = "retain"
					}
				}
			case "groupByFieldID":
				if v.GroupByFieldID != "" && changed[v.GroupByFieldID] {
					spec, hasSpec := LookupEnabledViewType(v.Layout)
					if hasSpec && spec.GroupByField == ViewFieldOptional {
						kept := slices.ContainsFunc(p.definition.Fields, func(f model.TableField) bool {
							return f.ID == v.GroupByFieldID && isSingleSelectField(f)
						})
						if kept {
							effects[v.GroupByFieldID] = "retain"
						} else {
							effects[v.GroupByFieldID] = "remove"
						}
					} else {
						effects[v.GroupByFieldID] = "retain"
					}
				}
			case "dateFieldID":
				if v.DateFieldID != "" && changed[v.DateFieldID] {
					effects[v.DateFieldID] = "retain"
				}
			case "endDateFieldID":
				if v.EndDateFieldID != "" && changed[v.EndDateFieldID] {
					kept := slices.ContainsFunc(p.definition.Fields, func(f model.TableField) bool {
						return f.ID == v.EndDateFieldID && isDateFieldKind(f.Kind)
					})
					if kept {
						effects[v.EndDateFieldID] = "retain"
					} else {
						effects[v.EndDateFieldID] = "remove"
					}
				}
			case "coverFieldID":
				if v.CoverFieldID != "" && changed[v.CoverFieldID] {
					kept := slices.ContainsFunc(p.definition.Fields, func(f model.TableField) bool {
						return f.ID == v.CoverFieldID && isAttachmentField(f)
					})
					if kept {
						effects[v.CoverFieldID] = "retain"
					} else {
						effects[v.CoverFieldID] = "remove"
					}
				}
			}
			for _, issue := range issues {
				if !strings.HasPrefix(string(issue.FieldPath), "/"+part) {
					continue
				}
				known := slices.ContainsFunc(read.Issues, func(old model.ViewIssue) bool {
					return old.FieldPath == issue.FieldPath && old.FieldID == issue.FieldID
				})
				if effects[issue.FieldID] != "" || !known {
					effects[issue.FieldID] = "needsRepair"
				}
			}
			for _, id := range slices.Sorted(maps.Keys(effects)) {
				add(part, id, effects[id])
			}
		}
	}
	return nil
}

func filterUses(raw jsontext.Value, id base.WorkspaceFieldID) bool {
	if raw == nil {
		return false
	}
	var leaf filterAST
	if decode(raw, &leaf) != nil {
		return false
	}
	return leaf.Field == string(id) || slices.ContainsFunc(leaf.Args, func(child jsontext.Value) bool { return filterUses(child, id) })
}
