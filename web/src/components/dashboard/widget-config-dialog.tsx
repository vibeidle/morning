import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Input } from "@/components/ui/form";
import { TablePickerCombobox } from "@/components/workspace/table-picker-combobox";
import { client, unwrap, type Schemas } from "@/lib/api";
import { isPanelMountAccepted } from "@/lib/plugins";
import { readNode } from "@/lib/workspace";
import { shellText } from "@/locales/workspace";
import {
  createDefaultWidget,
  type DashboardDateTrunc,
  type DashboardWidget,
  type DashboardWidgetHeight,
  type DashboardWidgetOp,
  type DashboardWidgetType,
} from "./types";

type PluginListResp = Schemas["http.PluginListResp"];

export interface WidgetConfigDialogProps {
  open: boolean;
  initial?: DashboardWidget;
  currentDashboardPath?: string;
  currentParentID?: string;
  isAdmin: boolean;
  onClose: () => void;
  onSave: (widget: DashboardWidget) => void;
}

const WIDGET_TYPES: DashboardWidgetType[] = ["kpi", "bar", "line", "table", "plugin"];
const SPANS = [3, 4, 6, 8, 12] as const;
const HEIGHTS: DashboardWidgetHeight[] = ["sm", "md", "lg"];
const OPS: Exclude<DashboardWidgetOp, "">[] = ["count", "countDistinct", "sum", "avg", "min", "max"];
const DATE_TRUNCS: DashboardDateTrunc[] = ["", "day", "week", "month", "quarter", "year"];

function isNumericField(kind: string): boolean {
  return kind === "number";
}

function isDateField(kind: string): boolean {
  return kind === "date" || kind === "createdAt" || kind === "updatedAt";
}

