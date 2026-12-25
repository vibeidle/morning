import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import type { Row, Table } from "@/lib/workspace-rows";
import { errorsChinese, errorsEnglish } from "@/locales/errors";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders } from "@/test/row-fixtures";
import {
  buildGanttPatchValues,
  buildGanttTimeline,
  computeGanttBar,
  computeGanttDragPreview,
  computeGanttHorizonChunk,
  cullVisibleTicks,
  dayToX,
  xToDay,
  type GanttScale,
} from "./gantt-layout";
import { addDaysToDayKey } from "./calendar-layout";
import { GanttView } from "./gantt-view";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

function ganttTable(withTime = true): Table {
  const fields: Table["fields"] = [
    { id: "fld_title", name: "Title", kind: "text", description: "", writable: true, sortable: true, groupable: false, operators: ["eq"], fullTextEligible: true, fullTextSelected: true, orderedIndex: true, membershipIndex: false, config: {} },
    { id: "fld_stage", name: "Stage", kind: "select", description: "", writable: true, sortable: true, groupable: true, operators: ["eq"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { options: [{ id: "opt_plan", name: "Plan", color: "blue" }, { id: "opt_ship", name: "Ship", color: "green" }] } },
    { id: "fld_start", name: "Start", kind: "date", description: "", writable: true, sortable: true, groupable: false, operators: ["eq"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { withTime, ...(withTime ? { timezone: "UTC" } : {}) } },
    { id: "fld_end", name: "End", kind: "date", description: "", writable: true, sortable: true, groupable: false, operators: ["eq"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { withTime, ...(withTime ? { timezone: "UTC" } : {}) } },
    { id: "fld_created", name: "Created", kind: "createdAt", description: "", writable: false, sortable: true, groupable: false, operators: ["eq"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: {} },
  ];
  const fieldOrder = fields.map(f => f.id);
  const ganttView: Table["defaultView"] = {
    isDefault: true,
    status: "ready",
    viewETag: "vg_1",
    queryRev: "qg_1",
    issues: [],
    view: {
      id: "view_gantt",
      name: "Gantt",
      layout: "gantt",
      dateFieldID: "fld_start",
      endDateFieldID: "fld_end",
      groupByFieldID: "fld_stage",
      ganttScale: "day",
      ganttRowMode: "all_rows",
      fieldOrder,
      hidden: [],
      widths: {},
      sort: [],
    },
  };
  return {
    id: "tbl_gantt",
    path: "/Gantt.data",
    name: "Gantt",
    primary: "fld_title",
    definitionETag: "def_g1",
    tableETag: "tbl_g1",
    optionsRev: 1,
    fields,
    views: [{ id: "view_gantt", name: "Gantt", viewETag: "vg_1", queryRev: "qg_1", isDefault: true, status: "ready" }],
    defaultView: ganttView,
    indexes: [],
    fullText: ["fld_title"],
  };
}

beforeEach(() => {
  chooseLocale("en");
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    width: 1140,
    height: 600,
    top: 0,
    left: 0,
    right: 1140,
    bottom: 600,
    x: 0,
    y: 0,
    toJSON: () => ({}),
  });
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

it("gantt-layout supports all 5 scales, horizontal tick culling, clamping start <= end, and HH:mm:ss preservation", () => {
  const scales: GanttScale[] = ["day", "week", "month", "quarter", "year"];
  let prevPxPerDay = Infinity;
  for (const scale of scales) {
    const tl = buildGanttTimeline(scale, "2026-03-15", "en-US");
    expect(tl.pxPerDay).toBeLessThan(prevPxPerDay);
    prevPxPerDay = tl.pxPerDay;
    expect(tl.upperTicks.length).toBeGreaterThan(0);
    expect(tl.lowerTicks.length).toBeGreaterThan(0);
    const x = dayToX("2026-03-15", tl.originDay, tl.pxPerDay);
    expect(xToDay(x, tl.originDay, tl.pxPerDay)).toBe("2026-03-15");
    const culled = cullVisibleTicks(tl.lowerTicks, x, 600, 100);
    expect(culled.length).toBeGreaterThan(0);
    expect(culled.length).toBeLessThan(tl.lowerTicks.length);
  }

  const bar = computeGanttBar("2026-03-10", "2026-03-14", true, "2026-03-01", 40);
  expect(bar).toEqual({ kind: "bar", startDay: "2026-03-10", endDay: "2026-03-14", left: 360, width: 200 });

  const milestone = computeGanttBar("2026-03-10", undefined, true, "2026-03-01", 40);
  expect(milestone.kind).toBe("milestone");

  const unscheduled = computeGanttBar(undefined, undefined, true, "2026-03-01", 40);
  expect(unscheduled.kind).toBe("unscheduled");

  const clampedStart = computeGanttDragPreview("resize-start", "2026-03-10", "2026-03-12", 10);
  expect(clampedStart).toEqual({ startDay: "2026-03-12", endDay: "2026-03-12", startDeltaDays: 2, endDeltaDays: 0 });

  const clampedEnd = computeGanttDragPreview("resize-end", "2026-03-10", "2026-03-12", -10);
  expect(clampedEnd).toEqual({ startDay: "2026-03-10", endDay: "2026-03-10", startDeltaDays: 0, endDeltaDays: -2 });

  const startField = { id: "fld_start", kind: "date", config: { withTime: true } };
  const endField = { id: "fld_end", kind: "date", config: { withTime: true } };
  const patch = buildGanttPatchValues({
    kind: "move",
    preview: computeGanttDragPreview("move", "2026-03-10", "2026-03-12", 3),
    startField,
    endField,
    canWriteStart: true,
    canWriteEnd: true,
    rawStart: "2026-03-10T09:15:45Z",
    rawEnd: "2026-03-12T18:30:20Z",
  });
  expect(patch.set).toEqual({
    fld_start: "2026-03-13T09:15:45Z",
    fld_end: "2026-03-15T18:30:20Z",
  });
});

it("GanttView renders 5 scales, collapsible groups, today line, all_rows quick-schedule & off-screen jump, visible_horizon dateRange, and drag move/resize", async () => {
  const user = userEvent.setup();
  const table = ganttTable(true);
  const rows: Row[] = [
    { rowID: "r_main", etag: "e1", values: { fld_title: "Core build", fld_stage: "opt_plan", fld_start: "2026-03-14T09:30:15Z", fld_end: "2026-03-16T17:45:00Z" } },
    { rowID: "r_far_right", etag: "e2", values: { fld_title: "Far future launch", fld_stage: "opt_ship", fld_start: "2026-05-20T09:00:00Z", fld_end: "2026-05-25T17:00:00Z" } },
    { rowID: "r_undated", etag: "e3", values: { fld_title: "Unplanned spike", fld_stage: "opt_plan" } },
  ];

  const windowCalls: Array<Record<string, unknown>> = [];
  const patchUpdates: Array<Record<string, unknown>> = [];
  const persisted: Array<Record<string, unknown>> = [];
  const opened: string[] = [];

  vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
    const body = (options as { body: Record<string, unknown> }).body;
    if (path === "/api/v1/workspace/tables/{id}/rows/window") {
      windowCalls.push(body);
      const items = body.dateRange ? rows.slice(0, 1) : rows;
      return ok({
        tableID: table.id,
        definitionETag: table.definitionETag,
        optionsRev: 1,
        fields: fieldHeaders(table, (body.fields as string[]) ?? []),
        items,
        offset: 0,
        hasMore: false,
      });
    }
    throw new Error(`Unexpected POST ${path}`);
  });

  vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { updates: Array<Record<string, unknown>> } }).body;
    patchUpdates.push(body.updates[0]);
    return ok({ status: "committed", items: [{ rowID: body.updates[0].row, action: "update", status: "applied" }] });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <GanttView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={id => opened.push(id)}
        onPersistPresentation={patch => persisted.push(patch as Record<string, unknown>)}
      />
    </QueryClientProvider>,
  );

  expect((await screen.findAllByText("Core build")).length).toBeGreaterThanOrEqual(2);
  expect(document.querySelector("[data-gantt-today-line]")).toBeTruthy();
  expect(windowCalls[0]?.dateRange).toBeUndefined();

  const jumpRightBtn = document.querySelector('[data-gantt-jump="right"]') as HTMLButtonElement | null;
  expect(jumpRightBtn).toBeTruthy();

  const scheduleBtn = document.querySelector('[data-gantt-schedule="r_undated"]') as HTMLButtonElement;
  expect(scheduleBtn).toBeTruthy();
  await user.click(scheduleBtn);
  await waitFor(() => expect(patchUpdates).toHaveLength(1));
  expect(patchUpdates[0].row).toBe("r_undated");

  const barEl = document.querySelector('[data-gantt-bar="r_main"]') as HTMLElement;
  fireEvent.pointerDown(barEl, { clientX: 200 });
  fireEvent.pointerMove(window, { clientX: 280 });
  expect(document.querySelector("[data-gantt-drag-tooltip]")?.textContent).toBe("2026-03-16 → 2026-03-18");
  fireEvent.pointerUp(window);

  await waitFor(() => expect(patchUpdates).toHaveLength(2));
  expect(patchUpdates[1]).toMatchObject({
    row: "r_main",
    set: {
      fld_start: "2026-03-16T09:30:15Z",
      fld_end: "2026-03-18T17:45:00Z",
    },
  });

  const rightHandle = barEl.querySelector('[data-gantt-resize="end"]') as HTMLElement;
  fireEvent.pointerDown(rightHandle, { clientX: 300 });
  fireEvent.pointerMove(window, { clientX: 380 });
  fireEvent.pointerUp(window);

  await waitFor(() => expect(patchUpdates).toHaveLength(3));
  expect(patchUpdates[2]).toMatchObject({
    row: "r_main",
    set: {
      fld_end: "2026-03-18T17:45:00Z",
    },
  });

  const leftHandle = barEl.querySelector('[data-gantt-resize="start"]') as HTMLElement;
  fireEvent.pointerDown(leftHandle, { clientX: 200 });
  fireEvent.pointerMove(window, { clientX: 600 });
  fireEvent.pointerUp(window);

  await waitFor(() => expect(patchUpdates).toHaveLength(4));
  expect(patchUpdates[3]).toMatchObject({
    row: "r_main",
    set: {
      fld_start: "2026-03-16T09:30:15Z",
    },
  });

  const planGroupBtn = document.querySelector('[data-gantt-group="opt_plan"]') as HTMLButtonElement;
  expect(planGroupBtn.getAttribute("aria-expanded")).toBe("true");
  await user.click(planGroupBtn);
  expect(planGroupBtn.getAttribute("aria-expanded")).toBe("false");
  expect(document.querySelector('[data-gantt-row-title="r_main"]')).toBeNull();
  await user.click(planGroupBtn);
  expect(document.querySelector('[data-gantt-row-title="r_main"]')).toBeTruthy();

  await user.click(screen.getByRole("button", { name: "Core build" }));
  expect(opened).toEqual(["r_main"]);

  await user.click(screen.getByRole("button", { name: wt("GanttRowModeVisible") }));
  await waitFor(() => expect(windowCalls.some(call => Boolean(call.dateRange))).toBe(true));

  await user.click(screen.getByRole("button", { name: wt("GanttScaleQuarter") }));
  expect(persisted).toEqual([{ ganttRowMode: "visible_horizon" }, { ganttScale: "quarter" }]);
});

