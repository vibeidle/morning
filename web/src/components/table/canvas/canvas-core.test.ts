import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it, vi } from "vitest";
import { avatarPalette } from "@/lib/utils";
import { resolveOptionColorIndex } from "@/lib/workspace-fields";
import {
  BitmapLRU,
  CoordinateManager,
  DEFAULT_GUTTER_WIDTH,
  HEADER_HEIGHT,
  ROW_HEIGHTS,
  TALL_ROW_THRESHOLD,
  TALL_ROW_TOP_BASELINE,
  TextMeasureCache,
  classifyImmediateBadge,
  computeAttachmentThumbLayout,
  defaultHtmlImageDecoder,
  hitTestAttachmentThumb,
  readCanvasPalette,
  renderCanvasGrid,
  reorderFieldIds,
  toCanvasAttachmentItem,
  type BitmapLike,
  type CanvasAttachmentItem,
} from "./index";

describe("Production Canvas 2D Core", () => {
  it("computes O(1) row and column geometry across 4 densities and multi-column frozen panes", () => {
    const columns = Array.from({ length: 50 }, (_, index) => ({
      id: `f_${index}`,
      kind: index === 5 ? "checkbox" : index === 11 ? "message" : "text",
      width: index === 0 ? 260 : 140,
      primary: index === 0,
    }));

    expect(DEFAULT_GUTTER_WIDTH).toBe(40);
    const cm = new CoordinateManager(columns, 100_000, "short", 2, DEFAULT_GUTTER_WIDTH);
    expect(cm.getRowHeight()).toBe(ROW_HEIGHTS.short);
    expect(cm.getTotalHeight()).toBe(HEADER_HEIGHT + 100_000 * 34);
    expect(cm.getFrozenCount()).toBe(2);
    expect(cm.getFrozenWidth()).toBe(DEFAULT_GUTTER_WIDTH + 260 + 140);

    cm.update(columns, 100_000, "extraTall", 5);
    expect(cm.getRowHeight()).toBe(ROW_HEIGHTS.extraTall);
    expect(cm.getFrozenCount()).toBe(5);
    expect(cm.getRowTop(100)).toBe(HEADER_HEIGHT + 100 * 112);

    const rowRange = cm.getVisibleRowRange(50_000, 720, 2);
    expect(rowRange.start).toBeGreaterThan(400);
    expect(rowRange.end - rowRange.start).toBeLessThan(20);

    const colRange = cm.getVisibleColRange(1200, 1200, 1);
    expect(colRange.frozen).toEqual([0, 1, 2, 3, 4]);
    expect(colRange.scrollable[0]).toBeGreaterThanOrEqual(5);

    expect(reorderFieldIds(["a", "b", "c"], 0, 2)).toEqual(["b", "c", "a"]);
  });

  it("hit-tests header resize, 40px gutter, conflict badge, fill handle, and cells without dead branches", () => {
    const columns = [
      { id: "name", kind: "text", width: 260, primary: true },
      { id: "done", kind: "checkbox", width: 90 },
      { id: "source", kind: "message", width: 220 },
    ];
    const cm = new CoordinateManager(columns, 10, "short", 1, DEFAULT_GUTTER_WIDTH);
    const hitCtx = {
      hoveredRow: 0,
      active: { rowIndex: 0, colIndex: 0 },
      selectionRange: { top: 0, bottom: 0, left: 0, right: 0 },
      hasConflict: (rowID: string, fieldID: string) => rowID === "r1" && fieldID === "name",
      getRowId: (idx: number) => `r${idx + 1}`,
    };

    expect(cm.hitTest(DEFAULT_GUTTER_WIDTH + 260, 14, 0, 0, hitCtx).kind).toBe("header-resize");
    expect(cm.hitTest(16, HEADER_HEIGHT + 12, 0, 0, hitCtx)).toEqual({ kind: "gutter", rowIndex: 0 });

    const c0 = cm.getCellRect(0, 0, 0, 0);
    expect(cm.hitTest(c0.x + c0.width - 4, c0.y + 4, 0, 0, hitCtx).kind).toBe("conflict-badge");
    expect(cm.hitTest(c0.x + c0.width - 28, c0.y + 18, 0, 0, hitCtx)).toEqual({
      kind: "cell",
      rowIndex: 0,
      colIndex: 0,
      frozen: true,
    });
    expect(cm.hitTest(c0.x + c0.width, c0.y + c0.height, 0, 0, hitCtx).kind).toBe("fill-handle");

    const c1 = cm.getCellRect(0, 1, 0, 0);
    expect(cm.hitTest(c1.x + c1.width / 2, c1.y + c1.height / 2, 0, 0, hitCtx)).toEqual({
      kind: "cell",
      rowIndex: 0,
      colIndex: 1,
      frozen: false,
    });

    const c2 = cm.getCellRect(0, 2, 0, 0);
    expect(cm.hitTest(c2.x + c2.width - 12, c2.y + 16, 0, 0, hitCtx)).toEqual({
      kind: "cell",
      rowIndex: 0,
      colIndex: 2,
      frozen: false,
    });
  });

  it("enforces BitmapLRU 256/4 bounds, closes evicted/disposed bitmaps, and downgrades >16MiB/SVG/missing to badges", async () => {
    let activeDecodes = 0;
    let peakConcurrent = 0;
    const closedUrls: string[] = [];

    const decoder = async (url: string): Promise<BitmapLike> => {
      activeDecodes += 1;
      peakConcurrent = Math.max(peakConcurrent, activeDecodes);
      await new Promise((resolve) => setTimeout(resolve, 5));
      activeDecodes -= 1;
      return {
        width: 192,
        height: 144,
        close: () => {
          closedUrls.push(url);
        },
      };
    };

    const lru = new BitmapLRU({ maxEntries: 3, maxConcurrent: 2, decoder });
    const decodedKeys: string[] = [];
    lru.subscribe((key) => decodedKeys.push(key));

    const missing = toCanvasAttachmentItem("file_gone", {
      id: "file_gone",
      name: "gone.png",
      status: "missing",
      kind: "other",
      url: "",
    });
    expect(classifyImmediateBadge(missing)).toEqual({ state: "badge", reason: "missing", label: "MISS" });

    const oversized: CanvasAttachmentItem = {
      id: "big",
      name: "huge.png",
      ext: "png",
      mimeType: "image/png",
      size: 20 * 1024 * 1024,
      status: "success",
      kind: "image",
      url: "/files/big",
    };
    expect(lru.getOrLoad(oversized)).toEqual({ state: "badge", reason: "oversized", label: ">16M" });

    const svg: CanvasAttachmentItem = {
      id: "svg",
      name: "icon.svg",
      ext: "svg",
      mimeType: "image/svg+xml",
      size: 2048,
      status: "success",
      kind: "image",
      url: "/files/svg",
    };
    expect(lru.getOrLoad(svg)).toEqual({ state: "badge", reason: "svg", label: "SVG" });

    for (let i = 0; i < 6; i++) {
      lru.getOrLoad({
        id: `img_${i}`,
        name: `img_${i}.jpg`,
        ext: "jpg",
        mimeType: "image/jpeg",
        size: 120_000,
        status: "success",
        kind: "image",
        url: `/files/img_${i}`,
        thumbUrl: `/files/img_${i}?w=192`,
      });
    }

    await vi.waitFor(() => expect(decodedKeys).toHaveLength(6));

    expect(peakConcurrent).toBeLessThanOrEqual(2);
    expect(lru.getStats().size).toBe(3);
    expect(lru.getStats().evictions).toBeGreaterThanOrEqual(3);
    expect(closedUrls.length).toBeGreaterThanOrEqual(3);

    const beforeClose = lru.getStats().closedCount;
    lru.dispose();
    expect(lru.getStats().size).toBe(0);
    expect(lru.getStats().closedCount).toBeGreaterThan(beforeClose);
  });

  it("decodes HTMLImageElement avatars without crossOrigin, skips close() on eviction, and negatively caches 404s", async () => {
    let nowMs = 1_000;
    const decodeCalls: string[] = [];
    const lru = new BitmapLRU({
      maxEntries: 2,
      maxConcurrent: 2,
      negativeCacheTtlMs: 5_000,
      now: () => nowMs,
      imageDecoder: async (url: string) => {
        decodeCalls.push(url);
        if (url.includes("404")) {
          throw new Error("404 Not Found");
        }
        return { width: 64, height: 64 };
      },
    });

    const notifications: string[] = [];
    lru.subscribe((key) => notifications.push(key));

    expect(lru.getOrLoadImage("https://cdn.example.com/avatar-1.png")).toBeNull();
    expect(lru.getOrLoadImage("https://cdn.example.com/404.png")).toBeNull();
    await new Promise((resolve) => setTimeout(resolve, 20));

    expect(decodeCalls).toEqual(["https://cdn.example.com/avatar-1.png", "https://cdn.example.com/404.png"]);
    expect(lru.getOrLoadImage("https://cdn.example.com/avatar-1.png")?.state).toBe("ready");
    expect(lru.isNegativelyCached("https://cdn.example.com/404.png")).toBe(true);

    const failedEntry = lru.getOrLoadImage("https://cdn.example.com/404.png");
    expect(failedEntry).toEqual({ state: "badge", reason: "error", label: "ERR" });
    expect(decodeCalls).toHaveLength(2);

    nowMs += 6_000;
    expect(lru.isNegativelyCached("https://cdn.example.com/404.png")).toBe(false);
    expect(lru.getOrLoadImage("https://cdn.example.com/404.png")).toBeNull();
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(decodeCalls).toHaveLength(3);

    lru.dispose();
    expect(lru.getStats().closedCount).toBe(0);

    const origImage = globalThis.Image;
    const created: Array<{ referrerPolicy?: string; crossOrigin?: string | null; src?: string }> = [];
    class FakeImage {
      public referrerPolicy = "";
      public crossOrigin: string | null = null;
      public src = "";
      public naturalWidth = 32;
      public naturalHeight = 32;
      public width = 32;
      public height = 32;
      constructor() {
        created.push(this);
      }
      public decode() {
        return Promise.resolve();
      }
    }
    vi.stubGlobal("Image", FakeImage);
    try {
      const img = await defaultHtmlImageDecoder("https://cdn.example.com/u.png");
      expect(img.width).toBe(32);
      expect(created[0]?.referrerPolicy).toBe("no-referrer");
      expect(created[0]?.crossOrigin).toBeNull();
    } finally {
      vi.stubGlobal("Image", origImage);
    }
  });

  it("enforces no pixel readback on grid canvas (taint safety guard)", () => {
    const rendererSrc = readFileSync(resolve(__dirname, "canvas-renderer.ts"), "utf-8");
    const strippedComments = rendererSrc.replace(/\/\*[\s\S]*?\*\//g, "").replace(/\/\/.*$/gm, "");
    expect(strippedComments).not.toMatch(/\b(getImageData|toDataURL|toBlob|captureStream)\b/);
  });

  it("caches Canvas text widths, truncated strings, and multi-line wrapLines with top baseline constants", () => {
    let measureCalls = 0;
    const mockCtx = {
      measureText: (text: string) => {
        measureCalls += 1;
        return { width: text.length * 8 };
      },
    } as unknown as CanvasRenderingContext2D;

    const cache = new TextMeasureCache(16);
    const first = cache.truncate(mockCtx, "13px sans", "Quarterly review long text", 80);
    const afterFirst = measureCalls;
    const second = cache.truncate(mockCtx, "13px sans", "Quarterly review long text", 80);
    expect(second).toEqual(first);
    expect(measureCalls).toBe(afterFirst);
    expect(first.text.endsWith("…")).toBe(true);

    const wrapped = cache.wrapLines(mockCtx, "13px sans", "Alpha beta gamma delta epsilon zeta eta", 80, 2);
    expect(wrapped).toHaveLength(2);
    expect(wrapped[1].endsWith("…")).toBe(true);

    const cjkWrapped = cache.wrapLines(mockCtx, "13px sans", "第一行内容较长需要折行展示并且末尾省略", 64, 2);
    expect(cjkWrapped).toHaveLength(2);
    expect(cjkWrapped[1].endsWith("…")).toBe(true);

    expect(TALL_ROW_THRESHOLD).toBe(34);
    expect(TALL_ROW_TOP_BASELINE).toBe(17);
  });

  it("resolves auto option colors deterministically and differentiates dark/light avatarPalette", () => {
    expect(resolveOptionColorIndex({ id: "a", color: "gray" }, 0)).toBe(1);
    expect(resolveOptionColorIndex({ id: "b", color: "blue" }, 0)).toBe(6);

    const autoIndices = Array.from({ length: 10 }, (_, idx) =>
      resolveOptionColorIndex({ id: `opt_${idx}`, color: "default" }, idx),
    );
    expect(autoIndices.every((v) => v >= 2 && v <= 9)).toBe(true);
    expect(new Set(autoIndices.slice(0, 8)).size).toBe(8);

    const hashA = resolveOptionColorIndex({ id: "opt_remote", name: "Remote", color: "default" });
    const hashB = resolveOptionColorIndex({ id: "opt_remote", name: "Remote", color: undefined });
    expect(hashA).toBe(hashB);
    expect(hashA).toBeGreaterThanOrEqual(2);
    expect(hashA).toBeLessThanOrEqual(9);

    const light = avatarPalette(180, false);
    const dark = avatarPalette(180, true);
    expect(light.bg).toContain("0.9");
    expect(dark.bg).toContain("0.34");
    expect(dark.bg).not.toBe(light.bg);
  });

  it("aligns columns, sticky offsets, and hitTest from x=0 with 40px gutter across frozenCount 0, 1, 2 and scrollLeft", () => {
    const cols = [
      { id: "name", kind: "text" as const, width: 260, primary: true },
      { id: "status", kind: "select" as const, width: 150, primary: false },
      { id: "amount", kind: "number" as const, width: 150, primary: false },
      { id: "done", kind: "checkbox" as const, width: 90, primary: false },
    ];
    const gutter = DEFAULT_GUTTER_WIDTH;
    expect(gutter).toBe(40);

    for (const frozenCount of [0, 1, 2]) {
      const cm = new CoordinateManager(cols, 20, "short", frozenCount, gutter);
      expect(cm.getColStickyLeft(0)).toBe(40);
      expect(cm.getColStickyLeft(1)).toBe(300);
      expect(cm.getColStickyLeft(2)).toBe(450);
      expect(cm.getColStickyLeft(3)).toBe(600);

      for (const scrollLeft of [0, 20, 40, 180]) {
        for (let colIdx = 0; colIdx < cols.length; colIdx++) {
          const expectedX =
            colIdx < frozenCount
              ? cm.getColStickyLeft(colIdx)
              : cm.getColStickyLeft(colIdx) - scrollLeft;
          const rect = cm.getCellRect(0, colIdx, scrollLeft, 0);
          expect(rect.x).toBe(expectedX);
          expect(rect.width).toBe(cols[colIdx].width);

          const frozenRight = cm.getFrozenViewportRight();
          const probeX = rect.x + 12;
          if (colIdx < frozenCount || probeX >= frozenRight) {
            expect(cm.getColIndexAtViewportX(probeX, scrollLeft)).toBe(colIdx);
            const hit = cm.hitTest(probeX, HEADER_HEIGHT + 10, scrollLeft, 0);
            expect(hit).toEqual({
              kind: "cell",
              rowIndex: 0,
              colIndex: colIdx,
              frozen: colIdx < frozenCount,
            });
          }
        }
      }
    }
  });

  it("R2-2: shares exact attachment thumbnail geometry and hitTest across all 4 row heights without cross-item drift", () => {
    const cellWidth = 240;
    const count = 3;
    const expectedSizes: Record<keyof typeof ROW_HEIGHTS, number> = {
      short: 26,
      medium: 44,
      tall: 44,
      extraTall: 44,
    };
    for (const [density, rowHeight] of Object.entries(ROW_HEIGHTS) as Array<[keyof typeof ROW_HEIGHTS, number]>) {
      const layout = computeAttachmentThumbLayout(rowHeight, cellWidth, count);
      expect(layout.size).toBe(expectedSizes[density]);
      expect(layout.slots).toHaveLength(3);
      for (const slot of layout.slots) {
        expect(hitTestAttachmentThumb(slot.left, rowHeight, cellWidth, count)).toBe(slot.index);
        expect(hitTestAttachmentThumb(slot.left + Math.floor(slot.width / 2), rowHeight, cellWidth, count)).toBe(slot.index);
        expect(hitTestAttachmentThumb(slot.left + slot.width - 1, rowHeight, cellWidth, count)).toBe(slot.index);
      }
      expect(hitTestAttachmentThumb(layout.slots[0].left + layout.slots[0].width + 1, rowHeight, cellWidth, count)).toBe(-1);
      if (density === "medium") {
        expect(hitTestAttachmentThumb(47, rowHeight, cellWidth, count)).toBe(0);
      }
    }
  });

  it("clips identity, reference, and multiSelect cells and keeps +N overflow pills inside cell bounds in narrow 140px columns", () => {
    const origUA = navigator.userAgent;
    Object.defineProperty(navigator, "userAgent", {
      value: "Mozilla/5.0 Chrome/130.0.0.0 Safari/537.36",
      configurable: true,
    });
    try {
      const clipRects: Array<{ x: number; y: number; w: number; h: number }> = [];
      const drawnTexts: Array<{ text: string; x: number; y: number; align: CanvasTextAlign; width: number }> = [];
      const pathBounds: Array<{ minX: number; maxX: number; minY: number; maxY: number }> = [];
      let pendingRect: { x: number; y: number; w: number; h: number } | null = null;
      let curPath: { minX: number; maxX: number; minY: number; maxY: number } | null = null;

      const touchPoint = (px: number, py: number) => {
        if (!curPath) {
          curPath = { minX: px, maxX: px, minY: py, maxY: py };
        } else {
          curPath.minX = Math.min(curPath.minX, px);
          curPath.maxX = Math.max(curPath.maxX, px);
          curPath.minY = Math.min(curPath.minY, py);
          curPath.maxY = Math.max(curPath.maxY, py);
        }
      };

      const makeCtx = (record: boolean) =>
        ({
          font: "",
          fillStyle: "",
          strokeStyle: "",
          lineWidth: 1,
          textBaseline: "middle",
          textAlign: "left" as CanvasTextAlign,
          globalAlpha: 1,
          save() {},
          restore() {},
          setTransform() {},
          beginPath() {
            pendingRect = null;
            curPath = null;
          },
          rect(x: number, y: number, w: number, h: number) {
            pendingRect = { x, y, w, h };
          },
          clip() {
            if (record && pendingRect) clipRects.push(pendingRect);
          },
          closePath() {},
          moveTo(x: number, y: number) {
            if (record) touchPoint(x, y);
          },
          lineTo(x: number, y: number) {
            if (record) touchPoint(x, y);
          },
          arc() {},
          arcTo(x1: number, y1: number, x2: number, y2: number) {
            if (record) {
              touchPoint(x1, y1);
              touchPoint(x2, y2);
            }
          },
          fill() {
            if (record && curPath) pathBounds.push({ ...curPath });
          },
          stroke() {},
          setLineDash() {},
          strokeRect() {},
          fillRect() {},
          clearRect() {},
          drawImage() {},
          createLinearGradient() {
            return { addColorStop() {} };
          },
          measureText(text: string) {
            return { width: text.length * 7 };
          },
          fillText(this: { textAlign: CanvasTextAlign }, text: string, x: number, y: number) {
            if (record) {
              drawnTexts.push({ text: String(text), x, y, align: this.textAlign, width: String(text).length * 7 });
            }
          },
        }) as unknown as CanvasRenderingContext2D;

      const backCtx = makeCtx(true);
      const frontCtx = makeCtx(false);
      const backCanvas = { width: 0, height: 0, getContext: () => backCtx } as unknown as HTMLCanvasElement;
      const frontCanvas = { width: 0, height: 0, getContext: () => frontCtx } as unknown as HTMLCanvasElement;

      const fields = [
        { id: "name", name: "Name", kind: "text", writable: true, config: {}, operators: [] },
        { id: "people", name: "People", kind: "identity", writable: true, config: { multiple: true }, operators: [] },
        { id: "links", name: "Links", kind: "relation", writable: true, config: { multiple: true, table: "t2" }, operators: [] },
        {
          id: "tags",
          name: "Tags",
          kind: "multiSelect",
          writable: true,
          config: {
            options: [
              { id: "o1", name: "Architecture Review", color: "blue" },
              { id: "o2", name: "Performance Audit", color: "green" },
              { id: "o3", name: "Security Verification", color: "red" },
              { id: "o4", name: "Accessibility Check", color: "amber" },
              { id: "o5", name: "Release Readiness", color: "purple" },
            ],
          },
          operators: [],
        },
      ] as const;

      const columns = fields.map((field, index) => ({
        id: field.id,
        name: field.name,
        kind: field.kind,
        width: 140,
        primary: index === 0,
        readOnly: false,
        field: field as never,
      }));
      const cm = new CoordinateManager(columns, 1, "short", 1, DEFAULT_GUTTER_WIDTH);
      const lru = new BitmapLRU();

      renderCanvasGrid({
        frontCanvas,
        backCanvas,
        width: 800,
        height: 200,
        dpr: 1,
        scrollLeft: 0,
        scrollTop: 0,
        coordManager: cm,
        columns,
        visual: {
          active: null,
          selectionRange: null,
          hoveredRow: null,
          fillPreview: null,
          dropTarget: null,
          getRowData: (rowIndex) =>
            rowIndex === 0
              ? {
                  row: {
                    rowID: "r1",
                    etag: "e1",
                    values: {
                      name: "Project Alpha",
                      people: ["id_1", "id_2", "id_3", "id_4", "id_5"],
                      links: ["row_1", "row_2", "row_3", "row_4", "row_5"],
                      tags: ["o1", "o2", "o3", "o4", "o5"],
                    },
                  },
                  hydrated: true,
                }
              : undefined,
          getPending: () => undefined,
          refs: {
            identities: {
              id_1: { name: "Alexander Hamilton", channelID: "c1", kind: "person", sourceID: "u1" },
              id_2: { name: "Bernadette Peters", channelID: "c1", kind: "person", sourceID: "u2" },
              id_3: { name: "Christopher Nolan", channelID: "c1", kind: "person", sourceID: "u3" },
              id_4: { name: "Dominique Strauss", channelID: "c1", kind: "person", sourceID: "u4" },
              id_5: { name: "Elizabeth Bennet", channelID: "c1", kind: "person", sourceID: "u5" },
            },
            rows: {
              row_1: { tableID: "t2", title: "Quarterly Architecture Plan" },
              row_2: { tableID: "t2", title: "Design System Migration" },
              row_3: { tableID: "t2", title: "Production Readiness Review" },
              row_4: { tableID: "t2", title: "Customer Feedback Synthesis" },
              row_5: { tableID: "t2", title: "Security Hardening Sprint" },
            },
          },
          locale: "en-US",
          titleID: "name",
        },
        palette: readCanvasPalette(null),
        bitmapLru: lru,
      });
      lru.dispose();

      for (const colIndex of [1, 2, 3]) {
        const rect = cm.getCellRect(colIndex === 0 ? 0 : 0, colIndex, 0, 0);
        const cellRight = rect.x + rect.width;
        const hasCellClip = clipRects.some(
          (clip) =>
            clip.x === rect.x &&
            clip.y === rect.y &&
            clip.w === rect.width - 1 &&
            clip.h === rect.height - 1,
        );
        expect(hasCellClip).toBe(true);

        const colOverflowTexts = drawnTexts.filter(
          (entry) => /^\+\d+$/.test(entry.text) && entry.x >= rect.x && entry.x <= cellRight + 40,
        );
        expect(colOverflowTexts.length).toBeGreaterThanOrEqual(1);
        for (const overflow of colOverflowTexts) {
          const textRight = overflow.align === "center" ? overflow.x + overflow.width / 2 : overflow.x + overflow.width;
          expect(textRight).toBeLessThanOrEqual(cellRight - 8 + 1);
        }

        const colPills = pathBounds.filter((box) => box.minX >= rect.x && box.minX < cellRight && box.minY >= rect.y);
        expect(colPills.length).toBeGreaterThanOrEqual(1);
        for (const pill of colPills) {
          expect(pill.maxX).toBeLessThanOrEqual(cellRight - 8 + 0.5);
        }
      }
    } finally {
      Object.defineProperty(navigator, "userAgent", { value: origUA, configurable: true });
    }
  });

  it("clamps negative and beyond-max scrollLeft and scrollTop in CoordinateManager", () => {
    const cols = [
      { id: "name", kind: "text" as const, width: 260, primary: true },
      { id: "status", kind: "select" as const, width: 150, primary: false },
      { id: "amount", kind: "number" as const, width: 150, primary: false },
      { id: "done", kind: "checkbox" as const, width: 90, primary: false },
    ];
    const cm = new CoordinateManager(cols, 20, "short", 1, DEFAULT_GUTTER_WIDTH);
    expect(cm.clampScrollLeft(-80, 400)).toBe(0);
    expect(cm.clampScrollLeft(5000, 400)).toBe(290);
    expect(cm.clampScrollTop(-40, 300)).toBe(0);
    expect(cm.clampScrollTop(5000, 300)).toBe(414);

    expect(cm.getCellRect(0, 1, -80, -40)).toEqual(cm.getCellRect(0, 1, 0, 0));
    expect(cm.getHeaderRect(1, -80)).toEqual(cm.getHeaderRect(1, 0));
    expect(cm.getVisibleRowRange(-50, 300, 0)).toEqual(cm.getVisibleRowRange(0, 300, 0));

    const clampedBottomRange = cm.getVisibleRowRange(99999, 300, 0);
    expect(clampedBottomRange.end).toBe(19);
    expect(clampedBottomRange.start).toBeLessThanOrEqual(19);
  });

  it("draws warm amber cell tint, keyword substring highlight, and active match focus border on Canvas", () => {
    const origUA = navigator.userAgent;
    Object.defineProperty(navigator, "userAgent", {
      value: "Mozilla/5.0 Chrome/130.0.0.0 Safari/537.36",
      configurable: true,
    });
    try {
      const backFills: Array<{ style: string; x: number; y: number; w: number; h: number }> = [];
      const backPathFills: string[] = [];
      const frontStrokes: Array<{ style: string; x: number; y: number; w: number; h: number }> = [];

      const makeCtx = (isFront: boolean) =>
        ({
          font: "",
          fillStyle: "",
          strokeStyle: "",
          lineWidth: 1,
          textBaseline: "middle",
          textAlign: "left" as CanvasTextAlign,
          globalAlpha: 1,
          save() {},
          restore() {},
          setTransform() {},
          beginPath() {},
          rect() {},
          clip() {},
          closePath() {},
          moveTo() {},
          lineTo() {},
          arc() {},
          arcTo() {},
          fill(this: { fillStyle: string }) {
            if (!isFront) backPathFills.push(String(this.fillStyle));
          },
          stroke() {},
          setLineDash() {},
          strokeRect(this: { strokeStyle: string }, x: number, y: number, w: number, h: number) {
            if (isFront) frontStrokes.push({ style: String(this.strokeStyle), x, y, w, h });
          },
          fillRect(this: { fillStyle: string }, x: number, y: number, w: number, h: number) {
            if (!isFront) backFills.push({ style: String(this.fillStyle), x, y, w, h });
          },
          clearRect() {},
          drawImage() {},
          createLinearGradient() {
            return { addColorStop() {} };
          },
          measureText(text: string) {
            return { width: text.length * 7 };
          },
          fillText() {},
        }) as unknown as CanvasRenderingContext2D;

      const backCanvas = { width: 0, height: 0, getContext: () => makeCtx(false) } as unknown as HTMLCanvasElement;
      const frontCanvas = { width: 0, height: 0, getContext: () => makeCtx(true) } as unknown as HTMLCanvasElement;
      const field = { id: "name", name: "Name", kind: "text", writable: true, config: {}, operators: [] } as never;
      const columns = [{ id: "name", name: "Name", kind: "text", width: 220, primary: true, readOnly: false, field }];
      const cm = new CoordinateManager(columns, 1, "short", 1, DEFAULT_GUTTER_WIDTH);
      const lru = new BitmapLRU();
      const palette = readCanvasPalette(null);

      renderCanvasGrid({
        frontCanvas,
        backCanvas,
        width: 400,
        height: 120,
        dpr: 1,
        scrollLeft: 0,
        scrollTop: 0,
        coordManager: cm,
        columns,
        visual: {
          active: null,
          selectionRange: null,
          hoveredRow: null,
          fillPreview: null,
          dropTarget: null,
          searchQuery: "Apollo",
          searchMatchKeys: new Set(["0:0"]),
          activeSearchMatch: { rowIndex: 0, colIndex: 0 },
          getRowData: (rowIndex) =>
            rowIndex === 0
              ? { row: { rowID: "r1", etag: "e1", values: { name: "Launch Apollo Now" } }, hydrated: true }
              : undefined,
          getPending: () => undefined,
          refs: {},
          locale: "en-US",
          titleID: "name",
        },
        palette,
        bitmapLru: lru,
      });
      lru.dispose();

      expect(backFills.some(entry => entry.style === palette.searchMatchBg && entry.w === 220)).toBe(true);
      expect(backPathFills).toContain(palette.searchTermBg);
      expect(frontStrokes.some(entry => entry.style === palette.searchMatchActiveBorder)).toBe(true);

      backPathFills.length = 0;
      const ftsField = {
        id: "name",
        name: "Name",
        kind: "text",
        writable: true,
        config: {},
        operators: ["text.search"],
        fullTextSelected: true,
      } as never;
      const ftsCols = [{ id: "name", name: "Name", kind: "text", width: 260, primary: true, readOnly: false, field: ftsField }];
      const ftsCm = new CoordinateManager(ftsCols, 1, "short", 1, DEFAULT_GUTTER_WIDTH);
      const ftsLru = new BitmapLRU();
      renderCanvasGrid({
        frontCanvas,
        backCanvas,
        width: 400,
        height: 120,
        dpr: 1,
        scrollLeft: 0,
        scrollTop: 0,
        coordManager: ftsCm,
        columns: ftsCols,
        visual: {
          active: null,
          selectionRange: null,
          hoveredRow: null,
          fillPreview: null,
          dropTarget: null,
          searchQuery: "alpha checklist",
          searchMatchKeys: new Set(["0:0"]),
          activeSearchMatch: { rowIndex: 0, colIndex: 0 },
          getRowData: (rowIndex) =>
            rowIndex === 0
              ? { row: { rowID: "r1", etag: "e1", values: { name: "Alpha launch checklist" } }, hydrated: true }
              : undefined,
          getPending: () => undefined,
          refs: {},
          locale: "en-US",
          titleID: "name",
        },
        palette,
        bitmapLru: ftsLru,
      });
      ftsLru.dispose();
      expect(backPathFills.filter(style => style === palette.searchTermBg)).toHaveLength(2);

      backPathFills.length = 0;
      const cjkFtsLru = new BitmapLRU();
      renderCanvasGrid({
        frontCanvas,
        backCanvas,
        width: 400,
        height: 120,
        dpr: 1,
        scrollLeft: 0,
        scrollTop: 0,
        coordManager: ftsCm,
        columns: ftsCols,
        visual: {
          active: null,
          selectionRange: null,
          hoveredRow: null,
          fillPreview: null,
          dropTarget: null,
          searchQuery: "南京API",
          searchMatchKeys: new Set(["0:0"]),
          activeSearchMatch: { rowIndex: 0, colIndex: 0 },
          getRowData: (rowIndex) =>
            rowIndex === 0
              ? { row: { rowID: "r1", etag: "e1", values: { name: "需要南京报价，API方案稍后补充" } }, hydrated: true }
              : undefined,
          getPending: () => undefined,
          refs: {},
          locale: "zh-CN",
          titleID: "name",
        },
        palette,
        bitmapLru: cjkFtsLru,
      });
      cjkFtsLru.dispose();
      expect(backPathFills.filter(style => style === palette.searchTermBg)).toHaveLength(2);
    } finally {
      Object.defineProperty(navigator, "userAgent", { value: origUA, configurable: true });
    }
  });

  it("keeps FontTracker synchronized across ctx.save/restore so select option pills use FONT_PILL on every row", () => {
    const origUA = navigator.userAgent;
    Object.defineProperty(navigator, "userAgent", {
      value: "Mozilla/5.0 Chrome/130.0.0.0 Safari/537.36",
      configurable: true,
    });
    try {
      const fontStack: string[] = [];
      const measuredCalls: Array<{ text: string; font: string }> = [];
      const filledCalls: Array<{ text: string; font: string }> = [];

      const makeStatefulCtx = (record: boolean) => {
        const ctxObj = {
          font: "",
          fillStyle: "",
          strokeStyle: "",
          lineWidth: 1,
          textBaseline: "middle",
          textAlign: "left" as CanvasTextAlign,
          globalAlpha: 1,
          save() {
            fontStack.push(ctxObj.font);
          },
          restore() {
            const prev = fontStack.pop();
            if (prev !== undefined) ctxObj.font = prev;
          },
          setTransform() {},
          beginPath() {},
          rect() {},
          clip() {},
          closePath() {},
          moveTo() {},
          lineTo() {},
          arc() {},
          arcTo() {},
          fill() {},
          stroke() {},
          setLineDash() {},
          strokeRect() {},
          fillRect() {},
          clearRect() {},
          drawImage() {},
          createLinearGradient() {
            return { addColorStop() {} };
          },
          measureText(text: string) {
            if (record) measuredCalls.push({ text: String(text), font: ctxObj.font });
            const charWidth = ctxObj.font.includes("11.5px") ? 11.5 : 13;
            return { width: String(text).length * charWidth };
          },
          fillText(text: string) {
            if (record) filledCalls.push({ text: String(text), font: ctxObj.font });
          },
        };
        return ctxObj as unknown as CanvasRenderingContext2D;
      };

      const backCtx = makeStatefulCtx(true);
      const frontCtx = makeStatefulCtx(false);
      const backCanvas = { width: 0, height: 0, getContext: () => backCtx } as unknown as HTMLCanvasElement;
      const frontCanvas = { width: 0, height: 0, getContext: () => frontCtx } as unknown as HTMLCanvasElement;

      const fields = [
        { id: "title", name: "Title", kind: "text", writable: true, config: {}, operators: [] },
        {
          id: "category",
          name: "Category",
          kind: "select",
          writable: true,
          config: {
            options: [
              { id: "opt_policy", name: "公共政策与社会", color: "blue" },
              { id: "opt_privacy", name: "隐私与平台治理", color: "purple" },
            ],
          },
          operators: [],
        },
        { id: "summary", name: "Summary", kind: "text", writable: true, config: {}, operators: [] },
      ] as const;

      const columns = fields.map((field, index) => ({
        id: field.id,
        name: field.name,
        kind: field.kind,
        width: 220,
        primary: index === 0,
        readOnly: false,
        field: field as never,
      }));
      const rows = [
        { rowID: "r1", etag: "e1", values: { title: "Row 1", category: "opt_policy", summary: "First note" } },
        { rowID: "r2", etag: "e2", values: { title: "Row 2", category: "opt_policy", summary: "Second note" } },
        { rowID: "r3", etag: "e3", values: { title: "Row 3", category: "opt_privacy", summary: "Third note" } },
        { rowID: "r4", etag: "e4", values: { title: "Row 4", category: "opt_privacy", summary: "Fourth note" } },
      ];
      const cm = new CoordinateManager(columns, rows.length, "short", 1, DEFAULT_GUTTER_WIDTH);
      const lru = new BitmapLRU();

      renderCanvasGrid({
        frontCanvas,
        backCanvas,
        width: 800,
        height: 240,
        dpr: 1,
        scrollLeft: 0,
        scrollTop: 0,
        coordManager: cm,
        columns,
        visual: {
          active: null,
          selectionRange: null,
          hoveredRow: null,
          fillPreview: null,
          dropTarget: null,
          getRowData: (rowIndex) => (rows[rowIndex] ? { row: rows[rowIndex], hydrated: true } : undefined),
          getPending: () => undefined,
          refs: {},
          locale: "zh-CN",
          titleID: "title",
        },
        palette: readCanvasPalette(null),
        bitmapLru: lru,
      });
      lru.dispose();

      const policyFills = filledCalls.filter((call) => call.text === "公共政策与社会");
      const privacyFills = filledCalls.filter((call) => call.text === "隐私与平台治理");
      expect(policyFills).toHaveLength(2);
      expect(privacyFills).toHaveLength(2);
      for (const fill of [...policyFills, ...privacyFills]) {
        expect(fill.font).toContain("11.5px");
      }

      const pillMeasures = measuredCalls.filter(
        (call) => call.text === "公共政策与社会" || call.text === "隐私与平台治理",
      );
      expect(pillMeasures.length).toBeGreaterThanOrEqual(2);
      for (const measure of pillMeasures) {
        expect(measure.font).toContain("11.5px");
      }
    } finally {
      Object.defineProperty(navigator, "userAgent", { value: origUA, configurable: true });
    }
  });
});
