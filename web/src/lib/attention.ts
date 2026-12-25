import { useInfiniteQuery, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { client, unwrap, type Schemas } from "@/lib/api";
import { useEvents, type CloudEvent } from "@/lib/events";
import { acquireSharedLiveRefresher, refreshLive, type CoalescedLiveRefresher } from "@/lib/live-cache";
import { outboxKeys } from "@/lib/outbox";
import { object } from "@/lib/workspace";

export type AttentionBucket = "all" | "outbox" | "action" | "question" | "attention" | "resolved";
export type AttentionResp = Schemas["http.AttentionResp"];
export type AttentionItem = Schemas["http.AttentionItemResp"];
export type PendingAction = Schemas["http.PendingActionResp"];
export type PendingActionEditableField = Schemas["http.PendingActionEditableFieldResp"];
export type ChatApproval = Schemas["http.ChatApprovalResp"];

export const ATTENTION_PENDING_LIMIT = 500;
export const ATTENTION_RESOLVED_LIMIT = 50;

export const attentionKeys = {
  all: () => ["attention"] as const,
  bucket: (bucket: AttentionBucket, botID = "", q = "") => ["attention", bucket, botID, q] as const,
  resolved: (botID = "", q = "") => ["attention", "resolved-pages", botID, q] as const,
  directActionAll: () => ["pending-action-direct"] as const,
  directAction: (actionID: string) => ["pending-action-direct", actionID] as const,
};

export function useAttention(bucket: AttentionBucket, enabled = true, botID = "", q = "") {
  return useQuery({
    queryKey: attentionKeys.bucket(bucket, botID, q),
    enabled,
    staleTime: 15_000,
    queryFn: () =>
      unwrap<AttentionResp>(
        client.GET("/api/v1/attention", {
          params: {
            query: {
              bucket,
              limit: bucket === "resolved" ? ATTENTION_RESOLVED_LIMIT : ATTENTION_PENDING_LIMIT,
              ...(botID ? { botID } : {}),
              ...(q ? { q } : {}),
            },
          },
        }),
      ),
  });
}

export function useResolvedAttention(enabled = true, botID = "", q = "") {
  return useInfiniteQuery({
    queryKey: attentionKeys.resolved(botID, q),
    enabled,
    staleTime: 15_000,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap<AttentionResp>(
        client.GET("/api/v1/attention", {
          params: {
            query: {
              bucket: "resolved",
              limit: ATTENTION_RESOLVED_LIMIT,
              ...(botID ? { botID } : {}),
              ...(q ? { q } : {}),
              ...(pageParam ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    getNextPageParam: (last) => last.nextCursor || undefined,
  });
}

export function generateApprovalRequestID(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  return `req_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`;
}

/**
 * useDebouncedSearch maintains a local search input synced with an external query param
 * and returns a trimmed, debounced query string for backend filtering.
 * When `onCommit` is provided, it runs whenever the debounced value diverges from the external value.
 */
export function useDebouncedSearch(
  externalValue: string,
  delayMs = 180,
  onCommit?: (debounced: string) => void,
) {
  const [input, setInput] = useState(externalValue);
  const [debounced, setDebounced] = useState(externalValue.trim());
  const onCommitRef = useRef(onCommit);

  useEffect(() => {
    onCommitRef.current = onCommit;
  });

  useEffect(() => {
    setInput(externalValue);
    setDebounced(externalValue.trim());
  }, [externalValue]);

  useEffect(() => {
    const trimmed = input.trim();
    const timer = window.setTimeout(() => {
      setDebounced(trimmed);
      if (trimmed !== externalValue.trim()) {
        onCommitRef.current?.(trimmed);
      }
    }, delayMs);
    return () => window.clearTimeout(timer);
  }, [input, delayMs, externalValue]);

  return [input, setInput, debounced, setDebounced] as const;
}

const MAX_SEEN_ATTENTION_EVENTS = 500;
const seenAttentionEventsByClient = new WeakMap<QueryClient, Set<string>>();

function getSeenAttentionEvents(queryClient: QueryClient): Set<string> {
  let set = seenAttentionEventsByClient.get(queryClient);
  if (!set) {
    set = new Set<string>();
    seenAttentionEventsByClient.set(queryClient, set);
  }
  return set;
}

function attentionEventVersionKey(event: CloudEvent): string {
  const data = object(event.data);
  const entityID =
    (typeof data.outboxID === "string" && data.outboxID) ||
    (typeof data.actionID === "string" && data.actionID) ||
    (typeof data.entryID === "string" && data.entryID) ||
    (typeof data.botID === "string" && data.botID) ||
    event.source ||
    "";
  const status = typeof data.status === "string" ? data.status : typeof data.state === "string" ? data.state : "";
  const revision = typeof data.revision === "number" ? String(data.revision) : "";
  const version =
    event.type === "outbox.updated"
      ? (event.id || (revision ? `${revision}:${status}` : status))
      : (revision || status || event.id || "");
  return entityID && version ? `${event.type}:${entityID}:${version}` : "";
}

/**
 * useAttentionLiveRefresh subscribes to live outbox/attention WebSocket events and coalesces
 * bursts per exact active QueryKey with a leading-edge + 1200ms trailing window and event deduplication.
 * Shares one CoalescedLiveRefresher per QueryClient across AppLayout and OutboxPage.
 */
export function useAttentionLiveRefresh(windowMs = 1200, enabled = true) {
  const queryClient = useQueryClient();
  const refresherRef = useRef<CoalescedLiveRefresher | null>(null);

  useEffect(() => {
    if (!enabled) {
      refresherRef.current = null;
      return;
    }
    const { refresher, release } = acquireSharedLiveRefresher(queryClient, windowMs);
    refresherRef.current = refresher;
    return () => {
      release();
      if (refresherRef.current === refresher) {
        refresherRef.current = null;
      }
    };
  }, [queryClient, windowMs, enabled]);

  const scheduleActive = (event?: CloudEvent) => {
    if (!enabled) return;
    const refresher = refresherRef.current;
    if (!refresher) return;
    refresher.scheduleMatching({ queryKey: outboxKeys.all(), type: "active" });
    refresher.scheduleMatching({ queryKey: attentionKeys.all(), type: "active" });
    refreshLive(queryClient, { queryKey: outboxKeys.all(), type: "inactive" });
    refreshLive(queryClient, { queryKey: attentionKeys.all(), type: "inactive" });
    if (!event) {
      refresher.scheduleMatching({ queryKey: attentionKeys.directActionAll(), type: "active" });
      return;
    }
    if (event.type === "pending_action.updated") {
      const data = object(event.data);
      const actionID =
        (typeof data.actionID === "string" && data.actionID) ||
        (event.source.startsWith("/pending-actions/") ? event.source.slice("/pending-actions/".length) : "");
      if (actionID) {
        refresher.scheduleMatching({
          queryKey: attentionKeys.directAction(actionID),
          exact: true,
          type: "active",
        });
      } else {
        refresher.scheduleMatching({ queryKey: attentionKeys.directActionAll(), type: "active" });
      }
      return;
    }
    if (event.type === "bot.updated") {
      refresher.scheduleMatching({ queryKey: attentionKeys.directActionAll(), type: "active" });
    }
  };

  useEvents(
    (event) => {
      if (!enabled) return;
      if (
        !event.type.startsWith("outbox.") &&
        event.type !== "pending_action.updated" &&
        event.type !== "chat.approval.updated" &&
        event.type !== "bot.updated"
      ) {
        return;
      }
      const dedupKey = attentionEventVersionKey(event);
      if (dedupKey) {
        const seen = getSeenAttentionEvents(queryClient);
        if (seen.has(dedupKey)) return;
        if (seen.size >= MAX_SEEN_ATTENTION_EVENTS) {
          const oldest = seen.values().next().value;
          if (oldest !== undefined) seen.delete(oldest);
        }
        seen.add(dedupKey);
      }
      scheduleActive(event);
    },
    () => scheduleActive(),
  );
}
