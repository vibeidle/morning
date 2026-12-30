import { Download, Eye, ImageOff, RotateCw } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import { formatMessage } from "@/locales/format-message";
import { messageText } from "@/locales/message";
import { cn } from "@/lib/utils";

/** MediaUnavailable marks an unreadable attachment reference or a load that exhausted retries. */
export function MediaUnavailable({
  label,
  onRetry,
  href,
  downloadName,
  className,
}: {
  label: string;
  onRetry?: () => void;
  href?: string;
  downloadName?: string;
  className?: string;
}) {
  useLocale();
  return (
    <div
      className={cn(
        "flex max-w-md justify-self-start items-center gap-2 rounded-card border border-dashed border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground",
        className,
      )}
    >
      <ImageOff className="size-4 shrink-0" aria-hidden />
      <span className="min-w-0 wrap-anywhere">{label}</span>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          className="inline-flex shrink-0 items-center gap-1 rounded-chip px-1.5 py-0.5 text-foreground hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <RotateCw className="size-3" aria-hidden />
          {messageText.retry}
        </button>
      )}
      {href && (
        <a
          href={href}
          download={downloadName || undefined}
          target="_blank"
          rel="noreferrer noopener"
          referrerPolicy="no-referrer"
          aria-label={formatMessage(conversationText.downloadFile, { name: downloadName || messageText.attachment })}
          title={conversationText.lightboxDownload}
          className="inline-flex shrink-0 items-center gap-1 rounded-chip px-1.5 py-0.5 text-foreground hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring outline-none"
        >
          <Download className="size-3" aria-hidden />
          <span>{conversationText.lightboxDownload}</span>
        </a>
      )}
    </div>
  );
}

/** SpoilerVeil hides sensitive or spoiler-marked media until explicitly clicked by the viewer. */
export function SpoilerVeil({
  revealed,
  onReveal,
  roundedClass = "rounded-card",
}: {
  revealed: boolean;
  onReveal: () => void;
  roundedClass?: string;
}) {
  useLocale();
  if (revealed) return null;
  return (
    <button
      type="button"
      onClick={(e) => {
        e.stopPropagation();
        onReveal();
      }}
      aria-label={conversationText.spoilerReveal}
      className={cn(
        "conv-spoiler-veil absolute inset-0 z-10 flex items-center justify-center bg-media-overlay text-media-overlay-foreground backdrop-blur-md transition-opacity outline-none focus-visible:ring-2 focus-visible:ring-ring",
        roundedClass,
      )}
    >
      <span className="inline-flex items-center gap-1.5 rounded-pill bg-media-overlay px-3 py-1 text-xs font-medium text-media-overlay-foreground">
        <Eye className="size-3.5 shrink-0" aria-hidden />
        <span>{conversationText.spoilerHidden}</span>
      </span>
    </button>
  );
}
