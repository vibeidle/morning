import type { LucideIcon } from "lucide-react";
import { CalendarDays, ChartGantt, Clock, Columns3, Kanban, ListFilter, Puzzle, Table2 } from "lucide-react";
import type { View } from "@/lib/workspace-rows";
import type { WorkspaceCopyKey } from "@/locales/workspace";

export type EnabledViewLayout = "table" | "board" | "timeline" | "calendar" | "gantt" | "plugin";
export type BuiltinViewLayout = Exclude<EnabledViewLayout, "plugin">;
export type RegisteredViewLayout = EnabledViewLayout;
export type ViewFieldRequirement = "forbidden" | "optional" | "required";

export interface ViewTypeSpec {
  layout: RegisteredViewLayout;
  enabled: boolean;
  reservedForPlugin?: boolean;
  icon: LucideIcon;
  newLabelKey: WorkspaceCopyKey;
  defaultNameKey: WorkspaceCopyKey;
  groupByField: ViewFieldRequirement;
  dateField: ViewFieldRequirement;
  endDateField: ViewFieldRequirement;
  coverField: ViewFieldRequirement;
  needsCreateDialog: boolean;
}

export const VIEW_TYPE_REGISTRY: readonly ViewTypeSpec[] = [
  {
    layout: "table",
    enabled: true,
    icon: Table2,
    newLabelKey: "NewTableView",
    defaultNameKey: "NewViewDefault",
    groupByField: "forbidden",
    dateField: "forbidden",
    endDateField: "forbidden",
    coverField: "forbidden",
    needsCreateDialog: false,
  },
  {
    layout: "board",
    enabled: true,
    icon: Kanban,
    newLabelKey: "NewBoardView",
    defaultNameKey: "NewBoardDefault",
    groupByField: "required",
    dateField: "forbidden",
    endDateField: "forbidden",
    coverField: "optional",
    needsCreateDialog: true,
  },
  {
    layout: "timeline",
    enabled: true,
    icon: Clock,
    newLabelKey: "NewTimelineView",
    defaultNameKey: "NewTimelineDefault",
    groupByField: "forbidden",
    dateField: "optional",
    endDateField: "forbidden",
    coverField: "forbidden",
    needsCreateDialog: true,
  },
  {
    layout: "calendar",
    enabled: true,
    icon: CalendarDays,
    newLabelKey: "NewCalendarView",
    defaultNameKey: "NewCalendarDefault",
    groupByField: "forbidden",
    dateField: "required",
    endDateField: "optional",
    coverField: "forbidden",
    needsCreateDialog: true,
  },
  {
    layout: "gantt",
    enabled: true,
    icon: ChartGantt,
    newLabelKey: "NewGanttView",
    defaultNameKey: "NewGanttDefault",
    groupByField: "optional",
    dateField: "required",
    endDateField: "optional",
    coverField: "forbidden",
    needsCreateDialog: true,
  },
  {
    layout: "plugin",
    enabled: true,
    reservedForPlugin: true,
    icon: Puzzle,
    newLabelKey: "NewTableView",
    defaultNameKey: "NewViewDefault",
    groupByField: "forbidden",
    dateField: "forbidden",
    endDateField: "forbidden",
    coverField: "forbidden",
    needsCreateDialog: false,
  },
] as const;

const registryByLayout = new Map<string, ViewTypeSpec>(
  VIEW_TYPE_REGISTRY.map(spec => [spec.layout, spec]),
);

export const ENABLED_VIEW_TYPES: readonly (ViewTypeSpec & { layout: EnabledViewLayout })[] =
  VIEW_TYPE_REGISTRY.filter((spec): spec is ViewTypeSpec & { layout: EnabledViewLayout } => spec.enabled);

export const BUILTIN_VIEW_TYPES: readonly (ViewTypeSpec & { layout: BuiltinViewLayout })[] =
  VIEW_TYPE_REGISTRY.filter((spec): spec is ViewTypeSpec & { layout: BuiltinViewLayout } => spec.enabled && !spec.reservedForPlugin);

export function isEnabledViewLayout(layout: string | undefined): layout is EnabledViewLayout {
  if (!layout) return false;
  return Boolean(registryByLayout.get(layout)?.enabled);
}

export function getViewTypeSpec(layout: string | undefined): ViewTypeSpec | undefined {
  if (!layout) return undefined;
  return registryByLayout.get(layout);
}

export function getViewTypeIcon(definition?: View["view"]): LucideIcon {
  if (definition?.layout && definition.layout !== "table") {
    const spec = registryByLayout.get(definition.layout);
    if (spec) return spec.icon;
  }
  if (definition?.filter) return ListFilter;
  if (definition?.hidden.length) return Columns3;
  return Table2;
}
