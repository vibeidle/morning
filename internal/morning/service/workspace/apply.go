package workspace

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/errors"
)

type mutation struct {
	Kind             string           `json:"kind"`
	Table            jsontext.Value   `json:"table"`
	Rows             []jsontext.Value `json:"rows"`
	Updates          []jsontext.Value `json:"updates"`
	Row              jsontext.Value   `json:"row"`
	ETag             string           `json:"etag"`
	IfDefinitionETag string           `json:"ifDefinitionETag"`
	Returning        *struct {
		Fields []string `json:"fields"`
	} `json:"returning"`
	Position *struct {
		Before base.WorkspaceRowID `json:"before"`
		After  base.WorkspaceRowID `json:"after"`
	} `json:"position"`
	CreateOptions bool                    `json:"createOptions"`
	Match         []string                `json:"match"`
	MatchMode     string                  `json:"matchMode"`
	Refs          []*string               `json:"refs"`
	Filter        jsontext.Value          `json:"filter"`
	MaxRows       int                     `json:"maxRows"`
	ExpectedCount *int                    `json:"expectedCount"`
	Patch         string                  `json:"patch"`
	Ref           *model.WorkspaceBinding `json:"ref"`
	parsed        model.WorkspacePatch
	start, end    int
}

// ApplyItems is parsed before opening the business transaction; its original bytes are never resolved against current data for replay.
type ApplyItems struct {
	requestID string
	items     []mutation
	intent    []any
	statuses  []model.WorkspaceWriteItem
	metadata  jsontext.Value
}

func invalid(message string) error { return model.WorkspaceFailure("invalid_field", message) }

func checkCount(layer, unit string, actual, maximum int) error {
	if actual < 1 {
		return model.WorkspaceLimit(layer, unit, actual, 1)
	}
	if actual > maximum {
		return model.WorkspaceLimit(layer, unit, actual, maximum)
	}
	return nil
}

func closedObject(raw jsontext.Value, required, optional string) (map[string]jsontext.Value, error) {
	return closedMembers(raw, required, optional, "invalid_field")
}

func closedMembers(raw jsontext.Value, required, optional, unknownCode string) (map[string]jsontext.Value, error) {
	var obj map[string]jsontext.Value
	if raw.Kind() != '{' || json.Unmarshal(raw, &obj) != nil {
		return nil, invalid("Expected an object with unique members")
	}
	names := strings.Fields(required + " " + optional)
	for key, v := range obj {
		if !slices.Contains(names, key) {
			return nil, model.WorkspaceFailure(unknownCode, "Unexpected member: "+key)
		}
		if v.Kind() == 'n' {
			return nil, invalid("Unexpected or null member: " + key)
		}
		if key == "requestID" && (v.Kind() != '"' || string(v) == `""`) {
			return nil, invalid("Expected a requestID")
		}
	}
	for key := range strings.FieldsSeq(required) {
		if len(obj[key]) == 0 {
			return nil, invalid("Missing member: " + key)
		}
	}
	return obj, nil
}

func decode(raw jsontext.Value, out any) error {
	if err := json.Unmarshal(raw, out, json.RejectUnknownMembers(true)); err != nil {
		return invalid("Wrong member or value type")
	}
	return nil
}

