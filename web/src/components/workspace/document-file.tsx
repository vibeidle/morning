import { QueryClientContext } from "@tanstack/react-query";
import { useContext, useEffect, useState, type ReactNode } from "react";
import { Download } from "lucide-react";
import { FileTypeIcon } from "@/components/files/file-preview-drawer";
import { Button } from "@/components/ui/button";
import { MediaLightbox } from "@/components/conversation/media/media-lightbox";
import { parseFileReference } from "@/lib/file-reference";
import { fileHref, formatBytes, mediaHref } from "@/lib/utils";
import { shellText as t } from "@/locales/workspace";

const textLimit = 1024 * 1024;
type Metadata = { mimeType?: string; size?: number; missing?: boolean };

async function fetchFileHead(href: string, signal?: AbortSignal): Promise<Metadata> {
  try {
    const response = await fetch(href, { method: "HEAD", cache: "no-store", redirect: "manual", signal });
    if (!response.ok) return { missing: response.status === 404 || response.status === 410 };
    const length = response.headers.get("Content-Length");
    return {
      mimeType: response.headers.get("Content-Type") ?? undefined,
      size: length !== null && /^\d+$/.test(length) ? Number(length) : undefined,
    };
  } catch {
    return {};
  }
}

function useFileMetadata(href: string | undefined): Metadata | undefined {
  const queryClient = useContext(QueryClientContext);
  const [result, setResult] = useState<{ href: string; value: Metadata } | undefined>(() => {
    if (!href || !queryClient) return undefined;
    const cached = queryClient.getQueryData<Metadata>(["document-file-head", href]);
    return cached ? { href, value: cached } : undefined;
  });

  useEffect(() => {
    if (!href) return;
    const controller = new AbortController();
    const save = (value: Metadata) => {
      if (!controller.signal.aborted) setResult({ href, value });
    };
    if (queryClient) {
      void queryClient
        .fetchQuery({
          queryKey: ["document-file-head", href],
          queryFn: ({ signal }) => fetchFileHead(href, signal),
          staleTime: 60_000,
        })
        .then(save, () => save({}));
    } else {
      void fetchFileHead(href, controller.signal).then(save, () => save({}));
    }
    return () => controller.abort();
  }, [href, queryClient]);

  return href && result?.href === href ? result.value : undefined;
}

export function DocumentFileCard({
  name,
  mimeType,
  detail,
  actions,
  children,
}: {
  name: string;
  mimeType?: string;
  detail?: string;
  actions?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <div className="my-2 min-w-0 rounded-card border border-border-subtle bg-card" data-document-file>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2">
        <FileTypeIcon file={{ mimeType, name }} className="size-5 shrink-0 text-muted-foreground" />
        <div className="min-w-0 flex-1 basis-28">
          <span className="block wrap-anywhere text-sm font-medium">{name}</span>
          {detail && <span className="block wrap-anywhere text-xs text-muted-foreground">{detail}</span>}
        </div>
        {actions && <div className="flex flex-wrap gap-1">{actions}</div>}
      </div>
      {children}
    </div>
  );
}

function Unavailable({ name }: { name: string }) {
  return (
    <span className="block wrap-anywhere rounded-card border border-dashed px-3 py-2 text-sm text-muted-foreground">
      {t("DocFileUnavailable")} · {name}
    </span>
  );
}

export function DocumentImage({ reference, alt, title }: { reference: string; alt?: string; title?: string }) {
  const href = mediaHref(reference);
  const metadata = useFileMetadata(fileHref({ url: reference }));
  const [failed, setFailed] = useState(false);
  const [open, setOpen] = useState(false);
  const name = alt || parseFileReference(reference)?.name || t("DocImage");
  if (!href || failed || metadata?.missing) return <Unavailable name={name} />;
  return (
    <>
      <button
        type="button"
        aria-label={name}
        className="inline-block max-w-full cursor-zoom-in rounded-control outline-none focus-visible:ring-2 focus-visible:ring-ring"
        onClick={() => setOpen(true)}
      >
        <img
          src={href}
          alt={alt || ""}
          title={title}
          loading="lazy"
          referrerPolicy="no-referrer"
          onError={() => setFailed(true)}
          className="block h-auto max-w-full"
        />
      </button>
      {open && <MediaLightbox src={href} alt={name} open={open} onOpenChange={setOpen} closeLabel={t("DocCloseImage")} />}
    </>
  );
}

function csvSample(text: string): { text: string; truncated: boolean } {
  let quoted = false;
  let rows = 0;
  for (let position = 0; position < text.length; position++) {
    if (text[position] === '"') quoted = !quoted;
    if (text[position] === "\n" && !quoted && ++rows === 200) {
      const end = text[position - 1] === "\r" ? position - 1 : position;
      return { text: text.slice(0, end), truncated: position + 1 < text.length };
    }
  }
  return { text, truncated: false };
}

async function readPreview(response: Response) {
  const reader = response.body?.getReader();
  if (!reader) return "";
  const decoder = new TextDecoder();
  let size = 0;
  let text = "";
  try {
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) return text + decoder.decode();
      size += chunk.value.byteLength;
      if (size > textLimit) throw new Error();
      text += decoder.decode(chunk.value, { stream: true });
    }
  } finally {
    await reader.cancel();
    reader.releaseLock();
  }
}

