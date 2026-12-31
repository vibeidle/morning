import { useCallback, useEffect, useEffectEvent, useId, useLayoutEffect, useMemo, useReducer, useRef, useState, type ClipboardEvent, type DragEvent, type KeyboardEvent, type MouseEvent, type PointerEvent as ReactPointerEvent, type RefObject } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useElementScrollRestoration, useRouter, type AnyRouter } from "@tanstack/react-router";
import { useVirtualizer } from "@tanstack/react-virtual";
import { ChevronDown, ChevronUp, Plus, Rows3, Search, Settings, X } from "lucide-react";
import { toast } from "sonner";
import { FilePreviewDrawer } from "@/components/files/file-preview-drawer";
import {
  PluginActionPanelDialog,
  RowMenuPluginActionItems,
  TableToolbarPluginActions,
  type ActivePluginActionDialog,
} from "@/components/plugins/table-plugin-actions";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Input } from "@/components/ui/form";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/menu";
import { FieldSidePanel, RelationTarget, TableTools, ToolDialog } from "@/components/workspace/definition";
import { FieldConfigPopover, FilterToolbar, SortPopover } from "@/components/workspace/view-controls";
import { ApiError, client, errorMessage, type Schemas } from "@/lib/api";
import { useOptionalAdmin } from "@/lib/auth";
import { canAccessPluginViews, useCachedMePrincipal } from "@/lib/plugins";
import { copyTextToClipboard } from "@/lib/clipboard";
import { browserDropFiles, uploadDropError, useFileDropHandles, type UploadSource } from "@/lib/file-upload";
import { useLeaveGuard, useReloadGuard } from "@/lib/leave-guard";
import { isPrimaryModifier } from "@/lib/platform";
import { object, parentPath, readOnly, requestID, type Receipt, type WorkspaceNode } from "@/lib/workspace";
import { workspaceKeys } from "@/lib/workspace-listing";
import { captionToWorkspaceRefs, emptyWorkspaceRefs, mergeWorkspaceRefs, RefsProvider, type WorkspaceRefs } from "@/lib/workspace-refs";
import { admitView, exactNumber, readDetails, readExactMany, readRows, readStats, readTable, readView, referenceKind, rowTitle, sameCell, visibleFields, WorkspaceReadMismatch, WorkspaceRowVersionMismatch, type FieldInfo, type Row, type Table, type Update, type View } from "@/lib/workspace-rows";
import { copyTSV, formatPasteError, PasteError, planPaste, type PasteErrorDetail } from "@/lib/workspace-clipboard";
import { combineTableFilters, completeOptions, kinds, moveBefore, normalizeSchemaName, type Kind, type OptionOp } from "@/lib/workspace-fields";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { FieldIcon } from "./field-icon";
import { TableSelect } from "./table-select";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { shellText, tableFieldTerm, tableText as wt, workspaceLocale, type workspaceEnglish } from "@/locales/workspace";
import { useLocale } from "@/locales/runtime";
import { translateWorkspaceError } from "@/locales/errors";
import { advanceViewPins, replaceViewPin, workspaceViewPin } from "@/lib/workspace-view-history";
import { attachmentIDs, attachmentToFileItem, MAX_ATTACHMENTS_PER_CELL, removeAttachmentID, resolveAttachmentItems, uploadAttachmentBatch } from "./attachment-cell";
import { BoardView } from "./board-view";
import { CalendarView } from "./calendar-view";
import { CreateRecordDrawer } from "./create-record-drawer";
import { GanttView } from "./gantt-view";
import {
  BitmapLRU,
  CanvasAriaShadowLayer,
  clampColWidth,
  CoordinateManager,
  DEFAULT_GUTTER_WIDTH,
  HEADER_HEIGHT,
  hitTestAttachmentThumb,
  readCanvasPalette,
  renderCanvasGrid,
  WIDE_TABLE_COL_THRESHOLD,
  type CanvasAttachmentItem,
  type CanvasCellCoord,
  type CanvasColumn,
  type CanvasFillPreview,
  type CanvasPalette,
  type CanvasSelectionRect,
  type RowDensity,
} from "./canvas";
import { auditKind, canClear, canEdit, displayCellValue, displayedValue, formatInteger, optionKind, optionValue, textValue, webHref, type CellSurfaceHandle } from "./cell-surface";
import { dateDraft, dateValue } from "./date";
import { computeMoveTarget, gridBounds, gridMachine, resolveOptionChoice, type Cell, type GridEvent, type GridState, type ReferenceCaption } from "./machine";
import { PluginTableView } from "./plugin-table-view";
import { referenceCaptions, referenceDuplicates, referenceIDs } from "./references";
import { RowPeek, rowDetailsTitle } from "./row-peek";
import { effectiveRecordPageMode, type RecordPageMode } from "./record-page";
import { collectSearchMatches, computeScrollTargetForCell, resolveTableSearch } from "./search-matches";
import { useTableStore } from "./table-store";
import { TimelineView } from "./timeline-view";
import { useOptimisticInserts, type InsertDraft, type InsertGridBridge, type OptimisticInsertsHandle } from "./use-optimistic-inserts";
import { useViewSession, type ViewPresentationSyncEvent } from "./view-session";
import { useViewDefinitions, ViewTabs } from "./view-tabs";
import { matchTableSkeletonQuery, matchTableValuesQuery, tableKeys } from "./window";
import { useCellWrites, useDefinitionWrites, type DeleteTarget } from "./writes";

const emptyState: GridState = {};
const EMPTY_NON_TABLE_ROW_IDS: string[] = [];
const PROXY_SENTINEL = " \u200B";
const MAX_UNDO_STACK = 50;
type UndoEntry = { rowID: string; fieldID: string; before: unknown; after: unknown };
type UndoBatch = UndoEntry[];
type GridMessage = { key: keyof typeof workspaceEnglish; row?: number | string; field?: string } | { paste: PasteErrorDetail } | { code: string; message?: string } | { error: unknown } | { message: string };

function isEditableNonProxyTarget(target: EventTarget | null, proxy: HTMLTextAreaElement | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (proxy && target === proxy) return false;
  if (target.isContentEditable) return true;
  const tag = target.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";
}

function hasOpenModalOverlay(): boolean {
  return Boolean(document.querySelector('[role="dialog"], [role="alertdialog"], [role="menu"]'));
}
class TruncatedRowChangedError extends Error {
  constructor() {
    super("truncated_row_changed");
  }
}
const DENSITY_OPTIONS: ReadonlyArray<{ value: RowDensity; labelKey: keyof typeof workspaceEnglish; lines: number }> = [
  { value: "short", labelKey: "RowHeightShort", lines: 1 },
  { value: "medium", labelKey: "RowHeightMedium", lines: 2 },
  { value: "tall", labelKey: "RowHeightTall", lines: 3 },
  { value: "extraTall", labelKey: "RowHeightExtraTall", lines: 4 },
];

export type SelectionAggregation = {
  cellCount: number;
  nonEmptyCount: number;
  numericOnly: boolean;
  sum?: number;
  avg?: number;
  max?: number;
};

export function computeSelectionStats(
  range: CanvasSelectionRect | null,
  rows: readonly Row[],
  hydrated: ReadonlyMap<string, Row>,
  fields: readonly FieldInfo[],
): SelectionAggregation | undefined {
  if (!range) return undefined;
  const cellCount = (range.bottom - range.top + 1) * (range.right - range.left + 1);
  if (cellCount <= 1) return undefined;
  let nonEmptyCount = 0;
  let numericOnly = true;
  let sum = 0;
  let numericCount = 0;
  let max = -Infinity;
  for (let c = range.left; c <= range.right; c++) {
    const field = fields[c];
    if (!field) continue;
    if (field.kind !== "number") numericOnly = false;
    for (let r = range.top; r <= range.bottom; r++) {
      const base = rows[r];
      if (!base) continue;
      const row = hydrated.get(base.rowID) ?? base;
      const raw = row.values[field.id];
      const empty = raw === undefined || raw === null || raw === "" || (Array.isArray(raw) && raw.length === 0);
      if (empty) continue;
      nonEmptyCount++;
      if (field.kind === "number" && typeof raw === "number" && Number.isFinite(raw)) {
        sum += raw;
        numericCount++;
        if (raw > max) max = raw;
      }
    }
  }
  if (numericOnly && numericCount > 0) {
    return {
      cellCount,
      nonEmptyCount,
      numericOnly: true,
      sum,
      avg: sum / numericCount,
      max,
    };
  }
  return { cellCount, nonEmptyCount, numericOnly: false };
}

function RowHeightThumbnail({ density }: { density: RowDensity }) {
  const dividers =
    density === "short"
      ? "M1 10H43M1 20H43M1 30H43"
      : density === "medium"
        ? "M1 14H43M1 27H43"
        : density === "tall"
          ? "M1 20H43"
          : "";
  const lines =
    density === "short"
      ? "M6 5H30M6 15H34M6 25H26M6 35H32"
      : density === "medium"
        ? "M6 6H30M6 10H22M6 19H34M6 23H24M6 32H28"
        : density === "tall"
          ? "M6 6H32M6 11H28M6 15H20M6 26H34M6 31H26M6 35H18"
          : "M6 8H34M6 14H30M6 20H32M6 26H24M6 32H18";
  return (
    <svg aria-hidden="true" width="44" height="40" viewBox="0 0 44 40" className="block shrink-0">
      <rect x="0.5" y="0.5" width="43" height="39" rx="4" fill="var(--background)" stroke="var(--border)" />
      {dividers && <path d={dividers} stroke="var(--border)" fill="none" />}
      <path d={lines} stroke="var(--muted-foreground)" strokeWidth="2" strokeLinecap="round" fill="none" />
    </svg>
  );
}
const IS_JSDOM = typeof navigator !== "undefined" && /jsdom/i.test(navigator.userAgent);
const inspectedReloads = new WeakSet<AnyRouter>();

type RouteGuardArgs = {
  current: { pathname: string; search: unknown };
  next: { pathname: string; search: unknown };
};

function sameTableViewSwitch(args?: RouteGuardArgs) {
  if (!args || args.current.pathname !== args.next.pathname) return false;
  const currentSearch = object(args.current.search);
  const nextSearch = object(args.next.search);
  const before = Object.entries(currentSearch).filter(([key, value]) => key !== "view" && key !== "viewETag" && value !== undefined);
  const after = Object.entries(nextSearch).filter(([key, value]) => key !== "view" && key !== "viewETag" && value !== undefined);
  if (before.length !== after.length || !before.every(([key, value]) => nextSearch[key] === value)) return false;
  return currentSearch.view !== nextSearch.view || currentSearch.viewETag !== nextSearch.viewETag;
}

function RouteGuard({ guard, blocked }: { guard: (args?: RouteGuardArgs) => Promise<boolean>; blocked: boolean }) {
  useLeaveGuard({ shouldBlockFn: args => guard(args), shouldBlockReload: () => guard(), enableBeforeUnload: blocked });
  return null;
}

function ReloadGuard({ guard, blocked }: { guard: () => Promise<boolean>; blocked: boolean }) {
  useReloadGuard(blocked, guard);
  return null;
}

function ViewScrollReset({ viewID, viewport }: { viewID: string; viewport: RefObject<HTMLDivElement | null> }) {
  const previousViewID = useRef(viewID);
  useLayoutEffect(() => {
    if (previousViewID.current === viewID) return;
    previousViewID.current = viewID;
    const element = viewport.current;
    if (!element) return;
    element.scrollTop = 0;
    element.scrollLeft = 0;
  }, [viewID, viewport]);
  return null;
}

function GridScrollRestorer({ id, locationKey, viewport, ready, totalHeight }: { id: string; locationKey: string; viewport: RefObject<HTMLDivElement | null>; ready: boolean; totalHeight: number }) {
  const entry = useElementScrollRestoration({ id });
  const restored = useRef<string>(undefined);
  useLayoutEffect(() => {
    const element = viewport.current;
    if (!element || !entry || (!entry.scrollX && !entry.scrollY)) return;
    const targetKey = `${locationKey}:${id}:${entry.scrollX}:${entry.scrollY}`;
    if (restored.current === targetKey) return;
    if (element.scrollTop !== 0 || element.scrollLeft !== 0) {
      restored.current = targetKey;
      return;
    }
    const maxY = Math.max(0, element.scrollHeight - element.clientHeight);
    const maxX = Math.max(0, element.scrollWidth - element.clientWidth);
    if ((entry.scrollY > maxY || entry.scrollX > maxX) && !ready) return;
    element.scrollLeft = entry.scrollX;
    element.scrollTop = entry.scrollY;
    restored.current = targetKey;
  }, [id, locationKey, entry, viewport, ready, totalHeight]);
  return null;
}

function ReadFailure({ error, retry, busy }: { error: Error; retry: () => void; busy: boolean }) {
  const problem = error instanceof ApiError ? error.data as Schemas["http.WorkspaceErrorResp"] | undefined : undefined;
  return <div role="alert" className="flex flex-wrap items-center gap-2 px-3 py-2 text-sm">
    <span>{shellText("RowsLoadError")} {errorMessage(error)}</span>
    {problem?.code === "limit_exceeded" && problem.layer && <span>{problem.layer}: {problem.actual} / {problem.limit} {problem.unit}</span>}
    <Button size="sm" variant="outline" disabled={busy} onClick={retry}>{shellText("Retry")}</Button>
  </div>;
}

function ViewNeedsRepairPanel({
  table,
  view,
  tools,
  preview,
  onRefresh,
}: {
  table: Table;
  view: View;
  tools: ReturnType<typeof useDefinitionWrites>;
  preview: boolean;
  onRefresh: () => void;
}) {
  const selectFields = table.fields.filter(field => field.kind === "select" && !field.config.multiple);
  const dateFields = table.fields.filter(field => ["date", "createdAt", "updatedAt"].includes(field.kind));
  const hasGroupIssue = view.issues.some(issue => issue.fieldPath === "/groupByFieldID") || (view.view.layout === "board" && !selectFields.some(field => field.id === view.view.groupByFieldID));
  const requiresDateField = view.view.layout === "calendar" || view.view.layout === "gantt";
  const hasDateIssue = view.issues.some(issue => issue.fieldPath === "/dateFieldID") || (requiresDateField && !dateFields.some(field => field.id === view.view.dateFieldID));
  const [groupChoice, setGroupChoice] = useState(() => selectFields[0]?.id ?? "");
  const [dateChoice, setDateChoice] = useState(() => dateFields.find(field => field.kind === "date")?.id ?? dateFields[0]?.id ?? "");
  const effectiveGroupChoice = selectFields.some(field => field.id === groupChoice) ? groupChoice : (selectFields[0]?.id ?? "");
  const effectiveDateChoice = dateFields.some(field => field.id === dateChoice)
    ? dateChoice
    : requiresDateField
      ? (dateFields[0]?.id ?? "")
      : "";

  return (
    <div className="space-y-3 p-4 text-sm">
      <div role={preview || !view.issues.length ? "alert" : undefined} data-view-needs-repair="" className="space-y-2 rounded-card border border-warning/40 bg-warning-soft/50 p-3">
        <p className="font-medium text-foreground">{wt("RepairView")}</p>
        {(preview || !view.issues.length) && view.issues.length > 0 && (
          <ul className="list-disc space-y-0.5 pl-5 text-xs text-muted-foreground">
            {view.issues.map(issue => (
              <li key={`${issue.fieldPath}-${issue.fieldID}-${issue.reason}`}>
                {[issue.lastName, issue.fieldID, issue.fieldPath, issue.reason].filter(Boolean).join(" · ")}
              </li>
            ))}
          </ul>
        )}
        {!preview && hasGroupIssue && (
          <div className="space-y-2 pt-1">
            <p className="text-xs text-muted-foreground">{wt("RepairBoardGroupHint")}</p>
            {selectFields.length > 0 ? (
              <div className="flex flex-wrap items-center gap-2">
                <TableSelect
                  aria-label={wt("GroupByField")}
                  value={effectiveGroupChoice}
                  size="sm"
                  className="max-w-64"
                  options={selectFields.map(field => ({
                    value: field.id,
                    label: field.name,
                    icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                  }))}
                  onChange={setGroupChoice}
                />
                <Button
                  type="button"
                  size="sm"
                  disabled={tools.busy || !effectiveGroupChoice}
                  onClick={() => tools.patchView({ groupByFieldID: effectiveGroupChoice })}
                >
                  {wt("RepairApply")}
                </Button>
              </div>
            ) : (
              <p className="text-xs text-destructive">{wt("NoSelectFieldsForBoard")}</p>
            )}
          </div>
        )}
        {!preview && hasDateIssue && (
          <div className="space-y-2 pt-1">
            <p className="text-xs text-muted-foreground">
              {wt(view.view.layout === "calendar" ? "RepairCalendarDateHint" : view.view.layout === "gantt" ? "RepairGanttDateHint" : "RepairTimelineDateHint")}
            </p>
            {requiresDateField && dateFields.length === 0 ? (
              <p className="text-xs text-destructive">{wt("NoDateFieldsForView")}</p>
            ) : (
              <div className="flex flex-wrap items-center gap-2">
                <TableSelect
                  aria-label={wt("DateField")}
                  value={effectiveDateChoice}
                  size="sm"
                  className="max-w-64"
                  options={[
                    ...(!requiresDateField ? [{ value: "", label: wt("DateFieldDefault") }] : []),
                    ...dateFields.map(field => ({
                      value: field.id,
                      label: field.name,
                      icon: <FieldIcon kind={field.kind} className="size-3.5" />,
                    })),
                  ]}
                  onChange={setDateChoice}
                />
                <Button
                  type="button"
                  size="sm"
                  disabled={tools.busy || (requiresDateField && !effectiveDateChoice)}
                  onClick={() => tools.patchView({ dateFieldID: effectiveDateChoice || null })}
                >
                  {wt("RepairApply")}
                </Button>
              </div>
            )}
          </div>
        )}
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <Button size="sm" variant="outline" onClick={onRefresh}>{wt("Refresh")}</Button>
        {!preview && <Button size="sm" variant="outline" onClick={() => tools.open("Fields")}>{wt("Fields")}</Button>}
        {!preview && <Button size="sm" variant="outline" disabled={tools.busy || !view.view.filter} onClick={() => tools.patchView({ filter: null })}>{wt("ClearFilter")}</Button>}
      </div>
    </div>
  );
}

type TableCoreGridProps = { node: WorkspaceNode; editNewTable?: boolean; viewID?: string; viewETag?: string; viewETags?: Record<string, string>; onViewETagChange?: (viewID: string, viewETag: string) => void; rowID?: string; fieldPath?: string; openRow?: (rowID: string) => void; closeRow?: () => void; onRowTitleChange?: (title: string) => void; onPendingChange?: (unresolved: number, active: number) => void; onViewChange?: (viewID: string) => void; onTotalChange?: (total: number) => void; preview?: boolean; fullHeight?: boolean; pageSize?: number };

export function TableCoreGrid(props: TableCoreGridProps) {
  const writes = useCellWrites(props.node.id!);
  return <TableCoreGridWithWrites {...props} writes={writes} />;
}

export function TableCoreGridWithWrites({ node, editNewTable, viewID, viewETag, viewETags, onViewETagChange, rowID, fieldPath, openRow, closeRow, onRowTitleChange, onPendingChange, onViewChange, onTotalChange, preview = false, fullHeight = false, pageSize = 500, writes }: TableCoreGridProps & { writes: ReturnType<typeof useCellWrites> }) {
  const tableID = node.id!;
  const cache = useQueryClient();
  const tabsID = useId();
  const router = useRouter({ warn: false });
  const entry = !preview ? router?.state.location.state.__TSR_key : undefined;
  const newTableID = editNewTable && !preview ? router?.state.location.state.newTableID : undefined;
  const [reloadEntry, setReloadEntry] = useState(() => {
    if (!entry || !router || inspectedReloads.has(router)) return undefined;
    const navigation = performance.getEntriesByType("navigation")[0] as PerformanceNavigationTiming | undefined;
    return navigation?.type === "reload" && navigation.name === location.href ? entry : undefined;
  });
  const inserts = useOptimisticInserts(tableID, writes);
  const pendingCount = Object.keys(writes.pending).length + Number(!!writes.deletion) + Number(!!writes.duplicate) + inserts.activeCount + inserts.failedCount;
  const acceptedVersion = viewETags?.[viewID ?? ""];
  const tableQuery = useQuery({ queryKey: tableKeys.table(tableID), queryFn: ({ signal }) => readTable(tableID, signal), retry: false, refetchOnMount: preview || acceptedVersion || viewETag ? "always" : undefined });
  const refetchTable = tableQuery.refetch;
  useEffect(() => {
    if (preview || !router) return;
    if (reloadEntry) inspectedReloads.add(router);
    return router.history.subscribe(({ action, location }) => {
      setReloadEntry(undefined);
      if (action.type === "PUSH" || action.type === "REPLACE" || location.pathname !== "/workspace") return;
      const params = new URLSearchParams(location.search);
      if (params.has("viewETag") && (params.has("nodeID") ? params.get("nodeID") === tableID : params.get("path") === node.path))
        void refetchTable();
    });
  }, [node.path, preview, refetchTable, reloadEntry, router, tableID]);
  const table = tableQuery.data;
  const unresolvedCount = writes.unresolvedCount + inserts.failedCount;
  useEffect(() => { onPendingChange?.(unresolvedCount, pendingCount); }, [onPendingChange, unresolvedCount, pendingCount]);
  useEffect(() => () => onPendingChange?.(0, 0), [onPendingChange]);
  const lastDefinitionETag = useRef(table?.definitionETag);
  const [propertiesChanged, setPropertiesChanged] = useState(false);
  useEffect(() => {
    if (table?.definitionETag && lastDefinitionETag.current && lastDefinitionETag.current !== table.definitionETag && !writes.isOwnDefinitionETag(table.definitionETag)) {
      setPropertiesChanged(true);
    }
    if (table?.definitionETag) lastDefinitionETag.current = table.definitionETag;
  }, [table?.definitionETag, writes]);
  const [selectedView, setSelectedView] = useState(viewID);
  const [renameNewView, setRenameNewView] = useState<string>();
  const activeView = (onViewChange ? viewID : selectedView) ?? table?.defaultView.view.id;
  const acceptedViewETag = viewETags?.[activeView ?? ""];
  const routePin = entry ? workspaceViewPin(router, tableID, activeView, viewETag) : undefined;
  const expectedVersion = routePin?.tag ?? acceptedViewETag ?? viewETag;
  const selectView = (id: string) => {
    if (onViewChange) onViewChange(id);
    else setSelectedView(id);
  };
  const currentViewKeyETag = table?.views.find(view => view.id === activeView)?.viewETag;
  const viewQuery = useQuery({
    queryKey: tableKeys.view(tableID, activeView ?? "", currentViewKeyETag),
    queryFn: ({ signal }) => readView(table!, activeView!, signal, false),
    initialData: () => {
      if (!table || activeView !== table.defaultView.view.id) return;
      try { return admitView(table, activeView, table.defaultView, false); } catch { return; }
    },
    enabled: !!table && !tableQuery.error && !!table.views.find(view => view.id === activeView),
    retry: false,
  });
  const previousViewKeyRef = useRef<{ tableID: string; viewID: string; etag: string } | undefined>(undefined);
  useEffect(() => {
    const prev = previousViewKeyRef.current;
    if (prev && prev.tableID === tableID && prev.viewID === activeView && prev.etag !== currentViewKeyETag) {
      cache.removeQueries({ queryKey: tableKeys.view(prev.tableID, prev.viewID, prev.etag), exact: true });
    }
    previousViewKeyRef.current = activeView && currentViewKeyETag ? { tableID, viewID: activeView, etag: currentViewKeyETag } : undefined;
  }, [activeView, cache, currentViewKeyETag, tableID]);
  const currentVersion = (acceptedViewETag || viewETag) && entry && entry === reloadEntry && viewQuery.data ? viewQuery.data.viewETag : expectedVersion;
  const tools = useDefinitionWrites(table, viewQuery.data, selectView, async (before, item, latest) => {
    if (before.name !== latest.name) {
      void cache.invalidateQueries({ queryKey: ["workspace-node", { nodeID: tableID }], exact: true });
      void cache.invalidateQueries({ queryKey: ["workspace-node", { path: node.path }], exact: true });
      void cache.invalidateQueries({ queryKey: workspaceKeys.childrenPath(parentPath(before.path)) });
    }
    const change = advanceViewPins(router ?? undefined, before, item, latest).get(activeView ?? before.defaultView.view.id);
    if (change && change.from === viewQuery.data?.viewETag && (!expectedVersion || expectedVersion === change.from) && entry && router)
      await replaceViewPin(router, entry, before, activeView ?? before.defaultView.view.id, change.to);
  }, latest => writes.acknowledgeDefinitionETag(latest.definitionETag));
  useEffect(() => {
    if (entry && router && table && activeView && currentVersion && currentVersion !== (acceptedViewETag ?? viewETag))
      void replaceViewPin(router, entry, table, activeView, currentVersion);
  }, [entry, router, table, activeView, currentVersion, acceptedViewETag, viewETag]);
  const error = tableQuery.error ?? viewQuery.error;
  const mismatchedVersion = !!(currentVersion && viewQuery.data && currentVersion !== viewQuery.data.viewETag);
  const quarantineDeletion = writes.quarantineDeletion;
  useEffect(() => {
    if (error instanceof WorkspaceReadMismatch || mismatchedVersion) quarantineDeletion();
  }, [error, mismatchedVersion, quarantineDeletion]);
  if (error) return <>
    {router && !!pendingCount && <RouteGuard guard={() => Promise.resolve(true)} blocked />}
    <ReadFailure error={error} retry={() => { void (tableQuery.error ? tableQuery.refetch() : viewQuery.refetch()); }} busy={tableQuery.isFetching || viewQuery.isFetching} />
  </>;
  if (!table || !viewQuery.data) return <p role="status">{wt("Loading")}</p>;
  if (currentVersion && currentVersion !== viewQuery.data.viewETag) return <p role="alert">{wt("ReadMismatch")}</p>;
  const currentView = viewQuery.data;
  if (currentView.status !== "ready") return <section aria-label={table.name} className="flex flex-col">
    <ViewTabs table={table} view={currentView} tools={tools} selectView={selectView} tabsID={tabsID} manage={!preview} setRenameNewView={setRenameNewView} />
    <div id={`${tabsID}-panel`} role="tabpanel" aria-labelledby={`${tabsID}-${currentView.view.id}`}>
      <ViewNeedsRepairPanel table={table} view={currentView} tools={tools} preview={preview} onRefresh={() => void tableQuery.refetch()} />
      {!preview && <TableTools table={table} view={currentView} tools={tools} rowsKey={table.definitionETag} />}
    </div>
  </section>;
  return <LoadedGrid table={table} view={currentView} tools={tools} writes={writes} inserts={inserts} initialRow={rowID} fieldPath={fieldPath} openRow={openRow} closeRow={closeRow} onRowTitleChange={onRowTitleChange} onTotalChange={onTotalChange} selectView={selectView} propertiesChanged={propertiesChanged} reloadProperties={async () => {
    const result = await tableQuery.refetch();
    if (!result.error) {
      if (result.data?.definitionETag) {
        writes.acknowledgeDefinitionETag(result.data.definitionETag);
        lastDefinitionETag.current = result.data.definitionETag;
      }
      setPropertiesChanged(false);
    }
  }} onViewPresentationSync={async event => {
    const currentTable = cache.getQueryData<Table>(tableKeys.table(tableID)) ?? table;
    const viewIDToSync = activeView ?? currentTable.defaultView.view.id;
    const previousETag =
      currentTable.views.find(item => item.id === viewIDToSync)?.viewETag
      ?? (currentTable.defaultView.view.id === viewIDToSync ? currentTable.defaultView.viewETag : undefined)
      ?? viewQuery.data?.viewETag;
    const baseView =
      event.view
      ?? (previousETag ? cache.getQueryData<View>(tableKeys.view(tableID, viewIDToSync, previousETag)) : undefined)
      ?? viewQuery.data;
    if (!baseView) return;
    const mergedView: View = {
      ...baseView,
      viewETag: event.viewETag,
      view: {
        ...baseView.view,
        ...(event.patch?.rowHeight !== undefined ? { rowHeight: event.patch.rowHeight } : {}),
        ...(event.patch?.frozenFieldID !== undefined ? { frozenFieldID: event.patch.frozenFieldID || undefined } : {}),
        ...(event.patch?.coverFieldID !== undefined ? { coverFieldID: event.patch.coverFieldID || undefined } : {}),
        ...(event.patch?.calendarMode !== undefined ? { calendarMode: event.patch.calendarMode || undefined } : {}),
        ...(event.patch?.ganttScale !== undefined ? { ganttScale: event.patch.ganttScale || undefined } : {}),
        ...(event.patch?.ganttRowMode !== undefined ? { ganttRowMode: event.patch.ganttRowMode || undefined } : {}),
      },
    };
    const nextTable: Table = {
      ...currentTable,
      views: currentTable.views.map(item =>
        item.id === viewIDToSync
          ? { ...item, viewETag: event.viewETag, queryRev: mergedView.queryRev, status: mergedView.status }
          : item,
      ),
      defaultView: currentTable.defaultView.view.id === viewIDToSync ? mergedView : currentTable.defaultView,
    };
    const syntheticItem = {
      action: "updateView",
      status: "applied",
      nodeID: currentTable.id,
      viewID: viewIDToSync,
      viewETag: event.viewETag,
    } as NonNullable<Receipt["items"]>[number];
    const change = advanceViewPins(router ?? undefined, currentTable, syntheticItem, nextTable).get(viewIDToSync);
    if (change && (!entry || !router)) {
      onViewETagChange?.(viewIDToSync, change.to);
    }
    cache.setQueryData<View>(tableKeys.view(tableID, viewIDToSync, event.viewETag), mergedView);
    cache.setQueryData<Table>(tableKeys.table(tableID), nextTable);
    if (change && entry && router) {
      await replaceViewPin(router, entry, currentTable, viewIDToSync, change.to);
    }
  }} readmitVersion={async (readVersion, fields, filter, resetSelection) => {
    const latest = await readTable(tableID);
    const current = await readView(latest, activeView!, undefined, false);
    await readVersion(latest, current, fields, filter);
    resetSelection();
    writes.acknowledgeDefinitionETag(latest.definitionETag);
    setPropertiesChanged(false);
    cache.setQueryData(tableKeys.table(tableID), latest);
    cache.setQueryData(tableKeys.view(tableID, activeView!, latest.views.find(item => item.id === activeView)?.viewETag), current);
    if (entry && router) await replaceViewPin(router, entry, latest, activeView!, current.viewETag);
    else onViewETagChange?.(activeView!, current.viewETag);
  }} nodeItemCount={node.itemCount} renameNewView={renameNewView} setRenameNewView={setRenameNewView} preview={preview} fullHeight={fullHeight} pageSize={pageSize} tabsID={tabsID} focusFirstRow={newTableID === tableID && !rowID ? () => {
    if (!router || router.state.location.state.newTableID !== tableID) return false;
    const current = router.state.location;
    void router.navigate({ href: current.href, state: { ...current.state, newTableID: undefined }, replace: true, ignoreBlocker: true });
    return true;
  } : undefined} />;
}

