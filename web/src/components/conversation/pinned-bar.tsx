import { ChevronDown, ChevronUp, Pin } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import type { PinnedMessageSummary } from "@/lib/session-payload";
import { cn } from "@/lib/utils";

/**
 * PinnedBar renders a 40px pinned message strip below the conversation header.
 * Clicking jumps to the current pinned message and cycles through multiple pins.
 */
export function PinnedBar({
  pins,
  index: controlledIndex,
  onIndexChange,
  onJumpToPinned,
}: {
  pins: readonly PinnedMessageSummary[];
  index?: number;
  onIndexChange?: (index: number) => void;
  onJumpToPinned: (pin: PinnedMessageSummary) => void;
}) {
  useLocale();
  const [internalIndex, setInternalIndex] = useState(0);
  const pinsKey = pins.map((p) => p.messageID).join("\0");
  const prevPinsKeyRef = useRef(pinsKey);
  const isControlled = controlledIndex !== undefined && onIndexChange !== undefined;
  const rawIndex = isControlled ? controlledIndex : internalIndex;

  useEffect(() => {
    if (prevPinsKeyRef.current !== pinsKey) {
      prevPinsKeyRef.current = pinsKey;
      if (isControlled) onIndexChange(0);
      else setInternalIndex(0);
    }
  }, [pinsKey, isControlled, onIndexChange]);

  if (pins.length === 0) return null;

  const safeIdx = Math.min(Math.max(0, rawIndex), pins.length - 1);
  const current = pins[safeIdx];
  const preview = current.content?.trim() || (current.type ? `[${current.type}]` : messageText.message);
  const multi = pins.length > 1;
  const visibleTicks = Math.min(pins.length, 4);

  const cycle = (delta: number) => {
    const nextIdx = (safeIdx + delta + pins.length) % pins.length;
    if (isControlled) onIndexChange(nextIdx);
    else setInternalIndex(nextIdx);
    onJumpToPinned(pins[nextIdx]);
  };

  return (
    <div className="flex h-10 shrink-0 items-center gap-2 border-b bg-background px-4 text-xs">
      <div className="conv-pin-ticks flex flex-col gap-[2px]" aria-hidden>
        {Array.from({ length: visibleTicks }).map((_, tickIdx) => (
          <span
            key={tickIdx}
            className={cn(
              "w-[2.5px] rounded-pill transition-colors",
              visibleTicks === 1 ? "h-4" : visibleTicks === 2 ? "h-2" : "h-1.5",
              tickIdx === safeIdx % visibleTicks ? "bg-foreground" : "bg-border",
            )}
          />
        ))}
      </div>

      <button
        type="button"
        onClick={() => onJumpToPinned(current)}
        aria-label={conversationText.pinnedJump}
        className="flex min-w-0 flex-1 items-center gap-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring rounded-chip"
      >
        <Pin className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <span className="shrink-0 font-medium text-muted-foreground tabular">
          {multi
            ? formatMessage(conversationText.pinnedCount, { index: safeIdx + 1, total: pins.length })
            : conversationText.pinned}
        </span>
        {current.senderName && (
          <span className="shrink-0 font-medium text-foreground">{current.senderName}:</span>
        )}
        <span className="truncate text-muted-foreground">{preview}</span>
      </button>

      {multi && (
        <div className="flex shrink-0 items-center gap-0.5">
          <button
            type="button"
            onClick={() => cycle(-1)}
            aria-label={conversationText.prevPinned}
            title={conversationText.prevPinned}
            className="inline-flex size-6 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
          >
            <ChevronUp className="size-3.5" aria-hidden />
          </button>
          <button
            type="button"
            onClick={() => cycle(1)}
            aria-label={conversationText.nextPinned}
            title={conversationText.nextPinned}
            className="inline-flex size-6 items-center justify-center rounded-chip text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
          >
            <ChevronDown className="size-3.5" aria-hidden />
          </button>
        </div>
      )}
    </div>
  );
}
