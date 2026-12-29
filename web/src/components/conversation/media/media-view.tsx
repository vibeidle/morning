import { createContext, useContext } from "react";
import { useLocale } from "@/locales/runtime";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import type { Media } from "@/lib/api";
import { parseFileReference } from "@/lib/file-reference";
import { useMediaRetry } from "@/lib/media-retry";
import type { MediaHint, Payload } from "@/lib/message-payload";
import { cn, mediaHref } from "@/lib/utils";
import { AlbumGrid } from "./album-grid";
import { FileCard } from "./file-card";
import { MediaUnavailable } from "./media-fallback";
import { VideoNote } from "./video-note";
import { VoicePlayer } from "./voice-player";

/** CompactMedia shrinks previews nested in another record, such as a quoted message. */
export const CompactMedia = createContext(false);

/** MessageMedia is the media index of the message being rendered, for references in its text. */
export const MessageMedia = createContext<Media[]>([]);

const VIDEO_EXTENSIONS = new Set(["mp4", "webm", "mov", "m4v"]);
const IMAGE_EXTENSIONS = new Set(["jpg", "jpeg", "png", "gif", "webp", "avif", "bmp", "svg"]);
const AUDIO_EXTENSIONS = new Set(["mp3", "wav", "ogg", "m4a", "aac", "flac", "opus"]);

function urlExtensionKind(url?: string): "image" | "video" | "audio" | undefined {
  if (!url) return undefined;
  const parsed = parseFileReference(url);
  const path = parsed ? parsed.ext || parsed.name : url.split(/[?#]/, 1)[0];
  const ext = (
    parsed && parsed.ext
      ? parsed.ext.includes(".")
        ? parsed.ext.slice(parsed.ext.lastIndexOf(".") + 1)
        : parsed.ext
      : path.includes(".")
        ? path.slice(path.lastIndexOf(".") + 1)
        : ""
  ).toLowerCase();
  if (VIDEO_EXTENSIONS.has(ext)) return "video";
  if (IMAGE_EXTENSIONS.has(ext)) return "image";
  if (AUDIO_EXTENSIONS.has(ext)) return "audio";
  return undefined;
}

/** Classify a media attachment into image, sticker, video, audio, or file. */
export function kindOfMedia(media: Media): "image" | "sticker" | "video" | "audio" | "file" {
  const type = media.type ?? "";
  const mime = media.mimeType ?? "";
  if (type === "sticker") return "sticker";
  if (type === "image" || mime.startsWith("image/")) return "image";
  if (type === "video" || mime.startsWith("video/")) return "video";
  if (type === "voice" || type === "audio" || mime.startsWith("audio/")) return "audio";
  if (!type || type === "file") return urlExtensionKind(media.url) ?? "file";
  return "file";
}

const kindLabels = {
  get image() {
    return messageText.image;
  },
  get sticker() {
    return messageText.sticker;
  },
  get video() {
    return messageText.video;
  },
  get audio() {
    return messageText.audio;
  },
  get file() {
    return messageText.attachment;
  },
};

function StickerImage({ href, name, compact }: { href: string; name: string; compact: boolean }) {
  const { ref, src, status, onLoad, onError, retry } = useMediaRetry(href);
  if (status === "offline") return <MediaUnavailable label={messageText.sourceOffline} onRetry={retry} />;
  if (status === "failed") {
    return <MediaUnavailable label={formatMessage(messageText.loadMediaFailed, { name })} onRetry={retry} />;
  }
  const loading = status === "loading";
  return (
    <div
      ref={ref}
      className={cn(
        "relative inline-block",
        loading && (compact ? "size-14" : "size-28"),
        loading && "animate-pulse rounded-card bg-muted",
      )}
      aria-busy={loading}
    >
      <img
        src={src}
        alt={name}
        referrerPolicy="no-referrer"
        onLoad={onLoad}
        onError={onError}
        className={cn(
          "block h-auto w-auto object-contain",
          compact ? "max-h-16 max-w-16" : "max-h-[148px] max-w-[148px]",
          loading && "absolute inset-0 opacity-0",
        )}
      />
    </div>
  );
}

/**
 * MediaView renders one attachment using the standardized conversation media suite.
 * Used both inside Conversation messages and by sibling consumers (Markdown, AssistantTurn).
 */
export function MediaView({
  media,
  hint,
  transcript,
  transcriptState,
  messageID,
  messageTime,
  onJumpToMessage,
}: {
  media: Media;
  hint?: MediaHint;
  transcript?: string;
  transcriptState?: Payload["transcriptState"];
  messageID?: string;
  messageTime?: string;
  onJumpToMessage?: (messageID: string, time?: string) => void;
}) {
  useLocale();
  const compact = useContext(CompactMedia);
  const href = mediaHref(media.url);
  const kind = kindOfMedia(media);
  const name = media.name || kindLabels[kind];

  if (kind === "file") {
    return <FileCard media={media} href={href} messageID={messageID} messageTime={messageTime} />;
  }
  if (!href) {
    return <MediaUnavailable label={formatMessage(messageText.mediaUnavailable, { kind: kindLabels[kind] })} />;
  }
  if (kind === "sticker") {
    return <StickerImage href={href} name={name} compact={compact} />;
  }
  if (kind === "video" && hint?.presentation === "note" && !compact) {
    return <VideoNote href={href} media={media} hint={hint} />;
  }
  if (kind === "image" || kind === "video") {
    return (
      <AlbumGrid
        items={[{ messageID: messageID ?? "", media, hint }]}
        compact={compact}
        messageTime={messageTime}
        onJumpToMessage={onJumpToMessage}
      />
    );
  }
  return (
    <VoicePlayer
      href={href}
      media={media}
      hint={hint}
      transcript={transcript}
      transcriptState={transcriptState}
    />
  );
}
