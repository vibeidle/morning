import { act, cleanup, fireEvent, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { PropsWithChildren } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import * as workspaceRows from "@/lib/workspace-rows";
import type { Row, Table, View } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import { BoardView } from "./board-view";
import { TableCoreGrid } from "./grid";
import { tableKeys, useRowWindow } from "./window";

const ok = (data: unknown) => ({ data: JSON.stringify({ code: "ok", data }), response: new Response(null) }) as never;

function makeTable(): Table {
  const base = structuredClone(tableFixture);
  return {
    ...base,
    defaultView: { ...base.defaultView, queryRev: "dq1" },
    views: base.views.map((v, idx) => ({ ...v, queryRev: idx === 0 ? "dq1" : "fq1" })),
  };
}

beforeEach(() => {
  chooseLocale("en");
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    width: 900,
    height: 600,
    top: 0,
    left: 0,
    right: 900,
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

it("AC-4: resizing column width (viewETag bump with same queryRev) triggers 0 row refetches; filter/sort change (queryRev bump) refetches", async () => {
  const table = makeTable();
  const rowQueries: Array<{ view?: string; after?: string }> = [];
  const exactQueries: string[][] = [];

  vi.spyOn(workspaceRows, "readRows").mockImplementation(async (_t, v, query) => {
    rowQueries.push({ view: query.view, after: query.after });
    return {
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      viewID: v!.view.id,
      viewETag: v!.viewETag,
      queryRev: v!.queryRev,
      fields: [],
      items: [{ rowID: "r1", etag: "e1", values: {} }],
      pagination: { has_more_before: false, has_more_after: false },
      total: 1,
    };
  });
  vi.spyOn(workspaceRows, "readExactPage").mockImplementation(async (_t, ids) => {
    exactQueries.push(ids);
    return { items: [{ rowID: "r1", etag: "e1", values: { name: "Alpha" } }] };
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const fields = ["name"];
  const { rerender, unmount } = renderHook(
    ({ view }: { view: View }) => useRowWindow(table, view, fields, 0, 30),
    { wrapper, initialProps: { view: table.defaultView } },
  );

  await waitFor(() => expect(rowQueries).toHaveLength(1));
  await waitFor(() => expect(exactQueries).toHaveLength(1));

  const resizedView: View = {
    ...table.defaultView,
    viewETag: "dv2",
    queryRev: "dq1",
    view: { ...table.defaultView.view, widths: { name: 320 } },
  };
  rerender({ view: resizedView });
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 30)); });

  expect(rowQueries).toHaveLength(1);
  expect(exactQueries).toHaveLength(1);
  const allKeys = cache.getQueryCache().getAll().map(q => JSON.stringify(q.queryKey));
  expect(allKeys.some(k => k.includes('"dv2"'))).toBe(false);
  expect(allKeys.some(k => k.includes('"dq1"'))).toBe(true);

  const filteredView: View = {
    ...resizedView,
    viewETag: "dv3",
    queryRev: "dq2",
    view: { ...resizedView.view, filter: { field: "amount", op: "gt", value: 10 } },
  };
  rerender({ view: filteredView });
  await waitFor(() => expect(rowQueries).toHaveLength(2));

  unmount();
  cache.clear();
});

it("AC-5: skeleton sends includeCount:true only on page 0, disables window-focus refetch storm, and never idle-crawls full table", async () => {
  const requests: Array<{ includeCount?: boolean; after?: string }> = [];
  vi.spyOn(workspaceRows, "readRows").mockImplementation(async (_t, v, query) => {
    requests.push({ includeCount: query.includeCount, after: query.after });
    const page2 = !!query.after;
    return {
      kind: "rows",
      tableID: tableFixture.id,
      definitionETag: tableFixture.definitionETag,
      viewID: v!.view.id,
      viewETag: v!.viewETag,
      queryRev: v!.queryRev,
      fields: [],
      items: [{ rowID: page2 ? "r2" : "r1", etag: "e1", values: {} }],
      pagination: { has_more_before: page2, has_more_after: !page2, ...(page2 ? {} : { after_cursor: "c2" }) },
      ...(page2 ? {} : { total: 502 }),
    };
  });
  const exactSpy = vi.spyOn(workspaceRows, "readExactPage").mockResolvedValue({
    items: [{ rowID: "r1", etag: "e1", values: { name: "Order 1" } }],
  });

  const table = makeTable();
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const fields = ["name"];
  const { result, unmount } = renderHook(() => useRowWindow(table, table.defaultView, fields, 0, 30), { wrapper });

  await waitFor(() => expect(result.current.skeleton.hasNextPage).toBe(true));
  await waitFor(() => expect(exactSpy).toHaveBeenCalledTimes(1));

  await act(async () => {
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await new Promise(resolve => setTimeout(resolve, 30));
  });
  expect(requests).toHaveLength(1);
  expect(exactSpy).toHaveBeenCalledTimes(1);

  await act(() => result.current.skeleton.fetchNextPage());
  await waitFor(() => expect(result.current.rows).toHaveLength(2));
  expect(requests).toEqual([
    { includeCount: true, after: undefined },
    { includeCount: false, after: "c2" },
  ]);
  expect(result.current.count).toBe(502);

  unmount();
  cache.clear();
});

it("AC-5 (LoadedGrid): never schedules requestIdleCallback or idle-crawls full table on mount", async () => {
  const table = makeTable();
  const originalRequestIdle = window.requestIdleCallback;
  const idleSpy = vi.fn(() => 1);
  window.requestIdleCallback = idleSpy as unknown as typeof window.requestIdleCallback;
  const gridSkeletonCalls: Array<{ after?: string; includeCount?: boolean }> = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/tables/{id}") return ok(table);
    throw new Error(`Unexpected GET ${path}`);
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { aggregate?: unknown[]; rows?: string[]; fields?: string[]; after?: string; includeCount?: boolean } }).body;
    if (body.aggregate) {
      return ok({ kind: "aggregate", items: [{ total: 502 }], pagination: { has_more_before: false, has_more_after: false } });
    }
    if (body.rows) {
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, body.fields ?? []),
        items: body.rows.map(rowID => ({ row: { rowID, etag: "e1", values: { name: `Order ${rowID}`, amount: 1 } } })),
      });
    }
    gridSkeletonCalls.push({ after: body.after, includeCount: body.includeCount });
    const items = Array.from({ length: 500 }, (_, i) => ({ rowID: `row-${i + 1}`, etag: "e1", values: {} }));
    return ok({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      viewID: table.defaultView.view.id,
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      fields: [],
      items,
      total: 502,
      pagination: { has_more_before: false, has_more_after: true, after_cursor: "p2" },
    });
  });

  try {
    const gridCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={gridCache}>
        <TableCoreGrid node={{ ...gridNode, definition: table }} />
      </QueryClientProvider>,
    );
    await screen.findByText("Order row-1");
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 60)); });
    expect(idleSpy).not.toHaveBeenCalled();
    expect(gridSkeletonCalls).toEqual([{ after: undefined, includeCount: true }]);
    gridCache.clear();
  } finally {
    window.requestIdleCallback = originalRequestIdle;
  }
});

