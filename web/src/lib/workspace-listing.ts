import {
  queryOptions,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
  type InfiniteData,
  type QueryFunctionContext,
  type QueryKey,
} from "@tanstack/react-query";
import { ApiError, client, unwrap, type Pagination, type Schemas } from "./api";
import { useEffect, useRef, useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { basename, readNode, type WorkspaceNode } from "./workspace";

export const workspaceKeys = {
  childrenPrefix: () => ["workspace-children"] as const,
  childrenPath: (path: string) => ["workspace-children", path] as const,
  children: (path: string, id: string | undefined, pageSize: 100 | 200) => ["workspace-children", path, path === "/" ? undefined : id, pageSize] as const,
  nodesPrefix: () => ["workspace-nodes"] as const,
  summary: () => ["workspace-summary"] as const,
  backlinksPrefix: () => ["workspace-backlinks"] as const,
  backlinks: (targetKind: "node" | "row" | "file", targetID: string, targetRowID?: string) =>
    ["workspace-backlinks", targetKind, targetID, targetRowID ?? ""] as const,
  railNodes: () => ["workspace-nodes", "rail"] as const,
  railDirectories: () => ["workspace-nodes", "rail", "directory"] as const,
  railDocuments: () => ["workspace-nodes", "rail", "document"] as const,
  railTables: () => ["workspace-nodes", "rail", "table"] as const,
  pinnedFolders: (ids: readonly string[]) => ["workspace-nodes", "pinned", ...ids] as const,
  moveFolders: (query: string) => ["workspace-nodes", "move-folders", query] as const,
  nodes: (query: WorkspaceNodesQuery) => ["workspace-nodes", "list", query] as const,
  nodePrefix: () => ["workspace-node"] as const,
  node: (target: { path?: string; nodeID?: string }) => ["workspace-node", target] as const,
  quickOpenPrefix: () => ["workspace-quick-open"] as const,
  quickOpen: (text: string) => ["workspace-quick-open", text] as const,
};

export type WorkspaceNodeMatch = Schemas["http.WorkspaceNodeMatchResp"];
export type WorkspaceSummary = Schemas["http.WorkspaceSummaryResp"];
export type WorkspaceBacklinkItem = Schemas["http.WorkspaceBacklinkItemResp"];
export type WorkspaceBacklinksPage = Schemas["http.WorkspaceBacklinksResp"];
export type WorkspaceNodesQuery = {
  kind?: "directory" | "document" | "table" | "dashboard";
  nameContains?: string;
  tags?: string[];
  sort?: "updated_desc" | "name_asc";
};

const readOptions = {
  staleTime: 0,
  gcTime: 0,
  retry: false,
  refetchOnReconnect: false,
  networkMode: "always",
} as const;

export function afterCursor(page: { pagination: Pagination }) {
  return page.pagination.has_more_after
    ? page.pagination.after_cursor
    : undefined;
}

export function workspacePagesOptions<Page>(
  queryKey: QueryKey,
  read: (after: string | undefined, signal: AbortSignal) => Promise<Page>,
  getNextPageParam: (last: Page) => string | undefined,
) {
  return {
    queryKey,
    queryFn: ({
      pageParam,
      signal,
    }: QueryFunctionContext<QueryKey, string | undefined>) =>
      read(pageParam, signal),
    initialPageParam: undefined as string | undefined,
    getNextPageParam,
    ...readOptions,
  };
}

export function useWorkspacePages<Page>(
  queryKey: QueryKey,
  read: (after: string | undefined, signal: AbortSignal) => Promise<Page>,
  getNextPageParam: (last: Page) => string | undefined,
  observer: {
    enabled?: boolean;
    gcTime?: number;
    structuralSharing?: boolean;
    initialData?: InfiniteData<Page, string | undefined>;
    refetchOnMount?: "always";
    refetchOnWindowFocus?: boolean | "always";
  } = {},
) {
  const cache = useQueryClient();
  const options = { ...workspacePagesOptions(queryKey, read, getNextPageParam), structuralSharing: observer.structuralSharing };
  const query = useInfiniteQuery({ ...options, ...observer });
  const refresh = async (pages = 1) => {
    await cache.cancelQueries({ queryKey, exact: true });
    return cache.infiniteQuery({ ...options, pages }).catch(() => undefined);
  };
  return { ...query, refresh };
}

const childLimit = 100;
export const readWorkspaceChildren = (path: string, after?: string, signal?: AbortSignal) => unwrap<WorkspaceNode[]>(
  client.GET("/api/v1/workspace/files/list", { params: { query: { path, limit: childLimit, after } }, signal }),
);
export const childContinuation = (entries: WorkspaceNode[], limit = childLimit) =>
  entries.length === limit && entries.at(-1)?.path ? basename(entries.at(-1)!.path!) : undefined;

export const readWorkspaceSummary = (signal?: AbortSignal) =>
  unwrap<WorkspaceSummary>(client.GET("/api/v1/workspace/summary", { signal }));

export const readWorkspaceBacklinks = async (
  params: {
    targetKind: "node" | "row" | "file";
    targetID: string;
    targetRowID?: string;
    limit?: number;
    after?: string;
  },
  signal?: AbortSignal,
): Promise<WorkspaceBacklinksPage> => {
  const page = await unwrap<WorkspaceBacklinksPage | undefined>(
    client.GET("/api/v1/workspace/backlinks", {
      params: {
        query: {
          targetKind: params.targetKind,
          targetID: params.targetID,
          ...(params.targetRowID ? { targetRowID: params.targetRowID } : {}),
          ...(params.limit ? { limit: params.limit } : {}),
          ...(params.after ? { after: params.after } : {}),
        },
      },
      signal,
    }),
  );
  const items = Array.isArray(page?.items)
    ? page.items.filter(
        (item): item is WorkspaceBacklinkItem =>
          Boolean(item && typeof item.sourceKind === "string" && typeof item.sourceNodeID === "string"),
      )
    : [];
  return {
    items,
    total: typeof page?.total === "number" ? page.total : items.length,
    hasMore: Boolean(page?.hasMore),
    ...(page?.nextAfter ? { nextAfter: page.nextAfter } : {}),
  };
};

export function useWorkspaceSummary(enabled = true) {
  return useQuery({
    queryKey: workspaceKeys.summary(),
    queryFn: ({ signal }) => readWorkspaceSummary(signal),
    enabled,
    staleTime: 10_000,
    retry: false,
  });
}

export const updateWorkspaceNodeMeta = (body: Schemas["http.WorkspaceNodeMetaReq"]) =>
  unwrap<WorkspaceNode>(client.PATCH("/api/v1/workspace/files/meta", { body }));

type MetaTarget = { nodeID?: string; path?: string };
type MetaPatch = { description?: string; tags?: string[] };
type MetaQueueCallbacks = {
  onSettled?: (updated: WorkspaceNode, isLatest: boolean) => void;
  onError?: (err: unknown) => void;
};
type QueuedMetaState = {
  inFlight: boolean;
  pending?: {
    target: MetaTarget;
    patch: MetaPatch;
    callbacks: MetaQueueCallbacks[];
  };
};

const nodeMetaQueues = new Map<string, QueuedMetaState>();

function metaQueueKey(target: MetaTarget): string {
  return target.nodeID ? `id:${target.nodeID}` : target.path ? `path:${target.path}` : "";
}

/** hasPendingWorkspaceNodeMeta reports whether a node has an in-flight or queued metadata PATCH. */
export function hasPendingWorkspaceNodeMeta(target: MetaTarget): boolean {
  const key = metaQueueKey(target);
  if (!key) return false;
  const state = nodeMetaQueues.get(key);
  return Boolean(state && (state.inFlight || state.pending));
}

/**
 * enqueueWorkspaceNodeMetaUpdate serializes PATCH /api/v1/workspace/files/meta per node
 * and coalesces intermediate edits while a request is in flight so late responses never
 * overwrite newer tag or summary selections.
 */
export function enqueueWorkspaceNodeMetaUpdate(
  target: MetaTarget,
  patch: MetaPatch,
  callbacks?: MetaQueueCallbacks,
): void {
  const key = metaQueueKey(target);
  if (!key) return;
  let state = nodeMetaQueues.get(key);
  if (!state) {
    state = { inFlight: false };
    nodeMetaQueues.set(key, state);
  }
  if (state.pending) {
    state.pending.target = { ...state.pending.target, ...target };
    if (patch.description !== undefined) state.pending.patch.description = patch.description;
    if (patch.tags !== undefined) state.pending.patch.tags = [...patch.tags];
    if (callbacks) state.pending.callbacks.push(callbacks);
  } else {
    state.pending = {
      target: { ...target },
      patch: {
        ...(patch.description !== undefined ? { description: patch.description } : {}),
        ...(patch.tags !== undefined ? { tags: [...patch.tags] } : {}),
      },
      callbacks: callbacks ? [callbacks] : [],
    };
  }
  if (state.inFlight) return;

  const drain = async () => {
    state.inFlight = true;
    try {
      while (state.pending) {
        const batch = state.pending;
        state.pending = undefined;
        try {
          const updated = await updateWorkspaceNodeMeta({
            ...(batch.target.nodeID ? { nodeID: batch.target.nodeID } : { path: batch.target.path }),
            ...(batch.patch.description !== undefined ? { description: batch.patch.description } : {}),
            ...(batch.patch.tags !== undefined ? { tags: batch.patch.tags } : {}),
          });
          const isLatest = !state.pending;
          for (const cb of batch.callbacks) cb.onSettled?.(updated, isLatest);
        } catch (err) {
          for (const cb of batch.callbacks) cb.onError?.(err);
        }
      }
    } finally {
      state.inFlight = false;
      if (!state.pending) {
        nodeMetaQueues.delete(key);
      }
    }
  };
  void drain();
}

function appendParsedTagValues(raw: unknown, out: string[], seen: Set<string>) {
  const pushOne = (value: string) => {
    const trimmed = value.trim();
    if (!trimmed || seen.has(trimmed)) return;
    seen.add(trimmed);
    out.push(trimmed);
  };
  if (Array.isArray(raw)) {
    for (const item of raw) {
      if (typeof item === "string" || typeof item === "number" || typeof item === "boolean") {
        pushOne(String(item));
      }
    }
    return;
  }
  if (typeof raw === "number" || typeof raw === "boolean") {
    pushOne(String(raw));
    return;
  }
  if (typeof raw !== "string") return;
  const trimmed = raw.trim();
  if (!trimmed) return;
  if (trimmed.startsWith("[") && trimmed.endsWith("]")) {
    try {
      const parsed: unknown = JSON.parse(trimmed);
      if (
        Array.isArray(parsed) &&
        parsed.every((item) => typeof item === "string" || typeof item === "number" || typeof item === "boolean")
      ) {
        for (const item of parsed) pushOne(String(item));
        return;
      }
    } catch {
      pushOne(trimmed);
      return;
    }
  }
  pushOne(trimmed);
}

/**
 * parseWorkspaceTagSearch extracts the deduplicated tag array from TanStack Router's
 * parsed search object and raw searchStr, handling both repeated ?tag=a&tag=b and
 * JSON-encoded ?tag=["a","b"] URLs consistently.
 */
export function parseWorkspaceTagSearch(searchStr: string, routerSearch?: unknown): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  if (routerSearch && typeof routerSearch === "object" && "tag" in routerSearch) {
    const value = (routerSearch as { tag?: unknown }).tag;
    if (value !== undefined && value !== null) {
      appendParsedTagValues(value, out, seen);
      if (out.length > 0) return out;
    }
  }
  const params = new URLSearchParams(searchStr);
  for (const raw of params.getAll("tag")) {
    appendParsedTagValues(raw, out, seen);
  }
  return out;
}

