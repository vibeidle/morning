import { useLocale } from "@/locales/runtime";
import { chatText } from "@/locales/chat";
import { eventsText } from "@/locales/events";
import { messageText } from "@/locales/message";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";
import { Activity, Copy, CornerUpLeft, ExternalLink, Link2, MapPin, MessagesSquare, MoreHorizontal, UserRound, type LucideIcon } from "lucide-react";
import { lazy, memo, Suspense, useContext, useMemo, useRef, useState, type ReactNode } from "react";
import { LocationMap, osmLink } from "@/components/location-map";
import { CompactMedia, MediaView, MessageMedia } from "@/components/media";
import { PluginIcon } from "@/components/plugins/plugin-icon";
import { SourceAvatar } from "@/components/source-avatar";
import { Avatar } from "@/components/ui/display";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/menu";
import type { Media, Message, Schemas } from "@/lib/api";
import { copyTextToClipboard } from "@/lib/clipboard";
import { hostOf, payloadOf, type Quote } from "@/lib/message-payload";
import { cn, formatDateTime, formatRelative } from "@/lib/utils";
import { MorningRefsBoundary } from "@/lib/workspace-refs";

// The markdown renderer is a separate chunk shared by chat text and assistant answers.
const Markdown = lazy(() => import("./markdown"));

const MEDIA_TYPES = new Set(["image", "sticker", "video", "voice", "file"]);
const NO_MEDIA: Media[] = [];
/** Notices are shown centred without avatar or bubble, like IM system lines. */
const NOTICE_TYPES = new Set(["system", "recall"]);
const typeLabels: Record<string, string> = { get image() { return messageText.image; }, get sticker() { return messageText.sticker; }, get video() { return messageText.video; }, get voice() { return messageText.audio; }, get file() { return messageText.file; }, get link() { return messageText.links; }, get location() { return messageText.location; }, get contact() { return messageText.contactCard; }, get forward() { return messageText.chatHistory; } };

/**
 * mediaOf returns the message attachments. A media-type message may carry its media://
 * reference in content instead of media[]; that form is accepted too.
 */
function mediaOf(message: Message): Media[] {
  if (message.media?.length) return withoutCovers(message.media);
  const content = message.content ?? "";
  if (MEDIA_TYPES.has(message.type) && content.startsWith("media://")) return [{ url: content, type: message.type }];
  return [];
}

/** withoutCovers drops image items that only serve as a video's cover; the video card shows them. */
function withoutCovers(media: Media[]): Media[] {
  const covers = new Set(media.filter((m) => m.type === "video" && m.thumbnail).map((m) => m.thumbnail));
  return covers.size ? media.filter((m) => m.type === "video" || !covers.has(m.url)) : media;
}

/**
 * withoutQuote removes the leading quoted-message blockquote that standard content rendering puts
 * before the reply, after checking its attribution and body against payload.quote. Content that
 * does not match those facts is kept as is. If the snapshot names a sender but omits the time,
 * the sender must still match the header after an optional RFC3339 timestamp is removed.
 */
function withoutQuote(text: string, quote: Quote): string {
  const lines = text.split("\n");
  const header = /^> \[[^|]*\|(.*)\]$/.exec(lines[0] ?? "");
  if (!header) return text;
  const attribution = [quote.senderName, quote.time].filter(Boolean).join(" ").trim()
    .replace(/\r\n|\r|\n/g, " ").replace(/[\\[\]]/g, "\\$&");
  const renderedAttribution = !quote.time && header[1] !== attribution
    ? header[1].replace(/ \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/, "")
    : header[1];
  if (attribution ? renderedAttribution !== attribution : !quote.content?.trim()) return text;
  let end = 1;
  while (end < lines.length && lines[end].startsWith(">")) end++;
  const body = lines.slice(1, end).map((line) => line.replace(/^> ?/, "")).join("\n");
  if (quote.content?.trim() ? body !== quote.content.trim() : end !== 2 || !/^\[.*\]$/.test(body)) return text;
  return lines.slice(end).join("\n").trim();
}

const quoteHeaderLine = /^\s*(?:>\s*)?\[[^\]|]+\|([^\]]+)\]\s*$/u;
const quoteTimestamp = /(?:^|\s+)\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/u;

