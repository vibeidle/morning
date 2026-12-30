import { ArrowDown, Undo2 } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { chatText } from "@/locales/chat";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";

/**
 * FloatingPills renders the bottom-right navigation pills above the composer:
 * return-to-previous-spot (when returnStack is non-empty) and back-to-latest with unread indicator.
 */
export function FloatingPills({
  canReturn,
  showBackToLatest,
  unreadCount = 0,
  hasNewMessages,
  onReturn,
  onBackToLatest,
}: {
  canReturn: boolean;
  showBackToLatest: boolean;
  unreadCount?: number;
  hasNewMessages?: boolean;
  onReturn: () => void;
  onBackToLatest: () => void;
}) {
  useLocale();
  if (!canReturn && !showBackToLatest) return null;

  const latestLabel =
    unreadCount > 0
      ? formatMessage(conversationText.backToLatestCount, { count: unreadCount })
      : hasNewMessages
        ? chatText.newMessagesBackToLatest
        : conversationText.backToLatest;

  return (
    <div className="pointer-events-none absolute right-4 bottom-3 z-20 flex flex-wrap items-center justify-end gap-2 docked:right-6">
      {canReturn && (
        <button
          type="button"
          onClick={onReturn}
          className="pointer-events-auto inline-flex h-8 items-center gap-1.5 rounded-pill bg-primary px-3 text-xs font-medium text-primary-foreground shadow-md transition-opacity hover:opacity-90 focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <Undo2 className="size-3.5 shrink-0" aria-hidden />
          <span>{conversationText.returnToSpot}</span>
        </button>
      )}

      {showBackToLatest && (
        <button
          type="button"
          onClick={onBackToLatest}
          aria-label={unreadCount > 0 ? latestLabel : chatText.backToLatestMessage}
          className="pointer-events-auto inline-flex h-8 items-center gap-1.5 rounded-pill border bg-popover px-3 text-xs font-medium text-foreground shadow-md transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          {(hasNewMessages || unreadCount > 0) && (
            <span className="size-2 shrink-0 rounded-full bg-primary" aria-hidden />
          )}
          <span className="tabular">{latestLabel}</span>
          <ArrowDown className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        </button>
      )}
    </div>
  );
}
