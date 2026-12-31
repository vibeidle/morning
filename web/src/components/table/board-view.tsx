import { useCallback, useEffect, useMemo, useState } from "react";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowRightLeft, Calendar, Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuTrigger } from "@/components/ui/menu";
import { client, errorMessage, type Schemas } from "@/lib/api";
import { cn } from "@/lib/utils";
import { requestID, type Receipt } from "@/lib/workspace";
import { combineTableFilters, resolveOptionColorIndex } from "@/lib/workspace-fields";
import { afterCursor, useWorkspacePages } from "@/lib/workspace-listing";
import { mergeWorkspaceRefs, type WorkspaceRefs } from "@/lib/workspace-refs";
import { readRows, readRowsWindow, readRowsWindowOrLegacy, readStats, rowTitle, type FieldInfo, type Row, type Table, type View } from "@/lib/workspace-rows";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { useLocale } from "@/locales/runtime";
import { tableText as wt, workspaceNoticeText, type WorkspaceNotice } from "@/locales/workspace";
import { attachmentIDs } from "./attachment-cell";
import { displayCellValue } from "./cell-surface";
import { dateDraft } from "./date";
import { optionClasses, OptionChip } from "./editor-ui";
import type { ReferenceCaption } from "./machine";
import { dedupeMessageReferences, IdentityStack, MessageCount } from "./reference-summary";
import { referenceCaptions, referenceIDs } from "./references";
import type { ViewPresentationPatch } from "./view-session";
import { matchTableSkeletonQuery, matchTableValuesQuery, tableKeys, useSyncTableOptionsRev } from "./window";

type TableFilter = Schemas["http.TableFilterInput"];

const UNSET_LANE_ID = "__unset__";
const BOARD_CARD_MIME = "application/x-morning-board-card";
const BOARD_WINDOW_LIMIT = 200;
const BOARD_LANE_PAGE_LIMIT = 50;

function isBoardCardDrag(dataTransfer: DataTransfer | null | undefined): boolean {
  if (!dataTransfer?.types) return false;
  return Array.from(dataTransfer.types).includes(BOARD_CARD_MIME);
}

type LaneSpec = {
  id: string;
  optionID: string | undefined;
  label: string;
  colorClass: string;
  filter: TableFilter;
};

type DragPayload = {
  rowID: string;
  fromOptionID: string | undefined;
};

function resolveBoardCover(
  row: Row,
  coverFieldID: string | undefined,
  refs: WorkspaceRefs,
): { url: string; alt: string } | undefined {
  if (!coverFieldID) return undefined;
  const ids = attachmentIDs(row.values[coverFieldID]);
  for (const id of ids) {
    const ref = refs.attachments?.[id];
    if (!ref || ref.status === "missing") continue;
    const isSvg = ref.ext === "svg" || ref.mimeType === "image/svg+xml";
    if (ref.kind !== "image" || isSvg) continue;
    const baseThumb = ref.thumbUrl
      ? (/[?&]w=\d+/.test(ref.thumbUrl) ? ref.thumbUrl.replace(/([?&])w=\d+/, "$1w=384") : ref.thumbUrl)
      : ref.url
        ? `${ref.url}${ref.url.includes("?") ? "&" : "?"}w=384`
        : `/files/${encodeURIComponent(id)}?w=384`;
    return { url: baseThumb, alt: ref.name || id };
  }
  return undefined;
}

function formatShortBoardDate(field: FieldInfo, value: unknown): string {
  const { day } = dateDraft(field, value);
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day);
  if (match) {
    const [, year, month, date] = match;
    if (Number(year) === new Date().getFullYear()) {
      return `${month}/${date}`;
    }
    return `${year}/${month}/${date}`;
  }
  return displayCellValue(field, value);
}