export const readWorkspaceNodes = (
  query: WorkspaceNodesQuery & { after?: string; limit?: number },
  signal?: AbortSignal,
) =>
  unwrap<WorkspaceNodeMatch[]>(
    client.GET("/api/v1/workspace/nodes", {
      params: {
        query: {
          ...(query.kind ? { kind: query.kind } : {}),
          ...(query.nameContains ? { nameContains: query.nameContains } : {}),
          ...(query.tags && query.tags.length > 0 ? { tag: query.tags } : {}),
          ...(query.sort ? { sort: query.sort } : {}),
          ...(query.after ? { after: query.after } : {}),
          limit: query.limit ?? 100,
        },
      },
      signal,
    }),
  );

export async function readAllWorkspaceDirectories(signal?: AbortSignal): Promise<WorkspaceNodeMatch[]> {
  const all: WorkspaceNodeMatch[] = [];
  const seen = new Set<string>();
  let after: string | undefined;
  for (let pageIndex = 0; pageIndex < 25; pageIndex++) {
    const page = await readWorkspaceNodes({ kind: "directory", sort: "name_asc", after, limit: 200 }, signal);
    const items = Array.isArray(page) ? page : [];
    let added = 0;
    for (const item of items) {
      if (!item?.nodeID || seen.has(item.nodeID)) continue;
      seen.add(item.nodeID);
      all.push(item);
      added++;
    }
    if (items.length < 200 || added === 0) break;
    after = items.at(-1)?.nodeID;
    if (!after) break;
  }
  return all;
}

