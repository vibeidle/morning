import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState, type RefObject } from "react";
import { client, unwrap, type EventLogPage, type EventLogSummary } from "./api";
import { durableEventType, isPluginEmittedEvent, matchPattern } from "./event-policy";
import { channelOf, events, useEvents, type CloudEvent } from "./events";

const MAX_PENDING_IDS = 500;
const REFRESH_CHUNK_SIZE = 200;

export interface EventsHubActiveFilters {
  outcome: string;
  channelID: string;
  selectedTypes: readonly string[];
  q: string;
  sessionID: string;
  messageID: string;
  automationID: string;
  from?: string;
  to?: string;
}

/** isLiveTimeRange reports whether a time range can still receive new live events (no `to` or `to > now`). */
export function isLiveTimeRange(to?: string, nowMs = Date.now()): boolean {
  if (!to) return true;
  const toMs = Date.parse(to);
  if (!Number.isFinite(toMs)) return true;
  return toMs > nowMs;
}

function addCapped(set: Set<string>, id: string, limit = MAX_PENDING_IDS): boolean {
  if (set.has(id) || set.size >= limit) return false;
  set.add(id);
  return true;
}

/**
 * useEventsHubLive owns real-time outcome updates, debounced arrivals, gap resyncs,
 * and drop-count-triggered row refreshes for the Events Hub page.
 */
