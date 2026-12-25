package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/errors"
)

type readPage struct {
	After  string `json:"after,omitempty"`
	Before string `json:"before,omitempty"`
	Limit  int    `json:"limit,omitzero"`
}
type readScope struct {
	Filter jsontext.Value `json:"filter,omitzero"`
}

type pageOrder struct {
	expr   string
	prefix string
	kind   string
	desc   bool
	field  *model.TableFieldInfo
}

const (
	pageCursorVersionV2 = 2
	pageCursorVersion   = 3
)

type pageAnchor struct {
	Version      int                  `json:"v"`
	Table        base.WorkspaceNodeID `json:"table"`
	Definition   string               `json:"definition"`
	Digest       string               `json:"query"`
	CompactDef   string               `json:"-"`
	CompactQuery string               `json:"-"`
	Generation   *int64               `json:"generation,omitzero"`
	Values       []jsontext.Value     `json:"values"`
}

type compactPageAnchor struct {
	V int              `json:"v"`
	D string           `json:"d"`
	Q string           `json:"q"`
	G *int64           `json:"g,omitzero"`
	K []jsontext.Value `json:"k"`
}

type keyset struct {
	orders   []pageOrder
	start    compactPageAnchor
	anchor   []jsontext.Value
	backward bool
	limit    int
}

func compactDefTag(t *writeTable) string {
	sum := sha256.Sum256([]byte(t.ID()))
	return base64.RawURLEncoding.EncodeToString(sum[:5])[:6] + ":" + strconv.FormatInt(t.definition.Revision, 10)
}

