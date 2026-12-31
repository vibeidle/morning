// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ok, windowReply } from "@/components/table/__fixtures__/grid-test-helpers";
import { BoardView } from "@/components/table/board-view";
import { TableCoreGrid } from "@/components/table/grid";
import { clearMessagePreviewCache, IdentityStack, MessageCount } from "@/components/table/reference-summary";
import { DocumentEditor } from "@/components/workspace/document";
import { client } from "@/lib/api";
import type { Row, Table, View } from "@/lib/workspace-rows";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { shellText as t, tableText as wt } from "@/locales/workspace";
import { fieldHeaders, rowField, tableFixture } from "@/test/row-fixtures";

afterEach(() => {
  cleanup();
  clearMessagePreviewCache();
  chooseLocale("");
  vi.restoreAllMocks();
});

function makeRichTable(initialLayout: "table" | "board" | "timeline" | "calendar" | "gantt"): {
  table: Table;
  views: Record<string, View>;
} {
  const fields = [
    { ...rowField("title", "Title", "text"), primary: true, fullTextEligible: true, fullTextSelected: true, operators: ["eq", "contains"] },
    {
      ...rowField("status", "Status", "select"),
      config: {
        options: [
          { id: "todo", name: "Todo", color: "blue" },
          { id: "done", name: "Done", color: "green" },
        ],
      },
      operators: ["eq", "isEmpty"],
    },
    { ...rowField("start_date", "Start", "date"), config: { withTime: false }, sortable: true, operators: ["eq", "gte", "lte"] },
    { ...rowField("end_date", "End", "date"), config: { withTime: false }, sortable: true, operators: ["eq", "gte", "lte"] },
  ];
  const baseView = {
    fieldOrder: fields.map((f) => f.id),
    hidden: [],
    sort: [],
    widths: {},
  };
  const vTable: View = {
    ...tableFixture.defaultView,
    view: { ...baseView, id: "v_table", name: "All", layout: "table" },
    viewETag: "ve_table",
    queryRev: "qr_table",
  };
  const vBoard: View = {
    ...tableFixture.defaultView,
    view: { ...baseView, id: "v_board", name: "Board", layout: "board", groupByFieldID: "status" },
    viewETag: "ve_board",
    queryRev: "qr_board",
  };
  const vTimeline: View = {
    ...tableFixture.defaultView,
    view: { ...baseView, id: "v_timeline", name: "Timeline", layout: "timeline", dateFieldID: "start_date" },
    viewETag: "ve_timeline",
    queryRev: "qr_timeline",
  };
  const vCalendar: View = {
    ...tableFixture.defaultView,
    view: { ...baseView, id: "v_calendar", name: "Calendar", layout: "calendar", dateFieldID: "start_date", calendarMode: "month" },
    viewETag: "ve_calendar",
    queryRev: "qr_calendar",
  };
  const vGantt: View = {
    ...tableFixture.defaultView,
    view: { ...baseView, id: "v_gantt", name: "Gantt", layout: "gantt", dateFieldID: "start_date", endDateFieldID: "end_date", ganttScale: "month", ganttRowMode: "all_rows" },
    viewETag: "ve_gantt",
    queryRev: "qr_gantt",
  };
  const map: Record<string, View> = {
    v_table: vTable,
    v_board: vBoard,
    v_timeline: vTimeline,
    v_calendar: vCalendar,
    v_gantt: vGantt,
  };
  const chosen =
    initialLayout === "table"
      ? vTable
      : initialLayout === "board"
        ? vBoard
        : initialLayout === "timeline"
          ? vTimeline
          : initialLayout === "calendar"
            ? vCalendar
            : vGantt;
  const table: Table = {
    ...tableFixture,
    id: "tbl_rework",
    name: "Projects",
    path: "/Library/Projects",
    primary: "title",
    fullText: ["title"],
    fields,
    defaultView: chosen,
    views: [vTable, vBoard, vTimeline, vCalendar, vGantt].map((item) => ({
      id: item.view.id,
      name: item.view.name,
      viewETag: item.viewETag,
      queryRev: item.queryRev,
      isDefault: item.view.id === chosen.view.id,
      status: "ready" as const,
    })),
  };
  return { table, views: map };
}

