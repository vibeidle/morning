import { useEffect, useRef, useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { ChevronLeft, ChevronRight, Copy, Download, ExternalLink, File, FileArchive, FileCode2, FileSpreadsheet, FileText, Film, Image as ImageIcon, Music, Trash2, Unlink, X } from "lucide-react";
import { toast } from "sonner";
import { StatusBadge, TechInfo } from "@/components/common";
import { MediaLightbox } from "@/components/conversation/media/media-lightbox";
import { BacklinksSection } from "@/components/library/backlinks-section";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/dialog";
import { KeyValue, Spinner } from "@/components/ui/display";
import type { Channel, FileItem, Schemas } from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import { copyTextToClipboard } from "@/lib/clipboard";
import { shareableFileURL } from "@/lib/library";
import { cn, formatBytes, formatDateTime } from "@/lib/utils";
import { filesText } from "@/locales/files";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";

const TEXT_PREVIEW_LIMIT = 1024 * 1024;
type Storage = Schemas["http.StorageResp"];

export type FilePreviewKind = "image" | "svg" | "video" | "audio" | "pdf" | "markdown" | "html" | "text" | "other";

function normalizedMime(mimeType?: string): string {
  return (mimeType ?? "").split(";", 1)[0].trim().toLowerCase();
}

function normalizedExt(file: Pick<FileItem, "name" | "ext">): string {
  const raw = file.ext || (file.name && file.name.includes(".") ? file.name.slice(file.name.lastIndexOf(".")) : "");
  return raw.replace(/^\./, "").trim().toLowerCase();
}

/** classifyFilePreview maps MIME type and extension to a safe rendering mode without executing untrusted HTML or SVG scripts. */
export function classifyFilePreview(file: Pick<FileItem, "mimeType" | "name" | "ext">): FilePreviewKind {
  const mime = normalizedMime(file.mimeType);
  const ext = normalizedExt(file);
  if (mime === "text/html" || mime === "application/xhtml+xml" || ext === "html" || ext === "htm" || ext === "xhtml") return "html";
  if (mime === "image/svg+xml" || ext === "svg") return "svg";
  if (mime.startsWith("image/") || ["png", "jpg", "jpeg", "gif", "webp", "avif", "bmp"].includes(ext)) return "image";
  if (mime.startsWith("video/") || ["mp4", "webm", "mov", "m4v"].includes(ext)) return "video";
  if (mime.startsWith("audio/") || ["mp3", "wav", "ogg", "m4a", "aac", "flac", "opus"].includes(ext)) return "audio";
  if (mime === "application/pdf" || ext === "pdf") return "pdf";
  if (mime === "text/markdown" || ext === "md" || ext === "markdown") return "markdown";
  if (
    mime.startsWith("text/") ||
    /^(application\/(json|javascript|typescript|xml|yaml|x-yaml|toml|x-sh|x-python-code))$/.test(mime) ||
    ["txt", "json", "csv", "tsv", "xml", "yaml", "yml", "toml", "log", "js", "ts", "tsx", "jsx", "go", "py", "sh", "css", "sql", "ini", "conf"].includes(ext)
  ) {
    return "text";
  }
  return "other";
}

/** fileTypeShortLabel returns a concise human-readable format tag for table and grid cells. */
export function fileTypeShortLabel(file: Pick<FileItem, "mimeType" | "name" | "ext">): string {
  const ext = normalizedExt(file);
  if (ext) return ext.toUpperCase();
  const mime = normalizedMime(file.mimeType);
  const subtype = mime.split("/")[1];
  return subtype ? subtype.replace(/^x-/, "").toUpperCase() : filesText.kindOther;
}

/** FileTypeIcon renders a crisp linear vector icon matching the file format. */
export function FileTypeIcon({ file, className }: { file: Pick<FileItem, "mimeType" | "name" | "ext">; className?: string }) {
  const kind = classifyFilePreview(file);
  const ext = normalizedExt(file);
  const cls = cn("size-4 shrink-0 text-muted-foreground", className);
  if (kind === "image" || kind === "svg") return <ImageIcon className={cls} aria-hidden />;
  if (kind === "video") return <Film className={cls} aria-hidden />;
  if (kind === "audio") return <Music className={cls} aria-hidden />;
  if (ext === "csv" || ext === "tsv" || ext === "xls" || ext === "xlsx") return <FileSpreadsheet className={cls} aria-hidden />;
  if (["zip", "tar", "gz", "tgz", "7z", "rar"].includes(ext)) return <FileArchive className={cls} aria-hidden />;
  if (kind === "html" || ["json", "js", "ts", "tsx", "jsx", "go", "py", "sh", "xml", "yaml", "yml", "toml", "css", "sql"].includes(ext)) {
    return <FileCode2 className={cls} aria-hidden />;
  }
  if (kind === "pdf" || kind === "markdown" || kind === "text") return <FileText className={cls} aria-hidden />;
  return <File className={cls} aria-hidden />;
}

/** fileOriginLabel resolves the human-readable provenance of a file from originKind/originChannelID without misclassifying unknown legacy rows as local uploads. */
export function fileOriginLabel(
  file: { originKind?: FileItem["originKind"] | ""; originChannelID?: string; channelID?: string },
  channels: Channel[] | undefined,
): string {
  if (file.originKind === "channel") {
    const channelID = file.originChannelID || file.channelID;
    const found = channelID ? channels?.find((c) => c.id === channelID) : undefined;
    return channelID ? channelLabel(found, channelID) : filesText.sourceChannel;
  }
  if (file.originKind === "local") {
    return filesText.sourceLocal;
  }
  if (file.channelID) {
    const found = channels?.find((c) => c.id === file.channelID);
    return channelLabel(found, file.channelID);
  }
  return filesText.sourceUnknown;
}

/** storageDisplayName maps a storageID to a human-readable pool name, never exposing raw sto_ IDs. */
export function storageDisplayName(storageID: string | undefined, storages: Storage[] | undefined): string {
  if (!storageID) return "";
  const match = storages?.find((item) => item.id === storageID);
  if (match?.name?.trim()) return match.name.trim();
  if (match?.type) {
    if (match.type === "local") return filesText.storageLocal;
    return match.type.toUpperCase();
  }
  if (/^sto_/i.test(storageID)) return filesText.defaultStorage;
  if (storageID === "local") return filesText.storageLocal;
  return storageID;
}

function csvSample(text: string): string {
  let quoted = false;
  let rows = 0;
  for (let i = 0; i < text.length; i++) {
    if (text[i] === '"') quoted = !quoted;
    if (text[i] === "\n" && !quoted && ++rows === 200) return text.slice(0, text[i - 1] === "\r" ? i - 1 : i);
  }
  return text;
}

class PreviewTooLargeError extends Error {}

async function readBoundedText(response: Response): Promise<string> {
  const reader = response.body?.getReader();
  if (!reader) return response.text();
  const decoder = new TextDecoder();
  let size = 0;
  let text = "";
  try {
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) return text + decoder.decode();
      size += chunk.value.byteLength;
      if (size > TEXT_PREVIEW_LIMIT) throw new PreviewTooLargeError();
      text += decoder.decode(chunk.value, { stream: true });
    }
  } finally {
    await reader.cancel();
    reader.releaseLock();
  }
}