func (c compactPageAnchor) encode() (string, error) {
	raw, err := json.Marshal([]any{c.V, c.D, c.Q, c.G, c.K})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeCompactPageAnchor(data []byte) (compactPageAnchor, bool) {
	var arr []jsontext.Value
	if decode(data, &arr) != nil || len(arr) != 5 {
		return compactPageAnchor{}, false
	}
	var c compactPageAnchor
	if decode(arr[0], &c.V) != nil || decode(arr[1], &c.D) != nil || decode(arr[2], &c.Q) != nil || decode(arr[4], &c.K) != nil {
		return compactPageAnchor{}, false
	}
	if arr[3].Kind() != 'n' {
		var g int64
		if decode(arr[3], &g) != nil {
			return compactPageAnchor{}, false
		}
		c.G = &g
	}
	return c, true
}

func compactQueryDigest(fullHex string) string {
	raw, err := hex.DecodeString(fullHex)
	if err != nil || len(raw) < 9 {
		sum := sha256.Sum256([]byte(fullHex))
		return base64.RawURLEncoding.EncodeToString(sum[:9])
	}
	return base64.RawURLEncoding.EncodeToString(raw[:9])
}

func fieldOrders(t *writeTable, sorts []model.TableSort, sql db.WorkspaceSQL) ([]pageOrder, error) {
	out := make([]pageOrder, 0, 2*len(sorts))
	for _, sort := range sorts {
		f, err := t.Field(sort.Field, "/sort")
		if err != nil {
			return nil, err
		}
		expr := sql.FieldColumn(f)
		kind := "string"
		switch f.Kind {
		case "checkbox":
			kind = "bool"
		case "number":
			kind = "number"
		case "select":
			kind = "rank"
		case "updatedAt", "createdAt":
			kind = "time"
		}
		value := pageOrder{expr: expr.Ordered, kind: kind, desc: sort.Desc, field: &f}
		if expr.Prefix {
			value.prefix = expr.Index
		}
		out = append(out, pageOrder{expr: expr.State, kind: "state", desc: sort.Desc, field: &f}, value)
	}
	return out, nil
}

func invalidCursor() error {
	return model.WorkspaceFailure("invalid_cursor", "Malformed workspace query cursor. Pass after_cursor verbatim, or restart with a larger limit or filter")
}
func (req readPage) cursor(t *writeTable) (*pageAnchor, error) {
	if req.After != "" && req.Before != "" {
		return nil, invalid("after and before are mutually exclusive")
	}
	rawAnchor := req.After
	isAfter := req.After != ""
	if req.Before != "" {
		rawAnchor = req.Before
	}
	if rawAnchor == "" {
		return nil, nil
	}
	anchor := strings.TrimSpace(rawAnchor)
	if anchor == "" {
		return nil, invalidCursor()
	}
	if isAfter && anchor == "END" {
		return nil, invalidCursor()
	}
	if anchor == "END" {
		return nil, nil
	}
	if len(anchor) > 8192 {
		return nil, invalidCursor()
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(anchor)
	if err != nil {
		return nil, invalidCursor()
	}
	if len(data) == 0 {
		return nil, invalidCursor()
	}
	if data[0] == '[' {
		compact, ok := decodeCompactPageAnchor(data)
		if !ok || compact.V != pageCursorVersion || compact.D == "" || len(compact.Q) != 12 || len(compact.K) == 0 {
			return nil, invalidCursor()
		}
		if qBytes, qErr := base64.RawURLEncoding.Strict().DecodeString(compact.Q); qErr != nil || len(qBytes) != 9 {
			return nil, invalidCursor()
		}
		if compact.D != compactDefTag(t) {
			return nil, model.WorkspaceFailure("cursor_stale", "Table or definition changed; restart the query")
		}
		return &pageAnchor{
			Version:      pageCursorVersion,
			CompactDef:   compact.D,
			CompactQuery: compact.Q,
			Generation:   compact.G,
			Values:       compact.K,
		}, nil
	}
	var cursor pageAnchor
	if decode(data, &cursor) != nil || cursor.Version != pageCursorVersionV2 || cursor.Table.Validate() != nil || cursor.Definition == "" || len(cursor.Digest) != 64 || len(cursor.Values) == 0 {
		return nil, invalidCursor()
	}
	if _, err := hex.DecodeString(cursor.Digest); err != nil {
		return nil, invalidCursor()
	}
	if cursor.Table != t.ID() || cursor.Definition != t.ETag() {
		return nil, model.WorkspaceFailure("cursor_stale", "Table or definition changed; restart the query")
	}
	return &cursor, nil
}

func startPage(t *writeTable, req readPage, cursor *pageAnchor, orders []pageOrder, meaning any, manual bool) (keyset, error) {
	out := keyset{orders: orders, backward: req.Before != "", limit: req.Limit}
	if out.limit == 0 {
		out.limit = 100
	}
	if out.limit < 1 || out.limit > 500 {
		return out, model.WorkspaceLimit("query", "rows", out.limit, 500)
	}
	dg, err := digest(meaning)
	if err != nil {
		return out, err
	}
	shortQ := compactQueryDigest(dg)
	out.start = compactPageAnchor{V: pageCursorVersion, D: compactDefTag(t), Q: shortQ}
	if manual {
		out.start.G = new(t.definition.OrderRevision)
	}
	if cursor == nil {
		return out, nil
	}
	if cursor.Version == pageCursorVersion {
		if cursor.CompactQuery != shortQ {
			return out, model.WorkspaceFailure("cursor_stale", "View or query changed; restart the query")
		}
	} else if cursor.Digest != dg {
		return out, model.WorkspaceFailure("cursor_stale", "View or query changed; restart the query")
	}
	if manual != (cursor.Generation != nil) {
		return out, invalidCursor()
	}
	if manual && *cursor.Generation != t.definition.OrderRevision {
		return out, model.WorkspaceFailure("cursor_stale", "manual order positions were renumbered; restart the query")
	}
	if len(orders) != len(cursor.Values) {
		return out, invalidCursor()
	}
	out.anchor = cursor.Values
	if _, _, err := out.seek(cursor.Values, false); err != nil {
		return out, err
	}
	return out, nil
}

func (o pageOrder) parameter(raw jsontext.Value) (any, error) {
	if raw.Kind() == 'n' && o.field != nil && o.kind != "state" {
		return nil, nil
	}
	var value any
	switch o.kind {
	case "state", "position", "rank":
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || o.kind == "state" && (n < 0 || n > 2) || o.kind == "rank" && (n < 0 || n >= int64(len(o.field.Config.Options))) {
			return nil, invalidCursor()
		}
		value = n
	case "number":
		var n float64
		if raw.Kind() != '0' || json.Unmarshal(raw, &n) != nil {
			return nil, invalidCursor()
		}
		value = n
	case "bool":
		if raw.Kind() != 't' && raw.Kind() != 'f' {
			return nil, invalidCursor()
		}
		value = raw.Kind() == 't'
	case "time":
		var stamp time.Time
		if json.Unmarshal(raw, &stamp) != nil {
			return nil, invalidCursor()
		}
		value = stamp
	default:
		var text string
		if raw.Kind() != '"' || json.Unmarshal(raw, &text) != nil || o.kind == "id" && base.WorkspaceRowID(text).Validate() != nil {
			return nil, invalidCursor()
		}
		value = text
	}
	return value, nil
}

func (k keyset) seek(boundary []jsontext.Value, before bool) (string, []any, error) {
	if boundary == nil {
		return "TRUE", nil, nil
	}
	if len(boundary) != len(k.orders) {
		return "", nil, invalidCursor()
	}
	if len(k.orders) == 2 && k.orders[0].kind == "position" {
		pos, err := k.orders[0].parameter(boundary[0])
		if err != nil {
			return "", nil, err
		}
		id, err := k.orders[1].parameter(boundary[1])
		if err != nil {
			return "", nil, err
		}
		op := ">"
		if before {
			op = "<"
		}
		return "(r.position," + k.orders[1].expr + ") " + op + " (?,?)", []any{pos, id}, nil
	}
	prefix := []string{}
	prefixArgs := []any{}
	parts := []string{}
	args := []any{}
	for index, o := range k.orders {
		v, err := o.parameter(boundary[index])
		if err != nil {
			return "", nil, err
		}
		if o.field != nil && o.kind != "state" && (string(boundary[index-1]) == "2") != (v != nil) {
			return "", nil, invalidCursor()
		}
		if v == nil {
			prefix = append(prefix, o.expr+" IS NULL")
			continue
		}
		op := ">"
		if o.desc != before {
			op = "<"
		}
		parts = append(parts, "("+strings.Join(append(slices.Clone(prefix), o.expr+" "+op+" ?"), " AND ")+")")
		args = append(args, prefixArgs...)
		args = append(args, v)
		prefix = append(prefix, o.expr+" = ?")
		prefixArgs = append(prefixArgs, v)
	}
	if len(parts) == 0 {
		return "FALSE", nil, nil
	}
	return "(" + strings.Join(parts, " OR ") + ")", args, nil
}

func (k keyset) ordering() string {
	return k.orderingFor(false, nil, nil)
}

func (k keyset) orderingFor(sqlite bool, fixedStates, fixedEq map[base.WorkspaceFieldID]bool) string {
	parts := make([]string, 0, len(k.orders))
	for _, o := range k.orders {
		if sqlite && o.field != nil {
			if o.kind == "state" && fixedStates[o.field.ID] {
				continue
			}
			if o.kind != "state" && fixedEq[o.field.ID] && o.prefix == "" {
				continue
			}
		}
		dir := " ASC"
		if o.desc != k.backward {
			dir = " DESC"
		}
		part := o.expr + dir
		if o.prefix != "" {
			part = o.prefix + dir + "," + part
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ",")
}

// collectTopLevelFixedFields walks only top-level AND conjunctions of bound filters to find
// fields whose presence state is guaranteed equal to 2 (or whose scalar value is fixed by eq).
func collectTopLevelFixedFields(raws []jsontext.Value, snap *table.Snapshot) (fixedStates, fixedEq map[base.WorkspaceFieldID]bool) {
	fixedStates = map[base.WorkspaceFieldID]bool{}
	fixedEq = map[base.WorkspaceFieldID]bool{}
	var walk func(jsontext.Value)
	walk = func(raw jsontext.Value) {
		if len(raw) == 0 || raw.Kind() != '{' {
			return
		}
		var ast filterAST
		if decode(raw, &ast) != nil {
			return
		}
		if ast.Op == "and" {
			for _, child := range ast.Args {
				walk(child)
			}
			return
		}
		if ast.Field == "" {
			return
		}
		f, err := snap.Field(ast.Field, "")
		if err != nil {
			return
		}
		switch ast.Op {
		case "eq", "is", "in", "lt", "lte", "gt", "gte", "range", "prefix", "contains":
			fixedStates[f.ID] = true
			if ast.Op == "eq" || ast.Op == "is" {
				if f.Kind != "select" {
					fixedEq[f.ID] = true
				}
			}
		}
	}
	for _, raw := range raws {
		walk(raw)
	}
	return fixedStates, fixedEq
}

func rowBoundary(t *writeTable, row model.WorkspaceRow, orders []pageOrder) ([]jsontext.Value, error) {
	out := make([]jsontext.Value, len(orders))
	var cells cells
	for i, o := range orders {
		var value any
		switch o.kind {
		case "position":
			value = row.Position
		case "id":
			value = row.ID
		default:
			if cells == nil {
				var err error
				cells, err = row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
				if err != nil {
					return nil, err
				}
			}
			raw, err := t.StoredCell(o.field.ID, cells, row)
			if err != nil {
				return nil, err
			}
			state := 2
			if raw == nil {
				state = 0
			} else if raw.Kind() == 'n' {
				state = 1
			}
			if o.kind == "state" {
				value = state
			} else if state == 2 {
				value = raw
				if o.kind == "rank" {
					var id base.WorkspaceOptionID
					if err := json.Unmarshal(raw, &id); err != nil {
						return nil, err
					}
					value = slices.IndexFunc(o.field.Config.Options, func(opt model.TableOption) bool { return opt.ID == id })
				}
			}
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		out[i] = raw
	}
	return out, nil
}

type moreState uint8

const (
	moreUnknown moreState = iota
	moreFalse
	moreTrue
)

func (k keyset) pagination(tx *db.WorkspaceTx, where string, args []any, positions [][]jsontext.Value, beforeState, afterState moreState) (base.Pagination, moreState, moreState, error) {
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
		if len(values) == 0 {
			continue
		}
		state := afterState
		if before {
			state = beforeState
		}
		var exists bool
		switch state {
		case moreTrue:
			exists = true
		case moreFalse:
			exists = false
		default:
			pred, params, err := k.seek(values, before)
			if err != nil {
				return page, beforeState, afterState, err
			}
			exists, err = tx.WorkspaceRowsExist(where+" AND "+pred, append(slices.Clone(args), params...))
			if err != nil {
				return page, beforeState, afterState, err
			}
			resolved := moreFalse
			if exists {
				resolved = moreTrue
			}
			if before {
				beforeState = resolved
			} else {
				afterState = resolved
			}
		}
		if !exists {
			continue
		}
		cur := k.start
		cur.K = values
		token, err := cur.encode()
		if err != nil {
			return page, beforeState, afterState, err
		}
		if len(token) > 8192 {
			return page, beforeState, afterState, model.WorkspaceLimit("cursor", "bytes", len(token), 8192)
		}
		if before {
			page.HasMoreBefore, page.BeforeCursor = true, token
		} else {
			page.HasMoreAfter, page.AfterCursor = true, token
		}
	}
	return page, beforeState, afterState, nil
}

func finishPageBounded[T any](tx *db.WorkspaceTx, k keyset, where string, args []any, items []T, positions [][]jsontext.Value, beforeState, afterState moreState, save func([]T, base.Pagination) any) error {
	if k.backward {
		slices.Reverse(items)
		slices.Reverse(positions)
	}
	if len(positions) == 0 {
		if len(k.anchor) > 0 {
			if k.backward {
				beforeState = moreFalse
			} else {
				afterState = moreFalse
			}
		}
	} else if k.backward {
		if len(k.anchor) == 0 {
			afterState = moreFalse
		}
		if beforeState == moreUnknown && len(positions) < k.limit {
			beforeState = moreFalse
		}
	} else {
		if len(k.anchor) == 0 {
			beforeState = moreFalse
		}
		if afterState == moreUnknown && len(positions) < k.limit {
			afterState = moreFalse
		}
	}
	for {
		var page base.Pagination
		var err error
		page, beforeState, afterState, err = k.pagination(tx, where, args, positions, beforeState, afterState)
		if err != nil {
			return err
		}
		size, err := successBytes(save(items, page))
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
}

func readWhere(u *writeUnit, t *writeTable, scope readScope, view jsontext.Value, principal *auth.Principal) (string, []any, []jsontext.Value, error) {
	var where strings.Builder
	where.WriteString("r.table_id = '" + string(t.ID()) + "'")
	args := []any{}
	bound := []jsontext.Value{}
	for index, raw := range []jsontext.Value{view, scope.Filter} {
		if raw == nil {
			continue
		}
		var leaf jsontext.Value
		pred, values, err := compilePredicate(raw, t.Snapshot, u, u.SQL(), index == 0, &leaf, principal)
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

func titleWhere(p *readProjection, t *writeTable, text, where string, args []any) (string, []any, error) {
	if text == "" {
		return where, args, nil
	}
	expr := "r.id"
	for _, f := range t.Fields() {
		if !f.Primary {
			continue
		}
		if f.Kind == "text" || f.Kind == "url" {
			expr = "COALESCE(NULLIF(" + p.SQL().FieldColumn(f).Value + ",''),r.id)"
			break
		}
		ids := []base.WorkspaceRowID{}
		after := ""
		for {
			rows, err := p.QueryWorkspaceRows(where+" AND r.id > ?", append(slices.Clone(args), after), "r.id", 256)
			if err != nil {
				return "", nil, err
			}
			if err := p.preloadTableRows(t, rows, []base.WorkspaceFieldID{f.ID}); err != nil {
				return "", nil, err
			}
			for _, row := range rows {
				title, err := t.Title(row, p)
				if err != nil {
					return "", nil, err
				}
				if strings.Contains(title, text) {
					ids = append(ids, row.ID)
				}
				after = string(row.ID)
			}
			if len(rows) < 256 {
				break
			}
		}
		raw, err := json.Marshal(ids)
		if err != nil {
			return "", nil, err
		}
		return where + " AND r.id IN (" + p.SQL().JSONStringArraySubquery() + ")", append(args, string(raw)), nil
	}
	return where + " AND " + p.SQL().SubstringPos(expr) + " > 0", append(args, text), nil
}

func validPageMembers(obj map[string]jsontext.Value) error {
	if v := obj["limit"]; v != nil {
		var n int
		if decode(v, &n) != nil || n < 1 {
			return invalid("Expected limit from 1 to 500")
		}
		if n > 500 {
			return model.WorkspaceLimit("query", "rows", n, 500)
		}
	}
	for _, key := range []string{"after", "before", "view"} {
		if v := obj[key]; v != nil && (v.Kind() != '"' || string(v) == `""`) {
			return invalid("Expected nonempty " + key)
		}
	}
	return nil
}

func (s *Service) Rows(ctx context.Context, target, raw jsontext.Value) (model.RowsPage, error) {
	var out model.RowsPage
	principal, err := authorizeRead(ctx)
	if err != nil {
		return out, err
	}
	obj, err := closedObject(raw, "", "view filter where sort joins fields after before limit includeMeta includeCount titleContains expand keys refs compact previewText")
	if err != nil {
		return out, err
	}
	if err = validPageMembers(obj); err != nil {
		return out, err
	}
	var req struct {
		readPage
		readScope
		View          base.WorkspaceViewID `json:"view"`
		Where         jsontext.Value       `json:"where"`
		Sort          jsontext.Value       `json:"sort"`
		Joins         []jsontext.Value     `json:"joins"`
		Fields        []string             `json:"fields"`
		IncludeMeta   bool                 `json:"includeMeta"`
		IncludeCount  bool                 `json:"includeCount"`
		TitleContains string               `json:"titleContains"`
		Expand        []jsontext.Value     `json:"expand"`
		Keys          string               `json:"keys"`
		Refs          *bool                `json:"refs"`
		Compact       bool                 `json:"compact"`
		PreviewText   bool                 `json:"previewText"`
	}
	if err := decode(raw, &req); err != nil {
		return out, err
	}
	keys, err := parseRowKeys(req.Keys)
	if err != nil {
		return out, err
	}
	includeRefs := !req.Compact
	if req.Refs != nil {
		includeRefs = *req.Refs
	}
	err = s.tableRead(ctx, target, func(u *writeUnit, t *writeTable) error {
		cursor, err := req.cursor(t)
		if err != nil {
			return err
		}
		out = model.RowsPage{Kind: "rows", TableID: t.ID(), DefinitionETag: t.ETag(), OptionsRev: t.definition.OptionsRevision}
		var filter jsontext.Value
		var sorts []model.TableSort
		if req.Where != nil {
			if req.Filter != nil {
				return invalid("Use where or filter, not both")
			}
			req.Filter, err = WherePredicate(t.Snapshot, req.Where)
			if err != nil {
				return err
			}
		}
		fieldsOmitted := req.Fields == nil
		if req.View != "" {
			v, err := u.TableView(t.ID(), req.View)
			if err != nil {
				return err
			}
			read, err := viewRead(u, t, v)
			if err != nil {
				return err
			}
			if read.Status != "ready" {
				return model.WorkspaceFailure("view_needs_repair", "Repair this view's filter or sort before running it")
			}
			out.ViewID, out.ViewETag, out.QueryRev = v.ID, v.ETag(), v.QueryTag()
			filter, sorts = read.View.Filter, read.View.Sort
			if req.Fields == nil {
				req.Fields = []string{}
				for _, id := range read.View.FieldOrder {
					if !slices.Contains(read.View.Hidden, id) {
						req.Fields = append(req.Fields, string(id))
					}
				}
			}
		}
		scope, err := parseJoins(u, t, req.Joins)
		if err != nil {
			return err
		}
		if req.Sort != nil {
			sorts, err = parseSort(req.Sort)
			if err != nil {
				return err
			}
		}
		var orders []pageOrder
		hasJoinedSort := false
		if len(scope.joins) == 0 {
			sorts, err = boundOrder(t.Snapshot, sorts, "/sort")
			if err != nil {
				return err
			}
			if partialChannelPrincipal(principal) {
				for _, sort := range sorts {
					f, err := t.Field(sort.Field, "/sort")
					if err != nil {
						return err
					}
					if isChannelScopedField(f.Kind) {
						return errors.ErrPermissionDenied.New("Sorting by channel-scoped fields requires administrator or all-channel access")
					}
				}
			}
			orders, err = fieldOrders(t, sorts, u.SQL())
			if err != nil {
				return err
			}
		} else {
			sorts, orders, hasJoinedSort, err = buildScopedSorts(scope, sorts, "/sort", principal, u.SQL())
			if err != nil {
				return err
			}
		}
		fieldIDs, err := selectedFields(t, req.Fields)
		if err != nil {
			return err
		}
		out.Fields = t.FieldHeaders(fieldIDs)
		expand, err := expansions(u, t, fieldIDs, req.Expand)
		if err != nil {
			return err
		}
		where, args, bound, err := readWhereScoped(u, scope, req.readScope, filter, principal)
		if err != nil {
			return err
		}
		joinsSQL := ""
		if len(scope.joins) > 0 {
			if hasJoinedSort {
				joinsSQL = scope.joinSQL()
			} else {
				where = "r.table_id = '" + string(t.ID()) + "' AND r.id IN (SELECT r.id FROM workspace_rows AS r " + scope.joinSQL() + " WHERE " + where + ")"
			}
		}
		p := s.projection(u, principal)
		where, args, err = titleWhere(p, t, req.TitleContains, where, args)
		if err != nil {
			return err
		}
		if len(sorts) == 0 {
			orders = append(orders, pageOrder{expr: "r.position", kind: "position"})
		}
		orders = append(orders, pageOrder{expr: "r.id" + u.SQL().BinaryCollation(), kind: "id"})
		cursorFields := fieldIDs
		if req.View != "" && fieldsOmitted {
			cursorFields = nil
		}
		queryParts := []any{"rows", t.ETag(), out.ViewID, out.QueryRev, bound, sorts, cursorFields, expand, req.IncludeMeta, req.TitleContains, keys, includeRefs, req.Compact}
		if req.PreviewText {
			queryParts = append(queryParts, true)
		}
		if len(scope.joins) > 0 {
			queryParts = append(queryParts, scope.canonicalSpec())
		}
		if hasJoinedSort && (req.After != "" || req.Before != "") {
			return invalid("Cursor pagination is not supported when sorting by joined fields; use rows/window with offset")
		}
		k, err := startPage(t, req.readPage, cursor, orders, queryParts, len(sorts) == 0)
		if err != nil {
			return err
		}
		if req.IncludeCount {
			total, err := u.WorkspaceRowCountExtended(joinsSQL, where, args)
			if err != nil {
				return err
			}
			out.Total = &total
		}
		pred, params, err := k.seek(k.anchor, k.backward)
		if err != nil {
			return err
		}
		fixedStates, fixedEq := collectTopLevelFixedFields(bound, t.Snapshot)
		var rows []model.WorkspaceRow
		if hasJoinedSort {
			orderSelects, innerOrder, outerOrder := buildDeduplicatedOrderSQL(orders, u.SQL())
			rows, err = u.QueryWorkspaceRowsDeduplicated(joinsSQL, where+" AND "+pred, append(slices.Clone(args), params...), orderSelects, innerOrder, outerOrder, k.limit+1, 0)
		} else {
			orderSQL := k.orderingFor(!u.SQL().IsPostgres() && len(scope.joins) == 0, fixedStates, fixedEq)
			rows, err = u.QueryWorkspaceRowsExtended(joinsSQL, where+" AND "+pred, append(slices.Clone(args), params...), orderSQL, k.limit+1, 0)
		}
		if err != nil {
			return err
		}
		hasMoreScan := len(rows) > k.limit
		if hasMoreScan {
			rows = rows[:k.limit]
		}
		items, resolvedRefs, buildRefs, err := p.project(t, rows, fieldIDs, req.IncludeMeta, keys, includeRefs, expand, false, req.Compact)
		if err != nil {
			return err
		}
		if len(items) < len(rows) {
			hasMoreScan = true
		}
		if hasJoinedSort {
			out.Items = items
			out.Refs = resolvedRefs
			out.Pagination = base.Pagination{HasMoreAfter: hasMoreScan}
			return nil
		}
		scanState := moreFalse
		if hasMoreScan {
			scanState = moreTrue
		}
		beforeState, afterState := moreUnknown, scanState
		if k.backward {
			beforeState, afterState = scanState, moreUnknown
		}
		positions := make([][]jsontext.Value, len(items))
		for i, row := range rows[:len(items)] {
			positions[i], err = rowBoundary(t, row, orders)
			if err != nil {
				return err
			}
		}
		err = finishPageBounded(u.WorkspaceTx, k, where, args, items, positions, beforeState, afterState, func(kept []model.TableRowValue, page base.Pagination) any {
			out.Items, out.Pagination = kept, page
			if len(kept) == len(items) {
				out.Refs = resolvedRefs
			} else if includeRefs {
				if trimmedRefs, refErr := buildRefs(kept); refErr == nil {
					out.Refs = trimmedRefs
				}
			}
			return out
		})
		if err != nil && req.PreviewText && len(out.Items) == 1 {
			if problem := business(err); problem != nil && problem.Code == "limit_exceeded" && problem.Layer == "query" && problem.Unit == "bytes" {
				textKeys := projectedTextFieldKeys(t, fieldIDs, keys)
				fitted, ok, fitErr := fitRowsWithinMaxBytes(out.Items, textKeys, table.MaxRowBytes, func(cand []model.TableRowValue) (int, error) {
					trial := out
					trial.Items = cand
					return successBytes(trial)
				})
				if fitErr != nil {
					return fitErr
				}
				if ok {
					out.Items = fitted
					return nil
				}
			}
		}
		return err
	})
	if err != nil {
		return model.RowsPage{}, err
	}
	return out, nil
}
