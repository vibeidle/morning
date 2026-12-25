import { messageText } from "@/locales/message";
import { formatMessage } from "@/locales/format-message";
import { Dialog as DialogPrimitive } from "radix-ui";
import { FileText, ImageOff, Play, RotateCw, X } from "lucide-react";
import { createContext, useContext, useEffect, useRef, useState } from "react";
import type { Media } from "@/lib/api";
import { parseFileReference } from "@/lib/file-reference";
import { cn, formatBytes, mediaHref } from "@/lib/utils";
import { durationText } from "@/lib/message-payload";

/** CompactMedia shrinks previews nested in another record, such as a quoted message. */
export const CompactMedia = createContext(false);

/** MessageMedia is the media index of the message being rendered, for references in its text. */
export const MessageMedia = createContext<Media[]>([]);

/**
 * Delays before each automatic reload. Channel media may not be downloadable the moment a
 * message arrives, so a failed load is retried a bounded number of times, then left to the user.
 * Each delay is jittered by ±25% so many failed loads do not return to the source at once.
 */
export const MEDIA_RETRY_DELAYS = [1000, 3000, 8000];

/** Concurrent media loads per source. Channels may rate-limit (429) a burst of requests. */
export const MEDIA_CONCURRENCY = 4;

type Waiter = { state: "waiting" | "granted" | "done"; grant: () => void };
const pools = new Map<string, { active: number; queue: Waiter[] }>();

