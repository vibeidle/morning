package workspace

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

var pluginViewPanelIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func transactionTables(tx *db.WorkspaceTx) *writeUnit {
	return &writeUnit{WorkspaceTx: tx, tables: map[base.WorkspaceNodeID]*writeTable{}}
}

func defaultLayout(snap *table.Snapshot) model.TableViewLayout {
	out := model.TableViewLayout{Layout: "table", Widths: map[base.WorkspaceFieldID]int{}, Hidden: []base.WorkspaceFieldID{}, Sort: []model.TableSort{}}
	for _, f := range snap.Fields() {
		out.FieldOrder = append(out.FieldOrder, f.ID)
	}
	return out
}

func viewMembers(raw jsontext.Value, creating bool) (map[string]jsontext.Value, error) {
	var members map[string]jsontext.Value
	if raw.Kind() != '{' || decode(raw, &members) != nil {
		return nil, invalid("Expected a view object")
	}
	allowed := strings.Fields("name layout fieldOrder hidden widths rowHeight frozenFieldID filter sort groupByFieldID dateFieldID endDateFieldID coverFieldID calendarMode ganttScale ganttRowMode pluginPackage pluginPanelID requestID")
	if !creating {
		allowed = append(allowed, "ifViewETag")
	}
	for key, val := range members {
		nullable := !creating && (key == "filter" || key == "groupByFieldID" || key == "dateFieldID" || key == "endDateFieldID" || key == "coverFieldID" || key == "frozenFieldID")
		if !slices.Contains(allowed, key) || val.Kind() == 'n' && !nullable {
			return nil, invalid("Unexpected or null view member: " + key)
		}
	}
	return members, nil
}

func validateGroupByField(t *writeTable, ref string, at jsontext.Pointer) (base.WorkspaceFieldID, error) {
	f, err := t.Field(ref, at)
	if err != nil {
		return "", err
	}
	if f.Kind != "select" || f.Config.Multiple {
		return "", &model.WorkspaceError{Code: "invalid_field", Message: "groupByFieldID must reference a single-value select field", FieldPath: string(at), FieldID: f.ID}
	}
	return f.ID, nil
}

func validateDateField(t *writeTable, ref string, at jsontext.Pointer) (base.WorkspaceFieldID, error) {
	f, err := t.Field(ref, at)
	if err != nil {
		return "", err
	}
	if !isDateFieldKind(f.Kind) {
		return "", &model.WorkspaceError{Code: "invalid_field", Message: "Date field binding must reference a date, createdAt, or updatedAt field", FieldPath: string(at), FieldID: f.ID}
	}
	return f.ID, nil
}

func validateCoverField(t *writeTable, ref string, at jsontext.Pointer) (base.WorkspaceFieldID, error) {
	f, err := t.Field(ref, at)
	if err != nil {
		return "", err
	}
	if f.Kind != "attachment" {
		return "", &model.WorkspaceError{Code: "invalid_field", Message: "coverFieldID must reference an attachment field", FieldPath: string(at), FieldID: f.ID}
	}
	return f.ID, nil
}

func clearLayoutForbiddenFields(view *model.TableView, spec ViewTypeSpec) {
	if spec.GroupByField == ViewFieldForbidden {
		view.GroupByFieldID = ""
	}
	if spec.DateField == ViewFieldForbidden {
		view.DateFieldID = ""
	}
	if spec.EndDateField == ViewFieldForbidden {
		view.EndDateFieldID = ""
	}
	if spec.CoverField == ViewFieldForbidden {
		view.CoverFieldID = ""
	}
	if !spec.SupportsCalendarMode {
		view.CalendarMode = ""
	}
	if !spec.SupportsGanttScale {
		view.GanttScale = ""
	}
	if !spec.SupportsGanttRowMode {
		view.GanttRowMode = ""
	}
	if view.Layout != "plugin" {
		view.PluginPackage = ""
		view.PluginPanelID = ""
	}
}

