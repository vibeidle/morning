import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { describe, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import type { Table, View } from "@/lib/workspace-rows";
import { TableCoreGrid } from "./grid";
import { ok, registerGridTestHooks, setup, windowReply } from "./__fixtures__/grid-test-helpers";

registerGridTestHooks();

function setupMultiViewTable(initialViewID: string) {
  const table: Table = structuredClone(tableFixture);
  table.fields.push(
    {
      ...table.fields[1],
      id: "fld_status",
      name: "Status",
      kind: "select",
      config: { options: [{ id: "opt_todo", name: "Todo", color: "blue" }, { id: "opt_done", name: "Done", color: "green" }] },
      sortable: true,
      operators: ["is"],
      fullTextSelected: false,
    },
    {
      ...table.fields[1],
      id: "fld_start",
      name: "Start date",
      kind: "date",
      config: {},
      sortable: true,
      operators: ["eq", "gte", "lte"],
      fullTextSelected: false,
    },
    {
      ...table.fields[1],
      id: "fld_end",
      name: "End date",
      kind: "date",
      config: {},
      sortable: true,
      operators: ["eq", "gte", "lte"],
      fullTextSelected: false,
    },
  );
  const allFieldIDs = table.fields.map((field) => field.id);
  const baseView = table.defaultView.view;
  baseView.fieldOrder = allFieldIDs;
  baseView.hidden = [];

  const viewsByID: Record<string, View> = {
    default: {
      ...structuredClone(table.defaultView),
      view: { ...baseView, id: "default", name: "All orders", layout: "table" },
    },
    v_board: {
      ...structuredClone(table.defaultView),
      isDefault: false,
      viewETag: "vb1",
      queryRev: "qb1",
      view: {
        ...baseView,
        id: "v_board",
        name: "Kanban board",
        layout: "board",
        groupByFieldID: "fld_status",
      },
    },
    v_cal: {
      ...structuredClone(table.defaultView),
      isDefault: false,
      viewETag: "vc1",
      queryRev: "qc1",
      view: {
        ...baseView,
        id: "v_cal",
        name: "Schedule calendar",
        layout: "calendar",
        dateFieldID: "fld_start",
        endDateFieldID: "fld_end",
        calendarMode: "month",
      },
    },
    v_gantt: {
      ...structuredClone(table.defaultView),
      isDefault: false,
      viewETag: "vg1",
      queryRev: "qg1",
      view: {
        ...baseView,
        id: "v_gantt",
        name: "Timeline gantt",
        layout: "gantt",
        dateFieldID: "fld_start",
        endDateFieldID: "fld_end",
        ganttScale: "month",
        ganttRowMode: "all_rows",
      },
    },
  };
  table.views = Object.values(viewsByID).map((entry) => ({
    id: entry.view.id,
    name: entry.view.name,
    viewETag: entry.viewETag,
    queryRev: entry.queryRev,
    isDefault: entry.isDefault,
    status: entry.status,
  }));
  table.defaultView = viewsByID.default;

  const rows = [
    {
      rowID: "r1",
      etag: "e1",
      values: {
        name: "Alpha task",
        amount: 42,
        score: 9,
        fld_status: "opt_todo",
        fld_start: "2026-03-10",
        fld_end: "2026-03-14",
      },
    },
  ];

  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options: unknown) => {
    if (endpoint.endsWith("/{vid}")) {
      const { vid } = (options as { params: { path: { vid: string } } }).params.path;
      return ok(structuredClone(viewsByID[vid] ?? viewsByID.default)) as never;
    }
    if (endpoint.includes("/stats")) {
      return ok({ tableID: table.id, groups: [{ key: "opt_todo", count: 1 }, { key: "opt_done", count: 0 }] }) as never;
    }
    return ok(structuredClone(table)) as never;
  });

  vi.spyOn(client, "POST").mockImplementation(async (endpoint: string, options: unknown) => {
    const body = (options as { body?: { aggregate?: unknown[]; fields?: string[]; rows?: string[]; view?: string } })?.body ?? {};
    if (body.aggregate) {
      return ok({ kind: "aggregate", items: [{ total: rows.length }], pagination: { has_more_before: false, has_more_after: false } }) as never;
    }
    if (endpoint.endsWith("/rows/window") || endpoint.endsWith("/rows/query")) {
      const reqFields = body.fields ?? allFieldIDs;
      const project = (values: Record<string, unknown>) =>
        Object.fromEntries(Object.entries(values).filter(([key]) => reqFields.includes(key)));
      if (body.rows) {
        return ok({
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, reqFields),
          kind: "exact",
          items: rows.filter((r) => body.rows!.includes(r.rowID)).map((row) => ({ row: { ...row, values: project(row.values) } })),
        }) as never;
      }
      const activeView = viewsByID[body.view ?? initialViewID] ?? viewsByID.default;
      return windowReply(
        table,
        reqFields,
        rows.map((row) => ({ ...row, values: project(row.values) })),
        {
          viewID: activeView.view.id,
          viewETag: activeView.viewETag,
          queryRev: activeView.queryRev,
          total: rows.length,
        },
      ) as never;
    }
    return ok({}) as never;
  });

  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    width: 800,
    height: 600,
    top: 0,
    left: 0,
    right: 800,
    bottom: 600,
    x: 0,
    y: 0,
    toJSON: () => ({}),
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rendered = render(
    <QueryClientProvider client={queryClient}>
      <TableCoreGrid
        node={gridNode}
        viewID={initialViewID}
      />
    </QueryClientProvider>,
  );
  return { ...rendered, table, view: viewsByID[initialViewID] };
}

