import type { Schemas } from "@/lib/api";

export type DashboardWidgetType = "kpi" | "bar" | "line" | "table" | "plugin";
export type DashboardWidgetHeight = "" | "sm" | "md" | "lg";
export type DashboardDateTrunc = "" | "day" | "week" | "month" | "quarter" | "year";
export type DashboardWidgetOp = "" | "count" | "countDistinct" | "sum" | "avg" | "min" | "max";

export interface DashboardWidget {
  id: string;
  type: DashboardWidgetType;
  title: string;
  span?: number;
  height?: DashboardWidgetHeight;
  tableID?: string;
  viewID?: string;
  fieldID?: string;
  groupByFieldID?: string;
  dateTrunc?: DashboardDateTrunc;
  op?: DashboardWidgetOp;
  filter?: Schemas["http.TableFilterInput"];
  limit?: number;
  pluginPackage?: string;
  pluginPanelID?: string;
  pluginConfig?: Record<string, unknown>;
}

export interface DashboardSpec {
  version: 1;
  description?: string;
  widgets: DashboardWidget[];
}

export function createEmptyDashboardSpec(): DashboardSpec {
  return { version: 1, widgets: [] };
}

export function createWidgetID(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return `w_${crypto.randomUUID().slice(0, 8)}`;
  }
  return `w_${Math.random().toString(36).slice(2, 10)}`;
}

export function createDefaultWidget(type: DashboardWidgetType, title = ""): DashboardWidget {
  switch (type) {
    case "kpi":
      return { id: createWidgetID(), type: "kpi", title, span: 4, height: "sm", op: "count" };
    case "bar":
      return { id: createWidgetID(), type: "bar", title, span: 6, height: "md", op: "count", limit: 12 };
    case "line":
      return { id: createWidgetID(), type: "line", title, span: 6, height: "md", op: "count", dateTrunc: "month", limit: 24 };
    case "table":
      return { id: createWidgetID(), type: "table", title, span: 12, height: "md", limit: 15 };
    case "plugin":
      return { id: createWidgetID(), type: "plugin", title, span: 6, height: "md" };
  }
}

export function parseDashboardSpec(raw?: string): { spec: DashboardSpec; parseError?: string } {
  if (!raw || !raw.trim()) {
    return { spec: createEmptyDashboardSpec() };
  }
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      return { spec: createEmptyDashboardSpec(), parseError: "Invalid dashboard JSON" };
    }
    const obj = parsed as Record<string, unknown>;
    const widgets: DashboardWidget[] = Array.isArray(obj.widgets)
      ? obj.widgets.filter((item): item is DashboardWidget => Boolean(item && typeof item === "object" && !Array.isArray(item)))
      : [];
    return {
      spec: {
        version: 1,
        ...(typeof obj.description === "string" && obj.description ? { description: obj.description } : {}),
        widgets: widgets.map((w) => ({
          ...w,
          span: typeof w.span === "number" && w.span >= 1 && w.span <= 12 ? Math.round(w.span) : 6,
        })),
      },
    };
  } catch (err) {
    return {
      spec: createEmptyDashboardSpec(),
      parseError: err instanceof Error ? err.message : "Invalid dashboard JSON",
    };
  }
}

export function serializeDashboardSpec(spec: DashboardSpec): string {
  const cleanWidgets = spec.widgets.map((w) => {
    const base: DashboardWidget = {
      id: w.id,
      type: w.type,
      title: w.title,
      span: typeof w.span === "number" && w.span >= 1 && w.span <= 12 ? Math.round(w.span) : 6,
    };
    if (w.height) base.height = w.height;
    if (w.tableID) base.tableID = w.tableID;
    if (w.viewID) base.viewID = w.viewID;
    if (w.fieldID) base.fieldID = w.fieldID;
    if (w.groupByFieldID) base.groupByFieldID = w.groupByFieldID;
    if (w.dateTrunc) base.dateTrunc = w.dateTrunc;
    if (w.op) base.op = w.op;
    if (w.filter) base.filter = w.filter;
    if (typeof w.limit === "number" && w.limit >= 1 && w.limit <= 200) base.limit = Math.round(w.limit);
    if (w.type === "plugin") {
      if (w.pluginPackage) base.pluginPackage = w.pluginPackage;
      if (w.pluginPanelID) base.pluginPanelID = w.pluginPanelID;
      if (w.pluginConfig && Object.keys(w.pluginConfig).length > 0) base.pluginConfig = w.pluginConfig;
    }
    return base;
  });
  const normalized: DashboardSpec = {
    version: 1,
    ...(spec.description?.trim() ? { description: spec.description.trim() } : {}),
    widgets: cleanWidgets,
  };
  return JSON.stringify(normalized);
}
