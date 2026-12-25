package table

import (
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

var (
	recordPageModes          = []string{"side_peek", "center_modal", "full_page"}
	recordPagePresets        = []string{"single_column", "two_column", "doc_first", "grouped"}
	recordPageTitleSizes     = []string{"default", "large"}
	recordPageSecTitleSizes  = []string{"sm", "md", "lg"}
	recordPageDirections     = []string{"vertical", "horizontal"}
	recordPageAligns         = []string{"left", "stretch"}
	recordPageLabelPositions = []string{"side", "top"}
	recordPageTones          = []string{"none", "muted", "blue", "warm"}
)

func cleanOptionalTitle(text string) (string, bool) {
	if !utf8.ValidString(text) || strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return "", false
	}
	return norm.NFC.String(strings.TrimSpace(text)), true
}

func nextSectionID(used map[string]bool) string {
	for n := 1; ; n++ {
		candidate := "sec_" + strconv.Itoa(n)
		if !used[candidate] {
			return candidate
		}
	}
}

func validateRecordPageEnum(val string, allowed []string, at jsontext.Pointer) error {
	if val == "" || slices.Contains(allowed, val) {
		return nil
	}
	d := diagnostic("invalid_config", "Expected one of "+strings.Join(allowed, ", "), at)
	d.Expected = strings.Join(allowed, ", ")
	return d
}

