import { Download, FileText } from "lucide-react";
import { useState } from "react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import type { Media } from "@/lib/api";
import { cn, formatBytes } from "@/lib/utils";
import { useConversationLightbox } from "../lightbox-context";
import { MediaLightbox } from "./media-lightbox";

const IMAGE_DOC_EXTENSIONS = new Set(["png", "jpg", "jpeg", "webp", "gif", "heic", "avif", "bmp"]);

function fileExtensionOf(media: Media): string {
  const name = media.name ?? "";
  const dot = name.lastIndexOf(".");
  if (dot > 0 && dot < name.length - 1) {
    return name.slice(dot + 1).toUpperCase().slice(0, 5);
  }
  const mime = media.mimeType ?? "";
  if (mime.includes("/")) {
    return mime.split("/")[1].split("+")[0].toUpperCase().slice(0, 5);
  }
  return "";
}

function isImageDocument(media: Media): boolean {
  if (media.mimeType?.startsWith("image/")) return true;
  const ext = fileExtensionOf(media).toLowerCase();
  return IMAGE_DOC_EXTENSIONS.has(ext);
}

/**
 * FileCard displays a downloadable document attachment with extension badge or a 48px
 * image preview when the document is an uncompressed image file.
 */
export function FileCard({
  media,
  href,
  messageID,
  messageTime,
}: {
  media: Media;
  href?: string;
  messageID?: string;
  messageTime?: string;
}) {
  useLocale();
  const lightbox = useConversationLightbox();
  const [localPreview, setLocalPreview] = useState(false);
  const name = media.name || messageText.attachment;
  const ext = fileExtensionOf(media);
  const imageDoc = Boolean(href && isImageDocument(media));
  const detail = href
    ? [media.size ? formatBytes(media.size) : undefined, media.mimeType || undefined]
        .filter(Boolean)
        .join(" · ") || messageText.file
    : messageText.attachmentUnavailable;

  const openImagePreview = () => {
    if (!href) return;
    if (lightbox) {
      lightbox.openLightbox(
        [{ kind: "image", src: href, alt: name, name, messageID, messageTime }],
        0,
      );
    } else {
      setLocalPreview(true);
    }
  };

  if (!href) {
    return (
      <div className="flex w-[280px] max-w-full items-center gap-3 rounded-card border border-dashed bg-muted/40 px-3 py-2.5 text-muted-foreground">
        <span className="flex size-10 shrink-0 items-center justify-center rounded-control bg-muted text-muted-foreground">
          <FileText className="size-4" aria-hidden />
        </span>
        <span className="grid min-w-0 flex-1">
          <span className="truncate text-sm font-medium">{name}</span>
          <span className="truncate text-xs">{detail}</span>
        </span>
      </div>
    );
  }

  if (!imageDoc) {
    return (
      <a
        href={href}
        target="_blank"
        rel="noreferrer noopener"
        referrerPolicy="no-referrer"
        className="flex w-[340px] max-w-full items-center gap-3 rounded-card border bg-card px-3 py-2.5 transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
      >
        <span className="flex size-10 shrink-0 flex-col items-center justify-center rounded-control bg-muted text-[10px] font-semibold tracking-tight text-foreground">
          {ext ? <span>{ext}</span> : <FileText className="size-4 text-muted-foreground" aria-hidden />}
        </span>
        <span className="grid min-w-0 flex-1 gap-0.5">
          <span className="truncate text-sm font-medium text-foreground">{name}</span>
          <span className="truncate text-xs text-muted-foreground tabular">{detail}</span>
        </span>
        <Download className="size-4 shrink-0 text-muted-foreground" aria-hidden />
      </a>
    );
  }

  return (
    <div className="flex w-[340px] max-w-full items-center gap-3 rounded-card border bg-card px-3 py-2.5 transition-colors hover:bg-hover">
      <button
        type="button"
        onClick={openImagePreview}
        aria-label={formatMessage(conversationText.previewImage, { name })}
        className="relative size-12 shrink-0 overflow-hidden rounded-control border bg-muted outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        <img src={href} alt={name} referrerPolicy="no-referrer" className="size-full object-cover" />
      </button>

      <div className="grid min-w-0 flex-1 gap-0.5">
        <button
          type="button"
          onClick={openImagePreview}
          className="truncate text-left text-sm font-medium text-foreground hover:underline outline-none"
        >
          {name}
        </button>
        <span className="truncate text-xs text-muted-foreground tabular">{detail}</span>
      </div>

      <a
        href={href}
        download={media.name || undefined}
        target="_blank"
        rel="noreferrer noopener"
        referrerPolicy="no-referrer"
        aria-label={formatMessage(conversationText.downloadFile, { name })}
        title={formatMessage(conversationText.downloadFile, { name })}
        className={cn(
          "inline-flex size-8 shrink-0 items-center justify-center rounded-control text-muted-foreground transition-colors hover:bg-active hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring outline-none",
        )}
      >
        <Download className="size-4" aria-hidden />
      </a>

      {!lightbox && (
        <MediaLightbox src={href} alt={name} open={localPreview} onOpenChange={setLocalPreview} />
      )}
    </div>
  );
}
