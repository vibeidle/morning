import type { Media } from "./api";
import { parseFileReference } from "./file-reference";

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
