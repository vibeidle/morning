import { useCallback, useEffect, useLayoutEffect, useRef, useState, type HTMLAttributes } from "react";
import type { useChatHistory } from "./chat-history";

const PRELOAD_MARGIN_PX = 800;

/** useChatViewport preloads pages near either end and keeps paging while the reader stays within reach of that edge. */
export function useChatViewport({ locating, jumpingDate, items, messages, target, scanned, atNewest }: ReturnType<typeof useChatHistory>, messageID: string | undefined) {
  const anchoredStart = locating || jumpingDate;
  const scroller = useRef<HTMLDivElement>(null);
  const stick = useRef(!anchoredStart);
  const anchor = useRef<{ id: string; top: number } | undefined>(undefined);
  const [detached, setDetached] = useState(false);
  const [located, setLocated] = useState(false);
  const [browsing, setBrowsing] = useState(false);
  const [direction, setDirection] = useState("older");
  const touchY = useRef(0);
  const [budget, setBudget] = useState(5);
  const content = useRef<HTMLDivElement>(null);

  /**
   * recordAnchor remembers the first message in view and its offset. It runs on every scroll,
   * so the anchor is always where the reader is now, not where a page load started.
   */
  const recordAnchor = useCallback(() => {
    const el = scroller.current;
    const rows = content.current?.children;
    if (!el || !rows?.length) return;
    const top = el.getBoundingClientRect().top;
    let lo = 0;
    let hi = rows.length - 1;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (rows[mid].getBoundingClientRect().bottom > top) hi = mid;
      else lo = mid + 1;
    }
    const row = rows[lo] as HTMLElement;
    anchor.current = { id: row.dataset.mid!, top: row.getBoundingClientRect().top - top };
  }, []);

  /**
   * holdPosition follows the newest message at the bottom, or else puts the anchored message
   * back at its recorded offset. Pages added or dropped, and media above the viewport settling
   * its size, therefore never move what the reader is looking at: the resize correction runs before paint.
   */
  const holdPosition = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    if (stick.current) {
      el.scrollTop = el.scrollHeight;
      return;
    }
    const a = anchor.current;
    const row = a && el.querySelector<HTMLElement>(`[data-mid="${CSS.escape(a.id)}"]`);
    if (!a || !row) return;
    const delta = row.getBoundingClientRect().top - el.getBoundingClientRect().top - a.top;
    if (Math.abs(delta) >= 1) el.scrollTop += delta;
  }, []);

  useLayoutEffect(holdPosition, [items, holdPosition]);
  useLayoutEffect(() => {
    if (!anchoredStart || located || !messages.isSuccess) return;
    const el = scroller.current;
    const focusID = messageID && target.data?.message ? messageID : messages.data?.pages[0]?.boundaryID;
    const row = focusID && el?.querySelector<HTMLElement>(`[data-mid="${CSS.escape(focusID)}"]`);
    if (row && el) {
      if (jumpingDate && !locating) {
        el.scrollTop += row.getBoundingClientRect().top - el.getBoundingClientRect().top - 12;
      } else {
        el.scrollTop += row.getBoundingClientRect().top - el.getBoundingClientRect().top - (el.clientHeight - row.offsetHeight) / 2;
      }
      recordAnchor();
      setLocated(true);
    } else if (!messageID || target.data?.latest || !target.data?.message) {
      recordAnchor();
      setLocated(true);
    }
  }, [items, anchoredStart, jumpingDate, locating, located, messageID, messages.isSuccess, messages.data, target.data, recordAnchor]);

  useEffect(() => {
    if (locating && !located && target.data?.message && messages.isSuccess && !messages.isFetching && !messages.isError
      && !items.some((m) => m.id === messageID) && messages.hasPreviousPage && scanned.current < budget) {
      void messages.fetchPreviousPage();
    }
  }, [locating, located, target.data, messages, items, messageID, budget]);

  useEffect(() => {
    const inner = content.current;
    if (!inner) return;
    const observer = new ResizeObserver(holdPosition);
    observer.observe(inner);
    return () => observer.disconnect();
  }, [holdPosition]);

  const [edge, setEdge] = useState({ top: false, bottom: false });
  const topSentinel = useRef<HTMLDivElement>(null);
  const bottomSentinel = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const root = scroller.current;
    if (!root || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(
      (entries) =>
        setEdge((e) => {
          const next = { ...e };
          for (const entry of entries) next[entry.target === topSentinel.current ? "top" : "bottom"] = entry.isIntersecting;
          return next;
        }),
      { root, rootMargin: `${PRELOAD_MARGIN_PX}px 0px` },
    );
    if (topSentinel.current) observer.observe(topSentinel.current);
    if (bottomSentinel.current) observer.observe(bottomSentinel.current);
    return () => observer.disconnect();
  }, []);

  const busy = messages.isFetching;
  const loadOlder = messages.hasNextPage && !busy && !messages.isError && !messages.isFetchNextPageError;
  const loadNewer = messages.hasPreviousPage && !busy && !messages.isError && !messages.isFetchPreviousPageError;
  useEffect(() => {
    if (anchoredStart && (!located || !browsing)) return;
    if (edge.bottom && loadNewer && direction === "newer") void messages.fetchPreviousPage();
    else if (edge.top && loadOlder && messages.isSuccess) {
      const el = scroller.current;
      if (!el) return;
      if (!anchoredStart && stick.current && el.scrollHeight > el.clientHeight && el.scrollTop > PRELOAD_MARGIN_PX) return;
      void messages.fetchNextPage();
    } else if (edge.bottom && loadNewer) void messages.fetchPreviousPage();
  }, [edge, loadOlder, loadNewer, messages, anchoredStart, located, browsing, direction]);

  function followLatest() {
    stick.current = true;
    setDetached(false);
    anchor.current = undefined;
    if (atNewest && scroller.current) scroller.current.scrollTop = scroller.current.scrollHeight;
  }
  const scrollEvents: HTMLAttributes<HTMLDivElement> = {
    onWheel: (e) => { setDirection(e.deltaY > 0 ? "newer" : "older"); setBrowsing(true); },
    onTouchStart: (e) => { touchY.current = e.touches[0].clientY; },
    onTouchMove: (e) => { setDirection(e.touches[0].clientY < touchY.current ? "newer" : "older"); setBrowsing(true); },
    onKeyDown: (e) => {
      if (!["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End"].includes(e.key)) return;
      setDirection(["ArrowDown", "PageDown", "End"].includes(e.key) ? "newer" : "older");
      setBrowsing(true);
    },
    onScroll: (e) => {
      const el = e.currentTarget;
      const bottom = el.scrollHeight - el.scrollTop - el.clientHeight;
      stick.current = atNewest && bottom < 80;
      setDetached(!atNewest || bottom > el.clientHeight);
      recordAnchor();
    },
  };
  return { scroller, content, topSentinel, bottomSentinel, located, detached, scrollEvents, followLatest,
    scanExhausted: scanned.current >= budget, continueScan: () => setBudget(scanned.current + 5) };
}