func (s *Snapshot) compileRecordPage(in *recordPageInput, legacy *legacyRecordPageFields) (*model.RecordPageConfig, error) {
	if in == nil {
		return nil, nil
	}
	basePtr := jsontext.Pointer("/recordPage")
	if err := validateRecordPageEnum(in.Mode, recordPageModes, basePtr.AppendToken("mode")); err != nil {
		return nil, err
	}
	if err := validateRecordPageEnum(in.Preset, recordPagePresets, basePtr.AppendToken("preset")); err != nil {
		return nil, err
	}
	if err := validateRecordPageEnum(in.TitleSize, recordPageTitleSizes, basePtr.AppendToken("titleSize")); err != nil {
		return nil, err
	}
	if len(in.Sections) > MaxRecordPageSections {
		return nil, exceeded(basePtr.AppendToken("sections"), "definition", "sections", "Too many record page sections", len(in.Sections), MaxRecordPageSections)
	}
	titleSize := in.TitleSize
	if titleSize == "" {
		titleSize = "default"
	}
	out := &model.RecordPageConfig{
		Mode:             in.Mode,
		Preset:           in.Preset,
		TitleSize:        titleSize,
		FollowViewHidden: in.FollowViewHidden,
	}
	if in.TitleFieldID != "" {
		f, err := s.resolve(in.TitleFieldID, basePtr.AppendToken("titleFieldID"))
		if err != nil {
			return nil, err
		}
		out.TitleFieldID = f.ID
	}
	if in.ShowBacklinks != nil {
		out.ShowBacklinks = new(*in.ShowBacklinks)
	}
	if in.ShowPlugins != nil {
		out.ShowPlugins = new(*in.ShowPlugins)
	} else if legacy != nil && legacy.ShowPluginPanels != nil {
		out.ShowPlugins = new(*legacy.ShowPluginPanels)
	}
	seen := map[base.WorkspaceFieldID]bool{}
	usedIDs := map[string]bool{}
	if len(in.Sections) > 0 {
		out.Sections = make([]model.RecordPageSection, 0, len(in.Sections))
		sectionIDs := map[string]bool{}
		for _, sec := range in.Sections {
			if rawID, ok := cleanName(sec.ID); ok {
				sectionIDs[rawID] = false
			}
		}
		for i, sec := range in.Sections {
			at := basePtr.AppendToken("sections").AppendToken(strconv.Itoa(i))
			var secID string
			if strings.TrimSpace(sec.ID) == "" {
				secID = nextSectionID(usedIDs)
				for _, exists := sectionIDs[secID]; exists; _, exists = sectionIDs[secID] {
					usedIDs[secID] = true
					secID = nextSectionID(usedIDs)
				}
			} else {
				var ok bool
				secID, ok = cleanName(sec.ID)
				if !ok || usedIDs[secID] {
					return nil, diagnostic("invalid_config", "Expected a unique nonempty section id", at.AppendToken("id"))
				}
			}
			usedIDs[secID] = true

			title, ok := cleanOptionalTitle(sec.Title)
			if !ok {
				return nil, diagnostic("invalid_config", "Expected valid UTF-8 without control characters for section title", at.AppendToken("title"))
			}
			if err := validateRecordPageEnum(sec.TitleSize, recordPageSecTitleSizes, at.AppendToken("titleSize")); err != nil {
				return nil, err
			}
			if err := validateRecordPageEnum(sec.Direction, recordPageDirections, at.AppendToken("direction")); err != nil {
				return nil, err
			}
			if err := validateRecordPageEnum(sec.Align, recordPageAligns, at.AppendToken("align")); err != nil {
				return nil, err
			}
			if err := validateRecordPageEnum(sec.LabelPosition, recordPageLabelPositions, at.AppendToken("labelPosition")); err != nil {
				return nil, err
			}
			if err := validateRecordPageEnum(sec.Tone, recordPageTones, at.AppendToken("tone")); err != nil {
				return nil, err
			}
			if sec.Columns != 0 && sec.Columns != 1 && sec.Columns != 2 {
				return nil, diagnostic("invalid_config", "Record page section columns must be 1 or 2", at.AppendToken("columns"))
			}

			direction := sec.Direction
			if direction == "" {
				direction = "vertical"
			}
			columns := sec.Columns
			if columns == 0 || direction == "horizontal" {
				columns = 1
			}
			align := sec.Align
			if direction == "horizontal" {
				if align == "" {
					align = "left"
				}
			} else {
				align = ""
			}
			titleSize := sec.TitleSize
			if titleSize == "" {
				titleSize = "md"
			}
			labelPosition := sec.LabelPosition
			if labelPosition == "" {
				labelPosition = "side"
			}
			tone := sec.Tone
			if tone == "" {
				tone = "none"
			}
			showTitle := title != ""
			if sec.ShowTitle != nil {
				showTitle = *sec.ShowTitle
			}
			collapsed := sec.Collapsed
			if !showTitle || title == "" {
				collapsed = false
			}
			showFieldName := true
			if sec.ShowFieldName != nil {
				showFieldName = *sec.ShowFieldName
			}
			showFieldIcon := true
			if sec.ShowFieldIcon != nil {
				showFieldIcon = *sec.ShowFieldIcon
			}

			fieldIDs := make([]base.WorkspaceFieldID, 0, len(sec.FieldIDs))
			for j, ref := range sec.FieldIDs {
				fAt := at.AppendToken("fieldIDs").AppendToken(strconv.Itoa(j))
				f, err := s.resolve(ref, fAt)
				if err != nil {
					return nil, err
				}
				if seen[f.ID] {
					continue
				}
				seen[f.ID] = true
				fieldIDs = append(fieldIDs, f.ID)
			}
			out.Sections = append(out.Sections, model.RecordPageSection{
				ID:            secID,
				Title:         title,
				ShowTitle:     new(showTitle),
				TitleSize:     titleSize,
				Direction:     direction,
				Align:         align,
				Columns:       columns,
				LabelPosition: labelPosition,
				ShowFieldName: new(showFieldName),
				ShowFieldIcon: new(showFieldIcon),
				Tone:          tone,
				Bordered:      sec.Bordered,
				Collapsed:     collapsed,
				FieldIDs:      fieldIDs,
			})
		}
	}
	if legacy != nil {
		if len(legacy.HeaderFieldIDs) > 0 && len(out.Sections) < MaxRecordPageSections {
			headerIDs := make([]base.WorkspaceFieldID, 0, len(legacy.HeaderFieldIDs))
			for _, ref := range legacy.HeaderFieldIDs {
				f, err := s.resolve(ref, basePtr.AppendToken("headerFieldIDs"))
				if err != nil || seen[f.ID] {
					continue
				}
				seen[f.ID] = true
				headerIDs = append(headerIDs, f.ID)
			}
			if len(headerIDs) > 0 {
				secID := nextSectionID(usedIDs)
				usedIDs[secID] = true
				headerSec := model.RecordPageSection{
					ID:            secID,
					Title:         "",
					ShowTitle:     new(false),
					TitleSize:     "md",
					Direction:     "horizontal",
					Align:         "left",
					Columns:       1,
					LabelPosition: "side",
					ShowFieldName: new(true),
					ShowFieldIcon: new(true),
					Tone:          "none",
					Bordered:      false,
					Collapsed:     false,
					FieldIDs:      headerIDs,
				}
				out.Sections = append([]model.RecordPageSection{headerSec}, out.Sections...)
			}
		}
		if legacy.BodyFieldID != "" && len(out.Sections) < MaxRecordPageSections {
			if f, err := s.resolve(legacy.BodyFieldID, basePtr.AppendToken("bodyFieldID")); err == nil && !seen[f.ID] {
				seen[f.ID] = true
				secID := nextSectionID(usedIDs)
				usedIDs[secID] = true
				out.Sections = append(out.Sections, model.RecordPageSection{
					ID:            secID,
					Title:         "",
					ShowTitle:     new(false),
					TitleSize:     "md",
					Direction:     "vertical",
					Align:         "",
					Columns:       1,
					LabelPosition: "top",
					ShowFieldName: new(true),
					ShowFieldIcon: new(true),
					Tone:          "none",
					Bordered:      false,
					Collapsed:     false,
					FieldIDs:      []base.WorkspaceFieldID{f.ID},
				})
			}
		}
	}
	return out, nil
}

