import type { CanvasCellCoord, CanvasColumn, CanvasSelectionRect, RowDensity } from "./types";

export const ROW_HEIGHTS: Record<RowDensity, number> = {
  short: 34,
  medium: 56,
  tall: 84,
  extraTall: 112,
};

export const HEADER_HEIGHT = 34;
export const DEFAULT_GUTTER_WIDTH = 40;
export const MIN_COL_WIDTH = 80;
export const MAX_COL_WIDTH = 640;
export const MAX_FROZEN_COLS = 5;
export const RESIZE_HANDLE_HALF_WIDTH = 5;
export const FILL_HANDLE_SIZE = 10;

export interface VisibleRange {
  start: number;
  end: number;
}

export interface VisibleColumns {
  frozen: number[];
  scrollable: number[];
  scrollStart: number;
  scrollEnd: number;
}

export interface CellViewportRect {
  x: number;
  y: number;
  width: number;
  height: number;
  frozen: boolean;
}

export interface HitContext {
  hoveredRow: number | null;
  active: CanvasCellCoord | null;
  selectionRange: CanvasSelectionRect | null;
  hasConflict?: (rowID: string, fieldID: string) => boolean;
  getRowId: (rowIndex: number) => string | undefined;
}

export type HitTarget =
  | { kind: "empty" }
  | { kind: "header-resize"; colIndex: number; fieldId: string; frozen: boolean }
  | { kind: "header"; colIndex: number; fieldId: string; frozen: boolean }
  | { kind: "gutter"; rowIndex: number }
  | { kind: "fill-handle"; rowIndex: number; colIndex: number }
  | { kind: "conflict-badge"; rowIndex: number; colIndex: number; frozen: boolean }
  | { kind: "cell"; rowIndex: number; colIndex: number; frozen: boolean };

/**
 * O(1) row and prefix-sum column geometry manager with multi-column frozen panes
 * and complete hit testing for the production Canvas 2D table grid.
 */
export class CoordinateManager {
  private columns: readonly Pick<CanvasColumn, "id" | "kind" | "width" | "primary">[];
  private rowCount: number;
  private density: RowDensity;
  private frozenCount: number;
  private gutterWidth: number;
  private trailingWidth: number;
  private trailingHeight: number;
  private colOffsets: number[] = [];
  private totalWidthValue: number;
  private frozenStickyWidthValue: number;

  constructor(
    columns: readonly Pick<CanvasColumn, "id" | "kind" | "width" | "primary">[],
    rowCount: number,
    density: RowDensity = "short",
    frozenCount = 1,
    gutterWidth = DEFAULT_GUTTER_WIDTH,
    trailingWidth = 0,
    trailingHeight = 0,
  ) {
    this.columns = columns;
    this.rowCount = Math.max(0, rowCount);
    this.density = density;
    this.frozenCount = clampFrozen(frozenCount, columns.length);
    this.gutterWidth = gutterWidth;
    this.trailingWidth = Math.max(0, trailingWidth);
    this.trailingHeight = Math.max(0, trailingHeight);
    this.totalWidthValue = gutterWidth;
    this.frozenStickyWidthValue = gutterWidth;
    this.recomputeColumns();
  }

  public update(
    columns: readonly Pick<CanvasColumn, "id" | "kind" | "width" | "primary">[],
    rowCount: number,
    density: RowDensity,
    frozenCount: number,
    gutterWidth = this.gutterWidth,
    trailingWidth = this.trailingWidth,
    trailingHeight = this.trailingHeight,
  ): void {
    this.columns = columns;
    this.rowCount = Math.max(0, rowCount);
    this.density = density;
    this.frozenCount = clampFrozen(frozenCount, columns.length);
    this.gutterWidth = gutterWidth;
    this.trailingWidth = Math.max(0, trailingWidth);
    this.trailingHeight = Math.max(0, trailingHeight);
    this.recomputeColumns();
  }