describe("Dogfood Rework M2, M3, M4, M7, M8, S1", () => {
  it("M2: ignores stale BoardView lane backfill response after filter changes", async () => {
    chooseLocale("en");
    const { table, views } = makeRichTable("board");
    const boardView = views.v_board;

    let resolveStaleBackfill: ((value: unknown) => void) | undefined;
    let windowCall = 0;

    vi.spyOn(client, "POST").mockImplementation((path, options) => {
      const body = (options as { body?: { aggregate?: unknown[]; filter?: { field?: string; value?: string }; fields?: string[] } })?.body ?? {};
      if (body.aggregate) {
        const hasFilter = Boolean(body.filter);
        return Promise.resolve(
          ok({
            kind: "aggregate",
            tableID: table.id,
            definitionETag: table.definitionETag,
            items: hasFilter
              ? [{ group: { status: "todo" }, count: 1 }]
              : [
                  { group: { status: "todo" }, count: 1 },
                  { group: { status: "done" }, count: 2 },
                ],
            pagination: { has_more_before: false, has_more_after: false },
          }),
        );
      }
      if (String(path).endsWith("/rows/window")) {
        windowCall += 1;
        const fields = body.fields ?? table.fields.map((f) => f.id);
        if (body.filter?.field === "status" && body.filter?.value === "done") {
          return new Promise((resolve) => {
            resolveStaleBackfill = resolve;
          }) as never;
        }
        return Promise.resolve(
          windowReply(
            table,
            fields,
            [{ rowID: "r_todo_1", etag: "e1", values: { title: "Active Todo", status: "todo" } }],
            { viewID: boardView.view.id, viewETag: boardView.viewETag, queryRev: boardView.queryRev, total: 1 },
          ),
        );
      }
      return Promise.resolve(ok({ items: [] }));
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <BoardView table={table} view={boardView} readOnly={false} onOpenRow={() => {}} />
      </QueryClientProvider>,
    );

    await screen.findByText("Active Todo");
    await waitFor(() => expect(resolveStaleBackfill).toBeDefined());
    expect(windowCall).toBeGreaterThanOrEqual(2);

    rerender(
      <QueryClientProvider client={qc}>
        <BoardView
          table={table}
          view={boardView}
          filter={{ field: "status", op: "eq", value: "todo" }}
          readOnly={false}
          onOpenRow={() => {}}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      const doneLane = screen.getByRole("region", { name: "Done" });
      expect(within(doneLane).getByText("0")).toBeTruthy();
    });

    await act(async () => {
      resolveStaleBackfill?.(
        windowReply(
          table,
          table.fields.map((f) => f.id),
          [{ rowID: "r_stale_1", etag: "es1", values: { title: "Stale Done Card", status: "done" } }],
          { viewID: boardView.view.id, viewETag: boardView.viewETag, queryRev: boardView.queryRev, total: 1 },
        ),
      );
      await Promise.resolve();
    });

    expect(screen.queryByText("Stale Done Card")).toBeNull();
    const doneLaneAfter = screen.getByRole("region", { name: "Done" });
    expect(within(doneLaneAfter).getByText("0")).toBeTruthy();
  });

  it("M3: collapses Gantt topbar controls into compact popover on narrow 640px topbar while keeping view tabs visible", async () => {
    chooseLocale("en");
    const user = userEvent.setup();
    const { table, views } = makeRichTable("gantt");
    const origRect = HTMLElement.prototype.getBoundingClientRect;
    HTMLElement.prototype.getBoundingClientRect = function () {
      if (this.hasAttribute?.("data-table-topbar")) {
        return { x: 0, y: 0, top: 0, left: 0, right: 640, bottom: 44, width: 640, height: 44, toJSON: () => ({}) } as DOMRect;
      }
      return origRect.call(this);
    };

    try {
      vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
        if (String(path) === "/api/v1/workspace/tables/{id}") return ok(table);
        const viewID = (options as { params?: { path?: { vid?: string } } })?.params?.path?.vid ?? "v_gantt";
        return ok(views[viewID] ?? views.v_gantt);
      });
      vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
        const body = (options as { body?: { fields?: string[] } })?.body ?? {};
        return windowReply(
          table,
          body.fields ?? table.fields.map((f) => f.id),
          [{ rowID: "r1", etag: "e1", values: { title: "Milestone A", start_date: "2026-12-01", end_date: "2026-12-10" } }],
          { viewID: "v_gantt", viewETag: views.v_gantt.viewETag, queryRev: views.v_gantt.queryRev, total: 1 },
        );
      });

      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const { container } = render(
        <QueryClientProvider client={qc}>
          <TableCoreGrid
            node={{ id: table.id, kind: "table", path: table.path }}
            viewID="v_gantt"
            viewETag={views.v_gantt.viewETag}
          />
        </QueryClientProvider>,
      );

      const topbar = await waitFor(() => {
        const el = container.querySelector<HTMLElement>("[data-table-topbar]");
        expect(el).not.toBeNull();
        return el!;
      });
      const compactTrigger = await waitFor(() => {
        const el = topbar.querySelector<HTMLButtonElement>("[data-gantt-compact-controls]");
        expect(el).not.toBeNull();
        return el!;
      });

      expect(within(topbar).getByRole("tab", { name: "Gantt", selected: true })).toBeTruthy();
      expect(within(topbar).getByRole("button", { name: wt("NewView") })).toBeTruthy();

      await user.click(compactTrigger);
      expect(await screen.findByRole("button", { name: wt("GanttScaleWeek") })).toBeTruthy();
      expect(screen.getByRole("button", { name: wt("TodayButton") })).toBeTruthy();
    } finally {
      HTMLElement.prototype.getBoundingClientRect = origRect;
    }
  });

  it("M4: displays whole-table total on Timeline and Calendar regardless of pagination or empty month, and filtered total when filtered", async () => {
    chooseLocale("en");
    const { table, views } = makeRichTable("timeline");
    const timelineRows: Row[] = [
      { rowID: "rt_1", etag: "et_1", values: { title: "Event 1", start_date: "2026-12-01" } },
      { rowID: "rt_2", etag: "et_2", values: { title: "Event 2", start_date: "2026-12-02" } },
    ];

    vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
      if (String(path) === "/api/v1/workspace/tables/{id}") return ok(table);
      const viewID = (options as { params?: { path?: { vid?: string } } })?.params?.path?.vid ?? "v_timeline";
      return ok(views[viewID] ?? views.v_timeline);
    });
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body?: { aggregate?: unknown[]; filter?: unknown; fields?: string[] } })?.body ?? {};
      if (body.aggregate) {
        return ok({
          kind: "aggregate",
          tableID: table.id,
          definitionETag: table.definitionETag,
          items: [{ count: body.filter ? 4 : 1434 }],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      const fields = body.fields ?? table.fields.map((f) => f.id);
      if (String(path).endsWith("/rows/window")) {
        return windowReply(table, fields, [], {
          viewID: "v_calendar",
          viewETag: views.v_calendar.viewETag,
          queryRev: views.v_calendar.queryRev,
          total: 0,
        });
      }
      return ok({
        kind: "rows",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, fields),
        items: timelineRows,
        pagination: { has_more_before: false, has_more_after: true, after_cursor: "cur_2" },
      });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <TableCoreGrid
          node={{ id: table.id, kind: "table", path: table.path }}
          viewID="v_timeline"
        />
      </QueryClientProvider>,
    );

    await screen.findByText("Event 1");
    await waitFor(() => {
      expect(container.querySelector("[data-table-status-bar]")?.textContent).toContain("1,434");
    });

    const user = userEvent.setup();
    await user.click(screen.getByRole("tab", { name: "Calendar" }));
    await waitFor(() => {
      expect(container.querySelector("[data-table-status-bar]")?.textContent).toContain("1,434");
    });

    await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
    const searchInput = screen.getByRole("textbox", { name: wt("SearchTable") });
    await user.type(searchInput, "alpha");
    await waitFor(() => {
      expect(container.querySelector("[data-table-status-bar]")?.textContent).toContain(
        formatMessage(wt("RecordCountFiltered"), { filtered: "4", total: "1,434" }),
      );
    });
  });

  it("M7: expands Board layout field selector inline inside the 300px View Settings popover without opening a second Dialog", async () => {
    chooseLocale("en");
    const user = userEvent.setup();
    const { table, views } = makeRichTable("table");
    const viewPatches: Array<Record<string, unknown>> = [];

    vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
      if (String(path) === "/api/v1/workspace/tables/{id}") return ok(table);
      const viewID = (options as { params?: { path?: { vid?: string } } })?.params?.path?.vid ?? "v_table";
      return ok(views[viewID] ?? views.v_table);
    });
    vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
      const body = (options as { body?: { fields?: string[] } })?.body ?? {};
      return windowReply(table, body.fields ?? table.fields.map((f) => f.id), [], {
        viewID: "v_table",
        viewETag: views.v_table.viewETag,
        queryRev: views.v_table.queryRev,
        total: 0,
      });
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (path, options) => {
      if (String(path).includes("/views/")) {
        const body = (options as { body: Record<string, unknown> }).body;
        viewPatches.push(body);
        return ok({
          status: "committed",
          committed: true,
          requestID: body.requestID,
          items: [{ nodeID: table.id, viewID: "v_table", viewETag: "ve_table_2", action: "updateView", status: "applied" }],
        });
      }
      return ok({ status: "committed", committed: true, items: [] });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <TableCoreGrid
          node={{ id: table.id, kind: "table", path: table.path }}
          viewID="v_table"
          viewETag={views.v_table.viewETag}
        />
      </QueryClientProvider>,
    );

    await screen.findByRole("grid");
    await user.click(screen.getByRole("button", { name: wt("ViewSettings") }));
    const popover = await screen.findByRole("dialog", { name: wt("ViewSettings") });

    const layoutGroup = within(popover).getByRole("group", { name: wt("ViewLayout") });
    await user.click(within(layoutGroup).getByRole("button", { name: wt("LayoutBoard") }));

    expect(screen.getAllByRole("dialog")).toHaveLength(1);
    const inlinePanel = popover.querySelector<HTMLElement>('[data-inline-layout-switch="board"]');
    expect(inlinePanel).not.toBeNull();
    expect(within(inlinePanel!).getByRole("combobox", { name: wt("GroupByField") })).toBeTruthy();

    await user.click(within(inlinePanel!).getByRole("button", { name: wt("Confirm") }));
    await waitFor(() => expect(viewPatches).toHaveLength(1));
    expect(viewPatches[0]).toMatchObject({ layout: "board", groupByFieldID: "status" });
  });

  it("M8: shows record position and supports stepping when opening RowPeek from BoardView", async () => {
    chooseLocale("en");
    const user = userEvent.setup();
    const { table, views } = makeRichTable("board");
    const boardRows: Row[] = [
      { rowID: "rb_1", etag: "eb1", values: { title: "Card One", status: "todo" } },
      { rowID: "rb_2", etag: "eb2", values: { title: "Card Two", status: "done" } },
    ];

    vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
      if (String(path) === "/api/v1/workspace/tables/{id}") return ok(table);
      const viewID = (options as { params?: { path?: { vid?: string } } })?.params?.path?.vid ?? "v_board";
      return ok(views[viewID] ?? views.v_board);
    });
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body?: { aggregate?: unknown[]; rows?: string[]; fields?: string[] } })?.body ?? {};
      if (body.aggregate) {
        return ok({
          kind: "aggregate",
          tableID: table.id,
          definitionETag: table.definitionETag,
          items: [
            { group: { status: "todo" }, count: 1 },
            { group: { status: "done" }, count: 1 },
          ],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      const fields = body.fields ?? table.fields.map((f) => f.id);
      if (String(path).endsWith("/rows/window")) {
        return windowReply(table, fields, boardRows, {
          viewID: "v_board",
          viewETag: views.v_board.viewETag,
          queryRev: views.v_board.queryRev,
          total: 2,
        });
      }
      if (Array.isArray(body.rows)) {
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, fields),
          items: body.rows.map((id) => ({
            row: boardRows.find((row) => row.rowID === id) ?? boardRows[0],
          })),
        });
      }
      return ok({ items: [] });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <TableCoreGrid
          node={{ id: table.id, kind: "table", path: table.path }}
          viewID="v_board"
          viewETag={views.v_board.viewETag}
        />
      </QueryClientProvider>,
    );

    const cardOne = await screen.findByText("Card One");
    await user.click(cardOne);

    const posEl = await waitFor(() => {
      const el = container.querySelector("[data-record-position]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(posEl.textContent?.trim()).toBe("1 / 2");

    const nextBtn = screen.getByRole("button", { name: wt("NextRow") });
    expect(nextBtn.hasAttribute("disabled")).toBe(false);
    await user.click(nextBtn);
    await waitFor(() => {
      expect(container.querySelector("[data-record-position]")?.textContent?.trim()).toBe("2 / 2");
    });
  });

  it("M8 (grouped Gantt): exposes screen-ordered rows after grouping so 2nd rendered record shows 2 / 4 and steps in visual group order", async () => {
    chooseLocale("en");
    const user = userEvent.setup();
    const { table, views } = makeRichTable("gantt");
    table.fields = table.fields.map((field) =>
      field.id === "status"
        ? {
            ...field,
            name: "Department",
            config: {
              options: [
                { id: "dev", name: "开发", color: "blue" },
                { id: "mkt", name: "市场", color: "green" },
              ],
            },
          }
        : field,
    );
    views.v_gantt.view.groupByFieldID = "status";
    table.defaultView = views.v_gantt;

    const rawRows: Row[] = [
      { rowID: "rg_dev_1", etag: "eg1", values: { title: "开发任务 A", status: "dev", start_date: "2026-12-01", end_date: "2026-12-05" } },
      { rowID: "rg_mkt_1", etag: "eg2", values: { title: "市场活动 B", status: "mkt", start_date: "2026-12-02", end_date: "2026-12-06" } },
      { rowID: "rg_mkt_2", etag: "eg3", values: { title: "市场活动 C", status: "mkt", start_date: "2026-12-03", end_date: "2026-12-07" } },
      { rowID: "rg_dev_2", etag: "eg4", values: { title: "开发任务 D", status: "dev", start_date: "2026-12-04", end_date: "2026-12-08" } },
    ];

    vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
      if (String(path) === "/api/v1/workspace/tables/{id}") return ok(table);
      const viewID = (options as { params?: { path?: { vid?: string } } })?.params?.path?.vid ?? "v_gantt";
      return ok(views[viewID] ?? views.v_gantt);
    });
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body?: { rows?: string[]; fields?: string[] } })?.body ?? {};
      const fields = body.fields ?? table.fields.map((f) => f.id);
      if (String(path).endsWith("/rows/window")) {
        return windowReply(table, fields, rawRows, {
          viewID: "v_gantt",
          viewETag: views.v_gantt.viewETag,
          queryRev: views.v_gantt.queryRev,
          total: 4,
        });
      }
      if (Array.isArray(body.rows)) {
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, fields),
          items: body.rows.map((id) => ({
            row: rawRows.find((row) => row.rowID === id) ?? rawRows[0],
          })),
        });
      }
      return ok({ items: [] });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <TableCoreGrid
          node={{ id: table.id, kind: "table", path: table.path }}
          viewID="v_gantt"
        />
      </QueryClientProvider>,
    );

    const secondRenderedRowBtn = await screen.findByRole("button", { name: "开发任务 D" });
    await user.click(secondRenderedRowBtn);

    const posEl = await waitFor(() => {
      const el = container.querySelector("[data-record-position]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(posEl.textContent?.trim()).toBe("2 / 4");

    await user.click(screen.getByRole("button", { name: wt("NextRow") }));
    await waitFor(() => {
      expect(container.querySelector("[data-record-position]")?.textContent?.trim()).toBe("3 / 4");
      expect(container.querySelector('[data-peek-value="title"]')?.textContent).toContain("市场活动 B");
    });

    await user.click(screen.getByRole("button", { name: wt("PreviousRow") }));
    await waitFor(() => {
      expect(container.querySelector("[data-record-position]")?.textContent?.trim()).toBe("2 / 4");
      expect(container.querySelector('[data-peek-value="title"]')?.textContent).toContain("开发任务 D");
    });

    await user.click(screen.getByRole("button", { name: wt("PreviousRow") }));
    await waitFor(() => {
      expect(container.querySelector("[data-record-position]")?.textContent?.trim()).toBe("1 / 4");
      expect(container.querySelector('[data-peek-value="title"]')?.textContent).toContain("开发任务 A");
    });
  });

  it("M8 (cache hit round-trip): preserves grouped Gantt record position and prev/next stepping after switching Gantt -> Table -> Gantt", async () => {
    chooseLocale("en");
    const user = userEvent.setup();
    const { table, views } = makeRichTable("gantt");
    table.fields = table.fields.map((field) =>
      field.id === "status"
        ? {
            ...field,
            name: "Department",
            config: {
              options: [
                { id: "dev", name: "开发", color: "blue" },
                { id: "mkt", name: "市场", color: "green" },
              ],
            },
          }
        : field,
    );
    views.v_gantt.view.groupByFieldID = "status";
    table.defaultView = views.v_gantt;

    const rawRows: Row[] = [
      { rowID: "rg_dev_1", etag: "eg1", values: { title: "开发任务 A", status: "dev", start_date: "2026-12-01", end_date: "2026-12-05" } },
      { rowID: "rg_mkt_1", etag: "eg2", values: { title: "市场活动 B", status: "mkt", start_date: "2026-12-02", end_date: "2026-12-06" } },
      { rowID: "rg_mkt_2", etag: "eg3", values: { title: "市场活动 C", status: "mkt", start_date: "2026-12-03", end_date: "2026-12-07" } },
      { rowID: "rg_dev_2", etag: "eg4", values: { title: "开发任务 D", status: "dev", start_date: "2026-12-04", end_date: "2026-12-08" } },
    ];

    vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
      if (String(path) === "/api/v1/workspace/tables/{id}") return ok(table);
      const viewID = (options as { params?: { path?: { vid?: string } } })?.params?.path?.vid ?? "v_gantt";
      return ok(views[viewID] ?? views.v_gantt);
    });
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body?: { rows?: string[]; fields?: string[]; view?: string } })?.body ?? {};
      const fields = body.fields ?? table.fields.map((f) => f.id);
      if (String(path).endsWith("/rows/window")) {
        const targetView = body.view === "v_table" ? views.v_table : views.v_gantt;
        return windowReply(table, fields, rawRows, {
          viewID: targetView.view.id,
          viewETag: targetView.viewETag,
          queryRev: targetView.queryRev,
          total: 4,
        });
      }
      if (Array.isArray(body.rows)) {
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, fields),
          items: body.rows.map((id) => ({
            row: rawRows.find((row) => row.rowID === id) ?? rawRows[0],
          })),
        });
      }
      return ok({ items: [] });
    });

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
    });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <TableCoreGrid node={{ id: table.id, kind: "table", path: table.path }} />
      </QueryClientProvider>,
    );

    await screen.findByRole("button", { name: "开发任务 D" });

    await user.click(screen.getByRole("tab", { name: "All" }));
    await screen.findByRole("grid");

    await user.click(screen.getByRole("tab", { name: "Gantt" }));
    const secondRenderedRowBtn = await screen.findByRole("button", { name: "开发任务 D" });
    await user.click(secondRenderedRowBtn);

    const posEl = await waitFor(() => {
      const el = container.querySelector("[data-record-position]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(posEl.textContent?.trim()).toBe("2 / 4");

    const prevBtn = screen.getByRole("button", { name: wt("PreviousRow") });
    const nextBtn = screen.getByRole("button", { name: wt("NextRow") });
    expect(prevBtn.hasAttribute("disabled")).toBe(false);
    expect(nextBtn.hasAttribute("disabled")).toBe(false);

    await user.click(nextBtn);
    await waitFor(() => {
      expect(container.querySelector("[data-record-position]")?.textContent?.trim()).toBe("3 / 4");
      expect(container.querySelector('[data-peek-value="title"]')?.textContent).toContain("市场活动 B");
    });

    await user.click(screen.getByRole("button", { name: wt("PreviousRow") }));
    await waitFor(() => {
      expect(container.querySelector("[data-record-position]")?.textContent?.trim()).toBe("2 / 4");
      expect(container.querySelector('[data-peek-value="title"]')?.textContent).toContain("开发任务 D");
    });
  });

  it("M9: applies 28px (min-h-7 / h-7) compact value containers including IdentityStack and MessageCount in RowPeek", async () => {
    chooseLocale("en");
    const user = userEvent.setup();
    const { table, views } = makeRichTable("board");
    table.fields.push(
      { ...rowField("owners", "Owners", "identity"), config: { multiple: true } },
      { ...rowField("evidence", "Evidence", "message"), config: { multiple: true } },
    );
    views.v_board.view.fieldOrder = table.fields.map((f) => f.id);
    const refs = {
      identities: {
        "morning://identities/u1": { name: "Alice", channelID: "ch1", kind: "user", sourceID: "u1" },
        "morning://identities/u2": { name: "Bob", channelID: "ch1", kind: "user", sourceID: "u2" },
      },
    };
    const boardRows: Row[] = [
      {
        rowID: "rm9_1",
        etag: "em1",
        values: {
          title: "Compact Height Check",
          status: "todo",
          start_date: "2026-12-01",
          owners: ["morning://identities/u1", "morning://identities/u2"],
          evidence: ["morning://channels/ch1/sessions/s1/messages/m1"],
        },
      },
    ];

    vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
      if (String(path) === "/api/v1/workspace/tables/{id}") return ok(table);
      const viewID = (options as { params?: { path?: { vid?: string } } })?.params?.path?.vid ?? "v_board";
      return ok(views[viewID] ?? views.v_board);
    });
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as { body?: { aggregate?: unknown[]; rows?: string[]; fields?: string[] } })?.body ?? {};
      if (body.aggregate) {
        return ok({
          kind: "aggregate",
          tableID: table.id,
          definitionETag: table.definitionETag,
          items: [{ group: { status: "todo" }, count: 1 }],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      const fields = body.fields ?? table.fields.map((f) => f.id);
      if (String(path).endsWith("/rows/window")) {
        return windowReply(table, fields, boardRows, {
          viewID: "v_board",
          viewETag: views.v_board.viewETag,
          queryRev: views.v_board.queryRev,
          total: 1,
          refs,
        });
      }
      if (Array.isArray(body.rows)) {
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, fields),
          refs,
          items: [{ row: boardRows[0] }],
        });
      }
      return ok({ items: [] });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <TableCoreGrid node={{ id: table.id, kind: "table", path: table.path }} viewID="v_board" />
      </QueryClientProvider>,
    );

    await user.click(await screen.findByText("Compact Height Check"));
    const propsSection = await waitFor(() => {
      const el = container.querySelector<HTMLElement>('[data-record-section="properties"]');
      expect(el).not.toBeNull();
      return el!;
    });

    const statusValue = propsSection.querySelector<HTMLElement>('[data-peek-value="status"]');
    expect(statusValue?.className).toContain("min-h-7");
    expect(statusValue?.className).not.toContain("min-h-8");

    const identityWrapper = propsSection.querySelector<HTMLElement>('[data-peek-value="owners"]');
    expect(identityWrapper?.className).toContain("h-7");
    const identityTrigger = propsSection.querySelector<HTMLElement>('[data-identity-stack="peek"]');
    expect(identityTrigger?.className).toContain("h-7");
    expect(identityTrigger?.className).not.toContain("h-8");

    const messageWrapper = propsSection.querySelector<HTMLElement>('[data-peek-value="evidence"]');
    expect(messageWrapper?.className).toContain("h-7");
    const messageTrigger = propsSection.querySelector<HTMLElement>('[data-message-count="1"]');
    expect(messageTrigger?.className).toContain("h-7");
    expect(messageTrigger?.className).not.toContain("h-8");
  });

  it("S1: auto-grows Markdown document 2-line summary textarea immediately even when CSS.supports field-sizing is true", async () => {
    chooseLocale("en");
    const origCSS = globalThis.CSS;
    Object.defineProperty(globalThis, "CSS", {
      configurable: true,
      value: { supports: () => true },
    });
    const origScrollHeight = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "scrollHeight");
    Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
      configurable: true,
      get() {
        return this.value.length > 20 ? 52 : 28;
      },
    });

    try {
      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(
        <QueryClientProvider client={qc}>
          <DocumentEditor
            initial={{
              id: "doc_s1",
              kind: "document",
              path: "/Library/SummaryTest.md",
              description: "First line of a two-line document summary that must not clip or show a scrollbar on initial load.",
              content: "# Heading\nBody text",
              etag: "etag-s1",
            }}
            loadedNodes={[]}
            navigate={() => {}}
            renderHeader={() => null}
          />
        </QueryClientProvider>,
      );

      const summary = screen.getByRole("textbox", { name: t("LibrarySummaryLabel") }) as HTMLTextAreaElement;
      await waitFor(() => {
        expect(summary.style.height).toBe("52px");
      });

      const toggleBtn = screen.getByRole("button", { name: t("DocMetaToggleCollapse") });
      fireEvent.click(toggleBtn);
      expect(screen.queryByRole("textbox", { name: t("LibrarySummaryLabel") })).toBeNull();

      fireEvent.click(screen.getByRole("button", { name: t("DocMetaToggleExpand") }));
      const reExpanded = screen.getByRole("textbox", { name: t("LibrarySummaryLabel") }) as HTMLTextAreaElement;
      await waitFor(() => {
        expect(reExpanded.style.height).toBe("52px");
      });
    } finally {
      Object.defineProperty(globalThis, "CSS", { configurable: true, value: origCSS });
      if (origScrollHeight) Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", origScrollHeight);
      else Reflect.deleteProperty(HTMLTextAreaElement.prototype, "scrollHeight");
    }
  });

  it("B2: deduplicates moved cards, shows newly created card, and reflects RowPeek title edits in a backfilled BoardView lane", async () => {
    chooseLocale("en");
    const user = userEvent.setup();
    const { table, views } = makeRichTable("board");
    const storeRows: Row[] = [
      { rowID: "r_todo_1", etag: "et1", values: { title: "Move Me Card", status: "todo" } },
      { rowID: "r_done_1", etag: "ed1", values: { title: "Backfilled Alpha", status: "done" } },
      { rowID: "r_done_2", etag: "ed2", values: { title: "Backfilled Beta", status: "done" } },
    ];
    let createdSeq = 0;
    const movedOrCreatedIDs = new Set<string>(["r_todo_1"]);

    vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
      if (String(path) === "/api/v1/workspace/tables/{id}") return ok(table);
      const viewID = (options as { params?: { path?: { vid?: string } } })?.params?.path?.vid ?? "v_board";
      return ok(views[viewID] ?? views.v_board);
    });
    vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
      const body = (options as {
        body?: {
          aggregate?: unknown[];
          groupBy?: string[];
          filter?: { field?: string; value?: string };
          rows?: Array<string | { values?: Record<string, unknown> }>;
          fields?: string[];
        };
      })?.body ?? {};
      const fields = body.fields ?? table.fields.map((f) => f.id);
      if (String(path) === "/api/v1/workspace/tables/{id}/rows") {
        const entry = Array.isArray(body.rows) ? (body.rows[0] as Record<string, unknown>) : undefined;
        createdSeq += 1;
        const newID = `r_new_${createdSeq}`;
        storeRows.push({
          rowID: newID,
          etag: `en_${createdSeq}`,
          values: { ...(entry ?? {}) },
        });
        movedOrCreatedIDs.add(newID);
        return ok({
          status: "committed",
          committed: true,
          items: [{ action: "createRow", status: "applied", rowID: newID }],
        });
      }
      if (body.aggregate && body.groupBy) {
        const todoCount = storeRows.filter((r) => r.values.status === "todo").length;
        const doneCount = storeRows.filter((r) => r.values.status === "done").length;
        return ok({
          kind: "aggregate",
          tableID: table.id,
          definitionETag: table.definitionETag,
          items: [
            { group: { status: "todo" }, count: todoCount },
            { group: { status: "done" }, count: doneCount },
          ],
          pagination: { has_more_before: false, has_more_after: false },
        });
      }
      if (String(path).endsWith("/rows/window")) {
        if (body.filter?.field === "status" && body.filter?.value === "done") {
          const doneRows = storeRows.filter((r) => r.values.status === "done");
          return windowReply(table, fields, doneRows, {
            viewID: "v_board",
            viewETag: views.v_board.viewETag,
            queryRev: views.v_board.queryRev,
            total: doneRows.length,
            hasMore: false,
          });
        }
        const topWindow = storeRows.filter((r) => movedOrCreatedIDs.has(r.rowID));
        return windowReply(table, fields, topWindow, {
          viewID: "v_board",
          viewETag: views.v_board.viewETag,
          queryRev: views.v_board.queryRev,
          total: storeRows.length,
          hasMore: true,
        });
      }
      if (Array.isArray(body.rows)) {
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, fields),
          items: body.rows.map((id) => ({
            row: storeRows.find((row) => row.rowID === id) ?? storeRows[0],
          })),
        });
      }
      return ok({ items: [] });
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body?: { updates?: Array<{ row: string; set?: Record<string, unknown> }> } })?.body;
      const upd = body?.updates?.[0];
      if (upd) {
        const target = storeRows.find((r) => r.rowID === upd.row);
        if (target && upd.set) {
          target.values = { ...target.values, ...upd.set };
          target.etag = `${target.etag}_u`;
        }
      }
      return ok({
        status: "committed",
        committed: true,
        items: upd ? [{ action: "updateRow", status: "applied", rowID: upd.row }] : [],
      });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <TableCoreGrid node={{ id: table.id, kind: "table", path: table.path }} viewID="v_board" />
      </QueryClientProvider>,
    );

    const todoLane = await screen.findByRole("region", { name: "Todo" });
    const doneLane = await screen.findByRole("region", { name: "Done" });
    await within(doneLane).findByText("Backfilled Alpha");
    expect(doneLane.querySelector('[data-board-lane-count="done"]')?.textContent).toBe("2");

    const moveCard = within(todoLane).getByText("Move Me Card").closest("article")!;
    const transfer = {
      data: {} as Record<string, string>,
      get types() { return Object.keys(this.data); },
      setData(k: string, v: string) { this.data[k] = v; },
      getData(k: string) { return this.data[k] ?? ""; },
      effectAllowed: "move",
      dropEffect: "move",
    };
    fireEvent.dragStart(moveCard, { dataTransfer: transfer });
    fireEvent.dragOver(doneLane, { dataTransfer: transfer });
    fireEvent.drop(doneLane, { dataTransfer: transfer });
    fireEvent.dragEnd(moveCard, { dataTransfer: transfer });

    await waitFor(() => {
      expect(doneLane.querySelector('[data-board-lane-count="done"]')?.textContent).toBe("3");
      expect(doneLane.querySelectorAll("article")).toHaveLength(3);
    });
    expect(within(doneLane).getAllByText("Move Me Card")).toHaveLength(1);

    await user.click(within(doneLane).getByRole("button", { name: `${wt("BoardAddCard")} · Done` }));
    const drawer = await screen.findByRole("dialog", { name: wt("AddRecord") });
    const titleInput = within(drawer).getByRole("textbox", { name: "Title" });
    await user.type(titleInput, "Brand New Done Card");
    await user.click(within(drawer).getByRole("button", { name: wt("AddRecord") }));

    await waitFor(() => {
      expect(doneLane.querySelector('[data-board-lane-count="done"]')?.textContent).toBe("4");
      expect(within(doneLane).getByText("Brand New Done Card")).toBeTruthy();
      expect(doneLane.querySelectorAll("article")).toHaveLength(4);
    });

    await user.click(within(doneLane).getByText("Backfilled Alpha"));
    const peek = await screen.findByRole("region", { name: wt("Details") });
    const titleTrigger = within(peek).getByRole("button", { name: "Backfilled Alpha" });
    await user.click(titleTrigger);
    const titleEditor = within(peek).getByRole("textbox");
    await user.clear(titleEditor);
    await user.type(titleEditor, "Renamed Backfilled Alpha{Enter}");

    await waitFor(() => {
      expect(within(doneLane).getByText("Renamed Backfilled Alpha")).toBeTruthy();
      expect(within(doneLane).queryByText("Backfilled Alpha")).toBeNull();
    });
  });

  it("Opus tweaks: IdentityStack truncates long name without clipping count suffix, and MessageCount retries after transient preview failure", async () => {
    chooseLocale("zh-Hans");
    const user = userEvent.setup();
    const idField = rowField("owners", "参与者", "identity");
    const captions = Array.from({ length: 33 }, (_, i) => ({
      id: `morning://identities/u_${i + 1}`,
      name: i === 0 ? "K8s老司机超级无敌长的测试昵称不应该把人数挤掉" : `成员${i + 1}`,
    }));
    const { unmount } = render(
      <IdentityStack field={idField} captions={captions} variant="peek" compact />,
    );
    const nameSpan = document.querySelector("[data-identity-primary-name]") as HTMLElement;
    const suffixSpan = document.querySelector("[data-identity-count-suffix]") as HTMLElement;
    expect(nameSpan).not.toBeNull();
    expect(suffixSpan).not.toBeNull();
    expect(nameSpan.className).toContain("min-w-0");
    expect(nameSpan.className).toContain("truncate");
    expect(suffixSpan.className).toContain("shrink-0");
    expect(suffixSpan.textContent?.trim()).toBe("等 33 人");
    unmount();

    let attempts = 0;
    vi.spyOn(client, "GET").mockImplementation(async () => {
      attempts += 1;
      if (attempts === 1) {
        throw new Error("transient network error");
      }
      return {
        data: {
          code: "ok",
          data: {
            id: "m_retry",
            senderName: "林晨",
            content: "重试成功后拉到的原文",
            time: "2026-12-31T08:00:00Z",
          },
        },
        response: new Response(null),
      } as never;
    });

    const msgField = rowField("ev", "证据", "message");
    render(
      <MessageCount
        uris={["morning://channels/ch_1/sessions/s_1/messages/m_retry"]}
        field={msgField}
        variant="peek"
        compact
      />,
    );

    const trigger = screen.getByRole("button", { name: /证据/ });
    await user.click(trigger);
    await screen.findByText(wt("OpenSourceMessage"));
    expect(attempts).toBe(1);

    await user.keyboard("{Escape}");
    await user.click(trigger);
    expect(await screen.findByText("重试成功后拉到的原文")).toBeTruthy();
    expect(attempts).toBe(2);
  });

  it("B4: paginates 540-row large lane incrementally via nextOffset under byte-budget truncation without shrinking cards, and preserves cards with retry on page error", async () => {
    chooseLocale("en");
    const user = userEvent.setup();
    const { table, views } = makeRichTable("board");
    const allTodoRows: Row[] = Array.from({ length: 540 }, (_, index) => ({
      rowID: `r_big_${index + 1}`,
      etag: `eb_${index + 1}`,
      values: { title: `Big Item ${index + 1}`, status: "todo" },
    }));
    const initialWindowRows = allTodoRows.slice(0, 83);
    const laneRequestLimits: number[] = [];
    const laneRequestOffsets: number[] = [];
    let failSecondPageOnce = true;
    let holdNextPage: (() => void) | undefined;
    let holdOnce = true;

    vi.spyOn(client, "POST").mockImplementation((path, options) => {
      const body = (options as {
        body?: {
          aggregate?: unknown[];
          groupBy?: string[];
          filter?: { field?: string; value?: string };
          offset?: number;
          limit?: number;
          fields?: string[];
        };
      })?.body ?? {};
      const fields = body.fields ?? table.fields.map((f) => f.id);
      if (body.aggregate && body.groupBy) {
        return Promise.resolve(
          ok({
            kind: "aggregate",
            tableID: table.id,
            definitionETag: table.definitionETag,
            items: [{ group: { status: "todo" }, count: allTodoRows.length }],
            pagination: { has_more_before: false, has_more_after: false },
          }),
        );
      }
      if (String(path).endsWith("/rows/window")) {
        if (body.filter?.field === "status" && body.filter?.value === "todo") {
          const reqOffset = body.offset ?? 0;
          const reqLimit = body.limit ?? 50;
          laneRequestOffsets.push(reqOffset);
          laneRequestLimits.push(reqLimit);
          expect(reqLimit).toBeLessThanOrEqual(50);

          if (reqOffset >= 164 && failSecondPageOnce) {
            failSecondPageOnce = false;
            return Promise.reject(new Error("page 2 transient failure"));
          }

          const truncatedPageSize = Math.min(reqLimit, 41);
          const slice = allTodoRows.slice(reqOffset, reqOffset + truncatedPageSize);
          const nextOffset = reqOffset + slice.length;
          const hasMore = nextOffset < allTodoRows.length;
          const reply = windowReply(table, fields, slice, {
            viewID: "v_board",
            viewETag: views.v_board.viewETag,
            queryRev: views.v_board.queryRev,
            total: allTodoRows.length,
            offset: reqOffset,
            hasMore,
            nextOffset,
          });
          if (reqOffset === 0 && holdOnce) {
            holdOnce = false;
            return new Promise((resolve) => {
              holdNextPage = () => resolve(reply);
            }) as never;
          }
          return Promise.resolve(reply);
        }
        return Promise.resolve(
          windowReply(table, fields, initialWindowRows, {
            viewID: "v_board",
            viewETag: views.v_board.viewETag,
            queryRev: views.v_board.queryRev,
            total: allTodoRows.length,
            offset: 0,
            hasMore: true,
            nextOffset: 200,
          }),
        );
      }
      return Promise.resolve(ok({ items: [] }));
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <BoardView table={table} view={views.v_board} readOnly={false} onOpenRow={() => {}} />
      </QueryClientProvider>,
    );

    const todoLane = await screen.findByRole("region", { name: "Todo" });
    await waitFor(() => {
      expect(todoLane.querySelectorAll("article")).toHaveLength(83);
      expect(todoLane.querySelector('[data-board-lane-count="todo"]')?.textContent).toBe("540");
    });

    await user.click(within(todoLane).getByRole("button", { name: wt("LoadMoreCards") }));
    await waitFor(() => expect(holdNextPage).toBeDefined());
    expect(todoLane.querySelectorAll("article")).toHaveLength(83);

    await act(async () => {
      holdNextPage?.();
      await Promise.resolve();
    });
    await waitFor(() => {
      expect(todoLane.querySelectorAll("article")).toHaveLength(164);
    });

    await user.click(within(todoLane).getByRole("button", { name: wt("LoadMoreCards") }));
    const errBox = await waitFor(() => {
      const el = todoLane.querySelector<HTMLElement>('[data-board-lane-error="todo"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(errBox.textContent).toContain("page 2 transient failure");
    expect(todoLane.querySelectorAll("article")).toHaveLength(164);

    await user.click(within(errBox).getByRole("button", { name: wt("Retry") }));
    await waitFor(() => {
      expect(todoLane.querySelector('[data-board-lane-error="todo"]')).toBeNull();
      expect(todoLane.querySelectorAll("article")).toHaveLength(205);
    });

    let prevCount = 205;
    while (prevCount < 540) {
      const loadMoreBtn = within(todoLane).getByText(wt("LoadMoreCards")).closest("button")!;
      fireEvent.click(loadMoreBtn);
      expect(todoLane.querySelectorAll("article").length).toBeGreaterThanOrEqual(prevCount);
      await waitFor(() => {
        const current = todoLane.querySelectorAll("article").length;
        expect(current).toBeGreaterThan(prevCount);
      });
      prevCount = todoLane.querySelectorAll("article").length;
    }

    expect(todoLane.querySelectorAll("article")).toHaveLength(540);
    expect(within(todoLane).queryByText(wt("LoadMoreCards"))).toBeNull();
    const renderedTitles = Array.from(todoLane.querySelectorAll("article")).map((el) => el.textContent);
    expect(new Set(renderedTitles).size).toBe(540);
    expect(laneRequestLimits.every((lim) => lim === 50)).toBe(true);
    expect(laneRequestOffsets[0]).toBe(0);
    expect(laneRequestOffsets.at(-1)).toBe(533);
  });

  it("B5: preserves exact contiguous prefix with zero missing cards when moving cards out after Load More even if main batch refetch lags behind lane query", async () => {
    chooseLocale("en");
    const { table, views } = makeRichTable("board");
    const storeRows: Row[] = [
      ...Array.from({ length: 140 }, (_, index) => ({
        rowID: `r_t_${index + 1}`,
        etag: `et_${index + 1}`,
        values: { title: `Issue #${index + 1}`, status: "todo" },
      })),
      ...Array.from({ length: 10 }, (_, index) => ({
        rowID: `r_d_${index + 1}`,
        etag: `ed_${index + 1}`,
        values: { title: `Done #${index + 1}`, status: "done" },
      })),
    ];

    let delayMainBatch = false;
    const pendingMainBatches: Array<() => void> = [];

    vi.spyOn(client, "POST").mockImplementation((path, options) => {
      const body = (options as {
        body?: {
          aggregate?: unknown[];
          groupBy?: string[];
          filter?: { field?: string; value?: string };
          offset?: number;
          limit?: number;
          fields?: string[];
        };
      })?.body ?? {};
      const fields = body.fields ?? table.fields.map((f) => f.id);
      if (body.aggregate && body.groupBy) {
        const todoCount = storeRows.filter((r) => r.values.status === "todo").length;
        const doneCount = storeRows.filter((r) => r.values.status === "done").length;
        return Promise.resolve(
          ok({
            kind: "aggregate",
            tableID: table.id,
            definitionETag: table.definitionETag,
            items: [
              { group: { status: "todo" }, count: todoCount },
              { group: { status: "done" }, count: doneCount },
            ],
            pagination: { has_more_before: false, has_more_after: false },
          }),
        );
      }
      if (String(path).endsWith("/rows/window")) {
        if (body.filter?.field === "status" && body.filter?.value === "todo") {
          const todoRows = storeRows.filter((r) => r.values.status === "todo");
          const reqOffset = body.offset ?? 0;
          const reqLimit = body.limit ?? 50;
          const slice = todoRows.slice(reqOffset, reqOffset + reqLimit);
          const nextOffset = reqOffset + slice.length;
          return Promise.resolve(
            windowReply(table, fields, slice, {
              viewID: "v_board",
              viewETag: views.v_board.viewETag,
              queryRev: views.v_board.queryRev,
              total: todoRows.length,
              offset: reqOffset,
              hasMore: nextOffset < todoRows.length,
              nextOffset,
            }),
          );
        }
        const currentTodoPrefix = storeRows.filter((r) => r.values.status === "todo").slice(0, 82);
        const currentDoneRows = storeRows.filter((r) => r.values.status === "done");
        const reply = windowReply(table, fields, [...currentTodoPrefix, ...currentDoneRows], {
          viewID: "v_board",
          viewETag: views.v_board.viewETag,
          queryRev: views.v_board.queryRev,
          total: storeRows.length,
          offset: 0,
          hasMore: true,
          nextOffset: 200,
        });
        if (delayMainBatch) {
          return new Promise((resolve) => {
            pendingMainBatches.push(() => resolve(reply));
          }) as never;
        }
        return Promise.resolve(reply);
      }
      return Promise.resolve(ok({ items: [] }));
    });

    vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
      const body = (options as { body?: { updates?: Array<{ row: string; set?: Record<string, unknown> }> } })?.body;
      const upd = body?.updates?.[0];
      if (upd) {
        const target = storeRows.find((r) => r.rowID === upd.row);
        if (target && upd.set) {
          target.values = { ...target.values, ...upd.set };
          target.etag = `${target.etag}_m`;
        }
      }
      return ok({
        status: "committed",
        committed: true,
        items: upd ? [{ action: "updateRow", status: "applied", rowID: upd.row }] : [],
      });
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <BoardView table={table} view={views.v_board} readOnly={false} onOpenRow={() => {}} />
      </QueryClientProvider>,
    );

    const todoLane = await screen.findByRole("region", { name: "Todo" });
    const doneLane = await screen.findByRole("region", { name: "Done" });
    await waitFor(() => {
      expect(todoLane.querySelectorAll("article")).toHaveLength(82);
      expect(todoLane.querySelector('[data-board-lane-count="todo"]')?.textContent).toBe("140");
    });

    fireEvent.click(within(todoLane).getByText(wt("LoadMoreCards")).closest("button")!);
    await waitFor(() => {
      expect(todoLane.querySelectorAll("article")).toHaveLength(140);
    });
    expect(within(todoLane).queryByText(wt("LoadMoreCards"))).toBeNull();

    delayMainBatch = true;

    const dragFirstTodoToDone = (cardTitle: string) => {
      const card = within(todoLane).getByText(cardTitle).closest("article")!;
      const transfer = {
        data: {} as Record<string, string>,
        get types() { return Object.keys(this.data); },
        setData(k: string, v: string) { this.data[k] = v; },
        getData(k: string) { return this.data[k] ?? ""; },
        effectAllowed: "move",
        dropEffect: "move",
      };
      fireEvent.dragStart(card, { dataTransfer: transfer });
      fireEvent.dragOver(doneLane, { dataTransfer: transfer });
      fireEvent.drop(doneLane, { dataTransfer: transfer });
      fireEvent.dragEnd(card, { dataTransfer: transfer });
    };

    dragFirstTodoToDone("Issue #1");
    await waitFor(() => {
      expect(todoLane.querySelector('[data-board-lane-count="todo"]')?.textContent).toBe("139");
      expect(todoLane.querySelectorAll("article")).toHaveLength(139);
    });
    const renderedAfterOne = Array.from(todoLane.querySelectorAll("article")).map((el) => el.textContent?.trim());
    const expectedAfterOne = storeRows
      .filter((r) => r.values.status === "todo")
      .map((r) => String(r.values.title));
    expect(renderedAfterOne).toEqual(expectedAfterOne);
    expect(renderedAfterOne).toContain("Issue #83");

    await act(async () => {
      while (pendingMainBatches.length > 0) pendingMainBatches.shift()?.();
      await Promise.resolve();
    });
    expect(todoLane.querySelectorAll("article")).toHaveLength(139);

    for (const label of ["Issue #2", "Issue #3", "Issue #4", "Issue #5"]) {
      dragFirstTodoToDone(label);
      const expectedRemaining = storeRows.filter((r) => r.values.status === "todo").length;
      await waitFor(() => {
        expect(todoLane.querySelector('[data-board-lane-count="todo"]')?.textContent).toBe(String(expectedRemaining));
        expect(todoLane.querySelectorAll("article")).toHaveLength(expectedRemaining);
      });
    }

    await act(async () => {
      while (pendingMainBatches.length > 0) pendingMainBatches.shift()?.();
      await Promise.resolve();
    });

    const renderedAfterFive = Array.from(todoLane.querySelectorAll("article")).map((el) => el.textContent?.trim());
    const expectedAfterFive = storeRows
      .filter((r) => r.values.status === "todo")
      .map((r) => String(r.values.title));
    expect(renderedAfterFive).toHaveLength(135);
    expect(renderedAfterFive).toEqual(expectedAfterFive);
    expect(new Set(renderedAfterFive).size).toBe(135);
  });
});
