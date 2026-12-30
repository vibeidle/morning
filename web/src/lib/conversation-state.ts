import { useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction } from "react";
import type { Message } from "./api";
import type { ChatSearchParams } from "./chat-link";
import { stopAllPlayback } from "./media-playback";
import type { SessionPayload } from "./session-payload";
import { computeUnreadAnchorID } from "./timeline";

const MAX_RETURN_STACK = 10;

export type ReturnSpot = {
  messageID: string;
  time?: string;
  offsetTopPx: number;
  searchParams: ChatSearchParams;
};

export type PendingRestore = {
  spot: ReturnSpot;
  seq: number;
};

export type ConversationInspectorTab = "info" | "members" | "media" | "files" | "links";

export type RightPanelState =
  | { kind: "none" }
  | { kind: "inspector"; tab: ConversationInspectorTab }
  | { kind: "thread"; message: Message };

export type FlashTarget = {
  messageID: string;
  excerpt?: string;
  seq: number;
};

/** Compare two ChatSearchParams objects field-by-field. */
export function sameSearchParams(a: ChatSearchParams, b: ChatSearchParams): boolean {
  return (
    (a.message ?? "") === (b.message ?? "") &&
    (a.at ?? "") === (b.at ?? "") &&
    (a.date ?? "") === (b.date ?? "") &&
    (a.start ?? "") === (b.start ?? "") &&
    (a.end ?? "") === (b.end ?? "") &&
    (a.sender ?? "") === (b.sender ?? "") &&
    (a.type ?? "") === (b.type ?? "")
  );
}

/**
 * useConversationSessionState owns session-persistent return stack, pending restore,
 * highlight flash timer, unified right panel mutual exclusion, and playback cleanup.
 */
export function useConversationSessionState({
  channelID,
  sessionID,
  asideOpen,
  closeAside,
}: {
  channelID: string;
  sessionID: string;
  asideOpen?: boolean;
  closeAside?: () => void;
}) {
  const [returnStack, setReturnStack] = useState<ReturnSpot[]>([]);
  const returnStackRef = useRef<ReturnSpot[]>([]);
  const [pendingRestore, setPendingRestore] = useState<PendingRestore | null>(null);
  const [activeRightPanel, setActiveRightPanel] = useState<RightPanelState>({ kind: "none" });
  const activeRightPanelRef = useRef<RightPanelState>({ kind: "none" });
  activeRightPanelRef.current = activeRightPanel;
  const [flashTarget, setFlashTarget] = useState<FlashTarget | null>(null);
  const [pinnedIndex, setPinnedIndex] = useState(0);
  const [unreadAnchorID, setUnreadAnchorID] = useState<string | undefined>(undefined);
  const unreadComputedRef = useRef(false);
  const pendingFlashRef = useRef<{ messageID: string; excerpt?: string } | null>(null);
  const flashTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const flashSeqRef = useRef(0);
  const restoreSeqRef = useRef(0);

  useEffect(() => {
    return () => {
      stopAllPlayback();
      clearTimeout(flashTimerRef.current);
    };
  }, [channelID, sessionID]);

  useEffect(() => {
    if (asideOpen) {
      setActiveRightPanel({ kind: "none" });
    }
  }, [asideOpen]);

  const setRightPanel = useCallback(
    (updater: RightPanelState | ((prev: RightPanelState) => RightPanelState)) => {
      const next = typeof updater === "function" ? updater(activeRightPanelRef.current) : updater;
      activeRightPanelRef.current = next;
      setActiveRightPanel(next);
      if (next.kind !== "none" && asideOpen) {
        closeAside?.();
      }
    },
    [asideOpen, closeAside],
  );

  const triggerFlash = useCallback((messageID: string, excerpt?: string) => {
    pendingFlashRef.current = null;
    clearTimeout(flashTimerRef.current);
    const seq = ++flashSeqRef.current;
    setFlashTarget({ messageID, excerpt, seq });
    flashTimerRef.current = setTimeout(() => {
      setFlashTarget((curr) => (curr?.seq === seq ? null : curr));
    }, 2500);
  }, []);

  const queueFlash = useCallback((messageID: string, excerpt?: string) => {
    clearTimeout(flashTimerRef.current);
    setFlashTarget(null);
    pendingFlashRef.current = { messageID, excerpt };
  }, []);

  const consumePendingFlash = useCallback((messageID: string): string | undefined => {
    const pending = pendingFlashRef.current;
    if (!pending || pending.messageID !== messageID) return undefined;
    pendingFlashRef.current = null;
    return pending.excerpt;
  }, []);

  const pushReturnSpot = useCallback((spot: ReturnSpot) => {
    const next = [...returnStackRef.current.slice(-(MAX_RETURN_STACK - 1)), spot];
    returnStackRef.current = next;
    setReturnStack(next);
  }, []);

  const popReturnSpot = useCallback((): ReturnSpot | undefined => {
    const curr = returnStackRef.current;
    if (curr.length === 0) return undefined;
    const popped = curr[curr.length - 1];
    const next = curr.slice(0, -1);
    returnStackRef.current = next;
    setReturnStack(next);
    return popped;
  }, []);

  const clearReturnStack = useCallback(() => {
    returnStackRef.current = [];
    setReturnStack([]);
  }, []);

  const beginRestore = useCallback((spot: ReturnSpot) => {
    const seq = ++restoreSeqRef.current;
    setPendingRestore({ spot, seq });
  }, []);

  const clearPendingRestore = useCallback(() => {
    setPendingRestore(null);
  }, []);

  return {
    returnStack,
    pushReturnSpot,
    popReturnSpot,
    clearReturnStack,
    pendingRestore,
    beginRestore,
    clearPendingRestore,
    activeRightPanel,
    setRightPanel,
    flashTarget,
    triggerFlash,
    queueFlash,
    consumePendingFlash,
    pinnedIndex,
    setPinnedIndex,
    unreadAnchorID,
    unreadComputedRef,
    setUnreadAnchorID,
  };
}