it("GanttView consumes >500 rows across subsequent window pages with rowID dedup and explicit load-more", async () => {
  const user = userEvent.setup();
  const table = ganttTable(false);
  table.defaultView.view.groupByFieldID = undefined;
  table.defaultView.view.ganttScale = "month";

  const page1Rows: Row[] = Array.from({ length: 500 }, (_, i) => ({
    rowID: `r_g_${i + 1}`,
    etag: `eg_${i + 1}`,
    values: { fld_title: `Task ${i + 1}`, fld_start: "2026-03-10", fld_end: "2026-03-12" },
  }));
  const page2Rows: Row[] = [
    page1Rows[499],
    {
      rowID: "r_g_501",
      etag: "eg_501",
      values: { fld_title: "Task 501 final", fld_start: "2026-03-14", fld_end: "2026-03-16" },
    },
  ];
  const requestedOffsets: number[] = [];

  vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
    if (path !== "/api/v1/workspace/tables/{id}/rows/window") {
      throw new Error(`Unexpected POST ${path}`);
    }
    const body = (options as { body: { fields?: string[]; offset?: number } }).body;
    const offset = body.offset ?? 0;
    requestedOffsets.push(offset);
    const isFirst = offset === 0;
    return ok({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(table, body.fields ?? []),
      items: isFirst ? page1Rows : page2Rows,
      total: 501,
      offset,
      ...(isFirst ? { nextOffset: 500, hasMore: true } : { hasMore: false }),
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <GanttView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );

  expect((await screen.findAllByText("Task 1")).length).toBeGreaterThanOrEqual(1);
  const loadMoreBtn = await screen.findByRole("button", { name: wt("LoadMoreCards") });
  expect(loadMoreBtn).toBeTruthy();

  await user.click(loadMoreBtn);
  await waitFor(() => expect(requestedOffsets).toEqual([0, 500]));
  await waitFor(() => expect(screen.queryByRole("button", { name: wt("LoadMoreCards") })).toBeNull());
  expect(screen.getByTestId("gantt-row-count").textContent).toBe("501 / 501");
});

it("GanttView keeps lower ticks, today line, and bars visible on initial Month mount and when switching scales from a large scrollLeft", async () => {
  const user = userEvent.setup();
  const table = ganttTable(false);
  table.defaultView.view.ganttScale = "month";
  const rows: Row[] = [
    { rowID: "r_m1", etag: "em1", values: { fld_title: "Launch milestone", fld_stage: "opt_plan", fld_start: "2026-03-12", fld_end: "2026-03-22" } },
  ];

  let resolveFirstLoad!: () => void;
  const firstLoadGate = new Promise<void>(resolve => { resolveFirstLoad = resolve; });

  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    await firstLoadGate;
    const body = (options as { body: { fields?: string[] } }).body;
    return ok({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(table, body.fields ?? []),
      items: rows,
      total: 1,
      offset: 0,
      hasMore: false,
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <GanttView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );

  resolveFirstLoad();
  expect((await screen.findAllByText("Launch milestone")).length).toBeGreaterThanOrEqual(2);

  const assertTimelineVisible = () => {
    const scrollEl = document.querySelector("[data-gantt-scroll]") as HTMLDivElement;
    expect(scrollEl).toBeTruthy();
    const lowerTicks = document.querySelectorAll("[data-gantt-lower-tick]");
    expect(lowerTicks.length).toBeGreaterThan(0);
    const todayLine = document.querySelector("[data-gantt-today-line]") as HTMLElement;
    expect(todayLine).toBeTruthy();
    const todayLeft = Number.parseFloat(todayLine.style.left);
    expect(scrollEl.scrollLeft).toBeGreaterThanOrEqual(0);
    expect(Math.abs(todayLeft - (scrollEl.scrollLeft + 900 * 0.4))).toBeLessThanOrEqual(500);
    const bar = document.querySelector('[data-gantt-bar="r_m1"]') as HTMLElement;
    expect(bar).toBeTruthy();
    const barLeft = Number.parseFloat(bar.style.left);
    const barWidth = Number.parseFloat(bar.style.width);
    expect(barLeft + barWidth).toBeGreaterThanOrEqual(scrollEl.scrollLeft);
    expect(barLeft).toBeLessThanOrEqual(scrollEl.scrollLeft + 900);
  };

  assertTimelineVisible();

  await user.click(screen.getByRole("button", { name: wt("GanttScaleWeek") }));
  assertTimelineVisible();

  const scrollEl = document.querySelector("[data-gantt-scroll]") as HTMLDivElement;
  scrollEl.scrollLeft = 3000;
  fireEvent.scroll(scrollEl);

  for (const labelKey of ["GanttScaleMonth", "GanttScaleQuarter", "GanttScaleYear", "GanttScaleDay"] as const) {
    await user.click(screen.getByRole("button", { name: wt(labelKey) }));
    assertTimelineVisible();
  }

  const todayBadge = document.querySelector("[data-gantt-today-line] span") as HTMLElement;
  expect(todayBadge).toBeTruthy();
  expect(todayBadge.className).toContain("whitespace-nowrap");
});

it("GanttView stops auto-pagination when page 2 fails asynchronously instead of looping infinitely, and allows manual Retry", async () => {
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(600);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1140);
  const user = userEvent.setup();
  const table = ganttTable(false);
  table.defaultView.view.groupByFieldID = undefined;
  table.defaultView.view.ganttScale = "month";

  const page1Rows: Row[] = Array.from({ length: 5 }, (_, i) => ({
    rowID: `r_err_${i + 1}`,
    etag: `ee_${i + 1}`,
    values: { fld_title: `Batch1 Task ${i + 1}`, fld_start: "2026-03-10", fld_end: "2026-03-14" },
  }));
  const page2Rows: Row[] = [
    { rowID: "r_err_6", etag: "ee_6", values: { fld_title: "Batch2 Task 6", fld_start: "2026-03-15", fld_end: "2026-03-18" } },
  ];

  let page2Attempts = 0;
  let shouldFailPage2 = true;

  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { fields?: string[]; offset?: number } }).body;
    const offset = body.offset ?? 0;
    if (offset === 0) {
      return ok({
        tableID: table.id,
        definitionETag: table.definitionETag,
        optionsRev: 1,
        fields: fieldHeaders(table, body.fields ?? []),
        items: page1Rows,
        total: 6,
        offset: 0,
        nextOffset: 5,
        hasMore: true,
      });
    }
    page2Attempts++;
    await new Promise(resolve => setTimeout(resolve, 40));
    if (shouldFailPage2) {
      throw new Error("Simulated page 2 failure");
    }
    return ok({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(table, body.fields ?? []),
      items: page2Rows,
      total: 6,
      offset: 5,
      hasMore: false,
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <GanttView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );

  expect((await screen.findAllByText("Batch1 Task 1")).length).toBeGreaterThanOrEqual(1);
  expect(await screen.findByText("Simulated page 2 failure")).toBeTruthy();

  await new Promise(resolve => setTimeout(resolve, 350));
  expect(page2Attempts).toBe(1);

  shouldFailPage2 = false;
  await user.click(screen.getByRole("button", { name: wt("Retry") }));
  expect((await screen.findAllByText("Batch2 Task 6")).length).toBeGreaterThanOrEqual(1);
  expect(page2Attempts).toBe(2);
});