func prepareApply(requestID string, inputs []jsontext.Value, metadata jsontext.Value, direct bool) (*ApplyItems, error) {
	if _, err := expiration(requestID); err != nil {
		return nil, err
	}
	if err := checkCount("batch", "items", len(inputs), 100); err != nil {
		return nil, err
	}
	var shared struct {
		RequestID string `json:"requestID"`
	}
	if metadata.Kind() != '{' || json.Unmarshal(metadata, &shared) != nil || shared.RequestID != requestID {
		return nil, invalid("Metadata must include the effective requestID")
	}
	meta, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	p := &ApplyItems{requestID: requestID, metadata: meta}
	total := len(meta)
	refs := map[string]bool{}
	for index, raw := range inputs {
		var item mutation
		if err := decode(raw, &item); err != nil {
			return nil, err
		}
		required, optional, action, count := "kind table", "", "", 1
		switch item.Kind {
		case "table_insert":
			required += " rows"
			optional = "position createOptions ifDefinitionETag returning refs match matchMode"
			action, count = "insert", len(item.Rows)
		case "table_update":
			required += " updates"
			optional = "createOptions ifDefinitionETag returning"
			action, count = "update", len(item.Updates)
		case "table_delete":
			if len(item.Filter) > 0 {
				required += " filter maxRows"
				optional = "expectedCount"
				action = "deleteWhere"
			} else {
				required += " rows"
				action, count = "delete", len(item.Rows)
			}
		case "check":
			optional = "ifDefinitionETag"
			action = "check"
		case "checkRow":
			required += " row"
			optional = "etag"
			action = "checkRow"
		case "patch":
			required, optional = "kind patch", "ref"
		default:
			return nil, invalid("Unknown Apply item kind")
		}
		obj, err := closedObject(raw, required, optional)
		if err != nil {
			return nil, err
		}
		if item.Returning != nil {
			if _, err := closedObject(obj["returning"], "fields", ""); err != nil {
				return nil, err
			}
			if item.Returning.Fields == nil {
				return nil, invalid("returning.fields must be an array")
			}
		}
		if value, ok := obj["position"]; ok {
			position, e := closedObject(value, "", "before after")
			if e != nil || len(position) != 1 || item.Position.Before.Validate() != nil && item.Position.After.Validate() != nil {
				return nil, invalid("Position requires one live before or after row ID")
			}
		}
		if _, ok := obj["ifDefinitionETag"]; ok && item.IfDefinitionETag == "" {
			return nil, invalid("Expected a definition ETag")
		}
		if _, ok := obj["match"]; ok {
			if len(item.Match) == 0 {
				return nil, invalid("match must contain at least one field")
			}
			for _, ref := range item.Match {
				if strings.TrimSpace(ref) == "" {
					return nil, invalid("match field names must be non-empty")
				}
			}
		}
		if _, ok := obj["matchMode"]; ok {
			if len(item.Match) == 0 {
				return nil, invalid("matchMode requires match")
			}
			if item.MatchMode != "upsert" && item.MatchMode != "update_only" {
				return nil, invalid("matchMode must be upsert or update_only")
			}
		}
		if _, ok := obj["refs"]; ok {
			if len(item.Refs) != len(item.Rows) {
				return nil, invalid("refs must align with rows")
			}
			for _, name := range item.Refs {
				if name == nil {
					continue
				}
				if *name == "" || refs[*name] {
					return nil, invalid("Batch refs must be nonempty and unique")
				}
				refs[*name] = true
			}
		}
		item.start = len(p.statuses)
		if item.Kind == "patch" {
			patch, e := model.ParseWorkspaceBatchPatch(item.Patch, requestID)
			if e != nil {
				return nil, e
			}
			item.parsed = patch
			if item.Ref != nil {
				if _, err := closedObject(obj["ref"], "nodeID admissionPath", ""); err != nil {
					return nil, err
				}
				if item.Ref.NodeID.Validate() != nil || len(patch.Sections) != 1 || patch.Sections[0].Action != "update" || patch.Sections[0].MoveTo != "" || patch.Sections[0].Path != item.Ref.AdmissionPath {
					return nil, invalid("A bound patch updates one document at its admission path")
				}
			}
			delete(obj, "patch")
			meta, err := json.Marshal(obj)
			if err != nil {
				return nil, err
			}
			total += len(meta) + len(item.Patch)
			for pos, section := range patch.Sections {
				for _, path := range []string{section.Path, section.MoveTo} {
					if path != "" {
						if err := db.CheckWorkspaceWritable(path); err != nil {
							return nil, err
						}
					}
				}
				status := patchItem(section, pos)
				status.ItemIndex = new(index)
				p.statuses = append(p.statuses, status)
			}
			p.intent = append(p.intent, struct {
				Kind  string
				Ref   *model.WorkspaceBinding
				Patch model.WorkspacePatch
			}{item.Kind, item.Ref, patch})
			item.Patch = ""
		} else {
			compact, err := json.Marshal(raw)
			if err != nil {
				return nil, err
			}
			maxBytes := 1 << 20
			maxOps := 100
			if item.Kind == "table_insert" || item.Kind == "table_update" {
				maxBytes = 4 << 20
				maxOps = 1000
			}
			if !direct && len(compact) > maxBytes {
				return nil, model.WorkspaceLimit("table", "bytes", len(compact), maxBytes)
			}
			total += len(compact)
			p.intent = append(p.intent, jsontext.Value(compact))
			if err := checkCount("table", "operations", count, maxOps); err != nil {
				return nil, err
			}
			if action == "deleteWhere" {
				if err := checkCount("deleteWhere", "rows", item.MaxRows, 500); err != nil {
					return nil, err
				}
			}
			for op := range count {
				status := model.WorkspaceWriteItem{ItemIndex: new(index), Action: action, Status: "not_executed"}
				if strings.HasPrefix(item.Kind, "table_") {
					status.OperationIndex = new(op)
				}
				p.statuses = append(p.statuses, status)
			}
		}
		item.end = len(p.statuses)
		p.items = append(p.items, item)
	}
	if total > 16<<20 {
		return nil, model.WorkspaceLimit("batch", "bytes", total, 16<<20)
	}
	return p, nil
}

