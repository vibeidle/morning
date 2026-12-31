/**
 * Production Canvas 2D renderer for the Table Grid.
 *
 * SECURITY / TAINT INVARIANT:
 * Participant avatars (and object-storage 302 thumbnails) are loaded via HTMLImageElement
 * without crossOrigin so they bypass CSP `connect-src 'self'` and CORS preflights.
 * Drawing such images taints backCanvas and frontCanvas, which means grid canvases MUST NEVER
 * call getImageData, toDataURL, toBlob, or captureStream.
 */
import { avatarSrc } from "@/components/source-avatar";
import { avatarPalette, hueOf, initials } from "@/lib/utils";
import { resolveOptionColorIndex } from "@/lib/workspace-fields";
import { referenceKind } from "@/lib/workspace-rows";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt } from "@/locales/workspace";
import { auditKind, auditLabel, displayCellValue, displayedValue, optionKind, optionValue } from "../cell-surface";
import { referenceCaptions, referenceIDs } from "../references";
import { getSearchHighlightRanges, isFullTextSearchField } from "../search-matches";
import type { BitmapLRU } from "./bitmap-lru";
import { computeAttachmentThumbLayout, HEADER_HEIGHT, type CoordinateManager } from "./coordinate-manager";
import {
  toCanvasAttachmentItem,
  type CanvasColumn,
  type CanvasGridVisualState,
  type CanvasSelectionRect,
} from "./types";

export interface CanvasPalette {
  isDark: boolean;
  background: string;
  foreground: string;
  muted: string;
  mutedForeground: string;
  gridLine: string;
  headerBg: string;
  hoverBg: string;
  primary: string;
  primaryForeground: string;
  cellSelected: string;
  cellRange: string;
  destructive: string;
  destructiveSoft: string;
  warning: string;
  border: string;
  searchMatchBg: string;
  searchMatchActiveBg: string;
  searchTermBg: string;
  searchMatchActiveBorder: string;
  options: Array<{ bg: string; fg: string }>;
}

export function readCanvasPalette(element: HTMLElement | null): CanvasPalette {
  const root = typeof document !== "undefined" ? document.documentElement : null;
  const target = element ?? root;
  const style = target && typeof getComputedStyle === "function" ? getComputedStyle(target) : null;
  const read = (name: string, fallback: string) => {
    const val = style?.getPropertyValue(name).trim();
    return val || fallback;
  };
  const isDark = Boolean(
    target?.classList?.contains("dark") ||
      root?.classList?.contains("dark") ||
      root?.getAttribute("data-theme") === "dark",
  );
  const options: Array<{ bg: string; fg: string }> = [];
  for (let i = 0; i < 10; i++) {
    options.push({
      bg: read(`--option-${i}-bg`, "rgb(236 236 234)"),
      fg: read(`--option-${i}-fg`, "rgb(61 59 55)"),
    });
  }
  return {
    isDark,
    background: read("--background", "rgb(255 255 255)"),
    foreground: read("--foreground", "rgb(28 28 33)"),
    muted: read("--muted", "rgb(241 241 244)"),
    mutedForeground: read("--muted-foreground", "rgb(99 99 107)"),
    gridLine: read("--grid-line", "rgb(236 236 239)"),
    headerBg: read("--background", "rgb(255 255 255)"),
    hoverBg: read("--grid-row-hover", "rgb(28 28 33 / 0.04)"),
    primary: read("--primary", isDark ? "rgb(237 237 241)" : "rgb(28 28 33)"),
    primaryForeground: read("--primary-foreground", isDark ? "rgb(24 24 27)" : "rgb(255 255 255)"),
    cellSelected: read("--cell-selected", isDark ? "rgb(237 237 241 / 0.08)" : "rgb(28 28 33 / 0.06)"),
    cellRange: read("--cell-range", isDark ? "rgb(237 237 241 / 0.16)" : "rgb(28 28 33 / 0.12)"),
    destructive: read("--destructive", "rgb(209 59 59)"),
    destructiveSoft: read("--destructive-soft", "rgb(251 233 231)"),
    warning: read("--warning", "rgb(217 119 6)"),
    border: read("--border", "rgb(229 229 234)"),
    searchMatchBg: isDark ? "rgba(245, 158, 11, 0.22)" : "rgba(245, 158, 11, 0.16)",
    searchMatchActiveBg: isDark ? "rgba(245, 158, 11, 0.30)" : "rgba(245, 158, 11, 0.24)",
    searchTermBg: isDark ? "rgba(245, 158, 11, 0.50)" : "rgba(251, 191, 36, 0.55)",
    searchMatchActiveBorder: isDark ? "rgb(251 191 36)" : "rgb(217 119 6)",
    options,
  };
}

export interface CanvasRenderParams {
  frontCanvas: HTMLCanvasElement;
  backCanvas: HTMLCanvasElement;
  width: number;
  height: number;
  dpr: number;
  scrollLeft: number;
  scrollTop: number;
  coordManager: CoordinateManager;
  columns: readonly CanvasColumn[];
  visual: CanvasGridVisualState;
  palette: CanvasPalette;
  bitmapLru: BitmapLRU;
  selectionOnly?: boolean;
}

const FONT_UI = "13px -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif";
const FONT_HEADER = "500 12.5px -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif";
const FONT_PILL = "500 11.5px -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif";
const FONT_AVATAR = "600 9.5px -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif";
const FONT_SMALL = "600 10.5px -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif";
const FONT_NUM = "500 13px ui-monospace, SFMono-Regular, Menlo, monospace";
const FONT_ROW_NUM = "400 11.5px ui-monospace, SFMono-Regular, Menlo, monospace";
const FONT_ROW_NUM_SELECTED = "500 11.5px ui-monospace, SFMono-Regular, Menlo, monospace";

export const TALL_ROW_THRESHOLD = 34;
export const TALL_ROW_TOP_BASELINE = 17;
export const MULTILINE_LINE_HEIGHT = 18;
export const TEXT_MEASURE_LRU_CAP = 4096;

interface TruncateEntry {
  text: string;
  width: number;
}

interface FontTracker {
  font: string;
}

function setFontIfChanged(ctx: CanvasRenderingContext2D, tracker: FontTracker, font: string): void {
  if (tracker.font !== font) {
    ctx.font = font;
    tracker.font = font;
  }
}

function saveWithFont(ctx: CanvasRenderingContext2D, tracker: FontTracker): string {
  ctx.save();
  return tracker.font;
}

function restoreWithFont(ctx: CanvasRenderingContext2D, tracker: FontTracker, savedFont: string): void {
  ctx.restore();
  tracker.font = savedFont;
}

function isAsciiOnly(text: string): boolean {
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) > 127) return false;
  }
  return true;
}

function isWideOrBreakableChar(code: number): boolean {
  return (
    code >= 0x2e80 ||
    code === 0x20 ||
    code === 0x09 ||
    code === 0x2d ||
    code === 0x2f
  );
}

/**
 * Bounded 4096-entry LRU cache for Canvas 2D text width measurements, truncated strings,
 * and multi-line wrapped lines.
 */
export class TextMeasureCache {
  private readonly cap: number;
  private readonly widths = new Map<string, number>();
  private readonly truncated = new Map<string, TruncateEntry>();
  private readonly wrapped = new Map<string, string[]>();

  constructor(cap = TEXT_MEASURE_LRU_CAP) {
    this.cap = cap;
  }

  public measureWidth(ctx: CanvasRenderingContext2D, font: string, text: string): number {
    if (!text) return 0;
    const key = `${font}\0${text}`;
    const hit = this.widths.get(key);
    if (hit !== undefined) {
      this.widths.delete(key);
      this.widths.set(key, hit);
      return hit;
    }
    const width = ctx.measureText(text).width;
    this.widths.set(key, width);
    if (this.widths.size > this.cap) {
      const oldest = this.widths.keys().next().value;
      if (oldest !== undefined) this.widths.delete(oldest);
    }
    return width;
  }

