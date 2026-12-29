import { Quote as QuoteIcon } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { messageText } from "@/locales/message";
import type { Quote } from "@/lib/message-payload";
import { cn, formatRelative, mediaHref } from "@/lib/utils";
import { CompactMedia } from "./media/media-view";
import { RichText } from "./rich-text";

const quoteHeaderLine = /^\s*(?:>\s*)?\[[^\]|]+\|([^\]]+)\]\s*$/u;
const quoteTimestamp = /(?:^|\s+)\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/u;

const typeLabels: Record<string, string> = {
  get image() {
    return messageText.image;
  },
  get sticker() {
    return messageText.sticker;
  },
  get video() {
    return messageText.video;
  },
  get voice() {
    return messageText.audio;
  },
  get file() {
    return messageText.file;
  },
  get link() {
    return messageText.links;
  },
  get location() {
    return messageText.location;
  },
  get contact() {
    return messageText.contactCard;
  },
  get forward() {
    return messageText.chatHistory;
  },
};

function cleanQuoteContent(quote: Quote): string | undefined {
  if (!quote.content) return undefined;
  if (Array.isArray(quote.entities)) return quote.content;
  return quote.content
    .split(/\r?\n/u)
    .map((line) => {
      const attribution = quoteHeaderLine.exec(line)?.[1];
      if (attribution === undefined) return line;
      const sender = attribution.trim().replace(quoteTimestamp, "");
      return sender ? `${sender}:` : "";
    })
    .join("\n");
}

/**
 * ReplyQuote renders a clickable quoted message block with support for excerpt quotes,
 * cross-session citations, media thumbnails, self-reply styling, and deleted originals.
 */
export function ReplyQuote({
  quote,
  channelID,
  selfReply,
  onJumpToQuote,
}: {
  quote: Quote;
  channelID?: string;
  selfReply?: boolean;
  onJumpToQuote?: (quote: Quote) => void;
}) {
  useLocale();
  const thumbHref = mediaHref(quote.thumbnail);
  const content = cleanQuoteContent(quote);
  const headerName = quote.senderName || (quote.deleted ? undefined : messageText.quote);
  const relativeTime = formatRelative(quote.time);
  const canJump = Boolean(!quote.deleted && quote.messageID && onJumpToQuote);

  const body = (
    <div className="flex min-w-0 items-start gap-2.5">
      {thumbHref && !quote.deleted && (
        <img
          src={thumbHref}
          alt=""
          referrerPolicy="no-referrer"
          className="mt-0.5 size-9 shrink-0 rounded-chip border object-cover"
        />
      )}
      <div className="grid min-w-0 flex-1 gap-0.5">
        <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-muted-foreground">
          {quote.sessionName && (
            <span className="max-w-36 truncate rounded-chip bg-muted px-1.5 py-0.5 font-medium text-foreground/80">
              {quote.sessionName}
            </span>
          )}
          {headerName && <span className="truncate font-medium text-foreground/80">{headerName}</span>}
          {relativeTime && <span className="shrink-0 tabular">{relativeTime}</span>}
          {quote.excerpt && <QuoteIcon className="ml-auto size-3 shrink-0 text-muted-foreground" aria-hidden />}
        </div>

        {quote.deleted ? (
          <span className="text-xs italic text-muted-foreground">{conversationText.quotedDeleted}</span>
        ) : content ? (
          <div className="max-h-16 overflow-hidden text-xs leading-snug text-muted-foreground">
            <CompactMedia.Provider value>
              <RichText
                text={content}
                entities={quote.entities}
                channelID={channelID}
                mediaType={quote.type}
                className="text-xs leading-snug text-muted-foreground"
              />
            </CompactMedia.Provider>
          </div>
        ) : (
          <span className="text-xs text-muted-foreground">
            [{typeLabels[quote.type ?? ""] || messageText.message}]
          </span>
        )}
      </div>
    </div>
  );

  const frameClass = cn(
    "block w-fit max-w-[min(560px,100%)] rounded-control border border-border-subtle border-l-2 bg-muted/45 px-2.5 py-1.5 text-left transition-colors",
    selfReply ? "border-l-primary" : "border-l-border",
    quote.excerpt && "bg-muted/65",
    canJump && "cursor-pointer hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none",
  );

  if (canJump && onJumpToQuote) {
    return (
      <button
        type="button"
        onClick={() => onJumpToQuote(quote)}
        aria-label={conversationText.jumpToMessage}
        className={frameClass}
      >
        {body}
      </button>
    );
  }

  return <blockquote className={frameClass}>{body}</blockquote>;
}
