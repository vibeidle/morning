import { Play } from "lucide-react";
import { useState, type SyntheticEvent } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import { kindOfMedia } from "@/lib/media-kind";
import { useMediaRetry } from "@/lib/media-retry";
import { durationText } from "@/lib/message-payload";
import type { EnrichedMedia } from "@/lib/timeline";
import { cn, formatBytes, mediaHref } from "@/lib/utils";
import { useConversationLightbox, type LightboxMediaItem } from "../lightbox-context";
import { MediaUnavailable, SpoilerVeil } from "./media-fallback";
import { MediaLightbox } from "./media-lightbox";

function toLightboxItems(
  items: readonly EnrichedMedia[],
  revealedKeys: ReadonlySet<string>,
  messageTime?: string,
): LightboxMediaItem[] {
  const out: LightboxMediaItem[] = [];
  for (const entry of items) {
    const src = mediaHref(entry.media.url);
    if (!src) continue;
    const isVideo = kindOfMedia(entry.media) === "video";
    const key = `${entry.messageID}:${entry.media.url}`;
    out.push({
      kind: isVideo ? "video" : "image",
      src,
      poster: mediaHref(entry.media.thumbnail) ?? mediaHref(entry.hint?.preview),
      alt: entry.media.name || (isVideo ? messageText.video : messageText.image),
      name: entry.media.name,
      width: entry.media.width,
      height: entry.media.height,
      spoiler: Boolean(entry.hint?.spoiler && !revealedKeys.has(key)),
      messageID: entry.messageID,
      messageTime,
    });
  }
  return out;
}

const SINGLE_MEDIA_MAX_WIDTH = 380;
const SINGLE_MEDIA_MAX_HEIGHT = 300;
const SINGLE_ANIMATION_MAX_WIDTH = 280;
const SINGLE_ANIMATION_MAX_HEIGHT = 260;

function fittedSingleBoxStyle(width: number, height: number, fittedWidth: number, maxHeight: number) {
  return {
    aspectRatio: `${width} / ${height}`,
    width: `min(${fittedWidth}px, calc(100% - 2px))`,
    maxHeight: `${maxHeight}px`,
    minWidth: "1px",
    minHeight: "1px",
  };
}

function fittedNaturalStyle(width: number, height: number, maxWidth: number, maxHeight: number) {
  const scale = Math.min(1, maxWidth / width, maxHeight / height);
  const fittedWidth = Math.max(1, Math.round(width * scale));
  return fittedSingleBoxStyle(width, height, fittedWidth, maxHeight);
}