  public truncate(
    ctx: CanvasRenderingContext2D,
    font: string,
    text: string,
    maxWidth: number,
    needExactWidth = false,
  ): TruncateEntry {
    if (maxWidth <= 8 || !text) return { text: "", width: 0 };
    if (!needExactWidth) {
      const upperBound = text.length * (isAsciiOnly(text) ? 8.5 : 14);
      if (upperBound <= maxWidth) {
        return { text, width: upperBound };
      }
    }

    const bucket = Math.floor(maxWidth / 4) * 4;
    const key = `${font}\0${bucket}\0${text}`;
    const hit = this.truncated.get(key);
    if (hit !== undefined) {
      this.truncated.delete(key);
      this.truncated.set(key, hit);
      return hit;
    }

    const fullW = this.measureWidth(ctx, font, text);
    let result: TruncateEntry;
    if (fullW <= maxWidth) {
      result = { text, width: fullW };
    } else {
      const ellipsis = "…";
      const ellipsisW = this.measureWidth(ctx, font, ellipsis);
      const targetW = Math.max(0, maxWidth - ellipsisW);
      let est = Math.max(1, Math.min(text.length - 1, Math.floor((text.length * targetW) / Math.max(1, fullW))));
      let estW = this.measureWidth(ctx, font, text.slice(0, est));
      if (estW <= targetW) {
        while (est < text.length - 1 && this.measureWidth(ctx, font, text.slice(0, est + 1)) <= targetW) {
          est += 1;
        }
      } else {
        while (est > 0 && estW > targetW) {
          est -= 1;
          estW = this.measureWidth(ctx, font, text.slice(0, est));
        }
      }
      const clipped = est > 0 ? text.slice(0, est) + ellipsis : ellipsis;
      result = { text: clipped, width: needExactWidth ? this.measureWidth(ctx, font, clipped) : maxWidth };
    }

    this.truncated.set(key, result);
    if (this.truncated.size > this.cap) {
      const oldest = this.truncated.keys().next().value;
      if (oldest !== undefined) this.truncated.delete(oldest);
    }
    return result;
  }

  public wrapLines(
    ctx: CanvasRenderingContext2D,
    font: string,
    text: string,
    maxWidth: number,
    maxLines: number,
  ): string[] {
    if (maxWidth <= 8 || maxLines <= 0 || !text) return [];
    if (maxLines === 1) {
      const single = text.includes("\n") ? text.replace(/\r?\n/g, " ") : text;
      const clipped = this.truncate(ctx, font, single, maxWidth, false);
      return clipped.text ? [clipped.text] : [];
    }

    const bucket = Math.floor(maxWidth / 4) * 4;
    const key = `${font}\0${bucket}\0${maxLines}\0${text}`;
    const hit = this.wrapped.get(key);
    if (hit !== undefined) {
      this.wrapped.delete(key);
      this.wrapped.set(key, hit);
      return hit;
    }

    const paragraphs = text.split(/\r\n?|\n/);
    const lines: string[] = [];

    for (let pIdx = 0; pIdx < paragraphs.length; pIdx++) {
      let remaining = paragraphs[pIdx];
      if (!remaining) {
        if (lines.length < maxLines) {
          lines.push("");
        }
        continue;
      }

      while (remaining.length > 0 && lines.length < maxLines) {
        const isLastLine = lines.length === maxLines - 1;
        const hasMoreParagraphs = pIdx < paragraphs.length - 1;
        if (this.measureWidth(ctx, font, remaining) <= maxWidth) {
          if (isLastLine && hasMoreParagraphs) {
            const appended = this.truncate(ctx, font, `${remaining}…`, maxWidth, false).text;
            lines.push(appended || "…");
          } else {
            lines.push(remaining);
          }
          remaining = "";
          break;
        }

        if (isLastLine) {
          lines.push(this.truncate(ctx, font, remaining, maxWidth, false).text);
          remaining = "";
          break;
        }

        let lo = 1;
        let hi = remaining.length;
        let fit = 1;
        while (lo <= hi) {
          const mid = (lo + hi) >> 1;
          if (this.measureWidth(ctx, font, remaining.slice(0, mid)) <= maxWidth) {
            fit = mid;
            lo = mid + 1;
          } else {
            hi = mid - 1;
          }
        }

        let breakAt = fit;
        if (fit < remaining.length && !isWideOrBreakableChar(remaining.charCodeAt(fit))) {
          for (let back = fit; back > Math.max(1, fit - 16); back--) {
            const ch = remaining.charCodeAt(back - 1);
            if (ch === 0x20 || ch === 0x09 || ch === 0x2d || ch === 0x2f || ch >= 0x2e80) {
              breakAt = back;
              break;
            }
          }
        }

        lines.push(remaining.slice(0, breakAt).trimEnd());
        remaining = remaining.slice(breakAt).replace(/^[ \t]+/, "");
      }

      if (lines.length >= maxLines) break;
    }

    this.wrapped.set(key, lines);
    if (this.wrapped.size > this.cap) {
      const oldest = this.wrapped.keys().next().value;
      if (oldest !== undefined) this.wrapped.delete(oldest);
    }
    return lines;
  }

  public size(): number {
    return this.widths.size + this.truncated.size + this.wrapped.size;
  }

  public clear(): void {
    this.widths.clear();
    this.truncated.clear();
    this.wrapped.clear();
  }
}

const sharedTextCache = new TextMeasureCache();

function drawRoundedRect(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  w: number,
  h: number,
  radius: number,
): void {
  const r = Math.min(radius, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + r, y);
  ctx.arcTo(x + w, y, x + w, y + h, r);
  ctx.arcTo(x + w, y + h, x, y + h, r);
  ctx.arcTo(x, y + h, x, y, r);
  ctx.arcTo(x, y, x + w, y, r);
  ctx.closePath();
}

/**
 * Double-buffered DPR-aware Canvas 2D renderer for the production Table Grid:
 * - backCanvas caches base grid cells, headers, and frozen panes
 * - frontCanvas composites backCanvas + lightweight selection/fill-handle/drop-target overlays
 */
