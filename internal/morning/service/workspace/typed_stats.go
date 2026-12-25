package workspace

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type tableMeasure struct {
	Name  string `json:"name"`
	Op    string `json:"op"`
	Field string `json:"field,omitzero"`
}

type compiledMeasure struct {
	spec         tableMeasure
	sqlExpr      string
	innerExpr    string
	dedupSQLExpr string
	resultKind   string // "number", "string", "date", "time"
	rf           resolvedField
}

type statsGroupSpec struct {
	Field     string `json:"field"`
	DateTrunc string `json:"dateTrunc,omitempty"`
	Timezone  string `json:"timezone,omitempty"`
}

type compiledGroup struct {
	spec         statsGroupSpec
	rf           resolvedField
	outputKey    string
	isDateTrunc  bool
	isMultiValue bool
	stateExpr    string
	valExpr      string
	valArgs      []any
	valKind      string // "string", "bool", "rank", "number", "time"
	selectIdx    int    // index of value column (or state column if scalar)
	stateIdx     int    // >= 0 if state column is selected
}

type statsOrderInput struct {
	Field  string `json:"field"`
	Source string `json:"source,omitempty"` // "" | "group" | "aggregation"
	Desc   bool   `json:"desc,omitzero"`
}

type havingAST struct {
	Op    string           `json:"op"`
	Field string           `json:"field,omitempty"`
	Args  []jsontext.Value `json:"args,omitempty"`
	Value jsontext.Value   `json:"value,omitzero"`
}

func statsNumber(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	text := fmt.Sprint(value)
	if b, ok := value.([]byte); ok {
		text = string(b)
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) == n && math.Abs(n) > 9007199254740991 {
		return nil, model.WorkspaceFailure("out_of_range", "Aggregate exceeds the finite safe numeric range")
	}
	return n, nil
}

func formatMeasureValue(cm compiledMeasure, raw any) (any, error) {
	if raw == nil {
		return nil, nil
	}
	if b, ok := raw.([]byte); ok {
		raw = string(b)
	}
	switch cm.resultKind {
	case "number":
		return statsNumber(raw)
	case "string":
		return fmt.Sprint(raw), nil
	case "date":
		s := fmt.Sprint(raw)
		if cm.rf.field.Config.WithTime {
			enc, err := json.Marshal(s)
			if err != nil {
				return nil, err
			}
			pub, err := cm.rf.table.PublicCell(string(cm.rf.field.ID), enc)
			if err != nil {
				return nil, err
			}
			var out string
			if err := json.Unmarshal(pub, &out); err != nil {
				return nil, err
			}
			return out, nil
		}
		return s, nil
	case "time":
		stamp, ok := raw.(time.Time)
		if !ok {
			parsed, parsedOK := parseLooseTimestamp(fmt.Sprint(raw))
			if !parsedOK {
				return nil, invalid("Invalid aggregate timestamp")
			}
			stamp = parsed
		}
		return base.LocalTime(stamp), nil
	default:
		return raw, nil
	}
}

