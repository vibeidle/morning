import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import type { Row, Table } from "@/lib/workspace-rows";
import type { WorkspaceRefs } from "@/lib/workspace-refs";
import { errorsChinese, errorsEnglish } from "@/locales/errors";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode } from "@/test/row-fixtures";
import { TableCoreGrid } from "./grid";
import { ENABLED_VIEW_TYPES, VIEW_TYPE_REGISTRY, getViewTypeSpec, isEnabledViewLayout } from "./view-registry";
import { tableKeys } from "./window";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

function boardTableWithCover(): Table {
  const fields: Table["fields"] = [
    { id: "fld_title", name: "Title", kind: "text", description: "", writable: true, sortable: true, groupable: false, operators: ["eq"], fullTextEligible: true, fullTextSelected: true, orderedIndex: true, membershipIndex: false, config: {} },
    { id: "fld_status", name: "Status", kind: "select", description: "", writable: true, sortable: true, groupable: true, operators: ["eq", "in", "isEmpty"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { options: [{ id: "opt_todo", name: "Todo", color: "gray" }, { id: "opt_done", name: "Done", color: "green" }] } },
    { id: "fld_cover", name: "Cover", kind: "attachment", description: "", writable: true, sortable: false, groupable: false, operators: ["isEmpty", "hasAny"], fullTextEligible: false, fullTextSelected: false, orderedIndex: false, membershipIndex: true, config: {} },
  ];
  const fieldOrder = fields.map(f => f.id);
  return {
    id: "tbl_board",
    path: "/Board.data",
    name: "Board",
    primary: "fld_title",
    definitionETag: "def_b1",
    tableETag: "tbl_b1",
    optionsRev: 1,
    fields,
    views: [
      { id: "view_table", name: "Table", viewETag: "vt_1", queryRev: "qt_1", isDefault: true, status: "ready" },
      { id: "view_board", name: "Board", viewETag: "vb_1", queryRev: "qb_1", isDefault: false, status: "ready" },
    ],
    defaultView: {
      isDefault: true,
      status: "ready",
      viewETag: "vt_1",
      queryRev: "qt_1",
      issues: [],
      view: { id: "view_table", name: "Table", layout: "table", fieldOrder, hidden: [], widths: {}, sort: [] },
    },
    indexes: [],
    fullText: ["fld_title"],
  };
}

const boardRefs: WorkspaceRefs = {
  attachments: {
    file_img: {
      id: "file_img",
      name: "hero.png",
      ext: "png",
      mimeType: "image/png",
      size: 2048,
      status: "success",
      kind: "image",
      url: "/files/file_img",
      thumbUrl: "/files/file_img?w=192",
    },
    file_missing: {
      id: "file_missing",
      name: "deleted.png",
      ext: "png",
      mimeType: "image/png",
      size: 0,
      status: "missing",
      kind: "image",
      url: "/files/file_missing",
    },
    file_pdf: {
      id: "file_pdf",
      name: "spec.pdf",
      ext: "pdf",
      mimeType: "application/pdf",
      size: 4096,
      status: "success",
      kind: "document",
      url: "/files/file_pdf",
    },
  },
};

beforeEach(() => {
  chooseLocale("en");
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    width: 1000,
    height: 600,
    top: 0,
    left: 0,
    right: 1000,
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

it("registers symmetric frontend ViewTypeRegistry with table/board/timeline/calendar/gantt/plugin", () => {
  expect(ENABLED_VIEW_TYPES.map(spec => spec.layout)).toEqual(["table", "board", "timeline", "calendar", "gantt", "plugin"]);
  expect(isEnabledViewLayout("calendar")).toBe(true);
  expect(isEnabledViewLayout("gantt")).toBe(true);
  expect(isEnabledViewLayout("plugin")).toBe(true);
  expect(VIEW_TYPE_REGISTRY.find(spec => spec.layout === "plugin")?.reservedForPlugin).toBe(true);
  expect(getViewTypeSpec("calendar")?.dateField).toBe("required");
  expect(getViewTypeSpec("calendar")?.endDateField).toBe("optional");
  expect(getViewTypeSpec("gantt")?.groupByField).toBe("optional");
  expect(getViewTypeSpec("board")?.coverField).toBe("optional");
});

it("BoardView uses single /rows/window batch + exact readStats counts, switches coverFieldID via uiRev with 0 row refetches, and safely degrades missing/non-image covers", async () => {
  const user = userEvent.setup();
  const table = boardTableWithCover();
  const boardView: Table["defaultView"] = {
    isDefault: false,
    status: "ready",
    viewETag: "vb_1",
    queryRev: "qb_1",
    issues: [],
    view: {
      id: "view_board",
      name: "Board",
      layout: "board",
      groupByFieldID: "fld_status",
      fieldOrder: table.fields.map(f => f.id),
      hidden: [],
      widths: {},
      sort: [{ field: "fld_title", desc: false }],
    },
  };
  const rows: Row[] = [
    { rowID: "r_img", etag: "e1", values: { fld_title: "Alpha cover card", fld_status: "opt_todo", fld_cover: ["file_img"] } },
    { rowID: "r_miss", etag: "e2", values: { fld_title: "Beta missing cover", fld_status: "opt_todo", fld_cover: ["file_missing"] } },
    { rowID: "r_pdf", etag: "e3", values: { fld_title: "Gamma pdf only", fld_status: "opt_done", fld_cover: ["file_pdf"] } },
  ];

  let windowCalls = 0;
  let statsGroupCalls = 0;
  const viewPatches: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(boardView);
    throw new Error(`Unexpected GET ${path}`);
  });

  vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
    const body = (options as { body: { aggregate?: unknown[]; groupBy?: string[]; fields?: string[]; offset?: number; sort?: unknown } }).body;
    if (path === "/api/v1/workspace/tables/{id}/rows/window") {
      windowCalls++;
      return ok({
        tableID: table.id,
        definitionETag: table.definitionETag,
        optionsRev: 1,
        fields: fieldHeaders(table, body.fields ?? []),
        items: rows,
        refs: boardRefs,
        offset: body.offset ?? 0,
        hasMore: false,
      });
    }
    if (body.aggregate && body.groupBy) {
      statsGroupCalls++;
      return ok({
        kind: "aggregate",
        items: [
          { group: { fld_status: "opt_todo" }, count: 14 },
          { group: { fld_status: "opt_done" }, count: 7 },
        ],
        pagination: { has_more_before: false, has_more_after: false },
      });
    }
    if (body.aggregate) {
      return ok({ kind: "aggregate", items: [{ total: 21 }], pagination: { has_more_before: false, has_more_after: false } });
    }
    throw new Error(`Unexpected POST ${path}`);
  });

  vi.spyOn(client, "PATCH").mockImplementation(async (path: string, options) => {
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") {
      const body = (options as { body: Record<string, unknown> }).body;
      viewPatches.push(body);
      const nextCover = typeof body.coverFieldID === "string" ? body.coverFieldID : undefined;
      boardView.view = { ...boardView.view, coverFieldID: nextCover };
      boardView.viewETag = "vb_2";
      table.views[1] = { ...table.views[1], viewETag: "vb_2" };
      return ok({
        status: "committed",
        committed: true,
        items: [{ nodeID: table.id, action: "updateView", status: "applied", viewID: "view_board", viewETag: "vb_2" }],
      });
    }
    const body = (options as { body: { updates: Array<{ row: string; set?: Record<string, unknown> }> } }).body;
    const upd = body.updates[0];
    const target = rows.find(r => r.rowID === upd.row);
    if (target && upd.set) Object.assign(target.values, upd.set);
    return ok({ status: "committed", items: [{ rowID: upd.row, action: "update", status: "applied" }] });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidateSpy = vi.spyOn(cache, "invalidateQueries");
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <TableCoreGrid node={{ ...gridNode, id: table.id, path: table.path }} viewID="view_board" />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  const todoLane = await screen.findByRole("region", { name: "Todo" });
  const doneLane = screen.getByRole("region", { name: "Done" });
  expect(await within(todoLane).findByText("Alpha cover card")).toBeTruthy();
  expect(within(todoLane).getByText("Beta missing cover")).toBeTruthy();
  expect(within(doneLane).getByText("Gamma pdf only")).toBeTruthy();

  await waitFor(() => {
    expect(todoLane.querySelector('[data-board-lane-count="opt_todo"]')?.textContent).toBe("14");
    expect(doneLane.querySelector('[data-board-lane-count="opt_done"]')?.textContent).toBe("7");
  });
  expect(windowCalls).toBe(1);
  expect(statsGroupCalls).toBeGreaterThanOrEqual(1);

  expect(todoLane.querySelector('[data-board-cover="r_img"]')).toBeNull();
  expect(screen.queryByRole("combobox", { name: wt("CoverField") })).toBeNull();
  await user.click(screen.getByRole("button", { name: wt("ViewSettings") }));
  const coverSelect = await screen.findByRole("combobox", { name: wt("CoverField") });
  await user.click(coverSelect);
  await user.click(await screen.findByRole("option", { name: "Cover" }));

  await waitFor(() => expect(viewPatches).toHaveLength(1));
  expect(viewPatches[0]).toMatchObject({ ifViewETag: "vb_1", coverFieldID: "fld_cover" });
  expect(windowCalls).toBe(1);

  const imgCover = todoLane.querySelector('[data-board-cover="r_img"] img') as HTMLImageElement | null;
  expect(imgCover).toBeTruthy();
  expect(imgCover?.getAttribute("src")).toBe("/files/file_img?w=384");
  expect(todoLane.querySelector('[data-board-cover="r_miss"]')).toBeNull();
  expect(doneLane.querySelector('[data-board-cover="r_pdf"]')).toBeNull();

  const card = within(todoLane).getByText("Alpha cover card").closest("article")!;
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

  await waitFor(() => {
    const invalidated = invalidateSpy.mock.calls.map(call => JSON.stringify(call[0]?.queryKey));
    expect(invalidated).toContain(JSON.stringify(tableKeys.calendarPrefix(table.id)));
    expect(invalidated).toContain(JSON.stringify(tableKeys.ganttPrefix(table.id)));
    expect(invalidated).toContain(JSON.stringify(tableKeys.timelinePrefix(table.id)));
    expect(invalidated).toContain(JSON.stringify(tableKeys.boardPrefix(table.id)));
  });
});