export function renderCanvasGrid(params: CanvasRenderParams): number {
  const started = typeof performance !== "undefined" ? performance.now() : 0;
  const {
    frontCanvas,
    backCanvas,
    width,
    height,
    dpr,
    scrollLeft: rawScrollLeft,
    scrollTop: rawScrollTop,
    coordManager,
    columns,
    visual,
    palette,
    bitmapLru,
    selectionOnly = false,
  } = params;

  if (width <= 0 || height <= 0) return 0;
  if (typeof navigator !== "undefined" && /jsdom/i.test(navigator.userAgent)) return 0;

  const clampedLeft = coordManager.clampScrollLeft(rawScrollLeft, width);
  const clampedTop = coordManager.clampScrollTop(rawScrollTop, height);
  const scrollLeft = Math.round(clampedLeft * dpr) / dpr;
  const scrollTop = Math.round(clampedTop * dpr) / dpr;

  const pixelW = Math.max(1, Math.round(width * dpr));
  const pixelH = Math.max(1, Math.round(height * dpr));
  const needsResize =
    backCanvas.width !== pixelW ||
    backCanvas.height !== pixelH ||
    frontCanvas.width !== pixelW ||
    frontCanvas.height !== pixelH;

  if (needsResize) {
    backCanvas.width = pixelW;
    backCanvas.height = pixelH;
    frontCanvas.width = pixelW;
    frontCanvas.height = pixelH;
  }

  const backCtx = backCanvas.getContext("2d", { alpha: false });
  const frontCtx = frontCanvas.getContext("2d", { alpha: false });
  if (!backCtx || !frontCtx) return 0;

  const frozenRight = coordManager.getFrozenViewportRight();
  const gutterWidth = coordManager.getGutterWidth();

  if (!selectionOnly || needsResize) {
    const tracker: FontTracker = { font: "" };
    backCtx.save();
    backCtx.setTransform(dpr, 0, 0, dpr, 0, 0);
    backCtx.textBaseline = "middle";
    backCtx.textAlign = "left";
    backCtx.fillStyle = palette.background;
    backCtx.fillRect(0, 0, width, height);

    const rowRange = coordManager.getVisibleRowRange(scrollTop, height, 0);
    const colRange = coordManager.getVisibleColRange(scrollLeft, width, 0);
    const rowHeight = coordManager.getRowHeight();

    backCtx.save();
    backCtx.beginPath();
    backCtx.rect(frozenRight, HEADER_HEIGHT, Math.max(0, width - frozenRight), Math.max(0, height - HEADER_HEIGHT));
    backCtx.clip();
    drawPaneCells(
      backCtx,
      tracker,
      colRange.scrollable,
      rowRange.start,
      rowRange.end,
      scrollLeft,
      scrollTop,
      rowHeight,
      coordManager,
      columns,
      visual,
      palette,
      bitmapLru,
    );
    backCtx.restore();

    backCtx.save();
    backCtx.beginPath();
    backCtx.rect(frozenRight, 0, Math.max(0, width - frozenRight), HEADER_HEIGHT);
    backCtx.clip();
    drawHeaderBackground(backCtx, colRange.scrollable, scrollLeft, coordManager, palette);
    backCtx.restore();

    backCtx.save();
    backCtx.beginPath();
    backCtx.rect(0, HEADER_HEIGHT, frozenRight, Math.max(0, height - HEADER_HEIGHT));
    backCtx.clip();
    backCtx.fillStyle = palette.background;
    backCtx.fillRect(0, HEADER_HEIGHT, frozenRight, Math.max(0, height - HEADER_HEIGHT));
    drawGutterBackground(
      backCtx,
      tracker,
      rowRange.start,
      rowRange.end,
      scrollTop,
      rowHeight,
      gutterWidth,
      coordManager,
      visual,
      palette,
    );
    drawPaneCells(
      backCtx,
      tracker,
      colRange.frozen,
      rowRange.start,
      rowRange.end,
      scrollLeft,
      scrollTop,
      rowHeight,
      coordManager,
      columns,
      visual,
      palette,
      bitmapLru,
    );
    backCtx.restore();

    backCtx.save();
    backCtx.beginPath();
    backCtx.rect(0, 0, frozenRight, HEADER_HEIGHT);
    backCtx.clip();
    backCtx.fillStyle = palette.headerBg;
    backCtx.fillRect(0, 0, gutterWidth, HEADER_HEIGHT);
    backCtx.strokeStyle = palette.gridLine;
    backCtx.lineWidth = 1;
    backCtx.beginPath();
    const headerBottomY = Math.floor(HEADER_HEIGHT) - 0.5;
    const gutterRightX = Math.floor(gutterWidth) - 0.5;
    backCtx.moveTo(0, headerBottomY);
    backCtx.lineTo(gutterWidth, headerBottomY);
    backCtx.moveTo(gutterRightX, 0);
    backCtx.lineTo(gutterRightX, HEADER_HEIGHT);
    backCtx.stroke();
    drawHeaderBackground(backCtx, colRange.frozen, scrollLeft, coordManager, palette);
    backCtx.restore();

    const contentBottom = Math.min(height, Math.max(HEADER_HEIGHT, coordManager.getTotalHeight() - scrollTop));
    if (coordManager.getFrozenCount() > 0 && scrollLeft > 0) {
      const grad = backCtx.createLinearGradient(frozenRight, 0, frozenRight + 10, 0);
      grad.addColorStop(0, palette.isDark ? "rgba(0, 0, 0, 0.36)" : "rgba(0, 0, 0, 0.14)");
      grad.addColorStop(1, "rgba(0, 0, 0, 0)");
      backCtx.fillStyle = grad;
      backCtx.fillRect(frozenRight, 0, 10, contentBottom);
    }

    if (coordManager.getFrozenCount() > 0) {
      backCtx.strokeStyle = palette.border;
      backCtx.lineWidth = 1;
      backCtx.beginPath();
      backCtx.moveTo(Math.floor(frozenRight) - 0.5, 0);
      backCtx.lineTo(Math.floor(frozenRight) - 0.5, contentBottom);
      backCtx.stroke();
    }

    backCtx.restore();
  }

  frontCtx.save();
  frontCtx.setTransform(1, 0, 0, 1, 0, 0);
  frontCtx.drawImage(backCanvas, 0, 0);
  frontCtx.setTransform(dpr, 0, 0, dpr, 0, 0);

  frontCtx.save();
  frontCtx.beginPath();
  frontCtx.rect(frozenRight, HEADER_HEIGHT, Math.max(0, width - frozenRight), Math.max(0, height - HEADER_HEIGHT));
  frontCtx.clip();
  drawSelectionOverlay(frontCtx, coordManager, visual, scrollLeft, scrollTop, palette, false);
  frontCtx.restore();

  frontCtx.save();
  frontCtx.beginPath();
  frontCtx.rect(0, HEADER_HEIGHT, frozenRight, Math.max(0, height - HEADER_HEIGHT));
  frontCtx.clip();
  drawSelectionOverlay(frontCtx, coordManager, visual, scrollLeft, scrollTop, palette, true, height);
  frontCtx.restore();

  frontCtx.restore();
  return typeof performance !== "undefined" ? performance.now() - started : 0;
}

function drawHeaderBackground(
  ctx: CanvasRenderingContext2D,
  colIndices: readonly number[],
  scrollLeft: number,
  coordManager: CoordinateManager,
  palette: CanvasPalette,
): void {
  if (colIndices.length === 0) return;
  const firstRect = coordManager.getHeaderRect(colIndices[0], scrollLeft);
  const lastRect = coordManager.getHeaderRect(colIndices[colIndices.length - 1], scrollLeft);
  const spanWidth = lastRect.x + lastRect.width - firstRect.x;

  ctx.fillStyle = palette.headerBg;
  ctx.fillRect(firstRect.x, 0, spanWidth, HEADER_HEIGHT);

  ctx.strokeStyle = palette.gridLine;
  ctx.lineWidth = 1;
  ctx.beginPath();
  const bottomY = Math.floor(HEADER_HEIGHT) - 0.5;
  ctx.moveTo(firstRect.x, bottomY);
  ctx.lineTo(firstRect.x + spanWidth, bottomY);
  for (const colIndex of colIndices) {
    const rect = coordManager.getHeaderRect(colIndex, scrollLeft);
    const rx = Math.floor(rect.x + rect.width) - 0.5;
    ctx.moveTo(rx, 0);
    ctx.lineTo(rx, HEADER_HEIGHT);
  }
  ctx.stroke();
}