// SanitizeRecordPage deterministically heals a table's RecordPageConfig after field deletion
// or section normalization.
func SanitizeRecordPage(def *model.TableDefinition) {
	if def == nil || def.RecordPage == nil {
		return
	}
	rp := def.RecordPage
	byID := make(map[base.WorkspaceFieldID]model.TableField, len(def.Fields))
	for _, f := range def.Fields {
		byID[f.ID] = f
	}
	if rp.TitleFieldID != "" {
		if _, ok := byID[rp.TitleFieldID]; !ok {
			rp.TitleFieldID = ""
		}
	}
	if rp.TitleSize == "" {
		rp.TitleSize = "default"
	}
	seen := map[base.WorkspaceFieldID]bool{}
	usedIDs := map[string]bool{}
	for i := range rp.Sections {
		sec := &rp.Sections[i]
		sec.Title = strings.TrimSpace(sec.Title)
		if sec.ID == "" || usedIDs[sec.ID] {
			sec.ID = nextSectionID(usedIDs)
		}
		usedIDs[sec.ID] = true
		if sec.Direction == "" {
			sec.Direction = "vertical"
		}
		if sec.Direction == "horizontal" {
			sec.Columns = 1
			if sec.Align == "" {
				sec.Align = "left"
			}
		} else {
			sec.Align = ""
			if sec.Columns != 1 && sec.Columns != 2 {
				sec.Columns = 1
			}
		}
		if sec.TitleSize == "" {
			sec.TitleSize = "md"
		}
		if sec.LabelPosition == "" {
			sec.LabelPosition = "side"
		}
		if sec.Tone == "" {
			sec.Tone = "none"
		}
		if sec.ShowTitle == nil {
			sec.ShowTitle = new(sec.Title != "")
		}
		if !*sec.ShowTitle || sec.Title == "" {
			sec.Collapsed = false
		}
		if sec.ShowFieldName == nil {
			sec.ShowFieldName = new(true)
		}
		if sec.ShowFieldIcon == nil {
			sec.ShowFieldIcon = new(true)
		}
		filtered := make([]base.WorkspaceFieldID, 0, len(sec.FieldIDs))
		for _, id := range sec.FieldIDs {
			if _, ok := byID[id]; !ok || seen[id] {
				continue
			}
			seen[id] = true
			filtered = append(filtered, id)
		}
		sec.FieldIDs = filtered
	}
}