export function useDebouncedValue<T>(value: T, delayMs = 150): T {
  const [debounced, setDebounced] = useState(value);
  useEffect(() => {
    if (delayMs <= 0) {
      setDebounced(value);
      return;
    }
    const timer = window.setTimeout(() => setDebounced(value), delayMs);
    return () => window.clearTimeout(timer);
  }, [value, delayMs]);
  return debounced;
}

export function useWorkspaceNodes(
  query: WorkspaceNodesQuery,
  enabled = true,
  pageSize = 100,
) {
  return useWorkspacePages(
    workspaceKeys.nodes(query),
    (after, signal) => readWorkspaceNodes({ ...query, after, limit: pageSize }, signal),
    (entries) => (entries.length === pageSize ? entries.at(-1)?.nodeID : undefined),
    { enabled, gcTime: undefined },
  );
}

export function useWorkspaceChildren(
  path: string,
  id?: string,
  enabled = true,
  pageSize: 100 | 200 = 100,
) {
  return useWorkspacePages(
    workspaceKeys.children(path, id, pageSize),
    async (after, signal) => {
      const first = await readWorkspaceChildren(path, after, signal);
      const next = pageSize > childLimit ? childContinuation(first) : undefined;
      return next ? first.concat(await readWorkspaceChildren(path, next, signal)) : first;
    },
    entries => childContinuation(entries, pageSize),
    { enabled: enabled && !!path, gcTime: undefined },
  );
}