it("AC-6: BoardView cross-lane drag invalidates only boardPrefix and statsPrefix, never tableKeys.all", async () => {
  const boardTable: Table = {
    ...makeTable(),
    fields: [
      { ...tableFixture.fields[0], id: "fld_title", name: "Title" },
      {
        ...tableFixture.fields[0],
        id: "fld_status",
        name: "Status",
        kind: "select",
        groupable: true,
        config: { options: [{ id: "opt_todo", name: "Todo", color: "gray" }, { id: "opt_done", name: "Done", color: "green" }] },
      },
    ],
    primary: "fld_title",
  };
  const boardView: View = {
    isDefault: false,
    status: "ready",
    viewETag: "v_board_1",
    queryRev: "v_board_q1",
    issues: [],
    view: {
      id: "view_board",
      name: "Kanban",
      layout: "board",
      groupByFieldID: "fld_status",
      fieldOrder: ["fld_title", "fld_status"],
      hidden: [],
      widths: {},
      sort: [],
    },
  };
  const rows: Row[] = [
    { rowID: "r1", etag: "e1", values: { fld_title: "Card One", fld_status: "opt_todo" } },
  ];

  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options) => {
    const body = (options as { body: { filter?: { field?: string; op?: string; value?: string }; fields?: string[] } }).body;
    const matched = rows.filter(r => {
      if (body.filter?.op === "isEmpty") return r.values.fld_status == null;
      if (body.filter?.op === "eq") return r.values.fld_status === body.filter.value;
      return true;
    });
    return ok({
      kind: "rows",
      tableID: boardTable.id,
      definitionETag: boardTable.definitionETag,
      fields: fieldHeaders(boardTable, body.fields ?? []),
      items: matched,
      total: matched.length,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });
  vi.spyOn(client, "PATCH").mockImplementation(async () => {
    rows[0].values.fld_status = "opt_done";
    return ok({ status: "committed", items: [{ rowID: "r1", action: "update", status: "applied" }] });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const affectedValuesKey = tableKeys.values(boardTable.id, boardView.queryRev, ["r1", "r2"], ["fld_title", "fld_status"], boardTable.definitionETag);
  const unrelatedValuesKey = tableKeys.values(boardTable.id, boardView.queryRev, ["r3", "r4"], ["fld_title", "fld_status"], boardTable.definitionETag);
  cache.setQueryData(tableKeys.table(boardTable.id), boardTable);
  cache.setQueryData(affectedValuesKey, { items: rows });
  cache.setQueryData(unrelatedValuesKey, { items: [] });
  const invalidateSpy = vi.spyOn(cache, "invalidateQueries");
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <BoardView table={boardTable} view={boardView} readOnly={false} onOpenRow={() => {}} />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  const todoLane = await screen.findByRole("region", { name: "Todo" });
  const doneLane = screen.getByRole("region", { name: "Done" });
  const card = (await within(todoLane).findByText("Card One")).closest("article")!;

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

  await waitFor(() => expect(invalidateSpy).toHaveBeenCalled());
  const calls = invalidateSpy.mock.calls.map(call => call[0]);
  const keys = calls.map(call => call?.queryKey);
  expect(keys).toContainEqual(tableKeys.boardPrefix(boardTable.id));
  expect(keys).toContainEqual(tableKeys.statsPrefix(boardTable.id));
  expect(keys).toContainEqual(tableKeys.timelinePrefix(boardTable.id));
  expect(keys).toContainEqual(tableKeys.peekRowPrefix(boardTable.id, "r1"));
  expect(calls.some(call => JSON.stringify(call?.queryKey) === JSON.stringify(tableKeys.all(boardTable.id)) && !call?.predicate)).toBe(false);
  expect(cache.getQueryState(affectedValuesKey)?.isInvalidated).toBe(true);
  expect(cache.getQueryState(unrelatedValuesKey)?.isInvalidated).toBe(false);
  expect(cache.getQueryState(tableKeys.table(boardTable.id))?.isInvalidated).toBe(false);
  cache.clear();
});

function setupTruncatedGrid(options?: { failDetails?: boolean; stillTruncatedDetails?: boolean; peerEditOnSingleExact?: Record<string, { etag: string; body: string }> }) {
  const base = makeTable();
  const table: Table = {
    ...base,
    fields: [
      base.fields[0],
      { ...base.fields[0], id: "body", name: "Body", kind: "text" },
    ],
    defaultView: {
      ...base.defaultView,
      view: { ...base.defaultView.view, fieldOrder: ["name", "body"], hidden: [] },
    },
  };
  const fullByID: Record<string, { name: string; body: string }> = {
    r1: { name: "Order 1", body: "FULL-BODY-ROW-1-UNTRUNCATED" },
    r2: { name: "Order 2", body: "FULL-BODY-ROW-2-UNTRUNCATED" },
  };
  const previewByID: Record<string, { name: string; body: string }> = {
    r1: { name: "Order 1", body: "PREVIEW-1..." },
    r2: { name: "Order 2", body: "PREVIEW-2..." },
  };
  const exactCalls: { rows: string[]; fields: string[]; includeMeta?: boolean }[] = [];
  const patchCalls: { updates?: { row: string; set?: Record<string, unknown>; unset?: string[]; expect?: Record<string, unknown> }[] }[] = [];
  const clipboardText: string[] = [];
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: vi.fn(async (text: string) => { clipboardText.push(text); }) },
  });

  vi.spyOn(client, "GET").mockImplementation(async () => ok(table));
  vi.spyOn(client, "POST").mockImplementation(async (_path: string, rawOptions) => {
    const body = (rawOptions as { body: { rows?: string[]; fields?: string[]; aggregate?: unknown[]; includeMeta?: boolean } }).body;
    if (body.aggregate) return ok({ kind: "aggregate", items: [{ total: 2 }], pagination: { has_more_before: false, has_more_after: false } });
    const fields = body.fields ?? [];
    if (body.rows) {
      exactCalls.push({ rows: body.rows, fields, includeMeta: body.includeMeta });
      if (body.rows.length === 1) {
        if (options?.failDetails) throw new TypeError("exact single-row read failed");
        const id = body.rows[0];
        const peer = options?.peerEditOnSingleExact?.[id];
        const source = peer ? { ...fullByID[id], body: peer.body } : options?.stillTruncatedDetails ? previewByID[id] : fullByID[id];
        return ok({
          kind: "exact",
          tableID: table.id,
          definitionETag: table.definitionETag,
          fields: fieldHeaders(table, fields),
          items: [{
            row: {
              rowID: id,
              etag: peer ? peer.etag : `e-${id}`,
              values: Object.fromEntries(Object.entries(source).filter(([k]) => fields.includes(k))),
              ...(options?.stillTruncatedDetails && fields.includes("body") ? { truncatedFields: ["body"] } : {}),
            },
          }],
        });
      }
      return ok({
        kind: "exact",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, fields),
        items: body.rows.map(id => ({
          row: {
            rowID: id,
            etag: `e-${id}`,
            values: Object.fromEntries(Object.entries(previewByID[id]).filter(([k]) => fields.includes(k))),
            ...(fields.includes("body") ? { truncatedFields: ["body"] } : {}),
          },
        })),
      });
    }
    return ok({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      viewID: "default",
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      fields: fieldHeaders(table, fields),
      items: [{ rowID: "r1", etag: "e-r1", values: {} }, { rowID: "r2", etag: "e-r2", values: {} }],
      total: 2,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });
  vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, rawOptions) => {
    const body = (rawOptions as { body: { updates?: { row: string; set?: Record<string, unknown>; unset?: string[]; expect?: Record<string, unknown> }[] } }).body;
    patchCalls.push(body);
    return ok({ status: "committed", items: (body.updates ?? []).map(u => ({ rowID: u.row, values: u.set ?? {} })) });
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={cache}>
      <EvidencePeekProvider>
        <TableCoreGrid node={gridNode} />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );
  return { cache, exactCalls, patchCalls, clipboardText };
}

