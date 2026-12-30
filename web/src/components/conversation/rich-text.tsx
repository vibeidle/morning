import { Check, Copy } from "lucide-react";
import { lazy, Suspense, useMemo, useState, type ReactNode } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import type { Entity } from "@/lib/message-payload";
import { buildEntitySegments, type TextSegment } from "@/lib/rich-entities";
import { cn, mediaHref } from "@/lib/utils";
import { MorningRefsBoundary } from "@/lib/workspace-refs";
import { useCopyFeedback } from "./use-copy-feedback";

const Markdown = lazy(() => import("../markdown"));

function CodeBlock({ code, language }: { code: string; language?: string }) {
  useLocale();
  const { copied, copy } = useCopyFeedback();

  return (
    <div className="my-1.5 max-w-[560px] overflow-hidden rounded-card border bg-muted/60">
      <div className="flex items-center justify-between border-b border-border-subtle px-3 py-1 text-[11px] text-muted-foreground">
        <span className="font-mono">{language || "code"}</span>
        <button
          type="button"
          aria-label={conversationText.copyCode}
          onClick={() => copy(code)}
          className="inline-flex items-center gap-1 rounded-chip px-1.5 py-0.5 text-muted-foreground hover:bg-hover hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          {copied ? <Check className="size-3 text-success" aria-hidden /> : <Copy className="size-3" aria-hidden />}
          <span>{copied ? conversationText.copied : conversationText.copyCode}</span>
        </button>
      </div>
      <pre className="overflow-x-auto px-3 py-2 font-mono text-xs leading-relaxed text-foreground">
        <code>{code}</code>
      </pre>
    </div>
  );
}

function SpoilerSpan({ children }: { children: ReactNode }) {
  useLocale();
  const [revealed, setRevealed] = useState(false);

  if (revealed) {
    return <span className="rounded-chip bg-muted/60 px-0.5">{children}</span>;
  }

  return (
    <button
      type="button"
      onClick={(e) => {
        e.stopPropagation();
        setRevealed(true);
      }}
      aria-label={conversationText.spoilerReveal}
      className="inline rounded-chip bg-muted px-1 text-transparent select-none transition-colors hover:bg-active focus-visible:ring-2 focus-visible:ring-ring outline-none"
    >
      <span className="opacity-0">{children}</span>
    </button>
  );
}

function renderWithHighlight(text: string, needle?: string): ReactNode {
  if (!needle) return text;
  const idx = text.indexOf(needle);
  if (idx < 0) return text;
  const before = text.slice(0, idx);
  const match = text.slice(idx, idx + needle.length);
  const after = text.slice(idx + needle.length);
  return (
    <>
      {before}
      <mark className="rounded-[3px] bg-highlight px-0.5 text-foreground ring-1 ring-inset ring-warning/40">
        {match}
      </mark>
      {after}
    </>
  );
}

function isStandardEntity(e: TextSegment["entities"][number]): e is Entity {
  return e.type !== "__quote_highlight";
}

function isBlockSegment(seg?: TextSegment): boolean {
  if (!seg) return false;
  return seg.entities.some((e) => e.type === "pre" || e.type === "blockquote");
}