/**
 * useConversationWindowLifecycle runs the window-scoped effects for unread anchor freezing,
 * M8 return-stack fallback navigation, located-message flash, selection pruning, and Esc arbitration.
 */
export function useConversationWindowLifecycle({
  items,
  messagesSuccess,
  messagesFetching,
  hasPreviousPage,
  atNewest,
  detached,
  isFilteredOrJumped,
  onClearNewMessages,
  filtered,
  sessionLoaded,
  sessionFetching,
  sessionPayload,
  unreadComputedRef,
  setUnreadAnchorID,
  pendingRestore,
  currentSearchParams,
  locating,
  located,
  messageID,
  failure,
  scanExhausted,
  onFallbackLocate,
  clearPendingRestore,
  flashTarget,
  triggerFlash,
  consumePendingFlash,
  selectMode,
  setSelectMode,
  setSelectedIDs,
  hasReplyTarget,
  clearReplyTarget,
  findOpen,
  closeFind,
  rightPanelOpen,
  closeRightPanel,
}: {
  items: readonly Message[];
  messagesSuccess: boolean;
  messagesFetching: boolean;
  hasPreviousPage: boolean;
  atNewest: boolean;
  detached: boolean;
  isFilteredOrJumped: boolean;
  onClearNewMessages: () => void;
  filtered: boolean;
  sessionLoaded: boolean;
  sessionFetching: boolean;
  sessionPayload: SessionPayload;
  unreadComputedRef: React.MutableRefObject<boolean>;
  setUnreadAnchorID: Dispatch<SetStateAction<string | undefined>>;
  pendingRestore: PendingRestore | null;
  currentSearchParams: ChatSearchParams;
  locating: boolean;
  located: boolean;
  messageID?: string;
  failure: unknown;
  scanExhausted: boolean;
  onFallbackLocate: (targetID: string, time?: string) => void;
  clearPendingRestore: () => void;
  flashTarget: FlashTarget | null;
  triggerFlash: (messageID: string, excerpt?: string) => void;
  consumePendingFlash: (messageID: string) => string | undefined;
  selectMode: boolean;
  setSelectMode: Dispatch<SetStateAction<boolean>>;
  setSelectedIDs: Dispatch<SetStateAction<Set<string>>>;
  hasReplyTarget: boolean;
  clearReplyTarget: () => void;
  findOpen: boolean;
  closeFind: () => void;
  rightPanelOpen: boolean;
  closeRightPanel: () => void;
}) {
  useEffect(() => {
    if (!detached && atNewest && !isFilteredOrJumped) {
      onClearNewMessages();
    }
  }, [detached, atNewest, isFilteredOrJumped, onClearNewMessages]);

  useEffect(() => {
    if (
      unreadComputedRef.current ||
      !messagesSuccess ||
      messagesFetching ||
      items.length === 0 ||
      !sessionLoaded ||
      sessionFetching ||
      filtered
    ) {
      return;
    }
    const anchorID = computeUnreadAnchorID(items, sessionPayload, { atNewest });
    if (anchorID) {
      unreadComputedRef.current = true;
      setUnreadAnchorID(anchorID);
    } else if (atNewest) {
      unreadComputedRef.current = true;
    }
  }, [
    messagesSuccess,
    messagesFetching,
    items,
    atNewest,
    filtered,
    sessionLoaded,
    sessionFetching,
    sessionPayload,
    unreadComputedRef,
    setUnreadAnchorID,
  ]);

  useEffect(() => {
    if (!pendingRestore || !messagesSuccess) return;
    const targetID = pendingRestore.spot.messageID;
    const onSpotWindow = sameSearchParams(pendingRestore.spot.searchParams, currentSearchParams);
    const onFallback = locating && messageID === targetID;
    if (!onSpotWindow && !onFallback) return;
    const hasTarget = items.some((m) => m.id === targetID);
    if (hasTarget) return;
    if (onFallback) {
      if (failure || scanExhausted || !hasPreviousPage) {
        clearPendingRestore();
      }
      return;
    }
    onFallbackLocate(targetID, pendingRestore.spot.time);
  }, [
    pendingRestore,
    messagesSuccess,
    hasPreviousPage,
    items,
    locating,
    messageID,
    currentSearchParams,
    failure,
    scanExhausted,
    onFallbackLocate,
    clearPendingRestore,
  ]);

  const flashedUrlTargetRef = useRef<string | undefined>(undefined);

  useEffect(() => {
    if (
      locating &&
      located &&
      messageID &&
      flashedUrlTargetRef.current !== messageID &&
      items.some((m) => m.id === messageID)
    ) {
      flashedUrlTargetRef.current = messageID;
      const excerpt = consumePendingFlash(messageID);
      if (!flashTarget || flashTarget.messageID !== messageID || excerpt !== undefined) {
        triggerFlash(messageID, excerpt);
      }
    }
  }, [locating, located, messageID, items, flashTarget, triggerFlash, consumePendingFlash]);

  useEffect(() => {
    if (!selectMode) return;
    setSelectedIDs((prev) => {
      const present = new Set(items.map((m) => m.id));
      let changed = false;
      const next = new Set<string>();
      for (const id of prev) {
        if (present.has(id)) next.add(id);
        else changed = true;
      }
      return changed ? next : prev;
    });
  }, [items, selectMode, setSelectedIDs]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      const hasOpenOverlay = Boolean(
        document.querySelector('[data-state="open"][role="dialog"], [data-state="open"][role="alertdialog"], [data-state="open"][role="menu"]'),
      );
      if (hasOpenOverlay) return;
      if (selectMode) {
        event.preventDefault();
        setSelectMode(false);
        setSelectedIDs(new Set());
        return;
      }
      if (hasReplyTarget) {
        event.preventDefault();
        clearReplyTarget();
        return;
      }
      if (findOpen) {
        event.preventDefault();
        closeFind();
        return;
      }
      if (rightPanelOpen) {
        event.preventDefault();
        closeRightPanel();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [
    selectMode,
    setSelectMode,
    setSelectedIDs,
    hasReplyTarget,
    clearReplyTarget,
    findOpen,
    closeFind,
    rightPanelOpen,
    closeRightPanel,
  ]);
}