func editLayout(u *writeUnit, t *writeTable, view *model.TableView, members map[string]jsontext.Value) error {
	for _, key := range []string{"name", "layout", "groupByFieldID", "dateFieldID", "endDateFieldID", "coverFieldID", "calendarMode", "ganttScale", "ganttRowMode", "pluginPackage", "pluginPanelID", "fieldOrder", "hidden", "widths", "rowHeight", "frozenFieldID", "sort", "filter"} {
		raw, ok := members[key]
		if !ok {
			continue
		}
		switch key {
		case "name":
			var name string
			if err := decode(raw, &name); err != nil {
				return err
			}
			normalized, err := table.ViewName(name, "/name")
			if err != nil {
				return err
			}
			view.Name = normalized
		case "layout":
			var layout string
			if decode(raw, &layout) != nil {
				return invalid("Expected a valid view layout")
			}
			spec, ok := LookupEnabledViewType(layout)
			if !ok {
				return invalid("Expected table, board, timeline, calendar, gantt, or plugin layout")
			}
			if view.Layout != layout {
				view.Layout = layout
				clearLayoutForbiddenFields(view, spec)
			}
		case "groupByFieldID":
			if raw.Kind() == 'n' {
				view.GroupByFieldID = ""
				continue
			}
			var ref string
			if err := decode(raw, &ref); err != nil {
				return err
			}
			if ref == "" {
				view.GroupByFieldID = ""
				continue
			}
			fid, err := validateGroupByField(t, ref, "/groupByFieldID")
			if err != nil {
				return err
			}
			view.GroupByFieldID = fid
		case "dateFieldID":
			if raw.Kind() == 'n' {
				view.DateFieldID = ""
				continue
			}
			var ref string
			if err := decode(raw, &ref); err != nil {
				return err
			}
			if ref == "" {
				view.DateFieldID = ""
				continue
			}
			fid, err := validateDateField(t, ref, "/dateFieldID")
			if err != nil {
				return err
			}
			view.DateFieldID = fid
		case "endDateFieldID":
			if raw.Kind() == 'n' {
				view.EndDateFieldID = ""
				continue
			}
			var ref string
			if err := decode(raw, &ref); err != nil {
				return err
			}
			if ref == "" {
				view.EndDateFieldID = ""
				continue
			}
			fid, err := validateDateField(t, ref, "/endDateFieldID")
			if err != nil {
				return err
			}
			view.EndDateFieldID = fid
		case "coverFieldID":
			if raw.Kind() == 'n' {
				view.CoverFieldID = ""
				continue
			}
			var ref string
			if err := decode(raw, &ref); err != nil {
				return err
			}
			if ref == "" {
				view.CoverFieldID = ""
				continue
			}
			fid, err := validateCoverField(t, ref, "/coverFieldID")
			if err != nil {
				return err
			}
			view.CoverFieldID = fid
		case "calendarMode":
			var mode string
			if err := decode(raw, &mode); err != nil {
				return err
			}
			if !validCalendarMode(mode) {
				return invalid("Expected month, week, or day for calendarMode")
			}
			view.CalendarMode = mode
		case "ganttScale":
			var scale string
			if err := decode(raw, &scale); err != nil {
				return err
			}
			if !validGanttScale(scale) {
				return invalid("Expected day, week, month, quarter, or year for ganttScale")
			}
			view.GanttScale = scale
		case "ganttRowMode":
			var mode string
			if err := decode(raw, &mode); err != nil {
				return err
			}
			if !validGanttRowMode(mode) {
				return invalid("Expected all_rows or visible_horizon for ganttRowMode")
			}
			view.GanttRowMode = mode
		case "pluginPackage":
			var pkg string
			if err := decode(raw, &pkg); err != nil {
				return err
			}
			view.PluginPackage = pkg
		case "pluginPanelID":
			var panelID string
			if err := decode(raw, &panelID); err != nil {
				return err
			}
			view.PluginPanelID = panelID
		case "fieldOrder", "hidden":
			var refs []string
			if err := decode(raw, &refs); err != nil {
				return err
			}
			ids, err := t.FieldIDs(refs, jsontext.Pointer("/"+key))
			if err != nil {
				return err
			}
			if key == "hidden" {
				view.Hidden = ids
			} else {
				if len(ids) != len(t.Definition().Fields) {
					return invalid("fieldOrder must include every field once")
				}
				view.FieldOrder = ids
			}
		case "widths":
			var widths map[string]int
			if err := decode(raw, &widths); err != nil {
				return err
			}
			view.Widths = map[base.WorkspaceFieldID]int{}
			for ref, width := range widths {
				f, err := t.Field(ref, "/widths")
				if err != nil {
					return err
				}
				if width <= 0 || view.Widths[f.ID] != 0 {
					return invalid("Expected one positive width per field")
				}
				view.Widths[f.ID] = width
			}
		case "rowHeight":
			var height string
			if err := decode(raw, &height); err != nil {
				return err
			}
			if height != "" && !slices.Contains([]string{"short", "medium", "tall", "extraTall"}, height) {
				return invalid("Expected short, medium, tall, or extraTall for rowHeight")
			}
			view.RowHeight = height
		case "frozenFieldID":
			if raw.Kind() == 'n' {
				view.FrozenFieldID = ""
				continue
			}
			var ref string
			if err := decode(raw, &ref); err != nil {
				return err
			}
			if ref == "" {
				view.FrozenFieldID = ""
				continue
			}
			f, err := t.Field(ref, "/frozenFieldID")
			if err != nil {
				return err
			}
			view.FrozenFieldID = f.ID
		case "filter":
			if raw.Kind() == 'n' {
				view.Filter = nil
			} else {
				if _, _, err := compilePredicate(raw, t.Snapshot, u, u.SQL(), false, &view.Filter, nil); err != nil {
					return err
				}
			}
		case "sort":
			sorts, err := parseSort(raw)
			if err != nil {
				return err
			}
			view.Sort, err = boundOrder(t.Snapshot, sorts, "/sort")
			if err != nil {
				return err
			}
		}
	}
	spec, ok := LookupEnabledViewType(view.Layout)
	if !ok {
		return invalid("Expected table, board, timeline, calendar, gantt, or plugin layout")
	}
	switch spec.GroupByField {
	case ViewFieldRequired:
		if view.GroupByFieldID == "" {
			return &model.WorkspaceError{Code: "invalid_field", Message: "View requires groupByFieldID", FieldPath: "/groupByFieldID"}
		}
		if _, err := validateGroupByField(t, string(view.GroupByFieldID), "/groupByFieldID"); err != nil {
			return err
		}
	case ViewFieldOptional:
		if view.GroupByFieldID != "" {
			if _, err := validateGroupByField(t, string(view.GroupByFieldID), "/groupByFieldID"); err != nil {
				return err
			}
		}
	case ViewFieldForbidden:
		if view.GroupByFieldID != "" {
			return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept groupByFieldID", FieldPath: "/groupByFieldID"}
		}
	}
	switch spec.DateField {
	case ViewFieldRequired:
		if view.DateFieldID == "" {
			return &model.WorkspaceError{Code: "invalid_field", Message: "View requires dateFieldID", FieldPath: "/dateFieldID"}
		}
		if _, err := validateDateField(t, string(view.DateFieldID), "/dateFieldID"); err != nil {
			return err
		}
	case ViewFieldOptional:
		if view.DateFieldID != "" {
			if _, err := validateDateField(t, string(view.DateFieldID), "/dateFieldID"); err != nil {
				return err
			}
		}
	case ViewFieldForbidden:
		if view.DateFieldID != "" {
			return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept dateFieldID", FieldPath: "/dateFieldID"}
		}
	}
	switch spec.EndDateField {
	case ViewFieldOptional:
		if view.EndDateFieldID != "" {
			if _, err := validateDateField(t, string(view.EndDateFieldID), "/endDateFieldID"); err != nil {
				return err
			}
		}
	case ViewFieldForbidden:
		if view.EndDateFieldID != "" {
			return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept endDateFieldID", FieldPath: "/endDateFieldID"}
		}
	}
	switch spec.CoverField {
	case ViewFieldOptional:
		if view.CoverFieldID != "" {
			if _, err := validateCoverField(t, string(view.CoverFieldID), "/coverFieldID"); err != nil {
				return err
			}
		}
	case ViewFieldForbidden:
		if view.CoverFieldID != "" {
			return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept coverFieldID", FieldPath: "/coverFieldID"}
		}
	}
	if view.CalendarMode != "" && !spec.SupportsCalendarMode {
		return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept calendarMode", FieldPath: "/calendarMode"}
	}
	if view.GanttScale != "" && !spec.SupportsGanttScale {
		return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept ganttScale", FieldPath: "/ganttScale"}
	}
	if view.GanttRowMode != "" && !spec.SupportsGanttRowMode {
		return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept ganttRowMode", FieldPath: "/ganttRowMode"}
	}
	if view.Layout == "plugin" {
		if !id.ValidPackageName(view.PluginPackage) {
			return &model.WorkspaceError{Code: "invalid_field", Message: "Plugin view requires a valid pluginPackage", FieldPath: "/pluginPackage"}
		}
		if !pluginViewPanelIDPattern.MatchString(view.PluginPanelID) {
			return &model.WorkspaceError{Code: "invalid_field", Message: "Plugin view requires a valid pluginPanelID", FieldPath: "/pluginPanelID"}
		}
	} else {
		if view.PluginPackage != "" {
			return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept pluginPackage", FieldPath: "/pluginPackage"}
		}
		if view.PluginPanelID != "" {
			return &model.WorkspaceError{Code: "invalid_field", Message: "View layout does not accept pluginPanelID", FieldPath: "/pluginPanelID"}
		}
	}
	return nil
}