function drawGutterBackground(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  startRow: number,
  endRow: number,
  scrollTop: number,
  rowHeight: number,
  gutterWidth: number,
  coordManager: CoordinateManager,
  visual: CanvasGridVisualState,
  palette: CanvasPalette,
): void {
  if (startRow > endRow) return;
  const paneTop = coordManager.getRowTop(startRow) - scrollTop;
  const paneBottom = coordManager.getRowTop(endRow) - scrollTop + rowHeight;
  const isTall = rowHeight > TALL_ROW_THRESHOLD;

  for (let rowIndex = startRow; rowIndex <= endRow; rowIndex++) {
    const rowData = visual.getRowData(rowIndex);
    const y = coordManager.getRowTop(rowIndex) - scrollTop;
    const isHovered = visual.hoveredRow === rowIndex;

    if (isHovered) {
      ctx.fillStyle = palette.hoverBg;
      ctx.fillRect(0, y, gutterWidth, rowHeight);
    }

    if (rowData) {
      const savedFont = saveWithFont(ctx, tracker);
      try {
        ctx.globalAlpha = 0.65;
        ctx.fillStyle = palette.mutedForeground;
        setFontIfChanged(ctx, tracker, FONT_ROW_NUM);
        ctx.textAlign = "center";
        const labelX = isHovered ? (gutterWidth - 16) / 2 : gutterWidth / 2;
        const labelY = isTall ? y + TALL_ROW_TOP_BASELINE : y + rowHeight / 2;
        ctx.fillText(String(rowIndex + 1), labelX, labelY);
        ctx.textAlign = "left";
      } finally {
        restoreWithFont(ctx, tracker, savedFont);
      }
    }
  }

  ctx.strokeStyle = palette.gridLine;
  ctx.lineWidth = 1;
  ctx.beginPath();
  const rightX = Math.floor(gutterWidth) - 0.5;
  ctx.moveTo(rightX, paneTop);
  ctx.lineTo(rightX, paneBottom);
  for (let rowIndex = startRow; rowIndex <= endRow; rowIndex++) {
    const hy = Math.floor(coordManager.getRowTop(rowIndex) - scrollTop + rowHeight) - 0.5;
    ctx.moveTo(0, hy);
    ctx.lineTo(gutterWidth, hy);
  }
  ctx.stroke();
}

function drawPaneCells(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  colIndices: readonly number[],
  startRow: number,
  endRow: number,
  scrollLeft: number,
  scrollTop: number,
  rowHeight: number,
  coordManager: CoordinateManager,
  columns: readonly CanvasColumn[],
  visual: CanvasGridVisualState,
  palette: CanvasPalette,
  bitmapLru: BitmapLRU,
): void {
  if (colIndices.length === 0 || startRow > endRow) return;

  const colRects = new Array<{ colIndex: number; col: CanvasColumn; x: number; width: number }>(colIndices.length);
  for (let i = 0; i < colIndices.length; i++) {
    const colIndex = colIndices[i];
    const col = columns[colIndex];
    const headerRect = coordManager.getHeaderRect(colIndex, scrollLeft);
    colRects[i] = { colIndex, col, x: headerRect.x, width: headerRect.width };
  }

  const paneLeft = colRects[0].x;
  const lastCol = colRects[colRects.length - 1];
  const paneRight = lastCol.x + lastCol.width;
  const paneTop = coordManager.getRowTop(startRow) - scrollTop;
  const paneBottom = coordManager.getRowTop(endRow) - scrollTop + rowHeight;

  for (let rowIndex = startRow; rowIndex <= endRow; rowIndex++) {
    const rowData = visual.getRowData(rowIndex);
    const y = coordManager.getRowTop(rowIndex) - scrollTop;
    if (!rowData) {
      ctx.fillStyle = palette.muted;
      drawRoundedRect(ctx, paneLeft + 10, y + (rowHeight - 10) / 2, Math.min(180, paneRight - paneLeft - 20), 10, 4);
      ctx.fill();
      continue;
    }

    const isHovered = visual.hoveredRow === rowIndex;
    if (isHovered) {
      ctx.fillStyle = palette.hoverBg;
      ctx.fillRect(paneLeft, y, paneRight - paneLeft, rowHeight);
    }

    for (let i = 0; i < colRects.length; i++) {
      const { colIndex, col, x, width } = colRects[i];
      if (!col) continue;
      const isSearchMatch = Boolean(visual.searchMatchKeys?.has(`${rowIndex}:${colIndex}`));
      if (isSearchMatch) {
        ctx.fillStyle = palette.searchMatchBg;
        ctx.fillRect(x, y, width, rowHeight);
      }
      const pending = visual.getPending(rowData.row.rowID, col.id);
      const value = displayedValue(col.field, rowData.row.values[col.id], pending);
      const isTitle = col.id === visual.titleID;
      const untitled = isTitle && !!visual.primaryIsNull && !value;
      drawCellContent(
        ctx,
        tracker,
        col,
        value,
        x,
        y,
        width,
        rowHeight,
        visual,
        palette,
        bitmapLru,
        isHovered,
        untitled,
        isSearchMatch ? visual.searchQuery : undefined,
      );

      if (pending?.state === "conflict") {
        drawConflictBadge(ctx, tracker, x + width, y, palette);
      } else if (pending?.state === "unknown") {
        ctx.fillStyle = palette.destructive;
        ctx.fillRect(x, y, 2.5, rowHeight);
      } else if (pending?.state === "writing") {
        ctx.fillStyle = palette.primary;
        ctx.beginPath();
        ctx.arc(x + width - 6, y + 6, 3, 0, Math.PI * 2);
        ctx.fill();
      } else if (pending?.state === "rejected") {
        ctx.strokeStyle = palette.destructive;
        ctx.lineWidth = 1;
        ctx.strokeRect(x + 0.5, y + 0.5, width - 1, rowHeight - 1);
      }
    }
  }

  ctx.strokeStyle = palette.gridLine;
  ctx.lineWidth = 1;
  ctx.beginPath();
  for (let i = 0; i < colRects.length; i++) {
    const vx = Math.floor(colRects[i].x + colRects[i].width) - 0.5;
    ctx.moveTo(vx, paneTop);
    ctx.lineTo(vx, paneBottom);
  }
  for (let rowIndex = startRow; rowIndex <= endRow; rowIndex++) {
    const hy = Math.floor(coordManager.getRowTop(rowIndex) - scrollTop + rowHeight) - 0.5;
    ctx.moveTo(paneLeft, hy);
    ctx.lineTo(paneRight, hy);
  }
  ctx.stroke();
}

