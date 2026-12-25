import type { AttachmentRefSummary, WorkspaceRefs } from "@/lib/workspace-refs";
import type { FieldInfo, Row } from "@/lib/workspace-rows";
import type { PendingCell } from "../writes";

export type RowDensity = "short" | "medium" | "tall" | "extraTall";

export interface CanvasColumn {
  id: string;
  name: string;
  kind: string;
  width: number;
  primary?: boolean;
  readOnly?: boolean;
  field: FieldInfo;
}

export interface CanvasAttachmentItem {
  id: string;
  name: string;
  ext: string;
  mimeType: string;
  size: number;
  status: "success" | "missing" | "pending" | "failed";
  kind: string;
  url: string;
  thumbUrl?: string;
}

export interface CanvasCellCoord {
  rowIndex: number;
  colIndex: number;
}

export interface CanvasSelectionRect {
  top: number;
  bottom: number;
  left: number;
  right: number;
}

export interface CanvasFillPreview {
  source: CanvasSelectionRect;
  target: CanvasSelectionRect;
}

export interface BitmapLruStats {
  size: number;
  maxEntries: number;
  hits: number;
  misses: number;
  evictions: number;
  closedCount: number;
  inFlight: number;
  badgeCount: number;
  decodedCount: number;
}

export interface CanvasRenderRowData {
  row: Row;
  hydrated: boolean;
}

export interface CanvasGridVisualState {
  active: CanvasCellCoord | null;
  selectionRange: CanvasSelectionRect | null;
  hoveredRow: number | null;
  fillPreview: CanvasFillPreview | null;
  dropTarget: CanvasCellCoord | null;
  getRowData: (rowIndex: number) => CanvasRenderRowData | undefined;
  getPending: (rowID: string, fieldID: string) => PendingCell | undefined;
  refs: WorkspaceRefs;
  locale: string;
  titleID?: string;
  primaryIsNull?: boolean;
  searchQuery?: string;
  searchMatchKeys?: ReadonlySet<string>;
  activeSearchMatch?: CanvasCellCoord | null;
}

export function normalizeAttachmentID(raw: string): string {
  return raw.startsWith("media://") ? raw.slice("media://".length) : raw;
}

export function toCanvasAttachmentItem(
  rawID: string,
  ref?: AttachmentRefSummary,
): CanvasAttachmentItem {
  const id = normalizeAttachmentID(rawID);
  if (!ref) {
    return {
      id,
      name: id,
      ext: "",
      mimeType: "",
      size: 0,
      status: "missing",
      kind: "other",
      url: "",
    };
  }
  const rawName = ref.name || id;
  const rawExt = ref.ext || (rawName.includes(".") ? rawName.slice(rawName.lastIndexOf(".") + 1) : "");
  const ext = rawExt.replace(/^\./, "").toLowerCase();
  const status =
    ref.status === "missing"
      ? "missing"
      : ref.status === "failed"
        ? "failed"
        : ref.status === "pending"
          ? "pending"
          : "success";
  const mimeType = ref.mimeType ?? "";
  const kind = ref.kind || (mimeType.startsWith("image/") ? "image" : "other");
  return {
    id: ref.id || id,
    name: rawName,
    ext,
    mimeType,
    size: ref.size ?? 0,
    status,
    kind,
    url: ref.url || (status === "success" ? `/files/${encodeURIComponent(ref.id || id)}` : ""),
    thumbUrl: ref.thumbUrl,
  };
}