func parseSort(raw jsontext.Value) ([]model.TableSort, error) {
	var entries []jsontext.Value
	if raw.Kind() != '[' || decode(raw, &entries) != nil {
		return nil, invalid("Expected a sort array")
	}
	out := make([]model.TableSort, len(entries))
	for index, entry := range entries {
		if _, err := closedObject(entry, "field", "desc"); err != nil {
			return nil, err
		}
		if err := decode(entry, &out[index]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func storedView(stored model.WorkspaceTableView) (model.ViewRead, error) {
	layout, err := stored.LayoutState.Decode[model.TableViewLayout]()
	if err != nil {
		return model.ViewRead{}, err
	}
	issues, err := stored.Issues.Decode[[]model.ViewIssue]()
	if err != nil {
		return model.ViewRead{}, err
	}
	status := "ready"
	if len(issues) > 0 {
		status = "needsRepair"
	}
	view := model.TableView{ID: stored.ID, Name: stored.Name}
	view.SetLayout(layout)
	return model.ViewRead{View: view, IsDefault: stored.IsDefault, ViewETag: stored.ETag(), QueryRev: stored.QueryTag(), Issues: issues, Status: status}, nil
}

func viewDiagnostics(u *writeUnit, t *writeTable, view model.TableView, before *table.Snapshot) ([]model.ViewIssue, error) {
	issues := []model.ViewIssue{}
	issue := func(err error, at jsontext.Pointer, ref string) error {
		if err == nil {
			return nil
		}
		failure := business(err)
		if failure == nil {
			return err
		}
		id := base.WorkspaceFieldID(ref)
		if id.Validate() != nil {
			id = ""
		}
		if failure.FieldID != "" {
			id = failure.FieldID
		}
		name := ""
		if before != nil && id != "" {
			if field, e := before.Field(string(id), at); e == nil {
				name = field.Name
			}
		}
		issues = append(issues, model.ViewIssue{Code: "view_needs_repair", Message: failure.Message, FieldPath: at, FieldID: id, LastName: name, Reason: failure.Code})
		return nil
	}
	var walk func(jsontext.Value, jsontext.Pointer) error
	walk = func(raw jsontext.Value, at jsontext.Pointer) error {
		var leaf filterAST
		if decode(raw, &leaf) == nil && (leaf.Op == "and" || leaf.Op == "not" || leaf.Op == "or") && len(leaf.Args) > 0 {
			for index, child := range leaf.Args {
				if err := walk(child, at+"/args/"+pointerIndex(index)); err != nil {
					return err
				}
			}
			return nil
		}
		_, _, err := compilePredicate(raw, t.Snapshot, u, u.SQL(), true, nil, nil)
		return issue(err, at, leaf.Field)
	}
	if view.Filter != nil {
		_, _, err := compilePredicate(view.Filter, t.Snapshot, u, u.SQL(), true, nil, nil)
		if err != nil {
			if err := walk(view.Filter, "/filter"); err != nil {
				return nil, err
			}
			if len(issues) == 0 {
				if err := issue(err, "/filter", ""); err != nil {
					return nil, err
				}
			}
		}
	}
	for index, sort := range view.Sort {
		if base.WorkspaceFieldID(sort.Field).Validate() != nil {
			if err := issue(invalid("Stored sort requires a stable field ID"), "/sort/"+pointerIndex(index)+"/field", sort.Field); err != nil {
				return nil, err
			}
		}
	}
	if _, err := boundOrder(t.Snapshot, view.Sort, "/sort"); err != nil {
		for index, sort := range view.Sort {
			_, e := boundOrder(t.Snapshot, []model.TableSort{sort}, "/sort")
			if err := issue(e, "/sort/"+pointerIndex(index)+"/field", sort.Field); err != nil {
				return nil, err
			}
		}
		if len(issues) == 0 {
			if err := issue(err, "/sort", ""); err != nil {
				return nil, err
			}
		}
	}
	spec, hasSpec := LookupEnabledViewType(view.Layout)
	if !hasSpec {
		if err := issue(invalid("Expected table, board, timeline, calendar, gantt, or plugin layout"), "/layout", ""); err != nil {
			return nil, err
		}
		return issues, nil
	}
	checkField := func(req ViewFieldRequirement, fieldID base.WorkspaceFieldID, path jsontext.Pointer, label string, validateFn func(*writeTable, string, jsontext.Pointer) (base.WorkspaceFieldID, error)) error {
		switch req {
		case ViewFieldRequired:
			if fieldID == "" {
				return issue(invalid("View requires "+label), path, "")
			}
			if _, err := validateFn(t, string(fieldID), path); err != nil {
				return issue(err, path, string(fieldID))
			}
		case ViewFieldOptional:
			if fieldID != "" {
				if _, err := validateFn(t, string(fieldID), path); err != nil {
					return issue(err, path, string(fieldID))
				}
			}
		case ViewFieldForbidden:
			if fieldID != "" {
				return issue(invalid("View layout does not accept "+label), path, string(fieldID))
			}
		}
		return nil
	}
	if err := checkField(spec.GroupByField, view.GroupByFieldID, "/groupByFieldID", "groupByFieldID", validateGroupByField); err != nil {
		return nil, err
	}
	if err := checkField(spec.DateField, view.DateFieldID, "/dateFieldID", "dateFieldID", validateDateField); err != nil {
		return nil, err
	}
	if err := checkField(spec.EndDateField, view.EndDateFieldID, "/endDateFieldID", "endDateFieldID", validateDateField); err != nil {
		return nil, err
	}
	if err := checkField(spec.CoverField, view.CoverFieldID, "/coverFieldID", "coverFieldID", validateCoverField); err != nil {
		return nil, err
	}
	if view.CalendarMode != "" {
		if !spec.SupportsCalendarMode {
			if err := issue(invalid("View layout does not accept calendarMode"), "/calendarMode", ""); err != nil {
				return nil, err
			}
		} else if !validCalendarMode(view.CalendarMode) {
			if err := issue(invalid("Expected month, week, or day for calendarMode"), "/calendarMode", ""); err != nil {
				return nil, err
			}
		}
	}
	if view.GanttScale != "" {
		if !spec.SupportsGanttScale {
			if err := issue(invalid("View layout does not accept ganttScale"), "/ganttScale", ""); err != nil {
				return nil, err
			}
		} else if !validGanttScale(view.GanttScale) {
			if err := issue(invalid("Expected day, week, month, quarter, or year for ganttScale"), "/ganttScale", ""); err != nil {
				return nil, err
			}
		}
	}
	if view.GanttRowMode != "" {
		if !spec.SupportsGanttRowMode {
			if err := issue(invalid("View layout does not accept ganttRowMode"), "/ganttRowMode", ""); err != nil {
				return nil, err
			}
		} else if !validGanttRowMode(view.GanttRowMode) {
			if err := issue(invalid("Expected all_rows or visible_horizon for ganttRowMode"), "/ganttRowMode", ""); err != nil {
				return nil, err
			}
		}
	}
	if view.Layout == "plugin" {
		if !id.ValidPackageName(view.PluginPackage) {
			if err := issue(invalid("Plugin view requires a valid pluginPackage"), "/pluginPackage", ""); err != nil {
				return nil, err
			}
		}
		if !pluginViewPanelIDPattern.MatchString(view.PluginPanelID) {
			if err := issue(invalid("Plugin view requires a valid pluginPanelID"), "/pluginPanelID", ""); err != nil {
				return nil, err
			}
		}
	} else {
		if view.PluginPackage != "" {
			if err := issue(invalid("View layout does not accept pluginPackage"), "/pluginPackage", ""); err != nil {
				return nil, err
			}
		}
		if view.PluginPanelID != "" {
			if err := issue(invalid("View layout does not accept pluginPanelID"), "/pluginPanelID", ""); err != nil {
				return nil, err
			}
		}
	}
	return issues, nil
}

func viewRead(u *writeUnit, t *writeTable, stored model.WorkspaceTableView) (model.ViewRead, error) {
	out, err := storedView(stored)
	if err != nil || len(out.Issues) > 0 {
		return out, err
	}
	out.Issues, err = viewDiagnostics(u, t, out.View, t.Snapshot)
	if len(out.Issues) > 0 {
		out.Status = "needsRepair"
	}
	return out, err
}

func viewQuerySemanticsChanged(oldLayout, newLayout model.TableViewLayout) bool {
	return oldLayout.Layout != newLayout.Layout ||
		oldLayout.GroupByFieldID != newLayout.GroupByFieldID ||
		oldLayout.DateFieldID != newLayout.DateFieldID ||
		oldLayout.EndDateFieldID != newLayout.EndDateFieldID ||
		!bytes.Equal(oldLayout.Filter, newLayout.Filter) ||
		!slices.Equal(oldLayout.Sort, newLayout.Sort)
}

func persistView(u *writeUnit, stored *model.WorkspaceTableView, view model.TableView, issues []model.ViewIssue) (bool, error) {
	slices.Sort(view.Hidden)
	nextLayout := view.LayoutState()
	layout, err := sqltype.EncodeJSON(nextLayout)
	if err != nil {
		return false, err
	}
	problems, err := sqltype.EncodeJSON(issues)
	if err != nil {
		return false, err
	}
	if stored.Name == view.Name && bytes.Equal(layout.Bytes(), stored.LayoutState.Bytes()) && bytes.Equal(problems.Bytes(), stored.Issues.Bytes()) {
		return false, nil
	}
	creating := stored.Revision == 0
	queryChanged := false
	if !creating {
		if oldLayout, decErr := stored.LayoutState.Decode[model.TableViewLayout](); decErr != nil || viewQuerySemanticsChanged(oldLayout, nextLayout) {
			queryChanged = true
		}
	}
	stored.Name, stored.LayoutState, stored.Issues = view.Name, layout, problems
	stored.Revision++
	if creating {
		stored.QueryRevision = 1
	} else {
		if stored.QueryRevision <= 0 {
			stored.QueryRevision = 1
		}
		if queryChanged {
			stored.QueryRevision++
		}
	}
	err = u.SaveTableView(*stored, creating)
	if database.Classify(err) == database.Unique {
		return false, model.WorkspaceFailure("key_conflict", "View name is already in use")
	}
	return true, err
}

func InitializeTable(tx *db.WorkspaceTx, d model.WorkspaceDefinition, initial jsontext.Value) (model.WorkspaceTableView, error) {
	var stored model.WorkspaceTableView
	if err := tx.CreateDefinition(d); err != nil {
		return stored, err
	}
	return initializeTableView(tx, d.NodeID, initial)
}

func initializeTableView(tx *db.WorkspaceTx, id base.WorkspaceNodeID, initial jsontext.Value) (model.WorkspaceTableView, error) {
	var stored model.WorkspaceTableView
	u := transactionTables(tx)
	t, err := u.load(id)
	if err != nil {
		return stored, err
	}
	view, err := initialTableView(u, t, initial)
	if err != nil {
		return stored, err
	}
	stored = model.WorkspaceTableView{ID: base.NewWorkspaceViewID(), TableID: id, IsDefault: true}
	if _, err = persistView(u, &stored, view, []model.ViewIssue{}); err != nil {
		return stored, err
	}
	if err = rebuildOrdered(tx, nil, t.Snapshot); err != nil {
		return stored, err
	}
	return stored, indexTableDescription(tx, t.Snapshot)
}

func initialTableView(u *writeUnit, t *writeTable, initial jsontext.Value) (model.TableView, error) {
	view := model.TableView{Name: "Table"}
	view.SetLayout(defaultLayout(t.Snapshot))
	if initial == nil {
		return view, nil
	}
	members, err := viewMembers(initial, true)
	if err != nil {
		return view, err
	}
	if members["requestID"] != nil {
		return view, invalid("Initial view belongs to the table creation request")
	}
	err = editLayout(u, t, &view, members)
	return view, err
}

func (s *Service) ReadView(ctx context.Context, target jsontext.Value, id base.WorkspaceViewID) (model.ViewRead, error) {
	var out model.ViewRead
	err := s.tableRead(ctx, target, func(u *writeUnit, t *writeTable) error {
		stored, err := u.TableView(t.ID(), id)
		if err != nil {
			return err
		}
		out, err = viewRead(u, t, stored)
		return err
	})
	return out, err
}

func viewSummaries(u *writeUnit, t *writeTable) ([]model.QView, error) {
	views, err := u.TableViews(t.ID())
	if err != nil {
		return nil, err
	}
	out := make([]model.QView, 0, len(views))
	for _, v := range views {
		read, err := viewRead(u, t, v)
		if err != nil {
			return nil, err
		}
		out = append(out, model.QView{ID: v.ID, Name: v.Name, IsDefault: v.IsDefault, ViewETag: v.ETag(), QueryRev: v.QueryTag(), Status: read.Status})
	}
	return out, nil
}

func (s *Service) ListViews(ctx context.Context, target jsontext.Value) ([]model.QView, error) {
	var out []model.QView
	err := s.tableRead(ctx, target, func(u *writeUnit, t *writeTable) error { var err error; out, err = viewSummaries(u, t); return err })
	return out, err
}

func (s *Service) CreateView(ctx context.Context, target, raw jsontext.Value, header string) (model.WorkspaceWriteResult, error) {
	return s.changeView(ctx, "createView", target, "", raw, header)
}
func (s *Service) UpdateView(ctx context.Context, target jsontext.Value, id base.WorkspaceViewID, raw jsontext.Value, header string) (model.WorkspaceWriteResult, error) {
	return s.changeView(ctx, "updateView", target, id, raw, header)
}
func (s *Service) DeleteView(ctx context.Context, target jsontext.Value, id base.WorkspaceViewID, tag, requestID string) (model.WorkspaceWriteResult, error) {
	raw, err := json.Marshal(map[string]string{"ifViewETag": tag})
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	return s.changeView(ctx, "deleteView", target, id, raw, requestID)
}

func (s *Service) changeView(ctx context.Context, op string, target jsontext.Value, id base.WorkspaceViewID, raw jsontext.Value, header string) (model.WorkspaceWriteResult, error) {
	var zero model.WorkspaceWriteResult
	actor, err := authorizeWrite(ctx)
	if err != nil {
		return zero, err
	}
	members, err := viewMembers(raw, op == "createView")
	if err != nil {
		return zero, err
	}
	var request string
	if v := members["requestID"]; v != nil {
		if err := decode(v, &request); err != nil {
			return zero, err
		}
		if request == "" {
			return zero, invalid("Expected a request ID")
		}
		delete(members, "requestID")
	}
	request, err = EffectiveRequestID(ctx, request, header)
	if err != nil {
		return zero, err
	}
	expiry, err := expiration(request)
	if err != nil {
		return zero, err
	}
	var autoTableID base.WorkspaceNodeID
	var autoCands []AutoIndexCandidate
	res, err := s.commitReceipt(ctx, model.WorkspaceReceipt{Principal: actor.Principal, RequestID: request, Operation: op, ExpiresAt: expiry}, func() (string, error) { return digest([]any{target, id, members}) }, []model.WorkspaceWriteItem{{Action: op, Status: "not_executed"}}, func(tx *db.WorkspaceTx, r *model.WorkspaceWriteResult) error {
		item := &r.Items[0]
		item.Status = "failed"
		tid, err := table.ResolveTableRef(target, tx, "/table")
		if err != nil {
			return err
		}
		if vs := model.ViewScopeFromContext(ctx); vs != nil {
			if !vs.CanReadTable(tid) {
				return model.BindingRequiredError(tid)
			}
			if !vs.CanWriteTable(tid) {
				return errors.ErrPermissionDenied.New("View slot scope does not permit table writes")
			}
		}
		u := transactionTables(tx)
		t, err := u.load(tid)
		if err != nil {
			return err
		}
		item.NodeID = tid
		var stored model.WorkspaceTableView
		var read model.ViewRead
		if op == "createView" || op == "duplicateView" {
			if members["name"] == nil {
				return invalid("Expected a view name")
			}
			stored = model.WorkspaceTableView{ID: base.NewWorkspaceViewID(), TableID: tid}
			read.View.SetLayout(defaultLayout(t.Snapshot))
			read.Issues = []model.ViewIssue{}
			if op == "duplicateView" {
				source, err := tx.TableView(tid, id)
				if err != nil {
					return err
				}
				original, err := viewRead(u, t, source)
				if err != nil {
					return err
				}
				if original.Status != "ready" {
					return model.WorkspaceFailure("view_needs_repair", "Repair the source view before duplicating it")
				}
				read.View.SetLayout(original.View.LayoutState())
			}
		} else {
			stored, err = tx.TableView(tid, id)
			if err != nil {
				return err
			}
			var guard string
			if decode(members["ifViewETag"], &guard) != nil || guard == "" {
				return invalid("Expected ifViewETag")
			}
			if guard != stored.ETag() {
				return &model.WorkspaceError{Code: "etag_conflict", CurrentETag: stored.ETag(), Message: "View has changed"}
			}
			read, err = viewRead(u, t, stored)
			if err != nil {
				return err
			}
		}
		item.ViewID = stored.ID
		if op == "deleteView" {
			views, err := tx.TableViews(tid)
			if err != nil {
				return err
			}
			if len(views) == 1 {
				return model.WorkspaceFailure("last_view", "Cannot delete the last table view")
			}
			if err = tx.DeleteTableView(stored); err != nil {
				return err
			}
			if stored.IsDefault {
				survivors := slices.DeleteFunc(views, func(v model.WorkspaceTableView) bool { return v.ID == id })
				next := slices.MinFunc(survivors, func(a, b model.WorkspaceTableView) int { return strings.Compare(string(a.ID), string(b.ID)) })
				next.IsDefault = true
				next.Revision++
				if err := tx.SaveTableView(next, false); err != nil {
					return err
				}
				item.DefaultViewID, item.DefaultViewETag = next.ID, next.ETag()
			}
		}
		if op != "deleteView" {
			if err = editLayout(u, t, &read.View, members); err != nil {
				return err
			}
			issues := slices.DeleteFunc(read.Issues, func(issue model.ViewIssue) bool {
				p := string(issue.FieldPath)
				if members["filter"] != nil && strings.HasPrefix(p, "/filter") {
					return true
				}
				if members["sort"] != nil && strings.HasPrefix(p, "/sort") {
					return true
				}
				if members["layout"] != nil {
					switch issue.FieldPath {
					case "/layout", "/groupByFieldID", "/dateFieldID", "/endDateFieldID", "/coverFieldID", "/calendarMode", "/ganttScale", "/ganttRowMode", "/pluginPackage", "/pluginPanelID":
						return true
					}
				}
				switch issue.FieldPath {
				case "/groupByFieldID":
					return members["groupByFieldID"] != nil
				case "/dateFieldID":
					return members["dateFieldID"] != nil
				case "/endDateFieldID":
					return members["endDateFieldID"] != nil
				case "/coverFieldID":
					return members["coverFieldID"] != nil
				case "/calendarMode":
					return members["calendarMode"] != nil
				case "/ganttScale":
					return members["ganttScale"] != nil
				case "/ganttRowMode":
					return members["ganttRowMode"] != nil
				case "/pluginPackage":
					return members["pluginPackage"] != nil
				case "/pluginPanelID":
					return members["pluginPanelID"] != nil
				}
				return false
			})
			changed, err := persistView(u, &stored, read.View, issues)
			if err != nil {
				return err
			}
			item.ViewETag = stored.ETag()
			autoTableID = tid
			autoCands = extractViewAutoIndexCandidates(read.View)
			if !changed {
				item.Status = "unchanged"
				return nil
			}
		}
		item.Status = "applied"
		return nil
	})
	if err == nil && res.Status == "committed" && autoTableID != "" && len(autoCands) > 0 {
		tid := autoTableID
		cands := slices.Clone(autoCands)
		db.RunAfterUnlock(ctx, func() {
			_ = s.ReconcileAutoIndexes(db.WithoutTx(context.WithoutCancel(ctx)), tid, cands)
		})
	}
	return res, err
}

func (s *Service) DuplicateView(ctx context.Context, target jsontext.Value, id base.WorkspaceViewID, name, requestID string) (model.WorkspaceWriteResult, error) {
	raw, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	return s.changeView(ctx, "duplicateView", target, id, raw, requestID)
}