  private recomputeColumns(): void {
    const offsets = new Array<number>(this.columns.length + 1);
    let cursor = this.gutterWidth;
    offsets[0] = cursor;
    for (let i = 0; i < this.columns.length; i++) {
      cursor += clampColWidth(this.columns[i].width);
      offsets[i + 1] = cursor;
    }
    this.colOffsets = offsets;
    this.totalWidthValue = cursor;
    this.frozenStickyWidthValue = offsets[this.frozenCount] ?? this.gutterWidth;
  }

  public getGutterWidth(): number {
    return this.gutterWidth;
  }

  public getFrozenViewportRight(): number {
    return this.frozenStickyWidthValue;
  }

  public getColStickyLeft(colIndex: number): number {
    return this.colOffsets[colIndex] ?? this.gutterWidth;
  }

  public getRowHeight(): number {
    return ROW_HEIGHTS[this.density];
  }

  public getDensity(): RowDensity {
    return this.density;
  }

  public getRowCount(): number {
    return this.rowCount;
  }

  public getColCount(): number {
    return this.columns.length;
  }

  public getFrozenCount(): number {
    return this.frozenCount;
  }

  public getFrozenWidth(): number {
    return this.frozenStickyWidthValue;
  }

  public getTotalWidth(): number {
    return this.totalWidthValue;
  }

  public getTotalHeight(): number {
    return HEADER_HEIGHT + this.rowCount * this.getRowHeight();
  }

  public getRowTop(rowIndex: number): number {
    return HEADER_HEIGHT + rowIndex * this.getRowHeight();
  }

  public getColLeft(colIndex: number): number {
    return this.colOffsets[colIndex] ?? this.gutterWidth;
  }

  public getColWidth(colIndex: number): number {
    const col = this.columns[colIndex];
    return col ? clampColWidth(col.width) : 0;
  }

  public getRowIndexAtContentY(contentY: number): number {
    if (contentY < HEADER_HEIGHT || this.rowCount === 0) return -1;
    const index = Math.floor((contentY - HEADER_HEIGHT) / this.getRowHeight());
    return index >= 0 && index < this.rowCount ? index : -1;
  }