/** inlineQuote reads a leading Channel-rendered quote block when its structured payload is absent. */
function inlineQuote(text: string): { quote: Quote; text: string } | undefined {
  const lines = text.replace(/\r\n?/gu, "\n").split("\n");
  const header = /^\s*(>\s*)?\[([^\]|]+)\|([^\]]*)\]\s*$/u.exec(lines[0] ?? "");
  if (!header) return undefined;

  const isBlockquote = Boolean(header[1]);
  const attribution = header[3].trim();
  const timeMatch = /(?:^|\s)(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))$/u.exec(attribution);
  const time = timeMatch?.[1];
  const senderName = time ? attribution.slice(0, timeMatch!.index).trim() : attribution;
  let quoteLines: string[];
  let replyLines: string[];

  if (isBlockquote) {
    let end = 1;
    while (end < lines.length && /^\s*>/u.test(lines[end])) end++;
    quoteLines = lines.slice(1, end).map((line) => line.replace(/^\s*>\s?/u, ""));
    replyLines = lines.slice(end);
  } else {
    const separator = lines.indexOf("", 1);
    if (separator === -1) {
      quoteLines = lines.slice(1);
      replyLines = [];
    } else {
      quoteLines = lines.slice(1, separator);
      replyLines = lines.slice(separator + 1);
    }
  }

  return {
    quote: { senderName, time, type: "text", content: quoteLines.join("\n") },
    text: replyLines.join("\n").trim(),
  };
}

/** QuoteCard shows the quoted message above the reply, the way IM clients do. */
function QuoteCard({ quote, channelID, className }: { quote: Quote; channelID?: string; className?: string }) {
  const content = quote.content?.split(/\r?\n/u).map((line) => {
    const attribution = quoteHeaderLine.exec(line)?.[1];
    if (attribution === undefined) return line;
    const sender = attribution.trim().replace(quoteTimestamp, "");
    return sender ? `${sender}:` : "";
  }).join("\n");
  const header = [quote.senderName, formatRelative(quote.time)].filter(Boolean).join(" · ") || messageText.quote;
  return (
    <blockquote className={cn("w-fit max-h-20 max-w-full overflow-hidden rounded-lg border-l-2 border-primary/50 bg-muted/50 px-2.5 py-1.5 text-xs text-muted-foreground", className)}>
      <span className="block font-medium text-foreground/70">{header}</span>
      <div className="max-h-20 overflow-hidden wrap-anywhere">
        {content ? (
          <CompactMedia.Provider value>
            <Text text={content} channelID={channelID} mediaType={quote.type} />
          </CompactMedia.Provider>
        ) : (
          <span>[{typeLabels[quote.type ?? ""] || messageText.message}]</span>
        )}
      </div>
    </blockquote>
  );
}

/** bubbleLabel reads a short bracketed label, such as a contact-card label, from content. */
function bubbleLabel(content: string): string | undefined {
  return /^\[([^\]|\n]{1,16})\]$/.exec(content.trim())?.[1];
}

/**
 * imageAlt reads Markdown image alt text, such as a sticker label. A sticker whose
 * bytes are only reachable at a third-party URL is still shown by name instead of a bare type.
 */
function imageAlt(content: string): string | undefined {
  const alt = /!\[([^\]]*)\]\([^)\s]+\)/.exec(content.trim())?.[1]?.trim();
  return alt || undefined;
}

function Bubble({ self, children, className, data }: { self: boolean; children: ReactNode; className?: string; data?: boolean }) {
  return (
    <div data-locale-data={data || undefined} className={cn("w-fit max-w-full rounded-lg px-3 py-2 text-sm leading-relaxed shadow-elevated wrap-anywhere", self ? "bg-primary/10 text-foreground" : "border bg-card", className)}>
      {children}
    </div>
  );
}

/** Text matches Markdown's line height while preserving the parent's wrapping in the raw fallback. */
function Text({ text, channelID, mediaType }: { text: string; channelID?: string; mediaType?: string }) {
  const texts = useMemo(() => [text], [text]);
  return (
    <MorningRefsBoundary texts={texts}>
      <Suspense fallback={<p className="leading-[1.65] whitespace-pre-wrap">{text}</p>}>
        <Markdown text={text} channelID={channelID} mediaType={mediaType} className={channelID === undefined ? undefined : "prose-morning prose-chat"} />
      </Suspense>
    </MorningRefsBoundary>
  );
}