export function workspaceNodeQuery(target: { path?: string; nodeID?: string }, read = readNode) {
  return queryOptions({
    queryKey: workspaceKeys.node(target),
    queryFn: ({ signal }) => read(target, signal),
    ...readOptions,
  });
}

export function useWorkspaceNode(target: { path?: string; nodeID?: string }, enabled = true, read = readNode) {
  return useQuery({
    ...workspaceNodeQuery(target, read),
    enabled,
  });
}

export function useWorkspaceListing(params: URLSearchParams) {
  const path = params.get("path") ?? "",
    nodeID = params.get("nodeID") ?? "";
  const search = params.toString(),
    navigate = useNavigate();
  const target = nodeID ? { nodeID } : { path: path || "/" };
  const reads = useRef({ started: 0, completed: 0 });
  const node = useWorkspaceNode(target, true, async (query, signal) => {
    const sequence = ++reads.current.started;
    const value = await readNode(query, signal);
    if (!signal?.aborted) reads.current.completed = sequence;
    return value;
  });
  const current = node.error ? undefined : node.data;
  useEffect(() => {
    if (!nodeID && path && current?.id) {
      const query = new URLSearchParams(search);
      query.delete("path");
      query.set("nodeID", current.id);
      void navigate({ href: "/workspace?" + query, replace: true });
    }
  }, [nodeID, path, current?.id, search, navigate]);
  const listing = useWorkspaceChildren(
    current?.path ?? "",
    current?.id,
    current?.kind === "directory",
  );
  return {
    ...listing,
    node: current,
    document: node.data?.kind === "document" ? node.data : undefined,
    dashboard: node.data?.kind === "dashboard" ? node.data : undefined,
    table: node.data?.kind === "table" && !(node.error instanceof ApiError && node.error.status === 404) ? node.data : undefined,
    documentRead: { completed: reads.current.completed, started: () => reads.current.started },
    entries: listing.data?.pages.flat(),
    isFetching: node.isFetching || listing.isFetching,
    error: node.error ?? listing.error,
    refetch: node.error ? node.refetch : listing.refetch,
    refresh: () => {
      void node.refetch();
      if (node.data?.kind === "directory") void listing.refresh();
    },
  };
}