  public getColIndexAtContentX(contentX: number): number {
    if (contentX < this.gutterWidth || this.columns.length === 0 || contentX >= this.totalWidthValue) return -1;
    let lo = 0;
    let hi = this.columns.length - 1;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      if (contentX < this.colOffsets[mid]) {
        hi = mid - 1;
      } else if (contentX >= this.colOffsets[mid + 1]) {
        lo = mid + 1;
      } else {
        return mid;
      }
    }
    return -1;
  }

  public clampScrollLeft(scrollLeft: number, viewportWidth?: number): number {
    if (!Number.isFinite(scrollLeft) || scrollLeft <= 0) return 0;
    const total = this.totalWidthValue + this.trailingWidth;
    const max = viewportWidth !== undefined && viewportWidth > 0 ? Math.max(0, total - viewportWidth) : Math.max(0, total);
    return Math.min(max, scrollLeft);
  }

  public clampScrollTop(scrollTop: number, viewportHeight?: number): number {
    if (!Number.isFinite(scrollTop) || scrollTop <= 0) return 0;
    const total = this.getTotalHeight() + this.trailingHeight;
    const max = viewportHeight !== undefined && viewportHeight > 0 ? Math.max(0, total - viewportHeight) : Math.max(0, total);
    return Math.min(max, scrollTop);
  }

  public getColIndexAtViewportX(x: number, scrollLeft: number): number {
    const sLeft = this.clampScrollLeft(scrollLeft);
    if (x < this.gutterWidth) return -1;
    if (x < this.frozenStickyWidthValue) {
      return this.getColIndexAtContentX(x);
    }
    return this.getColIndexAtContentX(x + sLeft);
  }

  public getVisibleRowRange(scrollTop: number, viewportHeight: number, overscan = 2): VisibleRange {
    if (this.rowCount === 0 || viewportHeight <= HEADER_HEIGHT) {
      return { start: 0, end: -1 };
    }
    const rowHeight = this.getRowHeight();
    const visibleBodyHeight = Math.max(0, viewportHeight - HEADER_HEIGHT);
    const sTop = this.clampScrollTop(scrollTop, viewportHeight);
    const rawStart = Math.floor(sTop / rowHeight);
    const rawEnd = Math.ceil((sTop + visibleBodyHeight) / rowHeight) - 1;
    const start = Math.max(0, Math.min(this.rowCount - 1, rawStart - overscan));
    const end = Math.min(this.rowCount - 1, Math.max(start, rawEnd + overscan));
    return { start, end };
  }

  public getVisibleColRange(scrollLeft: number, viewportWidth: number, overscan = 1): VisibleColumns {
    const frozen: number[] = [];
    for (let i = 0; i < this.frozenCount; i++) {
      frozen.push(i);
    }
    if (this.frozenCount >= this.columns.length) {
      return { frozen, scrollable: [], scrollStart: this.frozenCount, scrollEnd: this.frozenCount - 1 };
    }
    const sLeft = this.clampScrollLeft(scrollLeft, viewportWidth);
    const visibleLeft = this.frozenStickyWidthValue + sLeft;
    const visibleRight = sLeft + viewportWidth;
    let first = this.findFirstColAtOrAfter(visibleLeft, this.frozenCount);
    let last = this.findLastColBefore(visibleRight, this.frozenCount);
    if (first > last) {
      return { frozen, scrollable: [], scrollStart: first, scrollEnd: last };
    }
    first = Math.max(this.frozenCount, first - overscan);
    last = Math.min(this.columns.length - 1, last + overscan);
    const scrollable: number[] = [];
    for (let i = first; i <= last; i++) {
      scrollable.push(i);
    }
    return { frozen, scrollable, scrollStart: first, scrollEnd: last };
  }

  private findFirstColAtOrAfter(contentX: number, minCol: number): number {
    let lo = minCol;
    let hi = this.columns.length - 1;
    let ans = this.columns.length;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      if (this.colOffsets[mid + 1] > contentX) {
        ans = mid;
        hi = mid - 1;
      } else {
        lo = mid + 1;
      }
    }
    return ans;
  }

  private findLastColBefore(contentX: number, minCol: number): number {
    let lo = minCol;
    let hi = this.columns.length - 1;
    let ans = minCol - 1;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      if (this.colOffsets[mid] < contentX) {
        ans = mid;
        lo = mid + 1;
      } else {
        hi = mid - 1;
      }
    }
    return ans;
  }

  public getCellRect(rowIndex: number, colIndex: number, scrollLeft: number, scrollTop: number): CellViewportRect {
    const frozen = colIndex < this.frozenCount;
    const sLeft = this.clampScrollLeft(scrollLeft);
    const sTop = this.clampScrollTop(scrollTop);
    const x = frozen ? this.colOffsets[colIndex] : this.colOffsets[colIndex] - sLeft;
    const y = this.getRowTop(rowIndex) - sTop;
    return {
      x,
      y,
      width: this.getColWidth(colIndex),
      height: this.getRowHeight(),
      frozen,
    };
  }

  public getHeaderRect(colIndex: number, scrollLeft: number): CellViewportRect {
    const frozen = colIndex < this.frozenCount;
    const sLeft = this.clampScrollLeft(scrollLeft);
    const x = frozen ? this.colOffsets[colIndex] : this.colOffsets[colIndex] - sLeft;
    return {
      x,
      y: 0,
      width: this.getColWidth(colIndex),
      height: HEADER_HEIGHT,
      frozen,
    };
  }

  public getSelectionRectViewport(
    rect: CanvasSelectionRect,
    scrollLeft: number,
    scrollTop: number,
  ): { x: number; y: number; width: number; height: number } {
    const topLeft = this.getCellRect(rect.top, rect.left, scrollLeft, scrollTop);
    const bottomRight = this.getCellRect(rect.bottom, rect.right, scrollLeft, scrollTop);
    return {
      x: topLeft.x,
      y: topLeft.y,
      width: Math.max(0, bottomRight.x + bottomRight.width - topLeft.x),
      height: Math.max(0, bottomRight.y + bottomRight.height - topLeft.y),
    };
  }

  public hitTest(x: number, y: number, scrollLeft: number, scrollTop: number, ctx?: HitContext): HitTarget {
    if (x < 0 || y < 0) return { kind: "empty" };
    const sLeft = this.clampScrollLeft(scrollLeft);
    const sTop = this.clampScrollTop(scrollTop);

    if (y < HEADER_HEIGHT) {
      return this.hitTestHeader(x, sLeft);
    }

    if (ctx) {
      const handleHit = this.hitTestFillHandle(x, y, sLeft, sTop, ctx);
      if (handleHit) return handleHit;
    }

    const rowIndex = this.getRowIndexAtContentY(y + sTop);
    if (rowIndex < 0) return { kind: "empty" };

    if (x < this.gutterWidth) {
      return { kind: "gutter", rowIndex };
    }

    const frozen = x < this.frozenStickyWidthValue;
    const colIndex = frozen
      ? this.getColIndexAtContentX(x)
      : this.getColIndexAtContentX(x + sLeft);
    if (colIndex < 0) return { kind: "empty" };

    const col = this.columns[colIndex];
    const rect = this.getCellRect(rowIndex, colIndex, sLeft, sTop);
    const localX = x - rect.x;
    const localY = y - rect.y;

    if (ctx) {
      const rowId = ctx.getRowId(rowIndex);
      if (rowId && ctx.hasConflict?.(rowId, col.id)) {
        if (localX >= rect.width - 20 && localY <= 20) {
          return { kind: "conflict-badge", rowIndex, colIndex, frozen };
        }
      }
    }

    return { kind: "cell", rowIndex, colIndex, frozen };
  }

  private hitTestHeader(x: number, scrollLeft: number): HitTarget {
    const sLeft = Math.max(0, scrollLeft);
    if (x < this.gutterWidth) return { kind: "empty" };

    for (let i = 0; i < this.frozenCount; i++) {
      const rightEdge = this.colOffsets[i + 1];
      if (Math.abs(x - rightEdge) <= RESIZE_HANDLE_HALF_WIDTH) {
        return { kind: "header-resize", colIndex: i, fieldId: this.columns[i].id, frozen: true };
      }
    }

    if (x < this.frozenStickyWidthValue) {
      const colIndex = this.getColIndexAtContentX(x);
      if (colIndex >= 0) {
        return { kind: "header", colIndex, fieldId: this.columns[colIndex].id, frozen: true };
      }
      return { kind: "empty" };
    }

    const contentX = x + sLeft;
    const colIndex = this.getColIndexAtContentX(contentX);
    if (colIndex >= this.frozenCount) {
      const rightEdge = this.colOffsets[colIndex + 1];
      if (Math.abs(contentX - rightEdge) <= RESIZE_HANDLE_HALF_WIDTH) {
        return { kind: "header-resize", colIndex, fieldId: this.columns[colIndex].id, frozen: false };
      }
      const leftEdge = this.colOffsets[colIndex];
      if (colIndex > this.frozenCount && Math.abs(contentX - leftEdge) <= RESIZE_HANDLE_HALF_WIDTH) {
        const prev = colIndex - 1;
        return { kind: "header-resize", colIndex: prev, fieldId: this.columns[prev].id, frozen: false };
      }
      return { kind: "header", colIndex, fieldId: this.columns[colIndex].id, frozen: false };
    }

    const lastIdx = this.columns.length - 1;
    if (lastIdx >= this.frozenCount && Math.abs(contentX - this.colOffsets[lastIdx + 1]) <= RESIZE_HANDLE_HALF_WIDTH) {
      return { kind: "header-resize", colIndex: lastIdx, fieldId: this.columns[lastIdx].id, frozen: false };
    }

    return { kind: "empty" };
  }

  private hitTestFillHandle(
    x: number,
    y: number,
    scrollLeft: number,
    scrollTop: number,
    ctx: HitContext,
  ): HitTarget | null {
    const anchorRect: CanvasSelectionRect | null = ctx.selectionRange
      ? ctx.selectionRange
      : ctx.active
        ? {
            top: ctx.active.rowIndex,
            bottom: ctx.active.rowIndex,
            left: ctx.active.colIndex,
            right: ctx.active.colIndex,
          }
        : null;
    if (!anchorRect) return null;
    const brCell = this.getCellRect(anchorRect.bottom, anchorRect.right, scrollLeft, scrollTop);
    const handleX = brCell.x + brCell.width;
    const handleY = brCell.y + brCell.height;
    if (Math.abs(x - handleX) <= FILL_HANDLE_SIZE && Math.abs(y - handleY) <= FILL_HANDLE_SIZE) {
      return { kind: "fill-handle", rowIndex: anchorRect.bottom, colIndex: anchorRect.right };
    }
    return null;
  }
}

