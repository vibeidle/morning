import { useEffect, useMemo, useRef, useState } from "react";
import { useQueries, useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { emptyWorkspaceRefs, mergeWorkspaceRefs, type WorkspaceRefs } from "@/lib/workspace-refs";
import {
  readDetails,
  readExactPage,
  readRowsWindowOrLegacy,
  type ExactChunk,
  type Row,
  type Table,
  type View,
  type WindowReadResult,
} from "@/lib/workspace-rows";
import { afterCursor, useWorkspacePages, workspacePagesOptions } from "@/lib/workspace-listing";
import { tableText as wt } from "@/locales/workspace";
import { matchTableValuesQuery, tableKeys, useSyncTableOptionsRev } from "./window";
import type { PendingCell, useCellWrites } from "./writes";

type Filter = Parameters<typeof readRowsWindowOrLegacy>[2]["filter"];

const OFFSET_CURSOR_PREFIX = "window-offset:";

function nextWindowParam(page: WindowReadResult): string | undefined {
  if (page.__source === "window") {
    if (!page.hasMore) return undefined;
    const nextOffset = page.nextOffset ?? ((page.offset ?? 0) + page.items.length);
    return `${OFFSET_CURSOR_PREFIX}${nextOffset}`;
  }
  return afterCursor(page);
}

function windowPages(
  table: Table,
  view: View,
  fields: string[],
  filter: Filter,
  limit: number,
  preview: boolean,
) {
  const key = tableKeys.skeleton(
    table.id,
    view.queryRev,
    JSON.stringify(filter ?? null),
    table.definitionETag,
    limit,
    preview ? fields : [],
  );
  const read = (param: string | undefined, signal: AbortSignal) => {
    const isOffset = typeof param === "string" && param.startsWith(OFFSET_CURSOR_PREFIX);
    const offset = isOffset ? Number(param.slice(OFFSET_CURSOR_PREFIX.length)) || 0 : 0;
    const after = !isOffset && param !== undefined ? param : undefined;
    return readRowsWindowOrLegacy(
      table,
      view,
      {
        view: view.view.id,
        ...(filter ? { filter } : {}),
        fields,
        offset,
        limit,
        cellPreviewBytes: 512,
        includeCount: param === undefined,
        includeRefs: true,
        ...(after !== undefined ? { after } : {}),
      },
      signal,
    );
  };
  return { key, read };
}

function combineValues(results: UseQueryResult<ExactChunk>[]) {
  const failures = results.filter((result) => result.isError);
  return {
    results,
    rows: results.flatMap((result) => result.data?.items ?? []),
    refs: mergeWorkspaceRefs(...results.map((result) => result.data?.refs)),
    error: failures[0]?.error,
    retry: failures.map((result) => result.refetch),
    busy: results.some((result) => result.isFetching),
  };
}

const noSessionRows: Row[] = [];

export interface TableStoreOptions {
  table: Table;
  view: View;
  fields: string[];
  start: number;
  end: number;
  filter?: Filter;
  limit?: number;
  preview?: boolean;
  fullPage?: boolean;
  sessionRows?: Row[];
  enabled?: boolean;
  writes?: ReturnType<typeof useCellWrites>;
}

/**
 * TableStore is the explicit data/hydration/ref/conflict store for a workspace table.
 * - Reads viewport pages via single-phase POST /rows/window (cellPreviewBytes: 512, includeRefs: true).
 * - Automatically backfills refs via readDetails when a window response returns refsOmitted: true.
 * - Silently refreshes table definition when a higher optionsRev is observed without refetching rows.
 * - Transparently falls back to legacy chunk hydration only when a legacy mock returns RowsPageResp.
 */
export function useTableStore({
  table,
  view,
  fields,
  start,
  end,
  filter,
  limit = 500,
  preview = false,
  fullPage = false,
  sessionRows = noSessionRows,
  enabled = true,
  writes,
}: TableStoreOptions) {
  const cache = useQueryClient();
  const { key, read } = windowPages(table, view, fields, filter, limit, preview);

  const windowQuery = useWorkspacePages<WindowReadResult>(
    key,
    read,
    nextWindowParam,
    {
      enabled,
      gcTime: undefined,
      refetchOnMount: preview ? "always" : undefined,
      refetchOnWindowFocus: false,
    },
  );

  useSyncTableOptionsRev(table, windowQuery.data?.pages);

  const pages = windowQuery.data?.pages;
  const isSinglePhaseWindow = useMemo(
    () => Boolean(pages && pages.length > 0 && pages.every((page) => page.__source === "window")),
    [pages],
  );

  const matchedRows = useMemo(() => {
    if (!pages) return [];
    const seen = new Set<string>();
    const deduped: Row[] = [];
    for (const page of pages) {
      for (const row of page.items) {
        if (seen.has(row.rowID)) continue;
        seen.add(row.rowID);
        deduped.push(row);
      }
    }
    return deduped;
  }, [pages]);
  const [sessionRowEdits, setSessionRowEdits] = useState<Map<string, Row>>(() => new Map());
  const sessionRowsRef = useRef(sessionRows);
  sessionRowsRef.current = sessionRows;
  const subscribeRowUpdates = writes?.subscribeRowUpdates;

  useEffect(() => {
    setSessionRowEdits((current) => (current.size === 0 ? current : new Map()));
  }, [table.id]);

  useEffect(() => {
    setSessionRowEdits((current) => {
      if (current.size === 0) return current;
      const active = new Set(sessionRows.map((row) => row.rowID));
      let changed = false;
      const next = new Map<string, Row>();
      for (const [rowID, row] of current) {
        if (active.has(rowID)) next.set(rowID, row);
        else changed = true;
      }
      return changed ? next : current;
    });
  }, [sessionRows]);

  useEffect(() => {
    if (!subscribeRowUpdates) return;
    return subscribeRowUpdates((update) => {
      const currentSessionRows = sessionRowsRef.current;
      if (!currentSessionRows.length) return;
      setSessionRowEdits((current) => {
        let next: Map<string, Row> | undefined;
        for (const row of currentSessionRows) {
          const base = current.get(row.rowID) ?? row;
          const updated = update(base);
          if (updated !== base) {
            next ??= new Map(current);
            next.set(row.rowID, updated);
          }
        }
        return next ?? current;
      });
    });
  }, [subscribeRowUpdates]);

  const rows = useMemo(() => {
    if (!sessionRows.length) return matchedRows;
    const matchedByID = new Map(matchedRows.map((row) => [row.rowID, row]));
    const pinned = new Set(sessionRows.map((row) => row.rowID));
    return [
      ...matchedRows.filter((row) => !pinned.has(row.rowID)),
      ...sessionRows.map((row) => matchedByID.get(row.rowID) ?? sessionRowEdits.get(row.rowID) ?? row),
    ];
  }, [matchedRows, sessionRows, sessionRowEdits]);

  const rowETags = useMemo(() => new Map(rows.map((row) => [row.rowID, row.etag])), [rows]);
  const liveRowETags = useRef(rowETags);
  liveRowETags.current = rowETags;
  const fetchedETags = useRef(new Map<string, string>());

  const lastPage = pages?.at(-1);
  const lastLegacyCursor = lastPage && lastPage.__source === "legacy" ? afterCursor(lastPage) : undefined;
  const cursorRepeated = !!lastLegacyCursor && !!windowQuery.data?.pageParams.includes(lastLegacyCursor);

  const [backfilledRefs, setBackfilledRefs] = useState<WorkspaceRefs>(emptyWorkspaceRefs);
  const backfilledKeysRef = useRef(new Set<string>());
  const inFlightBackfillRef = useRef(new Set<string>());
  const omittedTargets = useMemo(() => {
    if (!pages) return [];
    const targets: Row[] = [];
    for (const page of pages) {
      if (page.__source === "window" && page.refsOmitted) {
        for (const row of page.items) targets.push(row);
      }
    }
    return targets;
  }, [pages]);

  useEffect(() => {
    if (!enabled || omittedTargets.length === 0) return;
    const toFetch = omittedTargets.filter((row) => {
      const sig = `${table.id}:${table.definitionETag}:${row.rowID}:${row.etag}`;
      return !backfilledKeysRef.current.has(sig) && !inFlightBackfillRef.current.has(sig);
    });
    if (toFetch.length === 0) return;
    const controller = new AbortController();
    const sigs = toFetch.map((row) => `${table.id}:${table.definitionETag}:${row.rowID}:${row.etag}`);
    for (const sig of sigs) inFlightBackfillRef.current.add(sig);
    void Promise.all(
      toFetch.map(async (row, index) => {
        const sig = sigs[index];
        try {
          const detail = await readDetails(table, row.rowID, fields, controller.signal);
          if (!controller.signal.aborted) {
            backfilledKeysRef.current.add(sig);
          }
          return detail;
        } catch {
          return undefined;
        } finally {
          inFlightBackfillRef.current.delete(sig);
        }
      }),
    ).then((details) => {
      if (controller.signal.aborted) return;
      const incoming = details.map((detail) => detail?.refs).filter(Boolean);
      if (incoming.length > 0) {
        setBackfilledRefs((current) => mergeWorkspaceRefs(current, ...incoming));
      }
    });
    return () => {
      controller.abort();
      for (const sig of sigs) inFlightBackfillRef.current.delete(sig);
    };
  }, [enabled, fields, omittedTargets, table]);

  const needsLegacyHydration = !isSinglePhaseWindow && !preview && !fullPage && enabled && Boolean(pages?.length);
  const firstChunk = Math.floor(start / 100);
  const lastChunk = Math.floor(end / 100);
  const queries = useMemo(() => {
    if (!needsLegacyHydration) return [];
    const chunks: string[][] = [];
    for (let chunk = firstChunk; chunk <= lastChunk && chunk * 100 < rows.length; chunk++) {
      chunks.push(rows.slice(chunk * 100, (chunk + 1) * 100).map((row) => row.rowID));
    }
    return chunks.map((ids) => {
      const queryKey = tableKeys.values(table.id, view.queryRev, ids, fields, table.definitionETag);
      const chunkKey = JSON.stringify(queryKey);
      return {
        queryKey,
        queryFn: async ({ signal }: { signal: AbortSignal }) => {
          const snapshot = ids.map((id) => liveRowETags.current.get(id) ?? "").join(",");
          const exact = await readExactPage(table, ids, fields, signal, true);
          fetchedETags.current.set(chunkKey, snapshot);
          return exact;
        },
        enabled: fields.length > 0,
        retry: false,
        refetchOnWindowFocus: false,
      };
    });
  }, [needsLegacyHydration, firstChunk, lastChunk, rows, table, view.queryRev, fields]);

  const values = useQueries({ queries, combine: combineValues });

  const staleChunks = useMemo(() => {
    if (!needsLegacyHydration) return [];
    return values.results.flatMap((result, index) => {
      const query = queries[index];
      if (!query || !result.data) return [];
      const matched = matchTableValuesQuery(query.queryKey);
      if (!matched) return [];
      const { ids } = matched;
      const chunkKey = JSON.stringify(query.queryKey);
      const expectedSignature = ids.map((id) => rowETags.get(id) ?? "").join(",");
      const hasStaleRow = result.data.items.some((row) => {
        const expected = rowETags.get(row.rowID);
        return !!expected && row.etag !== expected;
      });
      if (!hasStaleRow || fetchedETags.current.get(chunkKey) === expectedSignature) return [];
      return [{ chunkKey, result }];
    });
  }, [needsLegacyHydration, values.results, queries, rowETags]);

  const staleChunkSet = useMemo(() => new Set(staleChunks.map((entry) => entry.chunkKey)), [staleChunks]);
  useEffect(() => {
    for (const { result } of staleChunks) {
      if (!result.isFetching && !result.isError) void result.refetch();
    }
  }, [staleChunks]);

  const hydrated = useMemo(() => {
    if (isSinglePhaseWindow || preview) {
      return new Map(rows.map((row) => [row.rowID, row]));
    }
    const map = new Map<string, Row>();
    values.results.forEach((result, index) => {
      const query = queries[index];
      if (!query || !result.data) return;
      const chunkStale = staleChunkSet.has(JSON.stringify(query.queryKey));
      for (const row of result.data.items) {
        const expected = rowETags.get(row.rowID);
        if (chunkStale && expected && row.etag !== expected) continue;
        map.set(row.rowID, row);
      }
    });
    return map;
  }, [isSinglePhaseWindow, preview, rows, values.results, queries, rowETags, staleChunkSet]);

  const version = JSON.stringify(key);
  const rebuild = useRef<{ version: string; error: Error; depth: number }>(undefined);
  useEffect(() => {
    const error = windowQuery.error;
    if (!error || rebuild.current?.version !== version) rebuild.current = undefined;
    if (
      !windowQuery.isFetchNextPageError ||
      !(error instanceof ApiError) ||
      (error.data as { code?: string } | undefined)?.code !== "cursor_stale" ||
      rebuild.current?.error === error
    )
      return;
    const depth = (windowQuery.data?.pages.length ?? 0) + 1;
    rebuild.current = { version, error, depth };
    void windowQuery.refresh(depth);
  }, [windowQuery.error, windowQuery.data, windowQuery.isFetchNextPageError, windowQuery.refresh, version]);

  const readError =
    windowQuery.error ?? values.error ?? (cursorRepeated ? new Error(wt("InvalidContinuation")) : undefined);

  function retryRead() {
    if (!windowQuery.error && !cursorRepeated && values.error)
      return Promise.all(values.retry.map((retry) => retry()));
    if (rebuild.current?.version === version) return windowQuery.refresh(rebuild.current.depth);
    if (windowQuery.isFetchNextPageError) {
      const error = windowQuery.error;
      if (error instanceof TypeError || (error instanceof ApiError && (error.status >= 500 || error.status === 429 || error.status === 408)))
        return windowQuery.fetchNextPage();
      return windowQuery.refresh((windowQuery.data?.pages.length ?? 0) + 1);
    }
    return windowQuery.refresh(windowQuery.data?.pages.length ?? 1);
  }

  async function readVersion(latest: Table, current: View, nextFields: string[], nextFilter: Filter) {
    const next = windowPages(latest, current, nextFields, nextFilter, limit, preview);
    const depth = rebuild.current?.version === version ? rebuild.current.depth : (windowQuery.data?.pages.length ?? 1);
    await cache.cancelQueries({ queryKey: next.key, exact: true });
    return cache.infiniteQuery({
      ...workspacePagesOptions(next.key, next.read, nextWindowParam),
      gcTime: undefined,
      pages: depth,
    });
  }

  const windowRefs = useMemo(
    () => mergeWorkspaceRefs(...(pages?.map((page) => page.refs) ?? [])),
    [pages],
  );
  const refs: WorkspaceRefs = useMemo(
    () =>
      isSinglePhaseWindow || preview
        ? mergeWorkspaceRefs(windowRefs, backfilledRefs)
        : mergeWorkspaceRefs(windowRefs, values.refs, backfilledRefs),
    [isSinglePhaseWindow, preview, windowRefs, values.refs, backfilledRefs],
  );

  const conflicts = useMemo(() => {
    const map = new Map<string, PendingCell>();
    if (!writes) return map;
    for (const [cellKey, pending] of Object.entries(writes.pending)) {
      if (pending.state === "conflict") map.set(cellKey, pending);
    }
    return map;
  }, [writes]);

  return {
    rows,
    matchedRows,
    hydrated,
    refs,
    count: pages?.[0]?.total ?? matchedRows.length,
    skeleton: windowQuery,
    readError,
    retryRead,
    readVersion,
    busy: windowQuery.isFetching || values.busy,
    singlePhase: isSinglePhaseWindow,
    conflicts,
  };
}