const cardFrame = "w-72 max-w-full overflow-hidden rounded-lg border bg-card shadow-xs";

/** LinkCard shows a shared link: source label, title, summary and host; opens in a new tab. */
function LinkCard({ source, title, summary, url, thumbnail }: { source?: string; title: string; summary?: string; url?: string; thumbnail?: string }) {
  const body = (
    <>
      {thumbnail && <MediaView media={{ url: thumbnail, type: "image" }} />}
      <span className="line-clamp-2 text-sm font-medium wrap-anywhere">{title}</span>
      {summary && <span className="line-clamp-3 text-xs whitespace-pre-wrap text-muted-foreground wrap-anywhere">{summary}</span>}
      <span className="flex items-center gap-1.5 border-t pt-1.5 text-[11px] text-muted-foreground">
        <Link2 className="size-3 shrink-0" aria-hidden />
        <span className="truncate">{[source, url && hostOf(url)].filter(Boolean).join(" · ") || messageText.links}</span>
      </span>
    </>
  );
  const frame = cn(cardFrame, "grid gap-1 px-3 py-2.5");
  return url ? (
    <a href={url} target="_blank" rel="noreferrer noopener" className={cn(frame, "transition-colors hover:bg-accent")}>
      {body}
    </a>
  ) : (
    <div className={frame}>{body}</div>
  );
}

/** LocationCard shows the point on an OpenStreetMap preview when payload carries coordinates. */
function LocationCard({ name, address, latitude, longitude }: { name?: string; address?: string; latitude?: number; longitude?: number }) {
  const known = latitude !== undefined && longitude !== undefined && (latitude !== 0 || longitude !== 0);
  const title = name || address || messageText.location;
  const caption = (
    <span className="flex items-start gap-2 px-3 py-2">
      <MapPin className="mt-0.5 size-4 shrink-0 text-primary" aria-hidden />
      <span className="grid min-w-0">
        <span className="line-clamp-2 text-sm font-medium wrap-anywhere">{title}</span>
        {address && address !== name && <span className="line-clamp-2 text-xs text-muted-foreground wrap-anywhere">{address}</span>}
        {known && (
          <span className="flex items-center gap-1 text-[11px] text-muted-foreground tabular">
            {latitude.toFixed(5)}, {longitude.toFixed(5)}
            <ExternalLink className="size-3" aria-hidden />
          </span>
        )}
      </span>
    </span>
  );
  if (!known) return <div className={cardFrame}>{caption}</div>;
  const location = { lat: latitude, lng: longitude, name: title };
  return (
    <a href={osmLink(location)} target="_blank" rel="noreferrer noopener" aria-label={formatMessage(messageText.openInMap, { title })} className={cn(cardFrame, "block transition-colors hover:bg-accent")}>
      <LocationMap location={location} />
      {caption}
    </a>
  );
}

/** Forwarded records with more entries than this start collapsed. */
const FORWARD_PREVIEW = 6;

type ForwardNode = NonNullable<Message["submessages"]>[number];

/** ForwardCard lists each inline forwarded record; nodes come from message.submessages. */
function ForwardCard({ title, items, content, channelID }: { title?: string; items?: ForwardNode[]; content: string; channelID?: string }) {
  const [open, setOpen] = useState(false);
  const media = useContext(MessageMedia);
  const list = items ?? [];
  const long = list.length > FORWARD_PREVIEW;
  const shown = long && !open ? list.slice(0, FORWARD_PREVIEW) : list;
  return (
    <div className={cn(cardFrame, "w-96")}>
      <div className="flex items-center gap-2 border-b bg-muted/40 px-3 py-2 text-xs font-medium text-muted-foreground">
        <MessagesSquare className="size-3.5 shrink-0" aria-hidden />
        <span className="truncate">{title || messageText.chatHistory}</span>
      </div>
      {list.length === 0 ? (
        <div className="px-3 py-2 text-sm">{content ? <Text text={content} channelID={channelID} /> : <span className="text-muted-foreground">{messageText.theSourceDidNotProvideTheRecords}</span>}</div>
      ) : (
        <ol className="divide-y">
          {shown.map((item, i) => (
            <li key={i} className="grid gap-1 px-3 py-2">
              {(item.senderName || item.time) && (
                <span className="flex items-baseline gap-2 text-xs text-muted-foreground">
                  <span className="truncate font-medium text-foreground/80">{item.senderName}</span>
                  {item.time && <span className="shrink-0 tabular">{item.time}</span>}
                </span>
              )}
              {withoutCovers(item.media ?? NO_MEDIA).filter((m) => !m.url || !item.content?.includes(m.url)).map((m, j) => <MediaView key={`${m.url}-${j}`} media={m} />)}
              {item.content && (
                <div className="text-sm">
                  <MessageMedia.Provider value={item.media?.length ? item.media : media}>
                    <Text text={item.content} channelID={channelID} mediaType={item.type} />
                  </MessageMedia.Provider>
                </div>
              )}
            </li>
          ))}
        </ol>
      )}
      {long && (
        <button type="button" onClick={() => setOpen(!open)} aria-expanded={open} className="w-full border-t px-3 py-1.5 text-left text-xs text-primary outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/50">
          {open ? messageText.collapse : formatMessage(messageText.expandAllTotal, { count: list.length })}
        </button>
      )}
    </div>
  );
}