export function clampColWidth(width: number): number {
  return Math.max(MIN_COL_WIDTH, Math.min(MAX_COL_WIDTH, Math.round(width)));
}

export function clampFrozen(frozenCount: number, totalCols: number): number {
  return Math.max(0, Math.min(MAX_FROZEN_COLS, totalCols, Math.floor(frozenCount)));
}

export function reorderFieldIds(order: readonly string[], fromIndex: number, toIndex: number): string[] {
  if (
    fromIndex < 0 ||
    toIndex < 0 ||
    fromIndex >= order.length ||
    toIndex >= order.length ||
    fromIndex === toIndex
  ) {
    return [...order];
  }
  const next = [...order];
  const [moved] = next.splice(fromIndex, 1);
  next.splice(toIndex, 0, moved);
  return next;
}

export const ATTACHMENT_CELL_PAD_X = 8;
export const ATTACHMENT_THUMB_GAP = 6;
export const ATTACHMENT_OVERFLOW_RESERVE = 26;

export interface AttachmentThumbSlot {
  index: number;
  left: number;
  width: number;
  size: number;
}

export interface AttachmentThumbLayout {
  padX: number;
  gap: number;
  size: number;
  slots: AttachmentThumbSlot[];
  overflowCount: number;
  overflowLeft: number;
}