it("GanttView visible_horizon centers before first fetch, buffers small horizontal scrolls with zero refetch/Loading flash, and pads UTC bounds", async () => {
  const table = ganttTable(true);
  table.defaultView.view.groupByFieldID = undefined;
  table.defaultView.view.ganttScale = "day";
  table.defaultView.view.ganttRowMode = "visible_horizon";

  const mainRow: Row = {
    rowID: "r_vis_1",
    etag: "ev_1",
    values: { fld_title: "Horizon Core", fld_start: "2026-03-14T09:00:00Z", fld_end: "2026-03-16T17:00:00Z" },
  };
  const farRow: Row = {
    rowID: "r_vis_2",
    etag: "ev_2",
    values: { fld_title: "Horizon May", fld_start: "2026-05-10T09:00:00Z", fld_end: "2026-05-12T17:00:00Z" },
  };

  const requests: Array<{ from: string; to: string }> = [];
  let releaseSecondChunk: (() => void) | undefined;

  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { fields?: string[]; dateRange?: { from: string; to: string } } }).body;
    if (body.dateRange) {
      requests.push({ from: body.dateRange.from, to: body.dateRange.to });
    }
    if (requests.length >= 2) {
      await new Promise<void>(resolve => {
        releaseSecondChunk = resolve;
      });
      return ok({
        tableID: table.id,
        definitionETag: table.definitionETag,
        optionsRev: 1,
        fields: fieldHeaders(table, body.fields ?? []),
        items: [farRow],
        total: 1,
        offset: 0,
        hasMore: false,
      });
    }
    return ok({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(table, body.fields ?? []),
      items: [mainRow],
      total: 1,
      offset: 0,
      hasMore: false,
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <GanttView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );

  expect((await screen.findAllByText("Horizon Core")).length).toBeGreaterThanOrEqual(2);
  expect(requests).toHaveLength(1);
  const tl = buildGanttTimeline("day", "2026-03-15", "en-US");
  const scrollEl = document.querySelector("[data-gantt-scroll]") as HTMLDivElement;
  const expectedChunk = computeGanttHorizonChunk("day", scrollEl.scrollLeft, 900, tl.originDay, tl.pxPerDay);
  expect(requests[0].from).toBe(`${addDaysToDayKey(expectedChunk.fromDay, -1)}T00:00:00Z`);
  expect(requests[0].to).toBe(`${addDaysToDayKey(expectedChunk.toDay, 1)}T00:00:00Z`);
  expect(Date.parse(requests[0].from)).toBeLessThan(Date.parse("2026-03-15T00:00:00Z"));
  expect(Date.parse(requests[0].to)).toBeGreaterThan(Date.parse("2026-03-15T00:00:00Z"));

  const startLeft = scrollEl.scrollLeft;
  scrollEl.scrollLeft = startLeft + 45;
  fireEvent.scroll(scrollEl);

  expect(screen.queryByText(wt("Loading"))).toBeNull();
  expect(screen.getAllByText("Horizon Core").length).toBeGreaterThanOrEqual(2);
  expect(requests).toHaveLength(1);

  scrollEl.scrollLeft = startLeft + 2500;
  fireEvent.scroll(scrollEl);

  await waitFor(() => expect(requests).toHaveLength(2));
  expect(screen.queryByText(wt("Loading"))).toBeNull();
  expect(screen.getAllByText("Horizon Core").length).toBeGreaterThanOrEqual(2);

  releaseSecondChunk?.();
  expect((await screen.findAllByText("Horizon May")).length).toBeGreaterThanOrEqual(2);
});