// CommitApply owns receipt admission and the one transaction; a ledger owner can run additional local work around Apply in the callback.
func (s *Service) CommitApply(ctx context.Context, operation string, p *ApplyItems, execute func(*db.WorkspaceTx, *model.WorkspaceWriteResult) error) (model.WorkspaceWriteResult, error) {
	_, request, err := admitReceipt(ctx, operation, p.requestID)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	return s.commitReceipt(ctx, request, p.digest, slices.Clone(p.statuses), execute)
}

func (s *Service) commitItems(ctx context.Context, operation string, tableID base.WorkspaceNodeID, p *ApplyItems) (model.WorkspaceWriteResult, error) {
	_, request, err := admitReceipt(ctx, operation, p.requestID)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	var patchStatuses []model.WorkspaceWriteItem
	for _, op := range p.items {
		if op.Kind == "patch" {
			patchStatuses = append(patchStatuses, p.statuses[op.start:op.end]...)
		}
	}
	if len(patchStatuses) > 0 {
		if err := patchReceiptPreflight(p.requestID, patchStatuses); err != nil {
			rejected := model.WorkspaceWriteResult{
				RequestID: p.requestID,
				Status:    "failed",
				Atomicity: "batch",
				Committed: new(false),
				Items:     slices.Clone(p.statuses),
				Error:     business(err),
			}
			return rejected, err
		}
	}
	res, err := s.commitReceiptOnTable(ctx, tableID, request, p.digest, slices.Clone(p.statuses), func(tx *db.WorkspaceTx, r *model.WorkspaceWriteResult) error {
		var err error
		r.Items, err = s.Apply(ctx, tx, p)
		return err
	})
	if err == nil && res.Status == "committed" {
		items := slices.Clone(res.Items)
		db.RunAfterUnlock(ctx, func() {
			s.reconcileMatchAutoIndexes(db.WithoutTx(context.WithoutCancel(ctx)), p, items)
		})
	}
	return res, err
}

func (s *Service) reconcileMatchAutoIndexes(ctx context.Context, p *ApplyItems, items []model.WorkspaceWriteItem) {
	for _, op := range p.items {
		if op.Kind != "table_insert" || len(op.Match) == 0 || op.start >= len(items) {
			continue
		}
		tid := items[op.start].NodeID
		if tid == "" {
			continue
		}
		var cands []AutoIndexCandidate
		_ = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
			def, err := tx.Definition(tid)
			if err != nil {
				return err
			}
			snap, err := table.Open(tid, def.ETag(), def.Definition.Bytes())
			if err != nil {
				return err
			}
			for _, ref := range op.Match {
				if f, err := snap.Field(ref, ""); err == nil {
					cands = append(cands, AutoIndexCandidate{FieldID: f.ID, Priority: AutoIndexPriorityMatch})
				}
			}
			for _, f := range snap.Fields() {
				if f.Kind == "message" && !f.Config.Multiple {
					cands = append(cands, AutoIndexCandidate{FieldID: f.ID, Priority: AutoIndexPriorityMessage})
				}
			}
			return nil
		})
		if len(cands) > 0 {
			_ = s.ReconcileAutoIndexes(ctx, tid, cands)
		}
	}
}