function drawCellContent(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  col: CanvasColumn,
  value: unknown,
  x: number,
  y: number,
  w: number,
  h: number,
  visual: CanvasGridVisualState,
  palette: CanvasPalette,
  bitmapLru: BitmapLRU,
  isHovered: boolean,
  untitled: boolean,
  searchTerm?: string,
): void {
  const { field } = col;
  const padX = 8;
  const isTall = h > TALL_ROW_THRESHOLD;
  const baselineY = isTall ? y + TALL_ROW_TOP_BASELINE : y + h / 2;
  const reserveRight =
    col.primary && isHovered
      ? 58
      : field.kind === "message" && isHovered
        ? 28
        : 0;
  const availW = Math.max(0, w - padX * 2 - reserveRight);

  if (optionKind(field)) {
    const ids = optionValue(field, value);
    const maxPillRows = isTall ? Math.max(1, Math.floor((h - 10) / 24)) : 1;
    const gap = 5;
    const rightLimit = x + padX + availW;
    const minOptionW = 34;
    let rowIdx = 0;
    let cursorX = x + padX;
    const savedFont = saveWithFont(ctx, tracker);
    ctx.beginPath();
    ctx.rect(x, y, Math.max(0, w - 1), Math.max(0, h - 1));
    ctx.clip();
    try {
      for (let i = 0; i < ids.length; i++) {
        const optIndex = field.config.options?.findIndex((item) => item.id === ids[i]) ?? -1;
        const opt = optIndex >= 0 ? field.config.options![optIndex] : undefined;
        const label = opt?.name ?? visual.refs.options?.[ids[i]]?.name ?? ids[i];
        const colorIdx = resolveOptionColorIndex(opt ?? { id: ids[i], name: label }, optIndex >= 0 ? optIndex : undefined);
        const chipColors = palette.options[colorIdx % palette.options.length];

        setFontIfChanged(ctx, tracker, FONT_PILL);
        const neededW = sharedTextCache.measureWidth(ctx, FONT_PILL, label) + 14;
        let remaining = rightLimit - cursorX;

        if (cursorX > x + padX && neededW > remaining && rowIdx + 1 < maxPillRows) {
          rowIdx += 1;
          cursorX = x + padX;
          remaining = availW;
        }

        const pillCenterY = isTall ? baselineY + rowIdx * 24 : baselineY;
        const isLastRow = rowIdx === maxPillRows - 1;
        const hasMoreAfter = i < ids.length - 1;

        if (isLastRow && hasMoreAfter) {
          const overflowAfterW = measureOptionOverflowWidth(ctx, tracker, ids.length - i - 1);
          const maxForItem = remaining - overflowAfterW - gap;
          if (maxForItem < minOptionW) {
            drawOptionPill(
              ctx,
              tracker,
              `+${ids.length - i}`,
              cursorX,
              pillCenterY,
              Math.max(0, remaining),
              palette.muted,
              palette.mutedForeground,
            );
            break;
          }
          const drawnW = drawOptionPill(
            ctx,
            tracker,
            label,
            cursorX,
            pillCenterY,
            Math.min(remaining, maxForItem),
            chipColors.bg,
            chipColors.fg,
          );
          if (drawnW <= 0) {
            drawOptionPill(
              ctx,
              tracker,
              `+${ids.length - i}`,
              cursorX,
              pillCenterY,
              Math.max(0, remaining),
              palette.muted,
              palette.mutedForeground,
            );
            break;
          }
          cursorX += drawnW + gap;
        } else {
          if (isLastRow && i > 0 && remaining < minOptionW) {
            drawOptionPill(
              ctx,
              tracker,
              `+${ids.length - i}`,
              cursorX,
              pillCenterY,
              Math.max(0, remaining),
              palette.muted,
              palette.mutedForeground,
            );
            break;
          }
          const drawnW = drawOptionPill(
            ctx,
            tracker,
            label,
            cursorX,
            pillCenterY,
            Math.max(0, remaining),
            chipColors.bg,
            chipColors.fg,
          );
          cursorX += drawnW + gap;
        }
      }
    } finally {
      restoreWithFont(ctx, tracker, savedFont);
    }
    return;
  }

  if (field.kind === "attachment") {
    const rawIds = Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === "string") : [];
    const layout = computeAttachmentThumbLayout(h, w, rawIds.length);
    const thumbSize = layout.size;
    const thumbY = isTall ? Math.round(y + 6) : Math.round(y + (h - thumbSize) / 2);
    for (const slot of layout.slots) {
      const drawX = x + slot.left;
      const item = toCanvasAttachmentItem(rawIds[slot.index], visual.refs.attachments?.[rawIds[slot.index]]);
      const entry = bitmapLru.getOrLoad(item);
      drawRoundedRect(ctx, drawX, thumbY, thumbSize, thumbSize, 4);
      if (entry?.state === "ready") {
        ctx.save();
        ctx.clip();
        ctx.drawImage(entry.bitmap as unknown as CanvasImageSource, drawX, thumbY, thumbSize, thumbSize);
        ctx.restore();
        ctx.strokeStyle = palette.border;
        ctx.lineWidth = 0.75;
        drawRoundedRect(ctx, drawX, thumbY, thumbSize, thumbSize, 4);
        ctx.stroke();
      } else {
        ctx.fillStyle = entry?.reason === "oversized" ? palette.destructiveSoft : palette.muted;
        ctx.fill();
        ctx.fillStyle =
          entry?.reason === "oversized"
            ? palette.destructive
            : entry?.reason === "missing"
              ? palette.mutedForeground
              : palette.foreground;
        setFontIfChanged(ctx, tracker, FONT_SMALL);
        ctx.textAlign = "center";
        ctx.fillText(entry ? entry.label : "…", drawX + thumbSize / 2, thumbY + thumbSize / 2);
        ctx.textAlign = "left";
      }
    }
    if (layout.overflowCount > 0) {
      drawOptionPill(
        ctx,
        tracker,
        `+${layout.overflowCount}`,
        x + layout.overflowLeft,
        thumbY + thumbSize / 2,
        32,
        palette.muted,
        palette.mutedForeground,
      );
    }
    return;
  }

  if (referenceKind(field.kind)) {
    const ids = referenceIDs(field, value);
    const captions = referenceCaptions(field, ids, visual.refs);
    const maxPillRows = isTall ? Math.max(1, Math.floor((h - 10) / 26)) : 1;
    const gap = 5;
    const rightLimit = x + padX + availW;
    let rowIdx = 0;
    let cursorX = x + padX;

    const savedFont = saveWithFont(ctx, tracker);
    ctx.beginPath();
    ctx.rect(x, y, Math.max(0, w - 1), Math.max(0, h - 1));
    ctx.clip();
    try {
      if (field.kind === "identity") {
        const minIdentityW = 52;
        for (let i = 0; i < captions.length; i++) {
          const cap = captions[i];
          const label = cap.unavailable ? wt("ReferenceUnavailable") : cap.name || cap.id;
          const identityRef = visual.refs.identities?.[cap.id];
          const url = avatarSrc(identityRef?.avatarURL);

          setFontIfChanged(ctx, tracker, FONT_PILL);
          const neededW = sharedTextCache.measureWidth(ctx, FONT_PILL, label) + 33;
          let remaining = rightLimit - cursorX;
          if (cursorX > x + padX && neededW > remaining && rowIdx + 1 < maxPillRows) {
            rowIdx += 1;
            cursorX = x + padX;
            remaining = availW;
          }
          const pillCenterY = isTall ? baselineY + rowIdx * 26 : baselineY;
          const isLastRow = rowIdx === maxPillRows - 1;
          const hasMoreAfter = i < captions.length - 1;

          if (isLastRow && hasMoreAfter) {
            const overflowAfterW = measureIdentityOverflowWidth(ctx, tracker, captions.length - i - 1);
            const maxForItem = remaining - overflowAfterW - gap;
            if (maxForItem < minIdentityW) {
              drawIdentityOverflowPill(ctx, tracker, `+${captions.length - i}`, cursorX, pillCenterY, Math.max(0, remaining), palette);
              break;
            }
            const drawnW = drawIdentityPill(
              ctx,
              tracker,
              cap.id,
              label,
              url,
              Boolean(cap.unavailable),
              cursorX,
              pillCenterY,
              Math.min(remaining, maxForItem),
              palette,
              bitmapLru,
            );
            cursorX += drawnW + gap;
          } else {
            if (isLastRow && i > 0 && remaining < minIdentityW) {
              drawIdentityOverflowPill(ctx, tracker, `+${captions.length - i}`, cursorX, pillCenterY, Math.max(0, remaining), palette);
              break;
            }
            const drawnW = drawIdentityPill(
              ctx,
              tracker,
              cap.id,
              label,
              url,
              Boolean(cap.unavailable),
              cursorX,
              pillCenterY,
              Math.max(0, remaining),
              palette,
              bitmapLru,
            );
            cursorX += drawnW + gap;
          }
        }
        return;
      }

      if (field.kind === "message") {
        if (captions.length > 0) {
          const allUnavailable = captions.every((cap) => Boolean(cap.unavailable));
          const summaryLabel = allUnavailable
            ? wt("ReferenceUnavailable")
            : captions.length === 1
              ? wt("MessageSingleShort")
              : formatMessage(wt("MessageCountShort"), { count: captions.length });
          drawReferencePill(
            ctx,
            tracker,
            "message",
            summaryLabel,
            cursorX,
            baselineY,
            Math.max(0, availW),
            palette,
            allUnavailable,
          );
        }
        return;
      }

      const minReferenceW = 48;
      for (let i = 0; i < captions.length; i++) {
        const cap = captions[i];
        const label = cap.unavailable ? wt("ReferenceUnavailable") : cap.name || cap.id;
        setFontIfChanged(ctx, tracker, FONT_PILL);
        const neededW = sharedTextCache.measureWidth(ctx, FONT_PILL, label) + 28;
        let remaining = rightLimit - cursorX;
        if (cursorX > x + padX && neededW > remaining && rowIdx + 1 < maxPillRows) {
          rowIdx += 1;
          cursorX = x + padX;
          remaining = availW;
        }
        const pillCenterY = isTall ? baselineY + rowIdx * 24 : baselineY;
        const isLastRow = rowIdx === maxPillRows - 1;
        const hasMoreAfter = i < captions.length - 1;

        if (isLastRow && hasMoreAfter) {
          const overflowAfterW = measureOptionOverflowWidth(ctx, tracker, captions.length - i - 1);
          const maxForItem = remaining - overflowAfterW - gap;
          if (maxForItem < minReferenceW) {
            drawOptionPill(
              ctx,
              tracker,
              `+${captions.length - i}`,
              cursorX,
              pillCenterY,
              Math.max(0, remaining),
              palette.muted,
              palette.mutedForeground,
            );
            break;
          }
          const drawnW = drawReferencePill(
            ctx,
            tracker,
            field.kind,
            label,
            cursorX,
            pillCenterY,
            Math.min(remaining, maxForItem),
            palette,
            Boolean(cap.unavailable),
          );
          if (drawnW <= 0) {
            drawOptionPill(
              ctx,
              tracker,
              `+${captions.length - i}`,
              cursorX,
              pillCenterY,
              Math.max(0, remaining),
              palette.muted,
              palette.mutedForeground,
            );
            break;
          }
          cursorX += drawnW + gap;
        } else {
          if (isLastRow && i > 0 && remaining < minReferenceW) {
            drawOptionPill(
              ctx,
              tracker,
              `+${captions.length - i}`,
              cursorX,
              pillCenterY,
              Math.max(0, remaining),
              palette.muted,
              palette.mutedForeground,
            );
            break;
          }
          const drawnW = drawReferencePill(
            ctx,
            tracker,
            field.kind,
            label,
            cursorX,
            pillCenterY,
            Math.max(0, remaining),
            palette,
            Boolean(cap.unavailable),
          );
          cursorX += drawnW + gap;
        }
      }
    } finally {
      restoreWithFont(ctx, tracker, savedFont);
    }
    return;
  }

  if (field.kind === "checkbox") {
    const checked = value === true;
    const box = 15;
    const bx = Math.round(x + padX);
    const by = Math.round(baselineY - box / 2);
    drawRoundedRect(ctx, bx, by, box, box, 3.5);
    if (checked) {
      ctx.fillStyle = palette.primary;
      ctx.fill();
      ctx.strokeStyle = palette.primaryForeground;
      ctx.lineWidth = 2;
      ctx.beginPath();
      ctx.moveTo(bx + 3.5, by + 7.5);
      ctx.lineTo(bx + 6.5, by + 10.5);
      ctx.lineTo(bx + 11.5, by + 4.5);
      ctx.stroke();
    } else {
      ctx.strokeStyle = palette.mutedForeground;
      ctx.lineWidth = 1.25;
      ctx.stroke();
    }
    return;
  }

  if (field.kind === "url") {
    if (typeof value === "string" && value) {
      const text = value.replace(/^https?:\/\//i, "").replace(/\r?\n/g, " ");
      setFontIfChanged(ctx, tracker, FONT_UI);
      const clipped = sharedTextCache.truncate(ctx, FONT_UI, text, availW, true);
      if (clipped.text) {
        if (searchTerm) {
          drawMatchedTextHighlights(ctx, FONT_UI, clipped.text, searchTerm, false, x + padX, baselineY, availW, palette.searchTermBg);
        }
        ctx.fillStyle = palette.mutedForeground;
        ctx.fillText(clipped.text, x + padX, baselineY);
        ctx.strokeStyle = palette.mutedForeground;
        ctx.lineWidth = 1;
        ctx.beginPath();
        const uy = Math.floor(baselineY + 7) + 0.5;
        ctx.moveTo(x + padX, uy);
        ctx.lineTo(x + padX + clipped.width, uy);
        ctx.stroke();
      }
    }
    return;
  }

  if (auditKind(field)) {
    const audit = auditLabel(field, value, visual.refs, visual.locale);
    if (audit) {
      ctx.fillStyle = palette.mutedForeground;
      setFontIfChanged(ctx, tracker, FONT_UI);
      const clipped = sharedTextCache.truncate(ctx, FONT_UI, audit, availW, false);
      if (clipped.text) ctx.fillText(clipped.text, x + padX, baselineY);
    }
    return;
  }

  if (field.kind === "number") {
    const text = displayCellValue(field, value, visual.locale);
    if (text) {
      ctx.fillStyle = palette.foreground;
      setFontIfChanged(ctx, tracker, FONT_NUM);
      ctx.textAlign = "right";
      const clipped = sharedTextCache.truncate(ctx, FONT_NUM, text, availW, false);
      if (clipped.text) ctx.fillText(clipped.text, x + w - padX, baselineY);
      ctx.textAlign = "left";
    }
    return;
  }

  const text = untitled ? wt("Untitled") : displayCellValue(field, value, visual.locale);
  if (text) {
    const font = col.primary ? FONT_HEADER : FONT_UI;
    setFontIfChanged(ctx, tracker, font);
    const fullTextField = isFullTextSearchField(field);
    if (isTall && (field.kind === "text" || col.primary)) {
      const maxLines = Math.max(1, Math.floor((h - 14) / MULTILINE_LINE_HEIGHT));
      const lines = sharedTextCache.wrapLines(ctx, font, text, availW, maxLines);
      for (let li = 0; li < lines.length; li++) {
        if (lines[li]) {
          const lineY = baselineY + li * MULTILINE_LINE_HEIGHT;
          if (searchTerm && !untitled) {
            drawMatchedTextHighlights(ctx, font, lines[li], searchTerm, fullTextField, x + padX, lineY, availW, palette.searchTermBg);
          }
          ctx.fillStyle = untitled ? palette.mutedForeground : palette.foreground;
          ctx.fillText(lines[li], x + padX, lineY);
        }
      }
    } else {
      const singleLine = text.includes("\n") ? text.replace(/\r?\n/g, " ") : text;
      const clipped = sharedTextCache.truncate(ctx, font, singleLine, availW, false);
      if (clipped.text) {
        if (searchTerm && !untitled && (field.kind === "text" || col.primary)) {
          drawMatchedTextHighlights(ctx, font, clipped.text, searchTerm, fullTextField, x + padX, baselineY, availW, palette.searchTermBg);
        }
        ctx.fillStyle = untitled ? palette.mutedForeground : palette.foreground;
        ctx.fillText(clipped.text, x + padX, baselineY);
      }
    }
  }
}