it("GanttView invalidates cached rows after drag write conflict so stale schedule refreshes", async () => {
  const table = ganttTable(false);
  table.defaultView.view.groupByFieldID = undefined;
  table.defaultView.view.ganttScale = "day";
  let windowCalls = 0;

  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    windowCalls++;
    const body = (options as { body: { fields?: string[] } }).body;
    const items: Row[] = [
      {
        rowID: "r_gconf",
        etag: `egc_${windowCalls}`,
        values: {
          fld_title: windowCalls === 1 ? "Stale task" : "Synced task",
          fld_start: "2026-03-14",
          fld_end: "2026-03-16",
        },
      },
    ];
    return ok({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(table, body.fields ?? []),
      items,
      total: 1,
      offset: 0,
      hasMore: false,
    });
  });

  vi.spyOn(client, "PATCH").mockResolvedValue(
    ok({
      status: "failed",
      items: [],
      error: { code: "cell_conflict", message: "Observed cells differ" },
    }),
  );

  chooseLocale("zh-Hans");
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <GanttView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );

  expect((await screen.findAllByText("Stale task")).length).toBeGreaterThanOrEqual(2);
  const barEl = document.querySelector('[data-gantt-bar="r_gconf"]') as HTMLElement;
  fireEvent.pointerDown(barEl, { clientX: 200 });
  fireEvent.pointerMove(window, { clientX: 280 });
  fireEvent.pointerUp(window);

  expect(await screen.findByText(errorsChinese["workspace.cell_conflict"])).toBeTruthy();
  act(() => { chooseLocale("en"); });
  expect(await screen.findByText(errorsEnglish["workspace.cell_conflict"])).toBeTruthy();
  expect((await screen.findAllByText("Synced task")).length).toBeGreaterThanOrEqual(2);
  expect(windowCalls).toBeGreaterThanOrEqual(2);
});