/**
 * Single source of truth for attachment thumbnail geometry shared by Canvas drawing,
 * transparent DOM hit buttons, and pointer coordinate hit-testing across all 4 row heights.
 */
export function computeAttachmentThumbLayout(
  rowHeight: number,
  cellWidth: number,
  count: number,
): AttachmentThumbLayout {
  const size = Math.max(16, Math.min(rowHeight - 8, 44));
  const slots: AttachmentThumbSlot[] = [];
  let cursorX = ATTACHMENT_CELL_PAD_X;
  let overflowCount = 0;
  for (let i = 0; i < count; i++) {
    const remainingAfter = count - i - 1;
    if (remainingAfter > 0 && cursorX + size > cellWidth - ATTACHMENT_OVERFLOW_RESERVE) {
      overflowCount = count - i;
      break;
    }
    if (cursorX + size > cellWidth - ATTACHMENT_CELL_PAD_X && i > 0) {
      overflowCount = count - i;
      break;
    }
    slots.push({ index: i, left: cursorX, width: size, size });
    cursorX += size + ATTACHMENT_THUMB_GAP;
  }
  return {
    padX: ATTACHMENT_CELL_PAD_X,
    gap: ATTACHMENT_THUMB_GAP,
    size,
    slots,
    overflowCount,
    overflowLeft: cursorX,
  };
}

export function hitTestAttachmentThumb(
  localX: number,
  rowHeight: number,
  cellWidth: number,
  count: number,
): number {
  const layout = computeAttachmentThumbLayout(rowHeight, cellWidth, count);
  for (const slot of layout.slots) {
    if (localX >= slot.left && localX < slot.left + slot.width) {
      return slot.index;
    }
  }
  return -1;
}
