import { useEffect, useMemo, useRef } from "react";
import { useQueries, useQueryClient, type QueryKey, type UseQueryResult } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { mergeWorkspaceRefs, type WorkspaceRefs } from "@/lib/workspace-refs";
import { readExactPage, readRows, type ExactChunk, type Row, type Table, type View } from "@/lib/workspace-rows";
import { afterCursor, useWorkspacePages, workspacePagesOptions } from "@/lib/workspace-listing";
import { tableText as wt } from "@/locales/workspace";

export const tableKeys = {
  all: (tableID: string) => ["table-core", tableID] as const,
  table: (tableID: string) => ["table-core", tableID, "table"] as const,
  view: (tableID: string, viewID: string, viewETag: string | undefined) => ["table-core", tableID, "view", viewID, viewETag] as const,
  peekPrefix: (tableID: string) => ["table-core", tableID, "peek"] as const,
  peekRowPrefix: (tableID: string, rowID: string) => ["table-core", tableID, "peek", rowID] as const,
  peek: (tableID: string, rowID: string, definitionETag: string | undefined) => ["table-core", tableID, "peek", rowID, definitionETag] as const,
  skeleton: (tableID: string, queryRev: string, filterKey: string, definitionETag: string, limit: number, fields: string[]) =>
    ["table-core", tableID, queryRev, filterKey, "skeleton", definitionETag, limit, fields] as const,
  values: (tableID: string, queryRev: string, ids: string[], fields: string[], definitionETag: string) =>
    ["table-core", tableID, queryRev, "values", ids, fields, definitionETag] as const,
  statsPrefix: (tableID: string) => ["table-core", tableID, "stats"] as const,
  boardPrefix: (tableID: string) => ["table-core", tableID, "board"] as const,
  boardWindow: (tableID: string, queryRev: string, filterKey: string, sortKey: string, fieldsKey: string, definitionETag: string) =>
    ["table-core", tableID, "board", "window", queryRev, filterKey, sortKey, fieldsKey, definitionETag] as const,
  boardCounts: (tableID: string, queryRev: string, groupFieldID: string, filterKey: string, definitionETag: string) =>
    ["table-core", tableID, "board", "counts", queryRev, groupFieldID, filterKey, definitionETag] as const,
  boardLane: (tableID: string, queryRev: string, laneID: string, filterKey: string, sortKey: string, definitionETag: string) =>
    ["table-core", tableID, "board", queryRev, laneID, filterKey, sortKey, definitionETag] as const,
  timelinePrefix: (tableID: string) => ["table-core", tableID, "timeline"] as const,
  timeline: (tableID: string, queryRev: string, dateFieldID: string, filterKey: string, sortKey: string, definitionETag: string) =>
    ["table-core", tableID, "timeline", queryRev, dateFieldID, filterKey, sortKey, definitionETag] as const,
  calendarPrefix: (tableID: string) => ["table-core", tableID, "calendar"] as const,
  calendarWindow: (tableID: string, queryRev: string, rangeKey: string, filterKey: string, sortKey: string, definitionETag: string) =>
    ["table-core", tableID, "calendar", "window", queryRev, rangeKey, filterKey, sortKey, definitionETag] as const,
  calendarUndated: (tableID: string, queryRev: string, fieldKey: string, filterKey: string, definitionETag: string) =>
    ["table-core", tableID, "calendar", "undated", queryRev, fieldKey, filterKey, definitionETag] as const,
  ganttPrefix: (tableID: string) => ["table-core", tableID, "gantt"] as const,
  ganttWindow: (tableID: string, queryRev: string, modeKey: string, filterKey: string, sortKey: string, definitionETag: string) =>
    ["table-core", tableID, "gantt", "window", queryRev, modeKey, filterKey, sortKey, definitionETag] as const,
};

function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every(item => typeof item === "string");
}

export function matchTableValuesQuery(queryKey: QueryKey) {
  if (
    queryKey[0] !== "table-core"
    || typeof queryKey[1] !== "string"
    || typeof queryKey[2] !== "string"
    || queryKey[3] !== "values"
    || !isStringArray(queryKey[4])
    || !isStringArray(queryKey[5])
    || typeof queryKey[6] !== "string"
  ) return undefined;
  return {
    tableID: queryKey[1],
    queryRev: queryKey[2],
    ids: queryKey[4],
    fields: queryKey[5],
    definitionETag: queryKey[6],
  };
}

export function matchTableSkeletonQuery(queryKey: QueryKey) {
  if (
    queryKey[0] !== "table-core"
    || typeof queryKey[1] !== "string"
    || typeof queryKey[2] !== "string"
    || typeof queryKey[3] !== "string"
    || queryKey[4] !== "skeleton"
    || typeof queryKey[5] !== "string"
  ) return undefined;
  return {
    tableID: queryKey[1],
    queryRev: queryKey[2],
    filterKey: queryKey[3],
    definitionETag: queryKey[5],
  };
}