describe("P0-C: single-row 44px topbar and unified 300px View Settings popover", () => {
  it("renders single-row h-11 topbar with tabs + toolbar, no ViewConfig button, exact 1 TableSettings button, and right-most solid New button", async () => {
    chooseLocale("zh-Hans");
    setup();
    await screen.findByRole("grid");

    const section = screen.getByRole("region", { name: "Orders" });
    const topbar = section.querySelector<HTMLElement>("[data-table-topbar]");
    expect(topbar).toBeTruthy();
    expect(topbar?.className).toContain("h-11");
    expect(topbar?.className).toContain("@container/table-bar");

    const tabsBar = topbar!.querySelector<HTMLElement>("[data-view-tabs-bar]");
    const toolbar = topbar!.querySelector<HTMLElement>("[data-view-toolbar]");
    expect(tabsBar).toBeTruthy();
    expect(toolbar).toBeTruthy();

    expect(within(topbar!).queryByRole("button", { name: /视图配置|View config/ })).toBeNull();
    expect(within(section).getAllByRole("button", { name: wt("TableSettings") })).toHaveLength(1);
    expect(within(toolbar!).getByRole("button", { name: wt("FieldConfig") }).textContent).toContain("字段");

    const addButton = within(toolbar!).getByRole("button", { name: wt("AddRecord") });
    expect(addButton.textContent).toContain("新建");
    expect(toolbar!.lastElementChild).toBe(addButton);

    const toolbarButtons = Array.from(toolbar!.querySelectorAll("button"));
    const filterIdx = toolbarButtons.findIndex((b) => b.getAttribute("aria-label") === wt("Filter"));
    const sortIdx = toolbarButtons.findIndex((b) => b.getAttribute("aria-label") === wt("Sort"));
    const fieldsIdx = toolbarButtons.findIndex((b) => b.getAttribute("aria-label") === wt("FieldConfig"));
    const rowHeightIdx = toolbarButtons.findIndex((b) => b.getAttribute("aria-label") === wt("RowHeight"));
    const settingsIdx = toolbarButtons.findIndex((b) => b.getAttribute("aria-label") === wt("TableSettings"));
    const searchIdx = toolbarButtons.findIndex((b) => b.getAttribute("aria-label") === wt("SearchTable"));
    const addIdx = toolbarButtons.findIndex((b) => b.getAttribute("aria-label") === wt("AddRecord"));

    expect(filterIdx).toBeGreaterThanOrEqual(0);
    expect(sortIdx).toBeGreaterThan(filterIdx);
    expect(fieldsIdx).toBeGreaterThan(sortIdx);
    expect(rowHeightIdx).toBeGreaterThan(fieldsIdx);
    expect(settingsIdx).toBeGreaterThan(rowHeightIdx);
    expect(searchIdx).toBeGreaterThan(settingsIdx);
    expect(addIdx).toBeGreaterThan(searchIdx);

    const collapsibleLabels = toolbar!.querySelectorAll(".\\@max-\\[1120px\\]\\/table-bar\\:hidden");
    expect(collapsibleLabels.length).toBeGreaterThanOrEqual(4);
  });

  it("opens unified 300px View Settings popover from active tab chevron to rename, switch layout, freeze column, and toggle whole-table open mode", async () => {
    chooseLocale("zh-Hans");
    const user = userEvent.setup();
    const { table, writes } = setup();
    const settingsPatches: Record<string, unknown>[] = [];
    const basePatch = vi.mocked(client.PATCH).getMockImplementation()! as (endpoint: string, options: unknown) => Promise<unknown>;
    vi.mocked(client.PATCH).mockImplementation(async (endpoint: string, options: unknown) => {
      if (endpoint === "/api/v1/workspace/tables/{id}") {
        const body = (options as { body: Record<string, unknown> }).body;
        settingsPatches.push(body);
        table.recordPage = body.recordPage as Table["recordPage"];
        return ok({
          status: "committed",
          committed: true,
          requestID: body.requestID,
          items: [{ nodeID: table.id, action: "updateSettings", status: "applied" }],
        }) as never;
      }
      return basePatch(endpoint, options) as never;
    });
    const rawWrites = writes as Array<Record<string, unknown>>;

    await screen.findByRole("grid");
    const trigger = screen.getByRole("button", { name: wt("ViewSettings") });
    await user.click(trigger);

    const popover = await screen.findByRole("dialog", { name: wt("ViewSettings") });
    expect(popover.getAttribute("data-view-settings-popover")).toBe("");
    expect(popover.className).toContain("w-[300px]");

    const nameInput = within(popover).getByRole("textbox", { name: wt("ViewName") }) as HTMLInputElement;
    expect(nameInput.value).toBe("Orders");
    await user.clear(nameInput);
    await user.type(nameInput, "Core Orders{Enter}");
    await waitFor(() => expect(rawWrites.some((item) => item.name === "Core Orders")).toBe(true));

    const freezeSelect = within(popover).getByRole("combobox", { name: wt("FrozenColumn") });
    await waitFor(() => expect(freezeSelect.hasAttribute("disabled")).toBe(false));
    await user.click(freezeSelect);
    await user.click(await screen.findByRole("option", { name: "Amount" }));
    await waitFor(() => expect(rawWrites.some((item) => item.frozenFieldID === "amount")).toBe(true));

    const openModeGroup = within(popover).getByRole("group", { name: "打开记录时（整张表）" });
    const fullPageButton = within(openModeGroup).getByRole("button", { name: "整页" });
    await waitFor(() => expect(fullPageButton.hasAttribute("disabled")).toBe(false));
    expect(within(openModeGroup).getByRole("button", { name: "侧栏" }).getAttribute("aria-pressed")).toBe("true");
    await user.click(fullPageButton);
    await waitFor(() => expect(settingsPatches).toHaveLength(1));
    expect(settingsPatches[0]).toMatchObject({ recordPage: { mode: "full_page" } });

    const layoutGroup = within(popover).getByRole("group", { name: wt("ViewLayout") });
    const timelineTile = within(layoutGroup).getByRole("button", { name: wt("LayoutTimeline") });
    await waitFor(() => expect(timelineTile.hasAttribute("disabled")).toBe(false));
    expect(within(layoutGroup).getByRole("button", { name: wt("LayoutTable") }).getAttribute("aria-pressed")).toBe("true");
    await user.click(timelineTile);
    await waitFor(() => expect(rawWrites.some((item) => item.layout === "timeline")).toBe(true));
  });

  it("folds 6 long-named views into More views dropdown while keeping the + New view icon button visible", async () => {
    chooseLocale("en");
    const longNames = [
      "Active Enterprise Renewals Q1",
      "Pending Contract Legal Reviews",
      "Strategic Expansion Pipeline",
      "Customer Escalations Priority",
      "Weekly Executive Snapshot View",
      "Archived Historical Opportunities",
    ];

    const origClientWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
    const origRect = HTMLElement.prototype.getBoundingClientRect;
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get() {
        return this.getAttribute?.("role") === "tablist" ? 360 : 800;
      },
    });
    HTMLElement.prototype.getBoundingClientRect = function () {
      const textLen = (this.textContent ?? "").trim().length;
      const w = Math.max(28, Math.min(180, textLen * 7));
      return {
        x: 0,
        y: 0,
        top: 0,
        left: 0,
        right: w,
        bottom: 28,
        width: w,
        height: 28,
        toJSON: () => ({}),
      } as DOMRect;
    };

    try {
      setup(undefined, false, undefined, (table) => {
        table.defaultView.view.name = longNames[0];
        table.views = longNames.map((name, idx) => ({
          id: idx === 0 ? "default" : `v_${idx}`,
          name,
          viewETag: idx === 0 ? table.defaultView.viewETag : `etag_${idx}`,
          queryRev: idx === 0 ? table.defaultView.queryRev : `q_${idx}`,
          isDefault: idx === 0,
          status: "ready",
        }));
      });
      await screen.findByRole("grid");
      expect(screen.getByRole("tab", { name: longNames[0], selected: true })).toBeTruthy();
      expect(screen.getByRole("button", { name: wt("NewView") })).toBeTruthy();
      const morePattern = new RegExp(formatMessage(wt("MoreViews"), { n: 1 }).replace("1", "\\d+"));
      expect(await screen.findByRole("button", { name: morePattern })).toBeTruthy();
    } finally {
      if (origClientWidth) Object.defineProperty(HTMLElement.prototype, "clientWidth", origClientWidth);
      else Reflect.deleteProperty(HTMLElement.prototype, "clientWidth");
      HTMLElement.prototype.getBoundingClientRect = origRect;
    }
  });

  it.each(["default", "v_board", "v_cal", "v_gantt"] as const)(
    "hosts %s layout controls inside the single 44px topbar without a second header bar",
    async (viewID) => {
      chooseLocale("en");
      const { container } = setupMultiViewTable(viewID);
      await screen.findByRole("region", { name: "Orders" });
      const topbar = container.querySelector<HTMLElement>("[data-table-topbar]");
      expect(topbar).toBeTruthy();
      expect(topbar?.className).toContain("h-11");

      if (viewID === "default") {
        await screen.findByRole("grid");
        expect(within(topbar!).getByRole("button", { name: wt("RowHeight") })).toBeTruthy();
      } else if (viewID === "v_board") {
        await screen.findByRole("region", { name: "Todo" });
        expect(within(topbar!).queryByRole("button", { name: wt("RowHeight") })).toBeNull();
      } else if (viewID === "v_cal") {
        await waitFor(() => {
          expect(within(topbar!).getByRole("button", { name: wt("CalendarModeWeek") })).toBeTruthy();
          expect(within(topbar!).getByRole("button", { name: wt("TodayButton") })).toBeTruthy();
        });
        expect(container.querySelector("[data-calendar-view] > header")).toBeNull();
      } else {
        await waitFor(() => {
          expect(within(topbar!).getByRole("button", { name: wt("GanttScaleWeek") })).toBeTruthy();
          expect(within(topbar!).getByRole("button", { name: wt("TodayButton") })).toBeTruthy();
        });
        expect(container.querySelector("[data-gantt-view] > header")).toBeNull();
      }
      expect(within(container).getAllByRole("button", { name: wt("TableSettings") })).toHaveLength(1);
    },
  );
});
