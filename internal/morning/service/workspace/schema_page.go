package workspace

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

func schemaName(s string) string {
	if s == "" || strings.ContainsAny(s, `#()[],:=—"\`) || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		raw, _ := json.Marshal(s)
		return string(raw)
	}
	return s
}

func schemaLine(field model.TableFieldInfo) string {
	var line strings.Builder
	fmt.Fprintf(&line, "%s #%s : %s", schemaName(field.Name), field.ID, field.Kind)
	var config []string
	if f := field.Config; f.Format != "" {
		config = append(config, f.Format)
		if f.Decimals != nil {
			config = append(config, string(f.Decimals))
		}
		if f.Currency != "" {
			config = append(config, f.Currency)
		}
	}
	if field.Config.WithTime {
		config = append(config, "withTime", field.Config.Timezone)
	}
	if field.Config.Table != "" {
		config = append(config, string(field.Config.Table))
	}
	if field.Config.Multiple {
		config = append(config, "multiple")
	}
	if len(config) > 0 {
		fmt.Fprintf(&line, "(%s)", strings.Join(config, ","))
	}
	if field.Primary {
		line.WriteString(" primary")
	}
	if !field.Writable {
		line.WriteString(" readonly")
	}
	if len(field.Config.Options) > 0 {
		line.WriteString(" options: ")
		for i, o := range field.Config.Options {
			if i > 0 {
				line.WriteString(", ")
			}
			fmt.Fprintf(&line, "%s#%s", schemaName(o.Name), o.ID)
		}
	}
	if page := field.OptionsPage; page != nil && (page.Offset > 0 || !page.Complete) {
		if len(field.Config.Options) > 0 {
			fmt.Fprintf(&line, " Showing options %d…%d of %d", page.Offset+1, page.Offset+len(field.Config.Options), page.Total)
		} else {
			fmt.Fprintf(&line, " Showing 0 of %d options; read the full definition", page.Total)
		}
	}
	if field.Description != "" {
		fmt.Fprintf(&line, " —%s", schemaName(field.Description))
	}
	return line.String()
}

// TableSchema pages the actual encoded text and metadata of one definition snapshot.
func (s *Service) TableSchema(ctx context.Context, target, raw jsontext.Value) (model.SchemaPage, error) {
	var page model.SchemaPage
	principal, err := authorizeRead(ctx)
	if err != nil {
		return page, err
	}
	if _, err := closedObject(raw, "", "fields view cursor full includeSample"); err != nil {
		return page, err
	}
	var req struct {
		Fields        []string             `json:"fields"`
		View          base.WorkspaceViewID `json:"view"`
		Cursor        string               `json:"cursor"`
		Full          bool                 `json:"full"`
		IncludeSample int                  `json:"includeSample"`
	}
	if err := decode(raw, &req); err != nil {
		return page, err
	}
	if req.IncludeSample < 0 || req.IncludeSample > 5 {
		return page, invalid("Expected includeSample from 0 to 5")
	}
	if req.Full && (len(req.Fields) != 1 || req.Cursor != "") {
		return page, invalid("full requires one selected field and no cursor")
	}
	err = s.tableRead(ctx, target, func(u *writeUnit, t *writeTable) error {
		node, err := u.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: t.ID()}})
		if err != nil {
			return err
		}
		location, err := u.Path(node)
		if err != nil {
			return err
		}
		counts, err := u.WorkspaceNodeItemCounts(nil, []base.WorkspaceNodeID{t.ID()})
		if err != nil {
			return err
		}
		description := node.Description
		if description != "" {
			description = redactChannelText(s.redactionKey, principal, description)
		}
		definition := t.Definition()
		page.Table = model.SchemaTable{
			ID:             t.ID(),
			Path:           location,
			Name:           node.Name,
			Description:    description,
			RowCount:       counts[t.ID()],
			DefinitionETag: t.ETag(),
			TableETag:      db.WorkspaceETag(node),
		}
		names := map[base.WorkspaceFieldID]string{}
		primary := "none"
		for _, f := range definition.Fields {
			names[f.ID] = schemaName(f.Name) + "#" + string(f.ID)
			if f.Primary {
				page.Table.Primary = new(f.ID)
				primary = names[f.ID]
			}
		}
		ids, err := selectedFields(t, req.Fields)
		if err != nil {
			return err
		}
		if req.View != "" {
			stored, err := u.TableView(t.ID(), req.View)
			if err != nil {
				return err
			}
			v, err := viewRead(u, t, stored)
			if err != nil {
				return err
			}
			if !req.Full {
				page.View = &v
			}
		}
		if req.Full {
			f, err := t.Field(string(ids[0]), "/fields/0")
			page.Fields = []model.TableFieldInfo{f}
			page.Complete = true
			return err
		}
		views, err := viewSummaries(u, t)
		if err != nil {
			return err
		}
		meaning, err := digest([]any{t.ID(), t.ETag(), ids, req.View, views})
		if err != nil {
			return err
		}
		pos := model.SchemaPosition{Meaning: meaning}
		if req.Cursor != "" {
			if len(req.Cursor) > 8192 {
				return invalidCursor()
			}
			decoded, e := base64.RawURLEncoding.DecodeString(req.Cursor)
			pos = model.SchemaPosition{}
			if e != nil || decode(decoded, &pos) != nil || pos.Meaning == "" || pos.Field < 0 || pos.View < 0 || pos.Option < 0 || pos.Cursor() != req.Cursor {
				return invalidCursor()
			}
			if len(ids) == 1 && req.View == "" && pos.Option > 0 && pos == model.OptionPosition(t.ID(), ids[0], t.ETag(), pos.Option) {
				pos.Meaning = meaning
			}
			if pos.Meaning != meaning {
				return model.WorkspaceFailure("cursor_stale", "Definition or selected views changed; restart the description")
			}
			if pos.Field > len(ids) || pos.View > len(views) || pos.Field == len(ids) && pos.Option != 0 {
				return invalidCursor()
			}
		}
		page.Text = fmt.Sprintf("%s (%s) primary=%s", schemaName(location), t.ID(), primary)
		page.Fields = []model.TableFieldInfo{}
		page.Views = new([]model.QView{})
		const maxPage = 32 << 10
		const targetPage = 8 << 10
		finish := func(next model.SchemaPosition) {
			page.Complete = next.Field == len(ids) && next.View == len(views)
			page.NextCursor = ""
			if !page.Complete {
				page.NextCursor = next.Cursor()
			}
		}
		size := func() int { encoded, _ := json.Marshal(page); return len(encoded) }
		finish(pos)
		if n := size(); n > maxPage {
			return schemaLimit(t.ID(), n, maxPage)
		}
		for pos.Field < len(ids) {
			field, err := t.Field(string(ids[pos.Field]), "/fields")
			if err != nil {
				return err
			}
			options := field.Config.Options
			offset := pos.Option
			if offset > len(options) {
				return invalidCursor()
			}
			remaining := len(options) - offset
			prefix := page.Text
			candidate := func(count int) (model.SchemaPosition, int) {
				next := pos
				f := field
				next.Option += count
				if next.Option == len(options) {
					next.Field++
					next.Option = 0
				}
				if count != len(options) {
					f.Config.Options = options[offset : offset+count]
					f.OptionsPage = &model.TableOptionsPage{Offset: offset, Total: len(options), Complete: offset+count == len(options)}
					if !f.OptionsPage.Complete {
						f.OptionsPage.NextCursor = next.Cursor()
					}
				}
				page.Fields = append(page.Fields, f)
				page.Text = prefix + "\n" + schemaLine(f)
				finish(next)
				return next, size()
			}
			reset := func() { page.Fields = page.Fields[:len(page.Fields)-1]; page.Text = prefix; finish(pos) }
			next, n := candidate(remaining)
			if n <= maxPage {
				pos = next
				if n >= targetPage {
					return nil
				}
				continue
			}
			reset()
			if len(page.Fields) > 0 {
				return nil
			}
			count := sort.Search(remaining+1, func(k int) bool { _, n := candidate(k); reset(); return n > maxPage }) - 1
			if count > 0 {
				candidate(count)
				return nil
			}
			if remaining == 0 {
				return schemaLimit(t.ID(), n, maxPage)
			}
			field.Config.Options = []model.TableOption{}
			field.OptionsPage = &model.TableOptionsPage{Offset: offset, Total: len(options), DetailsRef: "/api/v1/workspace/tables/" + string(t.ID())}
			page.Fields = append(page.Fields, field)
			page.Text = prefix + "\n" + schemaLine(field)
			pos.Field++
			pos.Option = 0
			finish(pos)
			page.Complete = false
			if n = size(); n > maxPage {
				return schemaLimit(t.ID(), n, maxPage)
			}
			return nil
		}
		for pos.View < len(views) {
			*page.Views = append(*page.Views, views[pos.View])
			pos.View++
			finish(pos)
			if n := size(); n > maxPage {
				*page.Views = slices.Delete(*page.Views, len(*page.Views)-1, len(*page.Views))
				pos.View--
				finish(pos)
				if len(page.Fields) == 0 && len(*page.Views) == 0 {
					return schemaLimit(t.ID(), n, maxPage)
				}
				break
			}
			if size() >= targetPage {
				break
			}
		}
		return nil
	})
	const maxPage = 32 << 10
	if err == nil && req.IncludeSample > 0 && req.Cursor == "" && !req.Full && len(page.Fields) > 0 {
		sampleFieldIDs := make([]string, 0, len(page.Fields))
		seenFields := make(map[base.WorkspaceFieldID]bool, len(page.Fields))
		for _, f := range page.Fields {
			if seenFields[f.ID] {
				continue
			}
			seenFields[f.ID] = true
			sampleFieldIDs = append(sampleFieldIDs, string(f.ID))
		}
		sampleBody := map[string]any{
			"limit":       req.IncludeSample,
			"keys":        "name",
			"includeRefs": false,
			"fields":      sampleFieldIDs,
		}
		if req.View != "" {
			sampleBody["view"] = req.View
		}
		if sampleRaw, mErr := json.Marshal(sampleBody); mErr == nil {
			if win, wErr := s.Window(ctx, target, sampleRaw); wErr == nil && len(win.Items) > 0 {
				pageSize := func() int {
					encoded, _ := json.Marshal(page)
					return len(encoded)
				}
				fieldNames := make([]string, 0, len(page.Fields))
				seenNames := make(map[string]bool, len(page.Fields))
				for _, f := range page.Fields {
					if seenNames[f.Name] {
						continue
					}
					seenNames[f.Name] = true
					fieldNames = append(fieldNames, f.Name)
				}
				for _, row := range win.Items {
					page.SampleRows = append(page.SampleRows, row)
					if pageSize() <= maxPage {
						continue
					}
					page.SampleRows = page.SampleRows[:len(page.SampleRows)-1]
					if len(page.SampleRows) == 0 {
						trimmed := trimSampleRowToBudget(row, fieldNames, func(candidate model.TableRowValue) bool {
							page.SampleRows = []model.TableRowValue{candidate}
							ok := pageSize() <= maxPage
							page.SampleRows = nil
							return ok
						})
						if trimmed != nil {
							page.SampleRows = []model.TableRowValue{*trimmed}
						}
					}
					break
				}
			}
		}
	}
	return page, err
}

func trimSampleRowToBudget(row model.TableRowValue, orderedKeys []string, fits func(model.TableRowValue) bool) *model.TableRowValue {
	for keep := len(orderedKeys) - 1; keep >= 1; keep-- {
		allowed := make(map[string]bool, keep)
		for _, k := range orderedKeys[:keep] {
			allowed[k] = true
		}
		values := make(map[string]jsontext.Value, keep)
		for k, v := range row.Values {
			if allowed[k] {
				values[k] = v
			}
		}
		var truncated []string
		for _, tf := range row.TruncatedFields {
			if allowed[tf] {
				truncated = append(truncated, tf)
			}
		}
		candidate := model.TableRowValue{
			RowID:           row.RowID,
			ETag:            row.ETag,
			Values:          values,
			TruncatedFields: truncated,
			Meta:            row.Meta,
		}
		if fits(candidate) {
			return &candidate
		}
	}
	return nil
}

func schemaLimit(id base.WorkspaceNodeID, actual, limit int) error {
	failure := model.WorkspaceLimit("schema", "bytes", actual, limit)
	failure.TableID = id
	failure.Hint = "Read the complete definition at /api/v1/workspace/tables/" + string(id)
	return failure
}

func (s *Service) OutputSchema(ctx context.Context, target jsontext.Value, fields []string, tag string, createOptions bool) (model.TableOutputSchema, error) {
	var result model.TableOutputSchema
	if _, err := authorizeRead(ctx); err != nil {
		return result, err
	}
	err := s.tableRead(ctx, target, func(_ *writeUnit, t *writeTable) error {
		var err error
		result, err = t.OutputSchema(fields, tag, createOptions)
		return err
	})
	return result, err
}
