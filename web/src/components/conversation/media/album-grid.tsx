import { Play } from "lucide-react";
import { useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import { useMediaRetry } from "@/lib/media-retry";
import { durationText } from "@/lib/message-payload";
import type { EnrichedMedia } from "@/lib/timeline";
import { cn, formatBytes, mediaHref } from "@/lib/utils";
import { useConversationLightbox, type LightboxMediaItem } from "../lightbox-context";
import { MediaUnavailable, SpoilerVeil } from "./media-fallback";
import { MediaLightbox } from "./media-lightbox";

function toLightboxItems(items: readonly EnrichedMedia[], messageTime?: string): LightboxMediaItem[] {
  const out: LightboxMediaItem[] = [];
  for (const entry of items) {
    const src = mediaHref(entry.media.url);
    if (!src) continue;
    const isVideo = entry.media.type === "video" || entry.media.mimeType?.startsWith("video/");
    out.push({
      kind: isVideo ? "video" : "image",
      src,
      poster: mediaHref(entry.media.thumbnail) ?? mediaHref(entry.hint?.preview),
      alt: entry.media.name || (isVideo ? messageText.video : messageText.image),
      name: entry.media.name,
      width: entry.media.width,
      height: entry.media.height,
      messageID: entry.messageID,
      messageTime,
    });
  }
  return out;
}

function AlbumCell({
  entry,
  compact,
  single,
  className,
  overflowCount,
  onOpen,
}: {
  entry: EnrichedMedia;
  compact?: boolean;
  single?: boolean;
  className?: string;
  overflowCount?: number;
  onOpen: () => void;
}) {
  useLocale();
  const isVideo = entry.media.type === "video" || entry.media.mimeType?.startsWith("video/");
  const isAnimation = entry.hint?.presentation === "animation";
  const href = mediaHref(entry.media.url);
  const posterHref = isVideo
    ? mediaHref(entry.media.thumbnail) ?? mediaHref(entry.hint?.preview)
    : href;
  const previewHref = mediaHref(entry.hint?.preview);
  const retry = useMediaRetry(posterHref);
  const [revealed, setRevealed] = useState(!entry.hint?.spoiler);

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

  if (isAnimation) {
    return (
      <div
        ref={retry.ref}
        className={cn(
          "relative overflow-hidden rounded-card border bg-muted",
          single ? "max-w-[280px]" : "size-full",
          className,
        )}
      >
        {!isVideo && (retry.status === "failed" || retry.status === "offline") ? (
          <MediaUnavailable
            label={
              retry.status === "offline"
                ? messageText.sourceOffline
                : formatMessage(messageText.loadMediaFailed, { name })
            }
            onRetry={retry.retry}
          />
        ) : (
          <button
            type="button"
            onClick={() => {
              if (!revealed) {
                setRevealed(true);
                return;
              }
              onOpen();
            }}
            aria-label={formatMessage(messageText.viewFullImage, { name })}
            className="relative block size-full cursor-zoom-in outline-none focus-visible:ring-2 focus-visible:ring-ring"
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
                onLoad={retry.onLoad}
                onError={retry.onError}
                className={cn(
                  "block w-full object-cover",
                  single ? "max-h-[260px] object-contain" : "size-full",
                  !revealed && "blur-xl",
                )}
              />
            )}
            <span className="absolute top-2 left-2 rounded-chip bg-media-overlay px-1.5 py-0.5 text-[10px] font-semibold text-media-overlay-foreground">
              {conversationText.gifBadge}
            </span>
          </button>
        )}
        <SpoilerVeil revealed={revealed} onReveal={() => setRevealed(true)} />
      </div>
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
        className={className}
      />
    );
  }

  const showPosterImg = Boolean(posterHref && retry.status !== "failed" && retry.status !== "offline");
  const loading = showPosterImg && retry.status === "loading";
  const singleStyle =
    single && !compact && ratio
      ? {
          aspectRatio: `${entry.media.width} / ${entry.media.height}`,
          width: ratio >= 1 ? "min(380px, 100%)" : `min(${Math.round(300 * ratio)}px, 100%)`,
          maxHeight: "300px",
        }
      : undefined;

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
            : ratio
              ? "max-w-[380px]"
              : isVideo
                ? "aspect-video w-[320px] max-w-full"
                : "max-h-[300px] max-w-[380px]"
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
            setRevealed(true);
            return;
          }
          onOpen();
        }}
        aria-label={ariaLabel}
        className={cn(
          "relative block size-full outline-none focus-visible:ring-2 focus-visible:ring-ring",
          isVideo ? "cursor-pointer" : "cursor-zoom-in",
        )}
      >
        {showPosterImg && (!isVideo || retry.src) && (
          <img
            src={retry.src}
            alt={isVideo ? "" : name}
            referrerPolicy="no-referrer"
            onLoad={retry.onLoad}
            onError={retry.onError}
            className={cn(
              "block",
              single && !ratio && !isVideo
                ? "max-h-[300px] max-w-[380px] h-auto w-auto object-contain"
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

      <SpoilerVeil revealed={revealed} onReveal={() => setRevealed(true)} />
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

  if (items.length === 0) return null;

  const lightboxItems = toLightboxItems(items, messageTime);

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

  if (items.length === 1) {
    return (
      <>
        <AlbumCell entry={items[0]} compact={compact} single onOpen={() => openAt(0)} />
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

  const count = items.length;

  return (
    <>
      {count === 2 && (
        <div className="grid w-[420px] max-w-full grid-cols-2 gap-[3px]">
          {items.map((entry, idx) => (
            <div key={`${entry.messageID}-${entry.media.url}-${idx}`} className="aspect-square">
              <AlbumCell entry={entry} compact={compact} onOpen={() => openAt(idx)} />
            </div>
          ))}
        </div>
      )}

      {count === 3 && (
        <div className="grid h-[260px] w-[420px] max-w-full grid-cols-[2fr_1fr] grid-rows-2 gap-[3px]">
          <div className="row-span-2">
            <AlbumCell entry={items[0]} compact={compact} onOpen={() => openAt(0)} />
          </div>
          <div>
            <AlbumCell entry={items[1]} compact={compact} onOpen={() => openAt(1)} />
          </div>
          <div>
            <AlbumCell entry={items[2]} compact={compact} onOpen={() => openAt(2)} />
          </div>
        </div>
      )}

      {count === 4 && (
        <div className="grid w-[420px] max-w-full grid-cols-2 gap-[3px]">
          {items.map((entry, idx) => (
            <div key={`${entry.messageID}-${entry.media.url}-${idx}`} className="aspect-4/3">
              <AlbumCell entry={entry} compact={compact} onOpen={() => openAt(idx)} />
            </div>
          ))}
        </div>
      )}

      {count >= 5 && (
        <div className="grid w-[420px] max-w-full gap-[3px]">
          <div className="grid grid-cols-2 gap-[3px]">
            {items.slice(0, 2).map((entry, idx) => (
              <div key={`${entry.messageID}-${entry.media.url}-${idx}`} className="aspect-4/3">
                <AlbumCell entry={entry} compact={compact} onOpen={() => openAt(idx)} />
              </div>
            ))}
          </div>
          <div className="grid grid-cols-3 gap-[3px]">
            {items.slice(2, 5).map((entry, offset) => {
              const idx = offset + 2;
              const overflow = idx === 4 && count > 5 ? count - 5 : undefined;
              return (
                <div key={`${entry.messageID}-${entry.media.url}-${idx}`} className="aspect-square">
                  <AlbumCell
                    entry={entry}
                    compact={compact}
                    overflowCount={overflow}
                    onOpen={() => openAt(idx)}
                  />
                </div>
              );
            })}
          </div>
        </div>
      )}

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
