import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { keepPreviousData, useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useVirtualizer } from "@tanstack/react-virtual";
import { CalendarPlus, ChevronDown, ChevronRight, Lock } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, errorMessage, type Schemas } from "@/lib/api";
import { cn } from "@/lib/utils";
import { requestID, type Receipt } from "@/lib/workspace";
import { resolveOptionColorIndex, type LayoutPatch } from "@/lib/workspace-fields";
import { mergeWorkspaceRefs } from "@/lib/workspace-refs";
import { inlineWritable, readRowsWindow, rowTitle, type FieldInfo, type Row, type Table, type View } from "@/lib/workspace-rows";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { useLocale } from "@/locales/runtime";
import { tableText as wt, workspaceLocale, workspaceNoticeText, type WorkspaceNotice } from "@/locales/workspace";
import { addDaysToDayKey, buildScheduledDateValue, extractDayKey, todayDayKey } from "./calendar-layout";
import { optionClasses } from "./editor-ui";
import {
  barViewportStatus,
  buildGanttPatchValues,
  buildGanttTimeline,
  computeGanttBar,
  computeGanttDragPreview,
  computeGanttHorizonChunk,
  cullVisibleTicks,
  dayToX,
  deltaXToDays,
  xToDay,
  type GanttDragKind,
  type GanttDragPreview,
  type GanttRowMode,
  type GanttScale,
} from "./gantt-layout";
import type { ViewPresentationPatch } from "./view-session";
import { matchTableSkeletonQuery, matchTableValuesQuery, tableKeys, useSyncTableOptionsRev } from "./window";

type TableFilter = Schemas["http.TableFilterInput"];

const UNGROUPED_ID = "__ungrouped__";
const EMPTY_ROWS: Row[] = [];
const LEFT_PANE_WIDTH = 240;
const ROW_HEIGHT = 36;
const GROUP_HEIGHT = 32;
const HEADER_HEIGHT = 48;

type VirtualEntry =
  | { type: "group"; groupID: string; label: string; colorClass: string; count: number; collapsed: boolean }
  | { type: "row"; row: Row; groupID?: string };

interface ActiveDrag {
  rowID: string;
  kind: GanttDragKind;
  originClientX: number;
  moved: boolean;
  origStartDay: string;
  origEndDay: string;
  rawStart: unknown;
  rawEnd: unknown;
  preview: GanttDragPreview;
}

const SCALES: readonly GanttScale[] = ["day", "week", "month", "quarter", "year"];

function scaleLabelKey(scale: GanttScale) {
  switch (scale) {
    case "day": return "GanttScaleDay" as const;
    case "week": return "GanttScaleWeek" as const;
    case "month": return "GanttScaleMonth" as const;
    case "quarter": return "GanttScaleQuarter" as const;
    case "year": return "GanttScaleYear" as const;
  }
}

function resolveBarColor(row: Row, selectField?: FieldInfo): string {
  if (!selectField) return "bg-primary/85 text-primary-foreground border-primary";
  const val = row.values[selectField.id];
  if (typeof val !== "string") return "bg-primary/85 text-primary-foreground border-primary";
  const optIndex = selectField.config.options?.findIndex(item => item.id === val) ?? -1;
  const opt = optIndex >= 0 ? selectField.config.options![optIndex] : undefined;
  if (!opt) return "bg-primary/85 text-primary-foreground border-primary";
  const idx = resolveOptionColorIndex(opt, optIndex);
  return optionClasses[idx];
}

/**
 * GanttView renders a horizontal timeline with 5 zoom scales, collapsible group swimlanes,
 * dual-axis virtualization (vertical @tanstack/react-virtual + horizontal tick culling),
 * all_rows / visible_horizon anti-empty-track modes, drag-move & edge-resize with HH:mm:ss
 * preservation, a red Today line, and RecordOpenPage integration.
 */
