import { AlertTriangle, FileArchive, RotateCw } from "lucide-react";
import { useState } from "react";
import { CopyButton } from "@/components/common";
import Markdown from "@/components/markdown";
import { Button } from "@/components/ui/button";
import { Badge, Spinner } from "@/components/ui/display";
import { errorMessage, type MCPResourcePreviewItem, type ReadMCPResourceResp } from "@/lib/api";
import { formatMCPBytes } from "@/lib/mcp";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";

export type ResourcePreviewState =
  | { status: "loading" }
  | { status: "error"; error: unknown; disabledConflict?: boolean }
  | { status: "loaded"; data: ReadMCPResourceResp };

function normalizedMIME(mimeType?: string): string {
  return (mimeType ?? "").split(";")[0].trim().toLowerCase();
}

function isJSONMIME(mimeType?: string): boolean {
  const mime = normalizedMIME(mimeType);
  return mime === "application/json" || mime.endsWith("+json");
}

function isMarkdownMIME(mimeType?: string): boolean {
  const mime = normalizedMIME(mimeType);
  return mime === "text/markdown" || mime === "text/x-markdown";
}

function formatTextForPreview(text: string, mimeType?: string): string {
  if (!isJSONMIME(mimeType)) return text;
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}

function ResourcePreviewItemCard({
  item,
  latencyMs,
  showURI,
}: {
  item: MCPResourcePreviewItem;
  latencyMs: number;
  showURI: boolean;
}) {
  useLocale();
  const markdown = item.kind === "text" && isMarkdownMIME(item.mimeType);
  const [markdownMode, setMarkdownMode] = useState<"rendered" | "source">("rendered");
  const rawText = item.text ?? "";
  const displayText = item.kind === "text" ? formatTextForPreview(rawText, item.mimeType) : "";
  const hasSize = typeof item.sizeBytes === "number" && Number.isFinite(item.sizeBytes);

  return (
    <div className="grid min-w-0 gap-2 rounded-control border border-border-subtle bg-background p-3">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border-subtle pb-2">
        <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
          {showURI && (
            <span className="max-w-full truncate font-mono text-foreground" title={item.uri}>
              {item.uri}
            </span>
          )}
          {item.mimeType && <Badge tone="neutral">{item.mimeType}</Badge>}
          {hasSize && <span className="tabular">{formatMCPBytes(item.sizeBytes)}</span>}
          <span className="tabular">{formatMessage(mcpText.resourceLatency, { ms: latencyMs })}</span>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          {markdown && (
            <div role="group" aria-label={mcpText.resourceMarkdownRendered} className="inline-flex rounded-control bg-seg-track p-0.5">
              <button
                type="button"
                aria-pressed={markdownMode === "rendered"}
                onClick={() => setMarkdownMode("rendered")}
                className={cn(
                  "rounded-control px-2 py-0.5 text-[11px] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  markdownMode === "rendered"
                    ? "bg-sidebar-active font-medium text-foreground shadow-xs"
                    : "text-muted-foreground hover:text-foreground",
                )}
              >
                {mcpText.resourceMarkdownRendered}
              </button>
              <button
                type="button"
                aria-pressed={markdownMode === "source"}
                onClick={() => setMarkdownMode("source")}
                className={cn(
                  "rounded-control px-2 py-0.5 text-[11px] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  markdownMode === "source"
                    ? "bg-sidebar-active font-medium text-foreground shadow-xs"
                    : "text-muted-foreground hover:text-foreground",
                )}
              >
                {mcpText.resourceMarkdownSource}
              </button>
            </div>
          )}
          {item.kind === "text" && (
            <CopyButton value={rawText} label={mcpText.resourceCopyContent} />
          )}
        </div>
      </div>

      {item.truncated && (
        <div
          role="status"
          className="flex items-start gap-2 rounded-control border border-warning/30 bg-warning-soft px-2.5 py-1.5 text-xs text-warning"
        >
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span>
            {formatMessage(mcpText.resourceTruncatedNotice, {
              omitted: formatMCPBytes(item.truncatedBytes ?? 0),
            })}
          </span>
        </div>
      )}

      {item.kind === "binary" ? (
        <div className="flex items-center gap-2.5 rounded-control bg-muted/50 px-3 py-3 text-xs text-muted-foreground">
          <FileArchive className="size-4 shrink-0" aria-hidden />
          <div className="grid gap-0.5">
            <span className="font-medium text-foreground">{mcpText.resourceBinaryNotice}</span>
            <span>
              {formatMessage(mcpText.resourceBinaryMeta, {
                mimeType: item.mimeType || "application/octet-stream",
                size: formatMCPBytes(item.sizeBytes),
              })}
            </span>
          </div>
        </div>
      ) : markdown && markdownMode === "rendered" ? (
        <div className="max-h-[260px] overflow-auto pr-1 text-sm">
          <Markdown text={rawText} variant="prose" blockRemoteImages />
        </div>
      ) : (
        <pre className="max-h-[260px] overflow-auto rounded-control bg-muted/50 p-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere text-foreground">
          {displayText}
        </pre>
      )}
    </div>
  );
}

/**
 * MCPResourcePreview renders an inline read preview for a static MCP resource or expanded
 * resource template, safely escaping HTML/SVG/scripts and blocking remote images in Markdown.
 */
export function MCPResourcePreview({
  state,
  onRetry,
}: {
  state: ResourcePreviewState;
  onRetry: () => void;
}) {
  useLocale();

  if (state.status === "loading") {
    return (
      <div className="flex items-center gap-2 rounded-control border border-border-subtle bg-muted/30 px-3 py-3 text-xs text-muted-foreground">
        <Spinner className="size-3.5" />
        <span>{mcpText.resourceReading}</span>
      </div>
    );
  }

  if (state.status === "error") {
    return (
      <div
        role="alert"
        className="flex flex-wrap items-start justify-between gap-2 rounded-control border border-destructive/30 bg-destructive-soft px-3 py-2.5 text-xs text-destructive"
      >
        <div className="grid min-w-0 gap-0.5">
          <span className="font-medium">
            {state.disabledConflict ? mcpText.resourceServerOffNotice : mcpText.resourceReadErrorTitle}
          </span>
          <span className="wrap-anywhere">
            {state.disabledConflict ? mcpText.resourceServerOffHint : errorMessage(state.error)}
          </span>
        </div>
        {!state.disabledConflict && (
          <Button type="button" size="sm" variant="outline" onClick={onRetry}>
            <RotateCw />
            {mcpText.resourceRetry}
          </Button>
        )}
      </div>
    );
  }

  const items = state.data.items ?? [];
  if (items.length === 0) {
    return (
      <div className="rounded-control border border-border-subtle bg-muted/30 px-3 py-3 text-xs text-muted-foreground">
        {mcpText.resourceEmptyContent}
      </div>
    );
  }

  const multi = items.length > 1;
  return (
    <div className="grid min-w-0 gap-2" data-mcp-resource-preview="">
      {items.map((item, idx) => (
        <ResourcePreviewItemCard
          key={`${item.uri}:${idx}`}
          item={item}
          latencyMs={state.data.latencyMs}
          showURI={multi || (Boolean(item.uri) && item.uri !== state.data.uri)}
        />
      ))}
    </div>
  );
}