it("BoardView invalidates cached lanes after a cross-lane drag write conflict", async () => {
  const table = boardTableWithCover();
  const fieldOrder = table.fields.map(f => f.id);
  const boardView: Table["defaultView"] = {
    isDefault: false,
    status: "ready",
    viewETag: "vb_1",
    queryRev: "qb_1",
    issues: [],
    view: { id: "view_board", name: "Board", layout: "board", groupByFieldID: "fld_status", fieldOrder, hidden: [], widths: {}, sort: [] },
  };
  let windowCalls = 0;

  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    if (path === "/api/v1/workspace/tables/{id}/views/{vid}") return ok(boardView);
    throw new Error(`Unexpected GET ${path}`);
  });
  vi.spyOn(client, "POST").mockImplementation(async (path: string, options) => {
    const body = (options as { body: Record<string, unknown> }).body;
    if (path === "/api/v1/workspace/tables/{id}/stats") {
      return ok({ tableID: table.id, definitionETag: table.definitionETag, optionsRev: 1, total: 1, groups: [] });
    }
    if (path === "/api/v1/workspace/tables/{id}/rows/window") {
      windowCalls++;
      return ok({
        tableID: table.id,
        definitionETag: table.definitionETag,
        optionsRev: 1,
        fields: fieldHeaders(table, (body.fields as string[]) ?? []),
        items: [
          {
            rowID: "r_c1",
            etag: `ec_${windowCalls}`,
            values: { fld_title: windowCalls === 1 ? "Stale card" : "Fresh card", fld_status: "opt_todo" },
          },
        ],
        total: 1,
        offset: 0,
        hasMore: false,
      });
    }
    throw new Error(`Unexpected POST ${path}`);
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
      <EvidencePeekProvider>
        <TableCoreGrid node={{ ...gridNode, id: table.id, path: table.path }} viewID="view_board" />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  const todoLane = await screen.findByRole("region", { name: "Todo" });
  const doneLane = screen.getByRole("region", { name: "Done" });
  expect(await within(todoLane).findByText("Stale card")).toBeTruthy();

  const card = within(todoLane).getByText("Stale card").closest("article")!;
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

  expect(await screen.findByText(errorsChinese["workspace.cell_conflict"])).toBeTruthy();
  act(() => { chooseLocale("en"); });
  expect(await screen.findByText(errorsEnglish["workspace.cell_conflict"])).toBeTruthy();
  expect(await within(todoLane).findByText("Fresh card")).toBeTruthy();
  expect(windowCalls).toBeGreaterThanOrEqual(2);
});