// ApplyBatch accepts only plain workspace items. Presence of a ledger member, even null, is an error.
func (s *Service) ApplyBatch(ctx context.Context, raw jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	if _, err := authorizeWrite(ctx); err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	var body struct {
		RequestID string           `json:"requestID"`
		Items     []jsontext.Value `json:"items"`
	}
	if _, err := closedObject(raw, "items", "requestID"); err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	if err := decode(raw, &body); err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	return s.commitRequest(ctx, "workspace_apply", body.RequestID, headerID, body.Items, "")
}

func (s *Service) commitRequest(ctx context.Context, operation, body, header string, items []jsontext.Value, tableID base.WorkspaceNodeID) (model.WorkspaceWriteResult, error) {
	id, err := EffectiveRequestID(ctx, body, header)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	meta, err := json.Marshal(map[string]string{"requestID": id})
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	plan, err := prepareApply(id, items, meta, operation != "workspace_apply")
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	if operation != "workspace_apply" {
		for i := range plan.statuses {
			plan.statuses[i].ItemIndex = nil
		}
	}
	return s.commitItems(ctx, operation, tableID, plan)
}

func directTableID(target jsontext.Value) base.WorkspaceNodeID {
	var text string
	if target.Kind() == '"' && json.Unmarshal(target, &text) == nil {
		id := base.WorkspaceNodeID(text)
		if id.Validate() == nil {
			return id
		}
	}
	if target.Kind() == '{' {
		var binding model.WorkspaceBinding
		if json.Unmarshal(target, &binding) == nil && binding.NodeID.Validate() == nil {
			return binding.NodeID
		}
	}
	return ""
}

func (s *Service) direct(ctx context.Context, kind string, target, body jsontext.Value, header string) (model.WorkspaceWriteResult, error) {
	if _, err := authorizeWrite(ctx); err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	var obj map[string]jsontext.Value
	if body.Kind() != '{' || json.Unmarshal(body, &obj) != nil {
		return model.WorkspaceWriteResult{}, invalid("Expected verb parameters")
	}
	compact, err := json.Marshal(body)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	maxBytes := 1 << 20
	if kind == "table_insert" || kind == "table_update" {
		maxBytes = 4 << 20
	}
	if len(compact) > maxBytes {
		return model.WorkspaceWriteResult{}, model.WorkspaceLimit("table", "bytes", len(compact), maxBytes)
	}
	for _, reserved := range []string{"kind", "table", "refs"} {
		if _, ok := obj[reserved]; ok {
			return model.WorkspaceWriteResult{}, invalid("Unexpected verb member: " + reserved)
		}
	}
	var id string
	if value, ok := obj["requestID"]; ok {
		if value.Kind() != '"' || json.Unmarshal(value, &id) != nil || id == "" {
			return model.WorkspaceWriteResult{}, invalid("Expected a requestID")
		}
		delete(obj, "requestID")
	}
	obj["table"] = target
	obj["kind"], err = json.Marshal(kind)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	tableID := directTableID(target)
	if tableID == "" && len(target) > 0 {
		_ = s.store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
			if resolved, rErr := table.ResolveTableRef(target, w, "/table"); rErr == nil {
				tableID = resolved
			}
			return nil
		})
	}
	if vs := model.ViewScopeFromContext(ctx); vs != nil {
		if tableID == "" {
			if vs.Kind != model.ViewScopeKindPlugin || !vs.HasPermission(model.PluginPermLibraryWrite) || !vs.SlotWritable() {
				return model.WorkspaceWriteResult{}, model.BindingRequiredError(tableID)
			}
		} else {
			if !vs.CanReadTable(tableID) {
				return model.WorkspaceWriteResult{}, model.BindingRequiredError(tableID)
			}
			if !vs.CanWriteTable(tableID) {
				return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied.New("View slot scope does not permit table writes")
			}
		}
	}
	return s.commitRequest(ctx, kind, id, header, []jsontext.Value{raw}, tableID)
}

func (s *Service) Insert(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	return s.direct(ctx, "table_insert", target, input, headerID)
}
func (s *Service) Update(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	return s.direct(ctx, "table_update", target, input, headerID)
}
func (s *Service) Delete(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	return s.direct(ctx, "table_delete", target, input, headerID)
}