function AlbumCell({
  entry,
  compact,
  single,
  className,
  overflowCount,
  revealed,
  onReveal,
  onOpen,
}: {
  entry: EnrichedMedia;
  compact?: boolean;
  single?: boolean;
  className?: string;
  overflowCount?: number;
  revealed: boolean;
  onReveal: () => void;
  onOpen: () => void;
}) {
  useLocale();
  const isVideo = kindOfMedia(entry.media) === "video";
  const isAnimation = entry.hint?.presentation === "animation";
  const href = mediaHref(entry.media.url);
  const posterHref = isVideo
    ? mediaHref(entry.media.thumbnail) ?? mediaHref(entry.hint?.preview)
    : href;
  const previewHref = mediaHref(entry.hint?.preview);
  const retry = useMediaRetry(posterHref);
  const [loadedDims, setLoadedDims] = useState<{ href: string; width: number; height: number } | null>(null);
  const naturalDims =
    !compact && loadedDims && posterHref && loadedDims.href === posterHref ? loadedDims : undefined;

  const handleImageLoad = (e: SyntheticEvent<HTMLImageElement>) => {
    if (!compact) {
      const { naturalWidth, naturalHeight } = e.currentTarget;
      if (posterHref && naturalWidth > 0 && naturalHeight > 0) {
        setLoadedDims({ href: posterHref, width: naturalWidth, height: naturalHeight });
      }
    }
    retry.onLoad();
  };

  const name = entry.media.name || (isVideo ? messageText.video : messageText.image);
  const duration = durationText(entry.media.durationMs);
  const size = entry.media.size ? formatBytes(entry.media.size) : undefined;
  const ratio =
    entry.media.width && entry.media.height && entry.media.width > 0 && entry.media.height > 0
      ? entry.media.width / entry.media.height
      : undefined;

  if (!href) {
    return (
      <MediaUnavailable
        label={formatMessage(messageText.mediaUnavailable, {
          kind: isVideo ? messageText.video : messageText.image,
        })}
      />
    );
  }

  if (!isVideo && retry.status === "offline") {
    return <MediaUnavailable label={messageText.sourceOffline} onRetry={retry.retry} className={className} />;
  }
  if (!isVideo && retry.status === "failed") {
    return (
      <MediaUnavailable
        label={formatMessage(messageText.loadMediaFailed, { name })}
        onRetry={retry.retry}
        href={href}
        downloadName={name}
        className={className}
      />
    );
  }

  if (isAnimation) {
    const animDims =
      single && !compact && !isVideo
        ? ratio && entry.media.width && entry.media.height
          ? { width: entry.media.width, height: entry.media.height }
          : naturalDims
        : undefined;
    const animStyle = animDims
      ? fittedNaturalStyle(
          animDims.width,
          animDims.height,
          SINGLE_ANIMATION_MAX_WIDTH,
          SINGLE_ANIMATION_MAX_HEIGHT,
        )
      : undefined;

    return (
      <div
        ref={retry.ref}
        style={animStyle}
        className={cn(
          "relative overflow-hidden rounded-card border bg-muted",
          single
            ? compact
              ? "max-w-[280px]"
              : animStyle
                ? "box-content"
                : "w-fit max-w-[min(280px,100%)]"
            : "size-full",
          className,
        )}
      >
        <button
          type="button"
          onClick={() => {
            if (!revealed) {
              onReveal();
              return;
            }
            onOpen();
          }}
          aria-label={formatMessage(messageText.viewFullImage, { name })}
          className={cn(
            "relative block cursor-zoom-in outline-none focus-visible:ring-2 focus-visible:ring-ring",
            single && !compact && !animStyle ? "max-w-full" : "size-full",
          )}
        >
          {isVideo ? (
            <video
              src={href}
              poster={posterHref}
              autoPlay
              loop
              muted
              playsInline
              preload="metadata"
              className={cn(
                "block w-full object-cover",
                single ? "max-h-[260px] object-contain" : "size-full",
                !revealed && "blur-xl",
              )}
            />
          ) : (
            <img
              src={retry.src}
              alt={name}
              referrerPolicy="no-referrer"
              onLoad={handleImageLoad}
              onError={retry.onError}
              className={cn(
                "block",
                single && !compact
                  ? animStyle
                    ? "size-full object-contain"
                    : "h-auto w-auto max-h-[260px] max-w-full object-contain"
                  : cn("w-full object-cover", single ? "max-h-[260px] object-contain" : "size-full"),
                !revealed && "blur-xl",
              )}
            />
          )}
          <span className="absolute top-2 left-2 rounded-chip bg-media-overlay px-1.5 py-0.5 text-[11px] font-semibold text-media-overlay-foreground">
            {conversationText.gifBadge}
          </span>
        </button>
        <SpoilerVeil revealed={revealed} onReveal={onReveal} />
      </div>
    );
  }

  const showPosterImg = Boolean(posterHref && retry.status !== "failed" && retry.status !== "offline");
  const loading = showPosterImg && retry.status === "loading";
  const singleStyle =
    single && !compact
      ? ratio && entry.media.width && entry.media.height
        ? fittedSingleBoxStyle(
            entry.media.width,
            entry.media.height,
            Math.max(1, Math.min(SINGLE_MEDIA_MAX_WIDTH, Math.round(SINGLE_MEDIA_MAX_HEIGHT * ratio))),
            SINGLE_MEDIA_MAX_HEIGHT,
          )
        : !isVideo && !loading && naturalDims
          ? fittedNaturalStyle(
              naturalDims.width,
              naturalDims.height,
              SINGLE_MEDIA_MAX_WIDTH,
              SINGLE_MEDIA_MAX_HEIGHT,
            )
          : undefined
      : undefined;
  const shrinkSingleFallback = Boolean(single && !compact && !singleStyle && !ratio && !isVideo && !loading);

  const ariaLabel = isVideo
    ? formatMessage(messageText.playVideo, {
        name,
        details:
          duration || size
            ? formatMessage(messageText.mediaDetails, {
                details: [duration, size].filter(Boolean).join(messageText.separator),
              })
            : "",
      })
    : formatMessage(messageText.viewFullImage, { name });

  return (
    <div
      ref={retry.ref}
      style={singleStyle}
      className={cn(
        "group/media relative overflow-hidden rounded-card border bg-muted",
        single
          ? compact
            ? "h-16 w-24"
            : singleStyle
              ? "box-content"
              : isVideo
                ? "aspect-video w-[380px] max-w-full"
                : loading
                  ? "h-[160px] w-[220px] max-w-full"
                  : "w-fit max-h-[300px] max-w-[min(380px,100%)]"
          : "size-full",
        loading && "animate-pulse",
        className,
      )}
      aria-busy={loading}
    >
      {previewHref && loading && (
        <img
          src={previewHref}
          alt=""
          aria-hidden
          referrerPolicy="no-referrer"
          className="absolute inset-0 size-full scale-105 object-cover blur-md"
        />
      )}

      <button
        type="button"
        disabled={!isVideo && loading}
        onClick={() => {
          if (!revealed) {
            onReveal();
            return;
          }
          onOpen();
        }}
        aria-label={ariaLabel}
        className={cn(
          "relative block outline-none focus-visible:ring-2 focus-visible:ring-ring",
          shrinkSingleFallback ? "max-w-full" : "size-full",
          isVideo ? "cursor-pointer" : "cursor-zoom-in",
        )}
      >
        {showPosterImg && (!isVideo || retry.src) && (
          <img
            src={retry.src}
            alt={isVideo ? "" : name}
            referrerPolicy="no-referrer"
            onLoad={handleImageLoad}
            onError={retry.onError}
            className={cn(
              "block",
              single && !ratio && !isVideo
                ? singleStyle
                  ? "size-full object-contain"
                  : compact
                    ? "max-h-[300px] max-w-[380px] h-auto w-auto object-contain"
                    : "max-h-[300px] max-w-full h-auto w-auto object-contain"
                : "size-full object-cover",
              loading && "opacity-0",
              !revealed && "blur-xl",
            )}
          />
        )}

        {isVideo && (
          <span className="absolute inset-0 flex items-center justify-center">
            <span
              className={cn(
                "flex items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground shadow-sm transition-transform group-hover/media:scale-105",
                compact ? "size-7" : "size-11",
              )}
            >
              <Play className={cn("fill-current", compact ? "ml-0.5 size-3.5" : "ml-0.5 size-5")} aria-hidden />
            </span>
          </span>
        )}

        {isVideo && !compact && (duration || size) && (
          <span className="absolute right-2 bottom-2 flex items-center gap-1.5 rounded-chip bg-media-overlay px-1.5 py-0.5 text-[11px] font-medium text-media-overlay-foreground tabular">
            {duration && <span>{duration}</span>}
            {size && <span>{size}</span>}
          </span>
        )}

        {overflowCount !== undefined && overflowCount > 0 && (
          <span className="absolute inset-0 flex items-center justify-center bg-media-overlay text-lg font-semibold text-media-overlay-foreground tabular">
            +{overflowCount}
          </span>
        )}
      </button>

      <SpoilerVeil revealed={revealed} onReveal={onReveal} />
    </div>
  );
}