type PreviewState =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ready"; text?: string }
  | { status: "too_large" }
  | { status: "unavailable" };

export function FilePreviewDrawer({
  file: propFile,
  items,
  activeIndex,
  onSelectIndex,
  storages,
  channels,
  onClose,
  onDelete,
  onRemoveFromCell,
  onStep,
  overlay = false,
}: {
  file: FileItem;
  items?: FileItem[];
  activeIndex?: number;
  onSelectIndex?: (index: number) => void;
  storages?: Storage[];
  channels?: Channel[];
  onClose: () => void;
  onDelete?: (id: string) => Promise<void>;
  onRemoveFromCell?: () => void;
  onStep?: (direction: "previous" | "next") => void;
  overlay?: boolean;
}) {
  const hasGallery = Boolean(items && items.length > 1 && onSelectIndex);
  const currentIndex = hasGallery
    ? Math.max(0, Math.min(items!.length - 1, activeIndex ?? 0))
    : 0;
  const file = items && items.length > 0 ? (items[currentIndex] ?? propFile) : propFile;
  const panelRef = useRef<HTMLElement>(null);
  const [lightboxOpen, setLightboxOpen] = useState(false);
  const [showSource, setShowSource] = useState(false);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [preview, setPreview] = useState<PreviewState>({ status: "idle" });
  const [imageDimensions, setImageDimensions] = useState<{ width: number; height: number }>();

  const fileID = file.id ?? "";
  const fileName = file.name || filesText.files;
  const href = fileID ? `/files/${encodeURIComponent(fileID)}` : "";
  const pdfHref = fileID ? `/files/${encodeURIComponent(fileID)}?disposition=inline` : "";
  const kind = classifyFilePreview(file);
  const isSuccess = file.status === "success";
  const isMissing = (file.status as string | undefined) === "missing";
  const isCsv = normalizedMime(file.mimeType) === "text/csv" || /\.csv$/i.test(fileName);
  const needsTextFetch = isSuccess && !!href && (kind === "text" || kind === "markdown" || kind === "html" || (kind === "svg" && showSource));
  const needsPdfCheck = isSuccess && !!pdfHref && kind === "pdf";

  const stepGallery = (delta: -1 | 1) => {
    if (!hasGallery || !items || !onSelectIndex) return;
    const next = (currentIndex + delta + items.length) % items.length;
    onSelectIndex(next);
  };

  useEffect(() => {
    setShowSource(false);
    setLightboxOpen(false);
    setImageDimensions(undefined);
  }, [fileID]);

  useEffect(() => {
    panelRef.current?.focus({ preventScroll: true });
  }, [fileID]);

  useEffect(() => {
    if (!needsTextFetch && !needsPdfCheck) {
      setPreview({ status: "idle" });
      return;
    }
    if (needsTextFetch && file.size !== undefined && file.size > TEXT_PREVIEW_LIMIT) {
      setPreview({ status: "too_large" });
      return;
    }
    const controller = new AbortController();
    setPreview({ status: "loading" });
    void fetch(needsPdfCheck ? pdfHref : href, {
      cache: "no-store",
      redirect: "manual",
      signal: controller.signal,
      headers: needsPdfCheck ? { Range: "bytes=0-0" } : undefined,
    })
      .then(async (response) => {
        if (controller.signal.aborted) return;
        if (response.status === 0 || response.type === "opaqueredirect" || response.redirected || !response.ok) {
          await response.body?.cancel();
          setPreview({ status: "unavailable" });
          return;
        }
        if (needsPdfCheck) {
          await response.body?.cancel();
          const ct = normalizedMime(response.headers.get("Content-Type") ?? "");
          const cd = response.headers.get("Content-Disposition") ?? "";
          const inline = ct === "application/pdf" && /^inline(?:;|$)/i.test(cd);
          setPreview({ status: inline ? "ready" : "unavailable" });
          return;
        }
        const text = await readBoundedText(response);
        if (!controller.signal.aborted) {
          setPreview({ status: "ready", text: isCsv ? csvSample(text) : text });
        }
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setPreview({ status: err instanceof PreviewTooLargeError ? "too_large" : "unavailable" });
        }
      });
    return () => controller.abort();
  }, [file.size, href, isCsv, needsPdfCheck, needsTextFetch, pdfHref]);

  const copyRef = async () => {
    if (!file.ref) return;
    try {
      await copyTextToClipboard(file.ref);
      toast.success(liveCopy(() => filesText.refCopied));
    } catch {
      toast.error(liveCopy(() => filesText.clipboardUnavailableCopyManually));
    }
  };

  const storageName = storageDisplayName(file.storageID, storages);
  const sourceLabel = fileOriginLabel(file, channels);
  const downloadURL = fileID ? shareableFileURL(fileID) : "";

  const renderPreviewBody = () => {
    if (!isSuccess) {
      return (
        <div className="flex flex-col items-center justify-center gap-2 rounded-card border border-dashed bg-muted/30 px-4 py-10 text-center">
          <FileTypeIcon file={file} className="size-8" />
          <p className="text-sm text-muted-foreground">
            {isMissing
              ? filesText.missingFilePreview
              : file.status === "failed"
                ? filesText.failedFilePreview
                : filesText.pendingFilePreview}
          </p>
        </div>
      );
    }

    if (kind === "image" && href) {
      return (
        <div className="flex flex-col items-center gap-2">
          <button
            type="button"
            onClick={() => setLightboxOpen(true)}
            aria-label={filesText.zoomImage}
            className="group relative flex w-full cursor-zoom-in items-center justify-center overflow-hidden rounded-card border bg-muted/40 p-2 outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <img
              src={href}
              alt={fileName}
              referrerPolicy="no-referrer"
              onLoad={(event) => {
                const { naturalWidth, naturalHeight } = event.currentTarget;
                if (naturalWidth > 0 && naturalHeight > 0) {
                  setImageDimensions({ width: naturalWidth, height: naturalHeight });
                }
              }}
              className="max-h-72 max-w-full rounded-control object-contain"
            />
          </button>
          {lightboxOpen && <MediaLightbox src={href} alt={fileName} open={lightboxOpen} onOpenChange={setLightboxOpen} />}
        </div>
      );
    }

    if (kind === "svg" && href) {
      return (
        <div className="grid gap-2">
          <div className="flex justify-end">
            <Button size="sm" variant="ghost" onClick={() => setShowSource((v) => !v)}>
              {showSource ? filesText.showRendered : filesText.showSource}
            </Button>
          </div>
          {showSource ? (
            preview.status === "loading" ? (
              <div className="flex h-32 items-center justify-center rounded-card border bg-muted/30"><Spinner /></div>
            ) : preview.status === "ready" ? (
              <pre className="max-h-72 overflow-auto rounded-card border bg-muted/40 p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere">{preview.text}</pre>
            ) : (
              <p className="rounded-card border border-dashed px-3 py-6 text-center text-sm text-muted-foreground">{filesText.previewUnavailable}</p>
            )
          ) : (
            <div className="flex items-center justify-center overflow-hidden rounded-card border bg-muted/40 p-3">
              <img
                src={href}
                alt={fileName}
                referrerPolicy="no-referrer"
                onLoad={(event) => {
                  const { naturalWidth, naturalHeight } = event.currentTarget;
                  if (naturalWidth > 0 && naturalHeight > 0) {
                    setImageDimensions({ width: naturalWidth, height: naturalHeight });
                  }
                }}
                className="max-h-72 max-w-full object-contain"
              />
            </div>
          )}
        </div>
      );
    }

    if (kind === "video" && href) {
      return (
        <video controls preload="metadata" playsInline src={href} aria-label={fileName} className="max-h-72 w-full rounded-card border bg-black" />
      );
    }

    if (kind === "audio" && href) {
      return (
        <div className="grid gap-3 rounded-card border bg-muted/30 p-4">
          <div className="flex items-center justify-center py-2">
            <Music className="size-10 text-muted-foreground" aria-hidden />
          </div>
          <audio controls preload="metadata" src={href} aria-label={fileName} className="w-full" />
        </div>
      );
    }

    if (kind === "pdf" && pdfHref) {
      if (preview.status === "loading" || preview.status === "idle") {
        return <div className="flex h-48 items-center justify-center rounded-card border bg-muted/30"><Spinner /></div>;
      }
      if (preview.status === "ready") {
        return (
          <iframe
            src={pdfHref}
            title={fileName}
            referrerPolicy="no-referrer"
            className="h-80 w-full rounded-card border bg-background"
          />
        );
      }
      return (
        <div className="flex flex-col items-center justify-center gap-3 rounded-card border border-dashed bg-muted/30 px-4 py-8 text-center">
          <FileText className="size-10 text-muted-foreground" aria-hidden />
          <p className="text-sm text-muted-foreground">{filesText.previewUnavailable}</p>
          <Button asChild size="sm" variant="outline">
            <a href={href} target="_blank" rel="noreferrer noopener"><ExternalLink />{filesText.openInNewTab}</a>
          </Button>
        </div>
      );
    }

    if (kind === "html") {
      return (
        <div className="grid gap-2">
          <p role="status" className="rounded-control border bg-muted/40 px-2.5 py-1.5 text-xs text-muted-foreground">
            {filesText.htmlPlainTextNotice}
          </p>
          {preview.status === "loading" ? (
            <div className="flex h-32 items-center justify-center rounded-card border bg-muted/30"><Spinner /></div>
          ) : preview.status === "too_large" ? (
            <p className="rounded-card border border-dashed px-3 py-6 text-center text-sm text-muted-foreground">{filesText.fileTooLargeToPreview}</p>
          ) : preview.status === "ready" ? (
            <pre data-html-source-preview className="max-h-72 overflow-auto rounded-card border bg-muted/40 p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere">
              {preview.text}
            </pre>
          ) : (
            <p className="rounded-card border border-dashed px-3 py-6 text-center text-sm text-muted-foreground">{filesText.previewUnavailable}</p>
          )}
        </div>
      );
    }

    if (kind === "markdown" || kind === "text") {
      if (preview.status === "loading" || preview.status === "idle") {
        return <div className="flex h-32 items-center justify-center rounded-card border bg-muted/30"><Spinner /></div>;
      }
      if (preview.status === "too_large") {
        return <p className="rounded-card border border-dashed px-3 py-6 text-center text-sm text-muted-foreground">{filesText.fileTooLargeToPreview}</p>;
      }
      if (preview.status === "ready") {
        if (kind === "markdown") {
          return (
            <div className="grid gap-2">
              <div className="flex justify-end">
                <Button size="sm" variant="ghost" onClick={() => setShowSource((v) => !v)}>
                  {showSource ? filesText.showRendered : filesText.showSource}
                </Button>
              </div>
              {showSource ? (
                <pre className="max-h-80 overflow-auto rounded-card border bg-muted/40 p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere">{preview.text}</pre>
              ) : (
                <div className="prose-morning max-h-80 overflow-auto rounded-card border bg-card p-3 text-sm">
                  <ReactMarkdown remarkPlugins={[remarkGfm]}>{preview.text ?? ""}</ReactMarkdown>
                </div>
              )}
            </div>
          );
        }
        return (
          <pre className="max-h-80 overflow-auto rounded-card border bg-muted/40 p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere">{preview.text}</pre>
        );
      }
      return <p className="rounded-card border border-dashed px-3 py-6 text-center text-sm text-muted-foreground">{filesText.previewUnavailable}</p>;
    }

    return (
      <div className="flex flex-col items-center justify-center gap-3 rounded-card border border-dashed bg-muted/30 px-4 py-10 text-center">
        <FileTypeIcon file={file} className="size-10" />
        <p className="text-sm text-muted-foreground">{fileTypeShortLabel(file)}</p>
        {href && (
          <Button asChild size="sm" variant="outline">
            <a href={href} download={fileName}><Download />{filesText.downloadFile}</a>
          </Button>
        )}
      </div>
    );
  };

  return (
    <>
      <div
        aria-hidden
        onClick={onClose}
        className={
          overlay
            ? "fixed inset-0 z-40 bg-scrim"
            : "absolute inset-0 z-20 bg-scrim max-sm:fixed min-[1140px]:@min-[900px]/files-canvas:hidden"
        }
      />
      <aside
        ref={panelRef}
        tabIndex={-1}
        role="region"
        aria-label={fileName}
        data-file-preview-drawer=""
        onKeyDown={(event) => {
          if (event.defaultPrevented || event.nativeEvent.isComposing) return;
          const target = event.target instanceof HTMLElement ? event.target : null;
          if (target?.closest('[role="dialog"], [role="alertdialog"]')) return;
          if (event.key === "Escape") {
            event.preventDefault();
            onClose();
          } else if (event.key === "ArrowLeft" && hasGallery) {
            if (target?.closest("pre")) return;
            event.preventDefault();
            stepGallery(-1);
          } else if (event.key === "ArrowRight" && hasGallery) {
            if (target?.closest("pre")) return;
            event.preventDefault();
            stepGallery(1);
          } else if (event.key === "ArrowUp" && onStep) {
            if (target?.closest("pre")) return;
            event.preventDefault();
            onStep("previous");
          } else if (event.key === "ArrowDown" && onStep) {
            if (target?.closest("pre")) return;
            event.preventDefault();
            onStep("next");
          }
        }}
        className={
          overlay
            ? "fixed inset-y-0 right-0 z-50 flex w-[min(440px,100vw)] flex-col border-l bg-background shadow-peek outline-none max-sm:inset-0 max-sm:w-screen max-sm:border-0"
            : "flex flex-col border-l bg-background outline-none max-sm:fixed max-sm:inset-0 max-sm:z-50 max-sm:w-screen max-sm:border-0 sm:absolute sm:inset-y-0 sm:right-0 sm:z-30 sm:w-[min(420px,100%)] sm:shadow-peek min-[1140px]:@min-[900px]/files-canvas:static min-[1140px]:@min-[900px]/files-canvas:z-auto min-[1140px]:@min-[900px]/files-canvas:w-[420px] min-[1140px]:@min-[900px]/files-canvas:shrink-0 min-[1140px]:@min-[900px]/files-canvas:shadow-none"
        }
      >
        <header className={cn("flex h-titlebar shrink-0 items-center gap-1.5 border-b px-3 [--titlebar-right-pad:0.75rem]", overlay ? "titlebar-inset-right" : "max-sm:titlebar-inset-right")}>
          <FileTypeIcon file={file} className="size-4 shrink-0" />
          <h2 className="min-w-0 flex-1 truncate text-sm font-semibold" title={fileName}>{fileName}</h2>
          {hasGallery && items && (
            <div className="flex shrink-0 items-center gap-0.5 text-xs text-muted-foreground tabular">
              <Button size="icon-sm" variant="ghost" aria-label={filesText.previousAttachment} title={filesText.previousAttachment} onClick={() => stepGallery(-1)}>
                <ChevronLeft />
              </Button>
              <span data-testid="preview-gallery-counter" className="px-1">{currentIndex + 1} / {items.length}</span>
              <Button size="icon-sm" variant="ghost" aria-label={filesText.nextAttachment} title={filesText.nextAttachment} onClick={() => stepGallery(1)}>
                <ChevronRight />
              </Button>
            </div>
          )}
          <Button size="icon-sm" variant="ghost" aria-label={filesText.copyRef} title={filesText.copyRef} disabled={!file.ref} onClick={copyRef}>
            <Copy />
          </Button>
          {isSuccess && href && (
            <Button asChild size="icon-sm" variant="ghost">
              <a href={href} download={fileName} aria-label={formatMessage(filesText.download, { name: fileName })} title={formatMessage(filesText.download, { name: fileName })}>
                <Download />
              </a>
            </Button>
          )}
          <Button size="icon-sm" variant="ghost" aria-label={filesText.closePreview} title={filesText.closePreview} onClick={onClose}>
            <X />
          </Button>
        </header>

        <div className="min-h-0 flex-1 space-y-5 overflow-y-auto p-4">
          {renderPreviewBody()}

          <KeyValue
            items={[
              [filesText.size, <span className="tabular">{formatBytes(file.size)}</span>],
              ...(imageDimensions
                ? [[filesText.dimensions, <span className="tabular">{`${imageDimensions.width} × ${imageDimensions.height}`}</span>] as [string, React.ReactNode]]
                : []),
              [filesText.mediaType, file.mimeType || fileTypeShortLabel(file)],
              [filesText.created, <span className="tabular">{formatDateTime(file.createdAt)}</span>],
              ...(file.status && file.status !== "success" ? [[filesText.status, <StatusBadge status={file.status} />] as [string, React.ReactNode]] : []),
              ...(storageName ? [[filesText.storage, storageName] as [string, React.ReactNode]] : []),
              [filesText.source, sourceLabel],
            ]}
          />

          <TechInfo
            items={[
              [filesText.fileReference, file.ref],
              [filesText.fileId, file.id],
              [filesText.sha256, file.hash],
              [filesText.downloadUrl, downloadURL || undefined],
            ]}
          />

          {fileID && <BacklinksSection targetKind="file" targetID={fileID} compact />}
        </div>

        <footer className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t px-4 py-2.5">
          <div className="flex flex-wrap items-center gap-1.5">
            {file.ref && (
              <Button size="sm" variant="outline" className="px-2.5 whitespace-nowrap" onClick={copyRef}>
                <Copy />{filesText.copyRef}
              </Button>
            )}
            {isSuccess && href && (
              <Button asChild size="sm" variant="outline" className="px-2.5 whitespace-nowrap">
                <a href={href} download={fileName}><Download />{filesText.downloadFile}</a>
              </Button>
            )}
          </div>
          {(onRemoveFromCell || onDelete) && fileID && (
            <div className="ms-auto flex flex-wrap items-center gap-1.5">
              {onRemoveFromCell && (
                <Button size="sm" variant="ghost" className="px-2.5 whitespace-nowrap text-destructive hover:bg-destructive/10 hover:text-destructive" onClick={onRemoveFromCell}>
                  <Unlink />{filesText.removeFromCell}
                </Button>
              )}
              {onDelete && (
                <Button size="sm" variant="ghost" className="px-2.5 whitespace-nowrap text-destructive hover:bg-destructive/10 hover:text-destructive" onClick={() => setConfirmOpen(true)}>
                  <Trash2 />{filesText.deleteMenu}
                </Button>
              )}
            </div>
          )}
        </footer>
      </aside>

      {onDelete && confirmOpen && fileID && (
        <ConfirmDialog
          open
          onOpenChange={(open) => { if (!open) setConfirmOpen(false); }}
          title={formatMessage(filesText.deleteFile, { name: fileName })}
          description={filesText.messagesAndRecordsThatReference}
          confirmLabel={filesText.delete}
          onConfirm={async () => {
            await onDelete(fileID);
            onClose();
          }}
        />
      )}
    </>
  );
}
