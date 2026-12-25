import { operationsControlsText } from "@/locales/operations-controls";
import { LocalizedError } from "@/locales/localized-error";
import { useInfiniteQuery, type InfiniteData, type QueryKey, type UseInfiniteQueryResult } from "@tanstack/react-query";
import { useRef } from "react";
import type { Page } from "./api";

export type CursorDirection = "after" | "before";

/** SourcePageError marks a successful response that violates the cursor contract. */
export class SourcePageError extends LocalizedError {
  constructor(key: "theSourceReturnedAnIncompletePageCursor" | "theSourceReturnedAnEmpty" | "theSourcePageCursorRepeatedOrLooped") {
    super(() => operationsControlsText[key]);
    this.name = "SourcePageError";
  }
}

/**
 * CursorTracker rejects empty continuations and cycles in the cursor request chain.
 * One tracker belongs to one query and read direction; a fresh range clears it.
 */
export class CursorTracker {
  private readonly nextByRequest = new Map<string | undefined, string | undefined>();
  constructor(private readonly direction: CursorDirection) {}

  reset() {
    this.nextByRequest.clear();
  }

  /** An absent has_more flag ends this direction. Refetching an edge after eviction is valid unless it closes a cycle. */
  accept<T>(page: Page<T>, requested: string | undefined): Page<T> {
    const more = this.direction === "after" ? !!page.pagination.has_more_after : !!page.pagination.has_more_before;
    const next = this.direction === "after" ? page.pagination.after_cursor : page.pagination.before_cursor;
    if (more !== !!next) throw new SourcePageError("theSourceReturnedAnIncompletePageCursor");
    if (more && page.items.length === 0) throw new SourcePageError("theSourceReturnedAnEmpty");
    for (let cursor = next; cursor; cursor = this.nextByRequest.get(cursor)) {
      if (cursor === requested || cursor === "END") throw new SourcePageError("theSourcePageCursorRepeatedOrLooped");
    }
    this.nextByRequest.set(requested, next);
    return page;
  }
}

/** readAllPages walks one direction; a repeated or looping cursor stops with a source error. */
export async function readAllPages<T>(fetchPage: (after?: string) => Promise<Page<T>>, onPage?: (items: T[]) => void): Promise<T[]> {
  const tracker = new CursorTracker("after");
  const all: T[] = [];
  let after: string | undefined;
  do {
    const page = await fetchPage(after);
    tracker.accept(page, after);
    const items = page.items ?? [];
    onPage?.(items);
    all.push(...items);
    after = page.pagination.has_more_after ? page.pagination.after_cursor : undefined;
  } while (after);
  return all;
}

/** useCursorTracker keeps one tracker per hook instance and direction. */
function useCursorTracker(direction: CursorDirection) {
  const ref = useRef<CursorTracker>(undefined);
  if (!ref.current) ref.current = new CursorTracker(direction);
  return ref.current;
}

export function retryPage(query: Pick<UseInfiniteQueryResult, "isFetchNextPageError" | "isFetchPreviousPageError" | "fetchNextPage" | "fetchPreviousPage" | "refetch">, refresh: () => unknown = query.refetch) {
  if (query.isFetchNextPageError) return query.fetchNextPage();
  if (query.isFetchPreviousPageError) return query.fetchPreviousPage();
  return refresh();
}

/**
 * useCursorList pages forward through a list endpoint that uses after/limit cursors.
 * Cursors are opaque; the next page is requested only while has_more_after is true.
 */
export function useCursorList<T>(
  key: QueryKey,
  fetchPage: (after?: string) => Promise<Page<T>>,
  options?: { enabled?: boolean; refetchInterval?: number | false | ((query: { state: { data?: InfiniteData<Page<T>, string | undefined> } }) => number | false) },
) {
  const tracker = useCursorTracker("after");
  const query = useInfiniteQuery({
    queryKey: key,
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) => {
      const page = await fetchPage(pageParam);
      if (!pageParam) tracker.reset();
      return tracker.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
    enabled: options?.enabled,
    refetchInterval: options?.refetchInterval,
  });
  const items = query.data?.pages.flatMap((p) => p.items ?? []) ?? [];
  const total = query.data?.pages[0]?.total;
  return { ...query, items, total, retry: () => retryPage(query) };
}

/**
 * useNewestList shows ascending lists newest first: the first request uses before=END,
 * older pages follow before_cursor. Each page is reversed so rows read newest → oldest.
 */
export function useNewestList<T>(
  key: QueryKey,
  fetchPage: (before: string) => Promise<Page<T>>,
  options?: { enabled?: boolean; structuralSharing?: boolean; refetchInterval?: number | false | ((query: { state: { data?: InfiniteData<Page<T>, string> } }) => number | false) },
) {
  const tracker = useCursorTracker("before");
  const query = useInfiniteQuery({
    queryKey: key,
    initialPageParam: "END",
    queryFn: async ({ pageParam }) => {
      const page = await fetchPage(pageParam);
      if (pageParam === "END") tracker.reset();
      return tracker.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_before ? last.pagination.before_cursor : undefined),
    ...options,
  });
  const items = query.data?.pages.flatMap((p) => [...(p.items ?? [])].reverse()) ?? [];
  const total = query.data?.pages[0]?.total;
  return { ...query, items, total, retry: () => retryPage(query) };
}

/** compact drops empty strings and undefined so optional query parameters are omitted. */
export function compact<T extends Record<string, unknown>>(value: T): Partial<T> {
  const out: Partial<T> = {};
  for (const [k, v] of Object.entries(value)) if (v !== undefined && v !== "") (out as Record<string, unknown>)[k] = v;
  return out;
}
