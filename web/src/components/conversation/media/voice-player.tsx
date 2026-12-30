import { ChevronDown, ChevronUp, Loader2, Pause, Play, RotateCw } from "lucide-react";
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import type { Media } from "@/lib/api";
import { claimPlayback, isPlaybackAbortError, releasePlayback } from "@/lib/media-playback";
import { useMediaRetry } from "@/lib/media-retry";
import { durationText, type MediaHint, type Payload } from "@/lib/message-payload";
import { cn } from "@/lib/utils";
import { MediaUnavailable } from "./media-fallback";

type PlayStatus = "idle" | "loading" | "playing" | "paused" | "error";

const MIN_WAVEFORM_BARS = 24;
const TARGET_WAVEFORM_BARS = 28;

function normalizeWaveformBars(raw: readonly number[]): number[] {
  if (raw.length >= MIN_WAVEFORM_BARS || raw.length === 0) return [...raw];
  if (raw.length === 1) return Array.from({ length: TARGET_WAVEFORM_BARS }, () => raw[0]);
  return Array.from({ length: TARGET_WAVEFORM_BARS }, (_, i) => {
    const pos = (i * (raw.length - 1)) / (TARGET_WAVEFORM_BARS - 1);
    const lo = Math.floor(pos);
    const hi = Math.min(raw.length - 1, lo + 1);
    const t = pos - lo;
    return Math.round(raw[lo] * (1 - t) + raw[hi] * t);
  });
}

/**
 * VoicePlayer renders an IM voice message with real optional waveform bars (or a clean progress
 * track when no waveform is supplied), global exclusive playback, and optional transcript.
 */
