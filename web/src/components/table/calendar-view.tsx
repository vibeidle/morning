import { useEffect, useMemo, useState } from "react";
import { createPortal } from "react-dom";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { CalendarDays, ChevronLeft, ChevronRight, Lock, PanelRight, Plus, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, errorMessage, type Schemas } from "@/lib/api";
import { cn } from "@/lib/utils";
import { requestID, type Receipt } from "@/lib/workspace";
import { combineTableFilters, resolveOptionColorIndex, type LayoutPatch } from "@/lib/workspace-fields";
import { mergeWorkspaceRefs } from "@/lib/workspace-refs";
import { inlineWritable, readRowsWindow, rowTitle, type FieldInfo, type Row, type Table, type View } from "@/lib/workspace-rows";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { tableText as wt, workspaceLocale, workspaceNoticeText, type WorkspaceNotice } from "@/locales/workspace";
import {
  buildScheduledDateValue,
  computeCalendarWindow,
  diffDayKeys,
  extractDayKey,
  extractTimeLabel,
  packWeekEvents,
  shiftCalendarAnchor,
  shiftDateValueByDays,
  todayDayKey,
  type CalendarEventInput,
  type CalendarMode,
} from "./calendar-layout";
import { optionClasses } from "./editor-ui";
import type { ViewPresentationPatch } from "./view-session";
import { matchTableSkeletonQuery, matchTableValuesQuery, tableKeys, useSyncTableOptionsRev } from "./window";

type TableFilter = Schemas["http.TableFilterInput"];

const CALENDAR_DRAG_MIME = "application/x-morning-calendar-event";
const MAX_VISIBLE_MONTH_LANES = 3;
const MAX_AUTO_CALENDAR_PAGES = 4;
const EMPTY_ROWS: Row[] = [];

function dedupeRows(pages: readonly { items: Row[] }[] | undefined): Row[] {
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
}

type CalendarDragPayload =
  | { kind: "scheduled"; rowID: string; sourceDay: string }
  | { kind: "undated"; rowID: string };

function isCalendarDrag(dt: DataTransfer | null | undefined): boolean {
  if (!dt?.types) return false;
  return Array.from(dt.types).includes(CALENDAR_DRAG_MIME);
}

function formatPeriodTitle(mode: CalendarMode, anchorDay: string, days: string[], locale: string): string {
  const anchor = new Date(`${anchorDay}T00:00:00Z`);
  if (mode === "month") {
    return new Intl.DateTimeFormat(locale, { year: "numeric", month: "long", timeZone: "UTC" }).format(anchor);
  }
  if (mode === "day") {
    return new Intl.DateTimeFormat(locale, { year: "numeric", month: "long", day: "numeric", weekday: "short", timeZone: "UTC" }).format(anchor);
  }
  const start = new Date(`${days[0]}T00:00:00Z`);
  const end = new Date(`${days[days.length - 1]}T00:00:00Z`);
  const fmt = new Intl.DateTimeFormat(locale, { month: "short", day: "numeric", timeZone: "UTC" });
  return `${fmt.format(start)} – ${fmt.format(end)}, ${start.getUTCFullYear()}`;
}

function weekdayHeaders(days: string[], locale: string): string[] {
  const fmt = new Intl.DateTimeFormat(locale, { weekday: "short", timeZone: "UTC" });
  return days.map(day => fmt.format(new Date(`${day}T00:00:00Z`)));
}

function resolveColorClass(row: Row, selectField?: FieldInfo): string {
  if (!selectField) return "bg-primary-soft text-primary border-primary/20";
  const val = row.values[selectField.id];
  if (typeof val !== "string") return "bg-primary-soft text-primary border-primary/20";
  const optIndex = selectField.config.options?.findIndex(item => item.id === val) ?? -1;
  const opt = optIndex >= 0 ? selectField.config.options![optIndex] : undefined;
  if (!opt) return "bg-primary-soft text-primary border-primary/20";
  const idx = resolveOptionColorIndex(opt, optIndex);
  return optionClasses[idx];
}

/**
 * CalendarView renders Month, Week, and Day schedules backed by a single /rows/window
 * dateRange overlap query (zero generate_series), greedy multi-day span lane packing,
 * an undated sidebar with drag-to-schedule, HH:mm:ss-preserving drag-to-reschedule,
 * quick record creation per day, and RecordOpenPage integration.
 */
