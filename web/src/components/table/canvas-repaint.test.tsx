import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  Object.defineProperty(window.navigator, "userAgent", {
    value: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36",
    configurable: true,
  });
});

import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import type { Row } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import { TableCoreGrid } from "./grid";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

interface RecordedCanvas {
  backTexts: string[];
  frontDraws: number;
  backFullClears: number;
}

function installFakeCanvas2D(): RecordedCanvas {
  const recorded: RecordedCanvas = {
    backTexts: [],
    frontDraws: 0,
    backFullClears: 0,
  };
  const contexts = new WeakMap<HTMLCanvasElement, CanvasRenderingContext2D>();
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(function (this: HTMLCanvasElement, kind: string) {
    if (kind !== "2d") return null;
    const existing = contexts.get(this);
    if (existing) return existing;
    const isFront = this.dataset?.testid === "canvas-grid-surface";
    const ctx = {
      font: "",
      fillStyle: "",
      strokeStyle: "",
      lineWidth: 1,
      textBaseline: "middle",
      textAlign: "left",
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
      fill() {},
      stroke() {},
      setLineDash() {},
      strokeRect() {},
      clearRect() {},
      roundRect() {},
      createLinearGradient() {
        return { addColorStop() {} };
      },
      measureText(text: string) {
        return { width: text.length * 7 };
      },
      fillRect(_x: number, _y: number, w: number, h: number) {
        if (!isFront && w >= 400 && h >= 400) {
          recorded.backFullClears += 1;
        }
      },
      fillText(text: string) {
        if (!isFront) {
          recorded.backTexts.push(String(text));
        }
      },
      drawImage() {
        if (isFront) {
          recorded.frontDraws += 1;
        }
      },
    } as unknown as CanvasRenderingContext2D;
    contexts.set(this, ctx);
    return ctx;
  });
  return recorded;
}

beforeEach(() => {
  chooseLocale("en");
  window.localStorage.clear();
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    width: 960,
    height: 600,
    top: 0,
    left: 0,
    right: 960,
    bottom: 600,
    x: 0,
    y: 0,
    toJSON: () => ({}),
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  chooseLocale("");
});

