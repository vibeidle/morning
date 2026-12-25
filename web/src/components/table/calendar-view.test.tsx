import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import type { Row, Table } from "@/lib/workspace-rows";
import { errorsChinese, errorsEnglish } from "@/locales/errors";
import { chooseLocale } from "@/locales/locale-state";
import { formatMessage } from "@/locales/format-message";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders } from "@/test/row-fixtures";
import {
  computeCalendarWindow,
  extractDayKey,
  packWeekEvents,
  shiftDateValueByDays,
  type CalendarEventInput,
} from "./calendar-layout";
import { CalendarView } from "./calendar-view";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

function makeTransfer() {
  return {
    data: {} as Record<string, string>,
    get types() { return Object.keys(this.data); },
    setData(k: string, v: string) { this.data[k] = v; },
    getData(k: string) { return this.data[k] ?? ""; },
    effectAllowed: "move",
    dropEffect: "move",
  };
}

function calendarTable(withTime = true): Table {
  const fields: Table["fields"] = [
    { id: "fld_title", name: "Title", kind: "text", description: "", writable: true, sortable: true, groupable: false, operators: ["eq"], fullTextEligible: true, fullTextSelected: true, orderedIndex: true, membershipIndex: false, config: {} },
    { id: "fld_start", name: "Start", kind: "date", description: "", writable: true, sortable: true, groupable: false, operators: ["eq", "isEmpty"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { withTime, ...(withTime ? { timezone: "UTC" } : {}) } },
    { id: "fld_end", name: "End", kind: "date", description: "", writable: true, sortable: true, groupable: false, operators: ["eq", "isEmpty"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { withTime, ...(withTime ? { timezone: "UTC" } : {}) } },
    { id: "fld_created", name: "Created", kind: "createdAt", description: "", writable: false, sortable: true, groupable: false, operators: ["eq"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: {} },
  ];
  const fieldOrder = fields.map(f => f.id);
  const calView: Table["defaultView"] = {
    isDefault: true,
    status: "ready",
    viewETag: "vc_1",
    queryRev: "qc_1",
    issues: [],
    view: {
      id: "view_cal",
      name: "Calendar",
      layout: "calendar",
      dateFieldID: "fld_start",
      endDateFieldID: "fld_end",
      calendarMode: "month",
      fieldOrder,
      hidden: [],
      widths: {},
      sort: [],
    },
  };
  return {
    id: "tbl_cal",
    path: "/Calendar.data",
    name: "Calendar",
    primary: "fld_title",
    definitionETag: "def_c1",
    tableETag: "tbl_c1",
    optionsRev: 1,
    fields,
    views: [{ id: "view_cal", name: "Calendar", viewETag: "vc_1", queryRev: "qc_1", isDefault: true, status: "ready" }],
    defaultView: calView,
    indexes: [],
    fullText: ["fld_title"],
  };
}

beforeEach(() => {
  chooseLocale("en");
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

it("packWeekEvents packs multi-day & cross-week spans with zero lane overlap and computes +N more overflow", () => {
  const weekDays = ["2026-03-02", "2026-03-03", "2026-03-04", "2026-03-05", "2026-03-06", "2026-03-07", "2026-03-08"];
  const events: CalendarEventInput[] = [
    { rowID: "r1", title: "Cross-week", startDay: "2026-02-27", endDay: "2026-03-10" },
    { rowID: "r2", title: "Mon-Wed", startDay: "2026-03-02", endDay: "2026-03-04" },
    { rowID: "r3", title: "Thu-Fri", startDay: "2026-03-05", endDay: "2026-03-06" },
    { rowID: "r4", title: "Tue-Thu", startDay: "2026-03-03", endDay: "2026-03-05" },
    { rowID: "r5", title: "Wed only", startDay: "2026-03-04", endDay: "2026-03-04" },
  ];

  const packed = packWeekEvents(weekDays, events, 3);
  const byLane = new Map<number, Array<{ colStart: number; colEnd: number }>>();
  for (const seg of packed.allSegments) {
    const list = byLane.get(seg.lane) ?? [];
    for (const existing of list) {
      const overlaps = !(seg.colEnd < existing.colStart || seg.colStart > existing.colEnd);
      expect(overlaps).toBe(false);
    }
    list.push({ colStart: seg.colStart, colEnd: seg.colEnd });
    byLane.set(seg.lane, list);
  }

  const crossSeg = packed.visibleSegments.find(s => s.event.rowID === "r1");
  expect(crossSeg?.continuesLeft).toBe(true);
  expect(crossSeg?.continuesRight).toBe(true);
  expect(crossSeg?.colStart).toBe(0);
  expect(crossSeg?.colEnd).toBe(6);

  const r2 = packed.allSegments.find(s => s.event.rowID === "r2");
  const r3 = packed.allSegments.find(s => s.event.rowID === "r3");
  expect(r2?.lane).toBe(r3?.lane);

  expect(packed.hiddenCounts[2]).toBe(1);
  expect(packed.eventsByCol[2]).toHaveLength(4);
});

it("shiftDateValueByDays preserves HH:mm:ss(.sss) across month boundaries and DST transitions", () => {
  expect(shiftDateValueByDays("2026-02-28", 1, { kind: "date", config: { withTime: false } })).toBe("2026-03-01");
  expect(shiftDateValueByDays("2024-02-28", 1, { kind: "date", config: { withTime: false } })).toBe("2024-02-29");
  expect(shiftDateValueByDays("2026-03-07", 2, { kind: "date", config: { withTime: false } })).toBe("2026-03-09");

  expect(
    shiftDateValueByDays("2026-03-07T09:30:45.123Z", 3, { kind: "date", config: { withTime: true } }),
  ).toBe("2026-03-10T09:30:45.123Z");

  expect(
    shiftDateValueByDays("2026-03-07T14:25:33+08:00", -8, { kind: "date", config: { withTime: true } }),
  ).toBe("2026-02-27T14:25:33+08:00");

  const nyShifted = shiftDateValueByDays("2026-03-07T14:30:45.123Z", 2, {
    kind: "date",
    config: { withTime: true, timezone: "America/New_York" },
  });
  expect(nyShifted).toBe("2026-03-09T13:30:45.123Z");

  const win = computeCalendarWindow("month", "2026-03-15");
  expect(win.fromDay).toBe("2026-02-23");
  expect(win.toDay).toBe("2026-04-06");
});

it("CalendarView queries dateRange window, switches Month/Week/Day, schedules undated drag, reschedules preserving HH:mm:ss, and opens RecordOpenPage", async () => {
  const user = userEvent.setup();
  const table = calendarTable(true);
  const scheduledRows: Row[] = [
    { rowID: "r_timed", etag: "e1", values: { fld_title: "Design review", fld_start: "2026-03-10T09:30:45Z", fld_end: "2026-03-12T17:15:30Z" } },
    { rowID: "r_ov1", etag: "e2", values: { fld_title: "Sync A", fld_start: "2026-03-10T10:00:00Z", fld_end: "2026-03-10T11:00:00Z" } },
    { rowID: "r_ov2", etag: "e3", values: { fld_title: "Sync B", fld_start: "2026-03-10T11:00:00Z", fld_end: "2026-03-10T12:00:00Z" } },
    { rowID: "r_ov3", etag: "e4", values: { fld_title: "Sync C", fld_start: "2026-03-10T13:00:00Z", fld_end: "2026-03-10T14:00:00Z" } },
  ];
  const undatedRows: Row[] = [
    { rowID: "r_un", etag: "eu1", values: { fld_title: "Backlog kickoff" } },
  ];

  const windowRequests: Array<Record<string, unknown>> = [];
  const patchUpdates: Array<Record<string, unknown>> = [];
  const createdRows: Array<Record<string, unknown>> = [];
  const openedRows: string[] = [];
  const persistedModes: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
    const body = (options as { body: Record<string, unknown> }).body;
    if (path === "/api/v1/workspace/tables/{id}/rows/window") {
      windowRequests.push(body);
      const isDateRange = Boolean(body.dateRange);
      const items = isDateRange ? scheduledRows : undatedRows;
      return ok({
        tableID: table.id,
        definitionETag: table.definitionETag,
        optionsRev: 1,
        fields: fieldHeaders(table, (body.fields as string[]) ?? []),
        items,
        total: items.length,
        offset: 0,
        hasMore: false,
      });
    }
    if (path === "/api/v1/workspace/tables/{id}/rows") {
      createdRows.push(body);
      return ok({
        status: "committed",
        committed: true,
        items: [{ rowID: "r_new", action: "insert", status: "applied" }],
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
      <CalendarView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={id => openedRows.push(id)}
        onPersistPresentation={patch => persistedModes.push(patch as Record<string, unknown>)}
      />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("Design review")).toBeTruthy();
  const drReq = windowRequests.find(req => Boolean(req.dateRange));
  expect(drReq?.dateRange).toEqual({
    startField: "fld_start",
    endField: "fld_end",
    from: "2026-02-22T00:00:00Z",
    to: "2026-04-07T00:00:00Z",
    includeUndated: false,
  });

  const moreBtn = screen.getByRole("button", { name: formatMessage(wt("CalendarMoreEvents"), { n: 1 }) });
  await user.click(moreBtn);
  const popover = screen.getByRole("dialog", { name: "2026-03-10" });
  expect(within(popover).getByText("Sync C")).toBeTruthy();
  await user.click(within(popover).getByText("Sync C"));
  expect(openedRows).toEqual(["r_ov3"]);

  const eventBtn = document.querySelector('[data-calendar-event="r_timed"]') as HTMLElement;
  const targetDayCell = document.querySelector('[data-calendar-day="2026-03-13"]') as HTMLElement;
  const rescheduleTransfer = makeTransfer();
  fireEvent.dragStart(eventBtn, { dataTransfer: rescheduleTransfer });
  fireEvent.dragOver(targetDayCell, { dataTransfer: rescheduleTransfer });
  fireEvent.drop(targetDayCell, { dataTransfer: rescheduleTransfer });
  fireEvent.dragEnd(eventBtn, { dataTransfer: rescheduleTransfer });

  await waitFor(() => expect(patchUpdates).toHaveLength(1));
  expect(patchUpdates[0]).toMatchObject({
    row: "r_timed",
    set: {
      fld_start: "2026-03-13T09:30:45Z",
      fld_end: "2026-03-15T17:15:30Z",
    },
  });

  await user.click(screen.getByRole("button", { name: formatMessage(wt("CalendarUndatedCount"), { n: 1 }) }));
  const sidebar = screen.getByRole("complementary", { name: wt("CalendarUndated") });
  const undatedCard = within(sidebar).getByText("Backlog kickoff").closest("article")!;
  const scheduleDayCell = document.querySelector('[data-calendar-day="2026-03-20"]') as HTMLElement;
  const undatedTransfer = makeTransfer();
  fireEvent.dragStart(undatedCard, { dataTransfer: undatedTransfer });
  fireEvent.dragOver(scheduleDayCell, { dataTransfer: undatedTransfer });
  fireEvent.drop(scheduleDayCell, { dataTransfer: undatedTransfer });
  fireEvent.dragEnd(undatedCard, { dataTransfer: undatedTransfer });

  await waitFor(() => expect(patchUpdates).toHaveLength(2));
  expect(patchUpdates[1].row).toBe("r_un");
  expect(String((patchUpdates[1].set as Record<string, string>).fld_start)).toMatch(/^2026-03-20T09:00:00/);
  expect(String((patchUpdates[1].set as Record<string, string>).fld_end)).toMatch(/^2026-03-20T10:00:00/);

  await user.click(screen.getByRole("button", { name: formatMessage(wt("CalendarAddRecordOnDay"), { day: "2026-03-20" }) }));
  await waitFor(() => expect(createdRows).toHaveLength(1));
  expect(openedRows).toContain("r_new");

  await user.click(screen.getByRole("button", { name: wt("CalendarModeWeek") }));
  await user.click(screen.getByRole("button", { name: wt("CalendarModeDay") }));
  expect(persistedModes).toEqual([{ calendarMode: "week" }, { calendarMode: "day" }]);
});

it("CalendarView disables dragging for read-only audit createdAt date field", async () => {
  const table = calendarTable(true);
  table.defaultView.view.dateFieldID = "fld_created";
  table.defaultView.view.endDateFieldID = undefined;

  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { fields?: string[]; dateRange?: unknown } }).body;
    const items: Row[] = body.dateRange
      ? [{ rowID: "r_audit", etag: "ea1", values: { fld_title: "Audit item", fld_created: "2026-03-10T08:00:00Z" } }]
      : [];
    return ok({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(table, body.fields ?? []),
      items,
      total: items.length,
      offset: 0,
      hasMore: false,
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <CalendarView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("Audit item")).toBeTruthy();
  expect(screen.getByText(wt("CalendarReadOnlyDateHint"))).toBeTruthy();
  const ev = document.querySelector('[data-calendar-event="r_audit"]') as HTMLElement;
  expect(ev.getAttribute("draggable")).toBe("false");
});

it("CalendarView consumes multi-page dateRange windows (>500 rows) and undated sidebar pages (>200 rows) with rowID deduplication", async () => {
  const user = userEvent.setup();
  const table = calendarTable(false);

  const page1Events: Row[] = Array.from({ length: 500 }, (_, i) => ({
    rowID: `r_ev_${i + 1}`,
    etag: `e_${i + 1}`,
    values: { fld_title: `Event ${i + 1}`, fld_start: "2026-03-01", fld_end: "2026-03-01" },
  }));
  const page2Events: Row[] = [
    page1Events[499],
    {
      rowID: "r_ev_501",
      etag: "e_501",
      values: { fld_title: "Event 501 tail", fld_start: "2026-03-22", fld_end: "2026-03-22" },
    },
  ];

  const page1Undated: Row[] = Array.from({ length: 200 }, (_, i) => ({
    rowID: `r_un_${i + 1}`,
    etag: `eu_${i + 1}`,
    values: { fld_title: `Undated ${i + 1}` },
  }));
  const page2Undated: Row[] = [
    page1Undated[199],
    {
      rowID: "r_un_201",
      etag: "eu_201",
      values: { fld_title: "Undated 201 tail" },
    },
  ];

  const dateRangeOffsets: number[] = [];
  const undatedOffsets: number[] = [];

  vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
    if (path !== "/api/v1/workspace/tables/{id}/rows/window") {
      throw new Error(`Unexpected POST ${path}`);
    }
    const body = (options as { body: { fields?: string[]; dateRange?: unknown; offset?: number } }).body;
    const offset = body.offset ?? 0;
    if (body.dateRange) {
      dateRangeOffsets.push(offset);
      const isFirst = offset === 0;
      return ok({
        tableID: table.id,
        definitionETag: table.definitionETag,
        optionsRev: 1,
        fields: fieldHeaders(table, body.fields ?? []),
        items: isFirst ? page1Events : page2Events,
        total: 501,
        offset,
        ...(isFirst ? { nextOffset: 500, hasMore: true } : { hasMore: false }),
      });
    }
    undatedOffsets.push(offset);
    const isFirst = offset === 0;
    return ok({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(table, body.fields ?? []),
      items: isFirst ? page1Undated : page2Undated,
      total: 201,
      offset,
      ...(isFirst ? { nextOffset: 200, hasMore: true } : { hasMore: false }),
    });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <CalendarView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("Event 501 tail")).toBeTruthy();
  expect(dateRangeOffsets).toEqual([0, 500]);
  expect(document.querySelectorAll('[data-calendar-event="r_ev_501"]')).toHaveLength(1);

  const undatedBtn = screen.getByRole("button", { name: formatMessage(wt("CalendarUndatedCount"), { n: 201 }) });
  await user.click(undatedBtn);
  const sidebar = screen.getByRole("complementary", { name: wt("CalendarUndated") });
  expect(within(sidebar).getByText("Undated 1")).toBeTruthy();
  expect(within(sidebar).queryByText("Undated 201 tail")).toBeNull();

  const loadMoreBtn = within(sidebar).getByRole("button", { name: wt("LoadMoreCards") });
  await user.click(loadMoreBtn);

  expect(await within(sidebar).findByText("Undated 201 tail")).toBeTruthy();
  expect(undatedOffsets).toEqual([0, 200]);
  expect(sidebar.querySelectorAll('[data-calendar-undated-card="r_un_200"]')).toHaveLength(1);
  expect(sidebar.querySelectorAll('[data-calendar-undated-card]')).toHaveLength(201);
});

it("CalendarView pads UTC dateRange bounds by ±1 day so UTC+8 first-day early events and UTC-5 last-day late events are never dropped", async () => {
  const juneWin = computeCalendarWindow("month", "2026-06-15");
  expect(juneWin.fromDay).toBe("2026-06-01");
  expect(juneWin.toDay).toBe("2026-07-06");
  expect(juneWin.fromISO).toBe("2026-05-31T00:00:00Z");
  expect(juneWin.toISO).toBe("2026-07-07T00:00:00Z");

  const shanghaiEarly = "2026-05-31T20:00:00Z";
  const nyLate = "2026-07-06T02:00:00Z";
  expect(Date.parse(shanghaiEarly)).toBeGreaterThanOrEqual(Date.parse(juneWin.fromISO));
  expect(Date.parse(shanghaiEarly)).toBeLessThan(Date.parse(juneWin.toISO));
  expect(Date.parse(nyLate)).toBeGreaterThanOrEqual(Date.parse(juneWin.fromISO));
  expect(Date.parse(nyLate)).toBeLessThan(Date.parse(juneWin.toISO));

  expect(extractDayKey(shanghaiEarly, { kind: "date", config: { withTime: true, timezone: "Asia/Shanghai" } })).toBe("2026-06-01");
  expect(extractDayKey(nyLate, { kind: "date", config: { withTime: true, timezone: "America/New_York" } })).toBe("2026-07-05");

  const table = calendarTable(true);
  table.fields[1] = { ...table.fields[1], config: { withTime: true } };
  table.fields[2] = { ...table.fields[2], config: { withTime: true } };
  table.defaultView.view.endDateFieldID = undefined;

  const shanghaiTable = calendarTable(true);
  shanghaiTable.fields[1] = { ...shanghaiTable.fields[1], config: { withTime: true, timezone: "Asia/Shanghai" } };
  shanghaiTable.defaultView.view.endDateFieldID = undefined;

  const allEvents: Row[] = [
    { rowID: "r_utc8", etag: "e1", values: { fld_title: "Shanghai Dawn", fld_start: shanghaiEarly } },
    { rowID: "r_utc5", etag: "e2", values: { fld_title: "NY Night", fld_start: nyLate } },
  ];

  const seenDateRanges: Array<{ from: string; to: string }> = [];
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { fields?: string[]; dateRange?: { from: string; to: string } } }).body;
    if (body.dateRange) {
      seenDateRanges.push({ from: body.dateRange.from, to: body.dateRange.to });
      const fromMs = Date.parse(body.dateRange.from);
      const toMs = Date.parse(body.dateRange.to);
      const matched = allEvents.filter(row => {
        const ts = Date.parse(String(row.values.fld_start ?? ""));
        return ts >= fromMs && ts < toMs;
      });
      return ok({
        tableID: shanghaiTable.id,
        definitionETag: shanghaiTable.definitionETag,
        optionsRev: 1,
        fields: fieldHeaders(shanghaiTable, body.fields ?? []),
        items: matched,
        total: matched.length,
        offset: 0,
        hasMore: false,
      });
    }
    return ok({
      tableID: shanghaiTable.id,
      definitionETag: shanghaiTable.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(shanghaiTable, body.fields ?? []),
      items: [],
      total: 0,
      offset: 0,
      hasMore: false,
    });
  });

  const cache1 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view1 = render(
    <QueryClientProvider client={cache1}>
      <CalendarView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-06-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );
  await waitFor(() => expect(seenDateRanges).toHaveLength(1));
  expect(seenDateRanges[0]).toEqual({ from: "2026-05-31T00:00:00Z", to: "2026-07-07T00:00:00Z" });
  view1.unmount();

  const cache2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view2 = render(
    <QueryClientProvider client={cache2}>
      <CalendarView
        table={shanghaiTable}
        view={shanghaiTable.defaultView}
        readOnly={false}
        initialAnchorDay="2026-06-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("Shanghai Dawn")).toBeTruthy();
  const june1Cell = document.querySelector('[data-calendar-day="2026-06-01"]');
  expect(june1Cell).toBeTruthy();
  expect(document.querySelector('[data-calendar-event="r_utc8"]')).toBeTruthy();
  view2.unmount();

  const nyTable = calendarTable(true);
  nyTable.fields[1] = { ...nyTable.fields[1], config: { withTime: true, timezone: "America/New_York" } };
  nyTable.defaultView.view.endDateFieldID = undefined;
  const cache3 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache3}>
      <CalendarView
        table={nyTable}
        view={nyTable.defaultView}
        readOnly={false}
        initialAnchorDay="2026-06-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("NY Night")).toBeTruthy();
  expect(document.querySelector('[data-calendar-event="r_utc5"]')).toBeTruthy();
});

it("CalendarView invalidates cached rows after drag write conflict so stale data refreshes", async () => {
  const table = calendarTable(false);
  let dateRangeCalls = 0;

  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { fields?: string[]; dateRange?: unknown } }).body;
    if (body.dateRange) {
      dateRangeCalls++;
      const items: Row[] = [
        {
          rowID: "r_conf",
          etag: `ec_${dateRangeCalls}`,
          values: {
            fld_title: dateRangeCalls === 1 ? "Stale event" : "Refreshed event",
            fld_start: "2026-03-10",
            fld_end: "2026-03-10",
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
    }
    return ok({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 1,
      fields: fieldHeaders(table, body.fields ?? []),
      items: [],
      total: 0,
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
      <CalendarView
        table={table}
        view={table.defaultView}
        readOnly={false}
        initialAnchorDay="2026-03-15"
        onOpenRow={() => {}}
      />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("Stale event")).toBeTruthy();
  const eventBtn = document.querySelector('[data-calendar-event="r_conf"]') as HTMLElement;
  const targetDayCell = document.querySelector('[data-calendar-day="2026-03-14"]') as HTMLElement;
  const transfer = makeTransfer();
  fireEvent.dragStart(eventBtn, { dataTransfer: transfer });
  fireEvent.dragOver(targetDayCell, { dataTransfer: transfer });
  fireEvent.drop(targetDayCell, { dataTransfer: transfer });
  fireEvent.dragEnd(eventBtn, { dataTransfer: transfer });

  expect(await screen.findByText(errorsChinese["workspace.cell_conflict"])).toBeTruthy();
  act(() => { chooseLocale("en"); });
  expect(await screen.findByText(errorsEnglish["workspace.cell_conflict"])).toBeTruthy();
  expect(await screen.findByText("Refreshed event")).toBeTruthy();
  expect(dateRangeCalls).toBeGreaterThanOrEqual(2);
});
