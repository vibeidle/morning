package workspace

import (
	"encoding/json/jsontext"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const maxQueryJoins = 3

var validJoinAliasPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

type tableJoinInput struct {
	Alias     string         `json:"alias"`
	ViaField  string         `json:"viaField"`
	Direction string         `json:"direction,omitempty"`
	FromTable jsontext.Value `json:"fromTable,omitzero"`
	Type      string         `json:"type,omitempty"`
}

type queryJoin struct {
	alias       string
	sqlAlias    string
	relAlias    string
	table       *writeTable
	viaField    model.TableFieldInfo
	direction   string
	joinType    string
	parentAlias string
	parentTable *writeTable
}

type queryScope struct {
	main       *writeTable
	joins      []queryJoin
	byAlias    map[string]*queryJoin
	isPostgres bool
}

type resolvedField struct {
	sqlAlias     string
	joinAlias    string
	table        *writeTable
	field        model.TableFieldInfo
	canonicalRef string
}

func newQueryScope(main *writeTable) *queryScope {
	return &queryScope{main: main}
}

func parseJoins(u *writeUnit, main *writeTable, rawJoins []jsontext.Value) (*queryScope, error) {
	scope := newQueryScope(main)
	scope.isPostgres = u.SQL().IsPostgres()
	if len(rawJoins) == 0 {
		return scope, nil
	}
	if len(rawJoins) > maxQueryJoins {
		return nil, invalid("At most 3 joins are allowed per query")
	}
	scope.joins = make([]queryJoin, 0, len(rawJoins))
	scope.byAlias = make(map[string]*queryJoin, len(rawJoins))

	for i, raw := range rawJoins {
		if _, err := closedObject(raw, "alias viaField", "direction fromTable type"); err != nil {
			return nil, err
		}
		var in tableJoinInput
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if !validJoinAliasPattern.MatchString(in.Alias) || in.Alias == "r" || in.Alias == "self" {
			return nil, invalid("Join alias must be a valid identifier other than r or self")
		}
		if _, dup := scope.byAlias[in.Alias]; dup {
			return nil, invalid("Duplicate join alias: " + in.Alias)
		}
		dir := in.Direction
		if dir == "" {
			dir = "forward"
		}
		if dir != "forward" && dir != "backlink" {
			return nil, invalid("Join direction must be forward or backlink")
		}
		jType := strings.ToLower(in.Type)
		if jType == "" {
			jType = "left"
		}
		if jType != "left" && jType != "inner" {
			return nil, invalid("Join type must be left or inner")
		}
		sqlJoinType := "LEFT"
		if jType == "inner" {
			sqlJoinType = "INNER"
		}

		sqlAlias := fmt.Sprintf("j%d", i)
		relAlias := fmt.Sprintf("jr%d", i)

		if dir == "forward" {
			if len(in.FromTable) > 0 && in.FromTable.Kind() != 'n' {
				return nil, invalid("fromTable is only allowed for backlink joins")
			}
			parentTable := main
			parentSQLAlias := "r"
			viaRef := in.ViaField
			if lhs, rhs, hasDot := strings.Cut(in.ViaField, "."); hasDot {
				if prev, ok := scope.byAlias[lhs]; ok {
					parentTable = prev.table
					parentSQLAlias = prev.sqlAlias
					viaRef = rhs
				}
			}
			f, err := parentTable.Field(viaRef, "/joins/"+pointerIndex(i)+"/viaField")
			if err != nil {
				return nil, invalid("Join viaField must reference an existing relation field")
			}
			if f.Kind != "relation" || f.Config.Table == "" {
				return nil, invalid("Join viaField must be a relation field")
			}
			targetTable, err := u.load(f.Config.Table)
			if err != nil {
				return nil, err
			}
			if u.viewScope != nil && !u.viewScope.CanReadTable(targetTable.ID()) {
				return nil, model.BindingRequiredError(targetTable.ID())
			}
			scope.joins = append(scope.joins, queryJoin{
				alias:       in.Alias,
				sqlAlias:    sqlAlias,
				relAlias:    relAlias,
				table:       targetTable,
				viaField:    f,
				direction:   "forward",
				joinType:    sqlJoinType,
				parentAlias: parentSQLAlias,
				parentTable: parentTable,
			})
			scope.byAlias[in.Alias] = &scope.joins[len(scope.joins)-1]
			continue
		}

		if len(in.FromTable) == 0 || in.FromTable.Kind() == 'n' {
			return nil, invalid("Backlink join requires fromTable")
		}
		fromTableID, err := table.ResolveTableRef(in.FromTable, u, "/joins/"+pointerIndex(i)+"/fromTable")
		if err != nil {
			return nil, err
		}
		fromTable, err := u.load(fromTableID)
		if err != nil {
			return nil, err
		}
		if u.viewScope != nil && !u.viewScope.CanReadTable(fromTable.ID()) {
			return nil, model.BindingRequiredError(fromTable.ID())
		}
		f, err := fromTable.Field(in.ViaField, "/joins/"+pointerIndex(i)+"/viaField")
		if err != nil {
			return nil, invalid("Backlink join viaField must reference a relation field on fromTable")
		}
		if f.Kind != "relation" || f.Config.Table != main.ID() {
			return nil, invalid("Backlink join viaField must be a relation field targeting the current table")
		}
		scope.joins = append(scope.joins, queryJoin{
			alias:       in.Alias,
			sqlAlias:    sqlAlias,
			relAlias:    relAlias,
			table:       fromTable,
			viaField:    f,
			direction:   "backlink",
			joinType:    sqlJoinType,
			parentAlias: "r",
			parentTable: main,
		})
		scope.byAlias[in.Alias] = &scope.joins[len(scope.joins)-1]
	}
	return scope, nil
}

func (s *queryScope) resolveField(ref string, at jsontext.Pointer) (resolvedField, error) {
	if s != nil && len(s.joins) > 0 {
		if alias, fieldRef, hasDot := strings.Cut(ref, "."); hasDot {
			if j, ok := s.byAlias[alias]; ok {
				f, err := j.table.Field(fieldRef, at)
				if err != nil {
					return resolvedField{}, err
				}
				return resolvedField{
					sqlAlias:     j.sqlAlias,
					joinAlias:    j.alias,
					table:        j.table,
					field:        f,
					canonicalRef: j.alias + "." + string(f.ID),
				}, nil
			}
		}
	}
	f, err := s.main.Field(ref, at)
	if err != nil {
		return resolvedField{}, err
	}
	return resolvedField{
		sqlAlias:     "r",
		table:        s.main,
		field:        f,
		canonicalRef: string(f.ID),
	}, nil
}

func (s *queryScope) joinSQL() string {
	if s == nil || len(s.joins) == 0 {
		return ""
	}
	parts := make([]string, 0, len(s.joins)*2)
	srcTablePrefix := "+"
	backFieldPrefix := "+"
	if s.isPostgres {
		srcTablePrefix = ""
		backFieldPrefix = ""
	}
	for _, j := range s.joins {
		if j.direction == "forward" {
			parts = append(parts,
				fmt.Sprintf("%s JOIN workspace_relations AS %s ON %s%s.source_table_id = '%s' AND %s.source_id = %s.id AND %s.field_id = '%s' AND %s%s.node_id = '%s'",
					j.joinType, j.relAlias, srcTablePrefix, j.relAlias, string(j.parentTable.ID()), j.relAlias, j.parentAlias, j.relAlias, string(j.viaField.ID), srcTablePrefix, j.relAlias, string(j.table.ID())),
				fmt.Sprintf("%s JOIN workspace_rows AS %s ON %s.table_id = '%s' AND %s.id = %s.row_id",
					j.joinType, j.sqlAlias, j.sqlAlias, string(j.table.ID()), j.sqlAlias, j.relAlias),
			)
		} else {
			parts = append(parts,
				fmt.Sprintf("%s JOIN workspace_relations AS %s ON %s.node_id = '%s' AND %s.row_id = %s.id AND %s%s.source_table_id = '%s' AND %s%s.field_id = '%s'",
					j.joinType, j.relAlias, j.relAlias, string(j.parentTable.ID()), j.relAlias, j.parentAlias, srcTablePrefix, j.relAlias, string(j.table.ID()), backFieldPrefix, j.relAlias, string(j.viaField.ID)),
				fmt.Sprintf("%s JOIN workspace_rows AS %s ON %s.table_id = '%s' AND %s.id = %s.source_id",
					j.joinType, j.sqlAlias, j.sqlAlias, string(j.table.ID()), j.sqlAlias, j.relAlias),
			)
		}
	}
	return strings.Join(parts, " ")
}

func (s *queryScope) canonicalSpec() []any {
	if s == nil || len(s.joins) == 0 {
		return nil
	}
	out := make([]any, len(s.joins))
	for i, j := range s.joins {
		out[i] = []any{j.alias, j.direction, j.joinType, j.parentAlias, string(j.table.ID()), j.table.ETag(), string(j.viaField.ID)}
	}
	return out
}

func checkChannelFieldGuard(principal *auth.Principal, rf resolvedField, op string) error {
	if !partialChannelPrincipal(principal) || !isChannelScopedField(rf.field.Kind) {
		return nil
	}
	if rf.sqlAlias != "r" {
		return errors.ErrPermissionDenied.New(op + " on joined channel-scoped fields requires administrator or all-channel access")
	}
	return errors.ErrPermissionDenied.New(op + " on channel-scoped fields requires administrator or all-channel access")
}

func validDateTruncUnit(unit string) bool {
	switch unit {
	case "day", "week", "month", "quarter", "year":
		return true
	default:
		return false
	}
}

func loadDateTruncLocation(tz string) (*time.Location, string, error) {
	if tz == "" {
		return time.UTC, "UTC", nil
	}
	if tz == "Local" {
		return nil, "", invalid("Expected an IANA time zone")
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, "", invalid("Expected a valid IANA time zone")
	}
	return loc, tz, nil
}

func fixedModernOffset(loc *time.Location) (int, bool) {
	probe := time.Date(2000, 1, 1, 0, 0, 0, 0, loc)
	_, offset := probe.Zone()
	start, end := probe.ZoneBounds()
	if !end.IsZero() {
		return 0, false
	}
	if !start.IsZero() && start.Year() > 1995 {
		return 0, false
	}
	return offset, true
}

func parseLooseTimestamp(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

type dstInterval struct {
	start  time.Time
	end    time.Time
	offset int
}

const (
	dstFlatCaseThreshold = 32
	dstTreeLeafSize      = 16
)

func collectDSTIntervals(loc *time.Location, months []db.DateYearMonth) []dstInterval {
	if len(months) == 0 {
		return nil
	}
	minValid := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	maxValid := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	seen := make(map[string]struct{}, len(months)*2)
	raw := make([]dstInterval, 0, len(months)*2)
	for _, ym := range months {
		monthStart := time.Date(ym.Year, time.Month(ym.Month), 1, 0, 0, 0, 0, time.UTC)
		cur := monthStart.Add(-24 * time.Hour)
		if (ym.Year <= 1 && ym.Month <= 1) || cur.Before(minValid) {
			cur = minValid
		}
		var monthEnd time.Time
		if ym.Year >= 9999 && ym.Month >= 12 {
			monthEnd = maxValid
		} else {
			monthEnd = time.Date(ym.Year, time.Month(ym.Month)+1, 1, 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
			if monthEnd.After(maxValid) {
				monthEnd = maxValid
			}
		}
		for !cur.After(monthEnd) {
			_, off := cur.In(loc).Zone()
			start, end := cur.In(loc).ZoneBounds()
			var normStart, normEnd time.Time
			if !start.IsZero() && start.UTC().Year() >= 1 && start.UTC().Year() <= 9999 {
				normStart = start.UTC()
			}
			if !end.IsZero() && end.UTC().Year() >= 1 && end.UTC().Year() <= 9999 {
				normEnd = end.UTC()
			}
			key := fmt.Sprintf("%t|%d|%t|%d|%d", normStart.IsZero(), normStart.Unix(), normEnd.IsZero(), normEnd.Unix(), off)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				raw = append(raw, dstInterval{start: normStart, end: normEnd, offset: off})
			}
			if end.IsZero() || !end.After(cur) {
				break
			}
			cur = end
		}
	}
	slices.SortFunc(raw, func(a, b dstInterval) int {
		if a.start.IsZero() != b.start.IsZero() {
			if a.start.IsZero() {
				return -1
			}
			return 1
		}
		if a.start.Before(b.start) {
			return -1
		}
		if a.start.After(b.start) {
			return 1
		}
		return 0
	})
	merged := make([]dstInterval, 0, len(raw))
	for _, iv := range raw {
		if len(merged) > 0 {
			prev := &merged[len(merged)-1]
			if prev.offset == iv.offset && (prev.end.IsZero() || (!iv.start.IsZero() && !prev.end.Before(iv.start))) {
				if prev.end.IsZero() || iv.end.IsZero() {
					prev.end = time.Time{}
				} else if iv.end.After(prev.end) {
					prev.end = iv.end
				}
				continue
			}
			if prev.start.Equal(iv.start) && prev.end.Equal(iv.end) && prev.offset == iv.offset {
				continue
			}
		}
		merged = append(merged, iv)
	}
	return merged
}

func buildFlatDSTCase(basePrefix string, ivs []dstInterval, elseOff int) string {
	var sb strings.Builder
	sb.WriteString("CASE ")
	emitted := 0
	for _, iv := range ivs {
		if iv.start.IsZero() && iv.end.IsZero() {
			continue
		}
		if iv.start.IsZero() {
			fmt.Fprintf(&sb, "WHEN %s < '%s' THEN datetime(%s, '%+d seconds') ",
				basePrefix, iv.end.Format("2006-01-02 15:04:05"), basePrefix, iv.offset)
		} else if iv.end.IsZero() {
			fmt.Fprintf(&sb, "WHEN %s >= '%s' THEN datetime(%s, '%+d seconds') ",
				basePrefix, iv.start.Format("2006-01-02 15:04:05"), basePrefix, iv.offset)
		} else {
			fmt.Fprintf(&sb, "WHEN %s >= '%s' AND %s < '%s' THEN datetime(%s, '%+d seconds') ",
				basePrefix, iv.start.Format("2006-01-02 15:04:05"),
				basePrefix, iv.end.Format("2006-01-02 15:04:05"),
				basePrefix, iv.offset)
		}
		emitted++
	}
	if emitted == 0 {
		return fmt.Sprintf("datetime(%s, '%+d seconds')", basePrefix, elseOff)
	}
	fmt.Fprintf(&sb, "ELSE datetime(%s, '%+d seconds') END", basePrefix, elseOff)
	return sb.String()
}

func buildBalancedDSTCase(basePrefix string, ivs []dstInterval, elseOff int) string {
	if len(ivs) <= dstTreeLeafSize {
		return buildFlatDSTCase(basePrefix, ivs, elseOff)
	}
	mid := len(ivs) / 2
	pivot := ivs[mid].start.Format("2006-01-02 15:04:05")
	left := buildBalancedDSTCase(basePrefix, ivs[:mid], elseOff)
	right := buildBalancedDSTCase(basePrefix, ivs[mid:], elseOff)
	return fmt.Sprintf("CASE WHEN %s < '%s' THEN %s ELSE %s END", basePrefix, pivot, left, right)
}

func buildSQLiteDSTExpr(basePrefix string, intervals []dstInterval, stdOff int) string {
	if len(intervals) == 0 {
		return fmt.Sprintf("datetime(%s, '%+d seconds')", basePrefix, stdOff)
	}
	freq := make(map[int]int, 4)
	for _, iv := range intervals {
		freq[iv.offset]++
	}
	elseOff := stdOff
	bestCount := -1
	for off, cnt := range freq {
		if cnt > bestCount || (cnt == bestCount && (off == stdOff || (elseOff != stdOff && off < elseOff))) {
			bestCount = cnt
			elseOff = off
		}
	}
	nonDefault := make([]dstInterval, 0, len(intervals))
	for _, iv := range intervals {
		if iv.offset != elseOff {
			nonDefault = append(nonDefault, iv)
		}
	}
	if len(nonDefault) == 0 {
		return fmt.Sprintf("datetime(%s, '%+d seconds')", basePrefix, elseOff)
	}
	if len(nonDefault) <= dstFlatCaseThreshold {
		return buildFlatDSTCase(basePrefix, nonDefault, elseOff)
	}
	return buildBalancedDSTCase(basePrefix, nonDefault, elseOff)
}

// compileDateTrunc builds a backend-isomorphic date truncation SQL expression producing
// "YYYY" (year), "YYYY-Q1".."YYYY-Q4" (quarter), "YYYY-MM" (month), or "YYYY-MM-DD" (day, and ISO Monday for week).
func compileDateTrunc(
	u *writeUnit,
	joinsSQL string,
	where string,
	whereArgs []any,
	rf resolvedField,
	unit string,
	tz string,
) (expr string, args []any, err error) {
	if !validDateTruncUnit(unit) {
		return "", nil, invalid("dateTrunc must be day, week, month, quarter, or year")
	}
	if rf.field.Kind != "date" && rf.field.Kind != "createdAt" && rf.field.Kind != "updatedAt" {
		return "", nil, invalid("dateTrunc requires a date, createdAt, or updatedAt field")
	}
	loc, tzName, err := loadDateTruncLocation(tz)
	if err != nil {
		return "", nil, err
	}
	wsql := u.SQL()
	col := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
	validCond := col.State + "=2"
	isDateOnly := rf.field.Kind == "date" && !rf.field.Config.WithTime

	if isDateOnly {
		var truncExpr string
		if wsql.IsPostgres() {
			switch unit {
			case "year":
				truncExpr = "substr(" + col.Value + ",1,4)"
			case "quarter":
				truncExpr = `to_char(date_trunc('quarter', CAST(` + col.Value + ` AS date)), 'YYYY-"Q"Q')`
			case "month":
				truncExpr = "substr(" + col.Value + ",1,7)"
			case "day":
				truncExpr = "substr(" + col.Value + ",1,10)"
			case "week":
				truncExpr = "to_char(date_trunc('week', CAST(" + col.Value + " AS date)), 'YYYY-MM-DD')"
			}
		} else {
			switch unit {
			case "year":
				truncExpr = "substr(" + col.Value + ",1,4)"
			case "quarter":
				truncExpr = "substr(" + col.Value + ",1,4) || '-Q' || ((CAST(substr(" + col.Value + ",6,2) AS INTEGER) - 1) / 3 + 1)"
			case "month":
				truncExpr = "substr(" + col.Value + ",1,7)"
			case "day":
				truncExpr = "substr(" + col.Value + ",1,10)"
			case "week":
				truncExpr = "date(" + col.Value + ", '-6 days', 'weekday 1')"
			}
		}
		return "CASE WHEN " + validCond + " THEN (" + truncExpr + ") END" + wsql.BinaryCollation(), nil, nil
	}

	if wsql.IsPostgres() {
		tsExpr := col.Value
		if rf.field.Kind == "date" {
			tsExpr = "CAST(" + col.Value + " AS timestamptz)"
		}
		localExpr := "timezone(?, " + tsExpr + ")"
		var fmtStr string
		switch unit {
		case "year":
			fmtStr = "YYYY"
		case "quarter":
			fmtStr = `YYYY-"Q"Q`
		case "month":
			fmtStr = "YYYY-MM"
		case "day", "week":
			fmtStr = "YYYY-MM-DD"
		}
		truncExpr := fmt.Sprintf("to_char(date_trunc('%s', %s), '%s')", unit, localExpr, fmtStr)
		return "CASE WHEN " + validCond + " THEN (" + truncExpr + ") END" + wsql.BinaryCollation(), []any{tzName}, nil
	}

	basePrefix := "replace(substr(" + col.Value + ",1,19),'T',' ')"
	var localExpr string
	if offset, fixed := fixedModernOffset(loc); fixed {
		localExpr = fmt.Sprintf("datetime(%s, '%+d seconds')", basePrefix, offset)
	} else {
		months, monthsErr := u.WorkspaceDistinctDateMonths(joinsSQL, where, whereArgs, validCond, col.Value)
		if monthsErr != nil {
			return "", nil, monthsErr
		}
		intervals := collectDSTIntervals(loc, months)
		_, stdOff := time.Date(2000, 1, 1, 0, 0, 0, 0, loc).Zone()
		localExpr = buildSQLiteDSTExpr(basePrefix, intervals, stdOff)
	}
	var truncExpr string
	switch unit {
	case "year":
		truncExpr = "strftime('%Y', " + localExpr + ")"
	case "quarter":
		truncExpr = "strftime('%Y', " + localExpr + ") || '-Q' || ((CAST(strftime('%m', " + localExpr + ") AS INTEGER) - 1) / 3 + 1)"
	case "month":
		truncExpr = "strftime('%Y-%m', " + localExpr + ")"
	case "day":
		truncExpr = "strftime('%Y-%m-%d', " + localExpr + ")"
	case "week":
		truncExpr = "date(" + localExpr + ", '-6 days', 'weekday 1')"
	}
	return "CASE WHEN " + validCond + " THEN (" + truncExpr + ") END" + wsql.BinaryCollation(), nil, nil
}

// buildScopedSorts parses and validates sort specifications across main and joined tables.
func buildScopedSorts(scope *queryScope, sorts []model.TableSort, path jsontext.Pointer, principal *auth.Principal, wsql db.WorkspaceSQL) ([]model.TableSort, []pageOrder, bool, error) {
	if len(sorts) > 8 {
		return nil, nil, false, model.WorkspaceLimit("query", "sort", len(sorts), 8)
	}
	bound := make([]model.TableSort, len(sorts))
	orders := make([]pageOrder, 0, 2*len(sorts))
	seen := map[string]bool{}
	hasJoinedSort := false

	for index, sort := range sorts {
		at := path + "/" + pointerIndex(index)
		if path == "/sort" {
			at += "/field"
		}
		rf, err := scope.resolveField(sort.Field, at)
		if err != nil {
			return nil, nil, false, err
		}
		if err := checkChannelFieldGuard(principal, rf, "Sorting"); err != nil {
			return nil, nil, false, err
		}
		if !rf.field.Sortable || seen[rf.canonicalRef] {
			return nil, nil, false, invalid("Sort requires distinct sortable fields")
		}
		seen[rf.canonicalRef] = true
		bound[index] = model.TableSort{Field: rf.canonicalRef, Desc: sort.Desc}
		if rf.sqlAlias != "r" {
			hasJoinedSort = true
		}

		expr := wsql.FieldColumnAt(rf.sqlAlias, rf.field)
		kind := "string"
		switch rf.field.Kind {
		case "checkbox":
			kind = "bool"
		case "number":
			kind = "number"
		case "select":
			kind = "rank"
		case "updatedAt", "createdAt":
			kind = "time"
		}
		fCopy := rf.field
		valOrder := pageOrder{expr: expr.Ordered, kind: kind, desc: sort.Desc, field: &fCopy}
		if expr.Prefix && rf.sqlAlias == "r" {
			valOrder.prefix = expr.Index
		}
		orders = append(orders, pageOrder{expr: expr.State, kind: "state", desc: sort.Desc, field: &fCopy}, valOrder)
	}
	return bound, orders, hasJoinedSort, nil
}

func buildDeduplicatedOrderSQL(orders []pageOrder, wsql db.WorkspaceSQL) (orderSelects, innerOrder, outerOrder string) {
	selectParts := make([]string, 0, len(orders)*2)
	innerParts := make([]string, 0, len(orders)*2)
	outerParts := make([]string, 0, len(orders)*2)
	collation := wsql.BinaryCollation()
	idx := 0
	for _, o := range orders {
		dir := " ASC"
		if o.desc {
			dir = " DESC"
		}
		outerCol := ""
		if o.kind == "string" || o.kind == "id" {
			outerCol = collation
		}
		if o.prefix != "" {
			alias := fmt.Sprintf("__ord%d", idx)
			idx++
			selectParts = append(selectParts, o.prefix+" AS "+alias)
			innerParts = append(innerParts, o.prefix+dir)
			outerParts = append(outerParts, alias+outerCol+dir)
		}
		alias := fmt.Sprintf("__ord%d", idx)
		idx++
		selectParts = append(selectParts, o.expr+" AS "+alias)
		innerParts = append(innerParts, o.expr+dir)
		outerParts = append(outerParts, alias+outerCol+dir)
	}
	return strings.Join(selectParts, ", "), strings.Join(innerParts, ", "), strings.Join(outerParts, ", ")
}

func readWhereScoped(u *writeUnit, scope *queryScope, rawScope readScope, view jsontext.Value, principal *auth.Principal) (string, []any, []jsontext.Value, error) {
	var where strings.Builder
	where.WriteString("r.table_id = '" + string(scope.main.ID()) + "'")
	args := []any{}
	bound := []jsontext.Value{}
	for index, raw := range []jsontext.Value{view, rawScope.Filter} {
		if raw == nil {
			continue
		}
		var leaf jsontext.Value
		pred, values, err := compileScopedPredicate(raw, scope, u, u.SQL(), index == 0, &leaf, principal)
		if err != nil {
			return "", nil, nil, err
		}
		where.WriteString(" AND (" + pred + ")")
		args = append(args, values...)
		bound = append(bound, leaf)
		if strings.Contains(pred, "search_fragments") {
			generation, err := u.SearchGeneration()
			if err != nil {
				return "", nil, nil, err
			}
			if generation.Analyzer != lexical.Version {
				return "", nil, nil, searchRebuildRequired()
			}
		}
	}
	return where.String(), args, bound, nil
}

type dateRangeInput struct {
	StartField     string `json:"startField"`
	EndField       string `json:"endField"`
	From           string `json:"from"`
	To             string `json:"to"`
	IncludeUndated bool   `json:"includeUndated"`
}

var dateOnlyBoundPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func parseDateRangeBound(raw string) (time.Time, bool, error) {
	if dateOnlyBoundPattern.MatchString(raw) {
		parsed, err := time.Parse(time.DateOnly, raw)
		if err != nil {
			return time.Time{}, false, invalid("dateRange bounds must be valid RFC3339 timestamps or YYYY-MM-DD dates")
		}
		return parsed.UTC(), true, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false, invalid("dateRange bounds must be valid RFC3339 timestamps or YYYY-MM-DD dates")
	}
	utc := parsed.UTC()
	if utc.Year() < 1 || utc.Year() > 9999 {
		return time.Time{}, false, invalid("dateRange bounds must be within years 0001 to 9999")
	}
	return utc, false, nil
}

func normalizedDateRangeExpr(wsql db.WorkspaceSQL, col db.FieldSQL, rf resolvedField) string {
	if wsql.IsPostgres() {
		if rf.field.Kind == "createdAt" || rf.field.Kind == "updatedAt" {
			return col.Value
		}
		if rf.field.Config.WithTime {
			return "CASE WHEN " + col.State + "=2 THEN CAST((CASE WHEN length(" + col.Value + ")>=27 THEN substr(" + col.Value + ",1,26) || 'Z' ELSE " + col.Value + " END) AS timestamptz) END"
		}
		return "CASE WHEN " + col.State + "=2 THEN CAST(((" + col.Value + ") || 'T00:00:00Z') AS timestamptz) END"
	}
	if rf.field.Kind == "date" {
		if rf.field.Config.WithTime {
			return "(substr(" + col.Value + ",1,26) || 'Z')" + wsql.BinaryCollation()
		}
		return "(substr(" + col.Value + ",1,10) || 'T00:00:00.000000Z')" + wsql.BinaryCollation()
	}
	tail := "substr(" + col.Value + ",21)"
	fracLen := "CASE WHEN instr(" + tail + ",'+')>0 THEN instr(" + tail + ",'+')-1 WHEN instr(" + tail + ",'-')>0 THEN instr(" + tail + ",'-')-1 WHEN instr(" + tail + ",'Z')>0 THEN instr(" + tail + ",'Z')-1 ELSE length(" + tail + ") END"
	frac := "CASE WHEN substr(" + col.Value + ",20,1)='.' THEN substr(substr(" + tail + ",1," + fracLen + ") || '000000',1,6) ELSE '000000' END"
	return "(replace(substr(" + col.Value + ",1,19),' ','T') || '.' || " + frac + " || 'Z')" + wsql.BinaryCollation()
}

func compileDateRangePredicate(raw jsontext.Value, scope *queryScope, wsql db.WorkspaceSQL) (string, []any, error) {
	if raw.Kind() != '{' {
		return "", nil, invalid("Expected a dateRange object")
	}
	if _, err := closedObject(raw, "startField from to", "endField includeUndated"); err != nil {
		return "", nil, err
	}
	var in dateRangeInput
	if err := decode(raw, &in); err != nil {
		return "", nil, err
	}
	if in.StartField == "" {
		return "", nil, invalid("dateRange.startField is required")
	}
	startRF, err := scope.resolveField(in.StartField, "/dateRange/startField")
	if err != nil {
		return "", nil, err
	}
	if !isDateFieldKind(startRF.field.Kind) {
		return "", nil, &model.WorkspaceError{
			Code:      "invalid_field",
			Message:   "dateRange.startField must reference a date, createdAt, or updatedAt field",
			FieldPath: "/dateRange/startField",
			FieldID:   startRF.field.ID,
		}
	}
	var endRF resolvedField
	hasEnd := in.EndField != ""
	if hasEnd {
		endRF, err = scope.resolveField(in.EndField, "/dateRange/endField")
		if err != nil {
			return "", nil, err
		}
		if !isDateFieldKind(endRF.field.Kind) {
			return "", nil, &model.WorkspaceError{
				Code:      "invalid_field",
				Message:   "dateRange.endField must reference a date, createdAt, or updatedAt field",
				FieldPath: "/dateRange/endField",
				FieldID:   endRF.field.ID,
			}
		}
	}
	fromTime, _, err := parseDateRangeBound(in.From)
	if err != nil {
		return "", nil, err
	}
	toTime, toIsDateOnly, err := parseDateRangeBound(in.To)
	if err != nil {
		return "", nil, err
	}
	if !fromTime.Before(toTime) {
		return "", nil, invalid("dateRange.from must precede dateRange.to")
	}

	startCol := wsql.FieldColumnAt(startRF.sqlAlias, startRF.field)
	var endCol db.FieldSQL
	if hasEnd {
		endCol = wsql.FieldColumnAt(endRF.sqlAlias, endRF.field)
	}

	startDateOnly := startRF.field.Kind == "date" && !startRF.field.Config.WithTime
	endDateOnly := hasEnd && endRF.field.Kind == "date" && !endRF.field.Config.WithTime
	startTimedDate := startRF.field.Kind == "date" && startRF.field.Config.WithTime
	endTimedDate := hasEnd && endRF.field.Kind == "date" && endRF.field.Config.WithTime

	var startExpr, endExpr string
	var fromParam, toParam any

	switch {
	case startDateOnly && (!hasEnd || endDateOnly):
		startExpr = startCol.Value
		if hasEnd {
			endExpr = endCol.Value
		}
		fromParam = fromTime.Format(time.DateOnly)
		toDate := toTime.Format(time.DateOnly)
		if !toIsDateOnly && (toTime.Hour() != 0 || toTime.Minute() != 0 || toTime.Second() != 0 || toTime.Nanosecond() != 0) {
			toDate = toTime.AddDate(0, 0, 1).Format(time.DateOnly)
		}
		toParam = toDate
	case startTimedDate && (!hasEnd || endTimedDate):
		startExpr = startCol.Value
		if hasEnd {
			endExpr = endCol.Value
		}
		fromParam = fromTime.UTC().Format("2006-01-02T15:04:05.000000000Z")
		toParam = toTime.UTC().Format("2006-01-02T15:04:05.000000000Z")
	default:
		startExpr = normalizedDateRangeExpr(wsql, startCol, startRF)
		if hasEnd {
			endExpr = normalizedDateRangeExpr(wsql, endCol, endRF)
		}
		if wsql.IsPostgres() {
			fromParam = sqltype.NormalizeTime(fromTime)
			toParam = sqltype.NormalizeTime(toTime)
		} else {
			fromParam = sqltype.NormalizeTime(fromTime).Format("2006-01-02T15:04:05.000000Z")
			toParam = sqltype.NormalizeTime(toTime).Format("2006-01-02T15:04:05.000000Z")
		}
	}

	startValid := "(" + startCol.State + "=2)"
	if !hasEnd {
		pred := "(" + startValid + " AND (" + startExpr + ") >= ? AND (" + startExpr + ") < ?)"
		if in.IncludeUndated {
			pred = "(" + pred + " OR (NOT " + startValid + "))"
		}
		return pred, []any{fromParam, toParam}, nil
	}

	endValid := "(" + endCol.State + "=2)"
	effStart := "(CASE WHEN " + startValid + " THEN (" + startExpr + ") ELSE (" + endExpr + ") END)"
	effEnd := "(CASE WHEN " + endValid + " AND (NOT " + startValid + " OR (" + endExpr + ") >= (" + startExpr + ")) THEN (" + endExpr + ") ELSE " + effStart + " END)"
	pred := "((" + startValid + " OR " + endValid + ") AND " + effStart + " < ? AND " + effEnd + " >= ?)"
	if in.IncludeUndated {
		pred = "(" + pred + " OR (NOT " + startValid + " AND NOT " + endValid + "))"
	}
	return pred, []any{toParam, fromParam}, nil
}