func groupValue(t *writeTable, o pageOrder, v any) (jsontext.Value, jsontext.Value, error) {
	if v == nil {
		return jsontext.Value("null"), nil, nil
	}
	if raw, ok := v.([]byte); ok {
		v = string(raw)
	}
	var canonical any = v
	switch o.kind {
	case "bool":
		checked := v == true || fmt.Sprint(v) == "1"
		v, canonical = checked, checked
	case "rank":
		rank, err := strconv.Atoi(fmt.Sprint(v))
		if err != nil || rank < 0 || rank >= len(o.field.Config.Options) {
			return nil, nil, invalid("Invalid stored option order")
		}
		v, canonical = rank, o.field.Config.Options[rank].ID
	case "number":
		n, err := statsNumber(v)
		if err != nil {
			return nil, nil, err
		}
		v, canonical = n, n
	case "time":
		stamp, ok := v.(time.Time)
		if !ok {
			parsed, parsedOK := parseLooseTimestamp(fmt.Sprint(v))
			if !parsedOK {
				return nil, nil, invalid("Invalid group timestamp")
			}
			stamp = parsed
		}
		v, canonical = stamp.UTC(), base.LocalTime(stamp)
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	public, err := json.Marshal(canonical)
	if err == nil && o.field != nil && o.field.Kind == "date" {
		public, err = t.PublicCell(string(o.field.ID), public)
	}
	return encoded, public, err
}

func compileHaving(raw jsontext.Value, byName map[string]compiledMeasure) (string, []any, error) {
	nodes := 0
	var compile func(jsontext.Value, int) (string, []any, error)
	compile = func(raw jsontext.Value, depth int) (string, []any, error) {
		nodes++
		if nodes > 100 {
			return "", nil, model.WorkspaceLimit("having", "nodes", nodes, 100)
		}
		if depth > 16 {
			return "", nil, model.WorkspaceLimit("having", "depth", depth, 16)
		}
		var ast havingAST
		if err := decode(raw, &ast); err != nil {
			return "", nil, err
		}
		if ast.Op == "and" || ast.Op == "or" || ast.Op == "not" {
			if _, err := closedObject(raw, "op args", ""); err != nil {
				return "", nil, err
			}
			if len(ast.Args) == 0 || (ast.Op == "not" && len(ast.Args) != 1) {
				return "", nil, invalid("Invalid Boolean having arguments")
			}
			parts := make([]string, 0, len(ast.Args))
			args := []any{}
			for _, child := range ast.Args {
				s, a, err := compile(child, depth+1)
				if err != nil {
					return "", nil, err
				}
				parts = append(parts, "("+s+")")
				args = append(args, a...)
			}
			if ast.Op == "not" {
				return "NOT " + parts[0], args, nil
			}
			return strings.Join(parts, " "+strings.ToUpper(ast.Op)+" "), args, nil
		}
		if _, err := closedObject(raw, "field op value", ""); err != nil {
			return "", nil, err
		}
		sqlOp, ok := map[string]string{
			"eq":  "=",
			"ne":  "<>",
			"gt":  ">",
			"gte": ">=",
			"lt":  "<",
			"lte": "<=",
		}[ast.Op]
		if !ok {
			return "", nil, invalid("having op must be eq, ne, gt, gte, lt, lte, and, or, or not")
		}
		cm, ok := byName[ast.Field]
		if !ok {
			return "", nil, invalid("having field must match a declared aggregate name")
		}
		if ast.Value.Kind() == 'n' {
			return "", nil, invalid("having operand must not be null")
		}
		var param any
		switch cm.resultKind {
		case "number":
			var n float64
			if ast.Value.Kind() != '0' || json.Unmarshal(ast.Value, &n) != nil || math.IsNaN(n) || math.IsInf(n, 0) {
				return "", nil, invalid("having numeric aggregate requires a finite number value")
			}
			param = n
		case "date":
			var s string
			if ast.Value.Kind() != '"' || json.Unmarshal(ast.Value, &s) != nil {
				return "", nil, invalid("having date aggregate requires a string value")
			}
			if cm.rf.field.Config.WithTime {
				stamp, err := time.Parse(time.RFC3339Nano, s)
				if err != nil {
					return "", nil, invalid("having timed date aggregate requires an RFC3339 timestamp")
				}
				param = stamp.UTC().Format("2006-01-02T15:04:05.000000000Z")
			} else {
				if _, err := time.Parse(time.DateOnly, s); err != nil {
					return "", nil, invalid("having date aggregate requires a YYYY-MM-DD value")
				}
				param = s
			}
		case "time":
			var s string
			if ast.Value.Kind() != '"' || json.Unmarshal(ast.Value, &s) != nil {
				return "", nil, invalid("having timestamp aggregate requires an RFC3339 string value")
			}
			stamp, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				return "", nil, invalid("having timestamp aggregate requires an RFC3339 timestamp")
			}
			param = sqltype.NormalizeTime(stamp)
		default:
			var s string
			if ast.Value.Kind() != '"' || json.Unmarshal(ast.Value, &s) != nil {
				return "", nil, invalid("having string/date aggregate requires a string value")
			}
			param = s
		}
		return "(" + cm.sqlExpr + " " + sqlOp + " ?)", []any{param}, nil
	}
	return compile(raw, 1)
}