function drawMatchedTextHighlights(
  ctx: CanvasRenderingContext2D,
  font: string,
  text: string,
  searchTerm: string,
  fullText: boolean,
  startX: number,
  baselineY: number,
  maxWidth: number,
  bgColor: string,
): void {
  if (!searchTerm.trim() || !text || maxWidth <= 0) return;
  const ranges = getSearchHighlightRanges(text, searchTerm, fullText);
  if (ranges.length === 0) return;
  ctx.fillStyle = bgColor;
  for (const [start, end] of ranges) {
    const prefixW = start > 0 ? sharedTextCache.measureWidth(ctx, font, text.slice(0, start)) : 0;
    const matchW = sharedTextCache.measureWidth(ctx, font, text.slice(start, end));
    const rectX = startX + prefixW - 1;
    const clippedW = Math.min(matchW + 2, Math.max(0, startX + maxWidth - rectX));
    if (clippedW > 0) {
      drawRoundedRect(ctx, rectX, Math.round(baselineY - 8.5), clippedW, 17, 2);
      ctx.fill();
    }
  }
}

function measureOptionOverflowWidth(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  count: number,
): number {
  setFontIfChanged(ctx, tracker, FONT_PILL);
  return Math.max(24, sharedTextCache.measureWidth(ctx, FONT_PILL, `+${count}`) + 14);
}