function LoadedGrid({ table, view, tools, writes, inserts, initialRow, fieldPath, openRow, closeRow, onRowTitleChange, onTotalChange, selectView, propertiesChanged, reloadProperties, onViewPresentationSync, readmitVersion, nodeItemCount, renameNewView, setRenameNewView, preview, fullHeight, pageSize, tabsID, focusFirstRow }: { table: Table; view: Table["defaultView"]; tools: ReturnType<typeof useDefinitionWrites>; writes: ReturnType<typeof useCellWrites>; inserts: OptimisticInsertsHandle; initialRow?: string; fieldPath?: string; openRow?: (rowID: string) => void; closeRow?: () => void; onRowTitleChange?: (title: string) => void; onTotalChange?: (total: number) => void; selectView: (id: string) => void; propertiesChanged: boolean; reloadProperties: () => void | Promise<void>; onViewPresentationSync: (event: ViewPresentationSyncEvent) => Promise<void>; readmitVersion: (read: (table: Table, view: View, fields: string[], filter: Parameters<typeof readRows>[2]["filter"]) => Promise<unknown>, fields: string[], filter: Parameters<typeof readRows>[2]["filter"], resetSelection: () => void) => Promise<void>; nodeItemCount?: number; renameNewView?: string; setRenameNewView: (value?: string) => void; preview: boolean; fullHeight: boolean; pageSize: number; tabsID: string; focusFirstRow?: () => boolean }) {
  useLocale();
  const locale = workspaceLocale();
  const cache = useQueryClient();
  const validationID = useId();
  const fields = useMemo(() => {
    const visible = visibleFields(table, view);
    const primary = table.fields.find(field => field.id === table.primary);
    return primary ? [primary, ...visible.filter(field => field.id !== primary.id)] : visible;
  }, [table, view]);
  const definitions = useViewDefinitions(table, view);
  const [createDrawerOpen, setCreateDrawerOpen] = useState(false);
  const [createDrawerInitialValues, setCreateDrawerInitialValues] = useState<Record<string, unknown> | undefined>(undefined);
  const [viewToolbarRightSlot, setViewToolbarRightSlot] = useState<HTMLDivElement | null>(null);
  const viewScopeKey = `${view.view.layout}:${view.view.id}:${view.queryRev}`;
  const [nonTableTotalState, setNonTableTotalState] = useState<{ scope: string; value: number | undefined }>({
    scope: viewScopeKey,
    value: undefined,
  });
  const [nonTableRowIDsState, setNonTableRowIDsState] = useState<{ scope: string; ids: string[] }>({
    scope: viewScopeKey,
    ids: EMPTY_NON_TABLE_ROW_IDS,
  });
  const nonTableTotalCount = nonTableTotalState.scope === viewScopeKey ? nonTableTotalState.value : undefined;
  const nonTableRowIDs = nonTableRowIDsState.scope === viewScopeKey ? nonTableRowIDsState.ids : EMPTY_NON_TABLE_ROW_IDS;
  const setNonTableTotalCount = useCallback(
    (value: number | undefined) => {
      setNonTableTotalState(prev =>
        prev.scope === viewScopeKey && prev.value === value ? prev : { scope: viewScopeKey, value },
      );
    },
    [viewScopeKey],
  );
  const setNonTableRowIDs = useCallback(
    (ids: string[]) => {
      setNonTableRowIDsState(prev =>
        prev.scope === viewScopeKey
        && prev.ids.length === ids.length
        && prev.ids.every((item, index) => item === ids[index])
          ? prev
          : { scope: viewScopeKey, ids },
      );
    },
    [viewScopeKey],
  );
  const fieldPanelHasConfirmRef = useRef(false);
  const [pendingFieldSwitch, setPendingFieldSwitch] = useState<{ id: string; name: string; anchor?: HTMLElement }>();
  useEffect(() => {
    setPendingFieldSwitch(undefined);
  }, [tools.panel?.mode, tools.panel?.id]);
  const addRecordButtonRef = useRef<HTMLButtonElement>(null);
  const [search, setSearch] = useState("");
  const [searchQueryState, setSearchQueryState] = useState<{ query: string; revision: number }>({ query: "", revision: 0 });
  const searchQuery = searchQueryState.query;
  const searchQueryRevision = searchQueryState.revision;
  const setSearchQuery = useCallback((next: string) => {
    setSearchQueryState(current => (current.query === next ? current : { query: next, revision: current.revision + 1 }));
  }, []);
  const [searchOpen, setSearchOpen] = useState(false);
  const [filterRequest, setFilterRequest] = useState<{ field?: string; anchor?: HTMLElement }>();
  const searchRef = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const trimmed = search.trim();
    if (!trimmed) {
      setSearchQuery("");
      return;
    }
    const timer = window.setTimeout(() => setSearchQuery(trimmed), 200);
    return () => window.clearTimeout(timer);
  }, [search, setSearchQuery]);
  useEffect(() => {
    if (searchOpen) {
      searchRef.current?.focus();
      searchRef.current?.select();
    }
  }, [searchOpen]);
  const tableSearch = useMemo(
    () => resolveTableSearch(fields, searchQuery),
    [fields, searchQuery],
  );
  const searchUnmatchable = Boolean(searchQuery) && !tableSearch.hasSearchableFields;
  const searchFilter = tableSearch.filter;
  const [state, dispatch] = useReducer(gridMachine, emptyState);
  const titleID = table.primary && fields.some(field => field.id === table.primary) ? table.primary : fields[0]?.id;
  const fieldHit = fieldPath && !initialRow ? table.fields.find(field => field.id === fieldPath) : undefined;
  const viewSession = useViewSession(table, view, fields, titleID, {
    persist: !preview,
    onViewSync: onViewPresentationSync,
  });
  const warnedPersistConflict = useRef(false);
  useEffect(() => {
    if (viewSession.persistConflict && !warnedPersistConflict.current) {
      warnedPersistConflict.current = true;
      toast.warning(liveCopy(() => wt("ViewPresentationConflict")));
    } else if (!viewSession.persistConflict) {
      warnedPersistConflict.current = false;
    }
  }, [viewSession.persistConflict]);
  const [peekModeOverride, setPeekModeOverride] = useState<RecordPageMode>();
  const { setWidthDraft, widths } = viewSession;
  const [resizingFieldID, setResizingFieldID] = useState<string>();
  const resizeSessionRef = useRef<{
    field: FieldInfo;
    startX: number;
    startWidth: number;
    latestWidth: number;
    dragging: boolean;
  } | null>(null);
  const resizeCleanupRef = useRef<(() => void) | null>(null);
  const gutterDragCleanupRef = useRef<(() => void) | null>(null);
  useEffect(() => () => {
    resizeCleanupRef.current?.();
    gutterDragCleanupRef.current?.();
  }, []);
  const [columnDrag, setColumnDrag] = useState<{ id: string; before?: string; after?: string }>();
  const [pasteConfirm, setPasteConfirm] = useState<{ plan: ReturnType<typeof planPaste>; layout: string; invalidated?: boolean }>();
  const [hoveredRow, setHoveredRow] = useState<number | null>(null);
  const [fillPreview, setFillPreview] = useState<CanvasFillPreview | null>(null);
  const [dropTarget, setDropTarget] = useState<CanvasCellCoord | null>(null);
  const [attachmentPreview, setAttachmentPreview] = useState<{
    rowID: string;
    fieldID: string;
    items: CanvasAttachmentItem[];
    index: number;
  }>();
  const addWidth = state.adding && !state.peek ? 160 : 40;
  const rowControls = !preview && !readOnly(table.path);
  const gutterWidth = DEFAULT_GUTTER_WIDTH;
  const scrollRef = useRef<HTMLDivElement>(null);
  const frontCanvasRef = useRef<HTMLCanvasElement>(null);
  const backCanvasRef = useRef<HTMLCanvasElement | null>(null);
  const [viewport, setViewport] = useState({ width: 960, height: 600, dpr: 1 });
  const [scrollPos, setScrollPos] = useState({ left: 0, top: 0 });
  const [scrolledLeft, setScrolledLeft] = useState(false);
  const scrollPosRef = useRef(scrollPos);
  const fillHandleRef = useRef<HTMLDivElement>(null);
  const bitmapLru = useMemo(() => new BitmapLRU(), []);
  const paletteRef = useRef<CanvasPalette>(readCanvasPalette(null));
  const lastCanvasBackSnapshotRef = useRef<{
    width: number;
    height: number;
    dpr: number;
    scrollLeft: number;
    scrollTop: number;
    rows: readonly Row[];
    hydrated: Map<string, Row>;
    refs: WorkspaceRefs;
    pending: typeof writes.pending;
    optimisticByRow: Map<string, unknown>;
    canvasColumns: readonly CanvasColumn[];
    titleID: string | undefined;
    primaryIsNull: boolean;
    hoveredRow: number | null;
    frozenCount: number;
    density: RowDensity;
    uiRev: number;
    widths: readonly number[];
    locale: string;
    palette: CanvasPalette;
    searchQuery: string;
    searchMatchKeys: ReadonlySet<string> | undefined;
  } | null>(null);
  const bitmapDirtyRef = useRef(false);
  const paintRafRef = useRef<number | null>(null);
  const scrollSettleTimerRef = useRef<number | null>(null);
  const isScrollingRef = useRef(false);
  const fieldsLengthRef = useRef(fields.length);
  fieldsLengthRef.current = fields.length;
  const lastCanvasFrontSnapshotRef = useRef<{
    active: CanvasCellCoord | null;
    selectionRange: CanvasSelectionRect | null;
    fillPreview: CanvasFillPreview | null;
    dropTarget: CanvasCellCoord | null;
    activeSearchMatch: CanvasCellCoord | null;
  } | null>(null);
  const unmountAbortRef = useRef<AbortController | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    unmountAbortRef.current = controller;
    return () => {
      controller.abort();
    };
  }, []);
  const uploadQueuesRef = useRef(new Map<string, Promise<void>>());
  const attachmentWriteQueuesRef = useRef(new Map<string, Promise<void>>());
  const localAttachmentDraftRef = useRef(new Map<string, string[]>());
  const recentCommittedAttachmentRef = useRef(new Map<string, { ids: string[]; hydratedRef: Map<string, Row> }>());
  const inputRef = useRef<HTMLInputElement>(null);
  const textRef = useRef<HTMLTextAreaElement>(null);
  const [longDraft, setLongDraft] = useState(false);
  function draftInput() { return textRef.current ?? inputRef.current; }
  const composing = useRef(false);
  const [focusAfterComposition, setFocusAfterComposition] = useState(false);
  const [range, setRange] = useState({ start: 0, end: 30 });
  const [menu, setMenu] = useState<{ row: Row; left: number; top: number }>();
  const [deleteConfirm, setDeleteConfirm] = useState<{ targets: DeleteTarget[]; retry?: boolean; busy?: boolean; notice?: GridMessage; blocked?: boolean }>();
  const cancelDelete = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (deleteConfirm?.notice && !deleteConfirm.busy) cancelDelete.current?.focus();
  }, [deleteConfirm?.notice, deleteConfirm?.busy]);
  const [leave, setLeave] = useState<{ cancel: () => void; proceed: () => void; discardPending?: boolean }>();
  const leaveRef = useRef(leave);
  leaveRef.current = leave;
  useEffect(() => () => { leaveRef.current?.cancel(); }, []);
  const peekRef = useRef<HTMLElement>(null);
  const [sectionContainer, setSectionContainer] = useState<HTMLElement | null>(null);
  const propertyTrigger = useRef<HTMLElement>(null);
  const editorClosed = useRef(false);
  const proxyRef = useRef<HTMLTextAreaElement>(null);
  const syncingProxyRef = useRef(false);
  const undoStackRef = useRef<UndoBatch[]>([]);
  const redoStackRef = useRef<UndoBatch[]>([]);
  const historyBusyRef = useRef(false);
  const historyEpochRef = useRef(0);
  const editNewPeek = useRef<Cell>(undefined);
  const fieldIDs = useMemo(() => fields.map(field => field.id), [fields]);
  const [sessionRows, setSessionRows] = useState<Row[]>([]);
  const subscribeRowUpdates = writes.subscribeRowUpdates;
  useEffect(() => subscribeRowUpdates(update => {
    setSessionRows(current => {
      if (!current.length) return current;
      let changed = false;
      const next = current.map(row => {
        const updated = update(row);
        if (updated !== row) changed = true;
        return updated;
      });
      return changed ? next : current;
    });
  }), [subscribeRowUpdates]);
  const isAdmin = useOptionalAdmin();
  const principal = useCachedMePrincipal();
  const canViewPluginTable = canAccessPluginViews(principal, isAdmin);
  const [pluginFallbackTable, setPluginFallbackTable] = useState(false);
  const [rowPluginDialog, setRowPluginDialog] = useState<ActivePluginActionDialog | null>(null);
  useEffect(() => {
    setPluginFallbackTable(false);
  }, [view.view.id]);
  const layout = view.view.layout === "plugin" && (!canViewPluginTable || pluginFallbackTable) ? "table" : view.view.layout;
  const fallbackFromPluginView = useCallback(() => {
    const tableView = table.views.find(item => {
      if (item.id === view.view.id) return false;
      const def = definitions.get(item.id);
      return def ? def.view.layout !== "plugin" : true;
    });
    if (tableView) {
      selectView(tableView.id);
    } else {
      setPluginFallbackTable(true);
    }
  }, [table.views, view.view.id, definitions, selectView]);
  const effectiveTableFilter = searchFilter;
  const effectiveFullFilter = useMemo(
    () => combineTableFilters(view.view.filter, effectiveTableFilter),
    [view.view.filter, effectiveTableFilter],
  );
  const { rows: storeLoadedRows, matchedRows: storeMatchedRows, hydrated, refs: windowRefs, count: storeCount, skeleton, readError: windowError, retryRead, readVersion, busy: reading } = useTableStore({
    table,
    view,
    fields: fieldIDs,
    start: range.start,
    end: range.end,
    filter: effectiveTableFilter,
    limit: pageSize,
    preview,
    fullPage: !!initialRow,
    sessionRows,
    enabled: layout === "table" && !searchUnmatchable,
    writes,
  });
  const loadedRows = useMemo(() => (searchUnmatchable ? [] : storeLoadedRows), [searchUnmatchable, storeLoadedRows]);
  const matchedRows = useMemo(() => (searchUnmatchable ? [] : storeMatchedRows), [searchUnmatchable, storeMatchedRows]);
  const count = searchUnmatchable ? 0 : storeCount;
  const hasActiveFilter = Boolean(view.view.filter || effectiveTableFilter || searchUnmatchable);
  const effectiveFullFilterKey = useMemo(() => JSON.stringify(effectiveFullFilter ?? null), [effectiveFullFilter]);
  const [unfilteredTableTotal, setUnfilteredTableTotal] = useState<number | undefined>(() => nodeItemCount);
  useEffect(() => {
    if (typeof nodeItemCount === "number") {
      setUnfilteredTableTotal(nodeItemCount);
    }
  }, [nodeItemCount]);
  const needsWholeTableStats = !preview && (layout === "timeline" || layout === "calendar");
  const wholeTableCountQuery = useQuery({
    queryKey: [...tableKeys.statsPrefix(table.id), "whole-table-total", view.queryRev, table.definitionETag],
    enabled: needsWholeTableStats,
    queryFn: ({ signal }) =>
      readStats(
        table,
        { aggregate: [{ name: "count", op: "count" }] },
        signal,
      ),
    retry: false,
    refetchOnWindowFocus: false,
  });
  const wholeTableStatsCount = useMemo(() => {
    const items = wholeTableCountQuery.data?.items;
    if (!items) return undefined;
    if (items.length === 0) return 0;
    let total = 0;
    let seenNumeric = false;
    for (const item of items) {
      if (typeof item.count === "number") {
        total += item.count;
        seenNumeric = true;
      }
    }
    return seenNumeric ? total : undefined;
  }, [wholeTableCountQuery.data]);
  const filteredNonTableCountQuery = useQuery({
    queryKey: [...tableKeys.statsPrefix(table.id), "filtered-total", view.queryRev, effectiveFullFilterKey, table.definitionETag],
    enabled: needsWholeTableStats && hasActiveFilter && !searchUnmatchable,
    queryFn: ({ signal }) =>
      readStats(
        table,
        {
          aggregate: [{ name: "count", op: "count" }],
          ...(effectiveFullFilter ? { filter: effectiveFullFilter } : {}),
        },
        signal,
      ),
    retry: false,
    refetchOnWindowFocus: false,
  });
  const filteredNonTableStatsCount = useMemo(() => {
    const items = filteredNonTableCountQuery.data?.items;
    if (!items) return undefined;
    if (items.length === 0) return 0;
    let total = 0;
    let seenNumeric = false;
    for (const item of items) {
      if (typeof item.count === "number") {
        total += item.count;
        seenNumeric = true;
      }
    }
    return seenNumeric ? total : undefined;
  }, [filteredNonTableCountQuery.data]);
  useEffect(() => {
    if (wholeTableStatsCount !== undefined) {
      setUnfilteredTableTotal(wholeTableStatsCount);
    }
  }, [wholeTableStatsCount]);
  useEffect(() => {
    if (!hasActiveFilter && skeleton.isSuccess) {
      setUnfilteredTableTotal(count);
    }
  }, [count, hasActiveFilter, skeleton.isSuccess]);
  const effectiveUnfilteredTotal = wholeTableStatsCount ?? unfilteredTableTotal;
  const activeStatusCount =
    layout === "table"
      ? count
      : layout === "timeline" || layout === "calendar"
        ? hasActiveFilter
          ? searchUnmatchable
            ? 0
            : (filteredNonTableStatsCount ?? nonTableTotalCount)
          : (effectiveUnfilteredTotal ?? nonTableTotalCount)
        : (nonTableTotalCount ?? effectiveUnfilteredTotal);
  useEffect(() => {
    if (skeleton.isSuccess) onTotalChange?.(count);
  }, [count, onTotalChange, skeleton.isSuccess]);
  const [optimisticRefs, setOptimisticRefs] = useState<WorkspaceRefs>(emptyWorkspaceRefs);
  const [pickerDuplicates, setPickerDuplicates] = useState<Map<string, Set<string>>>(() => new Map());
  const skeletonReady = skeleton.isSuccess;
  const endReady = skeleton.isSuccess && !skeleton.isFetching && !skeleton.hasNextPage;
  const activeInsertID = state.editing?.cell.rowID;
  const cellWrite = writes.get;
  const optimisticRows = inserts.rows;
  const optimisticByRow = inserts.byRow;
  const hasFailedInserts = inserts.hasFailed;
  const hasInFlightInsert = inserts.hasInFlight;
  const failedInsertCount = inserts.failedCount;
  const displayedInserts = useMemo(() => optimisticRows.filter(({ row, settled, failed }) => !settled || !!failed || row.rowID === activeInsertID || !!(titleID && cellWrite(row.rowID, titleID))), [activeInsertID, cellWrite, optimisticRows, titleID]);
  const positionInView = !!(view.view.filter || view.view.sort.length || searchFilter);
  const releaseInserts = useEffectEvent(() => {
    if (optimisticRows.length === displayedInserts.length) return;
    const finished = new Set(optimisticRows.filter(item => !displayedInserts.includes(item)).map(item => item.row.rowID));
    const cell = state.cell;
    if (cell?.rowID.startsWith("pending-") && finished.has(cell.rowID)) {
      const insertion = optimisticRows.find(item => item.row.rowID === cell.rowID);
      const anchorIndex = loadedRows.findIndex(row => row.rowID === insertion?.anchor);
      const fallback = loadedRows[anchorIndex + 1] ?? loadedRows[anchorIndex - 1] ?? loadedRows[anchorIndex];
      dispatch(fallback ? { type: "select", cell: { ...cell, rowID: fallback.rowID } } : { type: "clear" });
    }
    inserts.pruneSettled(finished);
    if (positionInView) void skeleton.refetch();
  });
  useEffect(() => { releaseInserts(); }, [displayedInserts, optimisticRows]);
  const loadedByID = useMemo(() => new Map(loadedRows.map(row => [row.rowID, row])), [loadedRows]);
  const rows = useMemo(() => {
    if (!displayedInserts.length) return loadedRows;
    const combined = [...loadedRows];
    for (const item of displayedInserts) {
      const existing = combined.findIndex(row => row.rowID === item.row.rowID);
      if (existing >= 0 && !positionInView) continue;
      const row = existing < 0 ? item.row : combined.splice(existing, 1)[0];
      const index = combined.findIndex(row => row.rowID === item.anchor);
      combined.splice(index < 0 ? combined.length : index + Number(!item.before), 0, row);
    }
    return combined;
  }, [loadedRows, displayedInserts, positionInView]);
  const activePeekID = initialRow ?? state.peek?.rowID;
  const [rejectedPeek, setRejectedPeek] = useState<string>();
  const peekQuery = useQuery({
    queryKey: tableKeys.peek(table.id, activePeekID ?? "", table.definitionETag),
    queryFn: ({ signal }) => readDetails(table, activePeekID!, table.fields.map(field => field.id), signal),
    enabled: !!activePeekID && !windowError,
    retry: false,
    refetchOnWindowFocus: "always",
  });
  const rejectedPeekID = peekQuery.error instanceof WorkspaceReadMismatch ? activePeekID : rejectedPeek;
  const readError = windowError ?? (rejectedPeekID ? new WorkspaceReadMismatch() : undefined);
  const readFailed = !!readError;
  const quarantineDeletion = writes.quarantineDeletion;
  const incompatible = windowError instanceof WorkspaceReadMismatch || !!rejectedPeekID;
  const hasPendingCells = Object.keys(writes.pending).length > 0;
  const hasDrafts = !!state.editing || hasPendingCells || hasFailedInserts;
  const blockingReadError = readError && (incompatible || readError instanceof WorkspaceRowVersionMismatch || (!rows.length && !hasPendingCells && !hasFailedInserts) || !hasDrafts) ? readError : undefined;
  useEffect(() => {
    if (peekQuery.error instanceof WorkspaceReadMismatch) setRejectedPeek(activePeekID);
  }, [activePeekID, peekQuery.error]);
  useEffect(() => {
    if (incompatible) quarantineDeletion();
  }, [incompatible, quarantineDeletion]);
  async function retryAdmission() {
    if (!rejectedPeekID && windowError instanceof WorkspaceRowVersionMismatch) {
      return readmitVersion(readVersion, fieldIDs, searchFilter, () => dispatch({ type: "clear" }));
    }
    if (!rejectedPeekID) return retryRead();
    try {
      await readDetails(table, rejectedPeekID, table.fields.map(field => field.id));
      await retryRead();
      if (activePeekID) await peekQuery.refetch({ throwOnError: true });
      setRejectedPeek(undefined);
      setValidation("");
    } catch (error) {
      setValidation({ error });
    }
  }
  const peekRow = peekQuery.error ? undefined : peekQuery.data?.row;
  const refs = useMemo(
    () => mergeWorkspaceRefs(optimisticRefs, windowRefs, peekQuery.data?.refs),
    [optimisticRefs, windowRefs, peekQuery.data?.refs],
  );
  useEffect(() => {
    onRowTitleChange?.(initialRow && !readError && !peekQuery.error && peekRow ? rowDetailsTitle(table, peekRow, refs) : "");
    return () => onRowTitleChange?.("");
  }, [initialRow, onRowTitleChange, peekRow, peekQuery.error, readFailed, refs, table]);
  const showPeek = (rowID: string) => {
    if (tools.panel?.mode === "FieldSettings") tools.close();
    const origin = state.cell?.rowID === rowID ? state.cell : titleID && { rowID, fieldID: titleID };
    if (origin) dispatch({ type: "openPeek", cell: origin });
  };
  useEffect(() => {
    if (tools.panel?.mode === "FieldSettings" && activePeekID && !initialRow) {
      dispatch({ type: "closePeek" });
    }
  }, [activePeekID, initialRow, tools.panel?.mode]);
  const prevPeekID = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    const opened = !prevPeekID.current && !!activePeekID;
    prevPeekID.current = activePeekID;
    if (opened && !state.editing) peekRef.current?.focus({ preventScroll: true });
  }, [activePeekID]);
  useEffect(() => {
    const cell = editNewPeek.current;
    const row = peekQuery.data?.row;
    if (!cell || row?.rowID !== cell.rowID || activePeekID !== cell.rowID || peekQuery.error) return;
    editNewPeek.current = undefined;
    beginEdit(textValue(row.values[cell.fieldID]), row.values[cell.fieldID], cell, undefined, true);
  }, [activePeekID, peekQuery.data, peekQuery.error]);
  const rowCount = Math.min(count, pageSize) + displayedInserts.filter(item => !loadedByID.has(item.row.rowID)).length;
  const rowIDs = useMemo(() => rows.map(row => inserts.resolveRowID(row.rowID)), [inserts, rows]);
  const bounds = gridBounds(state, rowIDs, fieldIDs);
  const selectionChanged = !!state.selection && !bounds;
  const pasteLayout = JSON.stringify([table.definitionETag, view.viewETag, fieldIDs, !!readError]);
  const latestPasteLayout = useRef(pasteLayout);
  useLayoutEffect(() => {
    latestPasteLayout.current = pasteLayout;
    return () => { latestPasteLayout.current = ""; };
  }, [pasteLayout]);
  const selectedRows = bounds && bounds.bottom > bounds.top ? rows.slice(bounds.top, bounds.bottom + 1).map(row => hydrated.get(row.rowID) ?? row) : [];
  const isFullRowSelection = Boolean(
    bounds &&
    fields.length > 0 &&
    bounds.left === 0 &&
    bounds.right === fields.length - 1 &&
    (fields.length > 1 || !!state.selection),
  );
  const selectedFullRows = isFullRowSelection && bounds
    ? rows.slice(bounds.top, bounds.bottom + 1).map(row => hydrated.get(row.rowID) ?? row)
    : [];
  const allRowsSelected = isFullRowSelection && rows.length > 0 && selectedFullRows.length === rows.length;
  const multiMenuRows = selectedFullRows.length > 1 ? selectedFullRows : selectedRows;
  const menuRows = menu ? multiMenuRows.some(row => row.rowID === menu.row.rowID) ? multiMenuRows : [hydrated.get(menu.row.rowID) ?? menu.row] : [];
  const isBatchFullRowMenu = !!menu && selectedFullRows.length > 1 && selectedFullRows.some(row => row.rowID === menu.row.rowID);
  const canvasColumns = useMemo<CanvasColumn[]>(
    () =>
      fields.map((field, index) => ({
        id: field.id,
        name: field.name,
        kind: field.kind,
        width: widths[index] ?? 160,
        primary: field.id === titleID,
        readOnly: !field.writable,
        field,
      })),
    [fields, titleID, widths],
  );
  const coordManager = useMemo(
    () =>
      new CoordinateManager(
        canvasColumns,
        Math.max(rowCount, rows.length),
        viewSession.density,
        viewSession.frozenCount,
        gutterWidth,
        addWidth,
        34,
      ),
    [addWidth, canvasColumns, gutterWidth, rowCount, rows.length, viewSession.density, viewSession.frozenCount],
  );
  const currentRowHeight = coordManager.getRowHeight();
  const virtualizer = useVirtualizer({
    count: Math.max(rowCount, rows.length),
    getScrollElement: () => scrollRef.current,
    estimateSize: () => currentRowHeight,
    overscan: 10,
  });
  useLayoutEffect(() => {
    virtualizer.measure();
  }, [currentRowHeight, virtualizer]);
  const virtualItems = virtualizer.getVirtualItems();
  const start = virtualItems[0]?.index ?? 0;
  const end = virtualItems.at(-1)?.index ?? 30;
  useEffect(() => {
    if (readError) return;
    setRange(current => current.start === start && current.end === end ? current : { start, end });
  }, [start, end, readError]);
  const resizeEnvRef = useRef({ tools, viewWidths: view.view.widths, readError });
  resizeEnvRef.current = { tools, viewWidths: view.view.widths, readError };
  const [pendingNeighbor, setPendingNeighbor] = useState<{ rowID: string; direction: "previous" | "next" }>();
  const activePendingNeighbor = pendingNeighbor?.rowID === initialRow ? pendingNeighbor : undefined;
  const loadedPages = skeleton.data?.pages.length ?? 0;
  const initialRowIndex = initialRow ? matchedRows.findIndex(row => row.rowID === initialRow) : -1;
  const initialRowAtBoundary = !!initialRow && initialRowIndex >= 0 && initialRowIndex >= matchedRows.length - 1;
  const pendingNeighborNeedsPage = !!activePendingNeighbor && (initialRowIndex < 0 || (activePendingNeighbor.direction === "next" && initialRowIndex >= matchedRows.length - 1));
  const nearLoadedEnd = matchedRows.length > 0 && end >= matchedRows.length - Math.min(50, Math.max(10, Math.floor(matchedRows.length / 4)));
  useEffect(() => {
    if (preview || !skeleton.hasNextPage || skeleton.isFetching || readError) return;
    if (initialRow) {
      if (initialRowAtBoundary || pendingNeighborNeedsPage) void skeleton.fetchNextPage();
      return;
    }
    if (nearLoadedEnd) void skeleton.fetchNextPage();
  }, [preview, initialRow, initialRowAtBoundary, pendingNeighborNeedsPage, nearLoadedEnd, loadedPages, matchedRows.length, skeleton.hasNextPage, skeleton.isFetching, readError, skeleton.fetchNextPage]);
  const finishPendingNeighbor = useEffectEvent((destination?: string) => {
    setPendingNeighbor(undefined);
    if (destination) movePeek(destination);
  });
  useEffect(() => {
    if (!activePendingNeighbor) return;
    if (readError) {
      finishPendingNeighbor();
      return;
    }
    if (initialRowIndex >= 0) {
      const destination = activePendingNeighbor.direction === "previous" ? matchedRows[initialRowIndex - 1]?.rowID : matchedRows[initialRowIndex + 1]?.rowID;
      if (destination) {
        finishPendingNeighbor(destination);
        return;
      }
      if (!skeleton.hasNextPage && !skeleton.isFetching) {
        finishPendingNeighbor();
        return;
      }
    } else if (!skeleton.hasNextPage && !skeleton.isFetching) {
      finishPendingNeighbor();
    }
  }, [activePendingNeighbor, initialRowIndex, matchedRows, readError, skeleton.hasNextPage, skeleton.isFetching]);
  const liveEditRef = useRef(state.editing);
  liveEditRef.current = state.editing;
  const syncPendingEdit = useEffectEvent(() => {
    if (state.editing?.cell.rowID.startsWith("pending-")) inserts.stashDraft(state.editing, table.fields);
  });
  useLayoutEffect(() => {
    syncPendingEdit();
  }, [state.editing?.cell.rowID, state.editing?.cell.fieldID, state.editing?.value, state.editing?.time]);
  const preservePendingOnReadError = useEffectEvent(() => {
    inserts.stashDraft(liveEditRef.current, table.fields);
  });
  useEffect(() => {
    if (!blockingReadError && !peekQuery.error) return;
    preservePendingOnReadError();
    editorClosed.current = true;
    setValidation("");
    dispatch({ type: "clear" });
    setMenu(undefined);
    setPasteConfirm(current => current && { ...current, invalidated: true });
    setDeleteConfirm(undefined);
    setWriteFocus(undefined);
  }, [!!blockingReadError, !!peekQuery.error]);
  const selectedRowBase = state.cell && rows.find(row => row.rowID === state.cell!.rowID);
  const selectedRow = selectedRowBase && (hydrated.get(selectedRowBase.rowID) ?? selectedRowBase);
  const selectedField = state.cell && table.fields.find(field => field.id === state.cell!.fieldID);
  const revealedCell = useRef<Cell | undefined>(undefined);
  const prevViewIdentity = useRef(`${table.id}:${view.view.id}:${layout}`);
  const prevLayoutRef = useRef(layout);
  const resetViewTransients = useEffectEvent(() => {
    inserts.stashDraft(liveEditRef.current, table.fields);
    editorClosed.current = true;
    composing.current = false;
    editNewPeek.current = undefined;
    revealedCell.current = undefined;
    dispatch({ type: "resetView" });
    setSearch("");
    setSearchQuery("");
    setSearchOpen(false);
    setFilterRequest(undefined);
    setWidthDraft({});
    viewSession.resetTransients();
    resizeCleanupRef.current?.();
    gutterDragCleanupRef.current?.();
    isScrollingRef.current = false;
    historyEpochRef.current += 1;
    undoStackRef.current = [];
    redoStackRef.current = [];
    historyBusyRef.current = false;
    setCreateDrawerOpen(false);
    setColumnDrag(undefined);
    setPasteConfirm(undefined);
    setHoveredRow(null);
    setFillPreview(null);
    setDropTarget(null);
    setAttachmentPreview(undefined);
    setLongDraft(false);
    setFocusAfterComposition(false);
    setRange({ start: 0, end: 30 });
    setMenu(undefined);
    setDeleteConfirm(undefined);
    setSessionRows([]);
    setRejectedPeek(undefined);
    setPendingNeighbor(undefined);
    setValidation("");
  });
  useLayoutEffect(() => {
    const nextIdentity = `${table.id}:${view.view.id}:${layout}`;
    if (prevViewIdentity.current === nextIdentity) return;
    prevViewIdentity.current = nextIdentity;
    prevLayoutRef.current = layout;
    resetViewTransients();
  }, [table.id, view.view.id, layout]);
  useLayoutEffect(() => {
    const viewport = scrollRef.current;
    if (!viewport || !inserts.consumeReveal(rows)) return;
    viewport.scrollTop = viewport.scrollHeight;
  }, [inserts, rows]);
  useLayoutEffect(() => {
    const viewport = scrollRef.current;
    if (!state.cell || !viewport || viewport.scrollWidth <= viewport.clientWidth || state.cell.fieldID === titleID) {
      revealedCell.current = undefined;
      return;
    }
    if (revealedCell.current?.rowID === state.cell.rowID && revealedCell.current.fieldID === state.cell.fieldID) return;
    const cell = viewport.querySelector('[role="gridcell"][aria-selected="true"]');
    if (!cell) return;
    revealedCell.current = state.cell;
    const viewportRect = viewport.getBoundingClientRect();
    const cellRect = cell.getBoundingClientRect();
    const pinned = viewport.querySelector<HTMLElement>("thead th[data-field]");
    const left = pinned?.getBoundingClientRect().right ?? viewportRect.left;
    if (cellRect.right <= left) viewport.scrollLeft += cellRect.left - left;
    else if (cellRect.left >= viewportRect.right) cell.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [state.cell, titleID, start, end]);
  useLayoutEffect(() => {
    if (state.editing && !composing.current) {
      const input = draftInput();
      if (input && input.ownerDocument.activeElement !== input) {
        input.focus({ preventScroll: true });
        if (input.dataset.proseEditor !== "true") {
          input.setSelectionRange(input.value.length, input.value.length);
        }
      }
    }
  }, [state.editing?.cell.rowID, state.editing?.cell.fieldID]);
  useLayoutEffect(() => {
    if (focusAfterComposition) {
      const input = draftInput();
      input?.focus({ preventScroll: true });
      input?.setSelectionRange(input.value.length, input.value.length);
      setFocusAfterComposition(false);
    }
  }, [focusAfterComposition]);
  const renderedItems = virtualItems.length ? virtualItems : rows.slice(0, 30).map((row, index) => ({ key: row.rowID, index, start: index * currentRowHeight }));

  function syncProxySentinel(el: HTMLTextAreaElement | null, selectRange = true) {
    if (!el || liveEditRef.current || composing.current) return;
    syncingProxyRef.current = true;
    try {
      if (el.value !== PROXY_SENTINEL) el.value = PROXY_SENTINEL;
      if (selectRange && document.activeElement === el && (el.selectionStart !== 0 || el.selectionEnd !== 1)) {
        el.setSelectionRange(0, 1);
      }
    } finally {
      syncingProxyRef.current = false;
    }
  }
  function focusProxy() {
    const el = proxyRef.current;
    if (!el) return;
    el.focus({ preventScroll: true });
    syncProxySentinel(el);
  }
  useLayoutEffect(() => {
    const el = proxyRef.current;
    if (!el || composing.current) return;
    if (!state.editing && state.cell) {
      syncProxySentinel(el);
    } else if (el.value) {
      el.value = "";
    }
  }, [bounds, state.cell, state.editing]);
  const router = useRouter({ warn: false });
  const scrollRestorationID = !preview && !initialRow ? `table-grid:${table.id}:${view.view.id}` : undefined;
  const locationKey = router ? (router.state.location.state.__TSR_key ?? router.state.location.href) : "";
  const edit = state.editing;
  const editField = edit && table.fields.find(field => field.id === edit.cell.fieldID);
  const dirty = !!edit && !!editField && (() => {
    if (editField.kind === "attachment") return false;
    if (edit.selected) return !sameCell(edit.selected, referenceKind(editField.kind) ? referenceIDs(editField, edit.original) : optionValue(editField, edit.original));
    if (editField.kind === "date") {
      const { day, time } = dateDraft(editField, edit.original);
      return edit.value !== day || (edit.time ?? "") !== time;
    }
    return edit.value !== textValue(edit.original);
  })();
  const hasInFlightWrite = Object.values(writes.pending).some(item => item.state === "writing" || item.checking) || hasInFlightInsert || writes.deletion?.state === "writing" || writes.deletion?.state === "checking" || writes.duplicate?.state === "writing" || writes.duplicate?.state === "checking";
  const routeGuard = (args?: RouteGuardArgs) => {
    if (!dirty && !writes.deletion && !writes.duplicate && sameTableViewSwitch(args)) {
      if (edit) {
        editorClosed.current = true;
        dispatch({ type: "cancel" });
      }
      return Promise.resolve(false);
    }
    if (hasInFlightWrite || !!writes.deletion || !!writes.duplicate) return Promise.resolve(true);
    if (!dirty && !hasPendingCells && !hasFailedInserts) {
      if (edit) {
        editorClosed.current = true;
        dispatch({ type: "cancel" });
      }
      return Promise.resolve(false);
    }
    return new Promise<boolean>(resolve => setLeave(current => {
      current?.cancel();
      return {
        cancel: () => resolve(true),
        proceed: () => resolve(false),
        discardPending: !dirty && (hasPendingCells || hasFailedInserts),
      };
    }));
  };
  const wasFullPage = useRef(!!initialRow);
  useLayoutEffect(() => {
    if (wasFullPage.current && !initialRow) focusProxy();
    wasFullPage.current = !!initialRow;
  }, [initialRow]);
  function restoreCellFocus() {
    if (!activePeekID) focusProxy();
    else if (propertyTrigger.current?.isConnected) propertyTrigger.current.focus({ preventScroll: true });
    else {
      const fieldID = propertyTrigger.current?.dataset.peekValue;
      const trigger = [...(peekRef.current?.querySelectorAll<HTMLElement>("[data-peek-value]") ?? [])].find(button => button.dataset.peekValue === fieldID);
      (trigger ?? peekRef.current)?.focus({ preventScroll: true });
    }
  }
  function createProperty(draft: string, kind: Kind, target?: string) {
    const name = normalizeSchemaName(draft);
    if (name && table.fields.some(field => field.name === name)) {
      tools.fail({ key: "DuplicateProperty" });
    } else if (name && !tools.busy) {
      tools.add(undefined, undefined, { name, kind, ...(target ? { config: { table: target } } : {}) });
      dispatch({ type: "addProperty" });
    }
  }
  const restoreProxy = (event: Event) => { event.preventDefault(); restoreCellFocus(); };
  function selectOption(field: FieldInfo, id: string) {
    if (field.kind === "select") {
      const { commitDraft } = resolveOptionChoice(state.editing, { kind: "toggle", option: id, multiple: false });
      dispatch({ type: "optionToggle", option: id, multiple: false, clearQuery: true });
      if (commitDraft) void commit(undefined, true, commitDraft);
      return;
    }
    dispatch({ type: "optionToggle", option: id, multiple: true, clearQuery: true });
  }
  function createOption(field: FieldInfo, name: string) {
    if (field.kind === "select") {
      const { commitDraft } = resolveOptionChoice(state.editing, { kind: "create", name, multiple: false });
      dispatch({ type: "optionCreate", name, multiple: false, clearQuery: true });
      if (commitDraft) void commit(undefined, true, commitDraft);
      return;
    }
    dispatch({ type: "optionCreate", name, multiple: true, clearQuery: true });
  }
  const focusEditor = (event: Event) => {
    event.preventDefault();
    if (composing.current) return;
    const input = draftInput();
    input?.focus({ preventScroll: true });
    input?.setSelectionRange(input.value.length, input.value.length);
  };
  function cancelEdit(event?: Event) {
    event?.preventDefault();
    if (state.editing?.cell.rowID.startsWith("pending-")) {
      const temporaryID = state.editing.cell.rowID;
      if (optimisticByRow.get(temporaryID)?.failed) {
        setValidation("");
        discardInsert(temporaryID);
        return;
      }
      inserts.clearDraftField(temporaryID, state.editing.cell.fieldID);
    }
    editorClosed.current = true;
    setValidation("");
    dispatch({ type: "cancel" });
    restoreCellFocus();
  }
  function isCellTruncated(row: Row | undefined, fieldID: string) {
    return !!row?.truncatedFields?.includes(fieldID);
  }
  function hasTruncatedCell(row: Row | undefined, targetFieldIDs: readonly string[]) {
    return !!row?.truncatedFields?.length && targetFieldIDs.some(id => row.truncatedFields!.includes(id));
  }
  function guardTruncatedEdit(cell: Cell | undefined, inPeek = false) {
    if (!cell) return false;
    if (inPeek) {
      if (!peekRow || peekRow.rowID !== cell.rowID) return true;
      if (!isCellTruncated(peekRow, cell.fieldID)) return false;
      setValidation({ key: "WriteFailed" });
      return true;
    }
    if (!isCellTruncated(hydrated.get(cell.rowID), cell.fieldID)) return false;
    dispatch({ type: "openPeek", cell });
    requestAnimationFrame(() => peekRef.current?.focus({ preventScroll: true }));
    return true;
  }
  async function resolveFullRows(ids: string[], targetFieldIDs: string[]): Promise<Row[]> {
    const resolved = new Map<string, Row>();
    const missingIDs: string[] = [];
    const expectedETagByID = new Map<string, string>();
    for (const id of ids) {
      if (resolved.has(id) || expectedETagByID.has(id)) continue;
      const cached = hydrated.get(id);
      if (!cached) missingIDs.push(id);
      else if (hasTruncatedCell(cached, targetFieldIDs)) expectedETagByID.set(id, cached.etag);
      else resolved.set(id, cached);
    }
    const uniqueMissing = [...new Set(missingIDs)];
    for (let index = 0; index < uniqueMissing.length; index += 100) {
      const exact = await readExactMany(table, uniqueMissing.slice(index, index + 100), targetFieldIDs);
      for (const row of exact) {
        if (hasTruncatedCell(row, targetFieldIDs)) expectedETagByID.set(row.rowID, row.etag);
        else resolved.set(row.rowID, row);
      }
    }
    for (const [id, expectedETag] of expectedETagByID) {
      const detail = await readDetails(table, id, targetFieldIDs);
      if (detail.row.etag !== expectedETag) {
        void cache.invalidateQueries({ queryKey: ["table-core", table.id, view.queryRev] });
        void cache.invalidateQueries({ queryKey: tableKeys.peekRowPrefix(table.id, id) });
        throw new TruncatedRowChangedError();
      }
      if (hasTruncatedCell(detail.row, targetFieldIDs)) throw new Error("truncated_value_unavailable");
      resolved.set(id, detail.row);
    }
    return ids.map(id => {
      const row = resolved.get(id);
      if (!row || hasTruncatedCell(row, targetFieldIDs)) throw new Error("truncated_value_unavailable");
      return row;
    });
  }
  function beginEdit(value: string, original: unknown, cell = state.cell, time?: string, inPeek = false) {
    if (guardTruncatedEdit(cell, inPeek)) return;
    setValidation("");
    editorClosed.current = false;
    const target = cell && scrollRef.current?.ownerDocument.getElementById(`table-cell-${cell.rowID}-${cell.fieldID}`);
    const face = target?.querySelector("[data-cell-value]");
    setLongDraft(/[\r\n]/.test(value) || value === textValue(original) && !!face && !!target?.clientWidth && face.scrollWidth > target.clientWidth - 16);
    if (cell) dispatch({ type: "select", cell });
    dispatch({ type: "edit", value, original, time });
    if (!inPeek && !activePeekID) focusProxy();
  }
  function beginDateEdit(field: FieldInfo, cell: Cell, original: unknown, firstKey?: string, inPeek = false) {
    const pending = writes.get(cell.rowID, cell.fieldID);
    const draft = dateDraft(field, pending ? pending.rawValue : original);
    beginEdit(firstKey ?? draft.day, original, cell, draft.time, inPeek);
  }
  function beginOptionEdit(field: FieldInfo, original: unknown, query = "") {
    setValidation("");
    editorClosed.current = false;
    dispatch({ type: "editOptions", original, selected: optionValue(field, original), query });
    if (!activePeekID) focusProxy();
  }
  function referenceDraft(field: FieldInfo, row: Row, query = ""): GridEvent {
    const pending = writes.get(row.rowID, field.id);
    const original = row.values[field.id];
    const selected = referenceIDs(field, pending ? pending.rawValue : original);
    return { type: "editOptions", original, selected, query, captions: referenceCaptions(field, selected, refs) };
  }
  function beginReferenceEdit(field: FieldInfo, row: Row, query?: string) {
    setValidation("");
    editorClosed.current = false;
    dispatch({ type: "select", cell: { rowID: row.rowID, fieldID: field.id } });
    dispatch(referenceDraft(field, row, query));
    if (!activePeekID) focusProxy();
  }
  function chooseReference(field: FieldInfo, caption: ReferenceCaption) {
    const delta = captionToWorkspaceRefs(field.kind, caption, field.config.table);
    setOptimisticRefs(current => mergeWorkspaceRefs(current, delta));
    if (field.kind === "relation" && field.config.table && caption.duplicate) {
      const targetTable = field.config.table;
      setPickerDuplicates(current => {
        const next = new Map(current);
        const ids = new Set(next.get(targetTable));
        ids.add(caption.id);
        next.set(targetTable, ids);
        return next;
      });
    }
    if (!field.config.multiple) {
      const { commitDraft } = resolveOptionChoice(state.editing, { kind: "toggle", option: caption.id, multiple: false, caption });
      if (commitDraft) void commit(undefined, true, commitDraft);
      return;
    }
    const index = state.editing?.selected?.indexOf(caption.id) ?? -1;
    dispatch(index === -1
      ? { type: "optionToggle", option: caption.id, multiple: true, caption, clearQuery: true }
      : { type: "optionRemoveAt", index, clearQuery: true });
    inputRef.current?.focus({ preventScroll: true });
  }
  function toggleCheckbox(row: Row, field: FieldInfo) {
    const original = row.values[field.id];
    const pending = writes.get(row.rowID, field.id);
    const value = (pending ? pending.rawValue : original) !== true;
    void writeCells([{ rowID: row.rowID, field, original, value, draft: String(value) }]);
  }
  function patchOptions(field: FieldInfo, optionOps: OptionOp[]) {
    return tools.patchField(field, { optionOps });
  }
  function move(rowDelta: number, fieldDelta: number, wrap = false, extend = false) {
    const resolvedRows = rowIDs.map(id => inserts.resolveRowID(id));
    const event: GridEvent = { type: "move", rows: resolvedRows, fields: fieldIDs, rowDelta, fieldDelta, wrap, extend };
    const cell = computeMoveTarget(state, { rows: resolvedRows, fields: fieldIDs, rowDelta, fieldDelta, wrap });
    dispatch(event);
    if (activePeekID && !initialRow && !extend && cell && cell.rowID !== activePeekID) {
      dispatch({ type: "peekRow", rowID: cell.rowID, fieldID: cell.fieldID });
    }
    if (cell && cell.rowID !== state.cell?.rowID) {
      const index = resolvedRows.indexOf(cell.rowID);
      const viewport = scrollRef.current;
      if (viewport && (index * currentRowHeight < viewport.scrollTop || (index + 2) * currentRowHeight > viewport.scrollTop + viewport.clientHeight)) virtualizer.scrollToIndex(index);
    }
    const targetPending = !extend && cell ? cellStatus(cell.rowID, cell.fieldID) : undefined;
    if (targetPending && targetPending.state !== "writing") {
      setWriteFocus({ rowID: cell!.rowID, fieldID: cell!.fieldID, requestID: targetPending.requestID });
      return;
    }
    focusProxy();
  }
  async function actOnSelection(action: "copy" | "cut" | "clear") {
    if (!bounds) return;
    const selected = rowIDs.slice(bounds.top, bounds.bottom + 1);
    const columns = fields.slice(bounds.left, bounds.right + 1);
    if (action !== "copy" && selected.length > 100) { setValidation({ key: "SelectionLimit" }); return; }
    try {
      const values = await resolveFullRows(selected, columns.map(field => field.id));
      if (action !== "clear") await copyTextToClipboard(copyTSV(values.map(row => {
        const cells = { ...row.values };
        for (const field of columns) {
          const pending = writes.get(row.rowID, field.id);
          if (pending) cells[field.id] = pending.rawValue;
        }
        return { ...row, values: cells };
      }), columns));
      if (action !== "copy" && latestPasteLayout.current === pasteLayout) await writeCells(values.flatMap(row => columns.filter(field => canClear(field) && row.values[field.id] !== undefined).map(field => ({ rowID: row.rowID, field, original: row.values[field.id], value: undefined, draft: "" }))));
    } catch (error) {
      setValidation(error instanceof TruncatedRowChangedError ? { key: "ChangedSinceSelection" } : { key: action === "copy" ? "CopyFailed" : "WriteFailed" });
    }
  }
  async function commit(moveTo?: "down" | "right" | "left", restoreFocus = true, editOverride?: GridState["editing"]) {
    const edit = editOverride ?? state.editing, base = edit && rows.find(item => item.rowID === edit.cell.rowID);
    const inPeek = !!activePeekID;
    let row = inPeek ? peekQuery.data?.row : base && (hydrated.get(base.rowID) ?? base);
    const field = edit && table.fields.find(item => item.id === edit.cell.fieldID);
    if (!edit || !row || !field || blockingReadError) return false;
    if (row.rowID !== edit.cell.rowID) return false;
    if (!inPeek && isCellTruncated(row, field.id)) {
      editorClosed.current = true;
      dispatch({ type: "openPeek", cell: edit.cell });
      return false;
    }
    if (editorClosed.current) return true;
    if (inPeek) moveTo = undefined;
    if (auditKind(field)) { cancelEdit(); return true; }
    if (edit.selected) {
      editorClosed.current = true;
      const reference = referenceKind(field.kind);
      const originalIDs = reference ? referenceIDs(field, edit.original) : optionValue(field, edit.original);
      const created = edit.selected.filter(id => edit.creations?.includes(id));
      const changed = !sameCell(edit.selected, originalIDs);
      const complete = completeOptions(field);
      const unavailable = !reference && changed && edit.selected.some(id => !created.includes(id) &&
        (complete || !originalIDs.includes(id)) && !field.config.options?.some(option => option.id === id));
      if (unavailable || (!reference && changed && created.length > 0 && !complete)) {
        dispatch({ type: "cancel" });
        setValidation({ key: "ChooseAgain" });
        if (restoreFocus) restoreCellFocus();
        return false;
      }
      const value = field.kind === "multiSelect" || (reference && field.config.multiple && edit.selected.length) ? edit.selected : edit.selected[0];
      const captions = reference ? referenceCaptions(field, edit.selected, refs, edit.captions) : undefined;
      if (reference && captions?.length) {
        const refUpdates = captions.map(caption => captionToWorkspaceRefs(field.kind, caption, field.config.table));
        setOptimisticRefs(current => mergeWorkspaceRefs(current, ...refUpdates));
      }
      if (changed) void writeCells([{
        rowID: row.rowID,
        field,
        original: edit.original,
        value,
        draft: reference ? captions?.map(caption => caption.name).join(", ") ?? "" : edit.selected.map(id => field.config.options?.find(option => option.id === id)?.name ?? id).join(", "),
        createOptions: !reference && created.length > 0,
      }]);
      dispatch({ type: "commit" });
      if (moveTo === "down") move(1, 0);
      if (moveTo === "right") move(0, 1, true);
      if (moveTo === "left") move(0, -1, true);
      if (restoreFocus) restoreCellFocus();
      return true;
    }
    let value: unknown = edit.value;
    if (field.kind === "number") {
      if (!edit.value.trim()) value = undefined;
      else {
        try { value = exactNumber(edit.value, field.config.format === "integer"); }
        catch { setValidation({ key: "InvalidNumber" }); return false; }
      }
    } else if (field.kind === "date") {
      try { value = dateValue(field, edit.value, edit.time ?? "", edit.original); }
      catch { setValidation({ key: field.config.withTime ? "InvalidDateTime" : "InvalidDate" }); return false; }
    } else if (!edit.value) value = undefined;
    const resolvedID = inserts.resolveRowID(row.rowID);
    if (resolvedID !== row.rowID) {
      dispatch({ type: "replaceRow", from: row.rowID, to: resolvedID });
      row = { ...row, rowID: resolvedID };
    }
    const pendingInsert = optimisticByRow.get(row.rowID);
    if (row.rowID.startsWith("pending-") && pendingInsert) {
      const draft: InsertDraft = { field, original: edit.original, value, text: edit.value };
      inserts.commitDraft(pendingInsert.temporaryID, draft);
      editorClosed.current = true;
      setValidation("");
      dispatch({ type: "commit" });
      if (pendingInsert.failed) {
        setWriteFocus({ rowID: pendingInsert.temporaryID, fieldID: field.id, requestID: pendingInsert.id });
      } else {
        if (moveTo === "down") move(1, 0);
        if (moveTo === "right") move(0, 1, true);
        if (moveTo === "left") move(0, -1, true);
        if (restoreFocus) restoreCellFocus();
      }
      return true;
    }
    if (!row.etag && row.rowID.startsWith("pending-")) return false;
    editorClosed.current = true;
    setValidation("");
    if (!sameCell(value, edit.original)) {
      void writeCells([{ rowID: row.rowID, field, original: edit.original, value, draft: edit.value }]);
    }
    dispatch({ type: "commit" });
    if (moveTo === "down") move(1, 0);
    if (moveTo === "right") move(0, 1, true);
    if (moveTo === "left") move(0, -1, true);
    if (restoreFocus) restoreCellFocus();
    return true;
  }
  const [validation, setValidationState] = useState<GridMessage>();
  const setValidation = (value: GridMessage | string) => setValidationState(value ? typeof value === "string" ? { message: value } : value : undefined);
  const gridMessageText = (notice?: GridMessage) => notice && ("code" in notice ? translateWorkspaceError(notice.code, notice.message)
    : "error" in notice ? errorMessage(notice.error)
    : "message" in notice ? notice.message
    : "paste" in notice ? formatPasteError(notice.paste)
    : notice.key === "RangeWriteBlocked" && notice.row !== undefined
      ? notice.field ? `${wt("Row")} ${notice.row} · ${notice.field}: ${wt(notice.key)}` : `${wt("Row")} ${notice.row}: ${wt(notice.key)}`
      : wt(notice.key));
  const validationText = gridMessageText(validation);
  function cellStatus(rowID: string, fieldID: string) {
    return writes.get(rowID, fieldID) ?? inserts.pendingCell(rowID, fieldID, titleID);
  }
  const [writeFocus, setWriteFocus] = useState<Cell & { requestID?: string }>();
  const focusedWrite = writeFocus && cellStatus(writeFocus.rowID, writeFocus.fieldID);
  const writeFocused = !!writeFocus && !!focusedWrite && focusedWrite.state !== "writing" && (!writeFocus.requestID || focusedWrite.requestID === writeFocus.requestID);
  const failureCell = !state.editing && !activePeekID && writeFocused && (focusedWrite.state === "unknown" || focusedWrite.state === "conflict") && fieldIDs.includes(writeFocus.fieldID) && rows.some(row => row.rowID === writeFocus.rowID) ? writeFocus : undefined;
  const visibleCell = failureCell ?? state.cell;
  function openWriteStatus(cell: Cell) {
    const pending = cellStatus(cell.rowID, cell.fieldID);
    if (!pending || pending.state === "writing") return false;
    dispatch({ type: "select", cell });
    setWriteFocus({ rowID: cell.rowID, fieldID: cell.fieldID, requestID: pending.requestID });
    return true;
  }
  function historyDraftText(field: FieldInfo, value: unknown): string {
    if (value == null) return "";
    if (optionKind(field)) {
      return optionValue(field, value).map(id => field.config.options?.find(option => option.id === id)?.name ?? id).join(", ");
    }
    if (referenceKind(field.kind)) {
      return referenceCaptions(field, referenceIDs(field, value), refs).map(caption => caption.name).join(", ");
    }
    if (field.kind === "checkbox") return String(value === true);
    return textValue(value);
  }
  async function writeCells(changes: Parameters<typeof writes.write>[1], showFailure = true, rectangle?: Update[], recordHistory = true) {
    const first = changes[0];
    if (!first || blockingReadError) return;
    const write = writes.write(table.definitionETag, changes, undefined, !preview || changes.some(change => change.createOptions), rectangle);
    if (!write) return;
    if ("blocked" in write) return write.blocked;
    const cell = { rowID: first.rowID, fieldID: first.field.id, requestID: write.requestID };
    const writeEpoch = historyEpochRef.current;
    const outcome = await write.completion;
    if (outcome === "committed" && recordHistory && historyEpochRef.current === writeEpoch) {
      const batch: UndoBatch = changes
        .filter(change => !change.rowID.startsWith("pending-") && !sameCell(change.original, change.value))
        .map(change => ({ rowID: change.rowID, fieldID: change.field.id, before: change.original, after: change.value }));
      if (batch.length > 0) {
        undoStackRef.current.push(batch);
        if (undoStackRef.current.length > MAX_UNDO_STACK) undoStackRef.current.shift();
        redoStackRef.current = [];
      }
    }
    if (showFailure && outcome && outcome !== "committed") {
      const target = writes.failureCell(write.requestID);
      setWriteFocus(target ? { ...target, requestID: write.requestID } : cell);
    }
  }
  async function runHistoryStep(direction: "undo" | "redo") {
    if (historyBusyRef.current || blockingReadError || preview || readOnly(table.path) || liveEditRef.current || activePeekID) return;
    const sourceRef = direction === "undo" ? undoStackRef : redoStackRef;
    const targetRef = direction === "undo" ? redoStackRef : undoStackRef;
    const source = sourceRef.current;
    let skippedStale = false;
    let batch: UndoBatch | undefined;
    let appliedEntries: UndoBatch = [];
    let changes: Parameters<typeof writes.write>[1] = [];
    while (source.length > 0) {
      const candidate = source.at(-1);
      if (!candidate?.length) {
        source.pop();
        continue;
      }
      const nextApplied: UndoBatch = [];
      const nextChanges: Parameters<typeof writes.write>[1] = [];
      for (const entry of candidate) {
        const field = table.fields.find(item => item.id === entry.fieldID);
        if (!field || !field.writable) continue;
        const original = direction === "undo" ? entry.after : entry.before;
        const value = direction === "undo" ? entry.before : entry.after;
        nextApplied.push(entry);
        nextChanges.push({ rowID: entry.rowID, field, original, value, draft: historyDraftText(field, value) });
      }
      if (nextChanges.length === 0) {
        source.pop();
        skippedStale = true;
        continue;
      }
      batch = candidate;
      appliedEntries = nextApplied;
      changes = nextChanges;
      break;
    }
    if (skippedStale) toast.warning(wt("WriteFailed"));
    if (!batch || changes.length === 0) return;
    setValidation("");
    if (guardRange(changes)) return;
    const epoch = historyEpochRef.current;
    historyBusyRef.current = true;
    try {
      const write = writes.write(table.definitionETag, changes, undefined, true);
      if (!write) return;
      if ("blocked" in write && write.blocked) {
        const index = rowIDs.indexOf(write.blocked.rowID);
        setValidation({ key: "RangeWriteBlocked", row: index < 0 ? write.blocked.rowID : index + 1, field: write.blocked.field.name });
        return;
      }
      if ("blocked" in write) return;
      const outcome = await write.completion;
      if (historyEpochRef.current !== epoch) return;
      if (outcome === "committed") {
        const currentSource = sourceRef.current;
        const idx = currentSource.lastIndexOf(batch);
        if (idx >= 0) currentSource.splice(idx, 1);
        const currentTarget = targetRef.current;
        currentTarget.push(appliedEntries);
        if (currentTarget.length > MAX_UNDO_STACK) currentTarget.shift();
        const first = appliedEntries[0];
        if (first && rowIDs.includes(first.rowID) && fieldIDs.includes(first.fieldID)) {
          dispatch({ type: "select", cell: { rowID: first.rowID, fieldID: first.fieldID } });
          focusProxy();
        }
      } else if (outcome) {
        const info = writes.failureInfo(write.requestID);
        const errorCode = info?.code?.toLowerCase();
        const isPermanent = outcome === "rejected" && (
          info?.status === 404
          || (errorCode !== undefined && (
            errorCode === "not_found"
            || errorCode === "row_not_found"
            || errorCode === "field_not_found"
            || errorCode === "table_not_found"
            || errorCode === "read_only"
            || errorCode === "field_read_only"
            || errorCode === "table_read_only"
            || errorCode === "immutable"
            || errorCode === "readonly"
          ))
        );
        if (isPermanent) {
          const currentSource = sourceRef.current;
          const idx = currentSource.lastIndexOf(batch);
          if (idx >= 0) currentSource.splice(idx, 1);
          for (const change of changes) writes.discard(change.rowID, change.field.id);
          toast.warning(info?.message || wt("WriteFailed"));
        } else {
          const failure = writes.failureCell(write.requestID);
          setWriteFocus(failure ? { ...failure, requestID: write.requestID } : { rowID: changes[0].rowID, fieldID: changes[0].field.id, requestID: write.requestID });
        }
      }
    } finally {
      if (historyEpochRef.current === epoch) historyBusyRef.current = false;
    }
  }
  const runHistoryStepRef = useRef(runHistoryStep);
  runHistoryStepRef.current = runHistoryStep;
  const insertBridgeRef = useRef<InsertGridBridge>({} as InsertGridBridge);
  insertBridgeRef.current = {
    isEditingRow: rowID => liveEditRef.current?.cell.rowID === rowID && !editorClosed.current,
    stashLiveEdit: () => inserts.stashDraft(liveEditRef.current, table.fields),
    commitLiveEditForRetry: () => {
      inserts.stashDraft(liveEditRef.current, table.fields);
      editorClosed.current = true;
      dispatch({ type: "commit" });
    },
    onReplaceRow: (from, to) => {
      for (const stack of [undoStackRef.current, redoStackRef.current]) {
        for (const batch of stack) {
          for (const entry of batch) {
            if (entry.rowID === from) entry.rowID = to;
          }
        }
      }
      dispatch({ type: "replaceRow", from, to });
    },
    onInsertedRow: (insertedRow, item) => {
      if (item.end) setSessionRows(current => [...current, insertedRow]);
      if (item.end === "peek") {
        const title = table.fields.find(field => field.id === item.titleFieldID);
        const cell = { rowID: insertedRow.rowID, fieldID: item.titleFieldID };
        if (title && canEdit(title)) editNewPeek.current = cell;
        dispatch({ type: "openPeek", cell });
      }
    },
    writeDraft: change => writeCells([change]),
    onClearWriteFocus: rowID => setWriteFocus(current => current?.rowID === rowID ? undefined : current),
    onSetWriteFocus: focus => setWriteFocus(focus),
    onInsertMessage: message => setValidation(message),
    onInsertErrorKey: key => setValidation({ key }),
  };
  useLayoutEffect(() => {
    const bridge: InsertGridBridge = {
      isEditingRow: rowID => insertBridgeRef.current.isEditingRow(rowID),
      stashLiveEdit: rowID => insertBridgeRef.current.stashLiveEdit(rowID),
      commitLiveEditForRetry: rowID => insertBridgeRef.current.commitLiveEditForRetry(rowID),
      onReplaceRow: (from, to) => insertBridgeRef.current.onReplaceRow(from, to),
      onInsertedRow: (row, item) => insertBridgeRef.current.onInsertedRow(row, item),
      writeDraft: change => insertBridgeRef.current.writeDraft(change),
      onClearWriteFocus: rowID => insertBridgeRef.current.onClearWriteFocus(rowID),
      onSetWriteFocus: focus => insertBridgeRef.current.onSetWriteFocus(focus),
      onInsertMessage: message => insertBridgeRef.current.onInsertMessage(message),
      onInsertErrorKey: key => insertBridgeRef.current.onInsertErrorKey(key),
    };
    inserts.bindGrid(bridge);
    return () => inserts.bindGrid(undefined);
  }, [inserts]);
  function guardRange(destinations: { rowID: string; field: FieldInfo }[], deleting = false) {
    const blocked = destinations.find(({ rowID, field }) => {
      const pending = writes.get(rowID, field.id);
      return pending && (deleting || ["writing", "unknown", "conflict"].includes(pending.state));
    });
    if (!blocked) return false;
    const index = rowIDs.indexOf(blocked.rowID);
    setValidation({ key: "RangeWriteBlocked", row: index < 0 ? blocked.rowID : index + 1, field: blocked.field.name });
    return true;
  }
  async function writeRange(changes: Parameters<typeof writes.write>[1], destinations: { rowID: string; field: FieldInfo }[] = changes, rectangle?: Update[]) {
    setValidation("");
    if (guardRange(destinations)) return;
    const blocked = await writeCells(changes, true, rectangle);
    if (!blocked) return;
    const index = rowIDs.indexOf(blocked.rowID);
    setValidation({ key: "RangeWriteBlocked", row: index < 0 ? blocked.rowID : index + 1, field: blocked.field.name });
  }
  function writePaste(plan: ReturnType<typeof planPaste>) {
    return writeRange(plan.changes, plan.destinations, plan.updates);
  }
  async function pasteText(value: string, end = bounds && [bounds.bottom, bounds.right] as [number, number]) {
    if (!bounds) return;
    try {
      const start = [bounds.top, bounds.left] as [number, number], finish = end ?? start;
      const plan = planPaste(table, rows.map(row => hydrated.get(row.rowID) ?? row), fields, start, value, finish);
      if (plan.appended) { setValidation({ key: "PasteRowsExisting" }); return; }
      if (!plan.updated) return;
      const targets = rows.slice(plan.top, plan.top + plan.updated), ids = targets.map(row => row.rowID);
      const targetFieldIDs = [...new Set(plan.destinations.map(dest => dest.field.id))];
      const exact = await resolveFullRows(ids, targetFieldIDs.length ? targetFieldIDs : fields.map(field => field.id));
      if (latestPasteLayout.current !== pasteLayout) { setValidation({ key: "ChooseAgain" }); return; }
      const fresh = new Map(exact.map(row => [row.rowID, row]));
      const changes = planPaste(table, rows.map(row => fresh.get(row.rowID) ?? hydrated.get(row.rowID) ?? row), fields, start, value, finish);
      if (!changes.destinations.length) return;
      if (changes.options.length || changes.losses.length) {
        setValidation("");
        setPasteConfirm({ plan: changes, layout: pasteLayout });
      } else await writePaste(changes);
    } catch (error) {
      setValidation(error instanceof TruncatedRowChangedError ? { key: "ChangedSinceSelection" } : error instanceof PasteError ? { paste: error.detail } : error instanceof Error ? { message: error.message } : { key: "WriteFailed" });
    }
  }
  const liveAttachmentContextRef = useRef({ hydrated, rows, writes, blockingReadError, definitionETag: table.definitionETag });
  liveAttachmentContextRef.current = { hydrated, rows, writes, blockingReadError, definitionETag: table.definitionETag };
  function readLiveAttachmentIDs(rowID: string, fieldID: string, fallbackRow: Row): string[] {
    const cellKey = `${rowID}\u0000${fieldID}`;
    const localDraft = localAttachmentDraftRef.current.get(cellKey);
    if (localDraft !== undefined) return localDraft;
    const live = liveAttachmentContextRef.current;
    const recent = recentCommittedAttachmentRef.current.get(cellKey);
    if (recent) {
      if (recent.hydratedRef === live.hydrated) return recent.ids;
      recentCommittedAttachmentRef.current.delete(cellKey);
    }
    const pending = live.writes.get(rowID, fieldID);
    if (pending) return attachmentIDs(pending.rawValue);
    const liveRow = live.hydrated.get(rowID) ?? live.rows.find(item => item.rowID === rowID) ?? fallbackRow;
    return attachmentIDs(liveRow.values[fieldID]);
  }
  function enqueueAttachmentWrite(cellKey: string, task: () => Promise<void>): Promise<void> {
    const prev = attachmentWriteQueuesRef.current.get(cellKey) ?? Promise.resolve();
    const run = prev.catch(() => undefined).then(task);
    const tracked = run.finally(() => {
      if (attachmentWriteQueuesRef.current.get(cellKey) === tracked) {
        attachmentWriteQueuesRef.current.delete(cellKey);
      }
    });
    attachmentWriteQueuesRef.current.set(cellKey, tracked);
    return tracked;
  }
  async function commitAttachmentWrite(row: Row, field: FieldInfo, nextIDs: string[]) {
    const cellKey = `${row.rowID}\u0000${field.id}`;
    const signal = unmountAbortRef.current?.signal;
    const live = liveAttachmentContextRef.current;
    if (signal?.aborted || live.blockingReadError) return;
    const recent = recentCommittedAttachmentRef.current.get(cellKey);
    if (recent && recent.hydratedRef !== live.hydrated) {
      recentCommittedAttachmentRef.current.delete(cellKey);
    }
    const liveRow = live.hydrated.get(row.rowID) ?? live.rows.find(item => item.rowID === row.rowID) ?? row;
    const original = recent && recent.hydratedRef === live.hydrated
      ? (recent.ids.length > 0 ? recent.ids : undefined)
      : liveRow.values[field.id];
    const value = nextIDs.length > 0 ? nextIDs : undefined;
    const write = live.writes.write(
      live.definitionETag,
      [{ rowID: row.rowID, field, original, value, draft: nextIDs.join(", ") }],
      undefined,
      !preview,
    );
    if (!write || "blocked" in write) return;
    const outcome = await write.completion;
    if (outcome === "committed") {
      recentCommittedAttachmentRef.current.set(cellKey, {
        ids: nextIDs,
        hydratedRef: liveAttachmentContextRef.current.hydrated,
      });
    } else if (outcome) {
      const target = live.writes.failureCell(write.requestID);
      setWriteFocus(target ? { ...target, requestID: write.requestID } : { rowID: row.rowID, fieldID: field.id, requestID: write.requestID });
    }
  }
  function updateCellAttachments(row: Row, field: FieldInfo, nextIDs: string[]) {
    if (!field.writable || liveAttachmentContextRef.current.blockingReadError) return;
    const cellKey = `${row.rowID}\u0000${field.id}`;
    localAttachmentDraftRef.current.set(cellKey, nextIDs);
    void enqueueAttachmentWrite(cellKey, async () => {
      try {
        await commitAttachmentWrite(row, field, nextIDs);
      } finally {
        if (localAttachmentDraftRef.current.get(cellKey) === nextIDs) {
          localAttachmentDraftRef.current.delete(cellKey);
        }
      }
    });
  }
  function uploadCellAttachments(row: Row, field: FieldInfo, sources: UploadSource[]): Promise<void> {
    if (!field.writable || liveAttachmentContextRef.current.blockingReadError || !sources.length) {
      return Promise.resolve();
    }
    const cellKey = `${row.rowID}\u0000${field.id}`;
    const prev = uploadQueuesRef.current.get(cellKey) ?? Promise.resolve();
    const run = prev.catch(() => undefined).then(async () => {
      const signal = unmountAbortRef.current?.signal;
      if (!signal || signal.aborted || liveAttachmentContextRef.current.blockingReadError) return;
      const initialExisting = readLiveAttachmentIDs(row.rowID, field.id, row);
      try {
        const result = await uploadAttachmentBatch({
          sources,
          existingIDs: initialExisting,
          signal,
        });
        if (signal.aborted) return;
        if (result.limitExceeded) {
          setValidation({ key: "AttachmentLimitExceeded" });
          return;
        }
        if (Object.keys(result.addedRefs.attachments ?? {}).length > 0) {
          setOptimisticRefs(current => mergeWorkspaceRefs(current, result.addedRefs));
        }
        if (!result.uploadedIDs.length) return;
        await enqueueAttachmentWrite(cellKey, async () => {
          if (signal.aborted || liveAttachmentContextRef.current.blockingReadError) return;
          const liveExisting = readLiveAttachmentIDs(row.rowID, field.id, row);
          const merged = [...liveExisting];
          const seen = new Set(merged);
          for (const id of result.uploadedIDs) {
            if (!seen.has(id)) {
              seen.add(id);
              merged.push(id);
            }
          }
          if (merged.length > MAX_ATTACHMENTS_PER_CELL) {
            setValidation({ key: "AttachmentLimitExceeded" });
            return;
          }
          setValidation("");
          localAttachmentDraftRef.current.set(cellKey, merged);
          try {
            await commitAttachmentWrite(row, field, merged);
          } finally {
            if (localAttachmentDraftRef.current.get(cellKey) === merged) {
              localAttachmentDraftRef.current.delete(cellKey);
            }
          }
        });
      } catch (error) {
        if (!signal.aborted) {
          setValidation({ error });
        }
      }
    });
    const tracked = run.finally(() => {
      if (uploadQueuesRef.current.get(cellKey) === tracked) {
        uploadQueuesRef.current.delete(cellKey);
      }
    });
    uploadQueuesRef.current.set(cellKey, tracked);
    return tracked;
  }
  function openAttachmentPreview(row: Row, field: FieldInfo, items: CanvasAttachmentItem[], index: number) {
    if (!items.length) return;
    setAttachmentPreview({ rowID: row.rowID, fieldID: field.id, items, index: Math.max(0, Math.min(items.length - 1, index)) });
  }
  function buildSyncSelectionTSV(): { tsv: string; hasIncomplete: boolean } | null {
    if (!bounds) return null;
    const selected = rowIDs.slice(bounds.top, bounds.bottom + 1);
    const columns = fields.slice(bounds.left, bounds.right + 1);
    if (!selected.length || !columns.length) return null;
    const colIDs = columns.map(field => field.id);
    let hasIncomplete = false;
    const resolvedRows = selected.map(id => {
      const cached = hydrated.get(id);
      if (!cached || hasTruncatedCell(cached, colIDs)) {
        hasIncomplete = true;
      }
      const base = cached ?? rows.find(item => item.rowID === id);
      const cells = { ...(base?.values ?? {}) };
      for (const field of columns) {
        const pending = writes.get(id, field.id);
        if (pending) cells[field.id] = pending.rawValue;
      }
      return { rowID: id, etag: base?.etag ?? "", values: cells };
    });
    return { tsv: copyTSV(resolvedRows, columns), hasIncomplete };
  }
  function handleCopyOrCut(event: ClipboardEvent<HTMLElement>, action: "copy" | "cut") {
    if (state.editing || composing.current || !bounds) return;
    event.preventDefault();
    const syncData = buildSyncSelectionTSV();
    if (syncData && event.clipboardData) {
      event.clipboardData.setData("text/plain", syncData.tsv);
    }
    if (action === "cut") {
      void actOnSelection(syncData?.hasIncomplete ? "cut" : "clear");
    } else if (syncData?.hasIncomplete || !event.clipboardData) {
      void actOnSelection("copy");
    }
    if (proxyRef.current && document.activeElement === proxyRef.current) {
      syncProxySentinel(proxyRef.current);
    }
  }
  function openTableSearch() {
    setSearchOpen(true);
    if (searchRef.current) {
      searchRef.current.focus();
      searchRef.current.select();
    } else {
      requestAnimationFrame(() => {
        searchRef.current?.focus();
        searchRef.current?.select();
      });
    }
  }
  function handlePaste(event: ClipboardEvent<HTMLElement>) {
    if (state.editing || composing.current || !bounds) return;
    if (selectedRow && hydrated.has(selectedRow.rowID) && selectedField?.kind === "attachment" && selectedField.writable) {
      const rawFiles = [...(event.clipboardData.files ?? [])];
      if (!rawFiles.length && event.clipboardData.items) {
        for (const item of [...event.clipboardData.items]) {
          if (item.kind === "file") {
            const file = item.getAsFile();
            if (file) rawFiles.push(file);
          }
        }
      }
      if (rawFiles.length > 0) {
        event.preventDefault();
        void uploadCellAttachments(selectedRow, selectedField, rawFiles);
        return;
      }
    }
    const value = event.clipboardData.getData("text/plain");
    if (!value) return;
    event.preventDefault();
    void pasteText(value);
  }
  async function applyFillRange(source: CanvasSelectionRect, target: CanvasSelectionRect) {
    const fillsDown = target.bottom > source.bottom;
    const fillsRight = target.right > source.right;
    if (!fillsDown && !fillsRight) return;
    const allFields = fields.slice(target.left, target.right + 1);
    const allRows = rows.slice(target.top, target.bottom + 1);
    const destRowCount = target.bottom - source.top;
    if (!allFields.length || !allRows.length) return;
    if (destRowCount > 100) {
      setValidation({ paste: { code: "paste_rows_limit", row: source.top + 1, field: allFields[0].name, actual: destRowCount, limit: 100 } });
      return;
    }
    try {
      const resolved = await resolveFullRows(allRows.map(row => row.rowID), allFields.map(field => field.id));
      const fresh = new Map(resolved.map(row => [row.rowID, row]));
      if (latestPasteLayout.current !== pasteLayout) { setValidation({ key: "ChooseAgain" }); return; }
      const freshRows = rows.map(row => fresh.get(row.rowID) ?? hydrated.get(row.rowID) ?? row);

      if (fillsDown && !fillsRight) {
        const sourceFields = fields.slice(source.left, source.right + 1);
        const sourceRowCount = source.bottom - source.top + 1;
        const fillRows: Row[] = [];
        for (let r = source.bottom + 1; r <= target.bottom; r++) {
          const srcRow = freshRows[source.top + ((r - source.bottom - 1) % sourceRowCount)];
          if (srcRow) fillRows.push(srcRow);
        }
        const tsv = copyTSV(fillRows, sourceFields);
        const plan = planPaste(table, freshRows, fields, [source.bottom + 1, source.left], tsv, [target.bottom, source.right]);
        const destinations = [...sourceFields.map(field => ({ rowID: freshRows[source.top]!.rowID, field })), ...plan.destinations];
        await writeRange(plan.changes, destinations, plan.updates);
        return;
      }

      const sourceRowCount = source.bottom - source.top + 1;
      const sourceColCount = source.right - source.left + 1;
      const rightRows: Row[] = [];
      for (let r = source.top; r <= target.bottom; r++) {
        const srcRow = freshRows[source.top + ((r - source.top) % sourceRowCount)];
        if (srcRow) rightRows.push(srcRow);
      }
      const tiledSourceFields: FieldInfo[] = [];
      for (let c = source.right + 1; c <= target.right; c++) {
        const srcField = fields[source.left + ((c - source.left) % sourceColCount)];
        if (srcField) tiledSourceFields.push(srcField);
      }
      if (rightRows.length && tiledSourceFields.length) {
        const tsv = copyTSV(rightRows, tiledSourceFields);
        const plan = planPaste(
          table,
          freshRows,
          fields,
          [source.top, source.right + 1],
          tsv,
          [target.bottom, target.right],
        );
        if (plan.destinations.length) {
          if (plan.options.length || plan.losses.length) {
            setValidation("");
            setPasteConfirm({ plan, layout: pasteLayout });
          } else if (plan.changes.length) {
            await writePaste(plan);
          }
        }
      }
      if (fillsDown) {
        const sourceFields = fields.slice(source.left, source.right + 1);
        const downRows: Row[] = [];
        for (let r = source.bottom + 1; r <= target.bottom; r++) {
          const srcRow = freshRows[source.top + ((r - source.bottom - 1) % sourceRowCount)];
          if (srcRow) downRows.push(srcRow);
        }
        if (downRows.length && sourceFields.length) {
          const downTsv = copyTSV(downRows, sourceFields);
          const downPlan = planPaste(
            table,
            freshRows,
            fields,
            [source.bottom + 1, source.left],
            downTsv,
            [target.bottom, source.right],
          );
          if (downPlan.destinations.length) {
            if (downPlan.options.length || downPlan.losses.length) {
              setValidation("");
              setPasteConfirm({ plan: downPlan, layout: pasteLayout });
            } else if (downPlan.changes.length) {
              await writePaste(downPlan);
            }
          }
        }
      }
    } catch (error) {
      setValidation(error instanceof TruncatedRowChangedError ? { key: "ChangedSinceSelection" } : error instanceof PasteError ? { paste: error.detail } : error instanceof Error ? { message: error.message } : { key: "WriteFailed" });
    }
  }
  async function fillDown() {
    if (!bounds || bounds.top === bounds.bottom) return;
    await applyFillRange(
      { top: bounds.top, bottom: bounds.top, left: bounds.left, right: bounds.right },
      { top: bounds.top, bottom: bounds.bottom, left: bounds.left, right: bounds.right },
    );
  }
  function startFillHandleDrag(source: CanvasSelectionRect, startClientX: number, startClientY: number) {
    let lastRow = source.bottom;
    let lastCol = source.right;
    const onMove = (moveEvent: globalThis.PointerEvent) => {
      const scroller = scrollRef.current;
      if (!scroller) return;
      const box = scroller.getBoundingClientRect();
      const localY = moveEvent.clientY - box.top;
      const localX = moveEvent.clientX - box.left;
      const downDist = Math.max(0, moveEvent.clientY - startClientY);
      const rightDist = Math.max(0, moveEvent.clientX - startClientX);
      const contentY = localY + scrollPosRef.current.top;
      const rawRow = contentY >= HEADER_HEIGHT ? Math.floor((contentY - HEADER_HEIGHT) / currentRowHeight) : -1;
      const targetRow = rawRow >= 0 && rows.length > 0 ? Math.min(rows.length - 1, rawRow) : -1;
      const targetCol = coordManager.getColIndexAtViewportX(localX, scrollPosRef.current.left);
      if (rightDist > 8 && rightDist > downDist) {
        lastRow = source.bottom;
        lastCol = targetCol >= source.right ? targetCol : source.right;
      } else {
        lastRow = targetRow >= source.bottom ? targetRow : source.bottom;
        lastCol = source.right;
      }
      setFillPreview({
        source,
        target: { top: source.top, left: source.left, bottom: lastRow, right: lastCol },
      });
    };
    const onUp = () => {
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onUp);
      window.removeEventListener("pointercancel", onUp);
      setFillPreview(null);
      if (lastRow > source.bottom || lastCol > source.right) {
        void applyFillRange(source, { top: source.top, left: source.left, bottom: lastRow, right: lastCol });
      }
    };
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
    window.addEventListener("pointercancel", onUp);
  }
  const hitAttachmentCellAtClient = useCallback(
    (clientX: number, clientY: number): { rowIndex: number; colIndex: number; row: Row; field: FieldInfo } | null => {
      const scroller = scrollRef.current;
      if (!scroller) return null;
      const box = scroller.getBoundingClientRect();
      const localX = clientX - box.left;
      const localY = clientY - box.top;
      if (localX < 0 || localY < 0 || localX > box.width || localY > box.height) return null;
      const hit = coordManager.hitTest(localX, localY, scrollPosRef.current.left, scrollPosRef.current.top);
      if (hit.kind !== "cell") return null;
      const field = fields[hit.colIndex];
      const baseRow = rows[hit.rowIndex];
      if (!field || field.kind !== "attachment" || !field.writable || !baseRow) return null;
      const row = hydrated.get(baseRow.rowID) ?? baseRow;
      return { rowIndex: hit.rowIndex, colIndex: hit.colIndex, row, field };
    },
    [coordManager, fields, hydrated, rows],
  );
  useFileDropHandles(
    (detail) => {
      if (detail.error) {
        setValidation(uploadDropError(detail.error));
        return;
      }
      if (!detail.files?.length) return;
      const target = hitAttachmentCellAtClient(detail.x, detail.y);
      if (!target) return;
      void uploadCellAttachments(target.row, target.field, detail.files);
    },
    layout === "table" && !preview && !initialRow && !readOnly(table.path),
  );
  function resizeColumn(field: FieldInfo, event: React.PointerEvent<HTMLSpanElement>) {
    if (event.button !== 0) return;
    event.preventDefault();
    event.stopPropagation();
    resizeCleanupRef.current?.();
    const startWidth = event.currentTarget.closest("th")?.getBoundingClientRect().width ?? Number(view.view.widths?.[field.id] ?? 160);
    const baselineWidth = clampColWidth(startWidth);
    const session = {
      field,
      startX: event.clientX,
      startWidth,
      latestWidth: baselineWidth,
      dragging: false,
    };
    resizeSessionRef.current = session;

    let active = true;
    const finish = (commit = true) => {
      if (!active) return;
      active = false;
      window.removeEventListener("pointermove", movePointer);
      window.removeEventListener("pointerup", onEnd);
      window.removeEventListener("pointercancel", onEnd);
      window.removeEventListener("blur", onEnd);
      if (resizeCleanupRef.current === abortSession) {
        resizeCleanupRef.current = null;
      }
      if (resizeSessionRef.current === session) {
        resizeSessionRef.current = null;
      }
      setResizingFieldID(undefined);
      const env = resizeEnvRef.current;
      const savedBaseline = Number(env.viewWidths?.[session.field.id] ?? baselineWidth);
      if (commit && session.dragging && !env.readError && session.latestWidth !== baselineWidth && session.latestWidth !== savedBaseline) {
        env.tools.patchView({ widths: { ...env.viewWidths, [session.field.id]: session.latestWidth } });
      }
    };
    const abortSession = () => finish(false);
    const onEnd = () => finish(true);
    const movePointer = (moveEvent: globalThis.PointerEvent) => {
      if (!active) return;
      if ((moveEvent.buttons & 1) !== 1) {
        finish(true);
        return;
      }
      const delta = moveEvent.clientX - session.startX;
      if (!session.dragging) {
        if (Math.abs(delta) < 3) return;
        session.dragging = true;
        setResizingFieldID(session.field.id);
      }
      const nextWidth = clampColWidth(session.startWidth + delta);
      if (nextWidth !== session.latestWidth) {
        session.latestWidth = nextWidth;
        setWidthDraft(current => (current[session.field.id] === nextWidth ? current : { ...current, [session.field.id]: nextWidth }));
      }
    };

    resizeCleanupRef.current = abortSession;
    window.addEventListener("pointermove", movePointer);
    window.addEventListener("pointerup", onEnd);
    window.addEventListener("pointercancel", onEnd);
    window.addEventListener("blur", onEnd);
  }
  function fitColumn(field: FieldInfo) {
    resizeCleanupRef.current?.();
    const canvas = document.createElement("canvas"), context = canvas.getContext("2d");
    if (!context) return;
    const header = scrollRef.current?.querySelector<HTMLElement>(`th[data-field="${field.id}"]`);
    context.font = header ? getComputedStyle(header).font : "500 14px system-ui";
    const loaded = rows.slice(0, 100).map(row => hydrated.get(row.rowID) ?? row);
    const width = Math.ceil(Math.max(80, ...loaded.map(row => context.measureText(displayCellValue(field, row.values[field.id], locale)).width + 24), context.measureText(field.name).width + 48));
    setWidthDraft(current => ({ ...current, [field.id]: width }));
    tools.patchView({ widths: { ...view.view.widths, [field.id]: width } });
  }
  function reorderColumn(id: string, target: string, after: boolean) {
    if (id === table.primary || target === table.primary) return;
    const rest = view.view.fieldOrder.filter(fieldID => fieldID !== id);
    const order = moveBefore(view.view.fieldOrder, id, after ? rest[rest.indexOf(target) + 1] : target);
    if (order.some((fieldID, index) => fieldID !== view.view.fieldOrder[index])) tools.patchView({ fieldOrder: order });
  }
  function cellTarget(event: MouseEvent) {
    const target = (event.target as HTMLElement).closest<HTMLElement>("[role=gridcell]");
    const cell: Cell | undefined = target?.dataset.row && target.dataset.field ? { rowID: target.dataset.row, fieldID: target.dataset.field } : undefined;
    return { target, cell };
  }
  function selectCell(cell: Cell, extend = false) {
    dispatch({ type: "select", cell, extend, rows: rowIDs, fields: fieldIDs });
    focusProxy();
  }
  const gutterEnvRef = useRef({ rowIDs, fieldIDs, coordManager });
  gutterEnvRef.current = { rowIDs, fieldIDs, coordManager };
  const handleSelectAllRows = useCallback(() => {
    if (!rowIDs.length || !fieldIDs.length) return;
    dispatch({ type: "all", rows: rowIDs, fields: fieldIDs });
    focusProxy();
  }, [fieldIDs, rowIDs]);
  function handleGutterPointerDown(rowIndex: number, event: ReactPointerEvent<HTMLTableCellElement>) {
    if (event.button !== 0 || state.editing || !rowIDs.length || !fieldIDs.length) return;
    if ((event.target as HTMLElement).closest("[data-row-menu-trigger]")) return;
    event.preventDefault();
    event.stopPropagation();
    gutterDragCleanupRef.current?.();
    const existingAnchor = state.anchor
      ? rowIDs.indexOf(state.anchor.rowID)
      : state.cell
        ? rowIDs.indexOf(state.cell.rowID)
        : -1;
    const startRowIndex = event.shiftKey && existingAnchor >= 0 ? existingAnchor : rowIndex;
    dispatch({ type: "selectRows", anchorRow: startRowIndex, endRow: rowIndex, rows: rowIDs, fields: fieldIDs });
    focusProxy();

    let active = true;
    let lastRow = rowIndex;
    const finish = () => {
      if (!active) return;
      active = false;
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", finish);
      window.removeEventListener("pointercancel", finish);
      window.removeEventListener("blur", finish);
      if (gutterDragCleanupRef.current === finish) {
        gutterDragCleanupRef.current = null;
      }
    };
    const onMove = (moveEvent: globalThis.PointerEvent) => {
      if (!active) return;
      if ((moveEvent.buttons & 1) !== 1) {
        finish();
        return;
      }
      const scroller = scrollRef.current;
      const env = gutterEnvRef.current;
      if (!scroller || !env.rowIDs.length || !env.fieldIDs.length) return;
      const box = scroller.getBoundingClientRect();
      const contentY = moveEvent.clientY - box.top + scrollPosRef.current.top;
      let curRow = env.coordManager.getRowIndexAtContentY(contentY);
      if (curRow < 0) {
        curRow = contentY < HEADER_HEIGHT ? 0 : env.rowIDs.length - 1;
      }
      if (curRow >= 0 && curRow !== lastRow) {
        lastRow = curRow;
        dispatch({ type: "selectRows", anchorRow: startRowIndex, endRow: curRow, rows: env.rowIDs, fields: env.fieldIDs });
      }
    };
    gutterDragCleanupRef.current = finish;
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", finish);
    window.addEventListener("pointercancel", finish);
    window.addEventListener("blur", finish);
  }
  function openMenu(row: Row, left: number, top: number) {
    setMenu({ row, left, top });
  }
  function openRowMenu(rowID: string, event: MouseEvent<HTMLButtonElement>) {
    const row = rows.find(item => item.rowID === rowID);
    if (row) {
      if (titleID && !selectionChanged && !multiMenuRows.some(item => item.rowID === rowID)) selectCell({ rowID, fieldID: titleID });
      openMenu(row, event.clientX, event.clientY);
    }
  }
  async function copyRows(targets: Row[]) {
    if (!targets.length) return;
    try {
      const current = await resolveFullRows(targets.map(row => row.rowID), fields.map(field => field.id));
      await copyTextToClipboard(copyTSV(current.map(row => {
        const cells = { ...row.values };
        for (const field of fields) {
          const pending = writes.get(row.rowID, field.id);
          if (pending) cells[field.id] = pending.rawValue;
        }
        return { ...row, values: cells };
      }), fields));
      setValidation("");
    } catch (error) {
      setValidation(error instanceof TruncatedRowChangedError ? { key: "ChangedSinceSelection" } : { key: "CopyFailed" });
    }
  }
  async function duplicateRow(row: Row) {
    if (table.fields.some(field => writes.get(row.rowID, field.id) && ["writing", "unknown", "conflict"].includes(writes.get(row.rowID, field.id)!.state))) {
      setValidation({ key: "RangeWriteBlocked", row: rowIDs.indexOf(row.rowID) + 1 });
      return;
    }
    setValidation("");
    try {
      const [source] = await resolveFullRows([row.rowID], fields.map(field => field.id));
      const result = await writes.duplicateRow({ rows: [Object.fromEntries(fields.filter(field => field.writable && Object.hasOwn(source.values, field.id)).map(field => [field.id, source.values[field.id]]))], ifDefinitionETag: table.definitionETag, position: { after: row.rowID } });
      if (result === "committed") await skeleton.refetch();
    } catch (error) {
      setValidation(error instanceof TruncatedRowChangedError ? { key: "ChangedSinceSelection" } : { error });
    }
  }
  async function recoverDuplicate(check: boolean) {
    setValidation("");
    try {
      if (await writes.recoverDuplicate(check) === "committed") await skeleton.refetch();
    } catch (error) {
      setValidation({ error });
    }
  }
  const deleteTarget = (row: Pick<Row, "rowID" | "etag">, name: string): DeleteTarget => ({ row: row.rowID, etag: row.etag, name: name === row.rowID ? name : `${name} · ${row.rowID}` });
  const deletionTitle = (targets: DeleteTarget[]) => targets.length === 1 ? wt("DeleteRow") : formatMessage(wt("DeleteRowsQuestion"), { count: targets.length });
  function confirmRowTargets(targets: Row[]) {
    if (!targets.length || targets.length > 100) return;
    setDeleteConfirm({ targets: targets.map(row => deleteTarget(row, rowTitle(table, row))) });
  }
  async function runDeletion(targets: DeleteTarget[], recovery?: "retry" | "check") {
    setValidation("");
    if (recovery !== "check" && guardRange(targets.flatMap(({ row }) => table.fields.map(field => ({ rowID: row, field }))), true)) return;
    if (!recovery) dispatch({ type: "cancel" });
    try {
      const result = recovery ? await writes.recoverDeletion(recovery === "check") : await writes.deleteRows(targets);
      if (result === "committed") {
        setSessionRows(current => current.filter(row => !targets.some(target => target.row === row.rowID)));
        if (activePeekID && targets.some(target => target.row === activePeekID)) closePeek();
        else dispatch({ type: "cancel" });
        await skeleton.refetch();
      }
      return result;
    } catch (error) {
      setValidation({ error });
    }
  }
  async function submitDeletion(confirmation: NonNullable<typeof deleteConfirm>) {
    const targets = confirmation.notice ? confirmation.targets.map(target => ({ ...target, checkedETag: target.etag })) : confirmation.targets;
    setDeleteConfirm({ ...confirmation, targets, busy: true });
    const result = await runDeletion(targets, confirmation.retry ? "retry" : undefined);
    if (result !== "stale") {
      setDeleteConfirm(undefined);
      return;
    }
    try {
      const reviewed = await readExactMany(table, confirmation.targets.map(target => target.row), table.primary ? [table.primary] : []);
      const refreshedTargets = reviewed.map((row, index) => ({ ...deleteTarget(row, rowTitle(table, row)), checkedETag: confirmation.targets[index].checkedETag }));
      setDeleteConfirm(current => current?.targets === targets ? { targets: refreshedTargets, notice: { key: "ChangedWhileConfirming" } } : current);
      void skeleton.refetch();
    } catch (error) {
      setDeleteConfirm(current => current?.targets === targets ? { ...confirmation, targets, busy: false, blocked: true, notice: { error } } : current);
    }
  }
  function insertBelow(row?: Row, before = false, end?: "edit" | "peek") {
    if (!titleID) return;
    const title = fields.find(field => field.id === titleID)!;
    const item = inserts.startInsert({ table, titleFieldID: titleID, row, before, end, liveEdit: liveEditRef.current });
    if (!item || end === "peek") return;
    if (canEdit(title)) beginEdit("", item.row.values[titleID], { rowID: item.temporaryID, fieldID: titleID });
    else selectCell({ rowID: item.temporaryID, fieldID: titleID });
  }
  function discardInsert(temporaryID: string) {
    const item = inserts.discard(temporaryID);
    if (state.editing?.cell.rowID === temporaryID || state.cell?.rowID === temporaryID) {
      editorClosed.current = true;
      const anchorIndex = item?.anchor ? loadedRows.findIndex(row => row.rowID === item.anchor) : -1;
      const fallback = loadedRows[anchorIndex + 1] ?? loadedRows[anchorIndex - 1] ?? loadedRows[anchorIndex] ?? loadedRows[0];
      if (fallback && titleID) dispatch({ type: "select", cell: { rowID: fallback.rowID, fieldID: titleID } });
      else dispatch({ type: "clear" });
      restoreCellFocus();
    }
  }
  function addAtEnd(peek = false) {
    if (!skeletonReady || tools.busy || !titleID) return;
    insertBelow(skeleton.hasNextPage ? undefined : matchedRows.at(-1), false, peek ? "peek" : "edit");
  }
  const handleRecordCreated = useCallback(async (newRowID: string, _values: Row["values"], addedRefs: WorkspaceRefs) => {
    if (Object.keys(addedRefs).length > 0) {
      setOptimisticRefs(current => mergeWorkspaceRefs(current, addedRefs));
    }
    void cache.invalidateQueries({ queryKey: tableKeys.statsPrefix(table.id) });
    void cache.invalidateQueries({ queryKey: tableKeys.boardPrefix(table.id) });
    void cache.invalidateQueries({ queryKey: tableKeys.timelinePrefix(table.id) });
    void cache.invalidateQueries({ queryKey: tableKeys.calendarPrefix(table.id) });
    void cache.invalidateQueries({ queryKey: tableKeys.ganttPrefix(table.id) });
    void cache.invalidateQueries({
      queryKey: tableKeys.all(table.id),
      predicate: query => Boolean(matchTableValuesQuery(query.queryKey)),
    });
    if (layout === "table") {
      const refetched = await skeleton.refetch();
      const items = refetched.data?.pages.flatMap(page => page.items) ?? [];
      const idx = items.findIndex(item => item.rowID === newRowID);
      if (idx >= 0) {
        if (!view.view.sort.length && scrollRef.current) {
          virtualizer.scrollToIndex(idx, { align: "end", behavior: IS_JSDOM ? "auto" : "smooth" });
        }
        if (titleID) {
          dispatch({ type: "select", cell: { rowID: newRowID, fieldID: titleID } });
        }
      } else if (view.view.filter || searchQuery) {
        toast.info(wt("RecordAddedHiddenByFilter"), {
          action: {
            label: wt("ViewRecord"),
            onClick: () => showPeek(newRowID),
          },
        });
      }
    } else {
      void cache.invalidateQueries({
        queryKey: tableKeys.all(table.id),
        predicate: query => Boolean(matchTableSkeletonQuery(query.queryKey)),
      });
    }
  }, [cache, layout, searchQuery, skeleton, table.id, titleID, view.view.filter, view.view.sort.length, virtualizer]);
  function handleKey(event: KeyboardEvent<HTMLElement>, proxy = false, options?: { prose?: boolean; autoSaveOnEscape?: boolean }) {
    if (state.editing && !(state.editing.selected && selectedField && optionKind(selectedField))) {
      event.stopPropagation();
      const isIME = event.nativeEvent.isComposing || event.keyCode === 229 || composing.current;
      if (options?.prose) {
        if (event.key === "Escape") {
          event.preventDefault();
          if (dirty) void commit(undefined, true);
          else cancelEdit();
          return;
        }
        if (event.key === "Enter" && !isIME && (event.metaKey || event.ctrlKey)) {
          event.preventDefault();
          void commit(undefined, true);
          return;
        }
        if (event.key === "Tab") {
          event.preventDefault();
          void commit(event.shiftKey ? "left" : "right");
        }
        return;
      }
      if (event.key === "Escape") {
        event.preventDefault();
        if (options?.autoSaveOnEscape && dirty) void commit(undefined, true);
        else cancelEdit();
        return;
      }
      if (event.key === "Enter" && !event.shiftKey && !isIME) { event.preventDefault(); void commit(event.metaKey || event.ctrlKey ? undefined : "down"); }
      if (event.key === "F2") { event.preventDefault(); void commit("down"); }
      if (event.key === "Tab") { event.preventDefault(); void commit(event.shiftKey ? "left" : "right"); }
      return;
    }
    const shortcut = event.metaKey || event.ctrlKey;
    const key = event.key.toLowerCase();
    if (shortcut && !event.altKey && !event.shiftKey && key === "f") {
      event.preventDefault();
      openTableSearch();
      return;
    }
    if (shortcut && !event.altKey && !event.shiftKey && key === "a" && rowIDs.length > 0 && fieldIDs.length > 0) {
      event.preventDefault();
      dispatch({ type: "all", rows: rowIDs, fields: fieldIDs });
      focusProxy();
      return;
    }
    if (shortcut && !event.altKey && !event.shiftKey && key === "z" && !preview && !readOnly(table.path)) {
      event.preventDefault();
      void runHistoryStep("undo");
      return;
    }
    if (((shortcut && !event.altKey && event.shiftKey && key === "z") || (event.ctrlKey && !event.metaKey && !event.altKey && !event.shiftKey && key === "y")) && !preview && !readOnly(table.path)) {
      event.preventDefault();
      void runHistoryStep("redo");
      return;
    }
    if (!state.cell) {
      if (!rows.length && event.key === "Enter" && event.shiftKey && !readOnly(table.path)) {
        event.preventDefault();
        insertBelow();
        return;
      }
      if (rowIDs[0] && fieldIDs[0] && ["ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight", "Tab"].includes(event.key)) {
        event.preventDefault();
        dispatch({ type: "select", cell: { rowID: rowIDs[0], fieldID: fieldIDs[0] } });
      }
      return;
    }
    const base = rows.find(item => item.rowID === state.cell!.rowID);
    const row = base && (hydrated.get(base.rowID) ?? base);
    const field = fields.find(item => item.id === state.cell!.fieldID);
    if (shortcut && key === "d") {
      event.preventDefault();
      void fillDown();
    } else if (shortcut && (key === "c" || key === "x")) {
      event.preventDefault();
      void actOnSelection(key === "c" ? "copy" : "cut");
    } else if (event.key === "Home" || event.key === "End" || event.key === "PageUp" || event.key === "PageDown") {
      event.preventDefault();
      const rowIndex = rows.findIndex(item => item.rowID === state.cell!.rowID);
      const fieldIndex = fields.findIndex(item => item.id === state.cell!.fieldID);
      const page = Math.max(1, Math.floor((scrollRef.current?.clientHeight ?? currentRowHeight) / currentRowHeight) - 1);
      const destination = event.key === "Home" ? 0 : fields.length - 1;
      if (event.key === "PageUp" || event.key === "PageDown") move(event.key === "PageUp" ? -page : page, 0);
      else move(event.metaKey || event.ctrlKey ? (event.key === "Home" ? -rowIndex : rows.length - rowIndex - 1) : 0, destination - fieldIndex);
    } else if (event.key === "ArrowDown" || event.key === "ArrowUp" || event.key === "ArrowLeft" || event.key === "ArrowRight" || event.key === "Tab") {
      event.preventDefault();
      const edge = event.key !== "Tab" && shortcut;
      const rowIndex = rows.findIndex(item => item.rowID === state.cell!.rowID);
      const fieldIndex = fields.findIndex(item => item.id === state.cell!.fieldID);
      const forward = event.key === "ArrowRight" || (event.key === "Tab" && !event.shiftKey);
      const backward = event.key === "ArrowLeft" || (event.key === "Tab" && event.shiftKey);
      move(event.key === "ArrowDown" ? edge ? rows.length - rowIndex - 1 : 1 : event.key === "ArrowUp" ? edge ? -rowIndex : -1 : 0,
        forward ? edge ? fields.length - fieldIndex - 1 : 1 : backward ? edge ? -fieldIndex : -1 : 0, event.key === "Tab", event.key !== "Tab" && event.shiftKey);
    } else if (event.key === "Escape") {
      event.preventDefault();
      if (activePeekID && !initialRow && !deletion?.targets.some(target => target.row === activePeekID)) closePeek();
      else dispatch({ type: "clear" });
    }
    else if (event.key === "F10" && event.shiftKey && row) {
      event.preventDefault();
      const viewport = scrollRef.current;
      const anchor = viewport?.querySelector('[role="gridcell"][aria-selected="true"]') ?? viewport?.querySelector('[role="gridcell"][aria-description]');
      const rect = (anchor ?? viewport)?.getBoundingClientRect();
      if (rect) openMenu(row, rect.left, anchor ? rect.bottom : rect.top);
    }
    else if (event.key === " " && field?.kind === "checkbox" && row) {
      event.preventDefault();
      if (!event.repeat && field.writable && hydrated.has(row.rowID)) toggleCheckbox(row, field);
    }
    else if (event.key === " " && row) { event.preventDefault(); showPeek(row.rowID); }
    else if (event.key === "Enter" && event.shiftKey && row) { event.preventDefault(); void insertBelow(row); }
    else if (event.key === "Enter" || event.key === "F2") { event.preventDefault(); if (row && field) {
      const pending = cellStatus(row.rowID, field.id);
      if (pending && (pending.state === "unknown" || pending.state === "conflict")) { openWriteStatus(state.cell); return; }
      if (!hydrated.has(row.rowID)) return;
      if (optionKind(field)) beginOptionEdit(field, row.values[field.id]);
      else if (field.kind === "attachment") beginEdit("", row.values[field.id], state.cell);
      else if (field.writable && referenceKind(field.kind)) beginReferenceEdit(field, row);
      else if (field.kind === "date" && field.writable) beginDateEdit(field, state.cell, row.values[field.id]);
      else if (event.key === "Enter" && auditKind(field)) beginEdit("", row.values[field.id]);
      else if (canEdit(field)) beginEdit(writes.get(row.rowID, field.id)?.value ?? textValue(row.values[field.id]), row.values[field.id]);
    } }
    else if (shortcut && event.key === "Backspace") {
      if (selectedFullRows.length > 0 && rowControls && !deletion && !selectionChanged) {
        event.preventDefault();
        if (selectedFullRows.length > 100) setValidation({ key: "SelectionLimit" });
        else confirmRowTargets(selectedFullRows);
      }
    }
    else if (!shortcut && (event.key === "Delete" || event.key === "Backspace")) {
      event.preventDefault();
      void actOnSelection("clear");
    }
    else if (proxy && row && hydrated.has(row.rowID) && field && optionKind(field) && [...event.key].length === 1 && !event.metaKey && !event.ctrlKey && !event.altKey) { event.preventDefault(); beginOptionEdit(field, row.values[field.id], event.key); }
    else if (proxy && row && hydrated.has(row.rowID) && field && referenceKind(field.kind) && field.kind !== "file" && field.writable && [...event.key].length === 1 && !event.metaKey && !event.ctrlKey && !event.altKey) { event.preventDefault(); beginReferenceEdit(field, row, event.key); }
    else if (proxy && row && hydrated.has(row.rowID) && field?.kind === "date" && field.writable && [...event.key].length === 1 && !event.metaKey && !event.ctrlKey && !event.altKey) { event.preventDefault(); beginDateEdit(field, state.cell, row.values[field.id], event.key); }
    else if (proxy && row && hydrated.has(row.rowID) && field && canEdit(field) && [...event.key].length === 1 && !event.metaKey && !event.ctrlKey && !event.altKey) { event.preventDefault(); beginEdit(event.key, row.values[field.id]); }
  }
  const handleGlobalTableKey = useEffectEvent((event: globalThis.KeyboardEvent) => {
    if (event.defaultPrevented || preview) return;
    const besideHost = sectionContainer?.closest("[data-table-beside]");
    if (besideHost) {
      if (event.target instanceof Node && !besideHost.contains(event.target)) return;
    } else if (event.target instanceof Element && Boolean(event.target.closest("[data-table-beside]"))) {
      return;
    }
    if (layout !== "table" || initialRow || blockingReadError || activePeekID || state.editing || composing.current) return;
    if (createDrawerOpen || deleteConfirm || pasteConfirm || leave || attachmentPreview || rowPluginDialog || menu || tools.panel) return;
    const shortcut = event.metaKey || event.ctrlKey;
    if (!shortcut || event.altKey) return;
    const key = event.key.toLowerCase();
    const inSearchInput = searchRef.current !== null && event.target === searchRef.current;
    if (key === "f" && !event.shiftKey) {
      if (!inSearchInput && (hasOpenModalOverlay() || isEditableNonProxyTarget(event.target, proxyRef.current))) return;
      event.preventDefault();
      openTableSearch();
      return;
    }
    if (hasOpenModalOverlay() || isEditableNonProxyTarget(event.target, proxyRef.current)) return;
    if (key === "a" && !event.shiftKey) {
      if (rowIDs.length > 0 && fieldIDs.length > 0) {
        event.preventDefault();
        dispatch({ type: "all", rows: rowIDs, fields: fieldIDs });
        focusProxy();
      }
      return;
    }
    if (readOnly(table.path)) return;
    if (key === "z" && !event.shiftKey) {
      event.preventDefault();
      void runHistoryStep("undo");
      return;
    }
    if ((key === "z" && event.shiftKey) || (event.ctrlKey && !event.metaKey && !event.shiftKey && key === "y")) {
      event.preventDefault();
      void runHistoryStep("redo");
    }
  });
  useEffect(() => {
    if (preview) return;
    window.addEventListener("keydown", handleGlobalTableKey);
    return () => window.removeEventListener("keydown", handleGlobalTableKey);
  }, [preview]);
  useEffect(() => {
    const proxy = proxyRef.current;
    const onBeforeInput = (event: Event) => {
      if (event.defaultPrevented) return;
      const inputEvent = event as InputEvent;
      if (inputEvent.inputType !== "historyUndo" && inputEvent.inputType !== "historyRedo") return;
      if (liveEditRef.current || activePeekID) return;
      if (isEditableNonProxyTarget(event.target, proxyRef.current) || hasOpenModalOverlay()) return;
      event.preventDefault();
      void runHistoryStepRef.current(inputEvent.inputType === "historyUndo" ? "undo" : "redo");
    };
    proxy?.addEventListener("beforeinput", onBeforeInput);
    sectionContainer?.addEventListener("beforeinput", onBeforeInput);
    return () => {
      proxy?.removeEventListener("beforeinput", onBeforeInput);
      sectionContainer?.removeEventListener("beforeinput", onBeforeInput);
    };
  }, [activePeekID, sectionContainer]);
  const editFirstRow = useEffectEvent(() => { if (focusFirstRow?.()) insertBelow(); });
  const canFocusFirstRow = !!focusFirstRow && !rows.length && !skeleton.isPending && !readError && !!titleID;
  useEffect(() => {
    if (!canFocusFirstRow) return;
    const frame = requestAnimationFrame(() => editFirstRow());
    return () => cancelAnimationFrame(frame);
  }, [canFocusFirstRow]);
  const getPending = writes.get;
  const relationDuplicates = useMemo(() => {
    const relationCaptions = new Map<string, ReferenceCaption[]>();
    for (const field of fields) {
      if (field.kind !== "relation" || !field.config.table) continue;
      const captions = relationCaptions.get(field.config.table) ?? [];
      for (const row of hydrated.values()) {
        const pending = getPending(row.rowID, field.id);
        const ids = referenceIDs(field, pending ? pending.rawValue : row.values[field.id]);
        captions.push(...referenceCaptions(field, ids, refs));
      }
      relationCaptions.set(field.config.table, captions);
    }
    return new Map([...relationCaptions].map(([id, captions]) => {
      const merged = referenceDuplicates(captions.filter(caption => !caption.unavailable));
      for (const pickedID of pickerDuplicates.get(id) ?? []) merged.add(pickedID);
      return [id, merged];
    }));
  }, [fields, hydrated, getPending, pickerDuplicates, refs]);
  function closePeek() {
    editNewPeek.current = undefined;
    setValidation("");
    setWriteFocus(undefined);
    if (initialRow) closeRow?.();
    else {
      const target = state.peek?.origin;
      const index = target ? rowIDs.indexOf(target.rowID) : -1;
      dispatch({ type: "closePeek" });
      if (target && index >= 0) {
        if (scrollRef.current) virtualizer.scrollToIndex(index, { align: "auto" });
      } else if (target) {
        const fieldID = fieldIDs.includes(target.fieldID) ? target.fieldID : (titleID ?? fieldIDs[0]);
        if (rowIDs[0] && fieldID) dispatch({ type: "select", cell: { rowID: rowIDs[0], fieldID } });
        else dispatch({ type: "clear" });
      }
      requestAnimationFrame(focusProxy);
    }
  }
  function movePeek(rowID: string, fieldID?: string) {
    setValidation("");
    setWriteFocus(undefined);
    if (initialRow) { dispatch({ type: "cancel" }); openRow?.(rowID); }
    else {
      dispatch({ type: "peekRow", rowID, ...(fieldID ? { fieldID } : {}) });
      const index = rowIDs.indexOf(rowID);
      if (index >= 0 && scrollRef.current) virtualizer.scrollToIndex(index, { align: "auto" });
    }
  }
  const cellSurface: CellSurfaceHandle = {
    table,
    refs,
    titleID,
    preview,
    locale,
    editing: state.editing,
    activePeekID,
    writeFocus,
    writeFocused,
    hasValidation: !!validation,
    validationText,
    validationID,
    longDraft,
    setLongDraft,
    hasLeave: !!leave,
    hasDeletion: !!writes.deletion,
    inputRef,
    textRef,
    proxyRef,
    relationDuplicates,
    optimisticByRow,
    cellStatus,
    pendingWrite: (rowID, fieldID) => writes.get(rowID, fieldID),
    setNull: (row, field) => void writeCells([{ rowID: row.rowID, field, original: row.values[field.id], value: null, draft: "" }], false),
    dispatch,
    setValidation,
    setWriteFocus,
    handleKey,
    setComposing: value => { composing.current = value; },
    commit,
    cancelEdit,
    focusEditor,
    restoreProxy,
    selectOption,
    createOption,
    chooseReference,
    toggleCheckbox,
    patchOptions,
    openDeleteOption: (fieldID, option) => tools.open("DeleteOption", fieldID, undefined, undefined, option),
    reloadProperties,
    showPeek,
    activatePeekCell: (row, field, trigger) => {
      propertyTrigger.current = trigger;
      const pending = cellStatus(row.rowID, field.id);
      if (pending) { setWriteFocus({ rowID: row.rowID, fieldID: field.id }); return; }
      if (writes.deletion?.targets.some(item => item.row === row.rowID)) return;
      const cell = { rowID: row.rowID, fieldID: field.id };
      const original = row.values[field.id];
      if (field.kind === "attachment") beginEdit("", original, cell, undefined, true);
      else if (referenceKind(field.kind)) beginReferenceEdit(field, row);
      else if (field.kind === "date") beginDateEdit(field, cell, original, undefined, true);
      else if (optionKind(field)) { dispatch({ type: "select", cell }); beginOptionEdit(field, original); }
      else beginEdit(textValue(original), original, cell, undefined, true);
    },
    uploadCellAttachments,
    updateCellAttachments,
    openAttachmentPreview,
    retryInsert: temporaryID => inserts.retry(temporaryID),
    discardInsert,
    checkCellWrite: (rowID, fieldID) => writes.check(rowID, fieldID),
    discardCellWrite: (rowID, fieldID) => writes.discard(rowID, fieldID),
    retryCellWrite: (rowID, fieldID) => writes.retry(rowID, fieldID),
    useCurrentCell: (rowID, fieldID) => writes.useCurrent(rowID, fieldID),
    keepMineCell: (rowID, fieldID) => {
      const result = writes.keepMine(table.definitionETag, rowID, fieldID);
      if (result && "requestID" in result && result.completion) {
        void result.completion.then(outcome => {
          if (outcome && outcome !== "committed") setWriteFocus({ rowID, fieldID, requestID: result.requestID });
        });
      }
    },
  };
  function addPropertyControl(inPeek = false) {
    return state.adding && state.adding !== "relation" ? <Input autoFocus aria-label={wt("PropertyName")} placeholder={tableFieldTerm(state.adding)} onKeyDown={event => {
      event.stopPropagation();
      if (event.key === "Escape") dispatch({ type: "addProperty" });
      if (event.key === "Enter" && !event.nativeEvent.isComposing && state.adding) {
        event.preventDefault();
        createProperty(event.currentTarget.value, state.adding);
      }
    }} /> : <DropdownMenu>
      <DropdownMenuTrigger disabled={tools.busy || !!writes.deletion} aria-label={wt("AddField")} className={inPeek ? "h-8 rounded-control px-1 text-sm text-muted-foreground hover:text-foreground" : "h-full w-full text-muted-foreground hover:text-foreground"}>+{inPeek && ` ${wt("AddField")}`}</DropdownMenuTrigger>
      <DropdownMenuContent align="start"><DropdownMenuLabel>{wt("ChoosePropertyType")}</DropdownMenuLabel><DropdownMenuSeparator />
        {kinds.map(kind => <DropdownMenuItem key={kind} onSelect={() => dispatch({ type: "addProperty", kind })}><FieldIcon kind={kind} />{tableFieldTerm(kind)}</DropdownMenuItem>)}
      </DropdownMenuContent>
    </DropdownMenu>;
  }
  const deletion = writes.deletion;
  const schemaDrafts = Object.entries(writes.pending).filter(([, pending]) => pending.code === "schema_changed");
  const draftRecovery = schemaDrafts.map(([key, pending]) => {
    const [row, field] = key.split("\u0000");
    return <div role="alert" key={key} className="space-y-2 px-3 py-2 text-sm">
      <p>{wt("ChooseAgain")} {pending.code ? translateWorkspaceError(pending.code, pending.error) : pending.error}</p><pre className="whitespace-pre-wrap">{pending.value}</pre>
      <Button size="sm" variant="outline" onClick={() => writes.discard(row, field)}>{wt("Discard")}</Button>
    </div>;
  });
  const deletionNames = (targets: DeleteTarget[]) => <ul className="max-h-48 overflow-auto text-sm">{targets.map(target => {
    const observed = target.checkedETag;
    const values = hydrated.get(target.row);
    const changed = observed !== undefined && (loadedByID.get(target.row)?.etag !== observed || (values && values.etag !== observed) || target.etag !== observed);
    return <li key={target.row}><span>{target.name}</span>{changed && <span className="block text-muted-foreground">{wt("ChangedSinceSelection")}</span>}</li>;
  })}</ul>;
  const rowOperation = <>
    {deletion?.state === "unknown" && <div role="alert" className="space-y-2 px-3 py-2 text-sm">
      <p>{deletionTitle(deletion.targets)} · {wt(deletion.targets.length === 1 ? "DeleteRowUnknown" : "DeleteRowsUnknown")}</p>
      {deletionNames(deletion.targets)}
      {!deletion.quarantined && <Button size="sm" variant="outline" disabled={readFailed} onClick={() => setDeleteConfirm({ targets: deletion.targets, retry: true })}>{wt("Retry")}</Button>}
      <Button size="sm" variant="ghost" onClick={() => void runDeletion(deletion.targets, "check").then(result => { if (result === "stale") setValidation({ key: "ChangedWhileConfirming" }); })}>{wt("CheckReceipt")}</Button>
    </div>}
    {writes.duplicate?.state === "unknown" && <div role="alert" className="flex flex-wrap items-center gap-2 px-3 py-2 text-sm">
      {wt("DuplicateUnknown")}
      <Button size="sm" variant="outline" disabled={!!readError} onClick={() => void recoverDuplicate(false)}>{wt("Retry")}</Button>
      <Button size="sm" variant="ghost" onClick={() => void recoverDuplicate(true)}>{wt("CheckReceipt")}</Button>
    </div>}
  </>;
  const canLoadNeighbors = !!initialRow && initialRowIndex < 0 && skeleton.hasNextPage && !skeleton.isFetching && !readError && !activePendingNeighbor;
  const deletingPeek = !!deletion?.targets.some(target => target.row === activePeekID);
  const activePeekMode: RecordPageMode = initialRow ? "full_page" : (peekModeOverride ?? effectiveRecordPageMode(table.recordPage));
  const peek = activePeekID && <RowPeek
    panelRef={peekRef}
    designerPortalContainer={sectionContainer}
    key={initialRow ? "page" : "peek"}
    table={table}
    view={view}
    surface={cellSurface}
    target={{
      rowID: activePeekID,
      row: peekRow,
      fieldPath: initialRow ? fieldPath : undefined,
      error: !!peekQuery.error,
      retry: () => void peekQuery.refetch(),
    }}
    fullPage={!!initialRow}
    mode={activePeekMode}
    onModeChange={next => setPeekModeOverride(next)}
    navigation={{
      rowIDs: layout === "table" ? loadedRows.map(row => row.rowID) : nonTableRowIDs,
      totalCount: layout === "table" ? (count > 0 ? count : effectiveUnfilteredTotal) : activeStatusCount,
      onClose: () => { if (!deletingPeek) { setPeekModeOverride(undefined); closePeek(); } },
      onFullPage: openRow && (() => { setPeekModeOverride(undefined); dispatch({ type: "closePeek" }); openRow(activePeekID); }),
      navigate: movePeek,
      canLoadNeighbors,
      onLoadNeighbor: direction => { if (initialRow) setPendingNeighbor({ rowID: initialRow, direction }); },
    }}
    actions={{
      deleting: deletingPeek,
      addProperty: !preview && addPropertyControl(true),
      rowOperation: <>{rowOperation}{draftRecovery}{!state.editing && validationText && <p role="alert" className="text-xs text-destructive wrap-anywhere">{validationText}</p>}</>,
      onSaveRecordPage: !preview && !readOnly(table.path)
        ? (next, onCommitted, onFailed) => tools.settings({ recordPage: next }, { onCommitted, onFailed })
        : undefined,
      savingRecordPage: tools.busy,
      deleteRow: !readOnly(table.path) && !deletion && !table.fields.some(field => writes.get(activePeekID, field.id)) ? async (row, name) => {
        if (await runDeletion([deleteTarget(row, name)]) === "stale") {
          await peekQuery.refetch();
          setValidation({ key: "ChangedWhileConfirming" });
        }
      } : undefined,
    }}
  />;
  const handleDrawerCreateOption = useCallback(async (field: FieldInfo, optionName: string): Promise<string | undefined> => {
    const clean = normalizeSchemaName(optionName);
    if (!clean) return undefined;
    try {
      const receipt = await unwrapWorkspace<Receipt>(
        client.PATCH("/api/v1/workspace/tables/{id}/fields/{fid}", {
          ...rawResponse,
          params: { path: { id: table.id, fid: field.id } },
          body: { optionOps: [{ op: "add", name: clean }], ifDefinitionETag: table.definitionETag, requestID: requestID() },
        }),
      );
      if (receipt.status !== "committed") return undefined;
      await reloadProperties();
      const latest = await readTable(table.id);
      const updatedField = latest.fields.find((item) => item.id === field.id);
      return updatedField?.config.options?.find((opt) => opt.name === clean)?.id;
    } catch {
      return undefined;
    }
  }, [reloadProperties, table]);
  const pasteInvalidated = pasteConfirm?.invalidated || pasteConfirm?.layout !== pasteLayout;
  const blockedLeave = dirty || hasPendingCells || hasFailedInserts || hasInFlightInsert || !!deletion || !!writes.duplicate;
  const tabs = (
    <ViewTabs
      table={table}
      view={view}
      definitions={definitions}
      tools={tools}
      selectView={selectView}
      tabsID={tabsID}
      manage={!preview && !readError}
      renameNewView={renameNewView}
      setRenameNewView={setRenameNewView}
      blockedLeave={blockedLeave}
      readOnlyTable={readOnly(table.path)}
      frozenFieldID={viewSession.frozenFieldID}
      onFreezeUpTo={viewSession.freezeUpTo}
      onUnfreezeAll={viewSession.unfreezeAll}
      onPersistPresentation={viewSession.persistViewPresentation}
    />
  );
  const blocker = router ? <RouteGuard guard={routeGuard} blocked={blockedLeave} /> : <ReloadGuard guard={routeGuard} blocked={blockedLeave} />;

  useLayoutEffect(() => {
    const el = scrollRef.current;
    if (!el) return;
    const updateSize = () => {
      const dpr = typeof window !== "undefined" ? Math.max(1, window.devicePixelRatio || 1) : 1;
      const width = el.clientWidth || 960;
      const height = el.clientHeight || 600;
      setViewport(prev =>
        prev.width === width && prev.height === height && prev.dpr === dpr
          ? prev
          : { width, height, dpr },
      );
    };
    updateSize();
    const onResize = () => updateSize();
    window.addEventListener("resize", onResize);
    const observer = typeof ResizeObserver !== "undefined" ? new ResizeObserver(updateSize) : undefined;
    observer?.observe(el);
    return () => {
      window.removeEventListener("resize", onResize);
      observer?.disconnect();
    };
  }, [layout, blockingReadError, rowControls, activePeekID, tools.panel?.mode]);

  const activeCoord = useMemo<CanvasCellCoord | null>(() => {
    if (!visibleCell) return null;
    const rowIndex = rows.findIndex(item => item.rowID === visibleCell.rowID);
    const colIndex = fields.findIndex(item => item.id === visibleCell.fieldID);
    return rowIndex >= 0 && colIndex >= 0 ? { rowIndex, colIndex } : null;
  }, [fields, rows, visibleCell]);

  const activeSelectionRange = useMemo<CanvasSelectionRect | null>(() => {
    if (bounds) return bounds;
    if (!activeCoord) return null;
    return { top: activeCoord.rowIndex, bottom: activeCoord.rowIndex, left: activeCoord.colIndex, right: activeCoord.colIndex };
  }, [activeCoord, bounds]);

  const selectionStats = useMemo(
    () => (layout === "table" ? computeSelectionStats(activeSelectionRange, rows, hydrated, fields) : undefined),
    [activeSelectionRange, fields, hydrated, layout, rows],
  );

  const [activeMatchState, setActiveMatchState] = useState<{ query: string; revision: number; index: number }>({
    query: "",
    revision: 0,
    index: 0,
  });

  const searchMatches = useMemo(
    () => (layout === "table" && searchQuery && !searchUnmatchable ? collectSearchMatches(rows, hydrated, fields, searchQuery, cellStatus) : []),
    [cellStatus, fields, hydrated, layout, rows, searchQuery, searchUnmatchable],
  );
  const searchSettled = search.trim() === searchQuery && (searchUnmatchable || (!reading && !skeleton.isFetching));
  const showSearchMatchCount = searchMatches.length > 0 || (searchSettled && rows.length === 0);
  const searchMatchKeys = useMemo(
    () => (searchMatches.length > 0 ? new Set(searchMatches.map(match => `${match.rowIndex}:${match.colIndex}`)) : undefined),
    [searchMatches],
  );
  const rawActiveMatchIndex =
    activeMatchState.query === searchQuery && activeMatchState.revision === searchQueryRevision
      ? activeMatchState.index
      : 0;
  const safeActiveMatchIndex = searchMatches.length > 0 ? ((rawActiveMatchIndex % searchMatches.length) + searchMatches.length) % searchMatches.length : -1;
  const activeSearchMatch = safeActiveMatchIndex >= 0 ? searchMatches[safeActiveMatchIndex] : null;
  const activeSearchMatchCoord = useMemo<CanvasCellCoord | null>(
    () => (activeSearchMatch ? { rowIndex: activeSearchMatch.rowIndex, colIndex: activeSearchMatch.colIndex } : null),
    [activeSearchMatch],
  );
  const activeSearchMatchKey = activeSearchMatch ? `${activeSearchMatch.rowIndex}:${activeSearchMatch.colIndex}` : undefined;

  const performCanvasPaint = useCallback(
    (forceFull = false) => {
      if (IS_JSDOM || layout !== "table" || blockingReadError) return;
      const front = frontCanvasRef.current;
      if (!front) return;
      if (!backCanvasRef.current && typeof document !== "undefined") {
        backCanvasRef.current = document.createElement("canvas");
      }
      const back = backCanvasRef.current;
      if (!back) return;

      const dpr = viewport.dpr;
      const alignedScrollLeft = Math.round(scrollPosRef.current.left * dpr) / dpr;
      const alignedScrollTop = Math.round(scrollPosRef.current.top * dpr) / dpr;

      const prevSnap = lastCanvasBackSnapshotRef.current;
      const nextSnap = {
        width: viewport.width,
        height: viewport.height,
        dpr,
        scrollLeft: alignedScrollLeft,
        scrollTop: alignedScrollTop,
        rows,
        hydrated,
        refs,
        pending: writes.pending,
        optimisticByRow,
        canvasColumns,
        titleID,
        primaryIsNull: table.primary == null,
        hoveredRow,
        frozenCount: viewSession.frozenCount,
        density: viewSession.density,
        uiRev: viewSession.uiRev,
        widths,
        locale,
        palette: paletteRef.current,
        searchQuery,
        searchMatchKeys,
      };
      const sameBackInputs =
        prevSnap !== null &&
        prevSnap.width === nextSnap.width &&
        prevSnap.height === nextSnap.height &&
        prevSnap.dpr === nextSnap.dpr &&
        prevSnap.scrollLeft === nextSnap.scrollLeft &&
        prevSnap.scrollTop === nextSnap.scrollTop &&
        prevSnap.rows === nextSnap.rows &&
        prevSnap.hydrated === nextSnap.hydrated &&
        prevSnap.refs === nextSnap.refs &&
        prevSnap.pending === nextSnap.pending &&
        prevSnap.optimisticByRow === nextSnap.optimisticByRow &&
        prevSnap.canvasColumns === nextSnap.canvasColumns &&
        prevSnap.titleID === nextSnap.titleID &&
        prevSnap.primaryIsNull === nextSnap.primaryIsNull &&
        prevSnap.hoveredRow === nextSnap.hoveredRow &&
        prevSnap.frozenCount === nextSnap.frozenCount &&
        prevSnap.density === nextSnap.density &&
        prevSnap.uiRev === nextSnap.uiRev &&
        prevSnap.widths === nextSnap.widths &&
        prevSnap.locale === nextSnap.locale &&
        prevSnap.palette === nextSnap.palette &&
        prevSnap.searchQuery === nextSnap.searchQuery &&
        prevSnap.searchMatchKeys === nextSnap.searchMatchKeys;
      const prevFront = lastCanvasFrontSnapshotRef.current;
      const sameFrontInputs =
        prevFront !== null &&
        prevFront.active === activeCoord &&
        prevFront.selectionRange === activeSelectionRange &&
        prevFront.fillPreview === fillPreview &&
        prevFront.dropTarget === dropTarget &&
        prevFront.activeSearchMatch === activeSearchMatchCoord;
      if (!forceFull && !bitmapDirtyRef.current && sameBackInputs && sameFrontInputs) {
        return;
      }
      const selectionOnly = !forceFull && !bitmapDirtyRef.current && sameBackInputs;
      lastCanvasBackSnapshotRef.current = nextSnap;
      lastCanvasFrontSnapshotRef.current = {
        active: activeCoord,
        selectionRange: activeSelectionRange,
        fillPreview,
        dropTarget,
        activeSearchMatch: activeSearchMatchCoord,
      };
      bitmapDirtyRef.current = false;

      renderCanvasGrid({
        frontCanvas: front,
        backCanvas: back,
        width: viewport.width,
        height: viewport.height,
        dpr,
        scrollLeft: alignedScrollLeft,
        scrollTop: alignedScrollTop,
        coordManager,
        columns: canvasColumns,
        visual: {
          active: activeCoord,
          selectionRange: activeSelectionRange,
          hoveredRow,
          fillPreview,
          dropTarget,
          getRowData: (rowIndex) => {
            const base = rows[rowIndex];
            if (!base) return undefined;
            const values = hydrated.get(base.rowID);
            const visible = values ?? base;
            return {
              row: visible,
              hydrated: !!values,
            };
          },
          getPending: (rowID, fieldID) => cellStatus(rowID, fieldID),
          refs,
          locale,
          titleID,
          primaryIsNull: table.primary == null,
          searchQuery: searchQuery || undefined,
          searchMatchKeys,
          activeSearchMatch: activeSearchMatchCoord,
        },
        palette: paletteRef.current,
        bitmapLru,
        selectionOnly,
      });
    },
    [
      activeCoord,
      activeSearchMatchCoord,
      activeSelectionRange,
      bitmapLru,
      blockingReadError,
      canvasColumns,
      cellStatus,
      coordManager,
      dropTarget,
      fillPreview,
      hoveredRow,
      hydrated,
      layout,
      locale,
      optimisticByRow,
      refs,
      rows,
      searchMatchKeys,
      searchQuery,
      table.primary,
      titleID,
      viewSession.density,
      viewSession.frozenCount,
      viewSession.uiRev,
      viewport.dpr,
      viewport.height,
      viewport.width,
      widths,
      writes.pending,
    ],
  );

  const performCanvasPaintRef = useRef<(forceFull?: boolean) => void>(() => {});
  performCanvasPaintRef.current = performCanvasPaint;

  const syncFillHandleDom = useCallback(() => {
    const handleEl = fillHandleRef.current;
    if (!handleEl || !activeSelectionRange) return;
    const isFrozen = activeSelectionRange.right < viewSession.frozenCount;
    if (!isFrozen) return;
    const left = coordManager.getColStickyLeft(activeSelectionRange.right) + coordManager.getColWidth(activeSelectionRange.right) - 5 + scrollPosRef.current.left;
    handleEl.style.left = `${left}px`;
  }, [activeSelectionRange, coordManager, viewSession.frozenCount]);
  const syncFillHandleDomRef = useRef(syncFillHandleDom);
  syncFillHandleDomRef.current = syncFillHandleDom;

  const scheduleCanvasPaint = useCallback(() => {
    if (IS_JSDOM) return;
    if (paintRafRef.current !== null) return;
    paintRafRef.current = requestAnimationFrame(() => {
      paintRafRef.current = null;
      performCanvasPaintRef.current(false);
      syncFillHandleDomRef.current();
    });
  }, []);

  const scrollCellIntoView = useCallback((rowIndex: number, colIndex: number) => {
    const el = scrollRef.current;
    if (!el) return;
    const effClientW = el.clientWidth || viewport.width;
    const effClientH = el.clientHeight || viewport.height;
    const effScrollW = el.scrollWidth > 0 ? el.scrollWidth : coordManager.getTotalWidth() + addWidth;
    const effScrollH = el.scrollHeight > 0 ? el.scrollHeight : coordManager.getTotalHeight() + 34;

    const target = computeScrollTargetForCell({
      colIndex,
      frozenCount: viewSession.frozenCount,
      colLeft: coordManager.getColLeft(colIndex),
      colWidth: coordManager.getColWidth(colIndex),
      frozenRight: coordManager.getFrozenViewportRight(),
      rowTop: coordManager.getRowTop(rowIndex),
      rowHeight: currentRowHeight,
      headerHeight: HEADER_HEIGHT,
      currentScrollLeft: el.scrollLeft,
      currentScrollTop: el.scrollTop,
      viewportWidth: effClientW,
      viewportHeight: effClientH,
      maxScrollLeft: Math.max(0, effScrollW - effClientW),
      maxScrollTop: Math.max(0, effScrollH - effClientH),
    });

    el.scrollLeft = target.left;
    el.scrollTop = target.top;
    scrollPosRef.current = { left: target.left, top: target.top };
    setScrolledLeft(current => (current === (target.left > 0) ? current : target.left > 0));
    if (fieldsLengthRef.current > WIDE_TABLE_COL_THRESHOLD) {
      setScrollPos(current => (current.left === target.left && current.top === target.top ? current : { left: target.left, top: target.top }));
    }
    performCanvasPaintRef.current(false);
    syncFillHandleDomRef.current();
  }, [addWidth, coordManager, currentRowHeight, viewSession.frozenCount, viewport.height, viewport.width]);

  const lastAutoScrolledRevisionRef = useRef(-1);
  useEffect(() => {
    if (!searchQuery) {
      lastAutoScrolledRevisionRef.current = -1;
      return;
    }
    if (activeSearchMatch && lastAutoScrolledRevisionRef.current !== searchQueryRevision) {
      lastAutoScrolledRevisionRef.current = searchQueryRevision;
      scrollCellIntoView(activeSearchMatch.rowIndex, activeSearchMatch.colIndex);
    }
  }, [activeSearchMatch, scrollCellIntoView, searchQuery, searchQueryRevision]);

  const stepSearchMatch = useCallback((delta: 1 | -1) => {
    if (searchMatches.length === 0) return;
    const nextIndex = ((safeActiveMatchIndex + delta) % searchMatches.length + searchMatches.length) % searchMatches.length;
    setActiveMatchState({ query: searchQuery, revision: searchQueryRevision, index: nextIndex });
    const match = searchMatches[nextIndex];
    if (match) {
      scrollCellIntoView(match.rowIndex, match.colIndex);
    }
  }, [safeActiveMatchIndex, scrollCellIntoView, searchMatches, searchQuery, searchQueryRevision]);

  useEffect(() => {
    paletteRef.current = readCanvasPalette(scrollRef.current);
    performCanvasPaintRef.current(true);
    if (typeof MutationObserver === "undefined" || typeof document === "undefined") return;
    const observer = new MutationObserver(() => {
      paletteRef.current = readCanvasPalette(scrollRef.current);
      performCanvasPaintRef.current(true);
    });
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["class", "style", "data-theme"] });
    return () => observer.disconnect();
  }, [layout]);

  useEffect(() => {
    const unsubscribe = bitmapLru.subscribe(() => {
      bitmapDirtyRef.current = true;
      scheduleCanvasPaint();
    });
    return () => {
      unsubscribe();
      if (paintRafRef.current !== null) {
        cancelAnimationFrame(paintRafRef.current);
        paintRafRef.current = null;
      }
      if (scrollSettleTimerRef.current !== null) {
        window.clearTimeout(scrollSettleTimerRef.current);
        scrollSettleTimerRef.current = null;
      }
      bitmapLru.dispose();
    };
  }, [bitmapLru, scheduleCanvasPaint]);

  useLayoutEffect(() => {
    performCanvasPaint();
    syncFillHandleDom();
  }, [performCanvasPaint, syncFillHandleDom]);

  const handleGridScroll = useCallback(() => {
    const el = scrollRef.current;
    if (!el) return;
    const maxLeft = Math.max(0, el.scrollWidth - el.clientWidth);
    const maxTop = Math.max(0, el.scrollHeight - el.clientHeight);
    const left = Math.max(0, Math.min(maxLeft, Number.isFinite(el.scrollLeft) ? el.scrollLeft : 0));
    const top = Math.max(0, Math.min(maxTop, Number.isFinite(el.scrollTop) ? el.scrollTop : 0));
    scrollPosRef.current = { left, top };
    isScrollingRef.current = true;
    const isScrolledLeft = left > 0;
    setScrolledLeft(current => (current === isScrolledLeft ? current : isScrolledLeft));
    performCanvasPaintRef.current(false);
    syncFillHandleDomRef.current();
    if (scrollSettleTimerRef.current !== null) {
      window.clearTimeout(scrollSettleTimerRef.current);
    }
    scrollSettleTimerRef.current = window.setTimeout(() => {
      scrollSettleTimerRef.current = null;
      isScrollingRef.current = false;
      if (fieldsLengthRef.current > WIDE_TABLE_COL_THRESHOLD) {
        setScrollPos(current =>
          current.left === scrollPosRef.current.left && current.top === scrollPosRef.current.top
            ? current
            : { ...scrollPosRef.current },
        );
      }
    }, 100);
  }, []);

  const resizingGuideLeft = useMemo(() => {
    if (!resizingFieldID) return null;
    const colIndex = fields.findIndex(field => field.id === resizingFieldID);
    if (colIndex < 0) return null;
    const rect = coordManager.getHeaderRect(colIndex, scrollPosRef.current.left);
    return rect.x + rect.width;
  }, [coordManager, fields, resizingFieldID]);

  const activeCellLocalRect = useMemo(() => {
    if (!activeCoord) return null;
    return coordManager.getCellRect(activeCoord.rowIndex, activeCoord.colIndex, scrollPos.left, scrollPos.top);
  }, [activeCoord, coordManager, scrollPos.left, scrollPos.top]);

  const fillHandlePos = useMemo(() => {
    if (!activeSelectionRange || state.editing || preview || readOnly(table.path)) return null;
    const isFrozen = activeSelectionRange.right < viewSession.frozenCount;
    const colLeft = isFrozen
      ? coordManager.getColStickyLeft(activeSelectionRange.right) + scrollPos.left
      : coordManager.getColLeft(activeSelectionRange.right);
    const colWidth = coordManager.getColWidth(activeSelectionRange.right);
    const rowTop = coordManager.getRowTop(activeSelectionRange.bottom);
    return {
      left: colLeft + colWidth - 5,
      top: rowTop + coordManager.getRowHeight() - 5,
    };
  }, [activeSelectionRange, coordManager, preview, scrollPos.left, state.editing, table.path, viewSession.frozenCount]);

  const activePreviewFiles = useMemo(
    () => attachmentPreview?.items.map(attachmentToFileItem) ?? [],
    [attachmentPreview],
  );
  const currentPreviewFile = attachmentPreview ? activePreviewFiles[attachmentPreview.index] : undefined;

  const handleInlineConfirmStateChange = useCallback((active: boolean) => {
    fieldPanelHasConfirmRef.current = active;
  }, []);
  const handleColumnHeaderClick = useCallback((field: FieldInfo, anchor: HTMLElement) => {
    if (tools.panel?.mode === "FieldSettings") {
      if (field.id === tools.panel.id) return;
      if (fieldPanelHasConfirmRef.current) {
        setPendingFieldSwitch({ id: field.id, name: field.name, anchor });
        return;
      }
      setPendingFieldSwitch(undefined);
      tools.open("FieldSettings", field.id, anchor);
      return;
    }
    tools.open("Field", field.id, anchor);
  }, [tools]);

  if (blockingReadError) return <section aria-label={table.name} className="flex min-w-0 flex-col">
    {blocker}
    {tabs}
    <div id={`${tabsID}-panel`} role="tabpanel" aria-labelledby={`${tabsID}-${view.view.id}`}>
      <ReadFailure error={blockingReadError} retry={() => void retryAdmission()} busy={reading} />
      {activePeekID && rejectedPeekID && <Button size="sm" variant="outline" onClick={closePeek}>{wt("Close")}</Button>}
      {validationText && <p role="alert">{validationText}</p>}
      {draftRecovery}
      {rowOperation}
    </div>
  </section>;

  const proxyLeft = activeCellLocalRect
    ? Math.max(gutterWidth, Math.min(Math.max(gutterWidth, viewport.width - 40), activeCellLocalRect.x))
    : gutterWidth;
  const proxyTop = activeCellLocalRect
    ? Math.max(HEADER_HEIGHT, Math.min(Math.max(HEADER_HEIGHT, viewport.height - currentRowHeight), activeCellLocalRect.y))
    : HEADER_HEIGHT;
  const proxyWidth = activeCellLocalRect ? Math.max(80, activeCellLocalRect.width) : 120;
  const proxyHeight = activeCellLocalRect ? Math.max(32, activeCellLocalRect.height) : currentRowHeight;

  const sidePanelField = !preview && tools.panel?.mode === "FieldSettings"
    ? table.fields.find((item) => item.id === tools.panel?.id)
    : undefined;
  const settingsTotalCount = effectiveUnfilteredTotal ?? (!hasActiveFilter ? (layout === "table" ? count : activeStatusCount) : undefined);
  const inlineValidation = !activePeekID && !!state.editing && !!selectedField && canEdit(selectedField) && !(selectedField.kind === "text" && (longDraft || /[\r\n]/.test(state.editing.value))) && !!validationText;
  return <RefsProvider refs={refs}><section ref={setSectionContainer} data-table-grid="" className={`@container/row-peek relative flex min-h-0 min-w-0 flex-1 [--peek-width:min(600px,calc(100cqw-48px))] @min-[1080px]/row-peek:[--peek-width:min(600px,50cqw)] ${preview ? `${fullHeight ? "" : "max-h-72 "}flex-col` : ""}`} aria-label={table.name}>
    {blocker}
    {!initialRow && <div className={`flex min-h-0 min-w-0 flex-1 flex-col ${activePeekID && activePeekMode === "side_peek" ? "@min-[1080px]/row-peek:mr-(--peek-width)" : ""}`} onBlur={event => {
      if (!leave && selectedField && canEdit(selectedField) && event.target === draftInput() && event.relatedTarget && !event.currentTarget.contains(event.relatedTarget)) void commit(undefined, false);
    }}>
      {readError && !blockingReadError && <ReadFailure error={readError} retry={() => void retryAdmission()} busy={reading} />}
      {propertiesChanged && <div role="status" className="flex shrink-0 items-center justify-between gap-3 border-b bg-warning-soft px-3 py-2 text-sm">
        <span>{wt("PropertiesChangedElsewhere")}</span>
        <Button size="sm" variant="outline" onClick={() => void reloadProperties()}>{wt("Refresh")}</Button>
      </div>}
      {!initialRow && fieldPath && <div aria-current="location" className="shrink-0 border-l-2 border-primary pl-2">
        {fieldHit ? <><strong>{fieldHit.name}</strong> · {tableFieldTerm(fieldHit.kind)}{fieldHit.description && <p>{fieldHit.description}</p>}</> : fieldPath === "name" ? <strong>{table.name}</strong> : <p role="alert">{wt("MissingField")}</p>}
      </div>}
      <div
        data-table-topbar=""
        className="@container/table-bar flex h-11 min-w-0 shrink-0 items-center gap-2 overflow-hidden border-b border-border-subtle bg-background px-3"
      >
        {tabs}
        <div data-view-toolbar="" className="flex min-w-0 shrink items-center gap-1 overflow-hidden">
          <div ref={setViewToolbarRightSlot} className="flex shrink-0 items-center gap-1 empty:hidden" />
          {preview && (
            <Button variant="outline" size="sm" className="h-7 text-xs" onClick={() => void retryRead()}>
              {wt("Refresh")}
            </Button>
          )}
          {!preview && (
            <FilterToolbar
              table={table}
              view={view}
              tools={tools}
              request={filterRequest}
              onRequestHandled={() => setFilterRequest(undefined)}
              totalCount={activeStatusCount}
              unfilteredTotal={effectiveUnfilteredTotal}
            />
          )}
          {!preview && <SortPopover table={table} view={view} tools={tools} />}
          {!preview && (
            <FieldConfigPopover
              table={table}
              view={view}
              tools={tools}
              onAddField={!readOnly(table.path) ? () => tools.open("TableSettings", "fields") : undefined}
              onEditField={!readOnly(table.path) ? (fieldID) => tools.open("TableSettings", `fields:${fieldID}`) : undefined}
            />
          )}
          {!preview && layout === "table" && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  variant="ghost"
                  size="sm"
                  className="h-7 gap-1.5 px-2 text-xs font-medium text-muted-foreground hover:text-foreground"
                  aria-label={wt("RowHeight")}
                  title={wt("RowHeight")}
                >
                  <Rows3 className="size-3.5 shrink-0" aria-hidden />
                  <span className="@max-[1120px]/table-bar:hidden">{wt("RowHeight")}</span>
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-[288px] p-2">
                <DropdownMenuLabel className="px-1 pt-0 pb-1.5 text-xs font-medium text-muted-foreground">
                  {wt("RowHeight")}
                </DropdownMenuLabel>
                <div data-row-height-tiles="" className="grid grid-cols-4 gap-1.5">
                  {DENSITY_OPTIONS.map(option => {
                    const selected = viewSession.density === option.value;
                    return (
                      <DropdownMenuItem
                        key={option.value}
                        data-density-tile={option.value}
                        data-selected={selected ? "true" : undefined}
                        onSelect={() => viewSession.setDensity(option.value)}
                        className={`flex flex-col items-center justify-center gap-1.5 rounded-control px-1 py-2 text-center text-xs ${
                          selected
                            ? "bg-primary-soft font-medium text-foreground ring-1 ring-primary/35"
                            : "text-muted-foreground hover:text-foreground"
                        }`}
                      >
                        <RowHeightThumbnail density={option.value} />
                        <span className="truncate">{wt(option.labelKey)}</span>
                      </DropdownMenuItem>
                    );
                  })}
                </div>
              </DropdownMenuContent>
            </DropdownMenu>
          )}
          {!preview && (
            <Button
              variant="ghost"
              size="icon-sm"
              className="size-7 text-muted-foreground hover:text-foreground"
              aria-label={wt("TableSettings")}
              title={wt("TableSettings")}
              onClick={() => tools.open("TableSettings")}
            >
              <Settings className="size-3.5" aria-hidden />
            </Button>
          )}
          {searchOpen ? (
            <div
              className="flex h-7 items-center gap-0.5 rounded-control border border-input bg-background pl-2 pr-1 focus-within:ring-2 focus-within:ring-ring/40"
              onBlur={event => {
                if (!event.currentTarget.contains(event.relatedTarget as Node | null) && search.trim() === "") {
                  setSearchOpen(false);
                }
              }}
            >
              <Search aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
              <input
                ref={searchRef}
                type="text"
                aria-label={wt("SearchTable")}
                placeholder={wt("SearchTable")}
                value={search}
                onChange={event => setSearch(event.target.value)}
                onKeyDown={event => {
                  if (event.nativeEvent.isComposing) return;
                  if (event.key === "Escape") {
                    setSearch("");
                    setSearchQuery("");
                    setSearchOpen(false);
                  } else if (event.key === "Enter" && layout === "table" && search.trim()) {
                    event.preventDefault();
                    stepSearchMatch(event.shiftKey ? -1 : 1);
                  }
                }}
                className={`h-full min-w-0 bg-transparent px-1 text-xs text-foreground outline-none placeholder:text-muted-foreground ${search ? "w-28" : "w-36"}`}
              />
              {search.trim().length > 0 && layout === "table" && (
                <>
                  <span
                    data-testid={showSearchMatchCount ? "search-match-count" : undefined}
                    aria-live="polite"
                    className={showSearchMatchCount ? "shrink-0 px-1 text-[11px] tabular-nums text-muted-foreground" : "sr-only"}
                  >
                    {showSearchMatchCount
                      ? (searchMatches.length > 0 ? `${safeActiveMatchIndex + 1} / ${searchMatches.length}` : "0 / 0")
                      : ""}
                  </span>
                  <button
                    type="button"
                    aria-label={wt("PreviousMatch")}
                    title={wt("PreviousMatch")}
                    disabled={searchMatches.length === 0}
                    onMouseDown={event => event.preventDefault()}
                    onClick={() => stepSearchMatch(-1)}
                    className="inline-flex size-4 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-hover hover:text-foreground disabled:opacity-35"
                  >
                    <ChevronUp className="size-3" aria-hidden />
                  </button>
                  <button
                    type="button"
                    aria-label={wt("NextMatch")}
                    title={wt("NextMatch")}
                    disabled={searchMatches.length === 0}
                    onMouseDown={event => event.preventDefault()}
                    onClick={() => stepSearchMatch(1)}
                    className="inline-flex size-4 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-hover hover:text-foreground disabled:opacity-35"
                  >
                    <ChevronDown className="size-3" aria-hidden />
                  </button>
                </>
              )}
              {search && (
                <button
                  type="button"
                  aria-label={shellText("ClearSearch")}
                  onMouseDown={event => event.preventDefault()}
                  onClick={() => {
                    setSearch("");
                    setSearchQuery("");
                    setSearchOpen(false);
                  }}
                  className="inline-flex size-4 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-hover hover:text-foreground"
                >
                  <X className="size-3" aria-hidden />
                </button>
              )}
            </div>
          ) : (
            <Button
              variant="ghost"
              size="icon-sm"
              className="size-7 text-muted-foreground hover:text-foreground"
              aria-label={wt("SearchTable")}
              title={wt("SearchTable")}
              onClick={() => setSearchOpen(true)}
            >
              <Search className="size-3.5" aria-hidden />
            </Button>
          )}
          {!preview && (
            <TableToolbarPluginActions
              tableID={table.id}
              viewID={view.view.id}
              readOnly={readOnly(table.path)}
              onOpenRow={showPeek}
            />
          )}
          {!preview && !readOnly(table.path) && (
            <Button
              ref={addRecordButtonRef}
              type="button"
              variant="default"
              size="sm"
              className="ml-1 h-7 shrink-0 gap-1 px-2.5 text-xs font-medium shadow-xs"
              disabled={tools.busy}
              aria-label={wt("AddRecord")}
              title={wt("AddRecord")}
              onClick={() => {
                setCreateDrawerInitialValues(undefined);
                setCreateDrawerOpen(true);
              }}
            >
              <Plus className="size-3.5" aria-hidden />
              <span>{wt("New")}</span>
            </Button>
          )}
        </div>
      </div>
      <div className="flex min-h-0 min-w-0 flex-1 overflow-hidden">
      <div id={`${tabsID}-panel`} role="tabpanel" aria-labelledby={`${tabsID}-${view.view.id}`} className="flex min-h-0 min-w-0 flex-1 flex-col">
        {layout === "board" ? (
          <BoardView
            table={table}
            view={view}
            filter={effectiveFullFilter}
            readOnly={readOnly(table.path)}
            onOpenRow={showPeek}
            onCreateInLane={(initialValues) => {
              setCreateDrawerInitialValues(initialValues);
              setCreateDrawerOpen(true);
            }}
            onTotalCountChange={setNonTableTotalCount}
            onRowIDsChange={setNonTableRowIDs}
            onPersistPresentation={viewSession.persistViewPresentation}
          />
        ) : layout === "timeline" ? (
          <TimelineView
            table={table}
            view={view}
            filter={effectiveFullFilter}
            onOpenRow={showPeek}
            onTotalCountChange={setNonTableTotalCount}
            onRowIDsChange={setNonTableRowIDs}
          />
        ) : layout === "calendar" ? (
          <CalendarView
            table={table}
            view={view}
            filter={effectiveFullFilter}
            readOnly={readOnly(table.path)}
            toolbarPortalContainer={viewToolbarRightSlot}
            onOpenRow={showPeek}
            onTotalCountChange={setNonTableTotalCount}
            onRowIDsChange={setNonTableRowIDs}
            onPatchView={patch => tools.patchView(patch)}
            onPersistPresentation={viewSession.persistViewPresentation}
          />
        ) : layout === "gantt" ? (
          <GanttView
            table={table}
            view={view}
            filter={effectiveFullFilter}
            readOnly={readOnly(table.path)}
            toolbarPortalContainer={viewToolbarRightSlot}
            onOpenRow={showPeek}
            onTotalCountChange={setNonTableTotalCount}
            onRowIDsChange={setNonTableRowIDs}
            onPatchView={patch => tools.patchView(patch)}
            onPersistPresentation={viewSession.persistViewPresentation}
          />
        ) : layout === "plugin" ? (
          <PluginTableView
            table={table}
            view={view}
            readOnly={readOnly(table.path)}
            onOpenRow={showPeek}
            onFallbackToTable={fallbackFromPluginView}
          />
        ) : (
        <div className="relative min-h-0 flex-1 overflow-hidden">
          <canvas
            ref={frontCanvasRef}
            aria-hidden="true"
            data-testid="canvas-grid-surface"
            style={{ width: viewport.width, height: viewport.height, display: "block" }}
            className="pointer-events-none absolute top-0 left-0 z-0"
          />
          {resizingGuideLeft !== null && (
            <div
              aria-hidden="true"
              data-testid="column-resize-guide"
              style={{ left: resizingGuideLeft, height: viewport.height }}
              className="pointer-events-none absolute top-0 z-30 w-[1.5px] -translate-x-1/2 bg-primary"
            />
          )}
          <div
            ref={scrollRef}
            data-scroll-restoration-id={scrollRestorationID}
            onScroll={handleGridScroll}
            onMouseMove={event => {
              if (isScrollingRef.current) return;
              const box = event.currentTarget.getBoundingClientRect();
              const rowIndex = coordManager.getRowIndexAtContentY(event.clientY - box.top + scrollPosRef.current.top);
              setHoveredRow(current => (current === (rowIndex >= 0 ? rowIndex : null) ? current : rowIndex >= 0 ? rowIndex : null));
            }}
            onMouseLeave={() => setHoveredRow(null)}
            className="relative z-[1] size-full overflow-auto overscroll-none bg-transparent [overflow-anchor:none]"
          >
            <ViewScrollReset viewID={view.view.id} viewport={scrollRef} />
            {router && scrollRestorationID && <GridScrollRestorer key={scrollRestorationID} id={scrollRestorationID} locationKey={locationKey} viewport={scrollRef} ready={endReady} totalHeight={virtualizer.getTotalSize()} />}
            <CanvasAriaShadowLayer
              table={table}
              view={view}
              fields={fields}
              widths={widths}
              addWidth={addWidth}
              coordManager={coordManager}
              scrollLeft={fields.length > WIDE_TABLE_COL_THRESHOLD ? scrollPos.left : 0}
            scrolledLeft={scrolledLeft}
            viewportWidth={viewport.width}
            frozenCount={viewSession.frozenCount}
            rowHeight={currentRowHeight}
            totalHeight={virtualizer.getTotalSize()}
            rows={rows}
            renderedItems={renderedItems}
            hydrated={hydrated}
            refs={refs}
            locale={locale}
            titleID={titleID}
            preview={preview}
            skeletonPending={skeleton.isPending}
            activePeekID={activePeekID}
            visibleCell={visibleCell}
            failureCell={failureCell}
            state={state}
            bounds={bounds}
            fullRowSelection={isFullRowSelection}
            allRowsSelected={allRowsSelected}
            writeFocus={writeFocus}
            relationDuplicates={relationDuplicates}
            cellSurface={cellSurface}
            cellStatus={cellStatus}
            tools={tools}
            resizingFieldID={resizingFieldID}
            columnDrag={columnDrag}
            setColumnDrag={setColumnDrag}
            reorderColumn={reorderColumn}
            resizeColumn={resizeColumn}
            fitColumn={fitColumn}
            onColumnHeaderClick={handleColumnHeaderClick}
            addPropertyControl={addPropertyControl()}
            onSelectAllRows={handleSelectAllRows}
            onGutterPointerDown={handleGutterPointerDown}
            openRowMenu={openRowMenu}
            canvasBacked={!IS_JSDOM}
            searchMatchKeys={searchMatchKeys}
            activeSearchMatchKey={activeSearchMatchKey}
            onKeyDown={event => { if (!(event.target as HTMLElement).closest("[data-row-gutter]")) handleKey(event); }}
            onCopy={event => handleCopyOrCut(event, "copy")}
            onCut={event => handleCopyOrCut(event, "cut")}
            onPaste={handlePaste}
            onPointerDown={(event: ReactPointerEvent<HTMLElement>) => {
              if ((event.target as HTMLElement).closest("[data-write-status]")) return;
              const { cell } = cellTarget(event);
              if (cell && event.button === 0 && !state.editing) selectCell(cell, event.shiftKey);
            }}
            onPointerOver={(event: ReactPointerEvent<HTMLElement>) => {
              const { cell, target } = cellTarget(event);
              if (cell && !target?.contains(event.relatedTarget as Node) && event.buttons === 1 && !state.editing) selectCell(cell, true);
            }}
            onClick={event => {
              const { cell, target: cellEl } = cellTarget(event);
              if (!cell || event.target === draftInput()) return;
              if ((event.target as HTMLElement).closest("[data-write-status]")) {
                if (state.editing) void commit(undefined, false).then(ok => { if (ok) openWriteStatus(cell); else draftInput()?.focus({ preventScroll: true }); });
                else openWriteStatus(cell);
                return;
              }
              if ((event.target as HTMLElement).closest("[data-open-row]")) {
                if (state.editing) void commit(undefined, false).then(ok => { if (ok) showPeek(cell.rowID); });
                else showPeek(cell.rowID);
                return;
              }
              if ((event.target as HTMLElement).closest("[data-open-url]")) return;
              const attachmentChip = (event.target as HTMLElement).closest<HTMLElement>("[data-attachment-index]");
              if (state.editing) void commit(undefined, false).then(committed => {
                if (committed) {
                  if (!event.shiftKey && openWriteStatus(cell)) return;
                  selectCell(cell, event.shiftKey);
                } else draftInput()?.focus({ preventScroll: true });
              });
              else {
                if (!event.shiftKey && openWriteStatus(cell)) return;
                selectCell(cell, event.shiftKey);
                if (activePeekID && !initialRow && !event.shiftKey && cell.rowID !== activePeekID) {
                  movePeek(cell.rowID, cell.fieldID);
                }
                const field = fields.find(item => item.id === cell.fieldID);
                const row = hydrated.get(cell.rowID);
                if (field?.kind === "attachment" && row && !event.shiftKey && !event.metaKey && !event.ctrlKey) {
                  const displayedVal = displayedValue(field, row.values[field.id], cellStatus(cell.rowID, field.id));
                  const items = resolveAttachmentItems(displayedVal, refs);
                  if (items.length > 0) {
                    let hitIndex = -1;
                    if (!IS_JSDOM && cellEl && event.clientX > 0) {
                      const rect = cellEl.getBoundingClientRect();
                      if (rect.width > 0) {
                        hitIndex = hitTestAttachmentThumb(event.clientX - rect.left, currentRowHeight, rect.width, items.length);
                      }
                    }
                    if (hitIndex < 0 && attachmentChip) {
                      const parsed = Number(attachmentChip.dataset.attachmentIndex);
                      if (Number.isInteger(parsed) && parsed >= 0 && parsed < items.length) hitIndex = parsed;
                    }
                    if (hitIndex >= 0) {
                      openAttachmentPreview(row, field, items, hitIndex);
                      return;
                    }
                  }
                }
                if (field?.kind === "checkbox" && field.writable && row && !event.shiftKey) toggleCheckbox(row, field);
                if (field?.kind === "url" && isPrimaryModifier(event)) {
                  const draft = writes.get(cell.rowID, cell.fieldID);
                  const href = webHref(draft ? draft.rawValue : row?.values[cell.fieldID]);
                  if (href) window.open(href, "_blank", "noopener,noreferrer");
                }
              }
            }}
            onDoubleClick={event => {
              const { cell } = cellTarget(event);
              if (!cell) return;
              const pending = cellStatus(cell.rowID, cell.fieldID);
              if (pending && (pending.state === "unknown" || pending.state === "conflict")) { openWriteStatus(cell); return; }
              const field = fields.find(field => field.id === cell.fieldID);
              const row = hydrated.get(cell.rowID);
              if (row && field && optionKind(field)) beginOptionEdit(field, row.values[field.id]);
              else if (row && field?.kind === "attachment") { setAttachmentPreview(undefined); beginEdit("", row.values[field.id], cell); }
              else if (row && field?.writable && referenceKind(field.kind)) beginReferenceEdit(field, row);
              else if (row && field?.kind === "date" && field.writable) beginDateEdit(field, cell, row.values[field.id]);
              else if (row && field && canEdit(field)) beginEdit(writes.get(cell.rowID, cell.fieldID)?.value ?? textValue(row.values[field.id]), row.values[field.id], cell);
            }}
            onContextMenu={event => {
              const { cell } = cellTarget(event);
              const gutterRowID = !cell ? (event.target as HTMLElement).closest<HTMLElement>("tr[data-row-id]")?.dataset.rowId : undefined;
              const targetRowID = cell?.rowID ?? gutterRowID;
              const row = targetRowID ? rows.find(item => item.rowID === targetRowID) : undefined;
              if (!row || state.editing) return;
              event.preventDefault();
              if (!selectionChanged && !multiMenuRows.some(item => item.rowID === row.rowID)) {
                if (cell) selectCell(cell);
                else if (titleID) selectCell({ rowID: row.rowID, fieldID: titleID });
              }
              openMenu(row, event.clientX, event.clientY);
            }}
            onDragOver={(event: DragEvent<HTMLElement>) => {
              if (!event.dataTransfer?.types?.includes("Files")) return;
              const target = hitAttachmentCellAtClient(event.clientX, event.clientY);
              if (!target) {
                if (dropTarget) setDropTarget(null);
                return;
              }
              event.preventDefault();
              if (dropTarget?.rowIndex !== target.rowIndex || dropTarget?.colIndex !== target.colIndex) {
                setDropTarget({ rowIndex: target.rowIndex, colIndex: target.colIndex });
              }
            }}
            onDrop={(event: DragEvent<HTMLElement>) => {
              if (!event.dataTransfer?.types?.includes("Files")) return;
              setDropTarget(null);
              const target = hitAttachmentCellAtClient(event.clientX, event.clientY);
              if (!target) return;
              event.preventDefault();
              try {
                const dropped = browserDropFiles(event.dataTransfer);
                if (dropped.length) void uploadCellAttachments(target.row, target.field, dropped);
              } catch (error) {
                setValidation({ error });
              }
            }}
          />
          {fillHandlePos && activeSelectionRange && (
            <div
              ref={fillHandleRef}
              data-testid="grid-fill-handle"
              role="button"
              tabIndex={-1}
              aria-label={wt("FillHandle")}
              title={wt("FillHandle")}
              onPointerDown={(event) => {
                event.preventDefault();
                event.stopPropagation();
                startFillHandleDrag(activeSelectionRange, event.clientX, event.clientY);
              }}
              style={{
                position: "absolute",
                left: fillHandlePos.left,
                top: fillHandlePos.top,
                width: 10,
                height: 10,
                zIndex: 15,
              }}
              className="cursor-crosshair rounded-[2px] border border-background bg-primary"
            />
          )}
          {rows.length === 0 && (!skeleton.isPending || searchUnmatchable) && <div className="sticky left-0 flex min-h-20 items-center gap-3 px-4 py-7 text-base text-muted-foreground">{searchQuery || view.view.filter ? <><p>{view.view.filter ? wt("NoRowsMatchFilter") : wt("NoMatches")}</p>{!preview && view.view.filter && <Button variant="ghost" onClick={() => tools.patchView({ filter: null })}>{wt("ClearFilter")}</Button>}</> : <><span className="grid size-8 shrink-0 place-items-center rounded-control bg-muted"><Rows3 aria-hidden className="size-4" /></span><p>{wt("EmptyTable")}</p></>}</div>}
          {preview && skeleton.hasNextPage && <Button variant="ghost" size="sm" disabled={skeleton.isFetching} onClick={() => void skeleton.fetchNextPage()}>{wt("More")}</Button>}
          <div data-add-row-bar="" className="sticky left-0 w-full border-b border-grid-line text-faint">
            <button
              type="button"
              aria-label={wt("NewRow")}
              aria-keyshortcuts="Shift+Enter"
              disabled={!preview && !skeletonReady}
              className="flex h-[34px] w-full items-center hover:bg-hover disabled:opacity-50"
              onClick={() => preview ? insertBelow(matchedRows.at(-1)) : addAtEnd()}
            >
              <span
                style={{ width: gutterWidth }}
                className="inline-flex h-full shrink-0 items-center justify-center border-r border-grid-line text-muted-foreground"
              >
                <Plus aria-hidden className="size-3.5" />
              </span>
            </button>
          </div>
          {pasteConfirm && <Dialog open onOpenChange={open => { if (!open) setPasteConfirm(undefined); }}>
            <DialogContent onCloseAutoFocus={restoreProxy}>
              <DialogHeader title={wt(pasteConfirm.plan.options.length ? "NewOptions" : "PasteLosses")} description={pasteInvalidated ? wt("ChooseAgain") : undefined} />
              {!!pasteConfirm.plan.options.length && <ul className="max-h-48 overflow-auto text-sm">{pasteConfirm.plan.options.map(option => <li key={option}>{option}</li>)}</ul>}
              {!!pasteConfirm.plan.losses.length && <div><p>{wt("PasteLosses")} ({pasteConfirm.plan.losses.length})</p><ul className="max-h-48 overflow-auto text-sm">{pasteConfirm.plan.losses.map(loss => <li key={loss}>{loss}</li>)}</ul></div>}
              <DialogFooter>
                <Button variant="outline" onClick={() => setPasteConfirm(undefined)}>{wt("Cancel")}</Button>
                <Button disabled={pasteInvalidated} onClick={() => { if (!pasteInvalidated && pasteConfirm.layout === latestPasteLayout.current) void writePaste(pasteConfirm.plan); setPasteConfirm(undefined); }}>{wt(pasteConfirm.plan.options.length ? "CreatePaste" : "Paste")}</Button>
              </DialogFooter>
            </DialogContent>
          </Dialog>}
          </div>
        </div>
        )}
        <div
          data-table-status-bar=""
          className={layout !== "plugin" ? "flex h-7 shrink-0 items-center justify-between gap-3 border-t border-grid-line bg-background px-3 text-xs text-muted-foreground tabular-nums" : "hidden"}
          aria-live="polite"
        >
          <span>
            {layout !== "plugin"
              ? (() => {
                  const activeCount = activeStatusCount;
                  if (activeCount === undefined) return "";
                  const baseCount =
                    layout === "table" && preview && !hasActiveFilter && matchedRows.length < activeCount
                      ? formatMessage(wt("RecordCountLoaded"), {
                          loaded: formatInteger(matchedRows.length, locale),
                          total: formatInteger(activeCount, locale),
                        })
                      : hasActiveFilter
                        ? effectiveUnfilteredTotal !== undefined && effectiveUnfilteredTotal >= activeCount
                          ? formatMessage(wt("RecordCountFiltered"), {
                              filtered: formatInteger(activeCount, locale),
                              total: formatInteger(effectiveUnfilteredTotal, locale),
                            })
                          : formatMessage(wt("RecordCountFilteredOnly"), {
                              count: formatInteger(activeCount, locale),
                            })
                        : activeCount === 1
                          ? wt("RecordCountOne")
                          : formatMessage(wt("RecordCount"), { count: formatInteger(activeCount, locale) });
                  return layout === "table" && selectedFullRows.length > 0
                    ? `${baseCount} · ${formatMessage(wt("SelectedRows"), { count: selectedFullRows.length })}`
                    : baseCount;
                })()
              : ""}
          </span>
          {layout === "table" && selectionStats && (
            <span data-selection-stats="" className="flex items-center gap-2 truncate text-xs text-muted-foreground">
              <span>{formatMessage(wt("SelectionCellsCount"), { count: selectionStats.cellCount })}</span>
              <span>·</span>
              <span>{formatMessage(wt("SelectionNonEmpty"), { count: selectionStats.nonEmptyCount })}</span>
              {selectionStats.numericOnly && selectionStats.sum !== undefined && selectionStats.avg !== undefined && selectionStats.max !== undefined && (
                <>
                  <span>·</span>
                  <span>{formatMessage(wt("SelectionSum"), { value: new Intl.NumberFormat(locale, { maximumFractionDigits: 4 }).format(selectionStats.sum) })}</span>
                  <span>·</span>
                  <span>{formatMessage(wt("SelectionAvg"), { value: new Intl.NumberFormat(locale, { maximumFractionDigits: 2 }).format(selectionStats.avg) })}</span>
                  <span>·</span>
                  <span>{formatMessage(wt("SelectionMax"), { value: new Intl.NumberFormat(locale, { maximumFractionDigits: 4 }).format(selectionStats.max) })}</span>
                </>
              )}
            </span>
          )}
        </div>
        {menu && <DropdownMenu open onOpenChange={open => !open && setMenu(undefined)}>
          <DropdownMenuTrigger tabIndex={-1} aria-label={wt("RowMenu")} className="pointer-events-none fixed h-px w-px opacity-0" style={{ left: menu.left, top: menu.top }} />
          <DropdownMenuContent aria-label={wt("RowMenu")} onCloseAutoFocus={event => {
            event.preventDefault();
            const editor = draftInput();
            if (editor) editor.focus({ preventScroll: true });
            else restoreCellFocus();
          }}>
            {isBatchFullRowMenu ? (
              <>
                <DropdownMenuItem onSelect={() => void copyRows(menuRows)}>{formatMessage(wt("CopyRows"), { count: menuRows.length })}</DropdownMenuItem>
                <DropdownMenuItem onSelect={() => void actOnSelection("clear")}>{wt("Clear")}</DropdownMenuItem>
                <DropdownMenuItem destructive disabled={!!deletion || selectionChanged || menuRows.length > 100} onSelect={() => confirmRowTargets(menuRows)}>{formatMessage(wt("DeleteRows"), { count: menuRows.length })}</DropdownMenuItem>
                {menuRows.length > 100 && <DropdownMenuLabel>{menuRows.length} {wt("SelectionLimit")}</DropdownMenuLabel>}
              </>
            ) : (
              <>
                <DropdownMenuItem onSelect={() => showPeek(menu.row.rowID)}>{wt("Details")}</DropdownMenuItem>
                <DropdownMenuItem onSelect={() => void copyRows([menu.row])}>{wt("CopyRow")}</DropdownMenuItem>
                <DropdownMenuItem onSelect={() => insertBelow(menu.row, true)}>{wt("Above")}</DropdownMenuItem>
                <DropdownMenuItem onSelect={() => insertBelow(menu.row)}>{wt("Below")}</DropdownMenuItem>
                <DropdownMenuItem disabled={!!writes.duplicate} onSelect={() => void duplicateRow(menu.row)}>{wt("Duplicate")}</DropdownMenuItem>
                <DropdownMenuItem destructive disabled={!!deletion || selectionChanged || menuRows.length > 100} onSelect={() => confirmRowTargets(menuRows)}>{menuRows.length === 1 ? wt("DeleteRow") : formatMessage(wt("DeleteRows"), { count: menuRows.length })}</DropdownMenuItem>
                {menuRows.length > 100 && <DropdownMenuLabel>{menuRows.length} {wt("SelectionLimit")}</DropdownMenuLabel>}
                <DropdownMenuItem onSelect={() => void actOnSelection("clear")}>{wt("Clear")}</DropdownMenuItem>
                <RowMenuPluginActionItems
                  tableID={table.id}
                  viewID={view.view.id}
                  rowID={menu.row.rowID}
                  readOnly={readOnly(table.path)}
                  onOpenPanel={setRowPluginDialog}
                />
              </>
            )}
          </DropdownMenuContent>
        </DropdownMenu>}
        <PluginActionPanelDialog
          active={rowPluginDialog}
          onClose={() => setRowPluginDialog(null)}
          onOpenRow={showPeek}
        />
        <textarea
          ref={proxyRef}
          data-testid="grid-ime-proxy"
          aria-label={wt("TableSelectionProxy")}
          aria-activedescendant={visibleCell ? `table-cell-${visibleCell.rowID}-${visibleCell.fieldID}` : undefined}
          style={{
            position: "absolute",
            left: proxyLeft,
            top: proxyTop,
            width: proxyWidth,
            height: proxyHeight,
          }}
          className="pointer-events-none z-0 resize-none overflow-hidden opacity-0"
          onFocus={event => {
            if (!state.editing && !composing.current && state.cell) syncProxySentinel(event.currentTarget);
          }}
          onSelect={event => {
            if (syncingProxyRef.current || state.editing || composing.current || !state.cell) return;
            const el = event.currentTarget;
            if (el.value.length > 0 && el.selectionStart === 0 && el.selectionEnd === el.value.length && rowIDs.length > 0 && fieldIDs.length > 0) {
              dispatch({ type: "all", rows: rowIDs, fields: fieldIDs });
              syncProxySentinel(el);
            }
          }}
          onKeyDown={event => handleKey(event, true)}
          onCopy={event => handleCopyOrCut(event, "copy")}
          onCut={event => handleCopyOrCut(event, "cut")}
          onPaste={handlePaste}
          onInput={event => {
          const native = event.nativeEvent as InputEvent;
          const rawValue = event.currentTarget.value;
          if (composing.current || native.isComposing) return;
          event.currentTarget.value = "";
          const cleaned = rawValue.replace(/\u200B/g, "");
          const value = rawValue === PROXY_SENTINEL || cleaned === "" ? "" : cleaned;
          if (!value || state.editing || !state.cell || !selectedRow || !hydrated.has(selectedRow.rowID) || !selectedField) {
            if (!state.editing && state.cell) syncProxySentinel(event.currentTarget);
            return;
          }
          if (optionKind(selectedField)) beginOptionEdit(selectedField, selectedRow.values[selectedField.id], value);
          else if (referenceKind(selectedField.kind) && selectedField.kind !== "file" && selectedField.writable) beginReferenceEdit(selectedField, selectedRow, value);
          else if (selectedField.kind === "date" && selectedField.writable) beginDateEdit(selectedField, state.cell, selectedRow.values[selectedField.id], value);
          else if (canEdit(selectedField)) beginEdit(value, selectedRow.values[selectedField.id]);
        }} onCompositionStart={event => {
          event.currentTarget.value = "";
          if (selectedRow && hydrated.has(selectedRow.rowID) && selectedField && guardTruncatedEdit(state.cell)) {
            composing.current = false;
            return;
          }
          composing.current = true;
          if (selectedRow && hydrated.has(selectedRow.rowID) && selectedField && referenceKind(selectedField.kind) && selectedField.kind !== "file" && selectedField.writable) {
            editorClosed.current = false;
            dispatch(referenceDraft(selectedField, selectedRow));
          } else if (selectedRow && hydrated.has(selectedRow.rowID) && selectedField && optionKind(selectedField)) {
            editorClosed.current = false;
            dispatch({ type: "editOptions", original: selectedRow.values[selectedField.id], selected: optionValue(selectedField, selectedRow.values[selectedField.id]) });
          } else if (selectedRow && hydrated.has(selectedRow.rowID) && selectedField && canEdit(selectedField)) {
            const original = selectedRow.values[selectedField.id];
            setLongDraft(false);
            editorClosed.current = false;
            dispatch({ type: "edit", value: textValue(original), original });
          }
        }} onCompositionEnd={event => {
          event.currentTarget.value = "";
          if (!composing.current) return;
          dispatch({ type: "composition", value: event.data });
          composing.current = false;
          setFocusAfterComposition(true);
        }} />
        {selectionChanged && <p role="alert" className="shrink-0 px-3 py-1 text-xs text-destructive wrap-anywhere">{wt("ChooseAgain")}</p>}
        {!activePeekID && validationText && !(state.editing && selectedField?.kind === "date") && !inlineValidation && <p role="alert" className="shrink-0 px-3 py-1 text-xs text-destructive wrap-anywhere">{validationText}</p>}
        {!activePeekID && rowOperation}
        {!activePeekID && draftRecovery}
      </div>
      {sidePanelField && (
        <FieldSidePanel
          key={table.id}
          table={table}
          view={view}
          field={sidePanelField}
          tools={tools}
          rowsKey={skeleton.dataUpdatedAt}
          returnFocusEl={tools.panel?.anchor}
          onNavigateToSearchIndex={() => tools.open("TableSettings", "advanced")}
          pendingSwitchField={pendingFieldSwitch}
          onConfirmPendingSwitch={() => {
            if (!pendingFieldSwitch) return;
            const target = pendingFieldSwitch;
            setPendingFieldSwitch(undefined);
            fieldPanelHasConfirmRef.current = false;
            tools.open("FieldSettings", target.id, target.anchor);
          }}
          onCancelPendingSwitch={() => setPendingFieldSwitch(undefined)}
          onInlineConfirmStateChange={handleInlineConfirmStateChange}
        />
      )}
      </div>
    </div>}
    {deleteConfirm && <Dialog open onOpenChange={open => { if (!open && !deleteConfirm.busy) setDeleteConfirm(undefined); }}><DialogContent closeLabel={false} onCloseAutoFocus={restoreProxy}>
      <DialogHeader title={deletionTitle(deleteConfirm.targets)} description={wt("DeleteRowsEffect")} />
      {deletionNames(deleteConfirm.targets)}
      {deleteConfirm.notice && <p role="alert" className="text-sm text-destructive">{gridMessageText(deleteConfirm.notice)}</p>}
      <DialogFooter><Button ref={cancelDelete} variant="outline" disabled={deleteConfirm.busy} onClick={() => setDeleteConfirm(undefined)}>{wt("Cancel")}</Button><Button variant="destructive" disabled={deleteConfirm.busy || deleteConfirm.blocked} onClick={() => void submitDeletion(deleteConfirm)}>{wt("Delete")}</Button></DialogFooter>
    </DialogContent></Dialog>}
    {leave && <Dialog open onOpenChange={open => { if (!open) { leave.cancel(); setLeave(undefined); } }}>
      <DialogContent animated={false} role="alertdialog" closeLabel={false} onCloseAutoFocus={event => {
        event.preventDefault();
        if (draftInput()) draftInput()?.focus({ preventScroll: true });
        else restoreCellFocus();
      }}>
        <DialogHeader title={leave.discardPending && (writes.unresolvedCount + failedInsertCount) ? formatMessage(shellText("NotSavedEdits"), { count: writes.unresolvedCount + failedInsertCount }) : wt("Unsaved")} />
        <DialogFooter><Button onClick={() => { leave.cancel(); setLeave(undefined); }}>{wt("KeepEditing")}</Button><Button variant="destructive" onClick={() => {
          editorClosed.current = true;
          dispatch({ type: "cancel" });
          if (leave.discardPending || Object.keys(writes.pending).length > 0) {
            writes.discardAll();
            setWriteFocus(undefined);
          }
          if (hasFailedInserts) {
            inserts.discardFailed();
            setWriteFocus(undefined);
          }
          setLeave(undefined);
          leave.proceed();
        }}>{wt("Discard")}</Button></DialogFooter>
      </DialogContent>
    </Dialog>}
    {peek}
    {!preview && !readOnly(table.path) && (
      <CreateRecordDrawer
        open={createDrawerOpen}
        table={table}
        view={view}
        refs={refs}
        locale={locale}
        initialValues={createDrawerInitialValues}
        returnFocusRef={addRecordButtonRef}
        onCreateOption={handleDrawerCreateOption}
        onClose={() => {
          setCreateDrawerOpen(false);
          setCreateDrawerInitialValues(undefined);
        }}
        onCreated={handleRecordCreated}
      />
    )}
    {attachmentPreview && currentPreviewFile && (
      <FilePreviewDrawer
        overlay
        file={currentPreviewFile}
        items={activePreviewFiles}
        activeIndex={attachmentPreview.index}
        onSelectIndex={(nextIndex) =>
          setAttachmentPreview((current) => (current ? { ...current, index: nextIndex } : undefined))
        }
        onRemoveFromCell={
          !preview && !readOnly(table.path)
            ? () => {
                const targetField = table.fields.find((item) => item.id === attachmentPreview.fieldID);
                const baseRow = rows.find((item) => item.rowID === attachmentPreview.rowID);
                const targetRow = baseRow ? (hydrated.get(baseRow.rowID) ?? baseRow) : peekRow;
                if (!targetField || !targetRow || !targetField.writable) return;
                const currentItem = attachmentPreview.items[attachmentPreview.index];
                if (!currentItem) return;
                const currentIDs = attachmentIDs(writes.get(targetRow.rowID, targetField.id)?.rawValue ?? targetRow.values[targetField.id]);
                const nextIDs = removeAttachmentID(currentIDs, currentItem.id);
                updateCellAttachments(targetRow, targetField, nextIDs);
                const nextItems = attachmentPreview.items.filter((item) => item.id !== currentItem.id);
                if (nextItems.length === 0) {
                  setAttachmentPreview(undefined);
                } else {
                  setAttachmentPreview({
                    ...attachmentPreview,
                    items: nextItems,
                    index: Math.min(attachmentPreview.index, nextItems.length - 1),
                  });
                }
              }
            : undefined
        }
        onClose={() => setAttachmentPreview(undefined)}
      />
    )}
    {state.adding === "relation" && <AddRelation currentTablePath={table.path} close={() => dispatch({ type: "addProperty" })} submit={(name, target) => createProperty(name, "relation", target)} error={tools.error} />}
    {!preview && (
      <TableTools
        table={table}
        view={view}
        tools={tools}
        rowsKey={skeleton.dataUpdatedAt}
        enableFilterField
        onFilterField={field => setFilterRequest({ field })}
        frozenCount={viewSession.frozenCount}
        onFreezeUpTo={viewSession.freezeUpTo}
        onUnfreezeAll={viewSession.unfreezeAll}
        fieldPanelHandledExternally
        totalCount={settingsTotalCount}
      />
    )}
  </section></RefsProvider>;
}

function AddRelation({ currentTablePath, close, submit, error }: { currentTablePath?: string; close: () => void; submit: (name: string, target: string) => void; error: string }) {
  const [name, setName] = useState("");
  const [target, setTarget] = useState<string>();
  return <ToolDialog title={tableFieldTerm("relation")} close={close} footer={<>
    <Button variant="outline" onClick={close}>{wt("Cancel")}</Button>
    <Button disabled={!target || !normalizeSchemaName(name)} onClick={() => { if (target) submit(name, target); }}>{wt("AddField")}</Button>
  </>}>
    <Input autoFocus aria-label={wt("PropertyName")} value={name} onChange={event => setName(event.target.value)} />
    <RelationTarget id={target ?? ""} choose={setTarget} currentTablePath={currentTablePath} />
    {error && <p role="alert">{error}</p>}
  </ToolDialog>;
}