export function useEventsHubLive(options: {
  enabled: boolean;
  view: "acted" | "any" | "live";
  channelID: string;
  selectedTypes: readonly string[];
  outcome?: string;
  q?: string;
  sessionID?: string;
  messageID?: string;
  automationID?: string;
  from?: string;
  to?: string;
  resolveTimeBounds?: () => { from?: string; to?: string };
  isClosedCustomRange?: boolean;
  queryKeyToken: string;
  baseDataUpdatedAt?: number;
  firstPage?: EventLogPage;
  pageCount?: number;
  visibleIDs: readonly string[];
  selectedEventID: string;
  scrollRef: RefObject<HTMLDivElement | null>;
  webhookUnackedDrops?: number;
  refetchLog: () => Promise<{ data?: { pages?: EventLogPage[] } }>;
}) {
  const {
    enabled,
    view,
    channelID,
    selectedTypes,
    outcome,
    q = "",
    sessionID = "",
    messageID = "",
    automationID = "",
    from,
    to,
    resolveTimeBounds,
    isClosedCustomRange,
    queryKeyToken,
    baseDataUpdatedAt = 0,
    firstPage,
    pageCount = 0,
    visibleIDs,
    selectedEventID,
    scrollRef,
    webhookUnackedDrops,
    refetchLog,
  } = options;

  const effectiveOutcome = outcome ?? (view === "any" ? "any" : "acted");
  const queryClient = useQueryClient();
  const [patchedByID, setPatchedByID] = useState<Record<string, EventLogSummary>>({});
  const [freshIDs, setFreshIDs] = useState<ReadonlySet<string>>(() => new Set());
  const [pendingCount, setPendingCount] = useState(0);

  const visibleIDSetRef = useRef<Set<string>>(new Set(visibleIDs));
  visibleIDSetRef.current = new Set(visibleIDs);

  const selectedEventIDRef = useRef(selectedEventID);
  selectedEventIDRef.current = selectedEventID;

  const filtersRef = useRef<EventsHubActiveFilters>({
    outcome: effectiveOutcome,
    channelID,
    selectedTypes,
    q,
    sessionID,
    messageID,
    automationID,
    from,
    to,
  });
  filtersRef.current = {
    outcome: effectiveOutcome,
    channelID,
    selectedTypes,
    q,
    sessionID,
    messageID,
    automationID,
    from,
    to,
  };

  const queryKeyTokenRef = useRef(queryKeyToken);
  queryKeyTokenRef.current = queryKeyToken;

  const resolveTimeBoundsRef = useRef(resolveTimeBounds);
  resolveTimeBoundsRef.current = resolveTimeBounds;

  const patchSeqCounterRef = useRef(0);
  const patchEpochRef = useRef(0);
  const patchSeqByIDRef = useRef<Map<string, number>>(new Map());

  const arriveTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const verifyTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const freshTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const pendingEventIDsRef = useRef<Set<string>>(new Set());
  const unverifiedCandidateIDsRef = useRef<Set<string>>(new Set());
  const prevUnackedDropsRef = useRef<number | undefined>(undefined);
  const prevBaseDataUpdatedAtRef = useRef<number>(baseDataUpdatedAt);
  const prevFirstPageRef = useRef<EventLogPage | undefined>(firstPage);
  const prevPageCountRef = useRef<number>(pageCount);

  const clearPatches = useCallback(() => {
    patchEpochRef.current += 1;
    patchSeqByIDRef.current.clear();
    setPatchedByID({});
  }, []);

  useEffect(() => {
    clearPatches();
    setPendingCount(0);
    pendingEventIDsRef.current.clear();
    unverifiedCandidateIDsRef.current.clear();
    if (arriveTimerRef.current !== undefined) {
      clearTimeout(arriveTimerRef.current);
      arriveTimerRef.current = undefined;
    }
    if (verifyTimerRef.current !== undefined) {
      clearTimeout(verifyTimerRef.current);
      verifyTimerRef.current = undefined;
    }
  }, [clearPatches, queryKeyToken]);

  useEffect(() => {
    const firstPageChanged = firstPage !== prevFirstPageRef.current;
    const grewPagesOnly =
      !firstPageChanged &&
      pageCount > prevPageCountRef.current &&
      prevPageCountRef.current > 0;
    prevFirstPageRef.current = firstPage;
    prevPageCountRef.current = pageCount;
    if (baseDataUpdatedAt > 0 && baseDataUpdatedAt !== prevBaseDataUpdatedAtRef.current) {
      prevBaseDataUpdatedAtRef.current = baseDataUpdatedAt;
      if (!grewPagesOnly) {
        clearPatches();
      }
    }
  }, [baseDataUpdatedAt, clearPatches, firstPage, pageCount]);

  useEffect(() => {
    const visible = visibleIDSetRef.current;
    setPatchedByID((prev) => {
      let changed = false;
      const next: Record<string, EventLogSummary> = {};
      for (const [id, row] of Object.entries(prev)) {
        if (visible.has(id)) {
          next[id] = row;
        } else {
          changed = true;
          patchSeqByIDRef.current.delete(id);
        }
      }
      return changed ? next : prev;
    });
  }, [visibleIDs]);

  const isAtTopCalm = useCallback(() => {
    const box = scrollRef.current;
    return !selectedEventIDRef.current && (!box || box.scrollTop < 8);
  }, [scrollRef]);

  const currentTimeBounds = useCallback(() => {
    if (resolveTimeBoundsRef.current) return resolveTimeBoundsRef.current();
    return { from: filtersRef.current.from, to: filtersRef.current.to };
  }, []);

  const isRangeLive = useCallback(() => {
    if (isClosedCustomRange) return false;
    return isLiveTimeRange(currentTimeBounds().to);
  }, [currentTimeBounds, isClosedCustomRange]);

  useEffect(() => {
    if (selectedEventID && pendingEventIDsRef.current.size > 0) {
      setPendingCount(pendingEventIDsRef.current.size);
    }
  }, [selectedEventID]);

  const refreshVisibleIDs = useCallback(async (ids: string[]) => {
    if (ids.length === 0) return;
    const unique = [...new Set(ids)];
    const epoch = patchEpochRef.current;
    for (let offset = 0; offset < unique.length; offset += REFRESH_CHUNK_SIZE) {
      const batch = unique.slice(offset, offset + REFRESH_CHUNK_SIZE);
      const seq = ++patchSeqCounterRef.current;
      for (const id of batch) {
        patchSeqByIDRef.current.set(id, seq);
      }
      try {
        const page = await unwrap<EventLogPage>(
          client.GET("/api/v1/events/log", {
            params: { query: { ids: batch.join(","), outcome: "any", limit: batch.length } as never },
          }),
        );
        if (epoch !== patchEpochRef.current) return;
        if (page.items.length > 0) {
          setPatchedByID((prev) => {
            let changed = false;
            const next = { ...prev };
            for (const item of page.items) {
              if (patchSeqByIDRef.current.get(item.eventID) === seq && visibleIDSetRef.current.has(item.eventID)) {
                next[item.eventID] = item;
                changed = true;
              }
            }
            return changed ? next : prev;
          });
        }
      } catch {
        continue;
      }
    }
  }, []);

  const loadNewArrivals = useCallback(async () => {
    const knownBefore = new Set(visibleIDSetRef.current);
    pendingEventIDsRef.current.clear();
    unverifiedCandidateIDsRef.current.clear();
    setPendingCount(0);
    if (arriveTimerRef.current !== undefined) {
      clearTimeout(arriveTimerRef.current);
      arriveTimerRef.current = undefined;
    }
    const result = await refetchLog();
    clearPatches();
    const firstItems = result.data?.pages?.[0]?.items ?? [];
    const arrived = new Set<string>();
    for (const item of firstItems) {
      if (!knownBefore.has(item.eventID)) arrived.add(item.eventID);
    }
    if (arrived.size > 0) {
      setFreshIDs(arrived);
      if (freshTimerRef.current !== undefined) clearTimeout(freshTimerRef.current);
      freshTimerRef.current = setTimeout(() => {
        freshTimerRef.current = undefined;
        setFreshIDs(new Set());
      }, 1400);
    }
  }, [clearPatches, refetchLog]);

  const scheduleArrivalCheck = useCallback(() => {
    if (arriveTimerRef.current !== undefined) return;
    arriveTimerRef.current = setTimeout(() => {
      arriveTimerRef.current = undefined;
      if (pendingEventIDsRef.current.size === 0) return;
      if (isAtTopCalm()) {
        void loadNewArrivals();
      } else {
        setPendingCount(pendingEventIDsRef.current.size);
      }
    }, 1200);
  }, [isAtTopCalm, loadNewArrivals]);

  const recordVerifiedArrivals = useCallback(
    (ids: readonly string[]) => {
      let added = false;
      for (const id of ids) {
        if (!visibleIDSetRef.current.has(id)) {
          if (addCapped(pendingEventIDsRef.current, id)) added = true;
        }
      }
      if (!added) return;
      if (isAtTopCalm()) {
        scheduleArrivalCheck();
      } else {
        setPendingCount(pendingEventIDsRef.current.size);
      }
    },
    [isAtTopCalm, scheduleArrivalCheck],
  );

  const flushCandidateVerification = useCallback(async () => {
    const candidates = [...unverifiedCandidateIDsRef.current];
    unverifiedCandidateIDsRef.current.clear();
    if (candidates.length === 0 || !isRangeLive()) return;
    const tokenAtStart = queryKeyTokenRef.current;
    const f = filtersRef.current;
    const bounds = currentTimeBounds();

    const matched: string[] = [];
    for (let offset = 0; offset < candidates.length; offset += REFRESH_CHUNK_SIZE) {
      const batch = candidates.slice(offset, offset + REFRESH_CHUNK_SIZE);
      const query: Record<string, unknown> = {
        ids: batch.join(","),
        outcome: f.outcome,
        limit: batch.length,
      };
      if (f.channelID) query.channelID = f.channelID;
      if (f.selectedTypes.length > 0) query.type = f.selectedTypes.join(",");
      if (f.q) query.q = f.q;
      if (f.sessionID) query.sessionID = f.sessionID;
      if (f.messageID) query.messageID = f.messageID;
      if (f.automationID) query.automationID = f.automationID;
      if (bounds.from) query.from = bounds.from;
      if (bounds.to) query.to = bounds.to;
      try {
        const page = await unwrap<EventLogPage>(
          client.GET("/api/v1/events/log", {
            params: { query: query as never },
          }),
        );
        if (tokenAtStart !== queryKeyTokenRef.current) return;
        for (const item of page.items) {
          matched.push(item.eventID);
        }
      } catch {
        continue;
      }
    }
    if (tokenAtStart !== queryKeyTokenRef.current || matched.length === 0) return;
    recordVerifiedArrivals(matched);
  }, [currentTimeBounds, isRangeLive, recordVerifiedArrivals]);

  const enqueueCandidateVerification = useCallback(
    (ids: readonly string[]) => {
      let added = false;
      for (const id of ids) {
        if (!visibleIDSetRef.current.has(id) && !pendingEventIDsRef.current.has(id)) {
          if (addCapped(unverifiedCandidateIDsRef.current, id)) added = true;
        }
      }
      if (!added) return;
      if (verifyTimerRef.current !== undefined) return;
      verifyTimerRef.current = setTimeout(() => {
        verifyTimerRef.current = undefined;
        void flushCandidateVerification();
      }, 200);
    },
    [flushCandidateVerification],
  );

  useEffect(() => {
    return () => {
      if (arriveTimerRef.current !== undefined) clearTimeout(arriveTimerRef.current);
      if (verifyTimerRef.current !== undefined) clearTimeout(verifyTimerRef.current);
      if (freshTimerRef.current !== undefined) clearTimeout(freshTimerRef.current);
    };
  }, []);

  useEffect(() => {
    if (webhookUnackedDrops === undefined) return;
    if (prevUnackedDropsRef.current !== undefined && prevUnackedDropsRef.current !== webhookUnackedDrops) {
      void refreshVisibleIDs([...visibleIDSetRef.current]);
      if (selectedEventIDRef.current) {
        void queryClient.invalidateQueries({ queryKey: ["event-detail", selectedEventIDRef.current] });
      }
    }
    prevUnackedDropsRef.current = webhookUnackedDrops;
  }, [queryClient, refreshVisibleIDs, webhookUnackedDrops]);

  const onStreamEvent = useCallback(
    (ev: CloudEvent) => {
      if (!enabled) return;
      if (ev.type === "event.outcome_updated") {
        const idsRaw = (ev.data as { eventIDs?: unknown } | null | undefined)?.eventIDs;
        if (!Array.isArray(idsRaw)) return;
        const ids = idsRaw.filter((x): x is string => typeof x === "string" && x.length > 0);
        if (ids.length === 0) return;

        const visibleHits = ids.filter((id) => visibleIDSetRef.current.has(id));
        if (visibleHits.length > 0) {
          void refreshVisibleIDs(visibleHits);
        }
        if (selectedEventIDRef.current) {
          const openID = selectedEventIDRef.current;
          const cachedDetail = queryClient.getQueryData<{
            executions?: ReadonlyArray<{ finalEventID?: string; finalRunID?: string }>;
          }>(["event-detail", openID]);
          const winnerMatch = Boolean(
            cachedDetail?.executions?.some(
              (ex) => ex.finalEventID && !ex.finalRunID && ids.includes(ex.finalEventID),
            ),
          );
          if (ids.includes(openID) || winnerMatch) {
            void queryClient.invalidateQueries({ queryKey: ["event-detail", openID] });
          }
        }
        const f = filtersRef.current;
        if ((view === "acted" || f.outcome !== "any" || Boolean(f.automationID)) && isRangeLive()) {
          const unseen = ids.filter((id) => !visibleIDSetRef.current.has(id));
          if (unseen.length > 0) {
            enqueueCandidateVerification(unseen);
          }
        }
        return;
      }

      if (view === "any" && isRangeLive()) {
        if (!durableEventType(ev.type)) return;
        const evCh = channelOf(ev);
        const f = filtersRef.current;
        if (f.channelID) {
          if (!evCh || evCh !== f.channelID) return;
        } else if (!evCh && !isPluginEmittedEvent(ev.type)) {
          return;
        }
        if (f.selectedTypes.length > 0 && !f.selectedTypes.some((p) => matchPattern(p, ev.type))) return;
        if (!ev.id || visibleIDSetRef.current.has(ev.id)) return;
        enqueueCandidateVerification([ev.id]);
      }
    },
    [
      enabled,
      enqueueCandidateVerification,
      isRangeLive,
      queryClient,
      refreshVisibleIDs,
      view,
    ],
  );

  const onStreamResync = useCallback(() => {
    if (!enabled) return;
    void refetchLog().then(() => {
      clearPatches();
    });
    if (selectedEventIDRef.current) {
      void queryClient.invalidateQueries({ queryKey: ["event-detail", selectedEventIDRef.current] });
    }
  }, [clearPatches, enabled, queryClient, refetchLog]);

  useEvents(onStreamEvent, onStreamResync, enabled);

  useEffect(() => {
    if (!enabled) return;
    return events.onGap(() => {
      void refetchLog().then(() => {
        clearPatches();
        void refreshVisibleIDs([...visibleIDSetRef.current]);
      });
      if (selectedEventIDRef.current) {
        void queryClient.invalidateQueries({ queryKey: ["event-detail", selectedEventIDRef.current] });
      }
    });
  }, [clearPatches, enabled, queryClient, refetchLog, refreshVisibleIDs]);

  const onListScroll = useCallback(() => {
    if (pendingEventIDsRef.current.size === 0) return;
    if (isAtTopCalm()) {
      scheduleArrivalCheck();
    } else {
      setPendingCount(pendingEventIDsRef.current.size);
    }
  }, [isAtTopCalm, scheduleArrivalCheck]);

  const flushPendingIfCalm = useCallback(() => {
    if (pendingEventIDsRef.current.size > 0 && isAtTopCalm()) {
      void loadNewArrivals();
    }
  }, [isAtTopCalm, loadNewArrivals]);

  return {
    patchedByID,
    freshIDs,
    pendingCount,
    loadNewArrivals,
    onListScroll,
    flushPendingIfCalm,
  };
}

