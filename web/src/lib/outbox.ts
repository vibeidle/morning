import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { client, unwrap, type OutboxTask, type Page as ListPage } from "@/lib/api";
import { compact, retryPage } from "@/lib/query";

export type OutboxGroupID = "draft" | "failed" | "active" | "done" | "canceled";
export type OutboxStatusTab = "all" | OutboxGroupID;

export const OUTBOX_GROUPS: readonly {
  id: OutboxGroupID;
  statusParam: string;
  collapsible: boolean;
}[] = [
  { id: "draft", statusParam: "draft", collapsible: false },
  { id: "failed", statusParam: "failed,partial", collapsible: false },
  { id: "active", statusParam: "scheduled,pending,running", collapsible: false },
  { id: "done", statusParam: "done", collapsible: true },
  { id: "canceled", statusParam: "canceled", collapsible: true },
];

export const OUTBOX_TAB_STATUS_QUERY: Record<OutboxStatusTab, string> = {
  all: "",
  draft: "draft",
  failed: "failed,partial",
  active: "scheduled,pending,running",
  done: "done",
  canceled: "canceled",
};

export function resolveOutboxStatusTab(status?: string): OutboxStatusTab {
  if (!status) return "all";
  const parts = status
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
  if (parts.length === 0) return "all";
  if (parts.length === 1 && parts[0] === "draft") return "draft";
  if (parts.length === 1 && parts[0] === "done") return "done";
  if (parts.length === 1 && parts[0] === "canceled") return "canceled";
  if (parts.every((s) => s === "scheduled" || s === "pending" || s === "running")) return "active";
  if (parts.every((s) => s === "failed" || s === "partial")) return "failed";
  return "all";
}

export function resolveOutboxGroupForStatus(status?: string): OutboxGroupID {
  switch (status) {
    case "draft":
      return "draft";
    case "failed":
    case "partial":
      return "failed";
    case "scheduled":
    case "pending":
    case "running":
      return "active";
    case "canceled":
      return "canceled";
    case "done":
    default:
      return "done";
  }
}

export type OutboxGroupFilters = {
  channelID?: string;
  botID?: string;
  authorKind?: string;
  requested?: "send" | "draft";
  q?: string;
};

export const outboxKeys = {
  all: () => ["outbox"] as const,
  draftCount: () => ["outbox", "draft-count"] as const,
  group: (group: OutboxGroupID, filters: OutboxGroupFilters, purpose: "count" | "list") =>
    [
      "outbox",
      "group",
      group,
      purpose,
      filters.channelID ?? "",
      filters.botID ?? "",
      filters.authorKind ?? "",
      filters.requested ?? "",
      filters.q ?? "",
    ] as const,
  detail: (outboxID: string) => ["outbox", "task", outboxID] as const,
  messageContext: (channelID: string, sessionID: string, messageID: string) =>
    ["outbox", "message-context", channelID, sessionID, messageID] as const,
};

export function formatDraftCount(count: number): string {
  return count > 99 ? "99+" : String(count);
}

const EXPANDED_STORAGE_KEY = "morning-outbox-expanded";

export function readOutboxExpandedGroups(): Record<"done" | "canceled", boolean> {
  try {
    const raw = sessionStorage.getItem(EXPANDED_STORAGE_KEY);
    if (!raw) return { done: false, canceled: false };
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    return {
      done: parsed?.done === true,
      canceled: parsed?.canceled === true,
    };
  } catch {
    return { done: false, canceled: false };
  }
}

export function writeOutboxExpandedGroups(next: Record<"done" | "canceled", boolean>) {
  try {
    sessionStorage.setItem(EXPANDED_STORAGE_KEY, JSON.stringify(next));
  } catch {
    return;
  }
}

export function markOutboxGroupExpanded(group: OutboxGroupID) {
  if (group !== "done" && group !== "canceled") return;
  const current = readOutboxExpandedGroups();
  if (!current[group]) {
    writeOutboxExpandedGroups({ ...current, [group]: true });
  }
}

/**
 * useOutboxGroup fetches one status group independently so 500 done rows never starve active drafts/failures (SPEC §4.2).
 * When collapsed, issues only a `limit=1` count query; when expanded, pages backwards from `before=END` with `limit=50`.
 */
