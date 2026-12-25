package workspace

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
)

const defaultWindowCellPreviewBytes = 512

// Window reads one offset-based viewport window in a single request with UTF-8 safe text preview
// truncation, single-pass linear byte-budget trimming (<= MaxRowBytes), and deduplicated refs.
// It never returns limit_exceeded for oversized rows; at least one preview row is always returned.
func (s *Service) Window(ctx context.Context, target, raw jsontext.Value) (model.RowsWindow, error) {
	var out model.RowsWindow
	principal, err := authorizeRead(ctx)
	if err != nil {
		return out, err
	}
	obj, err := closedObject(raw, "", "view filter sort joins fields dateRange offset limit cellPreviewBytes includeCount includeRefs includeMeta keys")
	if err != nil {
		return out, err
	}
	if v := obj["limit"]; v != nil {
		var n int
		if decode(v, &n) != nil || n < 1 {
			return out, invalid("Expected limit from 1 to 500")
		}
		if n > 500 {
			return out, model.WorkspaceLimit("query", "rows", n, 500)
		}
	}
	if v := obj["view"]; v != nil && (v.Kind() != '"' || string(v) == `""`) {
		return out, invalid("Expected nonempty view")
	}

	var req struct {
		readScope
		View             base.WorkspaceViewID `json:"view"`
		Sort             jsontext.Value       `json:"sort"`
		Joins            []jsontext.Value     `json:"joins"`
		Fields           []string             `json:"fields"`
		DateRange        jsontext.Value       `json:"dateRange"`
		Offset           int                  `json:"offset"`
		Limit            int                  `json:"limit"`
		CellPreviewBytes *int                 `json:"cellPreviewBytes"`
		IncludeCount     bool                 `json:"includeCount"`
		IncludeRefs      *bool                `json:"includeRefs"`
		IncludeMeta      bool                 `json:"includeMeta"`
		Keys             string               `json:"keys"`
	}
	if err := decode(raw, &req); err != nil {
		return out, err
	}
	if req.Offset < 0 {
		return out, invalid("Expected non-negative offset")
	}
	limit := req.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 500 {
		return out, model.WorkspaceLimit("query", "rows", limit, 500)
	}
	cellPreviewBytes := defaultWindowCellPreviewBytes
	if req.CellPreviewBytes != nil {
		if *req.CellPreviewBytes < 0 {
			return out, invalid("Expected non-negative cellPreviewBytes")
		}
		cellPreviewBytes = *req.CellPreviewBytes
	}
	includeRefs := true
	if req.IncludeRefs != nil {
		includeRefs = *req.IncludeRefs
	}
	keys, err := parseRowKeys(req.Keys)
	if err != nil {
		return out, err
	}

	err = s.tableRead(ctx, target, func(u *writeUnit, t *writeTable) error {
		out = model.RowsWindow{
			TableID:        t.ID(),
			DefinitionETag: t.ETag(),
			OptionsRev:     t.definition.OptionsRevision,
			Offset:         req.Offset,
			Items:          []model.TableRowValue{},
		}
		var viewFilter jsontext.Value
		var sorts []model.TableSort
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
			viewFilter, sorts = read.View.Filter, read.View.Sort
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
		sorts, orders, hasJoinedSort, err := buildScopedSorts(scope, sorts, "/sort", principal, u.SQL())
		if err != nil {
			return err
		}
		fieldIDs, err := selectedFields(t, req.Fields)
		if err != nil {
			return err
		}
		out.Fields = t.FieldHeaders(fieldIDs)

		where, args, bound, err := readWhereScoped(u, scope, req.readScope, viewFilter, principal)
		if err != nil {
			return err
		}
		if req.DateRange != nil {
			drSQL, drArgs, err := compileDateRangePredicate(req.DateRange, scope, u.SQL())
			if err != nil {
				return err
			}
			where += " AND (" + drSQL + ")"
			args = append(args, drArgs...)
		}
		joinsSQL := ""
		if len(scope.joins) > 0 {
			if hasJoinedSort {
				joinsSQL = scope.joinSQL()
			} else {
				where = "r.table_id = '" + string(t.ID()) + "' AND r.id IN (SELECT r.id FROM workspace_rows AS r " + scope.joinSQL() + " WHERE " + where + ")"
			}
		}

		if len(sorts) == 0 {
			orders = append(orders, pageOrder{expr: "r.position", kind: "position"})
		}
		orders = append(orders, pageOrder{expr: "r.id" + u.SQL().BinaryCollation(), kind: "id"})

		if req.IncludeCount {
			total, err := u.WorkspaceRowCountExtended(joinsSQL, where, args)
			if err != nil {
				return err
			}
			out.Total = &total
		}

		fixedStates, fixedEq := collectTopLevelFixedFields(bound, t.Snapshot)
		var rows []model.WorkspaceRow
		if hasJoinedSort {
			orderSelects, innerOrder, outerOrder := buildDeduplicatedOrderSQL(orders, u.SQL())
			rows, err = u.QueryWorkspaceRowsDeduplicated(joinsSQL, where, args, orderSelects, innerOrder, outerOrder, limit+1, req.Offset)
		} else {
			k := keyset{orders: orders}
			orderSQL := k.orderingFor(!u.SQL().IsPostgres() && len(scope.joins) == 0, fixedStates, fixedEq)
			rows, err = u.QueryWorkspaceRowsExtended(joinsSQL, where, args, orderSQL, limit+1, req.Offset)
		}
		if err != nil {
			return err
		}
		hasMoreDB := len(rows) > limit
		if hasMoreDB {
			rows = rows[:limit]
		}
		if len(rows) == 0 {
			out.HasMore = false
			return nil
		}

		p := s.projection(u, principal)
		refsArg := stringIDs(fieldIDs)
		keyMap := t.ValueKeys(fieldIDs, keys)
		textKeys := projectedTextFieldKeys(t, fieldIDs, keys)
		fieldsByID := make(map[base.WorkspaceFieldID]model.TableField, len(t.Definition().Fields))
		for _, f := range t.Definition().Fields {
			fieldsByID[f.ID] = f
		}
		selectedDefs := make([]model.TableField, 0, len(fieldIDs))
		for _, id := range fieldIDs {
			if f, ok := fieldsByID[id]; ok {
				selectedDefs = append(selectedDefs, f)
			}
		}

		baseSize, err := successBytes(out)
		if err != nil {
			return err
		}
		budget := max(table.MaxRowBytes-baseSize-64, 0)

		kept := make([]model.TableRowValue, 0, len(rows))
		rowSizes := make([]int, 0, len(rows))
		usedBytes := 0
		trimmedByBudget := false

		for i, row := range rows {
			v, _, err := t.ProjectRow(row, refsArg, req.IncludeMeta, keys, p)
			if err != nil {
				return err
			}
			if cellPreviewBytes > 0 && len(textKeys) > 0 {
				var cloned map[string]jsontext.Value
				var truncated []string
				for _, tk := range textKeys {
					rawCell, ok := v.Values[tk]
					if !ok || len(rawCell) <= cellPreviewBytes || rawCell.Kind() != '"' {
						continue
					}
					enc, isTrunc := truncateJSONStringToBytes(rawCell, cellPreviewBytes)
					if !isTrunc && len(enc) == len(rawCell) {
						continue
					}
					if cloned == nil {
						cloned = maps.Clone(v.Values)
					}
					cloned[tk] = enc
					if isTrunc {
						truncated = append(truncated, tk)
					}
				}
				if cloned != nil {
					v.Values = cloned
					v.TruncatedFields = truncated
				}
			}
			encodedRow, err := json.Marshal(v, base.LocalTimes)
			if err != nil {
				return err
			}
			rowBytes := len(encodedRow) + 1
			if i > 0 && usedBytes+rowBytes > budget {
				trimmedByBudget = true
				break
			}
			kept = append(kept, v)
			rowSizes = append(rowSizes, rowBytes)
			usedBytes += rowBytes
		}

		resolveWindowRefs := func(items []model.TableRowValue) (*model.WorkspaceRefs, error) {
			if !includeRefs || len(items) == 0 {
				return nil, nil
			}
			set := newRefSet()
			for i := range items {
				set.AddRowMeta(items[i].Meta)
				for _, f := range selectedDefs {
					set.AddCell(f, items[i].Values[keyMap[f.ID]])
				}
			}
			return p.Resolve(set)
		}

		assignFinal := func(items []model.TableRowValue, refs *model.WorkspaceRefs, trimmed bool) {
			out.Items = items
			out.Refs = refs
			out.HasMore = hasMoreDB || trimmed
			if out.HasMore {
				next := req.Offset + len(items)
				out.NextOffset = &next
			} else {
				out.NextOffset = nil
			}
		}

		refs, err := resolveWindowRefs(kept)
		if err != nil {
			return err
		}
		assignFinal(kept, refs, trimmedByBudget)

		totalSize, err := successBytes(out)
		if err != nil {
			return err
		}
		for totalSize > table.MaxRowBytes && len(kept) > 1 {
			excess := totalSize - table.MaxRowBytes
			dropBytes := 0
			cut := len(kept)
			for cut > 1 && dropBytes < excess {
				cut--
				dropBytes += rowSizes[cut]
			}
			kept = kept[:cut]
			rowSizes = rowSizes[:cut]
			trimmedByBudget = true
			refs, err = resolveWindowRefs(kept)
			if err != nil {
				return err
			}
			assignFinal(kept, refs, trimmedByBudget)
			totalSize, err = successBytes(out)
			if err != nil {
				return err
			}
		}
		if totalSize > table.MaxRowBytes && len(kept) == 1 {
			if len(textKeys) > 0 {
				fitted, ok, fitErr := fitRowsWithinMaxBytes(kept, textKeys, table.MaxRowBytes, func(cand []model.TableRowValue) (int, error) {
					trial := out
					trial.Items = cand
					return successBytes(trial)
				})
				if fitErr != nil {
					return fitErr
				}
				if ok {
					out.Items = fitted
					totalSize, err = successBytes(out)
					if err != nil {
						return err
					}
				}
			}
			if totalSize > table.MaxRowBytes && out.Refs != nil {
				out.Refs = nil
				out.RefsOmitted = true
				totalSize, err = successBytes(out)
				if err != nil {
					return err
				}
				if totalSize > table.MaxRowBytes && len(textKeys) > 0 {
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
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return model.RowsWindow{}, err
	}
	return out, nil
}
