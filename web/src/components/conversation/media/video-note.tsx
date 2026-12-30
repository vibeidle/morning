import { Play, Volume2, VolumeX } from "lucide-react";
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import type { Media } from "@/lib/api";
import { claimPlayback, isPlaybackAbortError, releasePlayback } from "@/lib/media-playback";
import { durationText, type MediaHint } from "@/lib/message-payload";
import { cn, mediaHref } from "@/lib/utils";
import { MediaUnavailable, SpoilerVeil } from "./media-fallback";

const RING_RADIUS = 85;
const RING_CIRCUMFERENCE = 2 * Math.PI * RING_RADIUS;

/**
 * VideoNote renders a 176px circular video note with an SVG progress ring, mute toggle,
 * spoiler veil, and global exclusive playback.
 */
export function VideoNote({
  href,
  media,
  hint,
}: {
  href: string;
  media: Media;
  hint?: MediaHint;
}) {
  useLocale();
  const ownerId = useId();
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const lastVideoElRef = useRef<HTMLVideoElement | null>(null);
  const tokenRef = useRef<number | null>(null);
  const pendingRef = useRef(false);
  const [playing, setPlaying] = useState(false);
  const [muted, setMuted] = useState(false);
  const [progress, setProgress] = useState(0);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [revealed, setRevealed] = useState(!hint?.spoiler);

  const poster = mediaHref(media.thumbnail) ?? mediaHref(hint?.preview);
  const src = attempt ? `${href}${href.includes("?") ? "&" : "?"}r=${attempt}` : href;

  const releaseClaim = useCallback(() => {
    if (tokenRef.current !== null) {
      releasePlayback(ownerId, tokenRef.current);
      tokenRef.current = null;
    }
  }, [ownerId]);

  const setVideoNode = useCallback((node: HTMLVideoElement | null) => {
    videoRef.current = node;
    if (node) lastVideoElRef.current = node;
  }, []);

  useEffect(() => {
    return () => {
      pendingRef.current = false;
      (videoRef.current ?? lastVideoElRef.current)?.pause();
      releaseClaim();
    };
  }, [releaseClaim]);

  const togglePlay = async () => {
    if (!revealed) return;
    const video = videoRef.current;
    if (!video) return;
    if (playing) {
      pendingRef.current = false;
      video.pause();
      releaseClaim();
      setPlaying(false);
      return;
    }
    const token = claimPlayback(ownerId, () => {
      pendingRef.current = false;
      (videoRef.current ?? lastVideoElRef.current)?.pause();
      setPlaying(false);
    });
    tokenRef.current = token;
    pendingRef.current = true;
    try {
      await video.play();
      if (!pendingRef.current) {
        video.pause();
        releaseClaim();
        setPlaying(false);
        return;
      }
      pendingRef.current = false;
      setPlaying(true);
    } catch (err) {
      pendingRef.current = false;
      releaseClaim();
      if (isPlaybackAbortError(err)) {
        setPlaying(false);
      } else {
        setFailed(true);
      }
    }
  };

  if (failed) {
    return (
      <MediaUnavailable
        label={formatMessage(messageText.loadMediaFailed, { name: media.name || messageText.video })}
        onRetry={() => {
          setFailed(false);
          setAttempt((n) => n + 1);
        }}
      />
    );
  }

  const dashOffset = RING_CIRCUMFERENCE * (1 - Math.min(1, Math.max(0, progress)));
  const duration = durationText(media.durationMs);

  return (
    <div className="relative inline-flex items-end gap-2">
      <div className="relative size-[176px] shrink-0 overflow-hidden rounded-full border bg-muted">
        <video
          ref={setVideoNode}
          key={src}
          src={src}
          poster={poster}
          muted={muted}
          playsInline
          preload="metadata"
          onClick={() => void togglePlay()}
          onTimeUpdate={(e) => {
            const v = e.currentTarget;
            if (Number.isFinite(v.duration) && v.duration > 0) {
              setProgress(v.currentTime / v.duration);
            }
          }}
          onEnded={() => {
            setPlaying(false);
            setProgress(0);
            releaseClaim();
          }}
          onPause={() => {
            if (!pendingRef.current) {
              setPlaying(false);
              releaseClaim();
            }
          }}
          onError={() => {
            pendingRef.current = false;
            releaseClaim();
            setFailed(true);
          }}
          className={cn("size-full cursor-pointer object-cover", !revealed && "blur-xl")}
        />

        <svg
          viewBox="0 0 176 176"
          aria-hidden
          className="pointer-events-none absolute inset-0 size-full -rotate-90"
        >
          <circle
            cx="88"
            cy="88"
            r={RING_RADIUS}
            fill="none"
            strokeWidth="3"
            strokeDasharray={RING_CIRCUMFERENCE}
            strokeDashoffset={dashOffset}
            className="stroke-primary transition-[stroke-dashoffset] duration-100"
          />
        </svg>

        {!playing && revealed && (
          <button
            type="button"
            onClick={() => void togglePlay()}
            aria-label={conversationText.videoNotePlay}
            className="absolute inset-0 flex items-center justify-center bg-media-overlay/40 text-media-overlay-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <span className="inline-flex size-11 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground">
              <Play className="ml-0.5 size-5 fill-current" aria-hidden />
            </span>
          </button>
        )}

        <SpoilerVeil revealed={revealed} onReveal={() => setRevealed(true)} roundedClass="rounded-full" />

        {playing && (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              setMuted((m) => !m);
            }}
            aria-label={muted ? conversationText.videoNoteUnmute : conversationText.videoNoteMute}
            className="absolute right-3 bottom-3 inline-flex size-7 items-center justify-center rounded-pill bg-media-overlay text-media-overlay-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            {muted ? <VolumeX className="size-3.5" aria-hidden /> : <Volume2 className="size-3.5" aria-hidden />}
          </button>
        )}
      </div>

      {duration && (
        <span className="rounded-pill bg-muted px-2 py-0.5 text-[11px] font-medium text-muted-foreground tabular">
          {duration}
        </span>
      )}
    </div>
  );
}