export function DocumentFile({ reference, label }: { reference: string; label: string }) {
  const descriptor = parseFileReference(reference);
  const href = fileHref({ url: reference });
  const metadata = useFileMetadata(href);
  const name = descriptor?.name || label || t("DocFile");
  const [expanded, setExpanded] = useState(false);
  const [preview, setPreview] = useState<{ type: "ready" | "missing" | "unavailable"; text?: string; truncated?: boolean }>();
  const kind = metadata?.mimeType?.split(";", 1)[0]?.trim().toLowerCase();
  const pdf = kind === "application/pdf";
  const audio = kind?.startsWith("audio/");
  const video = kind?.startsWith("video/");
  const isTextLike = Boolean(
    kind?.startsWith("text/") ||
    /^(application\/(json|javascript|xml|yaml|toml|x-sh|x-python-code)|image\/svg\+xml)$/.test(kind ?? ""),
  );
  const tooLargeForTextPreview = isTextLike && metadata?.size !== undefined && metadata.size > textLimit;
  const plain = isTextLike && metadata?.size !== undefined && metadata.size <= textLimit;
  const csv = kind === "text/csv" || /\.csv$/i.test(name);
  const pdfHref = pdf && descriptor ? `/files/${descriptor.fileID}?disposition=inline` : undefined;
  useEffect(() => {
    if (!expanded || !href || (!pdfHref && !plain && !audio && !video)) return;
    const controller = new AbortController();
    const save = (value: NonNullable<typeof preview>) => {
      if (!controller.signal.aborted) setPreview(value);
    };
    void fetch(pdfHref ?? href, {
      cache: "no-store",
      redirect: "manual",
      signal: controller.signal,
      headers: pdfHref ? { Range: "bytes=0-0" } : undefined,
    })
      .then(async (response) => {
        if (response.status === 404 || response.status === 410) {
          save({ type: "missing" });
          return;
        }
        if (response.status === 0 || response.type === "opaqueredirect" || response.redirected) {
          await response.body?.cancel();
          save({ type: "unavailable" });
          return;
        }
        if (pdfHref || audio || video || !response.ok) {
          await response.body?.cancel();
          const respKind = response.headers.get("Content-Type")?.split(";", 1)[0]?.trim().toLowerCase();
          const inline = audio || video
            ? response.ok
            : response.ok &&
              respKind === "application/pdf" &&
              /^inline(?:;|$)/i.test(response.headers.get("Content-Disposition") ?? "");
          save({ type: inline ? "ready" : "unavailable" });
          return;
        }
        const text = await readPreview(response);
        if (csv) {
          const sampled = csvSample(text);
          save({ type: "ready", text: sampled.text, truncated: sampled.truncated });
        } else {
          save({ type: "ready", text });
        }
      })
      .catch(() => save({ type: "unavailable" }));
    return () => controller.abort();
  }, [audio, csv, expanded, href, pdfHref, plain, video]);

  if (!href || metadata?.missing || preview?.type === "missing") return <Unavailable name={name} />;
  const detail = [pdf ? t("DocPDF") : kind, formatBytes(metadata?.size)].filter(Boolean).join(" · ");
  const fallback = preview?.type === "unavailable";
  return (
    <DocumentFileCard
      name={name}
      mimeType={metadata?.mimeType}
      detail={detail}
      actions={
        <>
          {fallback && (
            <Button asChild size="sm" variant="ghost">
              <a href={href} target="_blank" rel="noreferrer">
                {t("DocOpenFile")}
              </a>
            </Button>
          )}
          {!fallback && (pdf || audio || video || plain) && (
            <Button
              size="sm"
              variant="ghost"
              aria-expanded={expanded}
              onClick={() => {
                setPreview(undefined);
                setExpanded((value) => !value);
              }}
            >
              {t(expanded ? "DocHidePreview" : "Preview")}
            </Button>
          )}
          <Button asChild size="sm" variant="ghost">
            <a href={href} download={name}>
              <Download aria-hidden />
              {t("DocDownload")}
            </a>
          </Button>
        </>
      }
    >
      {tooLargeForTextPreview && (
        <div className="border-t border-border-subtle px-3 py-1.5 text-xs text-muted-foreground">
          {t("DocFileTooLargePreview")}
        </div>
      )}
      {expanded && (
        <div className="min-w-0 border-t border-border-subtle px-3 py-2">
          {fallback ? (
            <p role="status" className="text-sm text-muted-foreground">
              {t("DocPreviewUnavailable")}
            </p>
          ) : pdfHref && preview?.type === "ready" ? (
            <iframe
              src={pdfHref}
              title={name}
              referrerPolicy="no-referrer"
              className="h-[min(28rem,60vh)] w-full rounded-control border"
            />
          ) : video && preview?.type === "ready" ? (
            <video
              controls
              preload="metadata"
              src={href}
              aria-label={name}
              className="max-h-[60vh] w-full"
              onError={() => setPreview({ type: "unavailable" })}
            />
          ) : audio && preview?.type === "ready" ? (
            <audio
              controls
              preload="metadata"
              src={href}
              aria-label={name}
              className="w-full"
              onError={() => setPreview({ type: "unavailable" })}
            />
          ) : preview?.text !== undefined ? (
            <>
              <pre className="max-h-80 overflow-auto whitespace-pre font-mono text-sm">{preview.text}</pre>
              {preview.truncated && (
                <p className="mt-1.5 text-xs text-muted-foreground">{t("DocCsvTruncated")}</p>
              )}
            </>
          ) : (
            <p role="status" className="text-sm text-muted-foreground">
              {t("Loading")}
            </p>
          )}
        </div>
      )}
    </DocumentFileCard>
  );
}