/** IconCard is the shared frame for a contact-card-style record. */
function IconCard({ icon: Icon, title, detail }: { icon: LucideIcon; title: string; detail?: string }) {
  return (
    <div className={cn(cardFrame, "flex items-center gap-3 px-3 py-2.5")}>
      <span className="flex size-9 shrink-0 items-center justify-center rounded-md bg-primary/10 text-primary">
        <Icon className="size-4" aria-hidden />
      </span>
      <span className="grid min-w-0">
        <span className="line-clamp-2 text-sm font-medium wrap-anywhere">{title}</span>
        {detail && <span className="truncate text-xs text-muted-foreground">{detail}</span>}
      </span>
    </div>
  );
}

/** Label is the muted bubble for content the source does not expand, such as a contact card. */
function Label({ self, text }: { self: boolean; text: string }) {
  return <Bubble self={self} className="text-muted-foreground">[{text}]</Bubble>;
}

/**
 * MessageBody renders one message. Standard payload fields win; when a type provides none,
 * content is rendered as Markdown, so a Channel that follows the spec and one that does not
 * both stay readable. Attachments already shown in the quote or inline text are not repeated
 * below it; without a media reference, the source's readable label is kept.
 */
function MessageBody({ message, markdown, self }: { message: Message; markdown?: boolean; self: boolean }) {
  const payload = payloadOf(message.payload);
  const type = message.type || "text";
  const supportsQuote = type === "text" || type === "mixed" || MEDIA_TYPES.has(type);
  const parsedInline = supportsQuote && !payload.quote && (type === "text" || type === "mixed")
    ? inlineQuote(message.content ?? "")
    : undefined;
  const quoted = supportsQuote ? payload.quote ?? parsedInline?.quote : undefined;
  const text = parsedInline?.text ?? (quoted ? withoutQuote(message.content ?? "", quoted) : (message.content ?? ""));
  const channelID = message.channelID;
  const media = mediaOf(message).filter((m) => !m.url || !quoted?.content?.includes(m.url));
  const chatText = (value: string) => <Text text={value} channelID={markdown ? undefined : channelID} mediaType={type} />;
  const quote = quoted && <QuoteCard quote={quoted} channelID={channelID} className={text && (type === "text" || type === "mixed") ? "mb-1.5" : undefined} />;

  if (MEDIA_TYPES.has(type)) {
    if (media.length) {
      return (
        <>
          {quote}
          {media.map((m, i) => <MediaView key={`${m.url}-${i}`} media={m} />)}
          {payload.transcript && <p className="max-w-64 px-1 text-xs text-muted-foreground wrap-anywhere">{messageText.transcript}{payload.transcript}</p>}
        </>
      );
    }
    if (text.includes("media://")) return <>{quote}{chatText(text)}</>;
    return <>{quote}<Label self={self} text={bubbleLabel(text) || imageAlt(text) || typeLabels[type] || messageText.media} /></>;
  }
  if (type === "link") {
    if (payload.link) return <LinkCard source={payload.link.source} title={payload.link.title || payload.link.url || messageText.links} summary={payload.link.description} url={payload.link.url} thumbnail={payload.link.thumbnail} />;
    return text ? <div className="max-w-72 text-sm leading-relaxed wrap-anywhere">{chatText(text)}</div> : <Label self={self} text={messageText.links} />;
  }
  if (type === "location") {
    if (payload.location) return <LocationCard name={payload.location.name} address={payload.location.address} latitude={payload.location.latitude} longitude={payload.location.longitude} />;
    return text ? <div className="max-w-72 text-sm leading-relaxed wrap-anywhere">{chatText(text)}</div> : <Label self={self} text={messageText.location} />;
  }
  if (type === "contact") {
    if (payload.contact) return <IconCard icon={UserRound} title={payload.contact.name || messageText.contactCard} detail={payload.contact.contactID} />;
    return <Label self={self} text={bubbleLabel(text) || messageText.contactCard} />;
  }
  if (type === "forward") return <ForwardCard title={payload.forward?.title} items={message.submessages} content={text} channelID={channelID} />;
  const label = bubbleLabel(text);
  if (type !== "text" && label) return <Label self={self} text={label} />;
  if (!text && !media.length && !quote) return <Label self={self} text={type === "text" ? messageText.emptyMessage : typeLabels[type] || messageText.unsupportedMessage} />;
  const extra = media.filter((m) => !m.url || !text.includes(m.url));
  return (
    <>
      {text && <Bubble self={self} data>{quote}{chatText(text)}</Bubble>}
      {!text && quote}
      {extra.map((m, i) => <MediaView key={`${m.url}-${i}`} media={m} />)}
    </>
  );
}