function renderSegment(
  seg: TextSegment,
  idx: number,
  onMentionClick?: (contactID: string) => void,
  trimLeadingNewline = false,
): ReactNode {
  const stdEntities = seg.entities.filter(isStandardEntity);
  const hasQuoteHighlight = seg.entities.some((e) => e.type === "__quote_highlight");

  const preEntity = stdEntities.find((e) => e.type === "pre");
  if (preEntity) {
    return <CodeBlock key={idx} code={seg.text} language={preEntity.language} />;
  }

  const displayText = trimLeadingNewline ? seg.text.replace(/^\r?\n/, "") : seg.text;
  if (trimLeadingNewline && displayText.length === 0) return null;

  const emojiEntity = stdEntities.find((e) => e.type === "emoji" && e.image);
  if (emojiEntity && emojiEntity.image) {
    const imgHref = mediaHref(emojiEntity.image);
    if (imgHref) {
      return (
        <img
          key={idx}
          src={imgHref}
          alt={displayText}
          title={displayText}
          referrerPolicy="no-referrer"
          className="inline-block size-5 align-text-bottom object-contain"
        />
      );
    }
  }

  let node: ReactNode = hasQuoteHighlight ? (
    <mark className="rounded-[3px] bg-highlight px-0.5 text-foreground ring-1 ring-inset ring-warning/40">
      {displayText}
    </mark>
  ) : (
    displayText
  );
  const hasBold = stdEntities.some((e) => e.type === "bold");
  const hasItalic = stdEntities.some((e) => e.type === "italic");
  const hasUnderline = stdEntities.some((e) => e.type === "underline");
  const hasStrike = stdEntities.some((e) => e.type === "strikethrough");
  const hasCode = stdEntities.some((e) => e.type === "code");
  const hasQuote = stdEntities.some((e) => e.type === "blockquote");
  const hasSpoiler = stdEntities.some((e) => e.type === "spoiler");
  const linkEntity = stdEntities.find((e) => e.type === "link" && e.url);
  const mentionEntity = stdEntities.find((e) => e.type === "mention");
  const hasHashtag = stdEntities.some((e) => e.type === "hashtag");
  const hasCommand = stdEntities.some((e) => e.type === "command");

  if (hasCode) {
    node = (
      <code className="rounded-chip bg-muted px-1 py-0.5 font-mono text-[12.5px] text-foreground">
        {node}
      </code>
    );
  }
  if (hasBold) node = <strong className="font-semibold">{node}</strong>;
  if (hasItalic) node = <em className="italic">{node}</em>;
  if (hasUnderline) node = <span className="underline underline-offset-2">{node}</span>;
  if (hasStrike) node = <del className="line-through opacity-75">{node}</del>;

  if (linkEntity && linkEntity.url) {
    node = (
      <a
        href={linkEntity.url}
        target="_blank"
        rel="noreferrer noopener"
        className="text-primary underline decoration-primary/40 underline-offset-2 hover:decoration-primary"
      >
        {node}
      </a>
    );
  } else if (mentionEntity) {
    if (mentionEntity.contactID && onMentionClick) {
      node = (
        <button
          type="button"
          onClick={() => onMentionClick(mentionEntity.contactID!)}
          className="inline rounded-chip bg-primary-soft px-1 font-medium text-foreground hover:bg-selected focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          {node}
        </button>
      );
    } else {
      node = <span className="rounded-chip bg-primary-soft px-1 font-medium text-foreground">{node}</span>;
    }
  } else if (hasHashtag || hasCommand) {
    node = <span className="font-medium text-primary">{node}</span>;
  }

  if (hasSpoiler) {
    node = <SpoilerSpan>{node}</SpoilerSpan>;
  }

  if (hasQuote) {
    node = (
      <blockquote className="my-1 max-w-[560px] border-l-2 border-border pl-2.5 text-muted-foreground">
        {node}
      </blockquote>
    );
  }

  return <span key={idx}>{node}</span>;
}

/**
 * RichText renders message text using UTF-16 entities when payload.entities is an array
 * (even empty []), and falls back to the lazy Markdown renderer when entities is undefined.
 */
export function RichText({
  text,
  entities,
  channelID,
  mediaType,
  markdown,
  highlightExcerpt,
  className,
  onMentionClick,
}: {
  text: string;
  entities?: Entity[];
  channelID?: string;
  mediaType?: string;
  markdown?: boolean;
  highlightExcerpt?: string;
  className?: string;
  onMentionClick?: (contactID: string) => void;
}) {
  const texts = useMemo(() => [text], [text]);
  const segments = useMemo(
    () => (Array.isArray(entities) ? buildEntitySegments(text, entities, highlightExcerpt) : undefined),
    [text, entities, highlightExcerpt],
  );

  if (segments !== undefined) {
    return (
      <div
        data-locale-data
        className={cn("max-w-[78ch] text-base leading-[1.6] text-foreground whitespace-pre-wrap wrap-anywhere", className)}
      >
        {segments.map((seg, idx) =>
          renderSegment(seg, idx, onMentionClick, idx > 0 && isBlockSegment(segments[idx - 1]) && !isBlockSegment(seg)),
        )}
      </div>
    );
  }

  if (highlightExcerpt && text.includes(highlightExcerpt)) {
    return (
      <div
        data-locale-data
        className={cn("max-w-[78ch] text-base leading-[1.6] text-foreground whitespace-pre-wrap wrap-anywhere", className)}
      >
        {renderWithHighlight(text, highlightExcerpt)}
      </div>
    );
  }

  return (
    <div data-locale-data className={cn("max-w-[78ch] text-base leading-[1.6] text-foreground wrap-anywhere", className)}>
      <MorningRefsBoundary texts={texts}>
        <Suspense fallback={<p className="leading-[1.6] whitespace-pre-wrap">{text}</p>}>
          <Markdown
            text={text}
            channelID={markdown ? undefined : channelID}
            mediaType={mediaType}
            className={markdown || channelID === undefined ? undefined : "prose-morning prose-chat"}
          />
        </Suspense>
      </MorningRefsBoundary>
    </div>
  );
}
