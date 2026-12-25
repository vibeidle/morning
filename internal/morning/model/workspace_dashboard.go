package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/id"
)

const (
	// MaxDashboardSpecBytes bounds raw and canonical UTF-8 JSON stored in workspace_nodes.content for kind='dashboard'.
	MaxDashboardSpecBytes = 256 << 10
	// MaxDashboardWidgets bounds the number of widgets per dashboard page.
	MaxDashboardWidgets = 50
	// MaxDashboardDescriptionRunes bounds dashboard description text length.
	MaxDashboardDescriptionRunes = 2048
	// MaxDashboardWidgetTitleRunes bounds individual widget title length.
	MaxDashboardWidgetTitleRunes = 200
)

var (
	dashboardPanelIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	dashboardWidgetTypes    = []string{"kpi", "bar", "line", "table", "plugin"}
	dashboardWidgetHeights  = []string{"", "sm", "md", "lg"}
	dashboardDateTruncs     = []string{"", "day", "week", "month", "quarter", "year"}
	dashboardWidgetOps      = []string{"", "count", "countDistinct", "sum", "avg", "min", "max"}
	tableFilterUnaryOps     = []string{"exists", "isMissing", "isNull", "isEmpty", "isNotEmpty"}
	tableFilterListOps      = []string{"in", "hasAny", "hasAll"}
	tableFilterValueOps     = []string{"eq", "is", "isNot", "lt", "lte", "gt", "gte", "prefix", "contains", "text.search"}
)

const (
	maxTableFilterNodes    = 100
	maxTableFilterDepth    = 16
	maxTableFilterOperands = 100
)

type tableFilterShapeAST struct {
	All    *bool            `json:"all,omitempty"`
	Op     string           `json:"op,omitempty"`
	Field  string           `json:"field,omitempty"`
	Args   []jsontext.Value `json:"args,omitempty"`
	Value  jsontext.Value   `json:"value,omitzero"`
	Values []jsontext.Value `json:"values,omitempty"`
	Start  jsontext.Value   `json:"start,omitzero"`
	End    jsontext.Value   `json:"end,omitzero"`
}