export function VoicePlayer({
  href,
  media,
  hint,
  transcript,
  transcriptState,
}: {
  href: string;
  media: Media;
  hint?: MediaHint;
  transcript?: string;
  transcriptState?: Payload["transcriptState"];
}) {
  useLocale();
  const ownerId = useId();
  const audioRef = useRef<HTMLAudioElement | null>(null);
  const lastAudioElRef = useRef<HTMLAudioElement | null>(null);
  const tokenRef = useRef<number | null>(null);
  const pendingPlayRef = useRef(false);
  const { ref, src, status: loadStatus, onLoad, onError, retry } = useMediaRetry(href);

  const [playStatus, setPlayStatus] = useState<PlayStatus>("idle");
  const [currentTime, setCurrentTime] = useState(0);
  const [durationSec, setDurationSec] = useState<number>(
    media.durationMs && media.durationMs > 0 ? media.durationMs / 1000 : 0,
  );
  const [transcriptOpen, setTranscriptOpen] = useState(true);

  const releaseClaim = useCallback(() => {
    if (tokenRef.current !== null) {
      releasePlayback(ownerId, tokenRef.current);
      tokenRef.current = null;
    }
  }, [ownerId]);

  const setAudioNode = useCallback((node: HTMLAudioElement | null) => {
    audioRef.current = node;
    if (node) lastAudioElRef.current = node;
  }, []);

  const stopPlayback = useCallback(() => {
    pendingPlayRef.current = false;
    (audioRef.current ?? lastAudioElRef.current)?.pause();
    setPlayStatus((prev) => (prev === "playing" || prev === "loading" ? "paused" : prev));
  }, []);

  useEffect(() => {
    return () => {
      pendingPlayRef.current = false;
      (audioRef.current ?? lastAudioElRef.current)?.pause();
      releaseClaim();
    };
  }, [releaseClaim]);

  const togglePlay = async () => {
    const audio = audioRef.current;
    if (!audio || !src) return;
    if (playStatus === "playing" || playStatus === "loading") {
      pendingPlayRef.current = false;
      audio.pause();
      releaseClaim();
      setPlayStatus("paused");
      return;
    }
    const token = claimPlayback(ownerId, () => {
      stopPlayback();
    });
    tokenRef.current = token;
    pendingPlayRef.current = true;
    setPlayStatus("loading");
    try {
      await audio.play();
      if (!pendingPlayRef.current) {
        audio.pause();
        releaseClaim();
        setPlayStatus("paused");
        return;
      }
      pendingPlayRef.current = false;
      setPlayStatus("playing");
    } catch (err) {
      pendingPlayRef.current = false;
      releaseClaim();
      if (isPlaybackAbortError(err)) {
        setPlayStatus("paused");
      } else {
        setPlayStatus("error");
      }
    }
  };

  const handleSeek = (ratio: number) => {
    const audio = audioRef.current;
    const clamped = Math.min(1, Math.max(0, ratio));
    const targetSec = durationSec > 0 ? durationSec * clamped : 0;
    if (audio && Number.isFinite(audio.duration) && audio.duration > 0) {
      audio.currentTime = audio.duration * clamped;
    }
    setCurrentTime(targetSec);
  };

  if (loadStatus === "offline") {
    return <MediaUnavailable label={messageText.sourceOffline} onRetry={retry} />;
  }
  if (loadStatus === "failed") {
    return (
      <MediaUnavailable
        label={formatMessage(messageText.loadMediaFailed, { name: media.name || messageText.audio })}
        onRetry={retry}
      />
    );
  }

  const waveform = hint?.waveform && hint.waveform.length > 0 ? normalizeWaveformBars(hint.waveform) : undefined;
  const progress = durationSec > 0 ? Math.min(1, Math.max(0, currentTime / durationSec)) : 0;
  const timeDisplay =
    playStatus === "playing" || currentTime > 0
      ? `${durationText(currentTime * 1000) || "0:00"} / ${durationText(durationSec * 1000) || "0:00"}`
      : durationText(durationSec * 1000) || "0:00";

  return (
    <div ref={ref} className="grid max-w-[380px] gap-1.5">
      <audio
        ref={setAudioNode}
        src={src}
        preload="metadata"
        onLoadedMetadata={(e) => {
          onLoad();
          const d = e.currentTarget.duration;
          if (Number.isFinite(d) && d > 0) setDurationSec(d);
        }}
        onTimeUpdate={(e) => {
          setCurrentTime(e.currentTarget.currentTime);
        }}
        onEnded={() => {
          setCurrentTime(0);
          setPlayStatus("idle");
          releaseClaim();
        }}
        onPause={() => {
          if (!pendingPlayRef.current) {
            setPlayStatus((prev) => (prev === "playing" ? "paused" : prev));
            releaseClaim();
          }
        }}
        onError={() => {
          pendingPlayRef.current = false;
          releaseClaim();
          setPlayStatus("error");
          onError();
        }}
        className="hidden"
      />

      <div className="flex min-w-[240px] w-[380px] max-w-full items-center gap-2.5 rounded-card border bg-card px-3 py-2">
        <button
          type="button"
          onClick={() => void togglePlay()}
          disabled={!src}
          aria-label={playStatus === "playing" ? conversationText.voicePause : conversationText.voicePlay}
          className="inline-flex size-8 shrink-0 items-center justify-center rounded-pill bg-primary text-primary-foreground transition-opacity hover:opacity-90 disabled:opacity-50 focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          {playStatus === "loading" ? (
            <Loader2 className="size-4 animate-spin" aria-hidden />
          ) : playStatus === "playing" ? (
            <Pause className="size-3.5 fill-current" aria-hidden />
          ) : (
            <Play className="ml-0.5 size-3.5 fill-current" aria-hidden />
          )}
        </button>

        <div className="grid min-w-0 flex-1 gap-1">
          {waveform ? (
            <div
              role="slider"
              tabIndex={0}
              aria-label={conversationText.voiceSeek}
              aria-valuemin={0}
              aria-valuemax={Math.round(durationSec)}
              aria-valuenow={Math.round(currentTime)}
              onClick={(e) => {
                const rect = e.currentTarget.getBoundingClientRect();
                if (rect.width > 0) handleSeek((e.clientX - rect.left) / rect.width);
              }}
              onKeyDown={(e) => {
                if (e.key === "ArrowRight") {
                  e.preventDefault();
                  handleSeek(progress + 0.1);
                } else if (e.key === "ArrowLeft") {
                  e.preventDefault();
                  handleSeek(progress - 0.1);
                }
              }}
              className="flex h-6 cursor-pointer items-center gap-[2px] outline-none focus-visible:ring-2 focus-visible:ring-ring rounded-chip"
            >
              {waveform.map((val, idx) => {
                const ratio = waveform.length > 1 ? idx / (waveform.length - 1) : 0;
                const filled = ratio <= progress && (playStatus === "playing" || currentTime > 0);
                const heightPct = Math.max(18, Math.min(100, val));
                return (
                  <span
                    key={idx}
                    style={{ height: `${heightPct}%` }}
                    className={cn(
                      "min-w-[2px] max-w-[3.5px] flex-1 rounded-pill transition-colors",
                      filled ? "bg-foreground" : "bg-border",
                    )}
                  />
                );
              })}
            </div>
          ) : (
            <div
              role="slider"
              tabIndex={0}
              aria-label={conversationText.voiceSeek}
              aria-valuemin={0}
              aria-valuemax={Math.round(durationSec)}
              aria-valuenow={Math.round(currentTime)}
              onClick={(e) => {
                const rect = e.currentTarget.getBoundingClientRect();
                if (rect.width > 0) handleSeek((e.clientX - rect.left) / rect.width);
              }}
              onKeyDown={(e) => {
                if (e.key === "ArrowRight") {
                  e.preventDefault();
                  handleSeek(progress + 0.1);
                } else if (e.key === "ArrowLeft") {
                  e.preventDefault();
                  handleSeek(progress - 0.1);
                }
              }}
              className="flex h-5 cursor-pointer items-center outline-none focus-visible:ring-2 focus-visible:ring-ring rounded-chip"
            >
              <span className="relative h-1.5 w-full overflow-hidden rounded-pill bg-muted">
                <span
                  style={{ width: `${Math.round(progress * 100)}%` }}
                  className="absolute inset-y-0 left-0 rounded-pill bg-foreground transition-[width] duration-75"
                />
              </span>
            </div>
          )}

          <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
            <span className="tabular">{timeDisplay}</span>
            {playStatus === "error" && (
              <button
                type="button"
                onClick={() => {
                  setPlayStatus("idle");
                  retry();
                }}
                className="inline-flex items-center gap-1 text-destructive hover:underline outline-none"
              >
                <RotateCw className="size-3" aria-hidden />
                {messageText.retry}
              </button>
            )}
            {transcript && (
              <button
                type="button"
                onClick={() => setTranscriptOpen((prev) => !prev)}
                className="inline-flex items-center gap-0.5 text-muted-foreground hover:text-foreground outline-none"
              >
                <span>{transcriptOpen ? conversationText.voiceHideTranscript : conversationText.voiceShowTranscript}</span>
                {transcriptOpen ? <ChevronUp className="size-3" aria-hidden /> : <ChevronDown className="size-3" aria-hidden />}
              </button>
            )}
          </div>
        </div>
      </div>

      {transcript && transcriptOpen && (
        <p className="max-w-[380px] rounded-card border border-border-subtle bg-muted/40 px-2.5 py-1.5 text-xs leading-relaxed text-muted-foreground whitespace-pre-wrap wrap-anywhere">
          {transcript}
        </p>
      )}
      {!transcript && transcriptState === "pending" && (
        <p className="flex items-center gap-1.5 px-1 text-xs text-muted-foreground">
          <Loader2 className="size-3 animate-spin" aria-hidden />
          <span>{conversationText.voiceTranscriptPending}</span>
        </p>
      )}
      {!transcript && transcriptState === "failed" && (
        <p className="px-1 text-xs text-muted-foreground">{conversationText.voiceTranscriptFailed}</p>
      )}
    </div>
  );
}