function measureIdentityOverflowWidth(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  count: number,
): number {
  setFontIfChanged(ctx, tracker, FONT_PILL);
  return Math.max(24, sharedTextCache.measureWidth(ctx, FONT_PILL, `+${count}`) + 12);
}

function drawOptionPill(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  label: string,
  x: number,
  centerY: number,
  maxWidth: number,
  bg: string,
  fg: string,
): number {
  if (maxWidth <= 14 || !label) return 0;
  setFontIfChanged(ctx, tracker, FONT_PILL);
  const clipped = sharedTextCache.truncate(ctx, FONT_PILL, label, maxWidth - 14, true);
  if (!clipped.text) return 0;
  const pillW = Math.min(maxWidth, Math.ceil(clipped.width) + 14);
  const pillH = 20;
  const py = Math.round(centerY - pillH / 2);
  drawRoundedRect(ctx, x, py, pillW, pillH, 4);
  ctx.fillStyle = bg;
  ctx.fill();
  ctx.fillStyle = fg;
  ctx.fillText(clipped.text, x + 7, centerY);
  return pillW;
}

function drawIdentityPill(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  id: string,
  label: string,
  avatarUrl: string | undefined,
  unavailable: boolean,
  x: number,
  centerY: number,
  maxWidth: number,
  palette: CanvasPalette,
  bitmapLru: BitmapLRU,
): number {
  if (maxWidth <= 0) return 0;
  const pillH = 22;
  const avatarSize = 18;
  const avatarRadius = avatarSize / 2;
  const padLeft = 2;
  const gap = 5;
  const padRight = 8;
  const textMaxW = Math.max(0, maxWidth - padLeft - avatarSize - gap - padRight);
  setFontIfChanged(ctx, tracker, FONT_PILL);
  const clipped = textMaxW >= 12 ? sharedTextCache.truncate(ctx, FONT_PILL, label, textMaxW, true) : { text: "", width: 0 };
  const pillW = Math.min(
    maxWidth,
    clipped.text ? padLeft + avatarSize + gap + clipped.width + padRight : avatarSize + 4,
  );
  const py = Math.round(centerY - pillH / 2);

  drawRoundedRect(ctx, x, py, pillW, pillH, pillH / 2);
  ctx.fillStyle = palette.muted;
  ctx.fill();
  ctx.strokeStyle = palette.border;
  ctx.lineWidth = 0.75;
  ctx.stroke();

  const cx = x + padLeft + avatarRadius;
  const cy = centerY;
  const entry = avatarUrl ? bitmapLru.getOrLoadImage(avatarUrl) : null;
  if (entry?.state === "ready") {
    ctx.save();
    ctx.beginPath();
    ctx.arc(cx, cy, avatarRadius, 0, Math.PI * 2);
    ctx.clip();
    ctx.drawImage(entry.bitmap as unknown as CanvasImageSource, cx - avatarRadius, cy - avatarRadius, avatarSize, avatarSize);
    ctx.restore();
  } else {
    const colors = avatarPalette(hueOf(id || label), palette.isDark);
    ctx.beginPath();
    ctx.arc(cx, cy, avatarRadius, 0, Math.PI * 2);
    ctx.fillStyle = colors.bg;
    ctx.fill();
    ctx.fillStyle = colors.fg;
    setFontIfChanged(ctx, tracker, FONT_AVATAR);
    ctx.textAlign = "center";
    ctx.fillText(initials(label), cx, cy + 0.5);
    ctx.textAlign = "left";
  }

  if (clipped.text) {
    setFontIfChanged(ctx, tracker, FONT_PILL);
    ctx.fillStyle = unavailable ? palette.mutedForeground : palette.foreground;
    ctx.fillText(clipped.text, x + padLeft + avatarSize + gap, centerY);
  }
  return pillW;
}

function drawIdentityOverflowPill(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  label: string,
  x: number,
  centerY: number,
  maxWidth: number,
  palette: CanvasPalette,
): number {
  if (maxWidth <= 0) return 0;
  setFontIfChanged(ctx, tracker, FONT_PILL);
  const w = Math.min(maxWidth, Math.max(24, sharedTextCache.measureWidth(ctx, FONT_PILL, label) + 12));
  if (w <= 0) return 0;
  const h = 22;
  const py = Math.round(centerY - h / 2);
  drawRoundedRect(ctx, x, py, w, h, h / 2);
  ctx.fillStyle = palette.muted;
  ctx.fill();
  ctx.strokeStyle = palette.border;
  ctx.lineWidth = 0.75;
  ctx.stroke();
  ctx.fillStyle = palette.mutedForeground;
  ctx.textAlign = "center";
  ctx.fillText(label, x + w / 2, centerY);
  ctx.textAlign = "left";
  return w;
}

function drawReferenceMiniIcon(
  ctx: CanvasRenderingContext2D,
  kind: string,
  x: number,
  centerY: number,
  color: string,
): void {
  ctx.save();
  ctx.strokeStyle = color;
  ctx.lineWidth = 1.15;
  ctx.lineCap = "round";
  ctx.lineJoin = "round";
  if (kind === "message" || kind === "session") {
    drawRoundedRect(ctx, x, centerY - 4.5, 9, 7, 2);
    ctx.stroke();
    ctx.beginPath();
    ctx.moveTo(x + 2, centerY + 2.5);
    ctx.lineTo(x + 1, centerY + 5);
    ctx.lineTo(x + 4.5, centerY + 2.5);
    ctx.stroke();
  } else if (kind === "file") {
    ctx.beginPath();
    ctx.moveTo(x + 1, centerY - 5);
    ctx.lineTo(x + 6, centerY - 5);
    ctx.lineTo(x + 8.5, centerY - 2.5);
    ctx.lineTo(x + 8.5, centerY + 5);
    ctx.lineTo(x + 1, centerY + 5);
    ctx.closePath();
    ctx.stroke();
  } else {
    ctx.beginPath();
    ctx.moveTo(x + 2, centerY + 3.5);
    ctx.lineTo(x + 7.5, centerY - 2);
    ctx.moveTo(x + 3.5, centerY - 2);
    ctx.lineTo(x + 7.5, centerY - 2);
    ctx.lineTo(x + 7.5, centerY + 2);
    ctx.stroke();
  }
  ctx.restore();
}

function drawReferencePill(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  kind: string,
  label: string,
  x: number,
  centerY: number,
  maxWidth: number,
  palette: CanvasPalette,
  unavailable: boolean,
): number {
  if (maxWidth <= 20 || !label) return 0;
  const iconReserve = 14;
  setFontIfChanged(ctx, tracker, FONT_PILL);
  const clipped = sharedTextCache.truncate(ctx, FONT_PILL, label, maxWidth - iconReserve - 12, true);
  if (!clipped.text) return 0;
  const pillW = Math.min(maxWidth, clipped.width + iconReserve + 12);
  const pillH = 20;
  const py = Math.round(centerY - pillH / 2);
  drawRoundedRect(ctx, x, py, pillW, pillH, 4);
  ctx.fillStyle = palette.background;
  ctx.fill();
  ctx.strokeStyle = palette.border;
  ctx.lineWidth = 1;
  ctx.stroke();

  drawReferenceMiniIcon(ctx, kind, x + 5, centerY, palette.mutedForeground);
  ctx.fillStyle = unavailable ? palette.mutedForeground : palette.foreground;
  ctx.fillText(clipped.text, x + 5 + iconReserve, centerY);
  return pillW;
}

