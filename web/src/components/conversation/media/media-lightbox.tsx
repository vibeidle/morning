import { Dialog as DialogPrimitive } from "radix-ui";
import { ChevronLeft, ChevronRight, Download, LocateFixed, X } from "lucide-react";
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import { claimPlayback, releasePlayback } from "@/lib/media-playback";
import { cn } from "@/lib/utils";
import type { LightboxMediaItem } from "../lightbox-context";
import { MediaUnavailable, SpoilerVeil } from "./media-fallback";

export type MediaLightboxProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  items?: readonly LightboxMediaItem[];
  startIndex?: number;
  src?: string;
  alt?: string;
  closeLabel?: string;
  onJumpToMessage?: (messageID: string, time?: string) => void;
};

function LightboxVideoStage({
  item,
  playbackOwner,
}: {
  item: LightboxMediaItem;
  playbackOwner: string;
}) {
  useLocale();
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const lastVideoElRef = useRef<HTMLVideoElement | null>(null);
  const tokenRef = useRef<number | null>(null);
  const [attempt, setAttempt] = useState(0);
  const [failed, setFailed] = useState(false);

  const setVideoNode = useCallback((node: HTMLVideoElement | null) => {
    videoRef.current = node;
    if (node) lastVideoElRef.current = node;
  }, []);

  const src = attempt ? `${item.src}${item.src.includes("?") ? "&" : "?"}r=${attempt}` : item.src;
  const validSize =
    typeof item.width === "number" &&
    typeof item.height === "number" &&
    Number.isFinite(item.width) &&
    Number.isFinite(item.height) &&
    item.width > 0 &&
    item.height > 0;
  const videoStyle = validSize
    ? {
        aspectRatio: `${item.width!} / ${item.height!}`,
        width: `min(calc(100vw - 5rem), calc((100vh - 9rem) * ${item.width! / item.height!}), ${item.width!}px)`,
      }
    : undefined;

  useEffect(() => {
    const token = claimPlayback(playbackOwner, () => {
      (videoRef.current ?? lastVideoElRef.current)?.pause();
    });
    tokenRef.current = token;
    return () => {
      (videoRef.current ?? lastVideoElRef.current)?.pause();
      if (tokenRef.current !== null) {
        releasePlayback(playbackOwner, tokenRef.current);
        tokenRef.current = null;
      }
    };
  }, [playbackOwner, src]);

  if (failed) {
    return (
      <div onClick={(e) => e.stopPropagation()}>
        <MediaUnavailable
          label={formatMessage(messageText.loadMediaFailed, { name: item.name || item.alt || messageText.video })}
          className="border-border bg-card text-foreground"
          onRetry={() => {
            setFailed(false);
            setAttempt((n) => n + 1);
          }}
        />
      </div>
    );
  }

  return (
    <video
      ref={setVideoNode}
      key={src}
      src={src}
      poster={item.poster}
      width={validSize ? item.width : undefined}
      height={validSize ? item.height : undefined}
      preload="auto"
      controls
      autoPlay
      playsInline
      aria-label={item.alt}
      style={videoStyle}
      onPlay={() => {
        tokenRef.current = claimPlayback(playbackOwner, () => {
          (videoRef.current ?? lastVideoElRef.current)?.pause();
        });
      }}
      onPause={() => {
        if (tokenRef.current !== null) {
          releasePlayback(playbackOwner, tokenRef.current);
          tokenRef.current = null;
        }
      }}
      onError={() => setFailed(true)}
      onClick={(e) => e.stopPropagation()}
      className="max-h-[calc(100dvh-9rem)] max-w-[calc(100vw-5rem)] rounded-card bg-foreground shadow-dialog"
    />
  );
}

/**
 * MediaLightbox displays single images or multi-item image/video galleries with keyboard
 * navigation, thumbnail strip, download, optional jump-to-message, and exclusive video playback.
 */
