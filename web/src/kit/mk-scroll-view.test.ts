// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import "./index";

interface VirtualScrollHarness {
  el: MkScrollViewElement;
  rowTopInViewport: (row: HTMLElement) => number;
  setViewportHeight: (nextHeight: number) => void;
  setRowHeight: (row: HTMLElement, nextHeight: number) => void;
  triggerRowResize: (target: Element) => void;
  cleanup: () => void;
}

function createVirtualScrollHarness(initialViewportHeight: number, anchor: MkScrollAnchor = "bottom"): VirtualScrollHarness {
  const OriginalRO = globalThis.ResizeObserver;
  const roCallbacks: Array<{ cb: ResizeObserverCallback; targets: Set<Element> }> = [];
  class MockResizeObserver {
    readonly #entry: { cb: ResizeObserverCallback; targets: Set<Element> };
    constructor(cb: ResizeObserverCallback) {
      this.#entry = { cb, targets: new Set() };
      roCallbacks.push(this.#entry);
    }
    observe(target: Element): void {
      this.#entry.targets.add(target);
    }
    unobserve(target: Element): void {
      this.#entry.targets.delete(target);
    }
    disconnect(): void {
      this.#entry.targets.clear();
    }
  }
  globalThis.ResizeObserver = MockResizeObserver as unknown as typeof ResizeObserver;

  const el = document.createElement("mk-scroll-view") as MkScrollViewElement;
  el.anchor = anchor;

  let viewportHeight = initialViewportHeight;
  let scrollTopVal = 0;
  const heights = new WeakMap<Element, number>();

  const getRows = (): HTMLElement[] => [...el.children] as HTMLElement[];
  const heightOf = (row: Element): number => heights.get(row) ?? (Number(row.getAttribute("data-h")) || 40);
  const totalHeight = (): number => getRows().reduce((sum, r) => sum + heightOf(r), 0);

  Object.defineProperty(el, "clientHeight", { configurable: true, get: () => viewportHeight });
  Object.defineProperty(el, "scrollHeight", { configurable: true, get: () => totalHeight() });
  Object.defineProperty(el, "scrollTop", {
    configurable: true,
    get: () => scrollTopVal,
    set: (v: number) => {
      const maxTop = Math.max(0, totalHeight() - viewportHeight);
      scrollTopVal = Math.max(0, Math.min(Number(v) || 0, maxTop));
    },
  });

  el.getBoundingClientRect = () =>
    ({ top: 0, bottom: viewportHeight, left: 0, right: 400, width: 400, height: viewportHeight, x: 0, y: 0, toJSON: () => ({}) });

  const patchRowRect = (row: HTMLElement): void => {
    row.getBoundingClientRect = () => {
      let y = 0;
      for (const item of getRows()) {
        if (item === row) break;
        y += heightOf(item);
      }
      const h = heightOf(row);
      const top = y - scrollTopVal;
      return { top, bottom: top + h, left: 0, right: 400, width: 400, height: h, x: 0, y: top, toJSON: () => ({}) };
    };
  };

  const patchObserver = new MutationObserver(() => {
    for (const r of getRows()) patchRowRect(r);
  });
  patchObserver.observe(el, { childList: true, subtree: true });

  document.body.append(el);

  return {
    el,
    rowTopInViewport(row: HTMLElement): number {
      patchRowRect(row);
      return row.getBoundingClientRect().top - el.getBoundingClientRect().top;
    },
    setViewportHeight(nextHeight: number): void {
      viewportHeight = nextHeight;
    },
    setRowHeight(row: HTMLElement, nextHeight: number): void {
      heights.set(row, nextHeight);
      row.setAttribute("data-h", String(nextHeight));
    },
    triggerRowResize(target: Element): void {
      for (const entry of roCallbacks) {
        if (entry.targets.has(target)) {
          entry.cb([{ target } as unknown as ResizeObserverEntry], {} as ResizeObserver);
        }
      }
    },
    cleanup(): void {
      patchObserver.disconnect();
      el.remove();
      globalThis.ResizeObserver = OriginalRO;
    },
  };
}

function makeRow(id: string, height: number): HTMLDivElement {
  const div = document.createElement("div");
  div.setAttribute("data-mk-key", id);
  div.setAttribute("data-h", String(height));
  div.textContent = `Row ${id}`;
  return div;
}

afterEach(() => {
  document.body.replaceChildren();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("<mk-scroll-view>", () => {
  it("obeys P-6c by never reading or mutating child nodes synchronously in connectedCallback", () => {
    const el = document.createElement("mk-scroll-view") as MkScrollViewElement;
    const qsSpy = vi.spyOn(el, "querySelectorAll");
    const appendSpy = vi.spyOn(el, "append");
    document.body.append(el);
    expect(qsSpy).not.toHaveBeenCalled();
    expect(appendSpy).not.toHaveBeenCalled();
    expect(el.childNodes).toHaveLength(0);
  });

  it("keeps bottom-stick on append, detaches on scroll up, respects at-end=false, and suppresses false initial mk-reach-start", async () => {
    const h = createVirtualScrollHarness(400, "bottom");
    try {
      const reachStarts: MkReachStartDetail[] = [];
      const reachEnds: MkReachEndDetail[] = [];
      const stickChanges: MkStickChangeDetail[] = [];
      h.el.addEventListener("mk-reach-start", (e) => reachStarts.push((e as CustomEvent<MkReachStartDetail>).detail));
      h.el.addEventListener("mk-reach-end", (e) => reachEnds.push((e as CustomEvent<MkReachEndDetail>).detail));
      h.el.addEventListener("mk-stick-change", (e) => stickChanges.push((e as CustomEvent<MkStickChangeDetail>).detail));

      for (let i = 0; i < 40; i += 1) {
        h.el.append(makeRow(`r-${i}`, 50));
      }
      await Promise.resolve();
      expect(h.el.stuckToEnd).toBe(true);
      expect(h.el.detached).toBe(false);
      expect(h.el.scrollTop).toBe(1600);
      expect(reachStarts).toHaveLength(0);

      h.el.append(makeRow("r-40", 50));
      await Promise.resolve();
      expect(h.el.scrollTop).toBe(1650);

      h.el.scrollTop = 900;
      h.el.dispatchEvent(new Event("scroll"));
      expect(h.el.stuckToEnd).toBe(false);
      expect(h.el.detached).toBe(true);
      expect(stickChanges.at(-1)).toEqual({ stuckToEnd: false, detached: true });

      h.el.scrollTop = 200;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachStarts).toEqual([{ scrollTop: 200 }]);

      h.el.scrollToEnd({ stick: true });
      expect(h.el.stuckToEnd).toBe(true);
      expect(h.el.detached).toBe(false);
      expect(h.el.scrollTop).toBe(1650);

      h.el.atEnd = false;
      expect(h.el.stuckToEnd).toBe(false);
      expect(h.el.detached).toBe(true);
      const beforeAppend = h.el.scrollTop;
      h.el.append(makeRow("r-41", 100));
      await Promise.resolve();
      expect(h.el.scrollTop).toBe(beforeAppend);

      h.el.scrollTop = 1200;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachEnds.length).toBeGreaterThanOrEqual(1);
    } finally {
      h.cleanup();
    }
  });

  it("supports safe scrollToKey lookup without CSS selector injection, transient highlight cleanup, and keyboard edge intents", async () => {
    vi.useFakeTimers();
    const h = createVirtualScrollHarness(400, "top");
    try {
      const trickyKey = `row"] [data-mk-key="evil\\`;
      const rowA = makeRow("row-0", 600);
      const rowTricky = makeRow(trickyKey, 80);
      const rowC = makeRow("row-2", 600);
      h.el.append(rowA, rowTricky, rowC);
      await Promise.resolve();

      expect(h.el.scrollToKey("missing")).toBe(false);
      (h.el as unknown as { highlightDuration: string | number }).highlightDuration = "500";
      expect(h.el.highlightDuration).toBe(500);

      expect(h.el.scrollToKey(trickyKey, { align: "center", highlight: true })).toBe(true);
      expect(h.el.scrollTop).toBe(440);
      expect(rowTricky.getAttribute("data-mk-highlight")).toBe("1");

      vi.advanceTimersByTime(500);
      expect(rowTricky.getAttribute("data-mk-highlight")).toBeNull();

      h.el.scrollToStart();
      expect(h.el.scrollTop).toBe(0);

      const startEvents: number[] = [];
      h.el.addEventListener("mk-reach-start", (e) => startEvents.push((e as CustomEvent<MkReachStartDetail>).detail.scrollTop));
      h.el.dispatchEvent(new KeyboardEvent("keydown", { key: "PageUp", bubbles: true }));
      expect(startEvents).toEqual([0]);
    } finally {
      h.cleanup();
    }
  });

  it("K1-AC4 (Vanilla prepend): preserves row 40 viewport offset within < 1 px across 50-row prepend and async row resize", async () => {
    const h = createVirtualScrollHarness(500, "bottom");
    try {
      const rows: HTMLDivElement[] = [];
      for (let i = 0; i < 100; i += 1) {
        const row = makeRow(`m-${i}`, 36 + ((i * 19) % 73));
        rows.push(row);
        h.el.append(row);
      }
      await Promise.resolve();

      const row40 = rows[40];
      expect(h.el.scrollToKey("m-40", { align: "start" })).toBe(true);
      h.el.scrollTop += 15;
      h.el.dispatchEvent(new Event("scroll"));
      const offsetBeforePrepend = h.rowTopInViewport(row40);

      const prepended: HTMLDivElement[] = [];
      for (let i = 0; i < 50; i += 1) {
        prepended.push(makeRow(`older-${i}`, 40 + ((i * 23) % 65)));
      }
      h.el.prepend(...prepended);
      await Promise.resolve();

      const offsetAfterPrepend = h.rowTopInViewport(row40);
      expect(Math.abs(offsetAfterPrepend - offsetBeforePrepend)).toBeLessThan(1);
      expect(h.el.children).toHaveLength(150);

      const olderRow10 = prepended[10];
      h.setRowHeight(olderRow10, 220);
      h.triggerRowResize(olderRow10);

      const offsetAfterResize = h.rowTopInViewport(row40);
      expect(Math.abs(offsetAfterResize - offsetBeforePrepend)).toBeLessThan(1);
    } finally {
      h.cleanup();
    }
  });

  it("M5: re-samples anchor after empty async initial batch, removed anchor key, and disconnect/reconnect", async () => {
    const h = createVirtualScrollHarness(400, "top");
    try {
      await Promise.resolve();
      const rows: HTMLDivElement[] = [];
      for (let i = 0; i < 100; i += 1) {
        const row = makeRow(`a-${i}`, 50);
        rows.push(row);
        h.el.append(row);
      }
      await Promise.resolve();

      const row0 = rows[0];
      const row0Before = h.rowTopInViewport(row0);
      h.el.prepend(makeRow("prep-1", 100));
      await Promise.resolve();
      expect(Math.abs(h.rowTopInViewport(row0) - row0Before)).toBeLessThan(1);

      const row40 = rows[40];
      const row41 = rows[41];
      expect(h.el.scrollToKey("a-40", { align: "start" })).toBe(true);
      row40.remove();
      await Promise.resolve();
      const row41Before = h.rowTopInViewport(row41);

      h.el.prepend(makeRow("prep-2", 100));
      await Promise.resolve();
      expect(Math.abs(h.rowTopInViewport(row41) - row41Before)).toBeLessThan(1);

      const beforeReconnect = h.rowTopInViewport(row41);
      h.el.remove();
      document.body.append(h.el);
      await Promise.resolve();
      h.el.prepend(makeRow("prep-3", 100));
      await Promise.resolve();
      expect(Math.abs(h.rowTopInViewport(row41) - beforeReconnect)).toBeLessThan(1);
    } finally {
      h.cleanup();
    }
  });

  it("M6: observes in-place data-mk-key attribute additions so subsequent row growth preserves anchor", async () => {
    const h = createVirtualScrollHarness(400, "bottom");
    try {
      const unkeyedRow = document.createElement("div");
      unkeyedRow.setAttribute("data-h", "40");
      h.el.append(unkeyedRow);
      const rows: HTMLDivElement[] = [];
      for (let i = 0; i < 60; i += 1) {
        const r = makeRow(`k-${i}`, 50);
        rows.push(r);
        h.el.append(r);
      }
      await Promise.resolve();

      const row40 = rows[40];
      expect(h.el.scrollToKey("k-40", { align: "start" })).toBe(true);
      const offsetBefore = h.rowTopInViewport(row40);

      unkeyedRow.setAttribute("data-mk-key", "late-key");
      await Promise.resolve();

      h.setRowHeight(unkeyedRow, 165);
      h.triggerRowResize(unkeyedRow);
      expect(Math.abs(h.rowTopInViewport(row40) - offsetBefore)).toBeLessThan(1);
    } finally {
      h.cleanup();
    }
  });

  it("keeps bottom-stuck container pinned to bottom when viewport shrinks", async () => {
    const h = createVirtualScrollHarness(200, "bottom");
    try {
      for (let i = 0; i < 20; i += 1) {
        h.el.append(makeRow(`s-${i}`, 50));
      }
      await Promise.resolve();
      expect(h.el.stuckToEnd).toBe(true);
      expect(h.el.scrollTop).toBe(800);

      h.setViewportHeight(100);
      h.triggerRowResize(h.el);
      expect(h.el.scrollTop).toBe(900);
    } finally {
      h.cleanup();
    }
  });

  it("MF-4: skips full [data-mk-key] rescan for row-internal hover toolbar mutations while preserving anchor on unkeyed sibling banner insert/remove", async () => {
    const h = createVirtualScrollHarness(400, "bottom");
    try {
      const rows: HTMLDivElement[] = [];
      for (let i = 0; i < 40; i += 1) {
        const row = makeRow(`msg-${i}`, 50);
        const bubble = document.createElement("div");
        bubble.className = "bubble";
        row.append(bubble);
        rows.push(row);
        h.el.append(row);
      }
      await Promise.resolve();

      const row20 = rows[20];
      expect(h.el.scrollToKey("msg-20", { align: "start" })).toBe(true);
      const offsetBefore = h.rowTopInViewport(row20);

      const qsSpy = vi.spyOn(h.el, "querySelectorAll");

      const toolbar = document.createElement("div");
      toolbar.className = "hover-toolbar";
      toolbar.textContent = "Reply";
      row20.append(toolbar);
      await Promise.resolve();

      const reaction = document.createElement("span");
      reaction.textContent = "+1";
      row20.querySelector(".bubble")!.append(reaction);
      await Promise.resolve();

      toolbar.remove();
      reaction.remove();
      await Promise.resolve();

      expect(qsSpy).not.toHaveBeenCalled();

      const banner = document.createElement("div");
      banner.setAttribute("data-h", "80");
      banner.textContent = "Load earlier messages";
      h.el.prepend(banner);
      await Promise.resolve();

      expect(qsSpy).toHaveBeenCalled();
      expect(Math.abs(h.rowTopInViewport(row20) - offsetBefore)).toBeLessThan(1);

      qsSpy.mockClear();
      banner.remove();
      await Promise.resolve();

      expect(qsSpy).toHaveBeenCalled();
      expect(Math.abs(h.rowTopInViewport(row20) - offsetBefore)).toBeLessThan(1);
    } finally {
      h.cleanup();
    }
  });

  it("MF-4 & C-3: preserves smooth scrollToKey programmatic state across intermediate frames and clears on scrollend, rolling 600ms timeout, or user interruption", async () => {
    vi.useFakeTimers();
    const h = createVirtualScrollHarness(400, "bottom");
    try {
      for (let i = 0; i < 40; i += 1) {
        h.el.append(makeRow(`sm-${i}`, 50));
      }
      await Promise.resolve();
      expect(h.el.scrollTop).toBe(1600);

      const reachStarts: number[] = [];
      const stickChanges: MkStickChangeDetail[] = [];
      h.el.addEventListener("mk-reach-start", (e) => reachStarts.push((e as CustomEvent<MkReachStartDetail>).detail.scrollTop));
      h.el.addEventListener("mk-stick-change", (e) => stickChanges.push((e as CustomEvent<MkStickChangeDetail>).detail));

      const scrollToMock = vi.fn();
      h.el.scrollTo = scrollToMock as unknown as typeof h.el.scrollTo;

      expect(h.el.scrollToKey("sm-2", { align: "start", behavior: "smooth" })).toBe(true);
      expect(scrollToMock).toHaveBeenCalledWith({ top: 100, behavior: "smooth" });
      stickChanges.length = 0;

      for (const pos of [1200, 700, 300]) {
        vi.advanceTimersByTime(350);
        h.el.scrollTop = pos;
        h.el.dispatchEvent(new Event("scroll"));
      }
      expect(reachStarts).toHaveLength(0);
      expect(stickChanges).toHaveLength(0);

      vi.advanceTimersByTime(600);
      h.el.scrollTop = 250;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachStarts).toEqual([250]);

      h.el.scrollToEnd({ stick: true });
      reachStarts.length = 0;
      expect(h.el.scrollToKey("sm-4", { align: "start", behavior: "smooth" })).toBe(true);
      h.el.scrollTop = 500;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachStarts).toHaveLength(0);

      h.el.dispatchEvent(new Event("scrollend"));
      h.el.scrollTop = 450;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachStarts).toEqual([450]);

      h.el.scrollToEnd({ stick: true });
      reachStarts.length = 0;
      expect(h.el.scrollToKey("sm-4", { align: "start", behavior: "smooth" })).toBe(true);
      h.el.scrollTop = 600;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachStarts).toHaveLength(0);

      h.el.dispatchEvent(new Event("pointerdown"));
      h.el.scrollTop = 550;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachStarts).toEqual([550]);

      h.el.scrollToEnd({ stick: true });
      reachStarts.length = 0;
      expect(h.el.scrollToKey("sm-4", { align: "start", behavior: "smooth" })).toBe(true);
      h.el.scrollTop = 200;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachStarts).toHaveLength(0);

      h.el.scrollTop = 180;
      h.el.dispatchEvent(new Event("scroll"));
      expect(reachStarts).toEqual([180]);

      h.el.scrollToEnd({ stick: true });
      expect(h.el.scrollToKey("sm-4", { align: "start", behavior: "smooth" })).toBe(true);
      h.el.remove();
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      h.cleanup();
    }
  });
});