export function matchTablePeekQuery(queryKey: QueryKey, rowID?: string) {
  if (
    queryKey[0] !== "table-core"
    || typeof queryKey[1] !== "string"
    || queryKey[2] !== "peek"
    || typeof queryKey[3] !== "string"
  ) return undefined;
  if (rowID !== undefined && queryKey[3] !== rowID) return undefined;
  return {
    tableID: queryKey[1],
    rowID: queryKey[3],
  };
}

function combineValues(results: UseQueryResult<ExactChunk>[]) {
  const failures = results.filter(result => result.isError);
  return {
    results,
    rows: results.flatMap(result => result.data?.items ?? []),
    refs: mergeWorkspaceRefs(...results.map(result => result.data?.refs)),
    error: failures[0]?.error,
    retry: failures.map(result => result.refetch),
    busy: results.some(result => result.isFetching),
  };
}

type Filter = Parameters<typeof readRows>[2]["filter"];

export function useSyncTableOptionsRev(table: Table, pages: readonly { optionsRev?: number }[] | undefined) {
  const cache = useQueryClient();
  const notified = useRef<{ tableID: string; rev: number }>(undefined);
  const maxOptionsRev = pages?.reduce((max, page) => Math.max(max, page.optionsRev ?? 0), 0) ?? 0;
  useEffect(() => {
    const currentRev = table.optionsRev ?? 0;
    if (maxOptionsRev <= currentRev) return;
    if (notified.current?.tableID === table.id && notified.current.rev >= maxOptionsRev) return;
    notified.current = { tableID: table.id, rev: maxOptionsRev };
    void cache.invalidateQueries({ queryKey: tableKeys.table(table.id) });
  }, [cache, maxOptionsRev, table.id, table.optionsRev]);
}

function rowPages(table: Table, view: View, fields: string[], filter: Filter, limit: number, preview: boolean) {
  const key = tableKeys.skeleton(table.id, view.queryRev, JSON.stringify(filter ?? null), table.definitionETag, limit, preview ? fields : []);
  const read = (after: string | undefined, signal: AbortSignal) => readRows(table, view, { view: view.view.id, ...(filter ? { filter } : {}), fields: preview ? fields : [], limit, includeCount: after === undefined, previewText: true, after }, signal);
  return { key, read };
}

const noSessionRows: Row[] = [];