function drawConflictBadge(
  ctx: CanvasRenderingContext2D,
  tracker: FontTracker,
  rightX: number,
  topY: number,
  palette: CanvasPalette,
): void {
  ctx.fillStyle = palette.destructive;
  ctx.beginPath();
  ctx.moveTo(rightX - 18, topY);
  ctx.lineTo(rightX, topY);
  ctx.lineTo(rightX, topY + 18);
  ctx.closePath();
  ctx.fill();
  ctx.fillStyle = palette.primaryForeground;
  setFontIfChanged(ctx, tracker, FONT_SMALL);
  ctx.textAlign = "center";
  ctx.fillText("!", rightX - 5, topY + 6.5);
  ctx.textAlign = "left";
}

function drawSelectionOverlay(
  ctx: CanvasRenderingContext2D,
  coordManager: CoordinateManager,
  visual: CanvasGridVisualState,
  scrollLeft: number,
  scrollTop: number,
  palette: CanvasPalette,
  frozenPass: boolean,
  viewportHeight = 0,
): void {
  const frozenCount = coordManager.getFrozenCount();
  const range: CanvasSelectionRect | null =
    visual.selectionRange ??
    (visual.active
      ? {
          top: visual.active.rowIndex,
          bottom: visual.active.rowIndex,
          left: visual.active.colIndex,
          right: visual.active.colIndex,
        }
      : null);

  if (range) {
    const colCount = coordManager.getColCount();
    const isFullRowRange = colCount > 0 && range.left === 0 && range.right === colCount - 1 && (colCount > 1 || visual.selectionRange !== null);
    if (frozenPass && isFullRowRange) {
      const gutterWidth = coordManager.getGutterWidth();
      const rowHeight = coordManager.getRowHeight();
      const isTall = rowHeight > TALL_ROW_THRESHOLD;
      const visibleRange = viewportHeight > 0
        ? coordManager.getVisibleRowRange(scrollTop, viewportHeight, 0)
        : { start: range.top, end: range.bottom };
      const firstRow = Math.max(range.top, visibleRange.start);
      const lastRow = Math.min(range.bottom, visibleRange.end);
      if (firstRow <= lastRow) {
        const paneTop = coordManager.getRowTop(firstRow) - scrollTop;
        const paneBottom = coordManager.getRowTop(lastRow) - scrollTop + rowHeight;
        ctx.fillStyle = palette.background;
        ctx.fillRect(0, paneTop, gutterWidth, paneBottom - paneTop);
        ctx.fillStyle = palette.cellRange;
        ctx.fillRect(0, paneTop, gutterWidth, paneBottom - paneTop);
        ctx.save();
        ctx.fillStyle = palette.primary;
        ctx.font = FONT_ROW_NUM_SELECTED;
        ctx.textAlign = "center";
        ctx.textBaseline = "middle";
        for (let rowIndex = firstRow; rowIndex <= lastRow; rowIndex++) {
          const y = coordManager.getRowTop(rowIndex) - scrollTop;
          const isHovered = visual.hoveredRow === rowIndex;
          const labelX = isHovered ? (gutterWidth - 16) / 2 : gutterWidth / 2;
          const labelY = isTall ? y + TALL_ROW_TOP_BASELINE : y + rowHeight / 2;
          ctx.fillText(String(rowIndex + 1), labelX, labelY);
        }
        ctx.restore();
        ctx.strokeStyle = palette.gridLine;
        ctx.lineWidth = 1;
        ctx.beginPath();
        const rightX = Math.floor(gutterWidth) - 0.5;
        ctx.moveTo(rightX, paneTop);
        ctx.lineTo(rightX, paneBottom);
        for (let rowIndex = firstRow; rowIndex <= lastRow; rowIndex++) {
          const hy = Math.floor(coordManager.getRowTop(rowIndex) - scrollTop + rowHeight) - 0.5;
          ctx.moveTo(0, hy);
          ctx.lineTo(gutterWidth, hy);
        }
        ctx.stroke();
      }
    }
    const startCol = frozenPass ? Math.min(range.left, frozenCount - 1) : Math.max(range.left, frozenCount);
    const endCol = frozenPass ? Math.min(range.right, frozenCount - 1) : range.right;
    if (startCol <= endCol && (!frozenPass || range.left < frozenCount)) {
      const subRect: CanvasSelectionRect = { top: range.top, bottom: range.bottom, left: startCol, right: endCol };
      const box = coordManager.getSelectionRectViewport(subRect, scrollLeft, scrollTop);
      const isSingleCell = range.top === range.bottom && range.left === range.right;
      ctx.fillStyle = isSingleCell ? palette.cellSelected : palette.cellRange;
      ctx.fillRect(box.x, box.y, box.width, box.height);
      ctx.strokeStyle = palette.primary;
      ctx.lineWidth = 2;
      ctx.strokeRect(box.x + 1, box.y + 1, Math.max(0, box.width - 2), Math.max(0, box.height - 2));
    }

    const handleIsFrozen = range.right < frozenCount;
    if (handleIsFrozen === frozenPass) {
      const br = coordManager.getCellRect(range.bottom, range.right, scrollLeft, scrollTop);
      const hx = br.x + br.width - 4;
      const hy = br.y + br.height - 4;
      ctx.fillStyle = palette.primary;
      ctx.fillRect(hx, hy, 8, 8);
      ctx.strokeStyle = palette.background;
      ctx.lineWidth = 1.5;
      ctx.strokeRect(hx, hy, 8, 8);
    }
  }

  if (visual.fillPreview) {
    const target = visual.fillPreview.target;
    const previewFrozen = target.left < frozenCount;
    if (previewFrozen === frozenPass) {
      const box = coordManager.getSelectionRectViewport(target, scrollLeft, scrollTop);
      ctx.save();
      ctx.strokeStyle = palette.primary;
      ctx.lineWidth = 1.5;
      ctx.setLineDash([4, 3]);
      ctx.strokeRect(box.x + 1, box.y + 1, Math.max(0, box.width - 2), Math.max(0, box.height - 2));
      ctx.restore();
    }
  }

  if (visual.activeSearchMatch) {
    const activeMatch = visual.activeSearchMatch;
    const matchFrozen = activeMatch.colIndex < frozenCount;
    if (matchFrozen === frozenPass) {
      const rect = coordManager.getCellRect(activeMatch.rowIndex, activeMatch.colIndex, scrollLeft, scrollTop);
      ctx.save();
      ctx.fillStyle = palette.searchMatchActiveBg;
      ctx.fillRect(rect.x, rect.y, rect.width, rect.height);
      ctx.strokeStyle = palette.searchMatchActiveBorder;
      ctx.lineWidth = 2;
      ctx.strokeRect(rect.x + 1, rect.y + 1, Math.max(0, rect.width - 2), Math.max(0, rect.height - 2));
      ctx.restore();
    }
  }

  if (visual.dropTarget) {
    const targetFrozen = visual.dropTarget.colIndex < frozenCount;
    if (targetFrozen === frozenPass) {
      const rect = coordManager.getCellRect(visual.dropTarget.rowIndex, visual.dropTarget.colIndex, scrollLeft, scrollTop);
      ctx.save();
      ctx.fillStyle = palette.cellRange;
      ctx.fillRect(rect.x, rect.y, rect.width, rect.height);
      ctx.strokeStyle = palette.primary;
      ctx.lineWidth = 2;
      ctx.setLineDash([5, 3]);
      ctx.strokeRect(rect.x + 1, rect.y + 1, Math.max(0, rect.width - 2), Math.max(0, rect.height - 2));
      ctx.restore();
    }
  }
}