export function MediaLightbox({
  open,
  onOpenChange,
  items,
  startIndex = 0,
  src,
  alt,
  closeLabel,
  onJumpToMessage,
}: MediaLightboxProps) {
  useLocale();
  const playbackOwner = useId();
  const normalized: readonly LightboxMediaItem[] =
    items && items.length > 0
      ? items
      : src
        ? [{ kind: "image", src, alt: alt || messageText.image, name: alt }]
        : [];
  const safeStart = Math.min(Math.max(0, startIndex), Math.max(0, normalized.length - 1));
  const [index, setIndex] = useState(safeStart);
  const [revealedSpoilers, setRevealedSpoilers] = useState<Set<number>>(() => new Set());

  useEffect(() => {
    if (open) {
      setIndex(safeStart);
      setRevealedSpoilers(new Set());
    }
  }, [open, safeStart, normalized.length]);

  const current = normalized[index] ?? normalized[0];
  const currentHiddenSpoiler = Boolean(current?.spoiler && !revealedSpoilers.has(index));
  const isGallery = normalized.length > 1;
  const canPrev = isGallery && index > 0;
  const canNext = isGallery && index < normalized.length - 1;

  const goPrev = useCallback(() => {
    setIndex((curr) => (curr > 0 ? curr - 1 : curr));
  }, []);

  const goNext = useCallback(() => {
    setIndex((curr) => (curr < normalized.length - 1 ? curr + 1 : curr));
  }, [normalized.length]);

  useEffect(() => {
    if (!open || !isGallery) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "ArrowLeft") {
        event.preventDefault();
        goPrev();
      } else if (event.key === "ArrowRight") {
        event.preventDefault();
        goNext();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, isGallery, goPrev, goNext]);

  if (!current) return null;

  const effectiveCloseLabel = closeLabel ?? messageText.close;
  const titleText = current.name || current.alt || messageText.image;

  return (
    <DialogPrimitive.Root open={open} onOpenChange={onOpenChange}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-50 bg-foreground/90 backdrop-blur-sm dark:bg-background/92 data-[state=open]:animate-in data-[state=open]:fade-in-0" />
        <DialogPrimitive.Content
          aria-describedby={undefined}
          className="fixed inset-0 z-50 flex flex-col items-center justify-between p-4 outline-none"
          onClick={() => onOpenChange(false)}
        >
          <DialogPrimitive.Title className="sr-only">{titleText}</DialogPrimitive.Title>

          <div
            className="flex w-full items-center justify-between gap-3 px-2 py-1 text-xs text-media-overlay-foreground"
            style={{ paddingRight: "calc(0.5rem + var(--mygo-titlebar-inset-right, 0px))" }}
            onClick={(e) => e.stopPropagation()}
          >
            <div className="flex min-w-0 items-center gap-2 rounded-pill bg-media-overlay px-3 py-1">
              {isGallery && (
                <span className="shrink-0 font-medium tabular">
                  {formatMessage(conversationText.lightboxCounter, { current: index + 1, total: normalized.length })}
                </span>
              )}
              <span className="truncate">{titleText}</span>
            </div>

            <div className="flex shrink-0 items-center gap-1.5">
              {onJumpToMessage && current.messageID && (
                <button
                  type="button"
                  aria-label={conversationText.jumpToMessage}
                  title={conversationText.jumpToMessage}
                  onClick={() => {
                    const targetID = current.messageID!;
                    const targetTime = current.messageTime;
                    onOpenChange(false);
                    onJumpToMessage(targetID, targetTime);
                  }}
                  className="inline-flex size-8 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground transition-opacity hover:opacity-90 focus-visible:ring-2 focus-visible:ring-ring outline-none"
                >
                  <LocateFixed className="size-4" aria-hidden />
                </button>
              )}
              <a
                href={current.src}
                download={current.name || undefined}
                target="_blank"
                rel="noreferrer noopener"
                referrerPolicy="no-referrer"
                aria-label={conversationText.lightboxDownload}
                title={conversationText.lightboxDownload}
                className="inline-flex size-8 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground transition-opacity hover:opacity-90 focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                <Download className="size-4" aria-hidden />
              </a>
              <DialogPrimitive.Close
                aria-label={effectiveCloseLabel}
                title={effectiveCloseLabel}
                style={{ right: "calc(1rem + var(--mygo-titlebar-inset-right, 0px))" }}
                className="inline-flex size-8 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground transition-opacity hover:opacity-90 focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                <X className="size-4" aria-hidden />
              </DialogPrimitive.Close>
            </div>
          </div>

          <div className="relative flex min-h-0 flex-1 w-full items-center justify-center px-12">
            {isGallery && (
              <button
                type="button"
                disabled={!canPrev}
                aria-label={conversationText.lightboxPrev}
                onClick={(e) => {
                  e.stopPropagation();
                  goPrev();
                }}
                className="absolute left-2 inline-flex size-10 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground transition-opacity hover:opacity-90 disabled:pointer-events-none disabled:opacity-30 focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                <ChevronLeft className="size-5" aria-hidden />
              </button>
            )}

            {current.kind === "video" ? (
              currentHiddenSpoiler ? (
                <div className="relative h-64 w-96 max-w-full overflow-hidden rounded-card border bg-muted" onClick={(e) => e.stopPropagation()}>
                  {current.poster && (
                    <img src={current.poster} alt="" referrerPolicy="no-referrer" className="size-full object-cover blur-xl" />
                  )}
                  <SpoilerVeil
                    revealed={false}
                    onReveal={() => setRevealedSpoilers((prev) => new Set(prev).add(index))}
                  />
                </div>
              ) : (
                <LightboxVideoStage key={`${index}-${current.src}`} item={current} playbackOwner={playbackOwner} />
              )
            ) : (
              <div className="relative inline-flex max-h-[calc(100dvh-9rem)] max-w-full overflow-hidden rounded-card" onClick={(e) => e.stopPropagation()}>
                <img
                  src={current.src}
                  alt={current.alt}
                  referrerPolicy="no-referrer"
                  className={cn(
                    "max-h-[calc(100dvh-9rem)] max-w-full rounded-card object-contain shadow-dialog",
                    currentHiddenSpoiler && "blur-2xl",
                  )}
                />
                {currentHiddenSpoiler && (
                  <SpoilerVeil
                    revealed={false}
                    onReveal={() => setRevealedSpoilers((prev) => new Set(prev).add(index))}
                  />
                )}
              </div>
            )}

            {isGallery && (
              <button
                type="button"
                disabled={!canNext}
                aria-label={conversationText.lightboxNext}
                onClick={(e) => {
                  e.stopPropagation();
                  goNext();
                }}
                className="absolute right-2 inline-flex size-10 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground transition-opacity hover:opacity-90 disabled:pointer-events-none disabled:opacity-30 focus-visible:ring-2 focus-visible:ring-ring outline-none"
              >
                <ChevronRight className="size-5" aria-hidden />
              </button>
            )}
          </div>

          {isGallery ? (
            <div
              className="flex max-w-full items-center gap-1.5 overflow-x-auto rounded-card bg-media-overlay p-1.5"
              onClick={(e) => e.stopPropagation()}
            >
              {normalized.map((item, idx) => {
                const active = idx === index;
                const thumbSrc = item.kind === "video" ? item.poster : item.src;
                return (
                  <button
                    key={`${item.src}-${idx}`}
                    type="button"
                    aria-label={formatMessage(conversationText.lightboxCounter, {
                      current: idx + 1,
                      total: normalized.length,
                    })}
                    aria-current={active ? "true" : undefined}
                    onClick={() => setIndex(idx)}
                    className={cn(
                      "relative size-11 shrink-0 overflow-hidden rounded-chip border bg-muted outline-none transition-opacity focus-visible:ring-2 focus-visible:ring-ring",
                      active ? "border-media-overlay-foreground opacity-100 ring-2 ring-media-overlay-foreground/60" : "border-transparent opacity-60 hover:opacity-90",
                    )}
                  >
                    {thumbSrc ? (
                      <img
                        src={thumbSrc}
                        alt=""
                        referrerPolicy="no-referrer"
                        className={cn(
                          "size-full object-cover",
                          item.spoiler && !revealedSpoilers.has(idx) && "blur-md scale-110",
                        )}
                      />
                    ) : (
                      <span className="flex size-full items-center justify-center text-[10px] text-muted-foreground">
                        {messageText.video}
                      </span>
                    )}
                  </button>
                );
              })}
            </div>
          ) : (
            <div className="h-2" />
          )}
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}