function BoardCard({
  table,
  row,
  refs,
  groupField,
  coverFieldID,
  lanes,
  currentLaneID,
  chipFields,
  messageFields,
  summaryField,
  moving,
  readOnly,
  onOpenRow,
  onMoveRow,
  onDragStart,
  onDragEnd,
}: {
  table: Table;
  row: Row;
  refs: WorkspaceRefs;
  groupField: FieldInfo;
  coverFieldID?: string;
  lanes: LaneSpec[];
  currentLaneID: string;
  chipFields: FieldInfo[];
  messageFields: FieldInfo[];
  summaryField?: FieldInfo;
  moving: boolean;
  readOnly: boolean;
  onOpenRow: (rowID: string) => void;
  onMoveRow: (row: Row, targetOptionID: string | undefined) => void;
  onDragStart: (payload: DragPayload) => void;
  onDragEnd: () => void;
}) {
  const title = rowTitle(table, row, wt("Untitled"), refs);
  const summaryRaw = summaryField ? row.values[summaryField.id] : undefined;
  const summaryText = typeof summaryRaw === "string" ? summaryRaw.replace(/\s+/g, " ").trim() : "";
  const currentOptionID = currentLaneID === UNSET_LANE_ID ? undefined : currentLaneID;
  const moveTargets = lanes.filter(lane => lane.id !== currentLaneID);
  const cover = resolveBoardCover(row, coverFieldID, refs);
  const [coverFailedURL, setCoverFailedURL] = useState<string>();
  const showCover = Boolean(cover && coverFailedURL !== cover.url);

  const optionPills: Array<{ key: string; field: FieldInfo; optionID: string }> = [];
  let dateLabelText = "";
  let primaryIdentityField: FieldInfo | undefined;
  const identityCaptions: ReferenceCaption[] = [];
  const seenIdentityIDs = new Set<string>();

  for (const field of chipFields) {
    const value = row.values[field.id];
    if (value == null || value === "" || (Array.isArray(value) && value.length === 0)) continue;
    if (field.kind === "select" && typeof value === "string") {
      optionPills.push({ key: `${field.id}:${value}`, field, optionID: value });
    } else if (field.kind === "multiSelect" && Array.isArray(value)) {
      for (const id of value) {
        if (typeof id === "string" && id) {
          optionPills.push({ key: `${field.id}:${id}`, field, optionID: id });
        }
      }
    } else if (field.kind === "date" && !dateLabelText) {
      dateLabelText = formatShortBoardDate(field, value);
    } else if (field.kind === "identity") {
      const ids = referenceIDs(field, value);
      if (ids.length > 0) {
        if (!primaryIdentityField) primaryIdentityField = field;
        for (const caption of referenceCaptions(field, ids, refs)) {
          if (!seenIdentityIDs.has(caption.id)) {
            seenIdentityIDs.add(caption.id);
            identityCaptions.push(caption);
          }
        }
      }
    }
  }

  const shownOptions = optionPills.slice(0, 3);
  const extraOptionCount = optionPills.length - shownOptions.length;

  const rawMessageURIs: string[] = [];
  for (const field of messageFields) {
    for (const id of referenceIDs(field, row.values[field.id])) {
      rawMessageURIs.push(id);
    }
  }
  const mergedMessageURIs = dedupeMessageReferences(rawMessageURIs);
  const hasFooterMeta = Boolean(dateLabelText || mergedMessageURIs.length > 0 || (primaryIdentityField && identityCaptions.length > 0));

  return (
    <article
      draggable={!readOnly && !moving}
      onDragStart={event => {
        if (readOnly || moving) return;
        const payload: DragPayload = { rowID: row.rowID, fromOptionID: currentOptionID };
        event.dataTransfer.setData(BOARD_CARD_MIME, JSON.stringify(payload));
        event.dataTransfer.effectAllowed = "move";
        onDragStart(payload);
      }}
      onDragEnd={onDragEnd}
      data-board-card={row.rowID}
      className={cn(
        "group overflow-hidden rounded-card border border-border-subtle bg-card text-sm shadow-xs transition-colors hover:border-border hover:bg-card",
        !readOnly && !moving && "cursor-grab active:cursor-grabbing",
        moving && "opacity-60",
      )}
    >
      {showCover && cover && (
        <div
          data-board-cover={row.rowID}
          className="aspect-video w-full overflow-hidden border-b border-border-subtle bg-muted"
          onClick={() => onOpenRow(row.rowID)}
        >
          <img
            src={cover.url}
            alt={cover.alt}
            loading="lazy"
            className="h-full w-full object-cover"
            onError={() => setCoverFailedURL(cover.url)}
          />
        </div>
      )}
      <div className="p-2.5">
        <div className="flex items-start gap-1">
          <button
            type="button"
            onClick={() => onOpenRow(row.rowID)}
            className="min-w-0 flex-1 text-left text-[13px] leading-[1.4] font-medium text-foreground hover:text-primary focus-visible:underline"
          >
            <span className="line-clamp-2 break-words">{title}</span>
          </button>
          {!readOnly && groupField.writable && moveTargets.length > 0 && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  type="button"
                  size="icon-sm"
                  variant="ghost"
                  disabled={moving}
                  aria-label={`${wt("MoveToLane")} · ${title}`}
                  title={wt("MoveToLane")}
                  className="size-6 shrink-0 text-muted-foreground opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100"
                  onClick={event => event.stopPropagation()}
                >
                  <ArrowRightLeft className="size-3.5" aria-hidden />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuLabel>{wt("MoveToLane")}</DropdownMenuLabel>
                {moveTargets.map(target => (
                  <DropdownMenuItem
                    key={target.id}
                    disabled={moving}
                    onSelect={() => onMoveRow(row, target.optionID)}
                  >
                    {target.label}
                  </DropdownMenuItem>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>

        {summaryText && (
          <p className="mt-1 line-clamp-2 text-xs leading-[1.45] text-muted-foreground">
            {summaryText}
          </p>
        )}

        {shownOptions.length > 0 && (
          <div className="mt-2 flex flex-wrap items-center gap-1">
            {shownOptions.map((pill) => (
              <OptionChip key={pill.key} field={pill.field} id={pill.optionID} />
            ))}
            {extraOptionCount > 0 && (
              <span className="shrink-0 text-[11px] font-medium text-muted-foreground tabular">
                +{extraOptionCount}
              </span>
            )}
          </div>
        )}

        {hasFooterMeta && (
          <div
            data-board-card-meta=""
            className="mt-2 flex h-5 items-center justify-between gap-2 text-[11px] text-muted-foreground"
            onClick={event => event.stopPropagation()}
          >
            <div className="flex min-w-0 items-center gap-2">
              {dateLabelText && (
                <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-[11px] text-muted-foreground tabular">
                  <Calendar className="size-3 shrink-0" aria-hidden />
                  <span>{dateLabelText}</span>
                </span>
              )}
              {mergedMessageURIs.length > 0 && (
                <MessageCount uris={mergedMessageURIs} refs={refs} variant="board" />
              )}
            </div>
            {primaryIdentityField && identityCaptions.length > 0 && (
              <div className="ml-auto shrink-0">
                <IdentityStack
                  field={primaryIdentityField}
                  captions={identityCaptions}
                  refs={refs}
                  variant="board"
                  maxAvatars={3}
                />
              </div>
            )}
          </div>
        )}
      </div>
    </article>
  );
}

function BoardLaneShell({
  table,
  groupField,
  coverFieldID,
  lane,
  lanes,
  rows,
  refs,
  total,
  loading,
  error,
  hasMore,
  loadingMore,
  onRetry,
  onLoadMore,
  chipFields,
  messageFields,
  summaryField,
  movingRowID,
  readOnly,
  dragging,
  onOpenRow,
  onMoveRow,
  onDragStart,
  onDragEnd,
  onDropOnLane,
  onCreateInLane,
}: {
  table: Table;
  groupField: FieldInfo;
  coverFieldID?: string;
  lane: LaneSpec;
  lanes: LaneSpec[];
  rows: Row[];
  refs: WorkspaceRefs;
  total: number;
  loading: boolean;
  error?: unknown;
  hasMore: boolean;
  loadingMore: boolean;
  onRetry: () => void;
  onLoadMore: () => void;
  chipFields: FieldInfo[];
  messageFields: FieldInfo[];
  summaryField?: FieldInfo;
  movingRowID?: string;
  readOnly: boolean;
  dragging?: DragPayload;
  onOpenRow: (rowID: string) => void;
  onMoveRow: (row: Row, targetOptionID: string | undefined) => void;
  onDragStart: (payload: DragPayload) => void;
  onDragEnd: () => void;
  onDropOnLane: (payload: DragPayload, targetLane: LaneSpec) => void;
  onCreateInLane?: (initialValues: Record<string, unknown>) => void;
}) {
  const [dragOver, setDragOver] = useState(false);

  return (
    <section
      aria-label={lane.label}
      data-board-lane={lane.id}
      onDragOver={event => {
        if (readOnly || !groupField.writable || !isBoardCardDrag(event.dataTransfer)) return;
        event.preventDefault();
        event.dataTransfer.dropEffect = "move";
        if (!dragOver) setDragOver(true);
      }}
      onDragLeave={event => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
          setDragOver(false);
        }
      }}
      onDrop={event => {
        setDragOver(false);
        if (readOnly || !groupField.writable || !isBoardCardDrag(event.dataTransfer)) return;
        event.preventDefault();
        let payload: DragPayload | undefined;
        try {
          const raw = event.dataTransfer.getData(BOARD_CARD_MIME);
          if (raw) payload = JSON.parse(raw) as DragPayload;
        } catch {
          payload = undefined;
        }
        if (!payload) payload = dragging;
        if (payload) onDropOnLane(payload, lane);
      }}
      className={cn(
        "flex h-full w-[264px] shrink-0 flex-col rounded-card bg-sidebar transition-colors",
        dragOver && "ring-2 ring-primary/50 bg-primary-soft/40",
      )}
    >
      <header className="flex shrink-0 items-center justify-between gap-2 px-2.5 pt-2.5 pb-1.5">
        <span className={cn("inline-flex h-5 max-w-48 items-center truncate rounded-chip px-2 text-xs font-medium", lane.colorClass)}>
          {lane.label}
        </span>
        <span data-board-lane-count={lane.id} className="text-xs font-medium text-muted-foreground tabular">{total}</span>
      </header>

      <div className="min-h-0 flex-1 space-y-2 overflow-y-auto p-2">
        {loading && rows.length === 0 ? (
          <p role="status" className="px-1 py-2 text-xs text-muted-foreground">{wt("Loading")}</p>
        ) : error && rows.length === 0 ? (
          <div role="alert" data-board-lane-error={lane.id} className="space-y-1.5 rounded-control border border-destructive/30 bg-destructive/5 p-2 text-xs text-destructive">
            <p>{errorMessage(error)}</p>
            <Button type="button" size="sm" variant="outline" onClick={onRetry}>{wt("Retry")}</Button>
          </div>
        ) : rows.length === 0 ? (
          <p className="px-1 py-4 text-center text-xs text-faint">{wt("NoCardsInLane")}</p>
        ) : (
          <>
            {rows.map(row => (
              <BoardCard
                key={row.rowID}
                table={table}
                row={row}
                refs={refs}
                groupField={groupField}
                coverFieldID={coverFieldID}
                lanes={lanes}
                currentLaneID={lane.id}
                chipFields={chipFields}
                messageFields={messageFields}
                summaryField={summaryField}
                moving={movingRowID === row.rowID}
                readOnly={readOnly}
                onOpenRow={onOpenRow}
                onMoveRow={onMoveRow}
                onDragStart={onDragStart}
                onDragEnd={onDragEnd}
              />
            ))}
            {error && (
              <div role="alert" data-board-lane-error={lane.id} className="space-y-1.5 rounded-control border border-destructive/30 bg-destructive/5 p-2 text-xs text-destructive">
                <p>{errorMessage(error)}</p>
                <Button type="button" size="sm" variant="outline" onClick={onRetry}>{wt("Retry")}</Button>
              </div>
            )}
          </>
        )}
        {hasMore && !error && (
          <Button
            type="button"
            size="sm"
            variant="ghost"
            className="w-full"
            disabled={loadingMore}
            onClick={onLoadMore}
          >
            {wt("LoadMoreCards")}
          </Button>
        )}
      </div>
      {!readOnly && groupField.writable && onCreateInLane && (
        <div className="shrink-0 border-t border-border/50 p-1.5">
          <Button
            type="button"
            size="sm"
            variant="ghost"
            data-board-add-card={lane.id}
            aria-label={`${wt("BoardAddCard")} · ${lane.label}`}
            className="h-7 w-full justify-start gap-1.5 px-2 text-xs text-muted-foreground hover:text-foreground"
            onClick={() => onCreateInLane(lane.optionID ? { [groupField.id]: lane.optionID } : {})}
          >
            <Plus className="size-3.5" aria-hidden />
            <span>{wt("BoardAddCard")}</span>
          </Button>
        </div>
      )}
    </section>
  );
}

function BoardLane({
  table,
  view,
  groupField,
  coverFieldID,
  lane,
  lanes,
  isLegacyMode,
  boardFilterKey,
  sortKey,
  fieldsKey,
  baseRows,
  batchRefs,
  batchIsSuccess,
  batchPending,
  batchError,
  batchHasMore,
  countsIsSuccess,
  statsCount,
  onBatchRetry,
  onLaneRowIDsChange,
  cardFieldIDs,
  chipFields,
  messageFields,
  summaryField,
  movingRowID,
  readOnly,
  dragging,
  onOpenRow,
  onMoveRow,
  onDragStart,
  onDragEnd,
  onDropOnLane,
  onCreateInLane,
}: {
  table: Table;
  view: View;
  groupField: FieldInfo;
  coverFieldID?: string;
  lane: LaneSpec;
  lanes: LaneSpec[];
  isLegacyMode: boolean;
  boardFilterKey: string;
  sortKey: string;
  fieldsKey: string;
  baseRows: Row[];
  batchRefs?: WorkspaceRefs;
  batchIsSuccess: boolean;
  batchPending: boolean;
  batchError?: unknown;
  batchHasMore: boolean;
  countsIsSuccess: boolean;
  statsCount?: number;
  onBatchRetry: () => void;
  onLaneRowIDsChange: (laneID: string, rowIDs: string[]) => void;
  cardFieldIDs: string[];
  chipFields: FieldInfo[];
  messageFields: FieldInfo[];
  summaryField?: FieldInfo;
  movingRowID?: string;
  readOnly: boolean;
  dragging?: DragPayload;
  onOpenRow: (rowID: string) => void;
  onMoveRow: (row: Row, targetOptionID: string | undefined) => void;
  onDragStart: (payload: DragPayload) => void;
  onDragEnd: () => void;
  onDropOnLane: (payload: DragPayload, targetLane: LaneSpec) => void;
  onCreateInLane?: (initialValues: Record<string, unknown>) => void;
}) {
  const laneFilterKey = useMemo(() => JSON.stringify(lane.filter), [lane.filter]);
  const [pagination, setPagination] = useState<{ scope: string; page0Target: number }>();
  const scopeKey = `${table.id}|${view.queryRev}|${boardFilterKey}|${sortKey}|${table.definitionETag}`;
  const activePagination = pagination?.scope === scopeKey ? pagination : undefined;

  useEffect(() => {
    if (isLegacyMode || !batchIsSuccess || !countsIsSuccess) return;
    if ((statsCount ?? 0) > 0 && baseRows.length === 0 && !activePagination) {
      setPagination({ scope: scopeKey, page0Target: BOARD_LANE_PAGE_LIMIT });
    }
  }, [activePagination, baseRows.length, batchIsSuccess, countsIsSuccess, isLegacyMode, scopeKey, statsCount]);

  const lanePagesQuery = useInfiniteQuery({
    queryKey: [
      ...tableKeys.boardPrefix(table.id),
      "lane-pages",
      view.queryRev,
      lane.id,
      boardFilterKey,
      sortKey,
      fieldsKey,
      table.definitionETag,
      activePagination?.page0Target ?? 0,
    ] as const,
    enabled: !isLegacyMode && Boolean(activePagination),
    initialPageParam: 0,
    queryFn: async ({ pageParam, signal }) => {
      if (pageParam > 0) {
        return readRowsWindow(
          table,
          undefined,
          {
            filter: lane.filter,
            ...(view.view.sort.length ? { sort: view.view.sort } : {}),
            fields: cardFieldIDs,
            offset: pageParam,
            limit: BOARD_LANE_PAGE_LIMIT,
            includeRefs: true,
          },
          signal,
        );
      }
      const target = Math.max(BOARD_LANE_PAGE_LIMIT, activePagination?.page0Target ?? BOARD_LANE_PAGE_LIMIT);
      let cursor = 0;
      const accumulated: Row[] = [];
      const seen = new Set<string>();
      let mergedPageRefs: WorkspaceRefs = {};
      let lastWin = await readRowsWindow(
        table,
        undefined,
        {
          filter: lane.filter,
          ...(view.view.sort.length ? { sort: view.view.sort } : {}),
          fields: cardFieldIDs,
          offset: cursor,
          limit: BOARD_LANE_PAGE_LIMIT,
          includeRefs: true,
        },
        signal,
      );
      for (const row of lastWin.items) {
        if (!seen.has(row.rowID)) {
          seen.add(row.rowID);
          accumulated.push(row);
        }
      }
      mergedPageRefs = mergeWorkspaceRefs(mergedPageRefs, lastWin.refs);
      let nextCursor = lastWin.nextOffset ?? cursor + lastWin.items.length;
      while (target > BOARD_LANE_PAGE_LIMIT && accumulated.length < target && lastWin.hasMore && nextCursor > cursor) {
        cursor = nextCursor;
        lastWin = await readRowsWindow(
          table,
          undefined,
          {
            filter: lane.filter,
            ...(view.view.sort.length ? { sort: view.view.sort } : {}),
            fields: cardFieldIDs,
            offset: cursor,
            limit: BOARD_LANE_PAGE_LIMIT,
            includeRefs: true,
          },
          signal,
        );
        for (const row of lastWin.items) {
          if (!seen.has(row.rowID)) {
            seen.add(row.rowID);
            accumulated.push(row);
          }
        }
        mergedPageRefs = mergeWorkspaceRefs(mergedPageRefs, lastWin.refs);
        nextCursor = lastWin.nextOffset ?? cursor + lastWin.items.length;
      }
      return {
        ...lastWin,
        items: accumulated,
        refs: mergedPageRefs,
        offset: 0,
        nextOffset: nextCursor,
        hasMore: Boolean(lastWin.hasMore && nextCursor > cursor),
      };
    },
    getNextPageParam: (lastPage, _allPages, lastPageParam) => {
      if (!lastPage.hasMore) return undefined;
      const computed = lastPage.nextOffset ?? lastPageParam + lastPage.items.length;
      return computed > lastPageParam ? computed : undefined;
    },
    retry: false,
    refetchOnWindowFocus: false,
  });
  useSyncTableOptionsRev(table, !isLegacyMode && activePagination ? lanePagesQuery.data?.pages : undefined);

  const legacyQuery = useWorkspacePages(
    tableKeys.boardLane(table.id, view.queryRev, lane.id, laneFilterKey, sortKey, table.definitionETag),
    (after, signal) =>
      readRows(
        table,
        undefined,
        {
          filter: lane.filter,
          ...(view.view.sort.length ? { sort: view.view.sort } : {}),
          fields: cardFieldIDs,
          limit: BOARD_LANE_PAGE_LIMIT,
          includeCount: after === undefined,
          after,
        },
        signal,
      ),
    afterCursor,
    { enabled: isLegacyMode, gcTime: undefined, refetchOnWindowFocus: false },
  );
  useSyncTableOptionsRev(table, isLegacyMode ? legacyQuery.data?.pages : undefined);

  const legacyRows = useMemo(() => legacyQuery.data?.pages.flatMap(page => page.items) ?? [], [legacyQuery.data]);
  const legacyRefs = useMemo(() => mergeWorkspaceRefs(...(legacyQuery.data?.pages.map(page => page.refs) ?? [])), [legacyQuery.data]);
  const legacyTotal = legacyQuery.data?.pages[0]?.total ?? legacyRows.length;

  const { mergedRows, mergedRefs } = useMemo(() => {
    if (activePagination && lanePagesQuery.data) {
      const pages = lanePagesQuery.data.pages;
      const seen = new Set<string>();
      const ordered: Row[] = [];
      for (const page of pages) {
        for (const row of page.items) {
          if (seen.has(row.rowID)) continue;
          seen.add(row.rowID);
          ordered.push(row);
        }
      }
      return {
        mergedRows: ordered,
        mergedRefs: mergeWorkspaceRefs(...pages.map(page => page.refs)),
      };
    }
    return {
      mergedRows: baseRows,
      mergedRefs: batchRefs ?? {},
    };
  }, [activePagination, baseRows, batchRefs, lanePagesQuery.data]);

  const activeRows = isLegacyMode ? legacyRows : mergedRows;
  const activeRowIDs = useMemo(() => activeRows.map(row => row.rowID), [activeRows]);
  useEffect(() => {
    onLaneRowIDsChange(lane.id, activeRowIDs);
  }, [activeRowIDs, lane.id, onLaneRowIDsChange]);
  useEffect(() => () => onLaneRowIDsChange(lane.id, []), [lane.id, onLaneRowIDsChange]);

  const windowTotal = statsCount !== undefined ? statsCount : mergedRows.length;
  const needsInitialBackfill =
    !isLegacyMode &&
    batchIsSuccess &&
    countsIsSuccess &&
    (statsCount ?? 0) > 0 &&
    mergedRows.length === 0 &&
    !lanePagesQuery.error &&
    (!activePagination || lanePagesQuery.isPending || lanePagesQuery.isFetching);
  const windowError = batchError ?? (activePagination ? lanePagesQuery.error : undefined);
  const windowHasMore = activePagination
    ? lanePagesQuery.data
      ? Boolean(lanePagesQuery.hasNextPage)
      : Boolean(statsCount !== undefined ? mergedRows.length < statsCount : batchHasMore)
    : Boolean(batchHasMore && windowTotal > mergedRows.length);

  const handleWindowLoadMore = () => {
    if (!activePagination) {
      setPagination({ scope: scopeKey, page0Target: baseRows.length + BOARD_LANE_PAGE_LIMIT });
      return;
    }
    if (!lanePagesQuery.data) {
      void lanePagesQuery.refetch();
      return;
    }
    if (lanePagesQuery.hasNextPage && !lanePagesQuery.isFetchingNextPage) {
      void lanePagesQuery.fetchNextPage();
    }
  };

  const handleWindowRetry = () => {
    if (batchError) {
      onBatchRetry();
      return;
    }
    if (lanePagesQuery.isFetchNextPageError) {
      void lanePagesQuery.fetchNextPage();
      return;
    }
    void lanePagesQuery.refetch();
  };

  return (
    <BoardLaneShell
      table={table}
      groupField={groupField}
      coverFieldID={coverFieldID}
      lane={lane}
      lanes={lanes}
      rows={activeRows}
      refs={isLegacyMode ? legacyRefs : mergedRefs}
      total={isLegacyMode ? legacyTotal : windowTotal}
      loading={isLegacyMode ? legacyQuery.isPending : (batchPending || needsInitialBackfill)}
      error={isLegacyMode ? legacyQuery.error : windowError}
      hasMore={isLegacyMode ? Boolean(legacyQuery.hasNextPage) : windowHasMore}
      loadingMore={isLegacyMode ? legacyQuery.isFetchingNextPage : Boolean(activePagination && (lanePagesQuery.isFetching || lanePagesQuery.isFetchingNextPage))}
      onRetry={isLegacyMode ? () => void legacyQuery.refresh() : handleWindowRetry}
      onLoadMore={isLegacyMode ? () => void legacyQuery.fetchNextPage() : handleWindowLoadMore}
      chipFields={chipFields}
      messageFields={messageFields}
      summaryField={summaryField}
      movingRowID={movingRowID}
      readOnly={readOnly}
      dragging={dragging}
      onOpenRow={onOpenRow}
      onMoveRow={onMoveRow}
      onDragStart={onDragStart}
      onDragEnd={onDragEnd}
      onDropOnLane={onDropOnLane}
      onCreateInLane={onCreateInLane}
    />
  );
}

/**
 * BoardView renders a multi-lane Kanban board grouped by a single-value select field.
 * It prefers a single /rows/window batch fetch paired with grouped readStats totals to avoid
 * N+1 lane queries, supports optional attachment cover thumbnails (uiRev-only), respects view
 * sort order, and cleanly falls back to per-lane reads when a legacy stub returns RowsPageResp.
 */
export function BoardView({
  table,
  view,
  filter,
  readOnly,
  onOpenRow,
  onCreateInLane,
  onTotalCountChange,
  onRowIDsChange,
}: {
  table: Table;
  view: View;
  filter?: TableFilter;
  readOnly: boolean;
  onOpenRow: (rowID: string) => void;
  onCreateInLane?: (initialValues: Record<string, unknown>) => void;
  onTotalCountChange?: (count: number | undefined) => void;
  onRowIDsChange?: (rowIDs: string[]) => void;
  onPersistPresentation?: (patch: ViewPresentationPatch) => void;
}) {
  useLocale();
  const queryClient = useQueryClient();
  const [dragging, setDragging] = useState<DragPayload>();
  const [movingRowID, setMovingRowID] = useState<string>();
  const [moveError, setMoveError] = useState<WorkspaceNotice>();
  const [laneRowIDsByLane, setLaneRowIDsByLane] = useState<Record<string, string[]>>({});

  const groupField = useMemo(
    () => table.fields.find(field => field.id === view.view.groupByFieldID && field.kind === "select" && !field.config.multiple),
    [table.fields, view.view.groupByFieldID],
  );

  const attachmentFields = useMemo(
    () => table.fields.filter(field => field.kind === "attachment"),
    [table.fields],
  );

  const effectiveCoverFieldID = useMemo(() => {
    const configured = view.view.coverFieldID;
    if (!configured) return undefined;
    return attachmentFields.some(field => field.id === configured) ? configured : undefined;
  }, [attachmentFields, view.view.coverFieldID]);

  const visible = useMemo(() => {
    const hidden = new Set(view.view.hidden);
    return view.view.fieldOrder
      .filter(id => !hidden.has(id))
      .map(id => table.fields.find(field => field.id === id))
      .filter((field): field is FieldInfo => Boolean(field));
  }, [table.fields, view.view.fieldOrder, view.view.hidden]);

  const chipFields = useMemo(
    () => visible.filter(field => field.id !== table.primary && field.id !== groupField?.id && ["identity", "date", "select", "multiSelect"].includes(field.kind)),
    [visible, table.primary, groupField?.id],
  );

  const messageFields = useMemo(
    () => visible.filter(field => field.kind === "message"),
    [visible],
  );

  const summaryField = useMemo(
    () => visible.find(field => field.kind === "text" && field.id !== table.primary),
    [visible, table.primary],
  );

  const cardFieldIDs = useMemo(() => {
    const ids = new Set<string>();
    if (table.primary) ids.add(table.primary);
    if (groupField) ids.add(groupField.id);
    if (summaryField) ids.add(summaryField.id);
    for (const field of chipFields) ids.add(field.id);
    for (const field of messageFields) ids.add(field.id);
    for (const field of attachmentFields) ids.add(field.id);
    return [...ids];
  }, [table.primary, groupField, summaryField, chipFields, messageFields, attachmentFields]);

  const lanes = useMemo<LaneSpec[]>(() => {
    if (!groupField) return [];
    const optionLanes: LaneSpec[] = (groupField.config.options ?? []).map((option, index) => {
      const colorIndex = resolveOptionColorIndex(option, index);
      return {
        id: option.id,
        optionID: option.id,
        label: option.name,
        colorClass: optionClasses[colorIndex],
        filter: combineTableFilters(filter, { field: groupField.id, op: "eq", value: option.id })!,
      };
    });
    optionLanes.push({
      id: UNSET_LANE_ID,
      optionID: undefined,
      label: wt("Uncategorized"),
      colorClass: "bg-muted text-muted-foreground",
      filter: combineTableFilters(filter, { field: groupField.id, op: "isEmpty" })!,
    });
    return optionLanes;
  }, [groupField, filter]);

  const filterKey = useMemo(() => JSON.stringify(filter ?? null), [filter]);
  const sortKey = useMemo(() => JSON.stringify(view.view.sort), [view.view.sort]);
  const fieldsKey = useMemo(() => cardFieldIDs.join(","), [cardFieldIDs]);

  const handleLaneRowIDsChange = useCallback((laneID: string, rowIDs: string[]) => {
    setLaneRowIDsByLane(prev => {
      const existing = prev[laneID];
      if (
        existing
        && existing.length === rowIDs.length
        && existing.every((id, index) => id === rowIDs[index])
      ) {
        return prev;
      }
      if (rowIDs.length === 0 && !existing) return prev;
      const next = { ...prev };
      if (rowIDs.length === 0) delete next[laneID];
      else next[laneID] = rowIDs;
      return next;
    });
  }, []);

  const batchQuery = useQuery({
    queryKey: tableKeys.boardWindow(table.id, view.queryRev, filterKey, sortKey, fieldsKey, table.definitionETag),
    enabled: Boolean(groupField),
    queryFn: ({ signal }) =>
      readRowsWindowOrLegacy(
        table,
        undefined,
        {
          ...(filter ? { filter } : {}),
          ...(view.view.sort.length ? { sort: view.view.sort } : {}),
          fields: cardFieldIDs,
          offset: 0,
          limit: BOARD_WINDOW_LIMIT,
          includeRefs: true,
        },
        signal,
      ),
    retry: false,
    refetchOnWindowFocus: false,
  });

  const batchPages = useMemo(() => (batchQuery.data ? [batchQuery.data] : undefined), [batchQuery.data]);
  useSyncTableOptionsRev(table, batchPages);

  const isLegacyMode = batchQuery.data?.__source === "legacy";

  const countsQuery = useQuery({
    queryKey: tableKeys.boardCounts(table.id, view.queryRev, groupField?.id ?? "", filterKey, table.definitionETag),
    enabled: Boolean(groupField) && !isLegacyMode,
    queryFn: ({ signal }) =>
      readStats(
        table,
        {
          aggregate: [{ name: "count", op: "count" }],
          groupBy: [groupField!.id],
          ...(filter ? { filter } : {}),
          limit: 500,
        },
        signal,
      ),
    retry: false,
    refetchOnWindowFocus: false,
  });

  const countsByLane = useMemo(() => {
    const map = new Map<string, number>();
    if (!groupField || !countsQuery.data) return map;
    for (const item of countsQuery.data.items) {
      const group = item.group as Record<string, unknown> | undefined;
      const rawVal = group?.[groupField.id];
      const count = typeof item.count === "number" ? item.count : 0;
      const key = typeof rawVal === "string" && rawVal ? rawVal : UNSET_LANE_ID;
      map.set(key, (map.get(key) ?? 0) + count);
    }
    return map;
  }, [countsQuery.data, groupField]);

  const boardTotalCount = useMemo(() => {
    if (countsQuery.data) {
      let sum = 0;
      for (const value of countsByLane.values()) sum += value;
      return sum;
    }
    if (batchQuery.data) {
      return typeof batchQuery.data.total === "number"
        ? batchQuery.data.total
        : batchQuery.data.items.length;
    }
    return undefined;
  }, [batchQuery.data, countsByLane, countsQuery.data]);

  useEffect(() => {
    onTotalCountChange?.(boardTotalCount);
  }, [boardTotalCount, onTotalCountChange]);

  const bucketedByLane = useMemo(() => {
    const map = new Map<string, Row[]>();
    for (const lane of lanes) map.set(lane.id, []);
    if (!groupField || !batchQuery.data || batchQuery.data.__source !== "window") return map;
    const validLaneIDs = new Set(lanes.map(lane => lane.id));
    for (const row of batchQuery.data.items) {
      const rawVal = row.values[groupField.id];
      const laneID = typeof rawVal === "string" && validLaneIDs.has(rawVal) ? rawVal : UNSET_LANE_ID;
      map.get(laneID)?.push(row);
    }
    return map;
  }, [batchQuery.data, groupField, lanes]);

  const orderedBoardRowIDs = useMemo(() => {
    const seen = new Set<string>();
    const ids: string[] = [];
    for (const lane of lanes) {
      const laneIDs = laneRowIDsByLane[lane.id] ?? [];
      for (const rowID of laneIDs) {
        if (!seen.has(rowID)) {
          seen.add(rowID);
          ids.push(rowID);
        }
      }
    }
    return ids;
  }, [laneRowIDsByLane, lanes]);

  useEffect(() => {
    onRowIDsChange?.(orderedBoardRowIDs);
  }, [onRowIDsChange, orderedBoardRowIDs]);

  if (!groupField) {
    return (
      <div role="alert" className="p-4 text-sm text-muted-foreground">
        {wt("RepairBoardGroupHint")}
      </div>
    );
  }

  const moveRow = async (rowID: string, originalOptionID: string | undefined, targetOptionID: string | undefined) => {
    if (readOnly || !groupField.writable || originalOptionID === targetOptionID) return;
    setMovingRowID(rowID);
    setMoveError(undefined);
    const id = requestID();
    const update: Schemas["http.TableCellUpdate"] = {
      row: rowID,
      ...(targetOptionID === undefined ? { unset: [groupField.id] } : { set: { [groupField.id]: targetOptionID } }),
      ...(originalOptionID === undefined ? { expectMissing: [groupField.id] } : { expect: { [groupField.id]: originalOptionID } }),
    };
    try {
      const receipt = await unwrapWorkspace<Receipt>(
        client.PATCH("/api/v1/workspace/tables/{id}/rows", {
          ...rawResponse,
          params: { path: { id: table.id } },
          headers: { "Idempotency-Key": id },
          body: { ifDefinitionETag: table.definitionETag, updates: [update] },
        }),
      );
      if (receipt.status !== "committed") {
        setMoveError(receipt.error ? { code: receipt.error.code ?? "", message: receipt.error.message } : { key: "WriteFailed" });
      }
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: tableKeys.boardPrefix(table.id) }),
        queryClient.invalidateQueries({ queryKey: tableKeys.statsPrefix(table.id) }),
        queryClient.invalidateQueries({ queryKey: tableKeys.timelinePrefix(table.id) }),
        queryClient.invalidateQueries({ queryKey: tableKeys.calendarPrefix(table.id) }),
        queryClient.invalidateQueries({ queryKey: tableKeys.ganttPrefix(table.id) }),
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
    } catch (error) {
      setMoveError({ message: errorMessage(error) });
    } finally {
      setMovingRowID(undefined);
      setDragging(undefined);
    }
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      {moveError && (
        <div role="alert" className="shrink-0 border-b bg-destructive/5 px-4 py-2 text-xs text-destructive">
          {workspaceNoticeText(moveError)}
        </div>
      )}
      <div className="flex min-h-0 flex-1 gap-3 overflow-x-auto overflow-y-hidden px-4 py-3">
        {lanes.map(lane => {
          const baseRows = bucketedByLane.get(lane.id) ?? [];
          const statsCount = countsByLane.get(lane.id);
          const total = statsCount !== undefined ? statsCount : baseRows.length;
          if (
            lane.id === UNSET_LANE_ID &&
            !isLegacyMode &&
            !dragging &&
            !batchQuery.isPending &&
            !countsQuery.isPending &&
            total === 0
          ) {
            return null;
          }
          return (
            <BoardLane
              key={lane.id}
              table={table}
              view={view}
              groupField={groupField}
              coverFieldID={effectiveCoverFieldID}
              lane={lane}
              lanes={lanes}
              isLegacyMode={isLegacyMode}
              boardFilterKey={filterKey}
              sortKey={sortKey}
              fieldsKey={fieldsKey}
              baseRows={baseRows}
              batchRefs={batchQuery.data?.refs}
              batchIsSuccess={batchQuery.isSuccess}
              batchPending={batchQuery.isPending}
              batchError={batchQuery.error}
              batchHasMore={Boolean(batchQuery.data?.__source === "window" && batchQuery.data.hasMore)}
              countsIsSuccess={countsQuery.isSuccess}
              statsCount={statsCount}
              onBatchRetry={() => void batchQuery.refetch()}
              onLaneRowIDsChange={handleLaneRowIDsChange}
              cardFieldIDs={cardFieldIDs}
              chipFields={chipFields}
              messageFields={messageFields}
              summaryField={summaryField}
              movingRowID={movingRowID}
              readOnly={readOnly}
              dragging={dragging}
              onOpenRow={onOpenRow}
              onMoveRow={(row, targetOptionID) => {
                const fromOptionID = lane.optionID;
                void moveRow(row.rowID, fromOptionID, targetOptionID);
              }}
              onDragStart={setDragging}
              onDragEnd={() => setDragging(undefined)}
              onDropOnLane={(payload, targetLane) => {
                void moveRow(payload.rowID, payload.fromOptionID, targetLane.optionID);
              }}
              onCreateInLane={onCreateInLane}
            />
          );
        })}
      </div>
    </div>
  );
}
