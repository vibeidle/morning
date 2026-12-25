import { useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, Check, Code2, Copy, Download, LayoutDashboard, Pencil, Pin, PinOff, Plus, Puzzle, RefreshCw, RotateCcw } from "lucide-react";
import { useEffect, useState, type DragEvent } from "react";
import { toast } from "sonner";
import { PageHeader, type BreadcrumbSegment } from "@/components/layout/page";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { Input } from "@/components/ui/form";
import { ApiError, client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { exportPluginBundle, isPagePinned, pluginBoardQuery, pluginKeys, type VisiblePluginEntry } from "@/lib/plugins";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { shellText } from "@/locales/workspace";
import { PluginWidgetCard } from "./plugin-widget-card";
import { parseDashboardSpec, type DashboardSpec, type DashboardWidget } from "./types";
import { DashboardWidgetCard } from "./widget-card";
import { WidgetConfigDialog } from "./widget-config-dialog";

export interface PluginBoardPageProps {
  pluginName: string;
  pageID: string;
  title: string;
  pkg?: VisiblePluginEntry;
  crumbs: BreadcrumbSegment[];
  navigate: (href: string) => void;
  onRefreshCatalog: () => Promise<unknown>;
  embedded?: boolean;
}

type RawBoardWidget = Record<string, unknown> & {
  id: string;
  type: DashboardWidget["type"];
  title?: string;
  span?: number;
};

interface RawBoardDocument {
  version: 1;
  description?: string;
  widgets: RawBoardWidget[];
}

const SPAN_WRAP_CLASS: Record<number, string> = {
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

function isSymbolicRef(value: unknown): boolean {
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const rec = value as Record<string, unknown>;
  return typeof rec.$config === "string" || typeof rec.$template === "string";
}

function parseRawBoardObject(raw: unknown): RawBoardDocument {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return { version: 1, widgets: [] };
  }
  const obj = raw as Record<string, unknown>;
  const widgets = Array.isArray(obj.widgets)
    ? obj.widgets.filter((item): item is RawBoardWidget => Boolean(item && typeof item === "object" && !Array.isArray(item)))
    : [];
  return {
    version: 1,
    ...(typeof obj.description === "string" && obj.description ? { description: obj.description } : {}),
    widgets: widgets.map((w) => ({ ...w })),
  };
}

function parseDisplayBoardObject(raw: unknown): DashboardSpec {
  if (!raw || typeof raw !== "object") {
    return { version: 1, widgets: [] };
  }
  return parseDashboardSpec(JSON.stringify(raw)).spec;
}

function mergeWidgetDeltaIntoRaw(
  rawWidget: RawBoardWidget | undefined,
  prevDisplay: DashboardWidget | undefined,
  saved: DashboardWidget,
): RawBoardWidget {
  const next: RawBoardWidget = rawWidget ? { ...rawWidget } : { id: saved.id, type: saved.type };
  next.id = saved.id;
  next.type = saved.type;
  next.title = saved.title;
  next.span = typeof saved.span === "number" && saved.span >= 1 && saved.span <= 12 ? Math.round(saved.span) : 6;

  if (saved.height) next.height = saved.height;
  else delete next.height;
  if (saved.viewID) next.viewID = saved.viewID;
  else delete next.viewID;
  if (saved.dateTrunc) next.dateTrunc = saved.dateTrunc;
  else delete next.dateTrunc;
  if (saved.op) next.op = saved.op;
  else delete next.op;
  if (typeof saved.limit === "number" && saved.limit >= 1 && saved.limit <= 200) next.limit = Math.round(saved.limit);
  else delete next.limit;

  const preserveSymbolicOrUpdate = (key: "tableID" | "fieldID" | "groupByFieldID") => {
    const hadSymbolic = rawWidget && isSymbolicRef(rawWidget[key]);
    const prevResolved = prevDisplay?.[key];
    const nextVal = saved[key];
    if (hadSymbolic && nextVal === prevResolved) {
      next[key] = rawWidget[key];
      return;
    }
    if (nextVal) next[key] = nextVal;
    else delete next[key];
  };

  preserveSymbolicOrUpdate("tableID");
  preserveSymbolicOrUpdate("fieldID");
  preserveSymbolicOrUpdate("groupByFieldID");

  if (JSON.stringify(saved.filter ?? null) === JSON.stringify(prevDisplay?.filter ?? null) && rawWidget && "filter" in rawWidget) {
    next.filter = rawWidget.filter;
  } else if (saved.filter) {
    next.filter = saved.filter;
  } else {
    delete next.filter;
  }

  if (saved.type === "plugin") {
    if (saved.pluginPackage) next.pluginPackage = saved.pluginPackage;
    else delete next.pluginPackage;
    if (saved.pluginPanelID) next.pluginPanelID = saved.pluginPanelID;
    else delete next.pluginPanelID;
    if (saved.pluginConfig && Object.keys(saved.pluginConfig).length > 0) next.pluginConfig = saved.pluginConfig;
    else delete next.pluginConfig;
  }
  return next;
}

function reorderList<T>(items: readonly T[], fromIndex: number, toIndex: number): T[] {
  if (fromIndex < 0 || toIndex < 0 || fromIndex >= items.length || toIndex >= items.length || fromIndex === toIndex) {
    return [...items];
  }
  const next = [...items];
  const [moved] = next.splice(fromIndex, 1);
  next.splice(toIndex, 0, moved);
  return next;
}

export function PluginBoardPage({
  pluginName,
  pageID,
  title,
  pkg,
  crumbs,
  navigate,
  onRefreshCatalog,
  embedded = false,
}: PluginBoardPageProps) {
  const { isAdmin } = useSession();
  const queryClient = useQueryClient();
  const boardQuery = useQuery(pluginBoardQuery(pluginName, pageID));

  const [rawSpec, setRawSpec] = useState<RawBoardDocument>({ version: 1, widgets: [] });
  const [displaySpec, setDisplaySpec] = useState<DashboardSpec>({ version: 1, widgets: [] });
  const [digest, setDigest] = useState("");
  const [editing, setEditing] = useState(false);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string>();
  const [conflict, setConflict] = useState(false);
  const [configTarget, setConfigTarget] = useState<{ mode: "add" } | { mode: "edit"; widget: DashboardWidget } | null>(null);
  const [convertConfirmOpen, setConvertConfirmOpen] = useState(false);
  const [converting, setConverting] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [sidebarBusy, setSidebarBusy] = useState(false);
  const [undoBusy, setUndoBusy] = useState(false);
  const [draggedWidgetID, setDraggedWidgetID] = useState<string | null>(null);
  const [dragOverWidgetID, setDragOverWidgetID] = useState<string | null>(null);

  const data = boardQuery.data;
  const editable = Boolean(data?.editable && isAdmin);
  const isLocal = (data?.origin ?? pkg?.origin) === "local";
  const sidebarPinned = Boolean(pkg && isPagePinned(pkg, pageID));

  useEffect(() => {
    if (!data) return;
    setRawSpec(parseRawBoardObject(data.board));
    setDisplaySpec(parseDisplayBoardObject(data.resolvedBoard));
    setDigest(data.digest);
    setConflict(false);
    setSaveError(undefined);
  }, [data]);

  async function persistRawSpec(nextRaw: RawBoardDocument, nextDisplay: DashboardSpec) {
    if (!editable || !digest) return;
    setSaving(true);
    setSaveError(undefined);
    setConflict(false);
    try {
      const payload: Record<string, unknown> = {
        version: 1,
        ...(nextRaw.description?.trim() ? { description: nextRaw.description.trim() } : {}),
        widgets: nextRaw.widgets,
      };
      const res = await unwrap<Schemas["http.PluginBoardWriteResp"]>(
        client.PUT("/api/v1/plugins/{name}/board/{pageID}", {
          params: { path: { name: pluginName, pageID } },
          body: {
            ifMatchDigest: digest,
            board: payload,
          },
        }),
      );
      setDigest(res.digest);
      setRawSpec(nextRaw);
      setDisplaySpec(nextDisplay);
      void queryClient.invalidateQueries({ queryKey: pluginKeys.board(pluginName, pageID) });
      void onRefreshCatalog();
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setConflict(true);
        return;
      }
      setSaveError(errorMessage(err));
    } finally {
      setSaving(false);
    }
  }

  async function reloadLatest() {
    setConflict(false);
    setSaveError(undefined);
    await boardQuery.refetch();
  }

  function handleSaveWidget(saved: DashboardWidget) {
    const rawByID = new Map(rawSpec.widgets.map((w) => [w.id, w]));
    const displayByID = new Map(displaySpec.widgets.map((w) => [w.id, w]));
    const exists = rawByID.has(saved.id);
    const mergedRaw = mergeWidgetDeltaIntoRaw(rawByID.get(saved.id), displayByID.get(saved.id), saved);
    const nextRawWidgets = exists
      ? rawSpec.widgets.map((w) => (w.id === saved.id ? mergedRaw : w))
      : [...rawSpec.widgets, mergedRaw];
    const nextDisplayWidgets = exists
      ? displaySpec.widgets.map((w) => (w.id === saved.id ? saved : w))
      : [...displaySpec.widgets, saved];
    setConfigTarget(null);
    void persistRawSpec(
      { ...rawSpec, widgets: nextRawWidgets },
      { ...displaySpec, widgets: nextDisplayWidgets },
    );
  }

  function handleRemoveWidget(widgetID: string) {
    void persistRawSpec(
      { ...rawSpec, widgets: rawSpec.widgets.filter((w) => w.id !== widgetID) },
      { ...displaySpec, widgets: displaySpec.widgets.filter((w) => w.id !== widgetID) },
    );
  }

  function handleReorderWidgets(fromID: string, toID: string) {
    if (!fromID || !toID || fromID === toID) return;
    const fromDisplayIdx = displaySpec.widgets.findIndex((w) => w.id === fromID);
    const toDisplayIdx = displaySpec.widgets.findIndex((w) => w.id === toID);
    if (fromDisplayIdx < 0 || toDisplayIdx < 0) return;

    const nextDisplayWidgets = reorderList(displaySpec.widgets, fromDisplayIdx, toDisplayIdx);
    const rawByID = new Map(rawSpec.widgets.map((w) => [w.id, w]));
    const nextRawWidgets: RawBoardWidget[] = [];
    for (const w of nextDisplayWidgets) {
      const original = rawByID.get(w.id);
      if (original) {
        nextRawWidgets.push(original);
        rawByID.delete(w.id);
      }
    }
    for (const leftover of rawByID.values()) {
      nextRawWidgets.push(leftover);
    }
    void persistRawSpec(
      { ...rawSpec, widgets: nextRawWidgets },
      { ...displaySpec, widgets: nextDisplayWidgets },
    );
  }

  function handleMoveWidget(index: number, delta: -1 | 1) {
    const target = index + delta;
    if (target < 0 || target >= displaySpec.widgets.length) return;
    handleReorderWidgets(displaySpec.widgets[index].id, displaySpec.widgets[target].id);
  }

  function handleDescriptionBlur(value: string) {
    const trimmed = value.trim();
    if (trimmed === (rawSpec.description ?? "")) return;
    void persistRawSpec(
      { ...rawSpec, description: trimmed || undefined },
      { ...displaySpec, description: trimmed || undefined },
    );
  }

  function handleDragStart(widgetID: string, event: DragEvent<HTMLDivElement>) {
    if (!editable || !editing) return;
    setDraggedWidgetID(widgetID);
    event.dataTransfer.effectAllowed = "move";
    event.dataTransfer.setData("text/plain", widgetID);
  }

  function handleDragOver(widgetID: string, event: DragEvent<HTMLDivElement>) {
    if (!editable || !editing) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = "move";
    if (dragOverWidgetID !== widgetID) {
      setDragOverWidgetID(widgetID);
    }
  }

  function handleDrop(targetWidgetID: string, event: DragEvent<HTMLDivElement>) {
    if (!editable || !editing) return;
    event.preventDefault();
    const sourceID = draggedWidgetID || event.dataTransfer.getData("text/plain");
    setDraggedWidgetID(null);
    setDragOverWidgetID(null);
    if (sourceID && sourceID !== targetWidgetID) {
      handleReorderWidgets(sourceID, targetWidgetID);
    }
  }

  function handleDragEnd() {
    setDraggedWidgetID(null);
    setDragOverWidgetID(null);
  }

  async function handleConvertToCode() {
    setConverting(true);
    try {
      await unwrap<Schemas["http.PluginBoardConvertResp"]>(
        client.POST("/api/v1/plugins/{name}/board/{pageID}/convert-to-code", {
          params: { path: { name: pluginName, pageID } },
        }),
      );
      toast.success(pt("ConvertToCodeSucceeded"));
      setConvertConfirmOpen(false);
      await queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
      await onRefreshCatalog();
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setConverting(false);
    }
  }

  async function handleExport() {
    if (exporting) return;
    setExporting(true);
    try {
      const res = await exportPluginBundle(pluginName, "json");
      if (res.warnings?.length) {
        toast.warning(`${pt("ExportWarningsTitle")}: ${res.warnings.join("; ")}`);
      } else {
        toast.success(formatMessage(pt("ExportSucceeded"), { filename: res.filename }));
      }
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setExporting(false);
    }
  }

  async function toggleSidebarPin() {
    if (!pkg || sidebarBusy) return;
    setSidebarBusy(true);
    try {
      const current = pkg.pinnedPages ?? [];
      const next = sidebarPinned ? current.filter((id) => id !== pageID) : [...current, pageID];
      await unwrap(client.PUT("/api/v1/plugins/{name}/pin", { params: { path: { name: pluginName } }, body: { pinnedPages: next } }));
      await queryClient.invalidateQueries({ queryKey: pluginKeys.all() });
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setSidebarBusy(false);
    }
  }

  async function handleUndo() {
    if (!pkg?.canUndo || undoBusy) return;
    setUndoBusy(true);
    try {
      await unwrap(client.POST("/api/v1/plugins/{name}/undo", { params: { path: { name: pluginName } } }));
      toast.success(pt("UndoSucceeded"));
      await Promise.all([boardQuery.refetch(), onRefreshCatalog()]);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setUndoBusy(false);
    }
  }

  const editControls = isAdmin ? (
    <div className="flex flex-wrap items-center gap-1.5">
      {editable && editing && (
        <Button size="sm" variant="outline" disabled={saving} onClick={() => setConfigTarget({ mode: "add" })}>
          <Plus className="size-3.5" aria-hidden />
          {shellText("DashboardAddWidget")}
        </Button>
      )}
      {editable && (
        <Button
          size="sm"
          variant={editing ? "default" : "outline"}
          disabled={saving}
          onClick={() => setEditing((v) => !v)}
        >
          {editing ? <Check className="size-3.5" aria-hidden /> : <Pencil className="size-3.5" aria-hidden />}
          {editing ? shellText("DashboardDoneEditing") : shellText("DashboardEdit")}
        </Button>
      )}
      {isLocal && (
        <Button size="sm" variant="outline" disabled={converting || saving} onClick={() => setConvertConfirmOpen(true)}>
          <Code2 className="size-3.5" aria-hidden />
          {pt("ConvertToCode")}
        </Button>
      )}
      {!embedded && (
        <Button size="sm" variant="outline" disabled={exporting} onClick={() => void handleExport()}>
          <Download className="size-3.5" aria-hidden />
          {pt("ExportShare")}
        </Button>
      )}
    </div>
  ) : undefined;

  return (
    <div data-page-content="" data-plugin-board-page={`${pluginName}/${pageID}`} className="flex h-full min-h-0 flex-1 flex-col overflow-y-auto">
      {!embedded ? (
        <PageHeader
          compact
          title={title}
          crumbs={crumbs}
          status={
            <div className="flex items-center gap-1.5">
              {saving && <span className="text-sm text-faint">{shellText("Sending")}</span>}
              {isAdmin && pkg?.canUndo && (
                <Button type="button" size="sm" variant="outline" disabled={undoBusy} onClick={() => void handleUndo()}>
                  <RotateCcw className="size-3.5" aria-hidden />
                  <span>{pt("UndoLastEdit")}</span>
                </Button>
              )}
              {isAdmin && (
                <Button
                  type="button"
                  size="sm"
                  variant={sidebarPinned ? "secondary" : "outline"}
                  disabled={sidebarBusy}
                  onClick={() => void toggleSidebarPin()}
                >
                  {sidebarPinned ? <PinOff className="size-3.5" aria-hidden /> : <Pin className="size-3.5" aria-hidden />}
                  <span>{sidebarPinned ? pt("UnpinFromSidebar") : pt("PinToSidebar")}</span>
                </Button>
              )}
            </div>
          }
          view={editControls}
          more={
            isAdmin
              ? [
                  {
                    label: pt("ManagePlugins"),
                    icon: Puzzle,
                    onClick: () => navigate(`/plugins?package=${encodeURIComponent(pluginName)}`),
                  },
                ]
              : []
          }
        />
      ) : (
        editControls && (
          <div className="flex shrink-0 items-center justify-end gap-2 border-b bg-muted/20 px-4 py-2">
            {saving && <span className="mr-auto text-xs text-faint">{shellText("Sending")}</span>}
            {editControls}
          </div>
        )
      )}

      <div className={cn("mx-auto flex w-full max-w-[1440px] flex-1 flex-col gap-4", embedded ? "px-4 py-3" : "px-5 py-4")}>
        {boardQuery.isError && (
          <p role="alert" className="rounded-control border border-destructive/30 bg-destructive-soft px-3 py-2 text-sm text-destructive">
            {errorMessage(boardQuery.error)}
          </p>
        )}

        {data && !data.editable && isAdmin && (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-card border bg-muted/40 px-3.5 py-2 text-xs text-muted-foreground">
            <span>{pt("BoardReadOnlyHint")}</span>
            <Button
              size="sm"
              variant="outline"
              onClick={() => navigate(`/plugins?package=${encodeURIComponent(pluginName)}`)}
            >
              <Copy className="size-3.5" aria-hidden />
              {pt("ForkToEditBoard")}
            </Button>
          </div>
        )}

        {data?.bindingRequired && (
          <div
            role="status"
            data-board-binding-required=""
            className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft px-3.5 py-2.5 text-sm text-foreground"
          >
            <span className="flex items-center gap-2">
              <AlertTriangle className="size-4 shrink-0 text-warning" aria-hidden />
              <span>{isAdmin ? pt("BoardBindingRequired") : pt("ContactAdminToConfigure")}</span>
            </span>
            {isAdmin && (
              <Button size="sm" variant="outline" onClick={() => navigate(`/plugins?package=${encodeURIComponent(pluginName)}`)}>
                {pt("Configure")}
              </Button>
            )}
          </div>
        )}

        {conflict && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-warning/40 bg-warning-soft px-3.5 py-2.5 text-sm text-foreground"
          >
            <span className="flex items-center gap-2">
              <AlertTriangle className="size-4 shrink-0 text-warning" aria-hidden />
              {shellText("DashboardConflict")}
            </span>
            <Button size="sm" variant="outline" onClick={() => void reloadLatest()}>
              <RefreshCw className="size-3.5" aria-hidden />
              {shellText("DashboardReloadLatest")}
            </Button>
          </div>
        )}

        {saveError && !conflict && (
          <p role="alert" className="rounded-control border border-destructive/30 bg-destructive-soft px-3 py-2 text-sm text-destructive">
            {saveError}
          </p>
        )}

        {editing && editable ? (
          <Input
            aria-label={shellText("Description")}
            placeholder={shellText("DashboardDescriptionPlaceholder")}
            defaultValue={rawSpec.description ?? ""}
            key={`desc-${digest}`}
            onBlur={(e) => handleDescriptionBlur(e.target.value)}
            className="max-w-2xl text-sm"
          />
        ) : (
          displaySpec.description && <p className="text-sm text-muted-foreground">{displaySpec.description}</p>
        )}

        {boardQuery.isPending ? (
          <p role="status" className="py-8 text-center text-sm text-muted-foreground">
            {shellText("Loading")}
          </p>
        ) : displaySpec.widgets.length === 0 ? (
          <div className="flex flex-col items-center justify-center rounded-card border border-dashed border-border bg-muted/20 px-6 py-16 text-center">
            <div className="mb-3 grid size-11 place-items-center rounded-dialog bg-muted text-muted-foreground">
              <LayoutDashboard className="size-5" aria-hidden />
            </div>
            <h2 className="text-base font-semibold text-foreground">{shellText("DashboardEmptyTitle")}</h2>
            <p className="mt-1 max-w-md text-sm text-muted-foreground">{shellText("DashboardEmptyHint")}</p>
            {editable && (
              <Button
                className="mt-4"
                variant="outline"
                onClick={() => {
                  setEditing(true);
                  setConfigTarget({ mode: "add" });
                }}
              >
                <Plus className="size-3.5" aria-hidden />
                {shellText("DashboardAddWidget")}
              </Button>
            )}
          </div>
        ) : (
          <div className="grid grid-cols-12 gap-4" data-dashboard-grid>
            {displaySpec.widgets.map((widget, index) => {
              const span = Math.max(1, Math.min(12, Math.round(widget.span ?? 6)));
              const wrapSpanClass = SPAN_WRAP_CLASS[span] ?? SPAN_WRAP_CLASS[6];
              const isDragTarget = dragOverWidgetID === widget.id && draggedWidgetID !== widget.id;
              return (
                <div
                  key={widget.id}
                  data-board-draggable={widget.id}
                  draggable={editable && editing}
                  onDragStart={(e) => handleDragStart(widget.id, e)}
                  onDragOver={(e) => handleDragOver(widget.id, e)}
                  onDrop={(e) => handleDrop(widget.id, e)}
                  onDragEnd={handleDragEnd}
                  className={cn(
                    wrapSpanClass,
                    "grid grid-cols-1",
                    editable && editing && "cursor-grab active:cursor-grabbing",
                    isDragTarget && "rounded-card ring-2 ring-primary/50",
                  )}
                >
                  <DashboardWidgetCard
                    widget={{ ...widget, span: 12 }}
                    dashboardID={`plugin:${pluginName}:${pageID}`}
                    isAdmin={isAdmin}
                    editing={editable && editing}
                    canMoveLeft={index > 0}
                    canMoveRight={index < displaySpec.widgets.length - 1}
                    onEdit={() => setConfigTarget({ mode: "edit", widget })}
                    onRemove={() => handleRemoveWidget(widget.id)}
                    onMoveLeft={() => handleMoveWidget(index, -1)}
                    onMoveRight={() => handleMoveWidget(index, 1)}
                    onNavigate={navigate}
                    renderPluginWidget={(w) => <PluginWidgetCard widget={w} dashboardID={`plugin:${pluginName}:${pageID}`} />}
                  />
                </div>
              );
            })}
          </div>
        )}
      </div>

      {editable && (
        <WidgetConfigDialog
          open={configTarget !== null}
          initial={configTarget?.mode === "edit" ? configTarget.widget : undefined}
          isAdmin={isAdmin}
          onClose={() => setConfigTarget(null)}
          onSave={handleSaveWidget}
        />
      )}

      <ConfirmDialog
        open={convertConfirmOpen}
        onOpenChange={setConvertConfirmOpen}
        title={pt("ConvertToCodeTitle")}
        description={pt("ConvertToCodeEffect")}
        confirmLabel={pt("ConvertToCode")}
        onConfirm={handleConvertToCode}
      />
    </div>
  );
}
