import { useEffect, useMemo, useState, type RefObject } from "react";
import type { Row } from "@/lib/turn";
import { cn, formatRelative } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { useLocale } from "@/locales/runtime";

type RailItem = {
  turnID: string;
  targetID: string;
  time: string;
  question: string;
  answer: string;
};

/**
 * ChatMessageRail displays minimal 2px horizontal ticks along the right edge of the transcript
 * when the main pane is >= 960px wide and there are >= 3 turns. The summary popover stays hidden
 * by default and appears only on hover or keyboard focus, disappearing immediately on leave/blur.
 */
export function ChatMessageRail({
  rows,
  containerRef,
  scrollerRef,
  onJump,
}: {
  rows: readonly Row[];
  containerRef: RefObject<HTMLDivElement | null>;
  scrollerRef: RefObject<HTMLDivElement | null>;
  onJump: (messageID: string) => void;
}) {
  useLocale();
  const [hovered, setHovered] = useState(-1);
  const [activeIndex, setActiveIndex] = useState(-1);
  const [wideEnough, setWideEnough] = useState(true);

  const items = useMemo<RailItem[]>(() => {
    const out: RailItem[] = [];
    const indexByTrigger = new Map<string, number>();
    const userByID = new Map<string, { content: string; time: string }>();
    for (const row of rows) {
      if (row.type === "user") {
        userByID.set(row.id, { content: row.message.content ?? "", time: row.message.time ?? "" });
      }
    }
    let lastUserID = "";
    for (const row of rows) {
      if (row.type === "user") {
        lastUserID = row.id;
        continue;
      }
      if (row.type === "turn") {
        const triggerID = row.message.replyTo || lastUserID;
        const trigger = triggerID ? userByID.get(triggerID) : undefined;
        const answer = (row.message.content || "").trim();
        if (triggerID && indexByTrigger.has(triggerID)) {
          const existing = out[indexByTrigger.get(triggerID)!]!;
          existing.turnID = row.id;
          if (answer) existing.answer = answer;
          continue;
        }
        out.push({
          turnID: row.id,
          targetID: triggerID || row.id,
          time: formatRelative(trigger?.time || row.message.time),
          question: (trigger?.content || "").trim(),
          answer,
        });
        if (triggerID) indexByTrigger.set(triggerID, out.length - 1);
      }
    }
    return out;
  }, [rows]);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const update = () => {
      const width = el.clientWidth;
      setWideEnough(width === 0 ? true : width >= 960);
    };
    update();
    const observer = new ResizeObserver(update);
    observer.observe(el);
    return () => observer.disconnect();
  }, [containerRef]);

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller || items.length < 3) return;
    const syncActive = () => {
      const top = scroller.getBoundingClientRect().top + scroller.clientHeight * 0.45;
      let current = items.length - 1;
      for (let i = 0; i < items.length; i++) {
        const node = scroller.querySelector<HTMLElement>(`[data-mid="${CSS.escape(items[i].targetID)}"]`);
        if (!node) continue;
        if (node.getBoundingClientRect().top <= top) current = i;
      }
      setActiveIndex(current);
    };
    syncActive();
    scroller.addEventListener("scroll", syncActive, { passive: true });
    return () => scroller.removeEventListener("scroll", syncActive);
  }, [scrollerRef, items]);

  if (!wideEnough || items.length < 3) return null;

  const active = activeIndex >= 0 ? activeIndex : items.length - 1;
  const popItem = hovered >= 0 ? items[hovered] : undefined;

  return (
    <nav
      aria-label={assistantText.conversationRail}
      data-message-rail=""
      className="pointer-events-auto absolute top-1/2 right-2 z-10 hidden -translate-y-1/2 flex-col items-end subnav:flex"
    >
      {items.map((item, index) => {
        const isHovered = hovered === index;
        const isCurrent = active === index;
        return (
          <button
            key={item.turnID}
            type="button"
            aria-label={item.question || formatMessageFallback(index)}
            onClick={() => onJump(item.targetID)}
            onMouseEnter={() => setHovered(index)}
            onMouseLeave={() => setHovered(-1)}
            onFocus={() => setHovered(index)}
            onBlur={() => setHovered(-1)}
            className="flex h-2.5 w-7 items-center justify-end border-0 bg-transparent p-0 outline-none"
          >
            <span
              className={cn(
                "block h-[2px] rounded-[1px] transition-all duration-150",
                isHovered
                  ? "w-4 bg-foreground/55"
                  : isCurrent
                    ? "w-3 bg-foreground/50"
                    : "w-2 bg-foreground/20",
              )}
            />
          </button>
        );
      })}

      {popItem && (
        <div
          role="tooltip"
          data-rail-popover=""
          style={{ top: `${Math.max(-24, hovered * 10 - 26)}px` }}
          className="pointer-events-none absolute right-9 w-60 rounded-[10px] border border-border bg-popover px-3 py-2.5 shadow-popover"
        >
          {popItem.time && (
            <div className="text-xs text-faint tabular">{popItem.time}</div>
          )}
          {popItem.question && (
            <div className="mt-0.5 line-clamp-2 text-[13px] leading-snug text-foreground">
              {popItem.question}
            </div>
          )}
          {popItem.answer && (
            <div className="mt-1 line-clamp-2 text-xs leading-snug text-muted-foreground">
              {popItem.answer}
            </div>
          )}
        </div>
      )}
    </nav>
  );
}

function formatMessageFallback(index: number): string {
  return `#${index + 1}`;
}