export function GanttView({
  table,
  view,
  filter,
  readOnly,
  initialAnchorDay,
  toolbarPortalContainer,
  onOpenRow,
  onTotalCountChange,
  onRowIDsChange,
  onPersistPresentation,
}: {
  table: Table;
  view: View;
  filter?: TableFilter;
  readOnly: boolean;
  initialAnchorDay?: string;
  toolbarPortalContainer?: HTMLElement | null;
  onOpenRow: (rowID: string) => void;
  onTotalCountChange?: (count: number | undefined) => void;
  onRowIDsChange?: (rowIDs: string[]) => void;
  onPatchView?: (patch: LayoutPatch) => void;
  onPersistPresentation?: (patch: ViewPresentationPatch) => void;
}) {
  useLocale();
  const queryClient = useQueryClient();
  const locale = workspaceLocale();
  const [scale, setScale] = useState<GanttScale>((view.view.ganttScale as GanttScale | undefined) ?? "month");
  const [rowMode, setRowMode] = useState<GanttRowMode>((view.view.ganttRowMode as GanttRowMode | undefined) ?? "all_rows");
  const [collapsedGroups, setCollapsedGroups] = useState<Record<string, boolean>>({});
  const [scrollLeft, setScrollLeft] = useState(0);
  const [viewportWidth, setViewportWidth] = useState(900);
  const [topbarWidth, setTopbarWidth] = useState(0);
  const [initialCentered, setInitialCentered] = useState(false);
  const [activeDrag, setActiveDrag] = useState<ActiveDrag>();
  const [mutatingRowID, setMutatingRowID] = useState<string>();
  const [notice, setNotice] = useState<WorkspaceNotice>();

  const scrollContainerRef = useRef<HTMLDivElement>(null);
  const needsRecenterRef = useRef(true);
  const userScrolledRef = useRef(false);
  const programmaticScrollRef = useRef(false);
  const activeDragRef = useRef<ActiveDrag | undefined>(undefined);
  activeDragRef.current = activeDrag;

  useEffect(() => {
    const nextScale = (view.view.ganttScale as GanttScale | undefined) ?? "month";
    setScale(prev => {
      if (prev !== nextScale) {
        needsRecenterRef.current = true;
        userScrolledRef.current = false;
      }
      return nextScale;
    });
    setRowMode((view.view.ganttRowMode as GanttRowMode | undefined) ?? "all_rows");
  }, [view.view.id, view.view.ganttScale, view.view.ganttRowMode]);

  const dateFields = useMemo(
    () => table.fields.filter(field => ["date", "createdAt", "updatedAt"].includes(field.kind)),
    [table.fields],
  );
  const selectFields = useMemo(
    () => table.fields.filter(field => field.kind === "select" && !field.config.multiple),
    [table.fields],
  );

  const startField = useMemo(
    () => dateFields.find(field => field.id === view.view.dateFieldID),
    [dateFields, view.view.dateFieldID],
  );
  const endField = useMemo(
    () => (view.view.endDateFieldID ? dateFields.find(field => field.id === view.view.endDateFieldID) : undefined),
    [dateFields, view.view.endDateFieldID],
  );
  const groupField = useMemo(
    () => (view.view.groupByFieldID ? selectFields.find(field => field.id === view.view.groupByFieldID) : undefined),
    [selectFields, view.view.groupByFieldID],
  );

  const colorSelectField = groupField ?? selectFields[0];
  const canWriteStart = Boolean(!readOnly && startField && inlineWritable(startField));
  const canWriteEnd = Boolean(!readOnly && endField && inlineWritable(endField));

  const today = useMemo(() => initialAnchorDay ?? todayDayKey(startField?.config.timezone || undefined), [initialAnchorDay, startField?.config.timezone]);
  const timeline = useMemo(() => buildGanttTimeline(scale, today, locale), [scale, today, locale]);
  const todayX = useMemo(() => dayToX(today, timeline.originDay, timeline.pxPerDay) + timeline.pxPerDay * 0.5, [today, timeline]);

  const effectiveViewportWidth = viewportWidth > 0 ? viewportWidth : 900;
  const maxScrollLeft = Math.max(0, timeline.totalWidth - effectiveViewportWidth);
  const clampedScrollLeft = Math.max(0, Math.min(maxScrollLeft, scrollLeft));

  const scrollToX = useCallback((targetX: number) => {
    const el = scrollContainerRef.current;
    const measuredWidth = el && el.clientWidth > LEFT_PANE_WIDTH ? el.clientWidth - LEFT_PANE_WIDTH : effectiveViewportWidth;
    const width = Math.max(300, measuredWidth);
    const maxLeft = Math.max(0, timeline.totalWidth - width);
    const nextLeft = Math.max(0, Math.min(maxLeft, Math.round(targetX - width * 0.4)));
    if (el) {
      programmaticScrollRef.current = true;
      el.scrollLeft = nextLeft;
    }
    setScrollLeft(nextLeft);
  }, [effectiveViewportWidth, timeline.totalWidth]);

  useEffect(() => {
    const el = scrollContainerRef.current;
    if (!el) return;
    const updateWidth = () => {
      if (el.clientWidth > LEFT_PANE_WIDTH) {
        const measured = Math.max(300, el.clientWidth - LEFT_PANE_WIDTH);
        setViewportWidth(prev => {
          if (prev !== measured && !userScrolledRef.current) {
            needsRecenterRef.current = true;
          }
          return prev === measured ? prev : measured;
        });
      }
    };
    updateWidth();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(updateWidth);
    observer.observe(el);
    return () => observer.disconnect();
  }, [startField?.id]);

  const [horizonChunk, setHorizonChunk] = useState(() =>
    computeGanttHorizonChunk(
      scale,
      Math.max(0, Math.min(maxScrollLeft, Math.round(todayX - effectiveViewportWidth * 0.4))),
      effectiveViewportWidth,
      timeline.originDay,
      timeline.pxPerDay,
    ),
  );

  useLayoutEffect(() => {
    const el = scrollContainerRef.current;
    if (!el) return;
    if (needsRecenterRef.current) {
      needsRecenterRef.current = false;
      const measuredWidth = el.clientWidth > LEFT_PANE_WIDTH ? el.clientWidth - LEFT_PANE_WIDTH : effectiveViewportWidth;
      const width = Math.max(300, measuredWidth);
      const maxLeft = Math.max(0, timeline.totalWidth - width);
      const nextLeft = Math.max(0, Math.min(maxLeft, Math.round(todayX - width * 0.4)));
      programmaticScrollRef.current = true;
      el.scrollLeft = nextLeft;
      setScrollLeft(nextLeft);
      setHorizonChunk(computeGanttHorizonChunk(scale, nextLeft, width, timeline.originDay, timeline.pxPerDay));
    }
    setInitialCentered(true);
  }, [effectiveViewportWidth, scale, startField?.id, timeline.originDay, timeline.pxPerDay, timeline.totalWidth, todayX, viewportWidth]);

  const visibleFromDay = useMemo(
    () => xToDay(clampedScrollLeft, timeline.originDay, timeline.pxPerDay),
    [clampedScrollLeft, timeline.originDay, timeline.pxPerDay],
  );
  const visibleToDay = useMemo(
    () => addDaysToDayKey(xToDay(clampedScrollLeft + effectiveViewportWidth, timeline.originDay, timeline.pxPerDay), 1),
    [clampedScrollLeft, effectiveViewportWidth, timeline.originDay, timeline.pxPerDay],
  );
  const midpointDay = useMemo(
    () => xToDay(clampedScrollLeft + effectiveViewportWidth * 0.5, timeline.originDay, timeline.pxPerDay),
    [clampedScrollLeft, effectiveViewportWidth, timeline.originDay, timeline.pxPerDay],
  );

  useEffect(() => {
    if (!initialCentered || needsRecenterRef.current) return;
    if (visibleFromDay < horizonChunk.fromDay || visibleToDay > horizonChunk.toDay) {
      setHorizonChunk(
        computeGanttHorizonChunk(scale, clampedScrollLeft, effectiveViewportWidth, timeline.originDay, timeline.pxPerDay),
      );
    }
  }, [
    clampedScrollLeft,
    effectiveViewportWidth,
    horizonChunk.fromDay,
    horizonChunk.toDay,
    initialCentered,
    scale,
    timeline.originDay,
    timeline.pxPerDay,
    visibleFromDay,
    visibleToDay,
  ]);

  const queryFieldIDs = useMemo(() => {
    const ids = new Set<string>();
    if (table.primary) ids.add(table.primary);
    if (startField) ids.add(startField.id);
    if (endField) ids.add(endField.id);
    if (groupField) ids.add(groupField.id);
    if (colorSelectField) ids.add(colorSelectField.id);
    return [...ids];
  }, [table.primary, startField, endField, groupField, colorSelectField]);

  const filterKey = useMemo(() => JSON.stringify(filter ?? null), [filter]);
  const sortKey = useMemo(() => JSON.stringify(view.view.sort), [view.view.sort]);

  const useDateOnlyBounds = Boolean(
    startField?.kind === "date"
    && !startField.config.withTime
    && (!endField || (endField.kind === "date" && !endField.config.withTime)),
  );
  const horizonFrom = useDateOnlyBounds
    ? horizonChunk.fromDay
    : `${addDaysToDayKey(horizonChunk.fromDay, -1)}T00:00:00Z`;
  const horizonTo = useDateOnlyBounds
    ? horizonChunk.toDay
    : `${addDaysToDayKey(horizonChunk.toDay, 1)}T00:00:00Z`;
  const modeKey = rowMode === "visible_horizon"
    ? `horizon|${startField?.id ?? ""}|${endField?.id ?? ""}|${horizonFrom}|${horizonTo}`
    : `all|${startField?.id ?? ""}|${endField?.id ?? ""}`;

  const rowsQuery = useInfiniteQuery({
    queryKey: tableKeys.ganttWindow(table.id, view.queryRev, modeKey, filterKey, sortKey, table.definitionETag),
    enabled: Boolean(startField) && (rowMode !== "visible_horizon" || initialCentered),
    initialPageParam: 0,
    placeholderData: keepPreviousData,
    queryFn: ({ pageParam, signal }) =>
      readRowsWindow(
        table,
        undefined,
        {
          ...(filter ? { filter } : {}),
          ...(view.view.sort.length ? { sort: view.view.sort } : {}),
          fields: queryFieldIDs,
          ...(rowMode === "visible_horizon"
            ? {
                dateRange: {
                  startField: startField!.id,
                  ...(endField ? { endField: endField.id } : {}),
                  from: horizonFrom,
                  to: horizonTo,
                  includeUndated: false,
                },
              }
            : {}),
          offset: pageParam,
          limit: 500,
          includeCount: pageParam === 0,
          includeRefs: true,
        },
        signal,
      ),
    getNextPageParam: lastPage => (lastPage.hasMore ? (lastPage.nextOffset ?? (lastPage.offset ?? 0) + lastPage.items.length) : undefined),
    retry: false,
    refetchOnWindowFocus: false,
  });

  useSyncTableOptionsRev(table, rowsQuery.data?.pages);

  const rows = useMemo(() => {
    const pages = rowsQuery.data?.pages;
    if (!pages?.length) return EMPTY_ROWS;
    const seen = new Set<string>();
    const out: Row[] = [];
    for (const page of pages) {
      for (const row of page.items) {
        if (seen.has(row.rowID)) continue;
        seen.add(row.rowID);
        out.push(row);
      }
    }
    return out;
  }, [rowsQuery.data?.pages]);

  const refs = useMemo(
    () => mergeWorkspaceRefs(...(rowsQuery.data?.pages.map(page => page.refs) ?? [])),
    [rowsQuery.data?.pages],
  );
  const totalRowCount = rowsQuery.data?.pages[0]?.total ?? rows.length;
  useEffect(() => {
    const topbar = toolbarPortalContainer?.closest<HTMLElement>("[data-table-topbar]");
    if (!topbar) {
      setTopbarWidth(0);
      return;
    }
    const updateTopbar = () => {
      const width = topbar.getBoundingClientRect().width || topbar.clientWidth;
      setTopbarWidth(prev => (Math.abs(prev - width) < 1 ? prev : width));
    };
    updateTopbar();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(updateTopbar);
    observer.observe(topbar);
    return () => observer.disconnect();
  }, [toolbarPortalContainer]);

  const ganttReportedCount = rowsQuery.data ? totalRowCount : undefined;
  useEffect(() => {
    onTotalCountChange?.(ganttReportedCount);
  }, [ganttReportedCount, onTotalCountChange]);

  const entries = useMemo<VirtualEntry[]>(() => {
    if (!groupField) {
      return rows.map(row => ({ type: "row", row }));
    }
    const buckets = new Map<string, Row[]>();
    const options = groupField.config.options ?? [];
    for (const opt of options) buckets.set(opt.id, []);
    buckets.set(UNGROUPED_ID, []);

    for (const row of rows) {
      const val = row.values[groupField.id];
      const key = typeof val === "string" && buckets.has(val) ? val : UNGROUPED_ID;
      buckets.get(key)!.push(row);
    }

    const list: VirtualEntry[] = [];
    for (let optIdx = 0; optIdx < options.length; optIdx++) {
      const opt = options[optIdx];
      const groupRows = buckets.get(opt.id) ?? [];
      const colorIndex = resolveOptionColorIndex(opt, optIdx);
      const collapsed = Boolean(collapsedGroups[opt.id]);
      list.push({
        type: "group",
        groupID: opt.id,
        label: opt.name,
        colorClass: optionClasses[colorIndex],
        count: groupRows.length,
        collapsed,
      });
      if (!collapsed) {
        for (const row of groupRows) list.push({ type: "row", row, groupID: opt.id });
      }
    }
    const ungroupedRows = buckets.get(UNGROUPED_ID) ?? [];
    if (ungroupedRows.length > 0) {
      const collapsed = Boolean(collapsedGroups[UNGROUPED_ID]);
      list.push({
        type: "group",
        groupID: UNGROUPED_ID,
        label: wt("Uncategorized"),
        colorClass: "bg-muted text-muted-foreground",
        count: ungroupedRows.length,
        collapsed,
      });
      if (!collapsed) {
        for (const row of ungroupedRows) list.push({ type: "row", row, groupID: UNGROUPED_ID });
      }
    }
    return list;
  }, [collapsedGroups, groupField, rows]);

  const ganttRowIDs = useMemo(
    () =>
      entries
        .filter((entry): entry is Extract<VirtualEntry, { type: "row" }> => entry.type === "row")
        .map(entry => entry.row.rowID),
    [entries],
  );
  useEffect(() => {
    onRowIDsChange?.(ganttRowIDs);
  }, [ganttRowIDs, onRowIDsChange]);

  const rowVirtualizer = useVirtualizer({
    count: entries.length,
    getScrollElement: () => scrollContainerRef.current,
    estimateSize: index => (entries[index]?.type === "group" ? GROUP_HEIGHT : ROW_HEIGHT),
    overscan: 8,
    initialRect: { width: 900, height: 600 },
  });

  const virtualizerRef = useRef(rowVirtualizer);
  virtualizerRef.current = rowVirtualizer;
  useEffect(() => {
    virtualizerRef.current.measure();
  }, [entries.length, collapsedGroups]);

  const visibleUpperTicks = useMemo(
    () => cullVisibleTicks(timeline.upperTicks, clampedScrollLeft, effectiveViewportWidth),
    [timeline.upperTicks, clampedScrollLeft, effectiveViewportWidth],
  );
  const visibleLowerTicks = useMemo(
    () => cullVisibleTicks(timeline.lowerTicks, clampedScrollLeft, effectiveViewportWidth),
    [timeline.lowerTicks, clampedScrollLeft, effectiveViewportWidth],
  );

  const virtualItems = rowVirtualizer.getVirtualItems();
  const lastVirtualIndex = virtualItems.at(-1)?.index ?? -1;
  const fetchMoreRows = rowsQuery.fetchNextPage;
  useEffect(() => {
    if (
      lastVirtualIndex >= 0
      && lastVirtualIndex >= entries.length - 10
      && rowsQuery.hasNextPage
      && !rowsQuery.isFetchingNextPage
      && !rowsQuery.isError
      && !rowsQuery.isFetchNextPageError
    ) {
      void fetchMoreRows();
    }
  }, [
    lastVirtualIndex,
    entries.length,
    rowsQuery.hasNextPage,
    rowsQuery.isFetchingNextPage,
    rowsQuery.isError,
    rowsQuery.isFetchNextPageError,
    fetchMoreRows,
  ]);

  const invalidateRelatedCaches = useCallback(async (rowID: string) => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: tableKeys.ganttPrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.calendarPrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.boardPrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.timelinePrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.statsPrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.peekRowPrefix(table.id, rowID) }),
      queryClient.invalidateQueries({
        queryKey: tableKeys.all(table.id),
        predicate: ({ queryKey }) => {
          const matched = matchTableValuesQuery(queryKey);
          if (matched) return matched.ids.includes(rowID);
          return Boolean(matchTableSkeletonQuery(queryKey));
        },
      }),
    ]);
  }, [queryClient, table.id]);

  const commitBarPatch = useCallback(async (drag: ActiveDrag) => {
    if (!startField) return;
    const { set, expect } = buildGanttPatchValues({
      kind: drag.kind,
      preview: drag.preview,
      startField,
      endField,
      canWriteStart,
      canWriteEnd,
      rawStart: drag.rawStart,
      rawEnd: drag.rawEnd,
    });
    if (Object.keys(set).length === 0) return;

    setMutatingRowID(drag.rowID);
    setNotice(undefined);
    try {
      const receipt = await unwrapWorkspace<Receipt>(
        client.PATCH("/api/v1/workspace/tables/{id}/rows", {
          ...rawResponse,
          params: { path: { id: table.id } },
          headers: { "Idempotency-Key": requestID() },
          body: {
            ifDefinitionETag: table.definitionETag,
            updates: [{ row: drag.rowID, set, expect }],
          },
        }),
      );
      if (receipt.status !== "committed") {
        setNotice(receipt.error ? { code: receipt.error.code ?? "", message: receipt.error.message } : { key: "WriteFailed" });
      }
      await invalidateRelatedCaches(drag.rowID);
    } catch (error) {
      setNotice({ message: errorMessage(error) });
    } finally {
      setMutatingRowID(undefined);
    }
  }, [canWriteEnd, canWriteStart, endField, invalidateRelatedCaches, startField, table.definitionETag, table.id]);

  useEffect(() => {
    if (!activeDrag) return;
    const onPointerMove = (event: PointerEvent) => {
      const current = activeDragRef.current;
      if (!current) return;
      const deltaX = event.clientX - current.originClientX;
      const moved = current.moved || Math.abs(deltaX) >= 3;
      const deltaDays = deltaXToDays(deltaX, timeline.pxPerDay);
      const preview = computeGanttDragPreview(current.kind, current.origStartDay, current.origEndDay, deltaDays);
      setActiveDrag(prev => (prev ? { ...prev, moved, preview } : prev));
    };
    const onPointerUp = () => {
      const finished = activeDragRef.current;
      setActiveDrag(undefined);
      if (!finished) return;
      if (!finished.moved && finished.kind === "move") {
        onOpenRow(finished.rowID);
        return;
      }
      if (finished.preview.startDeltaDays !== 0 || finished.preview.endDeltaDays !== 0) {
        void commitBarPatch(finished);
      }
    };
    window.addEventListener("pointermove", onPointerMove);
    window.addEventListener("pointerup", onPointerUp);
    return () => {
      window.removeEventListener("pointermove", onPointerMove);
      window.removeEventListener("pointerup", onPointerUp);
    };
  }, [activeDrag?.rowID, activeDrag?.kind, commitBarPatch, onOpenRow, timeline.pxPerDay]);

  const handleQuickSchedule = async (row: Row) => {
    if (!canWriteStart || !startField) return;
    setMutatingRowID(row.rowID);
    setNotice(undefined);
    const setValues: Record<string, unknown> = {
      [startField.id]: buildScheduledDateValue(midpointDay, startField, "09:00:00"),
    };
    const expectMissing: string[] = [];
    const expectValues: Record<string, unknown> = {};
    if (row.values[startField.id] === undefined) expectMissing.push(startField.id);
    else expectValues[startField.id] = row.values[startField.id];

    if (endField && endField.id !== startField.id && canWriteEnd) {
      const endDay = addDaysToDayKey(midpointDay, 2);
      setValues[endField.id] = buildScheduledDateValue(endDay, endField, "18:00:00");
      if (row.values[endField.id] === undefined) expectMissing.push(endField.id);
      else expectValues[endField.id] = row.values[endField.id];
    }

    try {
      const receipt = await unwrapWorkspace<Receipt>(
        client.PATCH("/api/v1/workspace/tables/{id}/rows", {
          ...rawResponse,
          params: { path: { id: table.id } },
          headers: { "Idempotency-Key": requestID() },
          body: {
            ifDefinitionETag: table.definitionETag,
            updates: [{
              row: row.rowID,
              set: setValues,
              ...(Object.keys(expectValues).length > 0 ? { expect: expectValues } : {}),
              ...(expectMissing.length > 0 ? { expectMissing } : {}),
            }],
          },
        }),
      );
      if (receipt.status !== "committed") {
        setNotice(receipt.error ? { code: receipt.error.code ?? "", message: receipt.error.message } : { key: "WriteFailed" });
      }
      await invalidateRelatedCaches(row.rowID);
    } catch (error) {
      setNotice({ message: errorMessage(error) });
    } finally {
      setMutatingRowID(undefined);
    }
  };

  if (!startField) {
    return (
      <div role="alert" className="p-4 text-sm text-muted-foreground">
        {wt("RepairGanttDateHint")}
      </div>
    );
  }

  const handleScaleChange = (nextScale: GanttScale) => {
    needsRecenterRef.current = true;
    userScrolledRef.current = false;
    setScale(nextScale);
    onPersistPresentation?.({ ganttScale: nextScale });
  };

  const handleRowModeChange = (nextMode: GanttRowMode) => {
    setRowMode(nextMode);
    onPersistPresentation?.({ ganttRowMode: nextMode });
  };

  const renderedItems = virtualItems.length > 0
    ? virtualItems
    : entries.slice(0, 40).reduce<Array<{ index: number; start: number; size: number }>>((acc, entry, index) => {
      const prev = acc.at(-1);
      const start = prev ? prev.start + prev.size : 0;
      const size = entry.type === "group" ? GROUP_HEIGHT : ROW_HEIGHT;
      acc.push({ index, start, size });
      return acc;
    }, []);
  const fallbackHeight = renderedItems.at(-1) ? renderedItems.at(-1)!.start + renderedItems.at(-1)!.size : 0;
  const totalHeight = Math.max(rowVirtualizer.getTotalSize(), fallbackHeight, 200);

  const topbarTier: "full" | "medium" | "compact" = !toolbarPortalContainer || topbarWidth === 0 || topbarWidth >= 1160
    ? "full"
    : topbarWidth >= 760
      ? "medium"
      : "compact";

  const controlsBar = topbarTier === "compact" ? (
    <div className="flex shrink-0 items-center gap-1">
      <Popover>
        <PopoverTrigger asChild>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            data-gantt-compact-controls=""
            aria-label={wt("NewGanttView")}
            className="h-7 shrink-0 gap-1 px-2 text-xs font-medium text-muted-foreground hover:text-foreground whitespace-nowrap"
          >
            <span>{wt(scaleLabelKey(scale))}</span>
            <ChevronDown className="size-3 shrink-0" aria-hidden />
          </Button>
        </PopoverTrigger>
        <PopoverContent align="end" sideOffset={6} className="w-[260px] p-2.5">
          <div className="grid gap-2.5">
            <div role="group" aria-label={wt("NewGanttView")} className="grid grid-cols-5 gap-0.5 rounded-control border bg-muted/30 p-0.5">
              {SCALES.map(item => (
                <Button
                  key={item}
                  type="button"
                  size="sm"
                  variant={scale === item ? "secondary" : "ghost"}
                  aria-pressed={scale === item}
                  className="h-6 px-1 text-xs"
                  onClick={() => handleScaleChange(item)}
                >
                  {wt(scaleLabelKey(item))}
                </Button>
              ))}
            </div>
            <div role="group" aria-label={wt("GanttRowModeAll")} className="grid grid-cols-2 gap-0.5 rounded-control border bg-muted/30 p-0.5">
              <Button
                type="button"
                size="sm"
                variant={rowMode === "all_rows" ? "secondary" : "ghost"}
                aria-pressed={rowMode === "all_rows"}
                className="h-6 px-2 text-xs whitespace-nowrap"
                onClick={() => handleRowModeChange("all_rows")}
              >
                {wt("GanttRowModeAll")}
              </Button>
              <Button
                type="button"
                size="sm"
                variant={rowMode === "visible_horizon" ? "secondary" : "ghost"}
                aria-pressed={rowMode === "visible_horizon"}
                className="h-6 px-2 text-xs whitespace-nowrap"
                onClick={() => handleRowModeChange("visible_horizon")}
              >
                {wt("GanttRowModeVisible")}
              </Button>
            </div>
            <div className="flex items-center justify-between gap-2 pt-0.5">
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-6 px-2 text-xs whitespace-nowrap"
                onClick={() => scrollToX(todayX)}
              >
                {wt("TodayButton")}
              </Button>
              {rows.length > 0 && (
                <span data-testid="gantt-row-count" className="whitespace-nowrap text-xs text-muted-foreground tabular">
                  {`${rows.length} / ${Math.max(totalRowCount, rows.length)}`}
                </span>
              )}
            </div>
            {rowsQuery.hasNextPage && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                data-gantt-load-more=""
                disabled={rowsQuery.isFetchingNextPage}
                className="h-7 w-full text-xs whitespace-nowrap"
                onClick={() => void rowsQuery.fetchNextPage()}
              >
                {wt("LoadMoreCards")}
              </Button>
            )}
          </div>
        </PopoverContent>
      </Popover>
      <span aria-hidden="true" className="mx-0.5 h-4 w-px shrink-0 bg-border-subtle" />
    </div>
  ) : topbarTier === "medium" ? (
    <div className="flex shrink-0 flex-nowrap items-center gap-1">
      <div role="group" aria-label={wt("NewGanttView")} className="inline-flex shrink-0 rounded-control border bg-muted/30 p-0.5">
        {SCALES.map(item => (
          <Button
            key={item}
            type="button"
            size="sm"
            variant={scale === item ? "secondary" : "ghost"}
            aria-pressed={scale === item}
            className="h-6 px-1.5 text-xs"
            onClick={() => handleScaleChange(item)}
          >
            {wt(scaleLabelKey(item))}
          </Button>
        ))}
      </div>
      <Button
        type="button"
        size="sm"
        variant="ghost"
        className="h-6 shrink-0 px-1.5 text-xs whitespace-nowrap"
        onClick={() => scrollToX(todayX)}
      >
        {wt("TodayButton")}
      </Button>
      <Popover>
        <PopoverTrigger asChild>
          <Button
            type="button"
            size="icon-sm"
            variant="ghost"
            data-gantt-compact-controls=""
            aria-label={wt("GanttRowModeAll")}
            className="size-6 shrink-0 text-muted-foreground hover:text-foreground"
          >
            <ChevronDown className="size-3.5" aria-hidden />
          </Button>
        </PopoverTrigger>
        <PopoverContent align="end" sideOffset={6} className="w-[240px] p-2.5">
          <div className="grid gap-2">
            <div role="group" aria-label={wt("GanttRowModeAll")} className="grid grid-cols-2 gap-0.5 rounded-control border bg-muted/30 p-0.5">
              <Button
                type="button"
                size="sm"
                variant={rowMode === "all_rows" ? "secondary" : "ghost"}
                aria-pressed={rowMode === "all_rows"}
                className="h-6 px-2 text-xs whitespace-nowrap"
                onClick={() => handleRowModeChange("all_rows")}
              >
                {wt("GanttRowModeAll")}
              </Button>
              <Button
                type="button"
                size="sm"
                variant={rowMode === "visible_horizon" ? "secondary" : "ghost"}
                aria-pressed={rowMode === "visible_horizon"}
                className="h-6 px-2 text-xs whitespace-nowrap"
                onClick={() => handleRowModeChange("visible_horizon")}
              >
                {wt("GanttRowModeVisible")}
              </Button>
            </div>
            {rows.length > 0 && (
              <span data-testid="gantt-row-count" className="text-xs text-muted-foreground tabular">
                {`${rows.length} / ${Math.max(totalRowCount, rows.length)}`}
              </span>
            )}
            {rowsQuery.hasNextPage && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                data-gantt-load-more=""
                disabled={rowsQuery.isFetchingNextPage}
                className="h-7 w-full text-xs whitespace-nowrap"
                onClick={() => void rowsQuery.fetchNextPage()}
              >
                {wt("LoadMoreCards")}
              </Button>
            )}
          </div>
        </PopoverContent>
      </Popover>
      <span aria-hidden="true" className="mx-0.5 h-4 w-px shrink-0 bg-border-subtle" />
    </div>
  ) : (
    <div className={cn("flex shrink-0 items-center gap-1.5", toolbarPortalContainer ? "flex-nowrap" : "flex-wrap")}>
      <div role="group" aria-label={wt("NewGanttView")} className="inline-flex shrink-0 rounded-control border bg-muted/30 p-0.5">
        {SCALES.map(item => (
          <Button
            key={item}
            type="button"
            size="sm"
            variant={scale === item ? "secondary" : "ghost"}
            aria-pressed={scale === item}
            className="h-6 px-2 text-xs"
            onClick={() => handleScaleChange(item)}
          >
            {wt(scaleLabelKey(item))}
          </Button>
        ))}
      </div>

      <div role="group" aria-label={wt("GanttRowModeAll")} className="inline-flex shrink-0 rounded-control border bg-muted/30 p-0.5">
        <Button
          type="button"
          size="sm"
          variant={rowMode === "all_rows" ? "secondary" : "ghost"}
          aria-pressed={rowMode === "all_rows"}
          className="h-6 px-2 text-xs whitespace-nowrap"
          onClick={() => handleRowModeChange("all_rows")}
        >
          {wt("GanttRowModeAll")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant={rowMode === "visible_horizon" ? "secondary" : "ghost"}
          aria-pressed={rowMode === "visible_horizon"}
          className="h-6 px-2 text-xs whitespace-nowrap"
          onClick={() => handleRowModeChange("visible_horizon")}
        >
          {wt("GanttRowModeVisible")}
        </Button>
      </div>

      <Button
        type="button"
        size="sm"
        variant="ghost"
        className="h-6 shrink-0 px-2 text-xs whitespace-nowrap"
        onClick={() => scrollToX(todayX)}
      >
        {wt("TodayButton")}
      </Button>
      {rows.length > 0 && (
        <span data-testid="gantt-row-count" className="shrink-0 whitespace-nowrap text-xs text-muted-foreground tabular">
          {`${rows.length} / ${Math.max(totalRowCount, rows.length)}`}
        </span>
      )}
      {rowsQuery.hasNextPage && (
        <Button
          type="button"
          size="sm"
          variant="outline"
          data-gantt-load-more=""
          disabled={rowsQuery.isFetchingNextPage}
          className="h-6 shrink-0 px-2 text-xs whitespace-nowrap"
          onClick={() => void rowsQuery.fetchNextPage()}
        >
          {wt("LoadMoreCards")}
        </Button>
      )}
      {toolbarPortalContainer && <span aria-hidden="true" className="mx-0.5 h-4 w-px shrink-0 bg-border-subtle" />}
    </div>
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden" data-gantt-view="">
      {toolbarPortalContainer ? (
        createPortal(controlsBar, toolbarPortalContainer)
      ) : (
        <header className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b px-4 py-2 text-xs">
          {controlsBar}
        </header>
      )}

      {!readOnly && !canWriteStart && (
        <div className="flex shrink-0 items-center gap-1.5 border-b bg-muted/40 px-4 py-1 text-xs text-muted-foreground">
          <Lock className="size-3" aria-hidden />
          <span>{wt("CalendarReadOnlyDateHint")}</span>
        </div>
      )}

      {notice && (
        <div role="alert" className="shrink-0 border-b bg-destructive/5 px-4 py-1.5 text-xs text-destructive">
          {workspaceNoticeText(notice)}
        </div>
      )}

      {rowsQuery.error && (
        <div role="alert" className="m-4 flex shrink-0 items-center gap-2 rounded-card border border-destructive/30 bg-destructive/5 p-3 text-sm text-destructive">
          <span className="min-w-0 flex-1">{errorMessage(rowsQuery.error)}</span>
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => void (rowsQuery.isFetchNextPageError ? rowsQuery.fetchNextPage() : rowsQuery.refetch())}
          >
            {wt("Retry")}
          </Button>
        </div>
      )}

      <div
        ref={scrollContainerRef}
        data-gantt-scroll=""
        onScroll={event => {
          const nextLeft = Math.max(0, Math.min(maxScrollLeft, event.currentTarget.scrollLeft));
          if (programmaticScrollRef.current) {
            programmaticScrollRef.current = false;
          } else {
            userScrolledRef.current = true;
          }
          setScrollLeft(nextLeft);
        }}
        className="relative min-h-0 flex-1 overflow-auto select-none"
      >
        <div style={{ width: `${LEFT_PANE_WIDTH + timeline.totalWidth}px`, minHeight: `${HEADER_HEIGHT + totalHeight}px` }} className="relative">
          <div
            className="sticky top-0 z-20 flex border-b bg-background"
            style={{ height: `${HEADER_HEIGHT}px` }}
          >
            <div
              style={{ width: `${LEFT_PANE_WIDTH}px` }}
              className="sticky left-0 z-30 flex shrink-0 items-center border-r bg-background px-3 text-xs font-semibold text-muted-foreground"
            >
              {table.fields.find(f => f.id === table.primary)?.name ?? wt("Primary")}
            </div>
            <div className="relative flex-1 overflow-hidden">
              <div className="relative h-6 border-b bg-muted/20">
                {visibleUpperTicks.map(tick => (
                  <div
                    key={tick.key}
                    data-gantt-upper-tick={tick.key}
                    style={{ left: `${tick.left}px`, width: `${tick.width}px` }}
                    className="absolute inset-y-0 flex items-center border-r px-2 text-xs font-semibold text-foreground"
                  >
                    <span className="truncate">{tick.label}</span>
                  </div>
                ))}
              </div>
              <div className="relative h-6 bg-background">
                {visibleLowerTicks.map(tick => (
                  <div
                    key={tick.key}
                    data-gantt-lower-tick={tick.key}
                    style={{ left: `${tick.left}px`, width: `${tick.width}px` }}
                    className={cn(
                      "absolute inset-y-0 flex items-center justify-center border-r px-1 text-[11px] text-muted-foreground tabular",
                      tick.isWeekend && "bg-muted/35",
                    )}
                  >
                    <span className="truncate">{tick.label}</span>
                  </div>
                ))}
              </div>
            </div>
          </div>

          {rowsQuery.isPending && !rowsQuery.data ? (
            <p role="status" className="sticky left-0 p-4 text-sm text-muted-foreground">{wt("Loading")}</p>
          ) : entries.length === 0 ? (
              <div className="sticky left-0 flex w-full max-w-3xl items-center justify-center p-12 text-sm text-muted-foreground">
                {rowMode === "visible_horizon" ? wt("GanttNoScheduledRows") : wt("EmptyTable")}
              </div>
            ) : (
              <div className="relative flex" style={{ height: `${totalHeight}px` }}>
                <div
                  style={{ width: `${LEFT_PANE_WIDTH}px`, height: `${totalHeight}px` }}
                  className="sticky left-0 z-10 shrink-0 border-r bg-background"
                >
                  {renderedItems.map(vItem => {
                    const entry = entries[vItem.index];
                    if (!entry) return null;
                    if (entry.type === "group") {
                      return (
                        <button
                          key={`grp-left-${entry.groupID}`}
                          type="button"
                          data-gantt-group={entry.groupID}
                          aria-expanded={!entry.collapsed}
                          onClick={() => setCollapsedGroups(prev => ({ ...prev, [entry.groupID]: !prev[entry.groupID] }))}
                          style={{ top: `${vItem.start}px`, height: `${vItem.size}px` }}
                          className="absolute inset-x-0 flex items-center gap-1.5 border-b bg-muted/30 px-2.5 text-left text-xs font-medium hover:bg-muted/50"
                        >
                          {entry.collapsed ? <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" /> : <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />}
                          <span className={cn("inline-flex h-5 max-w-36 items-center truncate rounded-chip px-2 text-xs font-medium", entry.colorClass)}>
                            {entry.label}
                          </span>
                          <span className="ml-auto text-xs text-muted-foreground tabular">{entry.count}</span>
                        </button>
                      );
                    }
                    const title = rowTitle(table, entry.row, wt("Untitled"), refs);
                    return (
                      <div
                        key={`row-left-${entry.row.rowID}`}
                        data-gantt-row-title={entry.row.rowID}
                        style={{ top: `${vItem.start}px`, height: `${vItem.size}px` }}
                        className="absolute inset-x-0 flex items-center border-b px-3 text-xs hover:bg-muted/20"
                      >
                        <button
                          type="button"
                          onClick={() => onOpenRow(entry.row.rowID)}
                          className="min-w-0 flex-1 truncate text-left font-medium text-foreground hover:text-primary"
                        >
                          {title}
                        </button>
                      </div>
                    );
                  })}
                </div>

                <div className="relative flex-1" style={{ width: `${timeline.totalWidth}px`, height: `${totalHeight}px` }}>
                  <div className="pointer-events-none absolute inset-0">
                    {visibleLowerTicks.map(tick => (
                      <div
                        key={`grid-${tick.key}`}
                        style={{ left: `${tick.left}px`, width: `${tick.width}px` }}
                        className={cn("absolute inset-y-0 border-r border-border/40", tick.isWeekend && "bg-muted/15")}
                      />
                    ))}
                  </div>

                  <div
                    data-gantt-today-line=""
                    aria-label={wt("GanttTodayLine")}
                    style={{ left: `${todayX}px` }}
                    className="pointer-events-none absolute inset-y-0 z-10 w-0.5 bg-destructive"
                  >
                    <span className="absolute -top-0.5 -translate-x-1/2 whitespace-nowrap rounded-b-control bg-destructive px-1 py-0.5 text-[10px] font-semibold text-destructive-foreground">
                      {wt("GanttTodayLine")}
                    </span>
                  </div>

                  {renderedItems.map(vItem => {
                    const entry = entries[vItem.index];
                    if (!entry) return null;
                    if (entry.type === "group") {
                      return (
                        <div
                          key={`grp-track-${entry.groupID}`}
                          style={{ top: `${vItem.start}px`, height: `${vItem.size}px` }}
                          className="absolute inset-x-0 border-b bg-muted/20"
                        />
                      );
                    }
                    const row = entry.row;
                    const title = rowTitle(table, row, wt("Untitled"), refs);
                    const rawStart = row.values[startField.id];
                    const rawEnd = endField ? row.values[endField.id] : undefined;
                    const sDay = extractDayKey(rawStart, startField);
                    const eDay = endField ? extractDayKey(rawEnd, endField) : undefined;
                    const isDraggingThis = activeDrag?.rowID === row.rowID;
                    const displayStartDay = isDraggingThis ? activeDrag.preview.startDay : sDay;
                    const displayEndDay = isDraggingThis ? activeDrag.preview.endDay : eDay;
                    const bar = computeGanttBar(
                      displayStartDay,
                      displayEndDay,
                      Boolean(endField && (rawEnd != null || isDraggingThis)),
                      timeline.originDay,
                      timeline.pxPerDay,
                    );
                    const isMutating = mutatingRowID === row.rowID;
                    const barColor = resolveBarColor(row, colorSelectField);

                    if (bar.kind === "unscheduled") {
                      return (
                        <div
                          key={`track-${row.rowID}`}
                          data-gantt-track={row.rowID}
                          style={{ top: `${vItem.start}px`, height: `${vItem.size}px` }}
                          className="absolute inset-x-0 flex items-center border-b"
                        >
                          {rowMode === "all_rows" && canWriteStart && (
                            <div style={{ left: `${clampedScrollLeft + 16}px` }} className="absolute">
                              <Button
                                type="button"
                                size="sm"
                                variant="ghost"
                                disabled={isMutating}
                                data-gantt-schedule={row.rowID}
                                className="h-6 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
                                onClick={() => void handleQuickSchedule(row)}
                              >
                                <CalendarPlus className="size-3" aria-hidden />
                                <span>{wt("GanttScheduleNow")}</span>
                              </Button>
                            </div>
                          )}
                        </div>
                      );
                    }

                    const status = barViewportStatus(bar, clampedScrollLeft, effectiveViewportWidth);
                    const canMove = canWriteStart && (!endField || rawEnd == null || canWriteEnd);
                    const canResizeStart = Boolean(canWriteStart && rawStart != null && bar.kind === "bar");
                    const canResizeEnd = Boolean(endField && canWriteEnd && rawEnd != null && bar.kind === "bar");

                    const startDrag = (kind: GanttDragKind, event: React.PointerEvent) => {
                      event.stopPropagation();
                      if (kind === "move" && !canMove) {
                        onOpenRow(row.rowID);
                        return;
                      }
                      if (kind === "resize-start" && !canResizeStart) return;
                      if (kind === "resize-end" && !canResizeEnd) return;
                      setActiveDrag({
                        rowID: row.rowID,
                        kind,
                        originClientX: event.clientX,
                        moved: false,
                        origStartDay: bar.startDay,
                        origEndDay: bar.endDay,
                        rawStart,
                        rawEnd,
                        preview: {
                          startDay: bar.startDay,
                          endDay: bar.endDay,
                          startDeltaDays: 0,
                          endDeltaDays: 0,
                        },
                      });
                    };

                    return (
                      <div
                        key={`track-${row.rowID}`}
                        data-gantt-track={row.rowID}
                        style={{ top: `${vItem.start}px`, height: `${vItem.size}px` }}
                        className="absolute inset-x-0 flex items-center border-b"
                      >
                        <div
                          role="button"
                          tabIndex={0}
                          data-gantt-bar={row.rowID}
                          data-gantt-kind={bar.kind}
                          aria-label={`${title} (${bar.startDay}${bar.endDay !== bar.startDay ? ` – ${bar.endDay}` : ""})`}
                          onPointerDown={event => startDrag("move", event)}
                          onKeyDown={event => {
                            if (event.key === "Enter" || event.key === " ") {
                              event.preventDefault();
                              onOpenRow(row.rowID);
                            }
                          }}
                          style={{ left: `${bar.left}px`, width: `${bar.width}px` }}
                          className={cn(
                            "group/bar absolute flex h-6 items-center rounded-control border px-2 text-xs font-medium shadow-2xs transition-shadow hover:shadow-sm",
                            barColor,
                            canMove ? "cursor-grab active:cursor-grabbing" : "cursor-pointer",
                            (isMutating || isDraggingThis) && "ring-2 ring-primary/50",
                          )}
                        >
                          {canResizeStart && (
                            <span
                              role="slider"
                              aria-label={wt("GanttResizeStart")}
                              aria-valuenow={0}
                              data-gantt-resize="start"
                              onPointerDown={event => startDrag("resize-start", event)}
                              className="absolute inset-y-0 left-0 w-2 cursor-ew-resize rounded-l-control hover:bg-foreground/20"
                            />
                          )}
                          <span className="min-w-0 flex-1 truncate">{title}</span>
                          {canResizeEnd && (
                            <span
                              role="slider"
                              aria-label={wt("GanttResizeEnd")}
                              aria-valuenow={0}
                              data-gantt-resize="end"
                              onPointerDown={event => startDrag("resize-end", event)}
                              className="absolute inset-y-0 right-0 w-2 cursor-ew-resize rounded-r-control hover:bg-foreground/20"
                            />
                          )}
                          {isDraggingThis && (
                            <span
                              data-gantt-drag-tooltip=""
                              className="pointer-events-none absolute -top-6 left-1/2 z-30 -translate-x-1/2 whitespace-nowrap rounded-control border bg-popover px-1.5 py-0.5 text-[11px] font-medium text-popover-foreground shadow-sm tabular"
                            >
                              {bar.startDay === bar.endDay ? bar.startDay : `${bar.startDay} → ${bar.endDay}`}
                            </span>
                          )}
                        </div>

                        {rowMode === "all_rows" && status === "left" && (
                          <button
                            type="button"
                            data-gantt-jump="left"
                            style={{ left: `${clampedScrollLeft + 8}px` }}
                            onClick={() => scrollToX(bar.left)}
                            className="absolute z-10 rounded-pill border bg-background/95 px-2 py-0.5 text-[11px] font-medium text-primary shadow-xs hover:bg-primary-soft"
                          >
                            {wt("GanttJumpLeft")}
                          </button>
                        )}
                        {rowMode === "all_rows" && status === "right" && (
                          <button
                            type="button"
                            data-gantt-jump="right"
                            style={{ left: `${clampedScrollLeft + Math.max(80, effectiveViewportWidth - 84)}px` }}
                            onClick={() => scrollToX(bar.left)}
                            className="absolute z-10 rounded-pill border bg-background/95 px-2 py-0.5 text-[11px] font-medium text-primary shadow-xs hover:bg-primary-soft"
                          >
                            {wt("GanttJumpRight")}
                          </button>
                        )}
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
          </div>
        </div>
    </div>
  );
}