export function useOutboxGroup(
  group: OutboxGroupID,
  filters: OutboxGroupFilters,
  options: { expanded: boolean; enabled?: boolean },
) {
  const { expanded, enabled = true } = options;
  const statusParam = OUTBOX_TAB_STATUS_QUERY[group];
  const normalizedFilters = useMemo<OutboxGroupFilters>(
    () => ({
      channelID: filters.channelID || undefined,
      botID: filters.botID || undefined,
      authorKind: filters.authorKind || undefined,
      requested: filters.requested || undefined,
      q: filters.q?.trim() || undefined,
    }),
    [filters.channelID, filters.botID, filters.authorKind, filters.requested, filters.q],
  );

  const countQuery = useQuery({
    queryKey: outboxKeys.group(group, normalizedFilters, "count"),
    enabled: enabled && !expanded,
    staleTime: 15_000,
    queryFn: async () => {
      const page = await unwrap<ListPage<OutboxTask>>(
        client.GET("/api/v1/outbox", {
          params: {
            query: compact({
              status: statusParam,
              channelID: normalizedFilters.channelID,
              botID: normalizedFilters.botID,
              authorKind: normalizedFilters.authorKind,
              requested: normalizedFilters.requested,
              q: normalizedFilters.q,
              limit: 1,
            }),
          },
        }),
      );
      return page.total ?? page.items?.length ?? 0;
    },
  });

  const listQuery = useInfiniteQuery({
    queryKey: outboxKeys.group(group, normalizedFilters, "list"),
    enabled: enabled && expanded,
    staleTime: 15_000,
    initialPageParam: "END" as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap<ListPage<OutboxTask>>(
        client.GET("/api/v1/outbox", {
          params: {
            query: compact({
              status: statusParam,
              channelID: normalizedFilters.channelID,
              botID: normalizedFilters.botID,
              authorKind: normalizedFilters.authorKind,
              requested: normalizedFilters.requested,
              q: normalizedFilters.q,
              before: pageParam,
              limit: 50,
            }),
          },
        }),
      ),
    getNextPageParam: (last) =>
      last.pagination?.has_more_before ? last.pagination.before_cursor : undefined,
  });

  const items = useMemo(() => {
    if (!expanded) return [] as OutboxTask[];
    const pages = listQuery.data?.pages ?? [];
    const seen = new Set<string>();
    const out: OutboxTask[] = [];
    for (const page of pages) {
      const list = [...(page.items ?? [])].reverse();
      for (const task of list) {
        if (!task.id || seen.has(task.id)) continue;
        seen.add(task.id);
        out.push(task);
      }
    }
    return out;
  }, [expanded, listQuery.data?.pages]);

  const firstPage = listQuery.data?.pages[0];
  const total = expanded
    ? (firstPage?.total ?? items.length)
    : (countQuery.data ?? 0);

  return {
    group,
    expanded,
    items,
    total,
    hasNextPage: expanded ? Boolean(listQuery.hasNextPage) : false,
    isFetchingNextPage: expanded ? listQuery.isFetchingNextPage : false,
    fetchNextPage: listQuery.fetchNextPage,
    isPending: expanded ? listQuery.isPending : countQuery.isPending,
    isFetching: expanded ? listQuery.isFetching : countQuery.isFetching,
    error: expanded ? listQuery.error : countQuery.error,
    retry: () => (expanded ? retryPage(listQuery) : void countQuery.refetch()),
    refetch: () => (expanded ? listQuery.refetch() : countQuery.refetch()),
  };
}

export function useOutboxWorkbenchGroups(
  filters: OutboxGroupFilters,
  options: {
    activeTab: OutboxStatusTab;
    manualExpanded: Record<"done" | "canceled", boolean>;
    enabled?: boolean;
  },
) {
  const { activeTab, manualExpanded, enabled = true } = options;
  const hasSearch = Boolean(filters.q?.trim());

  const draftExpanded = activeTab === "all" || activeTab === "draft";
  const failedExpanded = activeTab === "all" || activeTab === "failed";
  const activeExpanded = activeTab === "all" || activeTab === "active";
  const doneExpanded = activeTab === "done" || (activeTab === "all" && (hasSearch || manualExpanded.done));
  const canceledExpanded =
    activeTab === "canceled" || (activeTab === "all" && (hasSearch || manualExpanded.canceled));

  const draft = useOutboxGroup("draft", filters, { expanded: draftExpanded, enabled });
  const failed = useOutboxGroup("failed", filters, { expanded: failedExpanded, enabled });
  const active = useOutboxGroup("active", filters, { expanded: activeExpanded, enabled });
  const done = useOutboxGroup("done", filters, { expanded: doneExpanded, enabled });
  const canceled = useOutboxGroup("canceled", filters, { expanded: canceledExpanded, enabled });

  const counts = {
    all: draft.total + failed.total + active.total + done.total + canceled.total,
    draft: draft.total,
    failed: failed.total,
    active: active.total,
    done: done.total,
    canceled: canceled.total,
  };

  const isFetching =
    draft.isFetching || failed.isFetching || active.isFetching || done.isFetching || canceled.isFetching;

  const refetchAll = () => {
    void draft.refetch();
    void failed.refetch();
    void active.refetch();
    void done.refetch();
    void canceled.refetch();
  };

  return {
    groups: { draft, failed, active, done, canceled },
    counts,
    isFetching,
    refetchAll,
  };
}

/**
 * usePendingOutboxDraftCount reads the exact count of pending outbox drafts via limit=1.
 * Freshness is driven by AppLayout's WebSocket subscription to outbox.* events and local invalidation.
 */
export function usePendingOutboxDraftCount(enabled = true) {
  return useQuery({
    queryKey: outboxKeys.draftCount(),
    enabled,
    staleTime: 30_000,
    queryFn: async () => {
      const page = await unwrap<ListPage<OutboxTask>>(
        client.GET("/api/v1/outbox", { params: { query: { status: "draft", limit: 1 } } }),
      );
      return page.total ?? page.items.length;
    },
  });
}