func (s *Service) Stats(ctx context.Context, target, raw jsontext.Value) (model.StatsPage, error) {
	var out model.StatsPage
	principal, err := authorizeRead(ctx)
	if err != nil {
		return out, err
	}
	obj, err := closedObject(raw, "aggregate", "groupBy filter joins having orderBy after before limit offset")
	if err != nil {
		return out, err
	}
	if err = validPageMembers(obj); err != nil {
		return out, err
	}
	var req struct {
		readPage
		readScope
		Aggregate []jsontext.Value `json:"aggregate"`
		GroupBy   []jsontext.Value `json:"groupBy"`
		Joins     []jsontext.Value `json:"joins"`
		Having    jsontext.Value   `json:"having"`
		OrderBy   []jsontext.Value `json:"orderBy"`
		Offset    *int             `json:"offset"`
	}
	if err = decode(raw, &req); err != nil {
		return out, err
	}
	if err = checkCount("stats", "aggregate", len(req.Aggregate), 16); err != nil {
		return out, err
	}
	if req.Offset != nil {
		if *req.Offset < 0 {
			return out, invalid("Expected non-negative offset")
		}
		if req.After != "" || req.Before != "" {
			return out, invalid("offset is mutually exclusive with after and before")
		}
	}
	err = s.tableRead(ctx, target, func(u *writeUnit, t *writeTable) error {
		cursor, err := req.cursor(t)
		if err != nil {
			return err
		}
		out.Kind = "aggregate"
		scope, err := parseJoins(u, t, req.Joins)
		if err != nil {
			return err
		}
		if len(req.GroupBy) > 8 {
			return model.WorkspaceLimit("stats", "groupBy", len(req.GroupBy), 8)
		}

		where, whereArgs, bound, err := readWhereScoped(u, scope, req.readScope, nil, principal)
		if err != nil {
			return err
		}
		baseJoinsSQL := scope.joinSQL()

		groups := make([]compiledGroup, 0, len(req.GroupBy))
		seenGroup := map[string]bool{}
		extraJoinParts := []string{}
		hasSpecialGroup := len(scope.joins) > 0
		multiExpandIdx := 0

		for i, rawG := range req.GroupBy {
			at := "/groupBy/" + pointerIndex(i)
			var gs statsGroupSpec
			if rawG.Kind() == '"' {
				if err := decode(rawG, &gs.Field); err != nil {
					return err
				}
			} else if rawG.Kind() == '{' {
				if _, err := closedObject(rawG, "field", "dateTrunc timezone"); err != nil {
					return err
				}
				if err := decode(rawG, &gs); err != nil {
					return err
				}
			} else {
				return invalid("Expected groupBy item to be a field name or object")
			}
			rf, err := scope.resolveField(gs.Field, at)
			if err != nil {
				return err
			}
			if err := checkChannelFieldGuard(principal, rf, "Grouping"); err != nil {
				return err
			}
			if gs.DateTrunc == "" && gs.Timezone != "" {
				return invalid("timezone requires dateTrunc")
			}
			dedupKey := rf.canonicalRef + "|" + gs.DateTrunc + "|" + gs.Timezone
			if seenGroup[dedupKey] {
				return invalid("Duplicate groupBy specification")
			}
			seenGroup[dedupKey] = true

			cg := compiledGroup{
				spec:      statsGroupSpec{Field: rf.canonicalRef, DateTrunc: gs.DateTrunc, Timezone: gs.Timezone},
				rf:        rf,
				outputKey: rf.canonicalRef,
				stateIdx:  -1,
			}

			switch {
			case gs.DateTrunc != "":
				hasSpecialGroup = true
				cg.isDateTrunc = true
				expr, args, err := compileDateTrunc(u, baseJoinsSQL, where, whereArgs, rf, gs.DateTrunc, gs.Timezone)
				if err != nil {
					return err
				}
				cg.valExpr = expr
				cg.valArgs = args
				cg.valKind = "string"
			case rf.field.MembershipIndex:
				hasSpecialGroup = true
				cg.isMultiValue = true
				expandAlias := fmt.Sprintf("m%d", multiExpandIdx)
				multiExpandIdx++
				jSQL, vExpr := u.SQL().MultiValueExpandJoin(rf.sqlAlias, rf.field, expandAlias)
				extraJoinParts = append(extraJoinParts, jSQL)
				cg.valExpr = vExpr
				cg.valKind = "string"
			default:
				if !rf.field.Sortable {
					return invalid("Grouping requires sortable, dateTrunc, or multi-value fields")
				}
				col := u.SQL().FieldColumnAt(rf.sqlAlias, rf.field)
				cg.stateExpr = col.State
				cg.valExpr = col.Ordered
				cg.valKind = "string"
				switch rf.field.Kind {
				case "checkbox":
					cg.valKind = "bool"
				case "number":
					cg.valKind = "number"
				case "select":
					cg.valKind = "rank"
				case "updatedAt", "createdAt":
					cg.valKind = "time"
				}
			}
			groups = append(groups, cg)
		}

		allJoinsSQL := baseJoinsSQL
		if len(extraJoinParts) > 0 {
			if allJoinsSQL != "" {
				allJoinsSQL += " " + strings.Join(extraJoinParts, " ")
			} else {
				allJoinsSQL = strings.Join(extraJoinParts, " ")
			}
		}

		selects := []string{}
		selectArgs := []any{}
		groupExprs := []string{}
		groupArgs := []any{}
		legacyOrders := []pageOrder{}
		gColIdx := 0

		for i := range groups {
			cg := &groups[i]
			if !cg.isDateTrunc && !cg.isMultiValue {
				cg.stateIdx = gColIdx
				selects = append(selects, fmt.Sprintf("%s AS g%d", cg.stateExpr, gColIdx))
				groupExprs = append(groupExprs, cg.stateExpr)
				fCopy := cg.rf.field
				legacyOrders = append(legacyOrders, pageOrder{expr: cg.stateExpr, kind: "state", field: &fCopy})
				gColIdx++
			}
			cg.selectIdx = gColIdx
			selects = append(selects, fmt.Sprintf("%s AS g%d", cg.valExpr, gColIdx))
			selectArgs = append(selectArgs, cg.valArgs...)
			if cg.isDateTrunc || len(cg.valArgs) > 0 {
				groupExprs = append(groupExprs, fmt.Sprintf("g%d", gColIdx))
			} else {
				groupExprs = append(groupExprs, cg.valExpr)
			}
			if !cg.isDateTrunc && !cg.isMultiValue {
				fCopy := cg.rf.field
				legacyOrders = append(legacyOrders, pageOrder{expr: cg.valExpr, kind: cg.valKind, field: &fCopy})
			}
			gColIdx++
		}

		wsql := u.SQL()
		measures := make([]compiledMeasure, len(req.Aggregate))
		measureByName := make(map[string]compiledMeasure, len(req.Aggregate))
		measureIndexByName := make(map[string]int, len(req.Aggregate))
		canonicalMeasures := make([]tableMeasure, len(req.Aggregate))

		for i, v := range req.Aggregate {
			var m tableMeasure
			if err := decode(v, &m); err != nil {
				return err
			}
			if m.Name == "" || measureByName[m.Name].spec.Name != "" || m.Name == "group" {
				return invalid("Expected a unique aggregate name other than group")
			}
			var cm compiledMeasure
			cm.spec = m
			cm.resultKind = "number"
			keys := "name op"
			optKeys := ""

			mAlias := fmt.Sprintf("__m%d", i)
			grainFor := func(alias string) string {
				if alias == "" || alias == "r" {
					return "__rn_main"
				}
				return "__rn_" + alias
			}
			switch m.Op {
			case "count":
				optKeys = "field"
				if m.Field == "" {
					cm.sqlExpr = "COUNT(*)"
					cm.dedupSQLExpr = "COUNT(CASE WHEN __rn_main=1 THEN 1 END)"
				} else {
					rf, err := scope.resolveField(m.Field, "/aggregate/"+pointerIndex(i)+"/field")
					if err != nil {
						return err
					}
					if err := checkChannelFieldGuard(principal, rf, "Aggregating"); err != nil {
						return err
					}
					col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
					cm.rf = rf
					cm.spec.Field = rf.canonicalRef
					cm.sqlExpr = "COUNT(CASE WHEN " + col.State + "=2 THEN 1 END)"
					cm.innerExpr = "CASE WHEN " + col.State + "=2 THEN 1 END"
					cm.dedupSQLExpr = "COUNT(CASE WHEN " + grainFor(rf.sqlAlias) + "=1 THEN " + mAlias + " END)"
				}
			case "sum", "avg":
				keys += " field"
				rf, err := scope.resolveField(m.Field, "/aggregate/"+pointerIndex(i)+"/field")
				if err != nil {
					return err
				}
				if rf.field.Kind != "number" {
					return invalid("Numeric aggregates require a number field")
				}
				col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
				cm.rf = rf
				cm.spec.Field = rf.canonicalRef
				castExpr := wsql.FloatCast(col.Value)
				cm.sqlExpr = strings.ToUpper(m.Op) + "(" + castExpr + ")"
				cm.innerExpr = castExpr
				cm.dedupSQLExpr = strings.ToUpper(m.Op) + "(CASE WHEN " + grainFor(rf.sqlAlias) + "=1 THEN " + mAlias + " END)"
			case "min", "max":
				keys += " field"
				rf, err := scope.resolveField(m.Field, "/aggregate/"+pointerIndex(i)+"/field")
				if err != nil {
					return err
				}
				if err := checkChannelFieldGuard(principal, rf, "Aggregating"); err != nil {
					return err
				}
				col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
				cm.rf = rf
				cm.spec.Field = rf.canonicalRef
				sqlFn := strings.ToUpper(m.Op)
				rnCol := grainFor(rf.sqlAlias)
				switch rf.field.Kind {
				case "number":
					cm.resultKind = "number"
					castExpr := wsql.FloatCast(col.Value)
					cm.sqlExpr = sqlFn + "(" + castExpr + ")"
					cm.innerExpr = castExpr
					cm.dedupSQLExpr = sqlFn + "(CASE WHEN " + rnCol + "=1 THEN " + mAlias + " END)"
				case "text":
					cm.resultKind = "string"
					valExpr := "CASE WHEN " + col.State + "=2 THEN " + col.Value + " END"
					cm.sqlExpr = sqlFn + "(" + valExpr + ")"
					cm.innerExpr = valExpr
					cm.dedupSQLExpr = sqlFn + "((CASE WHEN " + rnCol + "=1 THEN " + mAlias + " END)" + wsql.BinaryCollation() + ")"
				case "date":
					cm.resultKind = "date"
					valExpr := "CASE WHEN " + col.State + "=2 THEN " + col.Value + " END"
					cm.sqlExpr = sqlFn + "(" + valExpr + ")"
					cm.innerExpr = valExpr
					cm.dedupSQLExpr = sqlFn + "((CASE WHEN " + rnCol + "=1 THEN " + mAlias + " END)" + wsql.BinaryCollation() + ")"
				case "createdAt", "updatedAt":
					cm.resultKind = "time"
					valExpr := "CASE WHEN " + col.State + "=2 THEN " + col.Value + " END"
					cm.sqlExpr = sqlFn + "(" + valExpr + ")"
					cm.innerExpr = valExpr
					cm.dedupSQLExpr = sqlFn + "(CASE WHEN " + rnCol + "=1 THEN " + mAlias + " END)"
				default:
					return invalid("min and max require a number, date, createdAt, updatedAt, or text field")
				}
			case "countDistinct":
				keys += " field"
				rf, err := scope.resolveField(m.Field, "/aggregate/"+pointerIndex(i)+"/field")
				if err != nil {
					return err
				}
				if err := checkChannelFieldGuard(principal, rf, "Aggregating"); err != nil {
					return err
				}
				col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
				cm.rf = rf
				cm.spec.Field = rf.canonicalRef
				valExpr := "CASE WHEN " + col.State + "=2 THEN " + col.Value + " END"
				cm.sqlExpr = "COUNT(DISTINCT " + valExpr + ")"
				cm.innerExpr = valExpr
				cm.dedupSQLExpr = "COUNT(DISTINCT CASE WHEN " + grainFor(rf.sqlAlias) + "=1 THEN " + mAlias + " END)"
			case "countEmpty":
				keys += " field"
				rf, err := scope.resolveField(m.Field, "/aggregate/"+pointerIndex(i)+"/field")
				if err != nil {
					return err
				}
				if err := checkChannelFieldGuard(principal, rf, "Aggregating"); err != nil {
					return err
				}
				col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
				cm.rf = rf
				cm.spec.Field = rf.canonicalRef
				flagExpr := "CASE WHEN " + col.Empty + " THEN 1 ELSE 0 END"
				cm.sqlExpr = "COALESCE(SUM(" + flagExpr + "), 0)"
				cm.innerExpr = flagExpr
				cm.dedupSQLExpr = "COALESCE(SUM(CASE WHEN " + grainFor(rf.sqlAlias) + "=1 THEN " + mAlias + " END), 0)"
			case "countNonEmpty":
				keys += " field"
				rf, err := scope.resolveField(m.Field, "/aggregate/"+pointerIndex(i)+"/field")
				if err != nil {
					return err
				}
				if err := checkChannelFieldGuard(principal, rf, "Aggregating"); err != nil {
					return err
				}
				col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
				cm.rf = rf
				cm.spec.Field = rf.canonicalRef
				flagExpr := "CASE WHEN NOT (" + col.Empty + ") THEN 1 ELSE 0 END"
				cm.sqlExpr = "COALESCE(SUM(" + flagExpr + "), 0)"
				cm.innerExpr = flagExpr
				cm.dedupSQLExpr = "COALESCE(SUM(CASE WHEN " + grainFor(rf.sqlAlias) + "=1 THEN " + mAlias + " END), 0)"
			case "percentEmpty":
				keys += " field"
				rf, err := scope.resolveField(m.Field, "/aggregate/"+pointerIndex(i)+"/field")
				if err != nil {
					return err
				}
				if err := checkChannelFieldGuard(principal, rf, "Aggregating"); err != nil {
					return err
				}
				col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
				cm.rf = rf
				cm.spec.Field = rf.canonicalRef
				flagExpr := "CASE WHEN " + col.Empty + " THEN 1 ELSE 0 END"
				rnCol := grainFor(rf.sqlAlias)
				oneExpr := "COUNT(CASE WHEN " + rnCol + "=1 THEN 1 END)"
				numExpr := "COALESCE(SUM(CASE WHEN " + rnCol + "=1 THEN " + mAlias + " END), 0)"
				cm.sqlExpr = "CASE WHEN COUNT(*) = 0 THEN 0.0 ELSE (" + wsql.FloatCast("COALESCE(SUM("+flagExpr+"), 0)") + " / " + wsql.FloatCast("COUNT(*)") + ") END"
				cm.innerExpr = flagExpr
				cm.dedupSQLExpr = "CASE WHEN " + oneExpr + " = 0 THEN 0.0 ELSE (" + wsql.FloatCast(numExpr) + " / " + wsql.FloatCast(oneExpr) + ") END"
			case "percentNonEmpty":
				keys += " field"
				rf, err := scope.resolveField(m.Field, "/aggregate/"+pointerIndex(i)+"/field")
				if err != nil {
					return err
				}
				if err := checkChannelFieldGuard(principal, rf, "Aggregating"); err != nil {
					return err
				}
				col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
				cm.rf = rf
				cm.spec.Field = rf.canonicalRef
				flagExpr := "CASE WHEN NOT (" + col.Empty + ") THEN 1 ELSE 0 END"
				rnCol := grainFor(rf.sqlAlias)
				oneExpr := "COUNT(CASE WHEN " + rnCol + "=1 THEN 1 END)"
				numExpr := "COALESCE(SUM(CASE WHEN " + rnCol + "=1 THEN " + mAlias + " END), 0)"
				cm.sqlExpr = "CASE WHEN COUNT(*) = 0 THEN 0.0 ELSE (" + wsql.FloatCast("COALESCE(SUM("+flagExpr+"), 0)") + " / " + wsql.FloatCast("COUNT(*)") + ") END"
				cm.innerExpr = flagExpr
				cm.dedupSQLExpr = "CASE WHEN " + oneExpr + " = 0 THEN 0.0 ELSE (" + wsql.FloatCast(numExpr) + " / " + wsql.FloatCast(oneExpr) + ") END"
			default:
				return invalid("Expected count, countDistinct, countEmpty, countNonEmpty, percentEmpty, percentNonEmpty, sum, min, max, or avg")
			}

			if _, err := closedObject(v, keys, optKeys); err != nil {
				return err
			}
			measures[i] = cm
			measureByName[cm.spec.Name] = cm
			measureIndexByName[cm.spec.Name] = i
			canonicalMeasures[i] = cm.spec
			selects = append(selects, fmt.Sprintf("%s AS a%d", cm.sqlExpr, i))
		}

		useDedupCTE := false
		var dedupBaseSelects, dedupRankExprs, dedupOuterSelects, dedupOuterGroups []string
		havingMeasureMap := measureByName
		if len(scope.joins) > 0 {
			groupJoinAliases := map[string]bool{}
			for _, cg := range groups {
				if cg.rf.sqlAlias != "" && cg.rf.sqlAlias != "r" {
					groupJoinAliases[cg.rf.sqlAlias] = true
				}
			}
			measureJoinAliases := map[string]bool{}
			needMainGrain := false
			for _, cm := range measures {
				if cm.rf.sqlAlias != "" && cm.rf.sqlAlias != "r" {
					measureJoinAliases[cm.rf.sqlAlias] = true
				} else {
					needMainGrain = true
				}
			}
			if len(groupJoinAliases) == 0 && len(measureJoinAliases) == 0 {
				where = "r.table_id = '" + string(t.ID()) + "' AND r.id IN (SELECT r.id FROM workspace_rows AS r " + baseJoinsSQL + " WHERE " + where + ")"
				allJoinsSQL = strings.Join(extraJoinParts, " ")
			} else {
				useDedupCTE = true
				dedupBaseSelects = []string{"r.id AS __rid"}
				groupPartCols := make([]string, 0, len(groups)*2)
				for _, j := range scope.joins {
					if measureJoinAliases[j.sqlAlias] {
						jCol := "__jid_" + j.sqlAlias
						dedupBaseSelects = append(dedupBaseSelects, j.sqlAlias+".id AS "+jCol)
					}
				}
				for _, cg := range groups {
					if cg.stateIdx >= 0 {
						sAlias := fmt.Sprintf("__g%d", cg.stateIdx)
						dedupBaseSelects = append(dedupBaseSelects, cg.stateExpr+" AS "+sAlias)
						groupPartCols = append(groupPartCols, sAlias)
						dedupOuterSelects = append(dedupOuterSelects, fmt.Sprintf("%s AS g%d", sAlias, cg.stateIdx))
						dedupOuterGroups = append(dedupOuterGroups, sAlias)
					}
					vAlias := fmt.Sprintf("__g%d", cg.selectIdx)
					dedupBaseSelects = append(dedupBaseSelects, cg.valExpr+" AS "+vAlias)
					groupPartCols = append(groupPartCols, vAlias)
					if cg.valKind == "string" {
						dedupOuterSelects = append(dedupOuterSelects, fmt.Sprintf("%s%s AS g%d", vAlias, wsql.BinaryCollation(), cg.selectIdx))
					} else {
						dedupOuterSelects = append(dedupOuterSelects, fmt.Sprintf("%s AS g%d", vAlias, cg.selectIdx))
					}
					dedupOuterGroups = append(dedupOuterGroups, vAlias)
				}
				mainPart := append([]string{"__rid"}, groupPartCols...)
				if needMainGrain {
					dedupRankExprs = append(dedupRankExprs, "ROW_NUMBER() OVER (PARTITION BY "+strings.Join(mainPart, ", ")+" ORDER BY __rid) AS __rn_main")
				}
				for _, j := range scope.joins {
					if measureJoinAliases[j.sqlAlias] {
						joinPart := append(slices.Clone(mainPart), "__jid_"+j.sqlAlias)
						dedupRankExprs = append(dedupRankExprs, "ROW_NUMBER() OVER (PARTITION BY "+strings.Join(joinPart, ", ")+" ORDER BY __rid) AS __rn_"+j.sqlAlias)
					}
				}
				havingMeasureMap = make(map[string]compiledMeasure, len(measures))
				for i, cm := range measures {
					if cm.innerExpr != "" {
						dedupBaseSelects = append(dedupBaseSelects, fmt.Sprintf("%s AS __m%d", cm.innerExpr, i))
					}
					dedupOuterSelects = append(dedupOuterSelects, fmt.Sprintf("%s AS a%d", cm.dedupSQLExpr, i))
					cmCopy := cm
					cmCopy.sqlExpr = cm.dedupSQLExpr
					havingMeasureMap[cm.spec.Name] = cmCopy
				}
			}
		}

		var havingSQL string
		var havingArgs []any
		if len(req.Having) > 0 && req.Having.Kind() != 'n' {
			havingSQL, havingArgs, err = compileHaving(req.Having, havingMeasureMap)
			if err != nil {
				return err
			}
		}

		if len(req.OrderBy) > 8 {
			return model.WorkspaceLimit("stats", "orderBy", len(req.OrderBy), 8)
		}
		customOrders := make([]string, 0, len(req.OrderBy)+len(groups)*2)
		canonicalOrderSpecs := make([]statsOrderInput, 0, len(req.OrderBy))
		for i, rawO := range req.OrderBy {
			if _, err := closedObject(rawO, "field", "source desc"); err != nil {
				return err
			}
			var oi statsOrderInput
			if err := decode(rawO, &oi); err != nil {
				return err
			}
			if oi.Source != "" && oi.Source != "group" && oi.Source != "aggregation" {
				return invalid("orderBy source must be group or aggregation")
			}
			dir := " ASC"
			if oi.Desc {
				dir = " DESC"
			}
			resolved := false
			if oi.Source == "aggregation" || oi.Source == "" {
				if idx, ok := measureIndexByName[oi.Field]; ok {
					customOrders = append(customOrders, fmt.Sprintf("a%d%s NULLS LAST", idx, dir))
					canonicalOrderSpecs = append(canonicalOrderSpecs, statsOrderInput{Field: oi.Field, Source: "aggregation", Desc: oi.Desc})
					resolved = true
				}
			}
			if !resolved && (oi.Source == "group" || oi.Source == "") {
				matchIdx := -1
				for gi, cg := range groups {
					if cg.outputKey == oi.Field || cg.spec.Field == oi.Field {
						matchIdx = gi
						break
					}
				}
				if matchIdx < 0 {
					if rf, rErr := scope.resolveField(oi.Field, "/orderBy/"+pointerIndex(i)+"/field"); rErr == nil {
						if err := checkChannelFieldGuard(principal, rf, "Sorting"); err != nil {
							return err
						}
						for gi, cg := range groups {
							if cg.outputKey == rf.canonicalRef {
								matchIdx = gi
								break
							}
						}
					}
				}
				if matchIdx >= 0 {
					cg := groups[matchIdx]
					if cg.stateIdx >= 0 {
						customOrders = append(customOrders, fmt.Sprintf("g%d%s, g%d%s NULLS LAST", cg.stateIdx, dir, cg.selectIdx, dir))
					} else {
						customOrders = append(customOrders, fmt.Sprintf("g%d%s NULLS LAST", cg.selectIdx, dir))
					}
					canonicalOrderSpecs = append(canonicalOrderSpecs, statsOrderInput{Field: cg.outputKey, Source: "group", Desc: oi.Desc})
					resolved = true
				}
			}
			if !resolved {
				return invalid("orderBy field must match a declared aggregate name or groupBy field")
			}
		}

		groupSpecs := make([]statsGroupSpec, len(groups))
		for i, cg := range groups {
			groupSpecs[i] = cg.spec
		}
		queryMeaning := []any{"stats", t.ETag(), scope.canonicalSpec(), bound, canonicalMeasures, groupSpecs, req.Having, canonicalOrderSpecs}

		limit := req.Limit
		if limit == 0 {
			limit = 100
		}
		if limit < 1 || limit > 500 {
			return model.WorkspaceLimit("query", "rows", limit, 500)
		}

		useOffsetMode := len(req.OrderBy) > 0 || havingSQL != "" || hasSpecialGroup || req.Offset != nil || len(groups) == 0

		buildItems := func(data []map[string]any) ([]map[string]any, [][]jsontext.Value, error) {
			items := make([]map[string]any, 0, len(data))
			positions := make([][]jsontext.Value, 0, len(data))
			for _, row := range data {
				item := map[string]any{}
				groupMap := map[string]jsontext.Value{}
				var pos []jsontext.Value
				if !useOffsetMode {
					pos = make([]jsontext.Value, len(legacyOrders))
					for i, o := range legacyOrders {
						value := row[fmt.Sprintf("g%d", i)]
						if o.kind == "state" {
							pos[i] = jsontext.Value(fmt.Sprint(value))
							continue
						}
						if string(pos[i-1]) != "2" {
							pos[i] = jsontext.Value("null")
							if string(pos[i-1]) == "1" {
								groupMap[groups[i/2].outputKey] = jsontext.Value("null")
							}
							continue
						}
						var enc, pub jsontext.Value
						enc, pub, err = groupValue(groups[i/2].rf.table, o, value)
						if err != nil {
							return nil, nil, err
						}
						pos[i] = enc
						groupMap[groups[i/2].outputKey] = pub
					}
				} else {
					for _, cg := range groups {
						if cg.stateIdx >= 0 {
							st := fmt.Sprint(row[fmt.Sprintf("g%d", cg.stateIdx)])
							if st == "0" {
								continue
							}
							if st == "1" {
								groupMap[cg.outputKey] = jsontext.Value("null")
								continue
							}
							fCopy := cg.rf.field
							_, pub, err := groupValue(cg.rf.table, pageOrder{kind: cg.valKind, field: &fCopy}, row[fmt.Sprintf("g%d", cg.selectIdx)])
							if err != nil {
								return nil, nil, err
							}
							groupMap[cg.outputKey] = pub
						} else {
							rawVal := row[fmt.Sprintf("g%d", cg.selectIdx)]
							if rawVal == nil {
								groupMap[cg.outputKey] = jsontext.Value("null")
								continue
							}
							if b, ok := rawVal.([]byte); ok {
								rawVal = string(b)
							}
							pub, err := json.Marshal(fmt.Sprint(rawVal))
							if err != nil {
								return nil, nil, err
							}
							groupMap[cg.outputKey] = pub
						}
					}
				}
				if len(groups) > 0 {
					item["group"] = groupMap
				}
				for i, cm := range measures {
					item[cm.spec.Name], err = formatMeasureValue(cm, row[fmt.Sprintf("a%d", i)])
					if err != nil {
						return nil, nil, err
					}
				}
				items = append(items, item)
				if pos != nil {
					positions = append(positions, pos)
				}
			}
			return items, positions, nil
		}

		if useOffsetMode {
			dg, err := digest(queryMeaning)
			if err != nil {
				return err
			}
			shortQ := compactQueryDigest(dg)
			anchorStart := compactPageAnchor{V: pageCursorVersion, D: compactDefTag(t), Q: shortQ}

			curOffset := 0
			fetchLimit := limit
			if req.Offset != nil {
				curOffset = *req.Offset
			} else if cursor != nil {
				if cursor.Version == pageCursorVersion {
					if cursor.CompactQuery != shortQ {
						return model.WorkspaceFailure("cursor_stale", "View or query changed; restart the query")
					}
				} else if cursor.Digest != dg {
					return model.WorkspaceFailure("cursor_stale", "View or query changed; restart the query")
				}
				if len(cursor.Values) != 1 {
					return invalidCursor()
				}
				var curPos int
				if json.Unmarshal(cursor.Values[0], &curPos) != nil || curPos < 0 {
					return invalidCursor()
				}
				if req.Before != "" {
					if curPos == 0 {
						out.Items = []map[string]any{}
						return nil
					}
					startOff := max(curPos-limit, 0)
					fetchLimit = curPos - startOff
					curOffset = startOff
				} else {
					curOffset = curPos
				}
			} else if req.Before == "END" && len(groups) > 0 {
				curOffset = 0
			}

			orderParts := slices.Clone(customOrders)
			for _, cg := range groups {
				if cg.stateIdx >= 0 {
					orderParts = append(orderParts, fmt.Sprintf("g%d ASC, g%d ASC NULLS LAST", cg.stateIdx, cg.selectIdx))
				} else {
					orderParts = append(orderParts, fmt.Sprintf("g%d ASC NULLS LAST", cg.selectIdx))
				}
			}
			orderSQL := strings.Join(orderParts, ", ")
			queryLimit := fetchLimit + 1
			if len(groups) == 0 {
				queryLimit = 1
				curOffset = 0
			}
			var data []map[string]any
			if useDedupCTE {
				data, err = u.QueryWorkspaceGroupsDeduplicated(
					strings.Join(dedupBaseSelects, ", "),
					selectArgs,
					allJoinsSQL,
					where,
					whereArgs,
					strings.Join(dedupRankExprs, ", "),
					strings.Join(dedupOuterSelects, ", "),
					strings.Join(dedupOuterGroups, ", "),
					havingSQL,
					havingArgs,
					orderSQL,
					nil,
					queryLimit,
					curOffset,
				)
			} else {
				data, err = u.QueryWorkspaceGroupsExtended(
					strings.Join(selects, ", "),
					selectArgs,
					allJoinsSQL,
					where,
					whereArgs,
					strings.Join(groupExprs, ", "),
					groupArgs,
					havingSQL,
					havingArgs,
					orderSQL,
					nil,
					queryLimit,
					curOffset,
				)
			}
			if err != nil {
				return err
			}
			hasMoreAfter := len(groups) > 0 && len(data) > fetchLimit
			if hasMoreAfter {
				data = data[:fetchLimit]
			}
			items, _, err := buildItems(data)
			if err != nil {
				return err
			}
			hasMoreBefore := len(groups) > 0 && curOffset > 0

			encodeOffsetCursor := func(off int) (string, error) {
				rawOff, err := json.Marshal(off)
				if err != nil {
					return "", err
				}
				cur := anchorStart
				cur.K = []jsontext.Value{rawOff}
				token, err := cur.encode()
				if err != nil {
					return "", err
				}
				if len(token) > 8192 {
					return "", model.WorkspaceLimit("cursor", "bytes", len(token), 8192)
				}
				return token, nil
			}

			for {
				var page base.Pagination
				if hasMoreBefore {
					tok, err := encodeOffsetCursor(curOffset)
					if err != nil {
						return err
					}
					page.HasMoreBefore, page.BeforeCursor = true, tok
				}
				if hasMoreAfter {
					tok, err := encodeOffsetCursor(curOffset + len(items))
					if err != nil {
						return err
					}
					page.HasMoreAfter, page.AfterCursor = true, tok
				}
				out.Items, out.Pagination = items, page
				size, err := successBytes(out)
				if err != nil {
					return err
				}
				if size <= table.MaxRowBytes {
					return nil
				}
				if len(items) <= 1 {
					return model.WorkspaceLimit("query", "bytes", size, table.MaxRowBytes)
				}
				items = items[:len(items)-1]
				hasMoreAfter = true
			}
		}

		k, err := startPage(t, req.readPage, cursor, legacyOrders, queryMeaning, false)
		if err != nil {
			return err
		}
		pred, params, err := k.seek(k.anchor, k.backward)
		if err != nil {
			return err
		}
		fullWhere := where
		fullArgs := slices.Clone(whereArgs)
		if pred != "TRUE" {
			fullWhere = where + " AND " + pred
			fullArgs = append(fullArgs, params...)
		}
		data, err := u.QueryWorkspaceGroupsExtended(
			strings.Join(selects, ", "),
			selectArgs,
			allJoinsSQL,
			fullWhere,
			fullArgs,
			strings.Join(groupExprs, ", "),
			groupArgs,
			"",
			nil,
			k.ordering(),
			nil,
			k.limit+1,
			0,
		)
		if err != nil {
			return err
		}
		hasMoreScan := len(data) > k.limit
		if hasMoreScan {
			data = data[:k.limit]
		}
		items, positions, err := buildItems(data)
		if err != nil {
			return err
		}
		if k.backward {
			slices.Reverse(items)
			slices.Reverse(positions)
		}

		beforeState, afterState := moreUnknown, moreUnknown
		if len(positions) == 0 {
			if len(k.anchor) > 0 {
				if k.backward {
					beforeState = moreFalse
				} else {
					afterState = moreFalse
				}
			} else {
				beforeState, afterState = moreFalse, moreFalse
			}
		} else if k.backward {
			if len(k.anchor) == 0 {
				afterState = moreFalse
			}
			if hasMoreScan {
				beforeState = moreTrue
			} else {
				beforeState = moreFalse
			}
		} else {
			if len(k.anchor) == 0 {
				beforeState = moreFalse
			}
			if hasMoreScan {
				afterState = moreTrue
			} else {
				afterState = moreFalse
			}
		}

		resolveGroupSide := func(before bool, state moreState, boundary []jsontext.Value) (bool, moreState, error) {
			if len(boundary) == 0 {
				return false, moreFalse, nil
			}
			switch state {
			case moreTrue:
				return true, moreTrue, nil
			case moreFalse:
				return false, moreFalse, nil
			default:
				pSQL, pArgs, err := k.seek(boundary, before)
				if err != nil {
					return false, state, err
				}
				exists, err := u.WorkspaceGroupExists(
					allJoinsSQL,
					where+" AND "+pSQL,
					append(slices.Clone(whereArgs), pArgs...),
					strings.Join(groupExprs, ", "),
					groupArgs,
					"",
					nil,
				)
				if err != nil {
					return false, state, err
				}
				if exists {
					return true, moreTrue, nil
				}
				return false, moreFalse, nil
			}
		}

		for {
			var page base.Pagination
			for _, before := range []bool{true, false} {
				values := k.anchor
				if len(positions) > 0 {
					idx := len(positions) - 1
					if before {
						idx = 0
					}
					values = positions[idx]
				}
				st := afterState
				if before {
					st = beforeState
				}
				exists, nextState, err := resolveGroupSide(before, st, values)
				if err != nil {
					return err
				}
				if before {
					beforeState = nextState
				} else {
					afterState = nextState
				}
				if !exists {
					continue
				}
				cur := k.start
				cur.K = values
				token, err := cur.encode()
				if err != nil {
					return err
				}
				if len(token) > 8192 {
					return model.WorkspaceLimit("cursor", "bytes", len(token), 8192)
				}
				if before {
					page.HasMoreBefore, page.BeforeCursor = true, token
				} else {
					page.HasMoreAfter, page.AfterCursor = true, token
				}
			}
			out.Items, out.Pagination = items, page
			size, err := successBytes(out)
			if err != nil {
				return err
			}
			if size <= table.MaxRowBytes {
				return nil
			}
			if len(items) <= 1 {
				return model.WorkspaceLimit("query", "bytes", size, table.MaxRowBytes)
			}
			if k.backward {
				items, positions = items[1:], positions[1:]
				beforeState = moreTrue
			} else {
				items, positions = items[:len(items)-1], positions[:len(positions)-1]
				afterState = moreTrue
			}
		}
	})
	if err != nil {
		return model.StatsPage{}, err
	}
	return out, nil
}
