package workspace

import (
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// ViewFieldRequirement specifies whether a view layout forbids, optionally accepts, or requires a field binding.
type ViewFieldRequirement uint8

const (
	ViewFieldForbidden ViewFieldRequirement = iota
	ViewFieldOptional
	ViewFieldRequired
)

// ViewTypeSpec describes the metadata and field validation rules for a registered view layout.
type ViewTypeSpec struct {
	Name                 string
	Enabled              bool
	ReservedForPlugin    bool
	GroupByField         ViewFieldRequirement
	DateField            ViewFieldRequirement
	EndDateField         ViewFieldRequirement
	CoverField           ViewFieldRequirement
	SupportsCalendarMode bool
	SupportsGanttScale   bool
	SupportsGanttRowMode bool
}

var viewTypeRegistry = []ViewTypeSpec{
	{
		Name:         "table",
		Enabled:      true,
		GroupByField: ViewFieldForbidden,
		DateField:    ViewFieldForbidden,
		EndDateField: ViewFieldForbidden,
		CoverField:   ViewFieldForbidden,
	},
	{
		Name:         "board",
		Enabled:      true,
		GroupByField: ViewFieldRequired,
		DateField:    ViewFieldForbidden,
		EndDateField: ViewFieldForbidden,
		CoverField:   ViewFieldOptional,
	},
	{
		Name:         "timeline",
		Enabled:      true,
		GroupByField: ViewFieldForbidden,
		DateField:    ViewFieldOptional,
		EndDateField: ViewFieldForbidden,
		CoverField:   ViewFieldForbidden,
	},
	{
		Name:                 "calendar",
		Enabled:              true,
		GroupByField:         ViewFieldForbidden,
		DateField:            ViewFieldRequired,
		EndDateField:         ViewFieldOptional,
		CoverField:           ViewFieldForbidden,
		SupportsCalendarMode: true,
	},
	{
		Name:                 "gantt",
		Enabled:              true,
		GroupByField:         ViewFieldOptional,
		DateField:            ViewFieldRequired,
		EndDateField:         ViewFieldOptional,
		CoverField:           ViewFieldForbidden,
		SupportsGanttScale:   true,
		SupportsGanttRowMode: true,
	},
	{
		Name:              "plugin",
		Enabled:           true,
		ReservedForPlugin: true,
		GroupByField:      ViewFieldForbidden,
		DateField:         ViewFieldForbidden,
		EndDateField:      ViewFieldForbidden,
		CoverField:        ViewFieldForbidden,
	},
}

// LookupViewType returns the metadata specification for a registered view layout name.
func LookupViewType(layout string) (ViewTypeSpec, bool) {
	for _, spec := range viewTypeRegistry {
		if spec.Name == layout {
			return spec, true
		}
	}
	return ViewTypeSpec{}, false
}

// LookupEnabledViewType returns the metadata specification for an enabled view layout name.
func LookupEnabledViewType(layout string) (ViewTypeSpec, bool) {
	spec, ok := LookupViewType(layout)
	if !ok || !spec.Enabled {
		return ViewTypeSpec{}, false
	}
	return spec, true
}

func isDateFieldKind(kind string) bool {
	return kind == "date" || kind == "createdAt" || kind == "updatedAt"
}

func isSingleSelectField(field model.TableField) bool {
	return field.Kind == "select" && !field.Config.Multiple
}

func isAttachmentField(field model.TableField) bool {
	return field.Kind == "attachment"
}

func validCalendarMode(mode string) bool {
	return mode == "" || mode == "month" || mode == "week" || mode == "day"
}

func validGanttScale(scale string) bool {
	return scale == "" || scale == "day" || scale == "week" || scale == "month" || scale == "quarter" || scale == "year"
}

func validGanttRowMode(mode string) bool {
	return mode == "" || mode == "all_rows" || mode == "visible_horizon"
}

func cleanupViewOptionalFields(view *model.TableView, fields []model.TableField) {
	byID := make(map[base.WorkspaceFieldID]model.TableField, len(fields))
	for _, f := range fields {
		byID[f.ID] = f
	}
	if view.EndDateFieldID != "" {
		f, ok := byID[view.EndDateFieldID]
		if !ok || !isDateFieldKind(f.Kind) {
			view.EndDateFieldID = ""
		}
	}
	if view.CoverFieldID != "" {
		f, ok := byID[view.CoverFieldID]
		if !ok || !isAttachmentField(f) {
			view.CoverFieldID = ""
		}
	}
	spec, ok := LookupEnabledViewType(view.Layout)
	if ok && spec.GroupByField == ViewFieldOptional && view.GroupByFieldID != "" {
		f, exists := byID[view.GroupByFieldID]
		if !exists || !isSingleSelectField(f) {
			view.GroupByFieldID = ""
		}
	}
}