/**
 * MessageItem renders one stored message. The viewer's messages align right: mine defaults to
 * isSelf (the Channel account owner). All text is markdown; markdown=true keeps model semantics
 * for assistant answers, otherwise IM line breaks apply. avatars=true looks up the sender's
 * synced contact avatar; only external chats set it. Memoized so loading an older page renders
 * only the new rows. The bubble takes its own width instead of stretching to the sender header.
 */
export interface MessageMenuActionItem {
  key: string;
  title: string;
  icon?: Schemas["http.PluginIconResp"];
}

export const MessageItem = memo(function MessageItem({
  message,
  mine,
  markdown,
  compact,
  extra,
  avatars,
  onReply,
  onViewEvents,
  pluginActions,
  onInvokePluginAction,
}: {
  message: Message;
  mine?: boolean;
  markdown?: boolean;
  compact?: boolean;
  extra?: React.ReactNode;
  avatars?: boolean;
  onReply?: (message: Message) => void;
  onViewEvents?: (message: Message) => void;
  pluginActions?: readonly MessageMenuActionItem[];
  onInvokePluginAction?: (actionKey: string, message: Message) => void;
}) {
  useLocale();
  const [actionsActive, setActionsActive] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const menuOpenRef = useRef(false);
  const self = mine ?? !!message.isSelf;
  if (NOTICE_TYPES.has(message.type)) {
    const text = message.content || (message.type === "recall" ? formatMessage(messageText.removedAMessage, { sender: message.senderName || messageText.someone }) : messageText.systemMessage);
    return (
      <div className="my-3 flex justify-center">
        <p className="max-w-[80%] rounded-full bg-muted px-3 py-1 text-center text-xs text-muted-foreground wrap-anywhere" title={formatDateTime(message.time, true)}>
          {text}
        </p>
      </div>
    );
  }
  const hasPluginActions = Boolean(pluginActions && pluginActions.length > 0 && onInvokePluginAction);
  const canViewEvents = Boolean(onViewEvents && message.id);
  const hasMoreMenu = hasPluginActions || canViewEvents;
  const hasActions = Boolean(onReply || message.content || hasMoreMenu);
  return (
    <div
      className={cn("group flex gap-2.5 outline-none", self && "flex-row-reverse", compact ? "mt-1" : "mt-3")}
      tabIndex={hasActions ? 0 : undefined}
      onMouseEnter={hasActions ? () => setActionsActive(true) : undefined}
      onMouseLeave={hasActions ? () => { if (!menuOpenRef.current) setActionsActive(false); } : undefined}
      onFocus={hasActions ? () => setActionsActive(true) : undefined}
      onBlur={hasActions ? (e) => {
        if (!menuOpenRef.current && !e.currentTarget.contains(e.relatedTarget as Node | null)) setActionsActive(false);
      } : undefined}
    >
      <div className="w-8 shrink-0">
        {!compact &&
          (avatars && message.channelID && message.senderID ? (
            <SourceAvatar channelID={message.channelID} contactID={message.senderID} name={message.senderName || message.senderID} id={message.senderID} size={32} />
          ) : (
            <Avatar name={message.senderName || message.senderID} id={message.senderID} size={32} />
          ))}
      </div>
      <div className={cn("flex min-w-0 max-w-[min(42rem,80%)] flex-col gap-1", self ? "items-end" : "items-start")}>
        {!compact && (
          <div className={cn("flex items-baseline gap-2 text-xs text-muted-foreground", self && "flex-row-reverse")}>
            <span className="max-w-48 truncate font-medium text-foreground/80">{message.senderName || message.senderID || messageText.unknownSender}</span>
            <time dateTime={message.time} title={formatDateTime(message.time, true)} className="tabular">
              {formatRelative(message.time)}
            </time>
          </div>
        )}
        <div className={cn("flex max-w-full items-start gap-1.5", self && "flex-row-reverse")}>
          <div className={cn("flex min-w-0 flex-col gap-1", self ? "items-end" : "items-start")}>
            <MessageMedia.Provider value={message.media ?? NO_MEDIA}>
              <MessageBody message={message} markdown={markdown} self={self} />
            </MessageMedia.Provider>
          </div>
          {hasActions && (actionsActive || menuOpen) && (
            <div className="flex shrink-0 items-center gap-0.5 self-center">
              {onReply && (
                <button
                  type="button"
                  aria-label={chatText.reply}
                  title={chatText.reply}
                  onClick={() => onReply(message)}
                  className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                >
                  <CornerUpLeft className="size-3.5" aria-hidden />
                </button>
              )}
              {message.content && (
                <button
                  type="button"
                  aria-label={chatText.copyText}
                  title={chatText.copyText}
                  onClick={() => void copyTextToClipboard(message.content ?? "").catch(() => undefined)}
                  className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                >
                  <Copy className="size-3.5" aria-hidden />
                </button>
              )}
              {hasMoreMenu && (
                <DropdownMenu
                  open={menuOpen}
                  onOpenChange={(nextOpen) => {
                    menuOpenRef.current = nextOpen;
                    setMenuOpen(nextOpen);
                    if (!nextOpen) setActionsActive(false);
                  }}
                >
                  <DropdownMenuTrigger asChild>
                    <button
                      type="button"
                      aria-label={pt("PluginActions")}
                      title={pt("PluginActions")}
                      className="inline-flex size-6 items-center justify-center rounded-control text-muted-foreground hover:bg-hover hover:text-foreground"
                    >
                      <MoreHorizontal className="size-3.5" aria-hidden />
                    </button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align={self ? "end" : "start"}>
                    {hasPluginActions && pluginActions && onInvokePluginAction && pluginActions.map((item) => (
                      <DropdownMenuItem
                        key={item.key}
                        onSelect={() => onInvokePluginAction(item.key, message)}
                      >
                        <PluginIcon icon={item.icon} className="size-3.5 shrink-0" />
                        <span>{item.title}</span>
                      </DropdownMenuItem>
                    ))}
                    {canViewEvents && onViewEvents && (
                      <DropdownMenuItem onSelect={() => onViewEvents(message)}>
                        <Activity className="size-3.5 shrink-0" aria-hidden />
                        <span>{eventsText.viewEvents}</span>
                      </DropdownMenuItem>
                    )}
                  </DropdownMenuContent>
                </DropdownMenu>
              )}
            </div>
          )}
        </div>
        {extra}
      </div>
    </div>
  );
});

/** shouldGroup collapses consecutive messages from the same sender within five minutes. */
export function shouldGroup(prev: Message | undefined, next: Message): boolean {
  if (!prev || NOTICE_TYPES.has(prev.type) || prev.senderID !== next.senderID || prev.isSelf !== next.isSelf) return false;
  const a = prev.time ? new Date(prev.time).getTime() : NaN;
  const b = next.time ? new Date(next.time).getTime() : NaN;
  return Number.isFinite(a) && Number.isFinite(b) && b - a < 5 * 60_000;
}