/**
 * useScrollAnchoredSelection preserves the clicked row's vertical screen offset across drawer toggle reflows.
 */
export function useScrollAnchoredSelection(
  scrollRef: RefObject<HTMLDivElement | null>,
  selectedEventID: string,
  applyEventID: (nextID: string) => void,
  onClosed?: () => void,
) {
  return useCallback(
    (nextID: string) => {
      const anchorID = nextID || selectedEventID;
      const box = scrollRef.current;
      const rowEl = box && anchorID ? box.querySelector<HTMLElement>(`[data-ev="${anchorID}"]`) : null;
      const prevTop = rowEl ? rowEl.getBoundingClientRect().top : null;
      applyEventID(nextID);
      requestAnimationFrame(() => {
        if (box && anchorID && prevTop !== null) {
          const afterEl = box.querySelector<HTMLElement>(`[data-ev="${anchorID}"]`);
          if (afterEl) {
            box.scrollTop += afterEl.getBoundingClientRect().top - prevTop;
          }
        }
        if (!nextID) onClosed?.();
      });
    },
    [applyEventID, onClosed, scrollRef, selectedEventID],
  );
}

/**
 * useDebouncedSearchValue keeps a controlled search input synchronized with URL query state
 * and commits trimmed edits after delayMs (or immediately via commitNow).
 */