it("AC-5 fix 1: IME composition on a truncated cell opens RowPeek with full value instead of editing or writing the truncated preview", async () => {
  const { cache, patchCalls, exactCalls } = setupTruncatedGrid();
  const bodyCell = await screen.findByRole("gridcell", { name: "Body · r1" });
  await within(bodyCell).findByText("PREVIEW-1...");

  fireEvent.click(bodyCell);
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") }) as HTMLTextAreaElement;
  fireEvent.compositionStart(proxy);
  fireEvent.compositionEnd(proxy, { data: "中文输入" });
  fireEvent.keyDown(proxy, { key: "Enter" });

  const peek = await screen.findByRole("region", { name: wt("Details") });
  await within(peek).findByRole("button", { name: "FULL-BODY-ROW-1-UNTRUNCATED" });
  expect(patchCalls).toHaveLength(0);
  expect(exactCalls.some(c => c.rows.length === 1 && c.rows[0] === "r1")).toBe(true);
  cache.clear();
});

it("AC-5 fix 2: copy, cut, paste, and fillDown on truncated cells resolve full values via single-row Exact(1) and never copy or write previews", async () => {
  const user = userEvent.setup();
  const { cache, patchCalls, exactCalls, clipboardText } = setupTruncatedGrid();
  const body1 = await screen.findByRole("gridcell", { name: "Body · r1" });
  await within(body1).findByText("PREVIEW-1...");
  const body2 = screen.getByRole("gridcell", { name: "Body · r2" });
  await within(body2).findByText("PREVIEW-2...");

  await user.click(body1);
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  fireEvent.keyDown(proxy, { key: "c", ctrlKey: true });
  await waitFor(() => expect(clipboardText).toEqual(["FULL-BODY-ROW-1-UNTRUNCATED"]));

  await user.click(body1);
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  fireEvent.keyDown(proxy, { key: "d", ctrlKey: true });
  await waitFor(() => expect(patchCalls).toHaveLength(1));
  expect(patchCalls[0].updates).toEqual([
    { row: "r2", set: { body: "FULL-BODY-ROW-1-UNTRUNCATED" }, expect: { body: "FULL-BODY-ROW-2-UNTRUNCATED" } },
  ]);

  await user.click(body2);
  fireEvent.paste(proxy, { clipboardData: { getData: () => "PASTED-FULL-TEXT" } });
  await waitFor(() => expect(patchCalls).toHaveLength(2));
  expect(patchCalls[1].updates).toEqual([
    { row: "r2", set: { body: "PASTED-FULL-TEXT" }, expect: { body: "FULL-BODY-ROW-2-UNTRUNCATED" } },
  ]);

  await user.click(body1);
  fireEvent.keyDown(proxy, { key: "x", ctrlKey: true });
  await waitFor(() => expect(patchCalls).toHaveLength(3));
  expect(clipboardText.at(-1)).toBe("FULL-BODY-ROW-1-UNTRUNCATED");
  expect(patchCalls[2].updates).toEqual([
    { row: "r1", unset: ["body"], expect: { body: "FULL-BODY-ROW-1-UNTRUNCATED" } },
  ]);

  expect(exactCalls.some(c => c.rows.length === 1 && c.rows[0] === "r1")).toBe(true);
  expect(exactCalls.some(c => c.rows.length === 1 && c.rows[0] === "r2")).toBe(true);
  cache.clear();
});