export function CalendarView({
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
  const [mode, setMode] = useState<CalendarMode>(
    (view.view.calendarMode as CalendarMode | undefined) ?? "month",
  );
  const [anchorDay, setAnchorDay] = useState<string>(() => initialAnchorDay ?? todayDayKey());
  const [undatedOpen, setUndatedOpen] = useState(false);
  const [moreDay, setMoreDay] = useState<string>();
  const [dragOverDay, setDragOverDay] = useState<string>();
  const [dragging, setDragging] = useState<CalendarDragPayload>();
  const [mutatingRowID, setMutatingRowID] = useState<string>();
  const [creatingDay, setCreatingDay] = useState<string>();
  const [notice, setNotice] = useState<WorkspaceNotice>();

  useEffect(() => {
    const next = (view.view.calendarMode as CalendarMode | undefined) ?? "month";
    setMode(next);
  }, [view.view.id, view.view.calendarMode]);

  const dateFields = useMemo(
    () => table.fields.filter(field => ["date", "createdAt", "updatedAt"].includes(field.kind)),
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

  const colorSelectField = useMemo(
    () => table.fields.find(field => field.kind === "select" && !field.config.multiple),
    [table.fields],
  );

  const canReschedule = Boolean(!readOnly && startField && inlineWritable(startField));
  const today = useMemo(() => todayDayKey(startField?.config.timezone || undefined), [startField?.config.timezone]);
  const windowSpec = useMemo(() => computeCalendarWindow(mode, anchorDay), [mode, anchorDay]);
  const fetchWindowSpec = useMemo(() => computeCalendarWindow("month", anchorDay), [anchorDay]);

  const queryFieldIDs = useMemo(() => {
    const ids = new Set<string>();
    if (table.primary) ids.add(table.primary);
    if (startField) ids.add(startField.id);
    if (endField) ids.add(endField.id);
    if (colorSelectField) ids.add(colorSelectField.id);
    return [...ids];
  }, [table.primary, startField, endField, colorSelectField]);

  const filterKey = useMemo(() => JSON.stringify(filter ?? null), [filter]);
  const sortKey = useMemo(() => JSON.stringify(view.view.sort), [view.view.sort]);

  const useDateOnlyBounds = Boolean(
    startField?.kind === "date"
    && !startField.config.withTime
    && (!endField || (endField.kind === "date" && !endField.config.withTime)),
  );
  const rangeFrom = useDateOnlyBounds ? fetchWindowSpec.fromDay : fetchWindowSpec.fromISO;
  const rangeTo = useDateOnlyBounds ? fetchWindowSpec.toDay : fetchWindowSpec.toISO;
  const rangeKey = `${startField?.id ?? ""}|${endField?.id ?? ""}|${rangeFrom}|${rangeTo}`;

  const eventsQuery = useInfiniteQuery({
    queryKey: tableKeys.calendarWindow(table.id, view.queryRev, rangeKey, filterKey, sortKey, table.definitionETag),
    enabled: Boolean(startField),
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      readRowsWindow(
        table,
        undefined,
        {
          ...(filter ? { filter } : {}),
          ...(view.view.sort.length ? { sort: view.view.sort } : {}),
          fields: queryFieldIDs,
          dateRange: {
            startField: startField!.id,
            ...(endField ? { endField: endField.id } : {}),
            from: rangeFrom,
            to: rangeTo,
            includeUndated: false,
          },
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

  const loadedEventPages = eventsQuery.data?.pages.length ?? 0;
  const fetchMoreEvents = eventsQuery.fetchNextPage;
  useEffect(() => {
    if (
      eventsQuery.hasNextPage
      && !eventsQuery.isFetchingNextPage
      && !eventsQuery.isError
      && !eventsQuery.isFetchNextPageError
      && loadedEventPages > 0
      && loadedEventPages < MAX_AUTO_CALENDAR_PAGES
    ) {
      void fetchMoreEvents();
    }
  }, [eventsQuery.hasNextPage, eventsQuery.isFetchingNextPage, eventsQuery.isError, eventsQuery.isFetchNextPageError, loadedEventPages, fetchMoreEvents]);

  const undatedFilter = useMemo<TableFilter | undefined>(() => {
    if (!startField) return undefined;
    const emptyPredicate: TableFilter = endField && endField.id !== startField.id
      ? { op: "and", args: [{ field: startField.id, op: "isEmpty" }, { field: endField.id, op: "isEmpty" }] }
      : { field: startField.id, op: "isEmpty" };
    return combineTableFilters(filter, emptyPredicate);
  }, [filter, startField, endField]);

  const undatedQuery = useInfiniteQuery({
    queryKey: tableKeys.calendarUndated(
      table.id,
      view.queryRev,
      `${startField?.id ?? ""}|${endField?.id ?? ""}`,
      filterKey,
      table.definitionETag,
    ),
    enabled: Boolean(startField && undatedFilter),
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      readRowsWindow(
        table,
        undefined,
        {
          filter: undatedFilter,
          fields: queryFieldIDs,
          offset: pageParam,
          limit: 200,
          includeCount: pageParam === 0,
          includeRefs: true,
        },
        signal,
      ),
    getNextPageParam: lastPage => (lastPage.hasMore ? (lastPage.nextOffset ?? (lastPage.offset ?? 0) + lastPage.items.length) : undefined),
    retry: false,
    refetchOnWindowFocus: false,
  });

  const syncPages = useMemo(
    () => [...(eventsQuery.data?.pages ?? []), ...(undatedQuery.data?.pages ?? [])],
    [eventsQuery.data?.pages, undatedQuery.data?.pages],
  );
  useSyncTableOptionsRev(table, syncPages);

  const scheduledRows = useMemo(() => dedupeRows(eventsQuery.data?.pages), [eventsQuery.data?.pages]);
  const scheduledRefs = useMemo(
    () => mergeWorkspaceRefs(...(eventsQuery.data?.pages.map(page => page.refs) ?? [])),
    [eventsQuery.data?.pages],
  );
  const undatedRows = useMemo(() => dedupeRows(undatedQuery.data?.pages), [undatedQuery.data?.pages]);
  const undatedRefs = useMemo(
    () => mergeWorkspaceRefs(...(undatedQuery.data?.pages.map(page => page.refs) ?? [])),
    [undatedQuery.data?.pages],
  );

  const calendarRowIDs = useMemo(() => {
    const seen = new Set<string>();
    const ids: string[] = [];
    for (const row of scheduledRows) {
      if (!seen.has(row.rowID)) {
        seen.add(row.rowID);
        ids.push(row.rowID);
      }
    }
    for (const row of undatedRows) {
      if (!seen.has(row.rowID)) {
        seen.add(row.rowID);
        ids.push(row.rowID);
      }
    }
    return ids;
  }, [scheduledRows, undatedRows]);

  useEffect(() => {
    onRowIDsChange?.(calendarRowIDs);
  }, [calendarRowIDs, onRowIDsChange]);

  const calendarTotalCount = useMemo(() => {
    if (!eventsQuery.data && !undatedQuery.data) return undefined;
    const scheduledTotal = eventsQuery.data?.pages[0]?.total ?? scheduledRows.length;
    const undatedTotal = undatedQuery.data?.pages[0]?.total ?? undatedRows.length;
    return scheduledTotal + undatedTotal;
  }, [eventsQuery.data, scheduledRows.length, undatedQuery.data, undatedRows.length]);

  useEffect(() => {
    onTotalCountChange?.(calendarTotalCount);
  }, [calendarTotalCount, onTotalCountChange]);

  const scheduledRowsByID = useMemo(() => {
    const map = new Map<string, Row>();
    for (const row of scheduledRows) map.set(row.rowID, row);
    return map;
  }, [scheduledRows]);

  const undatedRowsByID = useMemo(() => {
    const map = new Map<string, Row>();
    for (const row of undatedRows) map.set(row.rowID, row);
    return map;
  }, [undatedRows]);

  const calendarEvents = useMemo<CalendarEventInput[]>(() => {
    if (!startField) return [];
    const out: CalendarEventInput[] = [];
    for (const row of scheduledRows) {
      const rawStart = row.values[startField.id];
      const rawEnd = endField ? row.values[endField.id] : undefined;
      const sDay = extractDayKey(rawStart, startField);
      const eDay = endField ? extractDayKey(rawEnd, endField) : undefined;
      if (!sDay && !eDay) continue;
      const effStart = sDay ?? eDay!;
      const effEnd = eDay && (!sDay || eDay >= sDay) ? eDay : effStart;
      out.push({
        rowID: row.rowID,
        title: rowTitle(table, row, wt("Untitled"), scheduledRefs),
        startDay: effStart,
        endDay: effEnd,
        rawStart,
        rawEnd,
        colorClass: resolveColorClass(row, colorSelectField),
        timeLabel: extractTimeLabel(rawStart, startField),
      });
    }
    return out;
  }, [colorSelectField, endField, scheduledRefs, scheduledRows, startField, table]);

  const packedWeeks = useMemo(
    () => windowSpec.weeks.map(weekDays => packWeekEvents(weekDays, calendarEvents, mode === "month" ? MAX_VISIBLE_MONTH_LANES : 50)),
    [calendarEvents, mode, windowSpec.weeks],
  );

  const invalidateRelatedCaches = async (rowID?: string) => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: tableKeys.calendarPrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.ganttPrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.boardPrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.timelinePrefix(table.id) }),
      queryClient.invalidateQueries({ queryKey: tableKeys.statsPrefix(table.id) }),
      ...(rowID ? [queryClient.invalidateQueries({ queryKey: tableKeys.peekRowPrefix(table.id, rowID) })] : []),
      queryClient.invalidateQueries({
        queryKey: tableKeys.all(table.id),
        predicate: ({ queryKey }) => {
          const matched = matchTableValuesQuery(queryKey);
          if (matched) return !rowID || matched.ids.includes(rowID);
          return Boolean(matchTableSkeletonQuery(queryKey));
        },
      }),
    ]);
  };

  const handleModeChange = (nextMode: CalendarMode) => {
    setMode(nextMode);
    setMoreDay(undefined);
    onPersistPresentation?.({ calendarMode: nextMode });
  };

  const handleDropOnDay = async (payload: CalendarDragPayload, targetDay: string) => {
    if (!canReschedule || !startField) return;
    setNotice(undefined);
    setMutatingRowID(payload.rowID);

    const setValues: Record<string, unknown> = {};
    const expectValues: Record<string, unknown> = {};
    const expectMissing: string[] = [];

    if (payload.kind === "undated") {
      const row = undatedRowsByID.get(payload.rowID);
      if (!row) {
        setMutatingRowID(undefined);
        return;
      }
      setValues[startField.id] = buildScheduledDateValue(targetDay, startField, "09:00:00");
      if (row.values[startField.id] === undefined) expectMissing.push(startField.id);
      else expectValues[startField.id] = row.values[startField.id];

      if (endField && endField.id !== startField.id && inlineWritable(endField)) {
        setValues[endField.id] = buildScheduledDateValue(targetDay, endField, "10:00:00");
        if (row.values[endField.id] === undefined) expectMissing.push(endField.id);
        else expectValues[endField.id] = row.values[endField.id];
      }
    } else {
      const deltaDays = diffDayKeys(payload.sourceDay, targetDay);
      if (deltaDays === 0) {
        setMutatingRowID(undefined);
        return;
      }
      const row = scheduledRowsByID.get(payload.rowID);
      if (!row) {
        setMutatingRowID(undefined);
        return;
      }
      const rawStart = row.values[startField.id];
      if (rawStart !== undefined && rawStart !== null) {
        const shiftedStart = shiftDateValueByDays(rawStart, deltaDays, startField);
        if (shiftedStart) {
          setValues[startField.id] = shiftedStart;
          expectValues[startField.id] = rawStart;
        }
      }
      if (endField && endField.id !== startField.id && inlineWritable(endField)) {
        const rawEnd = row.values[endField.id];
        if (rawEnd !== undefined && rawEnd !== null) {
          const shiftedEnd = shiftDateValueByDays(rawEnd, deltaDays, endField);
          if (shiftedEnd) {
            setValues[endField.id] = shiftedEnd;
            expectValues[endField.id] = rawEnd;
          }
        }
      }
      if (Object.keys(setValues).length === 0) {
        setMutatingRowID(undefined);
        return;
      }
    }

    const update: Schemas["http.TableCellUpdate"] = {
      row: payload.rowID,
      set: setValues,
      ...(Object.keys(expectValues).length > 0 ? { expect: expectValues } : {}),
      ...(expectMissing.length > 0 ? { expectMissing } : {}),
    };

    try {
      const receipt = await unwrapWorkspace<Receipt>(
        client.PATCH("/api/v1/workspace/tables/{id}/rows", {
          ...rawResponse,
          params: { path: { id: table.id } },
          headers: { "Idempotency-Key": requestID() },
          body: { ifDefinitionETag: table.definitionETag, updates: [update] },
        }),
      );
      if (receipt.status !== "committed") {
        setNotice(receipt.error ? { code: receipt.error.code ?? "", message: receipt.error.message } : { key: "WriteFailed" });
      }
      await invalidateRelatedCaches(payload.rowID);
    } catch (error) {
      setNotice({ message: errorMessage(error) });
    } finally {
      setMutatingRowID(undefined);
      setDragging(undefined);
      setDragOverDay(undefined);
    }
  };

  const handleQuickCreateOnDay = async (dayKey: string) => {
    if (!canReschedule || !startField || creatingDay) return;
    setCreatingDay(dayKey);
    setNotice(undefined);
    const values: Record<string, unknown> = {
      [startField.id]: buildScheduledDateValue(dayKey, startField, "09:00:00"),
    };
    if (endField && endField.id !== startField.id && inlineWritable(endField)) {
      values[endField.id] = buildScheduledDateValue(dayKey, endField, "10:00:00");
    }
    try {
      const receipt = await unwrapWorkspace<Receipt>(
        client.POST("/api/v1/workspace/tables/{id}/rows", {
          ...rawResponse,
          params: { path: { id: table.id } },
          headers: { "Idempotency-Key": requestID() },
          body: { ifDefinitionETag: table.definitionETag, rows: [values] },
        }),
      );
      if (receipt.status !== "committed") {
        setNotice(receipt.error ? { code: receipt.error.code ?? "", message: receipt.error.message } : { key: "WriteFailed" });
      } else {
        const createdID = receipt.items?.[0]?.rowID;
        await invalidateRelatedCaches(createdID);
        if (createdID) onOpenRow(createdID);
      }
    } catch (error) {
      setNotice({ message: errorMessage(error) });
    } finally {
      setCreatingDay(undefined);
    }
  };

  if (!startField) {
    return (
      <div role="alert" className="p-4 text-sm text-muted-foreground">
        {wt("RepairCalendarDateHint")}
      </div>
    );
  }

  const periodTitle = formatPeriodTitle(mode, windowSpec.anchorDay, windowSpec.days, locale);
  const undatedCount = undatedQuery.data?.pages[0]?.total ?? undatedRows.length;
  const activeMonthPrefix = windowSpec.anchorDay.slice(0, 7);
  const headers = mode === "day" ? weekdayHeaders([windowSpec.anchorDay], locale) : weekdayHeaders(windowSpec.weeks[0], locale);

  const renderDropHandlers = (dayKey: string) => ({
    onDragOver: (event: React.DragEvent) => {
      if (!canReschedule || !isCalendarDrag(event.dataTransfer)) return;
      event.preventDefault();
      event.dataTransfer.dropEffect = "move";
      if (dragOverDay !== dayKey) setDragOverDay(dayKey);
    },
    onDragLeave: (event: React.DragEvent) => {
      if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
        setDragOverDay(prev => (prev === dayKey ? undefined : prev));
      }
    },
    onDrop: (event: React.DragEvent) => {
      setDragOverDay(undefined);
      if (!canReschedule || !isCalendarDrag(event.dataTransfer)) return;
      event.preventDefault();
      let payload: CalendarDragPayload | undefined;
      try {
        const raw = event.dataTransfer.getData(CALENDAR_DRAG_MIME);
        if (raw) payload = JSON.parse(raw) as CalendarDragPayload;
      } catch {
        payload = undefined;
      }
      if (!payload) payload = dragging;
      if (payload) void handleDropOnDay(payload, dayKey);
    },
  });

  const controlsBar = (
    <div className="flex shrink-0 flex-nowrap items-center gap-1.5">
      <div className="flex shrink-0 items-center gap-1">
        <div role="group" aria-label={wt("NewCalendarView")} className="inline-flex shrink-0 rounded-control border bg-muted/30 p-0.5">
          {(["month", "week", "day"] as const).map(item => (
            <Button
              key={item}
              type="button"
              size="sm"
              variant={mode === item ? "secondary" : "ghost"}
              aria-pressed={mode === item}
              className="h-6 px-2 text-xs"
              onClick={() => handleModeChange(item)}
            >
              {wt(item === "month" ? "CalendarModeMonth" : item === "week" ? "CalendarModeWeek" : "CalendarModeDay")}
            </Button>
          ))}
        </div>
        <div className="inline-flex shrink-0 items-center gap-0.5">
          <Button
            type="button"
            size="icon-sm"
            variant="ghost"
            aria-label={wt("CalendarPrevPeriod")}
            className="size-6"
            onClick={() => setAnchorDay(cur => shiftCalendarAnchor(mode, cur, -1))}
          >
            <ChevronLeft className="size-3.5" />
          </Button>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            className="h-6 px-2 text-xs"
            onClick={() => setAnchorDay(today)}
          >
            {wt("TodayButton")}
          </Button>
          <Button
            type="button"
            size="icon-sm"
            variant="ghost"
            aria-label={wt("CalendarNextPeriod")}
            className="size-6"
            onClick={() => setAnchorDay(cur => shiftCalendarAnchor(mode, cur, 1))}
          >
            <ChevronRight className="size-3.5" />
          </Button>
        </div>
        <span className="whitespace-nowrap px-1 text-xs font-semibold text-foreground" data-calendar-period-title="">
          {periodTitle}
        </span>
      </div>

      <div className="flex shrink-0 items-center gap-1">
        {eventsQuery.hasNextPage && (
          <Button
            type="button"
            size="sm"
            variant="outline"
            data-calendar-load-more=""
            disabled={eventsQuery.isFetchingNextPage}
            className="h-6 text-xs"
            onClick={() => void eventsQuery.fetchNextPage()}
          >
            {wt("LoadMoreCards")}
          </Button>
        )}
        <Button
          type="button"
          size="sm"
          variant={undatedOpen ? "secondary" : "ghost"}
          aria-expanded={undatedOpen}
          className="h-6 gap-1 px-2 text-xs whitespace-nowrap"
          onClick={() => setUndatedOpen(open => !open)}
        >
          <PanelRight className="size-3.5 shrink-0" aria-hidden />
          <span>{formatMessage(wt("CalendarUndatedCount"), { n: undatedCount })}</span>
        </Button>
      </div>
      {toolbarPortalContainer && <span aria-hidden="true" className="mx-0.5 h-4 w-px shrink-0 bg-border-subtle" />}
    </div>
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden" data-calendar-view="">
      {toolbarPortalContainer ? (
        createPortal(controlsBar, toolbarPortalContainer)
      ) : (
        <header className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b px-4 py-2 text-xs">
          {controlsBar}
        </header>
      )}

      {!readOnly && !canReschedule && (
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

      <div className="flex min-h-0 flex-1 overflow-hidden">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
          {eventsQuery.isPending ? (
            <p role="status" className="p-4 text-sm text-muted-foreground">{wt("Loading")}</p>
          ) : eventsQuery.error ? (
            <div role="alert" className="m-4 flex items-center gap-2 rounded-card border border-destructive/30 bg-destructive/5 p-3 text-sm text-destructive">
              <span className="min-w-0 flex-1">{errorMessage(eventsQuery.error)}</span>
              <Button type="button" size="sm" variant="outline" onClick={() => void eventsQuery.refetch()}>{wt("Retry")}</Button>
            </div>
          ) : mode === "day" ? (
            <div
              data-calendar-day={windowSpec.anchorDay}
              {...renderDropHandlers(windowSpec.anchorDay)}
              className={cn(
                "flex min-h-full flex-1 flex-col gap-2 p-4 transition-colors",
                dragOverDay === windowSpec.anchorDay && "bg-primary-soft/30",
              )}
            >
              <div className="flex items-center justify-between border-b pb-2">
                <div className="flex items-center gap-2">
                  <CalendarDays className="size-4 text-primary" aria-hidden />
                  <span className="text-sm font-semibold">{headers[0]} · {windowSpec.anchorDay}</span>
                </div>
                {canReschedule && (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={creatingDay === windowSpec.anchorDay}
                    aria-label={formatMessage(wt("CalendarAddRecordOnDay"), { day: windowSpec.anchorDay })}
                    onClick={() => void handleQuickCreateOnDay(windowSpec.anchorDay)}
                  >
                    <Plus className="size-3.5" />
                    {wt("New")}
                  </Button>
                )}
              </div>
              {packedWeeks[0]?.eventsByCol[0]?.length ? (
                <div className="space-y-2">
                  {packedWeeks[0].eventsByCol[0].map(ev => (
                    <article
                      key={ev.rowID}
                      data-calendar-event={ev.rowID}
                      draggable={canReschedule && mutatingRowID !== ev.rowID}
                      onDragStart={event => {
                        if (!canReschedule) return;
                        const payload: CalendarDragPayload = { kind: "scheduled", rowID: ev.rowID, sourceDay: ev.startDay };
                        event.dataTransfer.setData(CALENDAR_DRAG_MIME, JSON.stringify(payload));
                        event.dataTransfer.effectAllowed = "move";
                        setDragging(payload);
                      }}
                      onDragEnd={() => { setDragging(undefined); setDragOverDay(undefined); }}
                      className={cn(
                        "flex items-center justify-between gap-2 rounded-card border px-3 py-2 text-sm shadow-xs transition-colors hover:border-primary/50",
                        ev.colorClass,
                        mutatingRowID === ev.rowID && "opacity-60",
                      )}
                    >
                      <button
                        type="button"
                        onClick={() => onOpenRow(ev.rowID)}
                        className="min-w-0 flex-1 text-left font-medium hover:underline"
                      >
                        {ev.timeLabel ? <span className="mr-2 tabular opacity-80">{ev.timeLabel}</span> : null}
                        <span>{ev.title}</span>
                      </button>
                      <span className="shrink-0 text-xs tabular opacity-80">
                        {ev.startDay === ev.endDay ? ev.startDay : `${ev.startDay} → ${ev.endDay}`}
                      </span>
                    </article>
                  ))}
                </div>
              ) : (
                <p className="py-12 text-center text-sm text-muted-foreground">{wt("NoCardsInLane")}</p>
              )}
            </div>
          ) : (
            <div className="flex min-h-full min-w-[700px] flex-1 flex-col">
              <div className="grid shrink-0 grid-cols-7 border-b bg-muted/20 text-xs font-medium text-muted-foreground">
                {headers.map((label, idx) => (
                  <div key={`${label}-${idx}`} className="border-r px-2 py-1.5 last:border-r-0">
                    {label}
                  </div>
                ))}
              </div>
              <div className="flex min-h-0 flex-1 flex-col divide-y">
                {packedWeeks.map((week, weekIdx) => (
                  <div
                    key={week.days[0]}
                    data-calendar-week={weekIdx}
                    className={cn("relative flex flex-col", mode === "month" ? "min-h-[120px] flex-1" : "min-h-[320px] flex-1")}
                  >
                    <div className="grid flex-1 grid-cols-7 divide-x">
                      {week.days.map((dayKey, colIdx) => {
                        const isToday = dayKey === today;
                        const isOutsideMonth = mode === "month" && !dayKey.startsWith(activeMonthPrefix);
                        const dayNum = Number(dayKey.slice(8, 10));
                        const hiddenCount = week.hiddenCounts[colIdx] ?? 0;
                        return (
                          <div
                            key={dayKey}
                            data-calendar-day={dayKey}
                            {...renderDropHandlers(dayKey)}
                            className={cn(
                              "group relative flex flex-col p-1 transition-colors",
                              isOutsideMonth && "bg-muted/20 text-muted-foreground",
                              dragOverDay === dayKey && "bg-primary-soft/40 ring-1 ring-inset ring-primary",
                            )}
                          >
                            <div className="flex items-center justify-between gap-1 px-1 pb-1">
                              <span
                                className={cn(
                                  "inline-flex size-6 items-center justify-center rounded-full text-xs font-medium tabular",
                                  isToday && "bg-primary text-primary-foreground",
                                )}
                              >
                                {dayNum}
                              </span>
                              {canReschedule && (
                                <button
                                  type="button"
                                  aria-label={formatMessage(wt("CalendarAddRecordOnDay"), { day: dayKey })}
                                  title={formatMessage(wt("CalendarAddRecordOnDay"), { day: dayKey })}
                                  disabled={creatingDay === dayKey}
                                  onClick={() => void handleQuickCreateOnDay(dayKey)}
                                  className="inline-flex size-5 items-center justify-center rounded-control text-muted-foreground opacity-0 transition-opacity hover:bg-hover hover:text-foreground focus-visible:opacity-100 group-hover:opacity-100"
                                >
                                  <Plus className="size-3" />
                                </button>
                              )}
                            </div>

                            <div
                              className="flex-1"
                              style={{ minHeight: `${Math.max(1, week.laneCount) * 24 + 4}px` }}
                            />

                            {hiddenCount > 0 && (
                              <Popover
                                open={moreDay === dayKey}
                                onOpenChange={open => setMoreDay(open ? dayKey : undefined)}
                              >
                                <PopoverTrigger asChild>
                                  <button
                                    type="button"
                                    data-calendar-more={dayKey}
                                    className="mt-0.5 self-start rounded-control px-1.5 py-0.5 text-xs font-medium text-primary hover:bg-primary-soft/60"
                                  >
                                    {formatMessage(wt("CalendarMoreEvents"), { n: hiddenCount })}
                                  </button>
                                </PopoverTrigger>
                                <PopoverContent
                                  align="start"
                                  sideOffset={4}
                                  aria-label={dayKey}
                                  data-calendar-more-popover={dayKey}
                                  className="w-72 p-3"
                                >
                                  <div className="mb-2 flex items-center justify-between border-b pb-1.5 text-xs font-semibold">
                                    <span className="tabular">{dayKey}</span>
                                    <Button
                                      type="button"
                                      size="icon-sm"
                                      variant="ghost"
                                      aria-label={wt("Close")}
                                      className="size-6"
                                      onClick={() => setMoreDay(undefined)}
                                    >
                                      <X className="size-3.5" />
                                    </Button>
                                  </div>
                                  <div className="max-h-60 space-y-1 overflow-y-auto">
                                    {(week.eventsByCol[colIdx] ?? []).map(ev => (
                                      <button
                                        key={ev.rowID}
                                        type="button"
                                        onClick={() => {
                                          setMoreDay(undefined);
                                          onOpenRow(ev.rowID);
                                        }}
                                        className={cn(
                                          "flex w-full items-center gap-1.5 truncate rounded-control border px-2 py-1 text-left text-xs font-medium",
                                          ev.colorClass,
                                        )}
                                      >
                                        {ev.timeLabel && <span className="shrink-0 tabular opacity-75">{ev.timeLabel}</span>}
                                        <span className="truncate">{ev.title}</span>
                                      </button>
                                    ))}
                                  </div>
                                </PopoverContent>
                              </Popover>
                            )}
                          </div>
                        );
                      })}
                    </div>

                    <div
                      className="pointer-events-none absolute inset-x-0 top-8 grid grid-cols-7 gap-y-1 px-0.5"
                      style={{ gridAutoRows: "22px" }}
                    >
                      {week.visibleSegments.map(seg => {
                        const isMutating = mutatingRowID === seg.event.rowID;
                        return (
                          <button
                            key={`${seg.event.rowID}-${week.days[seg.colStart]}`}
                            type="button"
                            data-calendar-event={seg.event.rowID}
                            data-calendar-lane={seg.lane}
                            draggable={canReschedule && !isMutating}
                            onDragStart={event => {
                              if (!canReschedule) return;
                              const payload: CalendarDragPayload = {
                                kind: "scheduled",
                                rowID: seg.event.rowID,
                                sourceDay: week.days[seg.colStart],
                              };
                              event.dataTransfer.setData(CALENDAR_DRAG_MIME, JSON.stringify(payload));
                              event.dataTransfer.effectAllowed = "move";
                              setDragging(payload);
                            }}
                            onDragEnd={() => { setDragging(undefined); setDragOverDay(undefined); }}
                            onClick={() => onOpenRow(seg.event.rowID)}
                            style={{
                              gridColumn: `${seg.colStart + 1} / ${seg.colEnd + 2}`,
                              gridRow: `${seg.lane + 1}`,
                            }}
                            className={cn(
                              "pointer-events-auto mx-0.5 flex h-[22px] min-w-0 items-center gap-1 truncate border px-1.5 text-left text-xs font-medium shadow-2xs transition-opacity hover:brightness-95",
                              seg.continuesLeft ? "rounded-l-none border-l-0" : "rounded-l-control",
                              seg.continuesRight ? "rounded-r-none border-r-0" : "rounded-r-control",
                              seg.event.colorClass,
                              isMutating && "opacity-50",
                              canReschedule && "cursor-grab active:cursor-grabbing",
                            )}
                          >
                            {seg.event.timeLabel && !seg.continuesLeft && (
                              <span className="shrink-0 tabular opacity-75">{seg.event.timeLabel}</span>
                            )}
                            <span className="min-w-0 truncate">{seg.event.title}</span>
                          </button>
                        );
                      })}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>

        {undatedOpen && (
          <aside
            aria-label={wt("CalendarUndated")}
            data-calendar-undated-sidebar=""
            className="flex w-64 shrink-0 flex-col border-l bg-muted/15"
          >
            <header className="flex shrink-0 items-center justify-between border-b px-3 py-2 text-xs font-semibold">
              <span>{formatMessage(wt("CalendarUndatedCount"), { n: undatedCount })}</span>
              <Button type="button" size="icon-sm" variant="ghost" aria-label={wt("Close")} className="size-6" onClick={() => setUndatedOpen(false)}>
                <X className="size-3.5" />
              </Button>
            </header>
            <p className="border-b px-3 py-1.5 text-xs text-muted-foreground">{wt("CalendarUndatedHint")}</p>
            <div className="min-h-0 flex-1 space-y-1.5 overflow-y-auto p-2">
              {undatedQuery.isPending ? (
                <p role="status" className="px-1 py-2 text-xs text-muted-foreground">{wt("Loading")}</p>
              ) : undatedRows.length === 0 ? (
                <p className="px-2 py-4 text-center text-xs text-muted-foreground">{wt("CalendarUndatedEmpty")}</p>
              ) : (
                undatedRows.map(row => {
                  const title = rowTitle(table, row, wt("Untitled"), undatedRefs);
                  return (
                    <article
                      key={row.rowID}
                      data-calendar-undated-card={row.rowID}
                      draggable={canReschedule && mutatingRowID !== row.rowID}
                      onDragStart={event => {
                        if (!canReschedule) return;
                        const payload: CalendarDragPayload = { kind: "undated", rowID: row.rowID };
                        event.dataTransfer.setData(CALENDAR_DRAG_MIME, JSON.stringify(payload));
                        event.dataTransfer.effectAllowed = "move";
                        setDragging(payload);
                      }}
                      onDragEnd={() => { setDragging(undefined); setDragOverDay(undefined); }}
                      className={cn(
                        "rounded-control border bg-card px-2.5 py-2 text-xs shadow-2xs transition-colors hover:border-primary/40",
                        canReschedule && "cursor-grab active:cursor-grabbing",
                        mutatingRowID === row.rowID && "opacity-50",
                      )}
                    >
                      <button
                        type="button"
                        onClick={() => onOpenRow(row.rowID)}
                        className="block w-full truncate text-left font-medium text-foreground hover:text-primary"
                      >
                        {title}
                      </button>
                    </article>
                  );
                })
              )}
              {undatedQuery.hasNextPage && (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  data-calendar-undated-load-more=""
                  className="w-full"
                  disabled={undatedQuery.isFetchingNextPage}
                  onClick={() => void undatedQuery.fetchNextPage()}
                >
                  {wt("LoadMoreCards")}
                </Button>
              )}
            </div>
          </aside>
        )}
      </div>
    </div>
  );
}