/** poolOf groups requests by the serving origin; file references no longer expose an owner. */
function poolOf(href: string): string {
  if (/^https?:\/\//i.test(href)) return new URL(href).host;
  return "files";
}

/**
 * acquire calls grant when a load slot is free — synchronously if one is free now. The returned
 * function ends the request: it releases a granted slot or drops a waiting one, and is idempotent.
 */
function acquire(key: string, grant: () => void): () => void {
  let pool = pools.get(key);
  if (!pool) pools.set(key, (pool = { active: 0, queue: [] }));
  const p = pool;
  const waiter: Waiter = { state: "waiting", grant };
  const start = (w: Waiter) => {
    p.active++;
    w.state = "granted";
    w.grant();
  };
  if (p.active < MEDIA_CONCURRENCY) start(waiter);
  else p.queue.push(waiter);
  return () => {
    const was = waiter.state;
    waiter.state = "done";
    if (was === "waiting") p.queue.splice(p.queue.indexOf(waiter), 1);
    if (was !== "granted") return;
    p.active--;
    const next = p.queue.shift();
    if (next) start(next);
  };
}

type RetryState = { href?: string; attempt: number; nonce: number; status: "loading" | "loaded" | "failed" | "offline" };

/**
 * probeOffline asks whether a failed Channel file failed because its source is offline. morning
 * answers 503 for an offline Channel without a backup; other failures keep the retry backoff.
 */
async function probeOffline(href: string): Promise<boolean> {
  if (!href.startsWith("/files/")) return false;
  try {
    return (await fetch(href, { method: "HEAD", cache: "no-store" })).status === 503;
  } catch {
    return false;
  }
}

/**
 * useMediaRetry drives one media element. It requests nothing until the element is near the
 * viewport, then waits for a per-source slot and holds it until the load ends, so a long chat
 * does not burst the Channel. A changed URL or retry needs a fresh slot. Each retry appends a
 * cache-busting query that the servers ignore. A confirmed offline source stops automatic retries.
 */
export function useMediaRetry(href?: string) {
  const [state, setState] = useState<RetryState>({ href, attempt: 0, nonce: 0, status: "loading" });
  const [node, setNode] = useState<Element | null>(null);
  const [visible, setVisible] = useState(typeof IntersectionObserver === "undefined");
  const [granted, setGranted] = useState(false);
  const slot = useRef<(() => void) | undefined>(undefined);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  if (state.href !== href) setState({ href, attempt: 0, nonce: 0, status: "loading" });

  useEffect(() => {
    if (!node || visible) return;
    const observer = new IntersectionObserver((entries) => entries.some((e) => e.isIntersecting) && setVisible(true), { rootMargin: "400px" });
    observer.observe(node);
    return () => observer.disconnect();
  }, [node, visible]);

  const waiting = !!href && visible && state.status === "loading";
  useEffect(() => {
    if (!waiting) return;
    const end = acquire(poolOf(href!), () => setGranted(true));
    slot.current = end;
    return () => {
      end();
      slot.current = undefined;
      setGranted(false);
    };
  }, [waiting, href, state.nonce]);

  useEffect(
    () => () => {
      clearTimeout(timer.current);
      timer.current = undefined;
    },
    [href],
  );

  const done = () => {
    slot.current?.();
    slot.current = undefined;
  };
  const ready = waiting ? granted : state.status === "loaded";
  const src = href && ready ? (state.nonce ? `${href}${href.includes("?") ? "&" : "?"}r=${state.nonce}` : href) : undefined;
  const onLoad = () => {
    done();
    setState((s) => (s.href === href ? { ...s, status: "loaded" } : s));
  };
  const onError = () => {
    if (timer.current) return;
    done();
    void probeOffline(href!).then((offline) => {
      if (!offline) return;
      clearTimeout(timer.current);
      timer.current = undefined;
      setState((s) => (s.href === href ? { ...s, status: "offline" } : s));
    });
    if (state.attempt >= MEDIA_RETRY_DELAYS.length) {
      setState((s) => (s.href === href ? { ...s, status: "failed" } : s));
      return;
    }
    setGranted(false);
    const delay = MEDIA_RETRY_DELAYS[state.attempt] * (0.75 + Math.random() * 0.5);
    timer.current = setTimeout(() => {
      timer.current = undefined;
      setState((s) => (s.href === href ? { ...s, attempt: s.attempt + 1, nonce: s.nonce + 1 } : s));
    }, delay);
  };
  const retry = () => {
    clearTimeout(timer.current);
    timer.current = undefined;
    setState((s) => ({ ...s, attempt: 0, nonce: s.nonce + 1, status: "loading" }));
  };
  return { ref: setNode, src, status: state.status, onLoad, onError, retry };
}

const VIDEO_EXTENSIONS = new Set(["mp4", "webm", "mov", "m4v"]);
const IMAGE_EXTENSIONS = new Set(["jpg", "jpeg", "png", "gif", "webp", "avif", "bmp", "svg"]);
const AUDIO_EXTENSIONS = new Set(["mp3", "wav", "ogg", "m4a", "aac", "flac", "opus"]);

/** urlExtensionKind infers media kind strictly from media.url extensions, never from display labels. */
function urlExtensionKind(url?: string): "image" | "video" | "audio" | undefined {
  if (!url) return undefined;
  const parsed = parseFileReference(url);
  const path = parsed ? (parsed.ext || parsed.name) : url.split(/[?#]/, 1)[0];
  const ext = (parsed && parsed.ext ? (parsed.ext.includes(".") ? parsed.ext.slice(parsed.ext.lastIndexOf(".") + 1) : parsed.ext) : path.includes(".") ? path.slice(path.lastIndexOf(".") + 1) : "").toLowerCase();
  if (VIDEO_EXTENSIONS.has(ext)) return "video";
  if (IMAGE_EXTENSIONS.has(ext)) return "image";
  if (AUDIO_EXTENSIONS.has(ext)) return "audio";
  return undefined;
}

function kindOf(media: Media): "image" | "sticker" | "video" | "audio" | "file" {
  const type = media.type ?? "";
  const mime = media.mimeType ?? "";
  if (type === "sticker") return "sticker";
  if (type === "image" || mime.startsWith("image/")) return "image";
  if (type === "video" || mime.startsWith("video/")) return "video";
  if (type === "voice" || type === "audio" || mime.startsWith("audio/")) return "audio";
  if (!type || type === "file") return urlExtensionKind(media.url) ?? "file";
  return "file";
}

const kindLabels = { get image() { return messageText.image; }, get sticker() { return messageText.sticker; }, get video() { return messageText.video; }, get audio() { return messageText.audio; }, get file() { return messageText.attachment; } };

/** MediaUnavailable marks a reference that cannot be read, or a load that kept failing. */
function MediaUnavailable({ label, onRetry, className }: { label: string; onRetry?: () => void; className?: string }) {
  return (
    <div className={cn("flex items-center gap-2 rounded-lg border border-dashed px-3 py-2 text-xs text-muted-foreground", className)}>
      <ImageOff className="size-4 shrink-0" aria-hidden />
      <span>{label}</span>
      {onRetry && (
        <button type="button" onClick={onRetry} className="inline-flex items-center gap-1 rounded px-1 text-primary hover:underline focus-visible:ring-2 focus-visible:ring-ring/50 outline-none">
          <RotateCw className="size-3" aria-hidden />
          {messageText.retry}
        </button>
      )}
    </div>
  );
}

export function Lightbox({ src, alt, open, onOpenChange, closeLabel = messageText.close }: { src: string; alt: string; open: boolean; onOpenChange: (open: boolean) => void; closeLabel?: string }) {
  return (
    <DialogPrimitive.Root open={open} onOpenChange={onOpenChange}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-50 bg-black/80 data-[state=open]:animate-in data-[state=open]:fade-in-0" />
        <DialogPrimitive.Content
          aria-describedby={undefined}
          className="fixed inset-0 z-50 flex items-center justify-center p-6 outline-none"
          onClick={() => onOpenChange(false)}
        >
          <DialogPrimitive.Title className="sr-only">{alt}</DialogPrimitive.Title>
          <img src={src} alt={alt} referrerPolicy="no-referrer" className="max-h-full max-w-full rounded-lg object-contain shadow-dialog" onClick={(e) => e.stopPropagation()} />
          <DialogPrimitive.Close
            className="absolute top-4 rounded-full bg-black/50 p-2 text-white/80 outline-none hover:text-white focus-visible:ring-2 focus-visible:ring-white/60"
            style={{ right: "calc(1rem + var(--mygo-titlebar-inset-right, 0px))" }}
            aria-label={closeLabel}
          >
            <X className="size-4" />
          </DialogPrimitive.Close>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}

function MediaImage({ href, name, sticker }: { href: string; name: string; sticker?: boolean }) {
  const { ref, src, status, onLoad, onError, retry } = useMediaRetry(href);
  const [preview, setPreview] = useState(false);
  const compact = useContext(CompactMedia);
  if (status === "offline") return <MediaUnavailable label={messageText.sourceOffline} onRetry={retry} />;
  if (status === "failed") return <MediaUnavailable label={formatMessage(messageText.loadMediaFailed, { name })} onRetry={retry} />;
  const loading = status === "loading";
  const image = (
    <img
      src={src}
      alt={name}
      referrerPolicy="no-referrer"
      onLoad={onLoad}
      onError={onError}
      className={cn(
        "block h-auto w-auto object-contain",
        compact ? "max-h-16 max-w-24 rounded" : sticker ? "max-h-32 max-w-32" : "max-h-60 max-w-60 rounded-lg border bg-muted",
        loading && "absolute inset-0 opacity-0",
      )}
    />
  );
  return (
    <div ref={ref} className={cn("relative", loading && (compact ? "size-16" : sticker ? "size-24" : "h-40 w-52"), loading && "animate-pulse rounded-lg bg-muted")} aria-busy={loading}>
      {sticker ? (
        image
      ) : (
        <button type="button" className={cn("block cursor-zoom-in rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring", loading && "size-full")} aria-label={formatMessage(messageText.viewFullImage, { name })} onClick={() => setPreview(true)} disabled={loading}>
          {image}
        </button>
      )}
      {!sticker && src && <Lightbox src={src} alt={name} open={preview} onOpenChange={setPreview} />}
    </div>
  );
}

/** VideoPlayer loads the video only once the viewer opens it, and starts playing at once. */
function VideoPlayer({ href, poster, name, width, height, open, onOpenChange }: { href: string; poster?: string; name: string; width?: number; height?: number; open: boolean; onOpenChange: (open: boolean) => void }) {
  const [attempt, setAttempt] = useState(0);
  const [failed, setFailed] = useState(false);
  const src = attempt ? `${href}${href.includes("?") ? "&" : "?"}r=${attempt}` : href;
  const validSize = typeof width === "number" && typeof height === "number" && Number.isFinite(width) && Number.isFinite(height) && width > 0 && height > 0;
  const videoStyle = validSize
    ? {
        aspectRatio: `${width} / ${height}`,
        width: `min(calc(100vw - 3rem), calc((100vh - 3rem) * ${width / height}), ${width}px)`,
      }
    : undefined;
  return (
    <DialogPrimitive.Root open={open} onOpenChange={onOpenChange}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-50 bg-black/85 data-[state=open]:animate-in data-[state=open]:fade-in-0" />
        <DialogPrimitive.Content aria-describedby={undefined} className="fixed inset-0 z-50 flex items-center justify-center p-6 outline-none" onClick={() => onOpenChange(false)}>
          <DialogPrimitive.Title className="sr-only">{name}</DialogPrimitive.Title>
          {failed ? (
            <div onClick={(e) => e.stopPropagation()}>
              <MediaUnavailable
                label={formatMessage(messageText.loadMediaFailed, { name })}
                className="border-white/30 bg-black/60 text-white/80"
                onRetry={() => {
                  setFailed(false);
                  setAttempt((n) => n + 1);
                }}
              />
            </div>
          ) : (
            <video
              key={src}
              src={src}
              poster={poster}
              width={validSize ? width : undefined}
              height={validSize ? height : undefined}
              preload="auto"
              controls
              autoPlay
              playsInline
              aria-label={name}
              style={videoStyle}
              onError={() => setFailed(true)}
              onClick={(e) => e.stopPropagation()}
              className="max-h-full max-w-full rounded-lg bg-black shadow-dialog"
            />
          )}
          <DialogPrimitive.Close
            className="absolute top-4 rounded-full bg-black/50 p-2 text-white/80 outline-none hover:text-white focus-visible:ring-2 focus-visible:ring-white/60"
            style={{ right: "calc(1rem + var(--mygo-titlebar-inset-right, 0px))" }}
            aria-label={messageText.close}
          >
            <X className="size-4" />
          </DialogPrimitive.Close>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}

/** VideoCover shows a cover image when the source provides one; the video loads only on play. */
function VideoCover({ href, media }: { href: string; media: Media }) {
  const poster = mediaHref(media.thumbnail);
  const cover = useMediaRetry(poster);
  const [open, setOpen] = useState(false);
  const compact = useContext(CompactMedia);
  const name = media.name || messageText.video;
  const duration = durationText(media.durationMs);
  const size = media.size ? formatBytes(media.size) : undefined;
  const label = formatMessage(messageText.playVideo, { name, details: duration || size ? formatMessage(messageText.mediaDetails, { details: [duration, size].filter(Boolean).join(messageText.separator) }) : "" });
  const ratio = media.width && media.height ? media.width / media.height : undefined;
  const showCover = !!poster && cover.status !== "failed" && cover.status !== "offline";
  return (
    <>
      <button
        type="button"
        ref={cover.ref}
        aria-label={label}
        onClick={() => setOpen(true)}
        style={ratio ? { aspectRatio: ratio } : undefined}
        className={cn(
          "group/video relative block overflow-hidden rounded-lg border bg-muted outline-none focus-visible:ring-2 focus-visible:ring-ring",
          compact ? "h-16 w-24" : ratio ? (ratio >= 1 ? "w-60" : "h-60") : "aspect-video w-60",
          showCover && cover.status === "loading" && "animate-pulse",
        )}
      >
        {showCover && cover.src && (
          <img src={cover.src} alt="" referrerPolicy="no-referrer" onLoad={cover.onLoad} onError={cover.onError} className={cn("absolute inset-0 size-full object-cover", cover.status === "loading" && "opacity-0")} />
        )}
        <span className="absolute inset-0 flex items-center justify-center bg-black/10 transition-colors group-hover/video:bg-black/25">
          <span className={cn("flex items-center justify-center rounded-full bg-black/55 text-white shadow-md ring-1 ring-white/40 backdrop-blur-sm transition-transform group-hover/video:scale-105", compact ? "size-7" : "size-12")}>
            <Play className={cn("fill-current", compact ? "ml-0.5 size-3.5" : "ml-1 size-5")} aria-hidden />
          </span>
        </span>
        {!compact && (duration || size) && (
          <span className="absolute inset-x-0 bottom-0 flex items-end justify-between gap-2 bg-linear-to-t from-black/70 to-transparent px-2 pt-6 pb-1.5 text-[11px] font-medium text-white tabular">
            <span>{duration}</span>
            <span>{size}</span>
          </span>
        )}
      </button>
      {open && <VideoPlayer href={href} poster={cover.status === "loaded" ? cover.src : undefined} name={name} width={media.width} height={media.height} open={open} onOpenChange={setOpen} />}
    </>
  );
}

function MediaAudio({ href, name }: { href: string; name: string }) {
  const { ref, src, status, onLoad, onError, retry } = useMediaRetry(href);
  if (status === "offline") return <MediaUnavailable label={messageText.sourceOffline} onRetry={retry} />;
  if (status === "failed") return <MediaUnavailable label={formatMessage(messageText.loadMediaFailed, { name })} onRetry={retry} />;
  return <audio ref={ref} src={src} controls preload="metadata" aria-label={name} onLoadedMetadata={onLoad} onError={onError} className="h-10 w-64 max-w-full" />;
}

function FileCard({ media, href }: { media: Media; href?: string }) {
  const name = media.name || messageText.attachment;
  const body = (
    <>
      <span className="flex size-9 shrink-0 items-center justify-center rounded-md bg-primary/10 text-primary">
        <FileText className="size-4" aria-hidden />
      </span>
      <span className="grid min-w-0">
        <span className="truncate text-sm font-medium">{name}</span>
        <span className="truncate text-xs text-muted-foreground">{href ? (media.size ? formatBytes(media.size) : media.mimeType || messageText.file) : messageText.attachmentUnavailable}</span>
      </span>
    </>
  );
  const frame = "flex w-72 max-w-full items-center gap-3 rounded-lg border bg-card px-3 py-2.5 shadow-xs";
  return href ? (
    <a href={href} target="_blank" rel="noreferrer noopener" referrerPolicy="no-referrer" className={cn(frame, "transition-colors hover:bg-accent")}>
      {body}
    </a>
  ) : (
    <div className={cn(frame, "border-dashed text-muted-foreground")}>{body}</div>
  );
}

/**
 * MediaView renders one attachment: media:// through the same-origin /files route, stable public
 * HTTP(S) directly without a referrer; unreadable references stay labelled.
 */
export function MediaView({ media }: { media: Media }) {
  const href = mediaHref(media.url);
  const kind = kindOf(media);
  const name = media.name || kindLabels[kind];
  if (kind === "file") return <FileCard media={media} href={href} />;
  if (!href) return <MediaUnavailable label={formatMessage(messageText.mediaUnavailable, { kind: kindLabels[kind] })} />;
  if (kind === "image" || kind === "sticker") return <MediaImage href={href} name={name} sticker={kind === "sticker"} />;
  if (kind === "video") return <VideoCover href={href} media={media} />;
  return <MediaAudio href={href} name={name} />;
}