it.each([
  { label: "single-row readDetails fails", options: { failDetails: true } },
  { label: "single-row readDetails still returns truncated", options: { stillTruncatedDetails: true } },
])("AC-5 fix 2 safety refusal: blocks fillDown, paste, copy, and cut when $label", async ({ options }) => {
  const user = userEvent.setup();
  const { cache, patchCalls, clipboardText } = setupTruncatedGrid(options);
  const body1 = await screen.findByRole("gridcell", { name: "Body · r1" });
  await within(body1).findByText("PREVIEW-1...");

  await user.click(body1);
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  fireEvent.keyDown(proxy, { key: "c", ctrlKey: true });
  await screen.findByRole("alert");
  expect(clipboardText).toEqual([]);

  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  fireEvent.keyDown(proxy, { key: "d", ctrlKey: true });
  await waitFor(() => expect(screen.getByRole("alert")).toBeTruthy());
  expect(patchCalls).toHaveLength(0);

  await user.click(body1);
  fireEvent.paste(proxy, { clipboardData: { getData: () => "ATTEMPTED-OVERWRITE" } });
  await waitFor(() => expect(screen.getByRole("alert")).toBeTruthy());
  expect(patchCalls).toHaveLength(0);

  fireEvent.keyDown(proxy, { key: "x", ctrlKey: true });
  await waitFor(() => expect(screen.getByRole("alert")).toBeTruthy());
  expect(patchCalls).toHaveLength(0);
  expect(clipboardText).toEqual([]);
  cache.clear();
});

