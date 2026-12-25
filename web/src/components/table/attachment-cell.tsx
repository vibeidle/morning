import { useRef, useState } from "react";
import { ArrowDown, ArrowUp, FileImage, Paperclip, Plus, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { errorMessage, type FileItem } from "@/lib/api";
import { chooseFiles, uploadFile, type UploadSource } from "@/lib/file-upload";
import { formatBytes } from "@/lib/utils";
import type { AttachmentRefSummary, WorkspaceRefs } from "@/lib/workspace-refs";
import type { FieldInfo } from "@/lib/workspace-rows";
import { tableText as wt } from "@/locales/workspace";
import {
  classifyImmediateBadge,
  computeAttachmentThumbLayout,
  normalizeAttachmentID,
  toCanvasAttachmentItem,
  type CanvasAttachmentItem,
} from "./canvas";

export const MAX_ATTACHMENTS_PER_CELL = 20;

export function attachmentIDs(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  const seen = new Set<string>();
  const out: string[] = [];
  for (const entry of value) {
    if (typeof entry !== "string") continue;
    const id = normalizeAttachmentID(entry).trim();
    if (!id || seen.has(id)) continue;
    seen.add(id);
    out.push(id);
  }
  return out;
}

export function resolveAttachmentItems(value: unknown, refs?: WorkspaceRefs): CanvasAttachmentItem[] {
  return attachmentIDs(value).map((id) => toCanvasAttachmentItem(id, refs?.attachments?.[id]));
}

export function attachmentToFileItem(item: CanvasAttachmentItem): FileItem {
  return {
    id: item.id,
    name: item.name,
    ext: item.ext ? `.${item.ext}` : undefined,
    mimeType: item.mimeType || undefined,
    size: item.size || undefined,
    status: item.status as FileItem["status"],
    ref: item.id ? `media://${item.id}` : undefined,
  };
}

export function fileItemToAttachmentRef(file: FileItem): AttachmentRefSummary {
  const id = file.id ?? "";
  const name = file.name || id;
  const ext = (file.ext || (name.includes(".") ? name.slice(name.lastIndexOf(".") + 1) : "")).replace(/^\./, "").toLowerCase();
  const mimeType = file.mimeType ?? "";
  const isImage =
    mimeType.startsWith("image/") ||
    ["png", "jpg", "jpeg", "gif", "webp", "avif", "bmp"].includes(ext);
  const isSvg = ext === "svg" || mimeType === "image/svg+xml";
  const kind: AttachmentRefSummary["kind"] = isImage
    ? "image"
    : mimeType.startsWith("video/")
      ? "video"
      : mimeType.startsWith("audio/")
        ? "audio"
        : ext === "pdf" || mimeType.startsWith("text/")
          ? "document"
          : "other";
  const url = id ? `/files/${encodeURIComponent(id)}` : "";
  const thumbUrl = isImage && !isSvg && url ? `${url}?w=192` : undefined;
  return {
    id,
    name,
    ext,
    mimeType,
    size: file.size ?? 0,
    status: (file.status as AttachmentRefSummary["status"]) ?? "success",
    kind,
    url,
    thumbUrl,
  };
}

export function reorderAttachmentIDs(ids: readonly string[], fromIndex: number, toIndex: number): string[] {
  if (fromIndex < 0 || toIndex < 0 || fromIndex >= ids.length || toIndex >= ids.length || fromIndex === toIndex) {
    return [...ids];
  }
  const next = [...ids];
  const [moved] = next.splice(fromIndex, 1);
  next.splice(toIndex, 0, moved);
  return next;
}

export function removeAttachmentID(ids: readonly string[], targetID: string): string[] {
  const normalized = normalizeAttachmentID(targetID);
  return ids.filter((id) => normalizeAttachmentID(id) !== normalized);
}

export async function uploadAttachmentBatch(options: {
  sources: readonly UploadSource[];
  existingIDs: readonly string[];
  signal: AbortSignal;
}): Promise<{ nextIDs: string[]; uploadedIDs: string[]; addedRefs: WorkspaceRefs; limitExceeded?: boolean }> {
  const { sources, existingIDs, signal } = options;
  if (sources.length === 0) {
    return { nextIDs: [...existingIDs], uploadedIDs: [], addedRefs: {} };
  }
  if (existingIDs.length + sources.length > MAX_ATTACHMENTS_PER_CELL) {
    return { nextIDs: [...existingIDs], uploadedIDs: [], addedRefs: {}, limitExceeded: true };
  }
  const next = [...existingIDs];
  const uploadedIDs: string[] = [];
  const seen = new Set(next);
  const uploadedSeen = new Set<string>();
  const attachments: NonNullable<WorkspaceRefs["attachments"]> = {};
  for (const source of sources) {
    signal.throwIfAborted();
    const uploaded = await uploadFile(source, signal);
    const id = uploaded.id ? normalizeAttachmentID(uploaded.id) : "";
    if (!id) continue;
    attachments[id] = fileItemToAttachmentRef(uploaded);
    if (!uploadedSeen.has(id)) {
      uploadedSeen.add(id);
      uploadedIDs.push(id);
    }
    if (!seen.has(id)) {
      seen.add(id);
      next.push(id);
    }
  }
  return { nextIDs: next, uploadedIDs, addedRefs: Object.keys(attachments).length > 0 ? { attachments } : {} };
}

export function AttachmentCellChips({
  value,
  refs,
  inPeek = false,
  canvasBacked = false,
  rowHeight = 34,
  cellWidth = 200,
  onPreview,
}: {
  value: unknown;
  refs?: WorkspaceRefs;
  inPeek?: boolean;
  canvasBacked?: boolean;
  rowHeight?: number;
  cellWidth?: number;
  onPreview?: (items: CanvasAttachmentItem[], index: number) => void;
}) {
  const items = resolveAttachmentItems(value, refs);
  if (items.length === 0) return null;
  const shown = inPeek ? items : items.slice(0, 3);
  if (canvasBacked && !inPeek) {
    const layout = computeAttachmentThumbLayout(rowHeight, cellWidth, items.length);
    return (
      <span data-cell-value className="block h-full w-full">
        {layout.slots.map((slot) => {
          const item = items[slot.index];
          if (!item) return null;
          const badge = classifyImmediateBadge(item);
          const isMissing = item.status === "missing";
          return (
            <button
              key={item.id}
              type="button"
              tabIndex={-1}
              data-attachment-chip={item.id}
              data-attachment-index={slot.index}
              aria-label={isMissing ? wt("AttachmentMissing") : item.name}
              title={isMissing ? wt("AttachmentMissing") : item.name}
              style={{ left: slot.left, width: slot.size, height: slot.size }}
              className="absolute top-1/2 inline-flex -translate-y-1/2 cursor-pointer items-center justify-center rounded-[4px]"
            >
              {badge && (
                <span data-testid={`attachment-badge-${badge.reason}`} className="sr-only">
                  {isMissing ? wt("AttachmentMissing") : badge.label}
                </span>
              )}
            </button>
          );
        })}
      </span>
    );
  }
  return (
    <span data-cell-value className={`flex min-w-0 items-center gap-1 ${inPeek ? "flex-wrap" : "overflow-hidden"}`}>
      {shown.map((item, idx) => {
        const badge = classifyImmediateBadge(item);
        const imgSrc = !badge ? (item.thumbUrl || item.url) : undefined;
        const isMissing = item.status === "missing";
        const content = (
          <>
            {imgSrc ? (
              <img
                src={imgSrc}
                alt={item.name}
                className="size-4 shrink-0 rounded-[2px] object-cover"
              />
            ) : (
              <span
                data-testid={`attachment-badge-${badge?.reason ?? "missing"}`}
                className={`inline-flex h-4 min-w-5 shrink-0 items-center justify-center rounded-[2px] px-1 text-[9px] font-semibold ${
                  badge?.reason === "oversized"
                    ? "bg-destructive-soft text-destructive"
                    : "bg-muted-foreground/15 text-muted-foreground"
                }`}
              >
                {isMissing ? wt("AttachmentMissing") : (badge?.label ?? item.ext.toUpperCase().slice(0, 4))}
              </span>
            )}
            <span className={`truncate ${isMissing ? "text-muted-foreground line-through" : ""}`}>
              {isMissing ? wt("AttachmentMissing") : item.name}
            </span>
          </>
        );
        return onPreview ? (
          <button
            key={item.id}
            type="button"
            data-attachment-chip={item.id}
            data-attachment-index={idx}
            onClick={(event) => {
              event.stopPropagation();
              onPreview(items, idx);
            }}
            className="inline-flex max-w-[160px] items-center gap-1 truncate rounded-control border border-border/60 bg-muted/60 px-1.5 py-0.5 text-xs text-foreground hover:bg-hover"
          >
            {content}
          </button>
        ) : (
          <button
            key={item.id}
            type="button"
            tabIndex={-1}
            data-attachment-chip={item.id}
            data-attachment-index={idx}
            aria-label={isMissing ? wt("AttachmentMissing") : item.name}
            title={isMissing ? wt("AttachmentMissing") : item.name}
            className="inline-flex max-w-[160px] cursor-pointer items-center gap-1 truncate rounded-control bg-muted px-1.5 py-0.5 text-xs text-foreground hover:bg-hover"
          >
            {content}
          </button>
        );
      })}
      {items.length > shown.length && (
        <span className="shrink-0 text-xs text-muted-foreground">+{items.length - shown.length}</span>
      )}
    </span>
  );
}

export function AttachmentEditorBody({
  field,
  value,
  refs,
  readOnly = false,
  onUploadSources,
  onChangeIDs,
  onPreview,
  onClose,
}: {
  field: FieldInfo;
  value: unknown;
  refs?: WorkspaceRefs;
  readOnly?: boolean;
  onUploadSources: (sources: UploadSource[]) => Promise<void>;
  onChangeIDs: (nextIDs: string[]) => void;
  onPreview: (items: CanvasAttachmentItem[], index: number) => void;
  onClose: () => void;
}) {
  const inputRef = useRef<HTMLInputElement>(null);
  const [uploading, setUploading] = useState(false);
  const [errorState, setErrorState] = useState<{ key: "AttachmentLimitExceeded" } | { message: string }>();
  const ids = attachmentIDs(value);
  const items = resolveAttachmentItems(value, refs);

  const runUpload = async (sources: UploadSource[]) => {
    if (!sources.length) return;
    if (ids.length + sources.length > MAX_ATTACHMENTS_PER_CELL) {
      setErrorState({ key: "AttachmentLimitExceeded" });
      return;
    }
    setErrorState(undefined);
    setUploading(true);
    try {
      await onUploadSources(sources);
    } catch (error) {
      setErrorState({ message: errorMessage(error) });
    } finally {
      setUploading(false);
    }
  };
  const errorText = errorState ? ("key" in errorState ? wt(errorState.key) : errorState.message) : undefined;

  return (
    <div className="flex flex-col gap-2" data-testid="attachment-editor-popover">
      <div className="flex items-center justify-between gap-2">
        <span className="inline-flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <Paperclip className="size-3.5" aria-hidden />
          <span>{field.name} ({items.length}/{MAX_ATTACHMENTS_PER_CELL})</span>
        </span>
        {!readOnly && (
          <>
            <input
              ref={inputRef}
              type="file"
              multiple
              className="hidden"
              aria-label={wt("AttachmentAdd")}
              onChange={(event) => {
                const files = [...(event.currentTarget.files ?? [])];
                event.currentTarget.value = "";
                void runUpload(files);
              }}
            />
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={uploading || items.length >= MAX_ATTACHMENTS_PER_CELL}
              data-testid="attachment-upload-btn"
              onClick={() => {
                void chooseFiles(inputRef.current).then((picked) => {
                  if (picked.length) void runUpload(picked);
                });
              }}
            >
              <Plus className="size-3" />
              {uploading ? wt("AttachmentUploading") : wt("AttachmentAdd")}
            </Button>
          </>
        )}
      </div>

      {errorText && (
        <p role="alert" className="text-xs text-destructive">
          {errorText}
        </p>
      )}

      <div className="flex max-h-60 flex-col gap-1.5 overflow-y-auto">
        {items.length === 0 && (
          <p className="py-3 text-center text-xs text-muted-foreground">{wt("AttachmentEmpty")}</p>
        )}
        {items.map((item, idx) => {
          const badge = classifyImmediateBadge(item);
          const imgSrc = !badge ? (item.thumbUrl || item.url) : undefined;
          const isMissing = item.status === "missing";
          return (
            <div
              key={item.id}
              data-testid={`attachment-item-${idx}`}
              className="flex items-center gap-2 rounded-control border border-border bg-card p-1.5 text-xs"
            >
              <button
                type="button"
                aria-label={`${wt("AttachmentPreview")} ${item.name}`}
                onClick={() => onPreview(items, idx)}
                className="flex min-w-0 flex-1 items-center gap-2 text-left hover:opacity-85"
              >
                {imgSrc ? (
                  <img
                    src={imgSrc}
                    alt={item.name}
                    className="size-8 shrink-0 rounded object-cover"
                  />
                ) : (
                  <span
                    data-testid={`attachment-badge-${badge?.reason ?? "missing"}`}
                    className={`inline-flex size-8 shrink-0 items-center justify-center rounded text-[10px] font-semibold ${
                      badge?.reason === "oversized"
                        ? "bg-destructive-soft text-destructive"
                        : "bg-muted text-muted-foreground"
                    }`}
                  >
                    {isMissing ? wt("AttachmentMissing") : (badge?.label ?? item.ext.toUpperCase().slice(0, 4))}
                  </span>
                )}
                <div className="min-w-0 flex-1">
                  <div className={`truncate font-medium ${isMissing ? "text-muted-foreground line-through" : "text-foreground"}`}>
                    {isMissing ? `${wt("AttachmentMissing")} · ${item.id}` : item.name}
                  </div>
                  <div className="text-[11px] text-muted-foreground">
                    {isMissing
                      ? wt("AttachmentMissing")
                      : [item.size ? formatBytes(item.size) : "", item.ext ? item.ext.toUpperCase() : ""].filter(Boolean).join(" · ")}
                  </div>
                </div>
              </button>
              {!readOnly && (
                <div className="flex shrink-0 items-center gap-0.5">
                  <button
                    type="button"
                    aria-label={`${wt("AttachmentMoveUp")} ${item.name}`}
                    disabled={idx === 0}
                    className="rounded p-1 hover:bg-hover disabled:opacity-30"
                    onClick={() => onChangeIDs(reorderAttachmentIDs(ids, idx, idx - 1))}
                  >
                    <ArrowUp className="size-3" />
                  </button>
                  <button
                    type="button"
                    aria-label={`${wt("AttachmentMoveDown")} ${item.name}`}
                    disabled={idx === items.length - 1}
                    className="rounded p-1 hover:bg-hover disabled:opacity-30"
                    onClick={() => onChangeIDs(reorderAttachmentIDs(ids, idx, idx + 1))}
                  >
                    <ArrowDown className="size-3" />
                  </button>
                  <button
                    type="button"
                    aria-label={`${wt("AttachmentRemoveFromCell")} ${item.name}`}
                    className="rounded p-1 text-destructive hover:bg-destructive/10"
                    onClick={() => onChangeIDs(removeAttachmentID(ids, item.id))}
                  >
                    <X className="size-3" />
                  </button>
                </div>
              )}
            </div>
          );
        })}
      </div>

      <div className="flex items-center justify-between border-t border-border pt-1.5 text-[11px] text-muted-foreground">
        <span className="inline-flex items-center gap-1">
          <FileImage className="size-3" aria-hidden />
          <span>{wt("AttachmentRemoveHint")}</span>
        </span>
        <Button type="button" size="sm" variant="ghost" onClick={onClose}>
          {wt("DoneHint")}
        </Button>
      </div>
    </div>
  );
}
