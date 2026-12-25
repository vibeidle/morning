package model

import (
	"encoding/json/jsontext"
	"strings"
	"testing"
)

func TestValidateDashboardSpec(t *testing.T) {
	t.Parallel()

	t.Run("valid spec with all widget types and defaults", func(t *testing.T) {
		raw := `{
			"version": 1,
			"description": "Quarterly revenue overview",
			"widgets": [
				{"id": "w-kpi", "type": "kpi", "title": "Total Deals", "tableID": "node_abc", "op": "count"},
				{"id": "w-bar", "type": "bar", "title": "By Stage", "span": 6, "height": "md", "tableID": "node_abc", "groupByFieldID": "fld_1", "fieldID": "fld_2", "op": "sum", "limit": 20},
				{"id": "w-line", "type": "line", "title": "Weekly Trend", "span": 12, "height": "lg", "tableID": "node_abc", "groupByFieldID": "fld_date", "dateTrunc": "quarter", "op": "countDistinct", "fieldID": "fld_3", "filter": {"op": "and", "args": [{"op": "eq", "field": "fld_1", "value": "Won"}]}},
				{"id": "w-table", "type": "table", "title": "Top Records", "span": 12, "height": "sm", "tableID": "node_abc", "viewID": "view_1", "limit": 50},
				{"id": "w-plugin", "type": "plugin", "title": "Custom Widget", "span": 4, "tableID": "node_abc", "pluginPackage": "acme-bi", "pluginPanelID": "kpi-panel", "pluginConfig": {"mode": "compact"}}
			]
		}`
		spec, _, err := CanonicalDashboardSpec(raw)
		if err != nil {
			t.Fatalf("expected valid spec, got error: %v", err)
		}
		if spec.Version != 1 || len(spec.Widgets) != 5 {
			t.Fatalf("unexpected spec: %+v", spec)
		}
		if spec.Widgets[0].Span != 6 {
			t.Fatalf("expected default span 6, got %d", spec.Widgets[0].Span)
		}
		fields := DashboardSearchFields("Q4 Report", raw)
		if fields["name"] != "Q4 Report" || fields["description"] != "Quarterly revenue overview" {
			t.Fatalf("unexpected search fields: %+v", fields)
		}
		if !strings.Contains(fields["widgets"], "Total Deals") || !strings.Contains(fields["widgets"], "Custom Widget") {
			t.Fatalf("expected widget titles in search fields, got: %+v", fields)
		}
	})

	t.Run("oversized payload rejected with limit_exceeded", func(t *testing.T) {
		big := `{"version":1,"description":"` + strings.Repeat("a", MaxDashboardSpecBytes) + `","widgets":[]}`
		_, _, err := CanonicalDashboardSpec(big)
		we, ok := err.(*WorkspaceError)
		if !ok || we.Code != "limit_exceeded" {
			t.Fatalf("expected limit_exceeded WorkspaceError, got %T %v", err, err)
		}
	})

	badCases := []struct {
		name string
		raw  string
		code string
	}{
		{"invalid json", `{not json`, "invalid_field"},
		{"unknown member", `{"version":1,"widgets":[],"extra":true}`, "invalid_field"},
		{"wrong version", `{"version":2,"widgets":[]}`, "invalid_field"},
		{"description too long", `{"version":1,"description":"` + strings.Repeat("x", 2049) + `","widgets":[]}`, "invalid_field"},
		{"duplicate widget id", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A"},{"id":"w1","type":"kpi","title":"B"}]}`, "invalid_field"},
		{"empty widget id", `{"version":1,"widgets":[{"id":"","type":"kpi","title":"A"}]}`, "invalid_field"},
		{"invalid widget type", `{"version":1,"widgets":[{"id":"w1","type":"pie","title":"A"}]}`, "invalid_field"},
		{"invalid span", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","span":13}]}`, "invalid_field"},
		{"negative span", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","span":-1}]}`, "invalid_field"},
		{"invalid height", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","height":"xl"}]}`, "invalid_field"},
		{"invalid dateTrunc", `{"version":1,"widgets":[{"id":"w1","type":"line","title":"A","dateTrunc":"hour"}]}`, "invalid_field"},
		{"invalid op", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","op":"median"}]}`, "invalid_field"},
		{"limit too high", `{"version":1,"widgets":[{"id":"w1","type":"table","title":"A","limit":201}]}`, "invalid_field"},
		{"negative limit", `{"version":1,"widgets":[{"id":"w1","type":"table","title":"A","limit":-5}]}`, "invalid_field"},
		{"filter not object", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":[1,2]}]}`, "invalid_field"},
		{"filter empty object", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{}}]}`, "invalid_field"},
		{"filter all false", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"all":false}}]}`, "invalid_field"},
		{"filter all array", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"all":[]}}]}`, "invalid_field"},
		{"filter unknown operator", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"op":"regex","field":"f1","value":"x"}}]}`, "invalid_field"},
		{"filter missing value", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"op":"eq","field":"f1"}}]}`, "invalid_field"},
		{"filter extra property", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"op":"eq","field":"f1","value":"a","extra":1}}]}`, "invalid_field"},
		{"filter empty boolean args", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"op":"and","args":[]}}]}`, "invalid_field"},
		{"filter not two args", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"op":"not","args":[{"op":"exists","field":"f1"},{"op":"exists","field":"f2"}]}}]}`, "invalid_field"},
		{"filter nested invalid child", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"op":"and","args":[{}]}}]}`, "invalid_field"},
		{"filter missing field", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":{"op":"exists"}}]}`, "invalid_field"},
		{"plugin missing package", `{"version":1,"widgets":[{"id":"w1","type":"plugin","title":"P","pluginPanelID":"p1"}]}`, "invalid_field"},
		{"plugin bad package", `{"version":1,"widgets":[{"id":"w1","type":"plugin","title":"P","pluginPackage":"BAD PKG","pluginPanelID":"p1"}]}`, "invalid_field"},
		{"plugin bad panel id", `{"version":1,"widgets":[{"id":"w1","type":"plugin","title":"P","pluginPackage":"acme","pluginPanelID":"BAD/ID"}]}`, "invalid_field"},
		{"plugin config not object", `{"version":1,"widgets":[{"id":"w1","type":"plugin","title":"P","pluginPackage":"acme","pluginPanelID":"p1","pluginConfig":[1]}]}`, "invalid_field"},
		{"non-plugin with pluginPackage", `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"K","pluginPackage":"acme"}]}`, "invalid_field"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := CanonicalDashboardSpec(tc.raw)
			we, ok := err.(*WorkspaceError)
			if !ok || we.Code != tc.code {
				t.Fatalf("case %q: expected %s, got %T %v", tc.name, tc.code, err, err)
			}
		})
	}

	t.Run("more than 50 widgets rejected", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString(`{"version":1,"widgets":[`)
		for i := range 51 {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`{"id":"w`)
			sb.WriteString(strings.Repeat("0", 2-len(string(rune('0'+i/10)))))
			sb.WriteByte(byte('0' + i/10))
			sb.WriteByte(byte('0' + i%10))
			sb.WriteString(`","type":"kpi","title":"W"}`)
		}
		sb.WriteString(`]}`)
		_, _, err := CanonicalDashboardSpec(sb.String())
		we, ok := err.(*WorkspaceError)
		if !ok || we.Code != "limit_exceeded" {
			t.Fatalf("expected limit_exceeded for 51 widgets, got %T %v", err, err)
		}
	})

	t.Run("canonical JSON deterministic", func(t *testing.T) {
		raw := `{"widgets":[{"title":"A","type":"kpi","id":"w1","filter":{"value":"Won","field":"fld_1","op":"eq"}}],"version":1}`
		spec, canonical, err := CanonicalDashboardSpec(raw)
		if err != nil {
			t.Fatal(err)
		}
		if spec.Widgets[0].Span != 6 {
			t.Fatalf("expected span 6, got %d", spec.Widgets[0].Span)
		}
		if !jsontext.Value(canonical).IsValid() {
			t.Fatalf("expected valid canonical JSON: %s", canonical)
		}
	})

	t.Run("valid filter shapes accepted", func(t *testing.T) {
		validFilters := []string{
			`{"all":true}`,
			`{"op":"exists","field":"fld_1"}`,
			`{"op":"in","field":"fld_1","values":["a","b"]}`,
			`{"op":"range","field":"fld_date","start":"2026-01-01","end":"2026-04-01"}`,
			`{"op":"not","args":[{"op":"isEmpty","field":"fld_1"}]}`,
			`{"op":"or","args":[{"op":"gte","field":"fld_n","value":10},{"op":"text.search","field":"fld_t","value":"acme"}]}`,
		}
		for _, flt := range validFilters {
			raw := `{"version":1,"widgets":[{"id":"w1","type":"kpi","title":"A","filter":` + flt + `}]}`
			if _, _, err := CanonicalDashboardSpec(raw); err != nil {
				t.Fatalf("expected valid filter %s to pass, got %v", flt, err)
			}
		}
	})
}
