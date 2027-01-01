import { queryOptions, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState, useSyncExternalStore, type RefObject } from "react";
import { client, unwrap, type Message, type Page, type Schemas } from "./api";
import {
  ChatTurnCoordinator,
  type ChatPermissionMode,
  type ChatTurnCoordinatorPorts,
} from "./chat-turn-coordinator";
import { CursorTracker } from "./query";

export {
  ChatTurnCoordinator,
  DRAFT_QUEUE_PREFIX,
  draftQueueKey,
  isDraftQueueKey,
  selectStopping,
  type ChatEnqueuePayload,
  type ChatPendingMessage,
  type ChatPermissionMode,
  type ChatQueueEditState,
  type ChatQueuedMessage,
  type ChatSessionSummary,
  type ChatSteerPayload,
  type ChatStoppingTarget,
  type ChatStreamReconcileContext,
  type ChatStreamReconcileResult,
  type ChatSubmitPayload,
  type ChatTurnCoordinatorPorts,
  type ChatTurnDraftState,
  type ChatTurnEffects,
  type ChatTurnReader,
  type ChatTurnScopeState,
  type ChatTurnSnapshot,
  type ChatTurnTransport,
} from "./chat-turn-coordinator";

/**
 * resolveConfigPermission extracts the server-confirmed permissionMode from chat config.
 * Optimistic model/reasoning/fast cache writes before config loads leave permissionMode undefined.
 */
export function resolveConfigPermission(
  config: Partial<Schemas["http.ChatConfigResp"]> | undefined,
): ChatPermissionMode | undefined {
  return config?.permissionMode || undefined;
}

/**
 * shouldFocusDock returns true only when document focus is unset, already inside the Dock,
 * or inside the replaced Composer area—never stealing focus from search bars, title rename inputs,
 * sidebar controls, or dialogs.
 */
export function shouldFocusDock(dockRoot: HTMLElement | null): boolean {
  const active = document.activeElement;
  if (!active || active === document.body || active === document.documentElement) return true;
  if (dockRoot && dockRoot.contains(active)) return true;
  if (active instanceof HTMLElement && active.closest("[data-chat-dock], [data-assistant-composer]")) return true;
  return false;
}

/**
 * useChatTurnCoordinator binds a StrictMode-safe ChatTurnCoordinator to React via useSyncExternalStore
 * and reconciles idle stopping state and serial queue dequeue after each committed render.
 */
export function useChatTurnCoordinator(portsRef: RefObject<ChatTurnCoordinatorPorts | null>) {
  const [coordinator] = useState(
    () =>
      new ChatTurnCoordinator(() => {
        if (!portsRef.current) throw new Error("ChatTurnCoordinator ports must be assigned before use");
        return portsRef.current;
      }),
  );
  const snapshot = useSyncExternalStore(coordinator.subscribe, coordinator.getSnapshot, coordinator.getSnapshot);

  useEffect(() => {
    if (!portsRef.current) return;
    coordinator.reconcileIdle();
    void coordinator.dequeueIfReady();
  });

  return { coordinator, snapshot } as const;
}

export const chatKeys = {
  sessionsPrefix: () => ["chat-sessions"] as const,
  mixedSessions: () => ["chat-sessions", "mixed"] as const,
  searchSessions: (keyword: string) => ["chat-sessions", "search", keyword] as const,
  botRecentPrefix: () => ["chat-sessions-recent"] as const,
  botRecentSessions: (botID: string) => ["chat-sessions-recent", botID] as const,
  sessions: (keyword = "") => (keyword ? (["chat-sessions", "search", keyword] as const) : (["chat-sessions", "mixed"] as const)),
  messages: (sessionID: string) => ["chat-messages", sessionID] as const,
  library: (sessionID: string | undefined) => ["chat-library", sessionID] as const,
  config: () => ["chat-config"] as const,
};

export function chatConfigQuery() {
  return queryOptions({
    queryKey: chatKeys.config(),
    queryFn: async ({ signal }) => {
      const res = await unwrap<Schemas["http.ChatConfigResp"]>(client.GET("/api/v1/chat/config", { signal }));
      return { ...res, permissionMode: res.permissionMode ?? "standard" };
    },
  });
}

export function useChatSession(sessionID?: string) {
  return useQuery({
    queryKey: chatKeys.library(sessionID),
    enabled: !!sessionID,
    queryFn: () => unwrap<Schemas["http.ChatSessionResp"]>(client.GET("/api/v1/chat/sessions/{sessionID}", { params: { path: { sessionID: sessionID! } } })),
  });
}

/** useBotRecentSessions loads up to 5 recent conversations for a Bot welcome screen. */
export function useBotRecentSessions(botID?: string, enabled = true) {
  return useQuery({
    queryKey: chatKeys.botRecentSessions(botID ?? ""),
    enabled: Boolean(botID && enabled),
    queryFn: async ({ signal }) => {
      const page = await unwrap<Page<Schemas["http.ChatSessionResp"]>>(
        client.GET("/api/v1/chat/sessions", {
          params: { query: { botID: botID!, limit: 5 } },
          signal,
        }),
      );
      return page.items ?? [];
    },
  });
}

export function useChatMessages(sessionID?: string) {
  const pageTracker = useRef(new CursorTracker("before"));
  return useInfiniteQuery({
    queryKey: chatKeys.messages(sessionID ?? ""),
    initialPageParam: undefined as string | undefined,
    enabled: !!sessionID,
    queryFn: async ({ pageParam }) => {
      const page = await unwrap<Page<Message>>(
        client.GET("/api/v1/chat/sessions/{sessionID}/messages", {
          params: { path: { sessionID: sessionID! }, query: { before: pageParam, limit: 100 } },
        }),
      );
      if (!pageParam) pageTracker.current.reset();
      return pageTracker.current.accept(page, pageParam);
    },
    getNextPageParam: (last) => (last.pagination.has_more_before ? last.pagination.before_cursor : undefined),
  });
}
