import { useCallback, useEffect, useLayoutEffect, useRef, useState, type UIEvent } from "react";
import type { Live, Row } from "./turn";

const STICK_THRESHOLD_PX = 4;
const LATEST_BUTTON_THRESHOLD_PX = 48;
const LOAD_EARLIER_TOP_PX = 32;

/**
 * useAssistantViewport implements an explicit reader-intent state machine:
 * - Re-sticks to bottom within 4px of the bottom edge.
 * - Shows the floating "Latest" pill only when detached and > 48px from the bottom.
 * - Provides `leaveBottom()` so expanding historical turns or jumping to a message
 *   immediately releases sticky auto-scroll without yanking the reader back down.
 * - Automatically loads earlier history when scrolled near the top while anchoring the reading row.
 */
export function useAssistantViewport(
  rows: Row[],
  live: Live | undefined,
  pending: { content: string } | undefined,
  fetchingEarlier: boolean,
  fetchEarlier: () => Promise<unknown>,
  hasEarlier = false,
) {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const anchor = useRef<{ row: Element; offset: number } | undefined>(undefined);
  const [atBottom, setAtBottom] = useState(true);
  const [showLatest, setShowLatest] = useState(false);

  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el) return;
    if (anchor.current) {
      if (fetchingEarlier) return;
      const { row, offset } = anchor.current;
      if (el.contains(row)) el.scrollTop += row.getBoundingClientRect().top - el.getBoundingClientRect().top - offset;
      anchor.current = undefined;
    } else if (stick.current) {
      el.scrollTop = el.scrollHeight;
    }
  }, [rows, live, pending, fetchingEarlier]);

  useEffect(() => {
    const el = scroller.current;
    const inner = content.current;
    if (!el || !inner) return;
    const observer = new ResizeObserver(() => {
      if (stick.current && anchor.current === undefined) {
        el.scrollTop = el.scrollHeight;
        setShowLatest(false);
      } else {
        const distance = el.scrollHeight - el.scrollTop - el.clientHeight;
        setShowLatest(distance > LATEST_BUTTON_THRESHOLD_PX);
      }
    });
    observer.observe(inner);
    return () => observer.disconnect();
  }, []);

  const leaveBottom = useCallback(() => {
    stick.current = false;
    setAtBottom(false);
    const el = scroller.current;
    if (el && el.scrollHeight - el.scrollTop - el.clientHeight > LATEST_BUTTON_THRESHOLD_PX) {
      setShowLatest(true);
    }
  }, []);

  const scrollToLatest = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    anchor.current = undefined;
    stick.current = true;
    setAtBottom(true);
    setShowLatest(false);
    el.scrollTop = el.scrollHeight;
  }, []);

  const loadEarlier = useCallback(() => {
    const el = scroller.current;
    const messages = content.current?.querySelectorAll(":scope > [data-mid]");
    if (el && messages?.length) {
      const top = el.getBoundingClientRect().top;
      const row = Array.from(messages).find((message) => message.getBoundingClientRect().bottom > top) ?? messages[messages.length - 1];
      anchor.current = { row, offset: row.getBoundingClientRect().top - top };
    }
    stick.current = false;
    setAtBottom(false);
    void fetchEarlier();
  }, [fetchEarlier]);

  const onScroll = useCallback(
    (event: UIEvent<HTMLDivElement>) => {
      const el = event.currentTarget;
      const distance = el.scrollHeight - el.scrollTop - el.clientHeight;
      if (distance <= STICK_THRESHOLD_PX) {
        stick.current = true;
        setAtBottom(true);
        setShowLatest(false);
      } else {
        stick.current = false;
        setAtBottom(false);
        setShowLatest(distance > LATEST_BUTTON_THRESHOLD_PX);
      }
      if (hasEarlier && !fetchingEarlier && anchor.current === undefined && el.scrollTop <= LOAD_EARLIER_TOP_PX && el.scrollHeight > el.clientHeight) {
        loadEarlier();
      }
    },
    [hasEarlier, fetchingEarlier, loadEarlier],
  );

  const scrollToMessage = useCallback(
    (targetID: string, block: ScrollLogicalPosition = "start") => {
      leaveBottom();
      requestAnimationFrame(() => {
        const el = scroller.current?.querySelector<HTMLElement>(`[data-mid="${CSS.escape(targetID)}"]`);
        el?.scrollIntoView({ behavior: "smooth", block });
      });
    },
    [leaveBottom],
  );

  return { scroller, content, atBottom, showLatest, leaveBottom, scrollToLatest, scrollToMessage, loadEarlier, onScroll };
}