// ValidateTableFilterShape syntactically validates a table filter AST matching the closed TableFilterInput grammar.
func ValidateTableFilterShape(raw jsontext.Value) error {
	nodes := 0
	var walk func(jsontext.Value, int) error
	walk = func(node jsontext.Value, depth int) error {
		nodes++
		if nodes > maxTableFilterNodes {
			return WorkspaceLimit("filter", "nodes", nodes, maxTableFilterNodes)
		}
		if depth > maxTableFilterDepth {
			return WorkspaceLimit("filter", "depth", depth, maxTableFilterDepth)
		}
		if len(node) == 0 || node.Kind() != '{' {
			return WorkspaceFailure("invalid_field", "Widget filter must be a JSON object")
		}
		var keys map[string]jsontext.Value
		if err := json.Unmarshal(node, &keys); err != nil {
			return WorkspaceFailure("invalid_field", "Widget filter must be a valid JSON object")
		}
		var ast tableFilterShapeAST
		if err := json.Unmarshal(node, &ast, json.RejectUnknownMembers(true)); err != nil {
			return WorkspaceFailure("invalid_field", "Widget filter contains unsupported properties")
		}
		if ast.All != nil {
			if !*ast.All || len(keys) != 1 {
				return WorkspaceFailure("invalid_field", "Widget filter with all must be {\"all\":true}")
			}
			return nil
		}
		if ast.Op == "and" || ast.Op == "or" || ast.Op == "not" {
			if len(keys) != 2 || keys["op"] == nil || keys["args"] == nil {
				return WorkspaceFailure("invalid_field", "Boolean widget filter requires only op and args")
			}
			if len(ast.Args) == 0 || (ast.Op == "not" && len(ast.Args) != 1) {
				return WorkspaceFailure("invalid_field", "Invalid Boolean widget filter arguments")
			}
			for _, child := range ast.Args {
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		if strings.TrimSpace(ast.Field) == "" {
			return WorkspaceFailure("invalid_field", "Widget filter predicate requires a non-empty field")
		}
		switch {
		case slices.Contains(tableFilterUnaryOps, ast.Op):
			if len(keys) != 2 || keys["op"] == nil || keys["field"] == nil {
				return WorkspaceFailure("invalid_field", "Unary widget filter requires only op and field")
			}
			return nil
		case slices.Contains(tableFilterListOps, ast.Op):
			if len(keys) != 3 || keys["op"] == nil || keys["field"] == nil || keys["values"] == nil {
				return WorkspaceFailure("invalid_field", "List widget filter requires only op, field, and values")
			}
			if len(ast.Values) > maxTableFilterOperands {
				return WorkspaceLimit("filter", "operands", len(ast.Values), maxTableFilterOperands)
			}
			return nil
		case ast.Op == "range":
			if len(keys) != 4 || keys["op"] == nil || keys["field"] == nil || keys["start"] == nil || keys["end"] == nil {
				return WorkspaceFailure("invalid_field", "Range widget filter requires only op, field, start, and end")
			}
			return nil
		case slices.Contains(tableFilterValueOps, ast.Op):
			if len(keys) != 3 || keys["op"] == nil || keys["field"] == nil || keys["value"] == nil {
				return WorkspaceFailure("invalid_field", "Value widget filter requires only op, field, and value")
			}
			return nil
		default:
			return WorkspaceFailure("invalid_field", "Unsupported widget filter operator: "+ast.Op)
		}
	}
	return walk(raw, 1)
}

// DashboardSpec is the structured JSON specification stored in workspace_nodes.content for kind='dashboard'.
// All table, view, and field references are soft references and never write to workspace_relations.
type DashboardSpec struct {
	Version     int               `json:"version"`
	Description string            `json:"description,omitempty"`
	Widgets     []DashboardWidget `json:"widgets"`
}

// DashboardWidget describes one independent card rendered on a dashboard page.
type DashboardWidget struct {
	ID             string         `json:"id"`
	Type           string         `json:"type"`
	Title          string         `json:"title"`
	Span           int            `json:"span,omitempty"`
	Height         string         `json:"height,omitempty"`
	TableID        string         `json:"tableID,omitempty"`
	ViewID         string         `json:"viewID,omitempty"`
	FieldID        string         `json:"fieldID,omitempty"`
	GroupByFieldID string         `json:"groupByFieldID,omitempty"`
	DateTrunc      string         `json:"dateTrunc,omitempty"`
	Op             string         `json:"op,omitempty"`
	Filter         jsontext.Value `json:"filter,omitzero"`
	Limit          int            `json:"limit,omitzero"`
	PluginPackage  string         `json:"pluginPackage,omitempty"`
	PluginPanelID  string         `json:"pluginPanelID,omitempty"`
	PluginConfig   jsontext.Value `json:"pluginConfig,omitzero"`
}

// CanonicalDashboardSpec validates a DashboardSpec JSON string and returns both the normalized struct and deterministic JSON.
func CanonicalDashboardSpec(raw string) (DashboardSpec, string, error) {
	var spec DashboardSpec
	if !utf8.ValidString(raw) {
		return spec, "", WorkspaceFailure("invalid_field", "Dashboard content must be valid UTF-8")
	}
	if len(raw) > MaxDashboardSpecBytes {
		return spec, "", WorkspaceLimit("dashboard", "bytes", len(raw), MaxDashboardSpecBytes)
	}
	if err := json.Unmarshal([]byte(raw), &spec, json.RejectUnknownMembers(true)); err != nil {
		return spec, "", WorkspaceFailure("invalid_field", "Dashboard content must be a valid DashboardSpec JSON object")
	}
	if spec.Version != 1 {
		return spec, "", WorkspaceFailure("invalid_field", "Dashboard version must be 1")
	}
	if utf8.RuneCountInString(spec.Description) > MaxDashboardDescriptionRunes {
		return spec, "", WorkspaceFailure("invalid_field", "Dashboard description exceeds maximum length")
	}
	if spec.Widgets == nil {
		spec.Widgets = []DashboardWidget{}
	}
	if len(spec.Widgets) > MaxDashboardWidgets {
		return spec, "", WorkspaceLimit("dashboard", "widgets", len(spec.Widgets), MaxDashboardWidgets)
	}
	seenIDs := make(map[string]struct{}, len(spec.Widgets))
	for i := range spec.Widgets {
		w := &spec.Widgets[i]
		w.ID = strings.TrimSpace(w.ID)
		if w.ID == "" || len(w.ID) > 128 {
			return spec, "", WorkspaceFailure("invalid_field", "Widget id must be a nonempty string up to 128 bytes")
		}
		if _, dup := seenIDs[w.ID]; dup {
			return spec, "", WorkspaceFailure("invalid_field", "Duplicate widget id: "+w.ID)
		}
		seenIDs[w.ID] = struct{}{}
		if !slices.Contains(dashboardWidgetTypes, w.Type) {
			return spec, "", WorkspaceFailure("invalid_field", "Unsupported widget type: "+w.Type)
		}
		if utf8.RuneCountInString(w.Title) > MaxDashboardWidgetTitleRunes {
			return spec, "", WorkspaceFailure("invalid_field", "Widget title exceeds maximum length")
		}
		if w.Span == 0 {
			w.Span = 6
		}
		if w.Span < 1 || w.Span > 12 {
			return spec, "", WorkspaceFailure("invalid_field", "Widget span must be between 1 and 12")
		}
		if !slices.Contains(dashboardWidgetHeights, w.Height) {
			return spec, "", WorkspaceFailure("invalid_field", "Unsupported widget height: "+w.Height)
		}
		if !slices.Contains(dashboardDateTruncs, w.DateTrunc) {
			return spec, "", WorkspaceFailure("invalid_field", "Unsupported widget dateTrunc: "+w.DateTrunc)
		}
		if !slices.Contains(dashboardWidgetOps, w.Op) {
			return spec, "", WorkspaceFailure("invalid_field", "Unsupported widget op: "+w.Op)
		}
		if w.Limit < 0 || w.Limit > 200 {
			return spec, "", WorkspaceFailure("invalid_field", "Widget limit must be between 1 and 200")
		}
		if len(w.Filter) > 0 {
			if w.Filter.Kind() == 'n' {
				w.Filter = nil
			} else if err := ValidateTableFilterShape(w.Filter); err != nil {
				return spec, "", err
			}
		}
		if w.Type == "plugin" {
			if !id.ValidPackageName(w.PluginPackage) {
				return spec, "", WorkspaceFailure("invalid_field", "Plugin widget requires a valid pluginPackage")
			}
			if !dashboardPanelIDPattern.MatchString(w.PluginPanelID) {
				return spec, "", WorkspaceFailure("invalid_field", "Plugin widget requires a valid pluginPanelID")
			}
			if len(w.PluginConfig) > 0 {
				if w.PluginConfig.Kind() == 'n' {
					w.PluginConfig = nil
				} else if w.PluginConfig.Kind() != '{' {
					return spec, "", WorkspaceFailure("invalid_field", "Plugin widget pluginConfig must be a JSON object")
				}
			}
		} else {
			if w.PluginPackage != "" || w.PluginPanelID != "" {
				return spec, "", WorkspaceFailure("invalid_field", "Only plugin widgets accept pluginPackage or pluginPanelID")
			}
			if len(w.PluginConfig) > 0 {
				if w.PluginConfig.Kind() == 'n' {
					w.PluginConfig = nil
				} else {
					return spec, "", WorkspaceFailure("invalid_field", "Only plugin widgets accept pluginConfig")
				}
			}
		}
	}
	encoded, err := json.Marshal(spec, json.Deterministic(true))
	if err != nil {
		return spec, "", WorkspaceFailure("invalid_field", "Cannot encode DashboardSpec JSON")
	}
	if len(encoded) > MaxDashboardSpecBytes {
		return spec, "", WorkspaceLimit("dashboard", "bytes", len(encoded), MaxDashboardSpecBytes)
	}
	return spec, string(encoded), nil
}

// DashboardSearchFields extracts searchable plain text fields (name, description, widget titles) from a dashboard node.
func DashboardSearchFields(name, raw string) map[string]string {
	fields := map[string]string{"name": name}
	var spec DashboardSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		return fields
	}
	if desc := strings.TrimSpace(spec.Description); desc != "" {
		fields["description"] = desc
	}
	titles := make([]string, 0, len(spec.Widgets))
	for _, w := range spec.Widgets {
		if title := strings.TrimSpace(w.Title); title != "" {
			titles = append(titles, title)
		}
	}
	if len(titles) > 0 {
		fields["widgets"] = strings.Join(titles, "\n")
	}
	return fields
}