it("AC-5 ETag guard: same-ETag paste commits with full expect; changed-ETag peer edit aborts paste, cut, clear, and fillDown with 0 PATCHes and refreshes cache", async () => {
  const user = userEvent.setup();
  const sameRun = setupTruncatedGrid();
  const sameCell = await screen.findByRole("gridcell", { name: "Body · r1" });
  await within(sameCell).findByText("PREVIEW-1...");
  await user.click(sameCell);
  const sameProxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  fireEvent.paste(sameProxy, { clipboardData: { getData: () => "MY REPLACEMENT" } });
  await waitFor(() => expect(sameRun.patchCalls).toHaveLength(1));
  expect(sameRun.patchCalls[0].updates).toEqual([
    { row: "r1", set: { body: "MY REPLACEMENT" }, expect: { body: "FULL-BODY-ROW-1-UNTRUNCATED" } },
  ]);
  sameRun.cache.clear();
  cleanup();

  for (const action of ["paste", "cut", "clear", "fillDown"] as const) {
    const run = setupTruncatedGrid({
      peerEditOnSingleExact: { r1: { etag: "e-r1-v2", body: "PEER EDIT AFTER PREVIEW" } },
    });
    const invalidateSpy = vi.spyOn(run.cache, "invalidateQueries");
    const body1 = await screen.findByRole("gridcell", { name: "Body · r1" });
    await within(body1).findByText("PREVIEW-1...");
    await user.click(body1);
    const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });

    if (action === "paste") {
      fireEvent.paste(proxy, { clipboardData: { getData: () => "MY REPLACEMENT" } });
    } else if (action === "cut") {
      fireEvent.keyDown(proxy, { key: "x", ctrlKey: true });
    } else if (action === "clear") {
      fireEvent.keyDown(proxy, { key: "Delete" });
    } else {
      await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
      fireEvent.keyDown(proxy, { key: "d", ctrlKey: true });
    }

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain(wt("ChangedSinceSelection"));
    expect(run.patchCalls).toHaveLength(0);
    expect(run.clipboardText).toEqual([]);
    expect(invalidateSpy).toHaveBeenCalled();
    run.cache.clear();
    cleanup();
  }
});