export function useDebouncedSearchValue(
  urlValue: string,
  onCommit: (next: string) => void,
  delayMs = 250,
) {
  const [draft, setDraft] = useState(urlValue);
  const onCommitRef = useRef(onCommit);
  onCommitRef.current = onCommit;

  useEffect(() => {
    setDraft(urlValue);
  }, [urlValue]);

  useEffect(() => {
    const trimmed = draft.trim();
    if (trimmed === urlValue.trim()) return;
    const timer = setTimeout(() => {
      onCommitRef.current(trimmed);
    }, delayMs);
    return () => clearTimeout(timer);
  }, [delayMs, draft, urlValue]);

  const commitNow = useCallback(() => {
    const trimmed = draft.trim();
    if (trimmed !== urlValue.trim()) {
      onCommitRef.current(trimmed);
    }
  }, [draft, urlValue]);

  return { draft, setDraft, commitNow };
}

/**
 * useEventsDrawerKeyboard binds Escape and ArrowUp/ArrowDown navigation while an event drawer is open.
 */
export function useEventsDrawerKeyboard(
  enabled: boolean,
  onClose: () => void,
  onStep: (delta: -1 | 1) => void,
) {
  useEffect(() => {
    if (!enabled) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (
        e.target instanceof HTMLElement &&
        (e.target.tagName === "INPUT" || e.target.tagName === "TEXTAREA" || e.target.tagName === "SELECT")
      ) {
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      } else if (e.key === "ArrowDown") {
        e.preventDefault();
        onStep(1);
      } else if (e.key === "ArrowUp") {
        e.preventDefault();
        onStep(-1);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [enabled, onClose, onStep]);
}