export function useRowWindow(table: Table, view: View, fields: string[], start: number, end: number, filter?: Filter, limit = 500, preview = false, fullPage = false, sessionRows = noSessionRows, enabled = true) {
  const cache = useQueryClient();
  const { key, read } = rowPages(table, view, fields, filter, limit, preview);
  const skeleton = useWorkspacePages(key, read, afterCursor,
    { enabled, gcTime: undefined, refetchOnMount: preview ? "always" : undefined, refetchOnWindowFocus: false },
  );
  useSyncTableOptionsRev(table, skeleton.data?.pages);
  const matchedRows = useMemo(() => skeleton.data?.pages.flatMap(page => page.items) ?? [], [skeleton.data]);
  const rows = useMemo(() => {
    if (!sessionRows.length) return matchedRows;
    const matchedByID = new Map(matchedRows.map(row => [row.rowID, row]));
    const pinned = new Set(sessionRows.map(row => row.rowID));
    return [...matchedRows.filter(row => !pinned.has(row.rowID)), ...sessionRows.map(row => matchedByID.get(row.rowID) ?? row)];
  }, [matchedRows, sessionRows]);
  const skeletonETags = useMemo(() => new Map(rows.map(row => [row.rowID, row.etag])), [rows]);
  const liveSkeletonETags = useRef(skeletonETags);
  liveSkeletonETags.current = skeletonETags;
  const fetchedETags = useRef(new Map<string, string>());
  const cursor = skeleton.data?.pages.at(-1) && afterCursor(skeleton.data.pages.at(-1)!);
  const cursorRepeated = !!cursor && !!skeleton.data?.pageParams.includes(cursor);
  const firstChunk = Math.floor(start / 100), lastChunk = Math.floor(end / 100);
  const queries = useMemo(() => {
    const chunks: string[][] = [];
    for (let chunk = firstChunk; chunk <= lastChunk && chunk * 100 < rows.length; chunk++) {
      chunks.push(rows.slice(chunk * 100, (chunk + 1) * 100).map(row => row.rowID));
    }
    return chunks.map(ids => {
      const queryKey = tableKeys.values(table.id, view.queryRev, ids, fields, table.definitionETag);
      const chunkKey = JSON.stringify(queryKey);
      return {
        queryKey,
        queryFn: async ({ signal }: { signal: AbortSignal }) => {
          const snapshot = ids.map(id => liveSkeletonETags.current.get(id) ?? "").join(",");
          const exact = await readExactPage(table, ids, fields, signal, true);
          fetchedETags.current.set(chunkKey, snapshot);
          return exact;
        },
        enabled: fields.length > 0,
        retry: false,
        refetchOnWindowFocus: false,
      };
    });
  }, [firstChunk, lastChunk, rows, table, view.queryRev, fields]);
  const values = useQueries({ queries: !enabled || preview || fullPage ? [] : queries, combine: combineValues });
  const staleChunks = useMemo(() => {
    if (preview || fullPage) return [];
    return values.results.flatMap((result, index) => {
      const query = queries[index];
      if (!query || !result.data) return [];
      const matched = matchTableValuesQuery(query.queryKey);
      if (!matched) return [];
      const { ids } = matched;
      const chunkKey = JSON.stringify(query.queryKey);
      const expectedSignature = ids.map(id => skeletonETags.get(id) ?? "").join(",");
      const hasStaleRow = result.data.items.some(row => {
        const expected = skeletonETags.get(row.rowID);
        return !!expected && row.etag !== expected;
      });
      if (!hasStaleRow || fetchedETags.current.get(chunkKey) === expectedSignature) return [];
      return [{ chunkKey, result }];
    });
  }, [preview, fullPage, values.results, queries, skeletonETags]);
  const staleChunkSet = useMemo(() => new Set(staleChunks.map(entry => entry.chunkKey)), [staleChunks]);
  useEffect(() => {
    for (const { result } of staleChunks) {
      if (!result.isFetching && !result.isError) void result.refetch();
    }
  }, [staleChunks]);
  const hydrated = useMemo(() => {
    if (preview) return new Map(rows.map(row => [row.rowID, row]));
    const map = new Map<string, Row>();
    values.results.forEach((result, index) => {
      const query = queries[index];
      if (!query || !result.data) return;
      const chunkStale = staleChunkSet.has(JSON.stringify(query.queryKey));
      for (const row of result.data.items) {
        const expected = skeletonETags.get(row.rowID);
        if (chunkStale && expected && row.etag !== expected) continue;
        map.set(row.rowID, row);
      }
    });
    return map;
  }, [preview, rows, values.results, queries, skeletonETags, staleChunkSet]);
  const version = JSON.stringify(key);
  const rebuild = useRef<{ version: string; error: Error; depth: number }>(undefined);
  useEffect(() => {
    const error = skeleton.error;
    if (!error || rebuild.current?.version !== version) rebuild.current = undefined;
    if (!skeleton.isFetchNextPageError || !(error instanceof ApiError) || (error.data as { code?: string } | undefined)?.code !== "cursor_stale" || rebuild.current?.error === error) return;
    const depth = (skeleton.data?.pages.length ?? 0) + 1;
    rebuild.current = { version, error, depth };
    void skeleton.refresh(depth);
  }, [skeleton.error, skeleton.data, skeleton.isFetchNextPageError, skeleton.refresh, version]);
  const readError = skeleton.error ?? values.error ?? (cursorRepeated ? new Error(wt("InvalidContinuation")) : undefined);
  function retryRead() {
    if (!skeleton.error && !cursorRepeated && values.error) return Promise.all(values.retry.map(retry => retry()));
    if (rebuild.current?.version === version) return skeleton.refresh(rebuild.current.depth);
    if (skeleton.isFetchNextPageError) {
      const error = skeleton.error;
      if (error instanceof TypeError || (error instanceof ApiError && (error.status >= 500 || error.status === 429 || error.status === 408))) return skeleton.fetchNextPage();
      return skeleton.refresh((skeleton.data?.pages.length ?? 0) + 1);
    }
    return skeleton.refresh(skeleton.data?.pages.length ?? 1);
  }
  async function readVersion(latest: Table, current: View, nextFields: string[], nextFilter: Filter) {
    const next = rowPages(latest, current, nextFields, nextFilter, limit, preview);
    const depth = rebuild.current?.version === version ? rebuild.current.depth : skeleton.data?.pages.length ?? 1;
    await cache.cancelQueries({ queryKey: next.key, exact: true });
    return cache.infiniteQuery({ ...workspacePagesOptions(next.key, next.read, afterCursor), gcTime: undefined, pages: depth });
  }
  const skeletonRefs = useMemo(
    () => mergeWorkspaceRefs(...(skeleton.data?.pages.map(page => page.refs) ?? [])),
    [skeleton.data],
  );
  const refs: WorkspaceRefs = useMemo(
    () => preview ? skeletonRefs : mergeWorkspaceRefs(skeletonRefs, values.refs),
    [preview, skeletonRefs, values.refs],
  );
  return { rows, matchedRows, hydrated, refs, count: skeleton.data?.pages[0]?.total ?? matchedRows.length, skeleton, readError, retryRead, readVersion, busy: skeleton.isFetching || values.busy };
}