it("Opus M1 & C1: grid window sends previewText:true (while readDetails omits it) and silently refreshes table definition on higher optionsRev without refetching rows", async () => {
  const rowQueries: Array<{ previewText?: boolean }> = [];
  const exactBodies: Array<{ rows?: string[]; previewText?: boolean }> = [];
  vi.spyOn(client, "POST").mockImplementation(async (_path: string, rawOptions) => {
    const body = (rawOptions as { body: { rows?: string[]; fields?: string[]; previewText?: boolean } }).body;
    if (body.rows) {
      exactBodies.push({ rows: body.rows, previewText: body.previewText });
      return ok({
        kind: "exact",
        tableID: tableFixture.id,
        definitionETag: tableFixture.definitionETag,
        fields: fieldHeaders(tableFixture, body.fields ?? []),
        items: body.rows.map(id => ({ row: { rowID: id, etag: `e-${id}`, values: { name: "Order 1" } } })),
      });
    }
    rowQueries.push({ previewText: body.previewText });
    return ok({
      kind: "rows",
      tableID: tableFixture.id,
      definitionETag: tableFixture.definitionETag,
      optionsRev: 2,
      viewID: "default",
      viewETag: "dv1",
      queryRev: "dq1",
      fields: [],
      items: [{ rowID: "r1", etag: "e-r1", values: {} }],
      total: 1,
      pagination: { has_more_before: false, has_more_after: false },
    });
  });

  const table: Table = { ...makeTable(), optionsRev: 0 };
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidateSpy = vi.spyOn(cache, "invalidateQueries");
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const fields = ["name"];
  const { unmount } = renderHook(() => useRowWindow(table, table.defaultView, fields, 0, 30), { wrapper });

  await waitFor(() => expect(rowQueries).toHaveLength(1));
  await waitFor(() => expect(exactBodies).toHaveLength(1));
  await waitFor(() => expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: tableKeys.table(table.id) }));

  expect(rowQueries[0].previewText).toBe(true);
  expect(exactBodies[0].previewText).toBe(true);
  expect(rowQueries).toHaveLength(1);
  expect(exactBodies).toHaveLength(1);

  await workspaceRows.readDetails(table, "r1", ["name"]);
  expect(exactBodies).toHaveLength(2);
  expect(exactBodies[1].previewText).toBeUndefined();

  unmount();
  cache.clear();
});