/**
 * AlbumGrid renders 1, 2, 3, 4, or 5+ visual attachments (images & video poster cards)
 * in a fixed-ratio gallery grid with zero <video> elements mounted in the message stream.
 */
export function AlbumGrid({
  items,
  compact,
  messageTime,
  onJumpToMessage,
}: {
  items: readonly EnrichedMedia[];
  compact?: boolean;
  messageTime?: string;
  onJumpToMessage?: (messageID: string, time?: string) => void;
}) {
  const lightbox = useConversationLightbox();
  const [localIndex, setLocalIndex] = useState<number | null>(null);
  const [revealedKeys, setRevealedKeys] = useState<Set<string>>(() => new Set());

  if (items.length === 0) return null;

  const lightboxItems = toLightboxItems(items, revealedKeys, messageTime);

  const revealKey = (key: string) => {
    setRevealedKeys((prev) => {
      if (prev.has(key)) return prev;
      const next = new Set(prev);
      next.add(key);
      return next;
    });
  };

  const openAt = (entryIdx: number) => {
    const targetEntry = items[entryIdx];
    const targetSrc = mediaHref(targetEntry?.media.url);
    const lbIdx = Math.max(
      0,
      lightboxItems.findIndex((it) => it.src === targetSrc),
    );
    if (lightboxItems.length === 0) return;
    if (lightbox) {
      lightbox.openLightbox(lightboxItems, lbIdx, { onJumpToMessage });
    } else {
      setLocalIndex(lbIdx);
    }
  };

  const count = items.length;
  const visibleItems = count > 5 ? items.slice(0, 5) : items;
  const cellSpanClass = (idx: number): string => {
    if (count === 1) return "min-w-0";
    if (count === 2) return "col-span-3 aspect-square";
    if (count === 3) return idx === 0 ? "col-span-4 row-span-2" : "col-span-2";
    if (count === 4) return "col-span-3 aspect-4/3";
    return idx < 2 ? "col-span-3 aspect-4/3" : "col-span-2 aspect-square";
  };

  return (
    <>
      <div
        className={
          count === 1
            ? "block min-w-0"
            : cn(
                "grid w-[460px] max-w-full grid-cols-6 gap-[3px]",
                count === 3 && "h-[260px] grid-rows-2",
              )
        }
      >
        {visibleItems.map((entry, idx) => {
          const overflow = count > 5 && idx === 4 ? count - 5 : undefined;
          const cellKey = `${entry.messageID}:${entry.media.url}`;
          const cellRevealed = !entry.hint?.spoiler || revealedKeys.has(cellKey);
          return (
            <div key={cellKey} className={cellSpanClass(idx)}>
              <AlbumCell
                entry={entry}
                compact={compact}
                single={count === 1}
                overflowCount={overflow}
                revealed={cellRevealed}
                onReveal={() => revealKey(cellKey)}
                onOpen={() => openAt(idx)}
              />
            </div>
          );
        })}
      </div>

      {!lightbox && localIndex !== null && (
        <MediaLightbox
          open
          onOpenChange={(open) => {
            if (!open) setLocalIndex(null);
          }}
          items={lightboxItems}
          startIndex={localIndex}
          onJumpToMessage={onJumpToMessage}
        />
      )}
    </>
  );
}
