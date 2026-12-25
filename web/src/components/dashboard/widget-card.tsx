import { useMemo, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { AlertTriangle, ArrowLeft, ArrowRight, ExternalLink, Pencil, Plug, Settings2, Table2, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ApiError, client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { cn } from "@/lib/utils";
import { readNode } from "@/lib/workspace";
import { shellText, workspaceLocale } from "@/locales/workspace";
import { BarChartSVG, LineChartSVG, type ChartDatum } from "./charts";
import type { DashboardWidget, DashboardWidgetOp } from "./types";

type TableDefinition = Schemas["http.TableReadResp"];
type FieldInfo = Schemas["http.TableFieldInfoResp"];
type StatsPage = Schemas["http.StatsPageResp"];
type RowsWindow = Schemas["http.RowsWindowResp"];

const SPAN_CLASS: Record<number, string> = {
  1: "col-span-12 md:col-span-1",
  2: "col-span-12 md:col-span-2",
  3: "col-span-12 md:col-span-3",
  4: "col-span-12 md:col-span-4",
  5: "col-span-12 md:col-span-5",
  6: "col-span-12 md:col-span-6",
  7: "col-span-12 md:col-span-7",
  8: "col-span-12 md:col-span-8",
  9: "col-span-12 md:col-span-9",
  10: "col-span-12 md:col-span-10",
  11: "col-span-12 md:col-span-11",
  12: "col-span-12",
};

const HEIGHT_CLASS: Record<string, string> = {
  sm: "min-h-[160px]",
  md: "min-h-[250px]",
  lg: "min-h-[340px]",
};

function opLabel(op?: DashboardWidgetOp): string {
  switch (op) {
    case "countDistinct":
      return shellText("DashboardOpCountDistinct");
    case "sum":
      return shellText("DashboardOpSum");
    case "avg":
      return shellText("DashboardOpAvg");
    case "min":
      return shellText("DashboardOpMin");
    case "max":
      return shellText("DashboardOpMax");
    default:
      return shellText("DashboardOpCount");
  }
}

function formatMetricValue(raw: unknown, field: FieldInfo | undefined, op: DashboardWidgetOp | undefined, locale: string): string {
  if (raw === null || raw === undefined) return "—";
  if (typeof raw === "number") {
    if (op === "count" || op === "countDistinct" || !field) {
      return new Intl.NumberFormat(locale, { maximumFractionDigits: 2 }).format(raw);
    }
    const fmt = field.config?.format;
    const decimals = field.config?.decimals ?? 2;
    if (fmt === "percent") {
      return new Intl.NumberFormat(locale, { style: "percent", maximumFractionDigits: decimals }).format(raw);
    }
    if (fmt === "currency" && field.config?.currency) {
      try {
        return new Intl.NumberFormat(locale, {
          style: "currency",
          currency: field.config.currency,
          maximumFractionDigits: decimals,
        }).format(raw);
      } catch {
        return new Intl.NumberFormat(locale, { maximumFractionDigits: decimals }).format(raw);
      }
    }
    return new Intl.NumberFormat(locale, { maximumFractionDigits: decimals }).format(raw);
  }
  return String(raw);
}

function formatGroupLabel(raw: unknown, field: FieldInfo | undefined): string {
  if (raw === null || raw === undefined || raw === "") return shellText("Uncategorized");
  if (typeof raw === "boolean") return raw ? shellText("true") : shellText("false");
  if (typeof raw === "string" && field?.kind === "select") {
    const opt = field.config?.options?.find((o) => o.id === raw);
    if (opt?.name) return opt.name;
  }
  return String(raw);
}

function formatCellPreview(val: unknown, field: FieldInfo | undefined, locale: string): string {
  if (val === null || val === undefined || val === "") return "—";
  if (typeof val === "boolean") return val ? shellText("true") : shellText("false");
  if (typeof val === "number") return formatMetricValue(val, field, undefined, locale);
  if (Array.isArray(val)) {
    if (field?.kind === "select") {
      return val
        .map((id) => field.config?.options?.find((o) => o.id === String(id))?.name ?? String(id))
        .join(", ");
    }
    return val.map((item) => (typeof item === "string" ? item : JSON.stringify(item))).join(", ");
  }
  if (typeof val === "string") {
    if (field?.kind === "select") {
      return field.config?.options?.find((o) => o.id === val)?.name ?? val;
    }
    return val;
  }
  return JSON.stringify(val);
}

function isNotFoundError(err: unknown): boolean {
  if (!(err instanceof ApiError)) return false;
  if (err.status === 404) return true;
  if (err.data && typeof err.data === "object" && (err.data as { code?: string }).code === "not_found") {
    return true;
  }
  return false;
}

export interface DashboardWidgetCardProps {
  widget: DashboardWidget;
  dashboardID: string;
  isAdmin: boolean;
  editing: boolean;
  canMoveLeft: boolean;
  canMoveRight: boolean;
  onEdit: () => void;
  onRemove: () => void;
  onMoveLeft: () => void;
  onMoveRight: () => void;
  onNavigate: (href: string) => void;
  renderPluginWidget?: (widget: DashboardWidget) => ReactNode;
}

export function DashboardWidgetCard({
  widget,
  dashboardID,
  isAdmin,
  editing,
  canMoveLeft,
  canMoveRight,
  onEdit,
  onRemove,
  onMoveLeft,
  onMoveRight,
  onNavigate,
  renderPluginWidget,
}: DashboardWidgetCardProps) {
  const locale = workspaceLocale();
  const span = Math.max(1, Math.min(12, Math.round(widget.span ?? 6)));
  const spanClass = SPAN_CLASS[span] ?? SPAN_CLASS[6];
  const heightClass = HEIGHT_CLASS[widget.height || (widget.type === "kpi" ? "sm" : "md")] ?? HEIGHT_CLASS.md;
  const chartHeight = widget.height === "lg" ? 260 : widget.height === "sm" ? 150 : 200;

  const needsTable = widget.type !== "plugin" && Boolean(widget.tableID);
  const tableQuery = useQuery({
    queryKey: ["dashboard-table-meta", widget.tableID],
    queryFn: ({ signal }) => readNode({ nodeID: widget.tableID! }, signal),
    enabled: needsTable,
    retry: false,
  });

  const tableNode = tableQuery.data;
  const tableDef: TableDefinition | undefined = tableNode?.kind === "table" ? tableNode.definition : undefined;

  const schemaIssue = useMemo<"table" | "field" | "view" | null>(() => {
    if (widget.type === "plugin") return null;
    if (!widget.tableID) return null;
    if (tableQuery.isError) {
      return isNotFoundError(tableQuery.error) ? "table" : null;
    }
    if (!tableNode) return null;
    if (tableNode.kind !== "table" || !tableDef) return "table";
    const fieldIDs = new Set(tableDef.fields.map((f) => f.id));
    if (widget.fieldID && !fieldIDs.has(widget.fieldID)) return "field";
    if (widget.groupByFieldID && !fieldIDs.has(widget.groupByFieldID)) return "field";
    if (widget.type === "table" && widget.viewID) {
      const viewIDs = new Set(tableDef.views.map((v) => v.id));
      if (!viewIDs.has(widget.viewID)) return "view";
    }
    return null;
  }, [widget, tableQuery.isError, tableQuery.error, tableNode, tableDef]);

  const op: DashboardWidgetOp = widget.op || "count";
  const effectiveOp: Exclude<DashboardWidgetOp, ""> =
    op === "count" ? "count" : widget.fieldID ? op : "count";

  const statsEnabled =
    widget.type !== "plugin" &&
    widget.type !== "table" &&
    Boolean(widget.tableID) &&
    Boolean(tableDef) &&
    schemaIssue === null &&
    (widget.type === "kpi" || Boolean(widget.groupByFieldID));

  const groupField = tableDef?.fields.find((f) => f.id === widget.groupByFieldID);
  const valueField = tableDef?.fields.find((f) => f.id === widget.fieldID);

  const statsQuery = useQuery({
    queryKey: [
      "dashboard-widget-stats",
      dashboardID,
      widget.id,
      widget.tableID,
      tableDef?.definitionETag,
      widget.type,
      effectiveOp,
      widget.fieldID ?? "",
      widget.groupByFieldID ?? "",
      widget.dateTrunc ?? "",
      widget.limit ?? 0,
      JSON.stringify(widget.filter ?? null),
    ],
    enabled: statsEnabled,
    retry: false,
    queryFn: ({ signal }) => {
      const measure =
        effectiveOp === "count"
          ? { name: "value", op: "count" as const }
          : { name: "value", op: effectiveOp, field: widget.fieldID! };
      const body: Schemas["http.TableStatsReq"] = {
        aggregate: [measure],
        ...(widget.filter ? { filter: widget.filter } : {}),
      };
      if ((widget.type === "bar" || widget.type === "line") && widget.groupByFieldID) {
        const isDateField =
          groupField && (groupField.kind === "date" || groupField.kind === "createdAt" || groupField.kind === "updatedAt");
        const wireDateTrunc = widget.dateTrunc && isDateField ? widget.dateTrunc : undefined;
        body.groupBy = wireDateTrunc
          ? [{ field: widget.groupByFieldID, dateTrunc: wireDateTrunc }]
          : [widget.groupByFieldID];
        body.orderBy =
          widget.type === "line"
            ? [{ field: widget.groupByFieldID, source: "group", desc: true }]
            : [{ field: "value", source: "aggregation", desc: true }];
        body.limit = widget.limit ?? (widget.type === "line" ? 24 : 12);
      }
      return unwrap<StatsPage>(
        client.POST("/api/v1/workspace/tables/{id}/rows/query", {
          params: { path: { id: widget.tableID! } },
          body,
          signal,
        }),
      );
    },
  });

  const activeTableView = useMemo(() => {
    if (!tableDef) return undefined;
    if (widget.viewID) return tableDef.views.find((v) => v.id === widget.viewID);
    return tableDef.views.find((v) => v.isDefault) ?? tableDef.views[0];
  }, [tableDef, widget.viewID]);

  const previewColumns = useMemo(() => {
    if (!tableDef) return [];
    const layoutView =
      activeTableView && tableDef.defaultView?.view.id === activeTableView.id
        ? tableDef.defaultView.view
        : undefined;
    const hidden = new Set(layoutView?.hidden ?? []);
    const order = layoutView?.fieldOrder?.length
      ? layoutView.fieldOrder
      : tableDef.fields.map((f) => f.id);
    const byID = new Map(tableDef.fields.map((f) => [f.id, f]));
    const cols: FieldInfo[] = [];
    for (const id of order) {
      if (hidden.has(id)) continue;
      const fld = byID.get(id);
      if (fld) cols.push(fld);
      if (cols.length >= 6) break;
    }
    if (cols.length === 0) return tableDef.fields.slice(0, 6);
    return cols;
  }, [tableDef, activeTableView]);

  const windowEnabled =
    widget.type === "table" && Boolean(widget.tableID) && Boolean(tableDef) && schemaIssue === null && previewColumns.length > 0;

  const windowQuery = useQuery({
    queryKey: [
      "dashboard-widget-window",
      dashboardID,
      widget.id,
      widget.tableID,
      tableDef?.definitionETag,
      activeTableView?.id ?? "",
      activeTableView?.queryRev ?? "",
      widget.limit ?? 15,
      JSON.stringify(widget.filter ?? null),
    ],
    enabled: windowEnabled,
    retry: false,
    queryFn: ({ signal }) => {
      const body: Schemas["http.TableWindowReq"] = {
        fields: previewColumns.map((f) => f.id),
        limit: Math.min(50, widget.limit ?? 15),
        offset: 0,
        cellPreviewBytes: 256,
        ...(activeTableView ? { view: activeTableView.id } : {}),
        ...(widget.filter ? { filter: widget.filter } : {}),
      };
      return unwrap<RowsWindow>(
        client.POST("/api/v1/workspace/tables/{id}/rows/window", {
          params: { path: { id: widget.tableID! } },
          body,
          signal,
        }),
      );
    },
  });

  const chartData = useMemo<ChartDatum[]>(() => {
    const rawItems = statsQuery.data?.items ?? [];
    if (!widget.groupByFieldID) return [];
    const items = widget.type === "line" ? [...rawItems].reverse() : rawItems;
    const points: ChartDatum[] = [];
    for (let i = 0; i < items.length; i += 1) {
      const item = items[i];
      const groupObj =
        item.group && typeof item.group === "object" && !Array.isArray(item.group)
          ? (item.group as Record<string, unknown>)
          : {};
      const rawGroup = groupObj[widget.groupByFieldID];
      const rawVal = item.value;
      const numVal = typeof rawVal === "number" ? rawVal : Number(rawVal ?? 0);
      if (!Number.isFinite(numVal)) continue;
      const label = formatGroupLabel(rawGroup, groupField);
      const key = `${String(rawGroup ?? "__null__")}:${i}`;
      points.push({
        key,
        label,
        value: numVal,
        formattedValue: formatMetricValue(numVal, valueField, effectiveOp, locale),
      });
    }
    return points;
  }, [statsQuery.data?.items, widget.groupByFieldID, widget.type, groupField, valueField, effectiveOp, locale]);

  const kpiRawValue = statsQuery.data?.items?.[0]?.value;
  const displayTitle = (widget.title ?? "").trim() || tableDef?.name || shellText("Dashboard");
  const openTableHref = widget.tableID
    ? `/workspace?${new URLSearchParams({
        nodeID: widget.tableID,
        ...(widget.viewID ? { view: widget.viewID } : {}),
      })}`
    : undefined;

  const renderDegraded = (message: string, testCode: string) => (
    <div
      data-widget-degraded={testCode}
      className="flex flex-1 flex-col items-center justify-center gap-2 rounded-control border border-dashed border-border bg-muted/30 p-4 text-center"
    >
      <AlertTriangle className="size-4 text-warning" aria-hidden />
      <p className="text-xs text-muted-foreground">{message}</p>
      {isAdmin && (
        <Button size="sm" variant="outline" onClick={onEdit}>
          <Settings2 className="size-3.5" aria-hidden />
          {shellText("DashboardReconfigure")}
        </Button>
      )}
    </div>
  );

  const renderBody = () => {
    if (widget.type === "plugin") {
      if (renderPluginWidget) return renderPluginWidget(widget);
      if (!isAdmin) {
        return (
          <div
            data-plugin-widget-placeholder="admin-only"
            className="flex flex-1 flex-col items-center justify-center gap-2 rounded-control border border-dashed border-border bg-muted/20 p-4 text-center"
          >
            <Plug className="size-4 text-muted-foreground" aria-hidden />
            <p className="text-xs text-muted-foreground">{shellText("DashboardPluginAdminOnly")}</p>
          </div>
        );
      }
      return (
        <div className="flex flex-1 flex-col items-center justify-center gap-2 p-4 text-center text-xs text-muted-foreground">
          <Plug className="size-4" aria-hidden />
          <span>{widget.pluginPackage ? `${widget.pluginPackage} / ${widget.pluginPanelID}` : shellText("DashboardPluginUnavailable")}</span>
        </div>
      );
    }

    if (!widget.tableID) {
      return renderDegraded(shellText("DashboardUnconfigured"), "unconfigured");
    }

    if (schemaIssue === "table") {
      return renderDegraded(shellText("DashboardDegradedTable"), "table");
    }
    if (schemaIssue === "field") {
      return renderDegraded(shellText("DashboardDegradedField"), "field");
    }
    if (schemaIssue === "view") {
      return renderDegraded(shellText("DashboardDegradedView"), "view");
    }

    if (tableQuery.isLoading) {
      return <div className="flex flex-1 items-center justify-center text-xs text-muted-foreground">{shellText("Loading")}</div>;
    }

    if (tableQuery.isError) {
      return renderDegraded(shellText("DashboardDegradedTable"), "table-error");
    }

    if (widget.type === "kpi") {
      if (statsQuery.isLoading) {
        return <div className="flex flex-1 items-center justify-center text-xs text-muted-foreground">{shellText("Loading")}</div>;
      }
      if (statsQuery.isError) {
        return renderDegraded(
          isNotFoundError(statsQuery.error) ? shellText("DashboardDegradedTable") : shellText("DashboardDegradedField"),
          "query-error",
        );
      }
      const formatted = formatMetricValue(kpiRawValue, valueField, effectiveOp, locale);
      return (
        <div className="flex flex-1 flex-col justify-between gap-3 pt-1" data-kpi-value={formatted}>
          <div className="text-3xl font-semibold tracking-tight tabular-nums text-foreground">{formatted}</div>
          <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
            <span>
              {opLabel(effectiveOp)}
              {valueField ? ` · ${valueField.name}` : ""}
            </span>
            {tableDef && (
              <span className="inline-flex items-center gap-1 rounded-pill bg-muted px-2 py-0.5 text-[11px] text-muted-foreground">
                <Table2 className="size-3" aria-hidden />
                {tableDef.name}
              </span>
            )}
          </div>
        </div>
      );
    }

    if (widget.type === "bar" || widget.type === "line") {
      if (!widget.groupByFieldID) {
        return renderDegraded(shellText("DashboardDegradedField"), "missing-group");
      }
      if (statsQuery.isLoading) {
        return <div className="flex flex-1 items-center justify-center text-xs text-muted-foreground">{shellText("Loading")}</div>;
      }
      if (statsQuery.isError) {
        return renderDegraded(shellText("DashboardDegradedField"), "query-error");
      }
      return (
        <div className="flex flex-1 items-center">
          {widget.type === "bar" ? (
            <BarChartSVG data={chartData} title={displayTitle} height={chartHeight} />
          ) : (
            <LineChartSVG data={chartData} title={displayTitle} height={chartHeight} />
          )}
        </div>
      );
    }

    if (windowQuery.isLoading) {
      return <div className="flex flex-1 items-center justify-center text-xs text-muted-foreground">{shellText("Loading")}</div>;
    }
    if (windowQuery.isError) {
      if (isNotFoundError(windowQuery.error)) {
        return renderDegraded(shellText("DashboardDegradedTable"), "deleted-table");
      }
      return renderDegraded(errorMessage(windowQuery.error) || shellText("RowsLoadError"), "window-error");
    }
    const rows = windowQuery.data?.items ?? [];
    if (rows.length === 0) {
      return (
        <div className="flex flex-1 items-center justify-center text-xs text-muted-foreground">
          {shellText("NoMatch")}
        </div>
      );
    }
    return (
      <div className="min-w-0 flex-1 overflow-auto rounded-control border border-border-subtle">
        <table className="w-full border-collapse text-left text-xs">
          <thead>
            <tr className="border-b border-border-subtle bg-muted/40 text-muted-foreground">
              {previewColumns.map((col) => (
                <th key={col.id} className="max-w-[180px] truncate whitespace-nowrap px-2.5 py-1.5 font-medium">
                  {col.name}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr key={row.rowID} className="border-b border-border-subtle/70 last:border-b-0 hover:bg-hover/60">
                {previewColumns.map((col) => (
                  <td key={col.id} className="max-w-[200px] truncate px-2.5 py-1.5 text-foreground">
                    {formatCellPreview(row.values?.[col.id], col, locale)}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    );
  };

  return (
    <section
      data-widget-id={widget.id}
      data-widget-type={widget.type}
      aria-label={displayTitle}
      className={cn(
        spanClass,
        heightClass,
        "flex min-w-0 flex-col rounded-card border border-border bg-card p-4 shadow-xs transition-colors",
        editing && "ring-1 ring-primary/30",
      )}
    >
      <header className="mb-2 flex items-center justify-between gap-2">
        <div className="min-w-0 flex-1">
          <h2 className="truncate text-sm font-semibold text-foreground">{displayTitle}</h2>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {!editing && openTableHref && schemaIssue === null && widget.type !== "plugin" && (
            <Button
              size="sm"
              variant="ghost"
              className="h-6 px-2 text-xs text-muted-foreground hover:text-foreground"
              onClick={() => onNavigate(openTableHref)}
            >
              <ExternalLink className="size-3" aria-hidden />
              <span>{shellText("DashboardOpenTable")}</span>
            </Button>
          )}
          {editing && isAdmin && (
            <>
              <Button
                size="icon-sm"
                variant="ghost"
                className="size-6"
                disabled={!canMoveLeft}
                aria-label={shellText("DashboardMoveLeft")}
                title={shellText("DashboardMoveLeft")}
                onClick={onMoveLeft}
              >
                <ArrowLeft className="size-3.5" />
              </Button>
              <Button
                size="icon-sm"
                variant="ghost"
                className="size-6"
                disabled={!canMoveRight}
                aria-label={shellText("DashboardMoveRight")}
                title={shellText("DashboardMoveRight")}
                onClick={onMoveRight}
              >
                <ArrowRight className="size-3.5" />
              </Button>
              <Button
                size="icon-sm"
                variant="ghost"
                className="size-6"
                aria-label={shellText("DashboardEditWidget")}
                title={shellText("DashboardEditWidget")}
                onClick={onEdit}
              >
                <Pencil className="size-3.5" />
              </Button>
              <Button
                size="icon-sm"
                variant="ghost"
                className="size-6 text-destructive hover:text-destructive"
                aria-label={shellText("DashboardRemoveWidget")}
                title={shellText("DashboardRemoveWidget")}
                onClick={onRemove}
              >
                <Trash2 className="size-3.5" />
              </Button>
            </>
          )}
        </div>
      </header>
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">{renderBody()}</div>
    </section>
  );
}