export function WidgetConfigDialog({
  open,
  initial,
  currentDashboardPath,
  currentParentID,
  isAdmin,
  onClose,
  onSave,
}: WidgetConfigDialogProps) {
  const [draft, setDraft] = useState<DashboardWidget>(() => initial ?? createDefaultWidget("kpi"));

  useEffect(() => {
    if (open) {
      setDraft(initial ? { ...initial } : createDefaultWidget("kpi"));
    }
  }, [open, initial]);

  const tableQuery = useQuery({
    queryKey: ["dashboard-config-table", draft.tableID],
    queryFn: ({ signal }) => readNode({ nodeID: draft.tableID! }, signal),
    enabled: open && Boolean(draft.tableID),
    retry: false,
  });

  const pluginsQuery = useQuery({
    queryKey: ["plugins-management-dashboard-widgets"],
    queryFn: ({ signal }) =>
      unwrap<PluginListResp>(
        client.GET("/api/v1/plugins", {
          params: { query: { management: true } },
          signal,
        }),
      ),
    enabled: open && isAdmin && draft.type === "plugin",
    retry: false,
  });

  const dashboardPanels = useMemo(() => {
    const items = pluginsQuery.data?.items ?? [];
    const out: Array<{ pkg: string; panelID: string; title: string }> = [];
    for (const pkg of items) {
      if (!pkg.enabled || !pkg.ui?.panels?.length) continue;
      for (const panel of pkg.ui.panels) {
        if ((panel.slot as string) === "dashboard.widget" && isPanelMountAccepted(pkg, panel)) {
          out.push({ pkg: pkg.name, panelID: panel.id, title: `${panel.title} (${pkg.name})` });
        }
      }
    }
    return out;
  }, [pluginsQuery.data?.items]);

  const tableDef = tableQuery.data?.kind === "table" ? tableQuery.data.definition : undefined;
  const fields = tableDef?.fields ?? [];
  const views = tableDef?.views ?? [];

  const selectedOp: Exclude<DashboardWidgetOp, ""> = (draft.op || "count") as Exclude<DashboardWidgetOp, "">;
  const needsFieldForOp = selectedOp !== "count";
  const valueFields = useMemo(() => {
    if (selectedOp === "sum" || selectedOp === "avg") return fields.filter((f) => isNumericField(f.kind));
    if (selectedOp === "min" || selectedOp === "max") return fields.filter((f) => isNumericField(f.kind) || isDateField(f.kind));
    return fields;
  }, [fields, selectedOp]);

  const selectedGroupField = fields.find((f) => f.id === draft.groupByFieldID);
  const groupFieldIsDate = Boolean(selectedGroupField && isDateField(selectedGroupField.kind));

  const canSubmit = useMemo(() => {
    if (draft.type === "plugin") {
      return Boolean(draft.pluginPackage && draft.pluginPanelID);
    }
    if (!draft.tableID) return false;
    if ((draft.type === "bar" || draft.type === "line") && !draft.groupByFieldID) return false;
    if (draft.type !== "table" && needsFieldForOp && !draft.fieldID) return false;
    return true;
  }, [draft, needsFieldForOp]);

  function handleTypeChange(nextType: DashboardWidgetType) {
    const template = createDefaultWidget(nextType, draft.title);
    setDraft((prev) => ({
      ...template,
      id: prev.id,
      title: prev.title,
      tableID: prev.tableID,
      span: prev.span ?? template.span,
    }));
  }

  function handleSave() {
    if (!canSubmit) return;
    const clean: DashboardWidget = {
      ...draft,
      title: draft.title.trim() || tableDef?.name || shellText("Dashboard"),
    };
    if (clean.type !== "plugin") {
      delete clean.pluginPackage;
      delete clean.pluginPanelID;
      delete clean.pluginConfig;
    }
    if (clean.type === "table") {
      delete clean.op;
      delete clean.fieldID;
      delete clean.groupByFieldID;
      delete clean.dateTrunc;
    }
    if (clean.type === "kpi") {
      delete clean.groupByFieldID;
      delete clean.dateTrunc;
      delete clean.viewID;
    }
    if (!groupFieldIsDate) {
      delete clean.dateTrunc;
    }
    onSave(clean);
  }

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next) onClose(); }}>
      <DialogContent className="max-w-lg rounded-dialog" closeLabel={shellText("Close")}>
        <DialogHeader title={initial ? shellText("DashboardEditWidget") : shellText("DashboardAddWidget")} />

        <div className="grid gap-3 py-1 text-sm">
          <div className="grid gap-1.5">
            <label htmlFor="dash-widget-type" className="text-xs font-medium text-muted-foreground">
              {shellText("DashboardWidgetType")}
            </label>
            <select
              id="dash-widget-type"
              aria-label={shellText("DashboardWidgetType")}
              value={draft.type}
              onChange={(e) => handleTypeChange(e.target.value as DashboardWidgetType)}
              className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
            >
              {WIDGET_TYPES.map((type) => (
                <option key={type} value={type}>
                  {type === "kpi"
                    ? shellText("DashboardWidgetKPI")
                    : type === "bar"
                      ? shellText("DashboardWidgetBar")
                      : type === "line"
                        ? shellText("DashboardWidgetLine")
                        : type === "table"
                          ? shellText("DashboardWidgetTable")
                          : shellText("DashboardWidgetPlugin")}
                </option>
              ))}
            </select>
          </div>

          <div className="grid gap-1.5">
            <label htmlFor="dash-widget-title" className="text-xs font-medium text-muted-foreground">
              {shellText("DashboardWidgetTitle")}
            </label>
            <Input
              id="dash-widget-title"
              aria-label={shellText("DashboardWidgetTitle")}
              value={draft.title}
              onChange={(e) => setDraft((prev) => ({ ...prev, title: e.target.value }))}
              placeholder={tableDef?.name || shellText("DashboardWidgetTitle")}
            />
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-1.5">
              <label htmlFor="dash-widget-span" className="text-xs font-medium text-muted-foreground">
                {shellText("DashboardWidgetSpan")}
              </label>
              <select
                id="dash-widget-span"
                aria-label={shellText("DashboardWidgetSpan")}
                value={draft.span ?? 6}
                onChange={(e) => setDraft((prev) => ({ ...prev, span: Number(e.target.value) }))}
                className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
              >
                {SPANS.map((s) => (
                  <option key={s} value={s}>
                    {s} / 12
                  </option>
                ))}
              </select>
            </div>
            <div className="grid gap-1.5">
              <label htmlFor="dash-widget-height" className="text-xs font-medium text-muted-foreground">
                {shellText("DashboardWidgetHeight")}
              </label>
              <select
                id="dash-widget-height"
                aria-label={shellText("DashboardWidgetHeight")}
                value={draft.height || "md"}
                onChange={(e) => setDraft((prev) => ({ ...prev, height: e.target.value as DashboardWidgetHeight }))}
                className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
              >
                {HEIGHTS.map((h) => (
                  <option key={h} value={h}>
                    {h === "sm"
                      ? shellText("DashboardHeightSm")
                      : h === "lg"
                        ? shellText("DashboardHeightLg")
                        : shellText("DashboardHeightMd")}
                  </option>
                ))}
              </select>
            </div>
          </div>

          <div className="grid gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">{shellText("DashboardSourceTable")}</span>
            <TablePickerCombobox
              value={draft.tableID}
              currentTablePath={currentDashboardPath}
              currentParentID={currentParentID}
              placeholder={shellText("DashboardSelectTable")}
              ariaLabel={shellText("DashboardSourceTable")}
              onChange={(tableID, opt) =>
                setDraft((prev) => ({
                  ...prev,
                  tableID,
                  viewID: undefined,
                  fieldID: undefined,
                  groupByFieldID: undefined,
                  title: prev.title || opt?.name || "",
                }))
              }
            />
          </div>

          {draft.type === "plugin" && (
            <div className="grid gap-1.5">
              <label htmlFor="dash-widget-plugin-panel" className="text-xs font-medium text-muted-foreground">
                {shellText("DashboardPluginPanel")}
              </label>
              {dashboardPanels.length === 0 ? (
                <p className="text-xs text-muted-foreground">{shellText("DashboardNoPluginPanels")}</p>
              ) : (
                <select
                  id="dash-widget-plugin-panel"
                  aria-label={shellText("DashboardPluginPanel")}
                  value={draft.pluginPackage && draft.pluginPanelID ? `${draft.pluginPackage}::${draft.pluginPanelID}` : ""}
                  onChange={(e) => {
                    const [pkg, panelID] = e.target.value.split("::");
                    const matched = dashboardPanels.find((p) => p.pkg === pkg && p.panelID === panelID);
                    setDraft((prev) => ({
                      ...prev,
                      pluginPackage: pkg || undefined,
                      pluginPanelID: panelID || undefined,
                      title: prev.title || matched?.title || "",
                    }));
                  }}
                  className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
                >
                  <option value="">—</option>
                  {dashboardPanels.map((p) => (
                    <option key={`${p.pkg}::${p.panelID}`} value={`${p.pkg}::${p.panelID}`}>
                      {p.title}
                    </option>
                  ))}
                </select>
              )}
            </div>
          )}

          {draft.type !== "plugin" && draft.type !== "table" && tableDef && (
            <>
              <div className="grid grid-cols-2 gap-3">
                <div className="grid gap-1.5">
                  <label htmlFor="dash-widget-op" className="text-xs font-medium text-muted-foreground">
                    {shellText("DashboardMeasureOp")}
                  </label>
                  <select
                    id="dash-widget-op"
                    aria-label={shellText("DashboardMeasureOp")}
                    value={selectedOp}
                    onChange={(e) => {
                      const nextOp = e.target.value as Exclude<DashboardWidgetOp, "">;
                      setDraft((prev) => ({
                        ...prev,
                        op: nextOp,
                        fieldID: nextOp === "count" ? undefined : prev.fieldID,
                      }));
                    }}
                    className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
                  >
                    {OPS.map((o) => (
                      <option key={o} value={o}>
                        {o === "count"
                          ? shellText("DashboardOpCount")
                          : o === "countDistinct"
                            ? shellText("DashboardOpCountDistinct")
                            : o === "sum"
                              ? shellText("DashboardOpSum")
                              : o === "avg"
                                ? shellText("DashboardOpAvg")
                                : o === "min"
                                  ? shellText("DashboardOpMin")
                                  : shellText("DashboardOpMax")}
                      </option>
                    ))}
                  </select>
                </div>

                {needsFieldForOp && (
                  <div className="grid gap-1.5">
                    <label htmlFor="dash-widget-field" className="text-xs font-medium text-muted-foreground">
                      {shellText("DashboardMeasureField")}
                    </label>
                    <select
                      id="dash-widget-field"
                      aria-label={shellText("DashboardMeasureField")}
                      value={draft.fieldID ?? ""}
                      onChange={(e) => setDraft((prev) => ({ ...prev, fieldID: e.target.value || undefined }))}
                      className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
                    >
                      <option value="">—</option>
                      {valueFields.map((f) => (
                        <option key={f.id} value={f.id}>
                          {f.name}
                        </option>
                      ))}
                    </select>
                  </div>
                )}
              </div>

              {(draft.type === "bar" || draft.type === "line") && (
                <div className="grid grid-cols-2 gap-3">
                  <div className="grid gap-1.5">
                    <label htmlFor="dash-widget-group" className="text-xs font-medium text-muted-foreground">
                      {shellText("DashboardGroupByField")}
                    </label>
                    <select
                      id="dash-widget-group"
                      aria-label={shellText("DashboardGroupByField")}
                      value={draft.groupByFieldID ?? ""}
                      onChange={(e) => setDraft((prev) => ({ ...prev, groupByFieldID: e.target.value || undefined }))}
                      className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
                    >
                      <option value="">—</option>
                      {fields.map((f) => (
                        <option key={f.id} value={f.id}>
                          {f.name}
                        </option>
                      ))}
                    </select>
                  </div>

                  {groupFieldIsDate && (
                    <div className="grid gap-1.5">
                      <label htmlFor="dash-widget-trunc" className="text-xs font-medium text-muted-foreground">
                        {shellText("DashboardDateTrunc")}
                      </label>
                      <select
                        id="dash-widget-trunc"
                        aria-label={shellText("DashboardDateTrunc")}
                        value={draft.dateTrunc ?? ""}
                        onChange={(e) => setDraft((prev) => ({ ...prev, dateTrunc: e.target.value as DashboardDateTrunc }))}
                        className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
                      >
                        {DATE_TRUNCS.map((t) => (
                          <option key={t || "none"} value={t}>
                            {t === "day"
                              ? shellText("DashboardDateTruncDay")
                              : t === "week"
                                ? shellText("DashboardDateTruncWeek")
                                : t === "month"
                                  ? shellText("DashboardDateTruncMonth")
                                  : t === "quarter"
                                    ? shellText("DashboardDateTruncQuarter")
                                    : t === "year"
                                      ? shellText("DashboardDateTruncYear")
                                      : shellText("DashboardDateTruncNone")}
                          </option>
                        ))}
                      </select>
                    </div>
                  )}
                </div>
              )}
            </>
          )}

          {draft.type === "table" && tableDef && (
            <div className="grid grid-cols-2 gap-3">
              <div className="grid gap-1.5">
                <label htmlFor="dash-widget-view" className="text-xs font-medium text-muted-foreground">
                  {shellText("DashboardViewOptional")}
                </label>
                <select
                  id="dash-widget-view"
                  aria-label={shellText("DashboardViewOptional")}
                  value={draft.viewID ?? ""}
                  onChange={(e) => setDraft((prev) => ({ ...prev, viewID: e.target.value || undefined }))}
                  className="h-8 rounded-control border border-input bg-background px-2 text-sm text-foreground"
                >
                  <option value="">{shellText("DashboardViewDefault")}</option>
                  {views.map((v) => (
                    <option key={v.id} value={v.id}>
                      {v.name}
                    </option>
                  ))}
                </select>
              </div>
              <div className="grid gap-1.5">
                <label htmlFor="dash-widget-limit" className="text-xs font-medium text-muted-foreground">
                  {shellText("DashboardRowLimit")}
                </label>
                <Input
                  id="dash-widget-limit"
                  type="number"
                  min={1}
                  max={200}
                  value={draft.limit ?? 15}
                  onChange={(e) => {
                    const n = Number.parseInt(e.target.value, 10);
                    setDraft((prev) => ({
                      ...prev,
                      limit: Number.isFinite(n) ? Math.max(1, Math.min(200, n)) : 15,
                    }));
                  }}
                />
              </div>
            </div>
          )}
        </div>

        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {shellText("Cancel")}
          </Button>
          <Button disabled={!canSubmit} onClick={handleSave}>
            {shellText("Save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