describe("Canvas 2D repaint invalidation (Opus M1)", () => {
  it("repaints conflict '!' badge and same-row-count refetched values without mouseMove or scroll while keeping selectionOnly fast path", async () => {
    const user = userEvent.setup();
    const recorded = installFakeCanvas2D();
    const table = structuredClone(tableFixture);
    let currentRows: Row[] = [
      { rowID: "r1", etag: "e1", values: { name: "AlphaValue", amount: 10 } },
      { rowID: "r2", etag: "e2", values: { name: "SecondRow", amount: 20 } },
    ];

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: currentRows.length }], pagination: { has_more_before: false, has_more_after: false } });
      }
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: table.id,
          viewID: table.defaultView.view.id,
          viewETag: table.defaultView.viewETag,
          queryRev: table.defaultView.queryRev,
          definitionETag: table.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(table, body.fields ?? []),
          items: currentRows.map((row) => ({ ...row, values: { ...row.values } })),
          total: currentRows.length,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    });

    vi.spyOn(client, "PATCH").mockImplementation(async () =>
      ok({
        status: "failed",
        requestID: "req_m1_conflict",
        error: {
          code: "cell_conflict",
          message: "Changed elsewhere",
          rowID: "r1",
          current: { name: "RemoteWinner" },
        },
        items: [],
      }),
    );

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(recorded.backTexts).toContain("AlphaValue"));

    const clearsBeforeArrow = recorded.backFullClears;
    await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
    const proxy = screen.getByTestId("grid-ime-proxy");
    fireEvent.keyDown(proxy, { key: "ArrowDown" });
    expect(document.getElementById("table-cell-r2-name")?.getAttribute("aria-selected")).toBe("true");
    expect(recorded.backFullClears).toBe(clearsBeforeArrow);

    recorded.backTexts.length = 0;
    const nameCell = screen.getByRole("gridcell", { name: "Name · r1" });
    await user.dblClick(nameCell);
    const input = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(input);
    await user.type(input, "LocalEdit{Enter}");

    await waitFor(() => expect(recorded.backTexts).toContain("!"));

    recorded.backTexts.length = 0;
    currentRows = [
      { rowID: "r1", etag: "e3", values: { name: "AlphaValue", amount: 10 } },
      { rowID: "r2", etag: "e4", values: { name: "BetaValue", amount: 20 } },
    ];
    await act(async () => {
      await cache.invalidateQueries({ queryKey: ["table-core", table.id] });
    });

    await waitFor(() => expect(recorded.backTexts).toContain("BetaValue"));
    cache.clear();
  });

  it("keeps canvas outside scrollRef without sticky, paints synchronously on scroll, mutes hover while scrolling, and avoids settle re-renders on standard tables", async () => {
    const recorded = installFakeCanvas2D();
    const table = structuredClone(tableFixture);
    const currentRows: Row[] = Array.from({ length: 40 }, (_, index) => ({
      rowID: `r${index + 1}`,
      etag: `e${index + 1}`,
      values: { name: `Row ${index + 1}`, amount: (index + 1) * 10 },
    }));

    vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
    vi.spyOn(client, "POST").mockImplementation(async (path: string, rawOptions) => {
      const body = (rawOptions as { body: { fields?: string[]; aggregate?: unknown[] } }).body;
      if (body.aggregate) {
        return ok({ kind: "aggregate", items: [{ total: currentRows.length }], pagination: { has_more_before: false, has_more_after: false } });
      }
      if (path === "/api/v1/workspace/tables/{id}/rows/window") {
        return ok({
          tableID: table.id,
          viewID: table.defaultView.view.id,
          viewETag: table.defaultView.viewETag,
          queryRev: table.defaultView.queryRev,
          definitionETag: table.definitionETag,
          optionsRev: 0,
          fields: fieldHeaders(table, body.fields ?? []),
          items: currentRows.map((row) => ({ ...row, values: { ...row.values } })),
          total: currentRows.length,
          offset: 0,
          hasMore: false,
        });
      }
      return ok({ kind: "exact", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []), items: [] });
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <TableCoreGrid node={gridNode} />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(recorded.backTexts).toContain("Row 1"));

    const canvas = screen.getByTestId("canvas-grid-surface");
    const grid = screen.getByRole("grid");
    const scroller = grid.parentElement as HTMLDivElement;
    expect(scroller.contains(canvas)).toBe(false);
    expect(canvas.parentElement).toBe(scroller.parentElement);
    expect(canvas.className).not.toContain("sticky");
    expect(canvas.className).toContain("absolute");

    Object.defineProperty(scroller, "scrollHeight", { value: 2000, configurable: true });
    Object.defineProperty(scroller, "clientHeight", { value: 600, configurable: true });
    Object.defineProperty(scroller, "scrollWidth", { value: 1200, configurable: true });
    Object.defineProperty(scroller, "clientWidth", { value: 960, configurable: true });

    const rafSpy = vi.spyOn(window, "requestAnimationFrame").mockImplementation(() => 999);
    const drawsBeforeScroll = recorded.frontDraws;
    const clearsBeforeScroll = recorded.backFullClears;

    scroller.scrollTop = 102;
    fireEvent.scroll(scroller);

    expect(recorded.frontDraws).toBeGreaterThan(drawsBeforeScroll);
    expect(recorded.backFullClears).toBeGreaterThan(clearsBeforeScroll);
    expect(rafSpy).not.toHaveBeenCalled();

    const clearsDuringScroll = recorded.backFullClears;
    fireEvent.mouseMove(scroller, { clientX: 120, clientY: 80 });
    expect(recorded.backFullClears).toBe(clearsDuringScroll);

    const drawsAfterScroll = recorded.frontDraws;
    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 150));
    });
    expect(recorded.frontDraws).toBe(drawsAfterScroll);

    fireEvent.mouseMove(scroller, { clientX: 120, clientY: 80 });
    await waitFor(() => expect(recorded.backFullClears).toBeGreaterThan(clearsDuringScroll));

    Object.defineProperty(window, "devicePixelRatio", { value: 2, configurable: true });
    fireEvent(window, new Event("resize"));
    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 150));
    });
    const clearsBeforeSubpixel = recorded.backFullClears;
    scroller.scrollTop = 102.4;
    fireEvent.scroll(scroller);
    const clearsAfterSnap = recorded.backFullClears;
    expect(clearsAfterSnap).toBeGreaterThan(clearsBeforeSubpixel);
    scroller.scrollTop = 102.6;
    fireEvent.scroll(scroller);
    expect(recorded.backFullClears).toBe(clearsAfterSnap);

    Object.defineProperty(window, "devicePixelRatio", { value: 1, configurable: true });
    rafSpy.mockRestore();
    cache.clear();
  });
});
