import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { expect, it, vi } from "vitest";
import { ApiError, client } from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt, wt as workspaceText } from "@/locales/workspace";
import { fieldHeaders, tableFixture, gridNode } from "@/test/row-fixtures";
import type { Row, Table } from "@/lib/workspace-rows";
import { TableCoreGrid } from "./grid";
import {
  countLabel,
  loadedCountLabel,
  numberedRows,
  ok,
  registerGridTestHooks,
  setup,
  windowReply,
  withKinds,
  withOptions,
} from "./__fixtures__/grid-test-helpers";

registerGridTestHooks();

it.each([[501, "501"], [10_000, "10,000"]])("shows the server total of %i independently of the loaded first page", async (total, formatted) => {
  const { table } = setup([], false);
  let release!: () => void;
  const continuation = new Promise<void>(resolve => { release = resolve; });
  const rows = numberedRows(500);
  const reply = (body: { fields: string[]; rows?: string[]; offset?: number }) => {
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields) };
    if (body.rows) return ok({ ...base, kind: "exact", items: rows.filter(row => body.rows!.includes(row.rowID)).map(row => ({ row })) });
    const offset = body.offset ?? 0;
    return windowReply(table, body.fields, offset > 0 ? [] : rows, { viewID: "default", viewETag: "dv1", queryRev: "dq1", total, offset, hasMore: offset === 0, nextOffset: 500 });
  };
  const requests: unknown[] = [];
  vi.mocked(client.POST).mockImplementation(async (_path: string, options: { body: Parameters<typeof reply>[0] & { includeCount?: boolean; aggregate?: unknown[] } }) => {
    const body = options.body;
    if (body.aggregate) return ok({ kind: "aggregate", items: [{ total }], pagination: { has_more_before: false, has_more_after: false } });
    if (!body.rows) requests.push(body.includeCount);
    if (body.offset) await continuation;
    return reply(body);
  });
  await screen.findByText("Order 1");
  expect(screen.getByText(countLabel(formatted))).toBeTruthy();
  expect(requests[0]).toBe(true);
  await act(async () => { release(); });
});

it("updates the Chat preview loaded count after More without claiming just ten rows", async () => {
  const user = userEvent.setup();
  setup(numberedRows(21), false, undefined, undefined, true);
  await screen.findByText("Order 10");
  expect(screen.getByText(loadedCountLabel("10", "21"))).toBeTruthy();
  await user.click(screen.getByRole("button", { name: wt("More") }));
  await screen.findByText("Order 20");
  expect(screen.getByText(loadedCountLabel("20", "21"))).toBeTruthy();
  expect(screen.queryByText(loadedCountLabel("10", "21"))).toBeNull();
});

it.each(["first read", "later read", "403", "incompatible Exact", "oversize"].flatMap(scenario => (["en", "zh-Hans"] as const).map(locale => [scenario, locale] as const)))("withdraws data actions on %s in %s and recovers from the targeted read", async (scenario, locale) => {
  chooseLocale(locale);
  const user = userEvent.setup();
  const { cache, writes, deletions } = setup(undefined, false, undefined, undefined, false, undefined, undefined, undefined, scenario === "incompatible Exact");
  const post = vi.mocked(client.POST).getMockImplementation()! as (path: string, options: unknown) => Promise<never>;
  let fail = scenario === "first read";
  const calls: string[] = [];
  const diagnostic = scenario === "oversize" ? "Projection too large" : scenario === "403" ? "Forbidden" : scenario === "incompatible Exact" ? locale === "zh-Hans" ? "读取结果不一致，刷新后才能编辑。" : "The reads disagree. Refresh before editing." : "Rows temporarily unavailable";
  vi.mocked(client.POST).mockImplementation(async (path: string, options: { body: { rows?: string[]; fields: string[] } }) => {
    const exact = !!options.body.rows;
    const isReadPath = path.endsWith("/query") || path.endsWith("/window");
    if (isReadPath) calls.push(exact ? "exact" : "rows");
    if (fail && isReadPath && exact === (scenario === "incompatible Exact")) {
      if (exact) return ok({ kind: "exact", tableID: "orders", definitionETag: "wrong", fields: fieldHeaders(tableFixture, options.body.fields), items: [] });
      throw new ApiError(scenario === "403" ? 403 : scenario === "oversize" ? 413 : 503, diagnostic, "", scenario === "oversize" ? { code: "limit_exceeded", layer: "query", actual: 1024, limit: 512, unit: "bytes" } : undefined);
    }
    return post(path, options);
  });
  if (!fail) {
    await user.click(await screen.findByText("Dune"));
    await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
    fail = true;
    await act(() => cache.invalidateQueries({ queryKey: ["table-core", "orders"], predicate: query => scenario === "incompatible Exact" ? query.queryKey[3] === "values" : query.queryKey[4] === "skeleton" }));
  }
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain(diagnostic);
  expect(alert.textContent).toContain(locale === "zh-Hans" ? "无法载入行。" : "Couldn’t load rows.");
  if (scenario === "oversize") expect(alert.textContent).toContain("query: 1024 / 512 bytes");
  expect(screen.queryByText("Dune")).toBeNull();
  expect(screen.queryByRole("grid")).toBeNull();
  expect(screen.queryByRole("button", { name: wt("NewRow") })).toBeNull();
  expect(screen.queryByRole("button", { name: formatMessage(wt("DeleteRows"), { count: 2 }) })).toBeNull();
  const beforeRetry = calls.length;
  fail = false;
  await user.click(within(alert).getByRole("button", { name: wt("Retry") }));
  await screen.findByText("Dune");
  expect(calls[beforeRetry]).toBe(scenario === "incompatible Exact" ? "exact" : "rows");
  expect(screen.queryByRole("alert")).toBeNull();
  expect(writes).toEqual([]);
  expect(deletions).toEqual([]);
});

it.each(["transport", "stale", "stale then offline"])("recovers the requested Chat page depth after %s continuation", async scenario => {
  const user = userEvent.setup();
  const { table } = setup([], false, undefined, undefined, true);
  const cursors: (string | undefined)[] = [];
  let stale = false;
  let offline = true;
  const rows = numberedRows(21);
  vi.mocked(client.POST).mockImplementation(async (_path: string, options: { body: { fields: string[]; after?: string } }) => {
    const { after, fields } = options.body;
    cursors.push(after);
    if (after === "old" && scenario !== "transport") { stale = true; throw new ApiError(409, "Cursor expired", "", { code: "cursor_stale" }); }
    if (after && offline && scenario !== "stale") throw new TypeError("Continuation unavailable");
    return ok({ tableID: table.id, kind: "rows", definitionETag: table.definitionETag, viewID: "default", viewETag: "dv1", queryRev: "dq1", fields: fieldHeaders(table, fields), total: rows.length,
      items: rows.slice(after ? 10 : 0, after ? 20 : 10), pagination: { has_more_before: false, has_more_after: true, after_cursor: after ? "last" : stale ? "fresh" : "old" } });
  });
  await screen.findByText("Order 1");
  await user.click(screen.getByRole("button", { name: wt("More") }));
  if (scenario !== "stale") {
    const alert = await screen.findByText("Continuation unavailable", { exact: false });
    expect(screen.queryByText("Order 1")).toBeNull();
    offline = false;
    await user.click(within(alert.closest('[role="alert"]')!).getByRole("button", { name: wt("Retry") }));
  }
  await screen.findByText("Order 20");
  expect(screen.getByText("Order 1")).toBeTruthy();
  expect(cursors).toEqual(scenario === "transport" ? [undefined, "old", "old"] : scenario === "stale" ? [undefined, "old", undefined, "fresh"] : [undefined, "old", undefined, "fresh", undefined, "fresh"]);
});

it("diagnoses a broken view without running its predicate and lets the user switch back", async () => {
  const user = userEvent.setup();
  const { table, tableQueries, writes } = setup(undefined, false, undefined, definition => { definition.views[1].status = "needsRepair"; });
  const get = vi.mocked(client.GET).getMockImplementation()! as (path: string, options: unknown) => Promise<never>;
  vi.mocked(client.GET).mockImplementation(async (path: string, options: unknown) => path.endsWith("/{vid}") ? ok({ ...table.defaultView, isDefault: false, status: "needsRepair", viewETag: "v1", queryRev: "fq1", view: { ...table.defaultView.view, id: "follow", name: "Follow-up", filter: { field: "gone", op: "eq", value: "x" } }, issues: [{ lastName: "Retired status", fieldPath: "/filter", fieldID: "gone", reason: "unknown_field" }] }) : get(path, options));
  await screen.findByText("Dune");
  fireEvent.keyDown(screen.getByRole("tab", { name: "Follow-up" }), { key: "Enter" });
  expect((await screen.findByRole("alert")).textContent).toContain("Retired status");
  expect(screen.queryByText("Dune")).toBeNull();
  expect(screen.queryByRole("grid")).toBeNull();
  const tab = screen.getByRole("tab", { name: "Follow-up", selected: true });
  const panel = screen.getByRole("tabpanel", { name: "Follow-up" });
  expect(tab.getAttribute("aria-controls")).toBe(panel.id);
  expect(panel.getAttribute("aria-labelledby")).toBe(tab.id);
  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await screen.findByText("Dune");
  expect(tableQueries.every(query => query.view === "default")).toBe(true);
  expect(writes).toEqual([]);
});

it("searches with server-admitted text fields without writing the view", async () => {
  const user = userEvent.setup();
  const h = setup(undefined, false, undefined, table => {
    table.fields[0].operators = ["contains"];
  });
  expect((await screen.findByRole("tab", { name: "Orders" })).getAttribute("aria-selected")).toBe("true");
  expect(screen.queryByRole("heading", { name: "Orders" })).toBeNull();
  await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
  await user.type(screen.getByRole("textbox", { name: "Search this table" }), "Northwind");
  await waitFor(() => expect(h.tableQueries.some(query => query.filter)).toBe(true));
  const query = h.tableQueries.find(item => item.filter)!;
  expect(query.filter).toEqual({ field: "name", op: "contains", value: "Northwind" });
  expect(h.writes).toEqual([]);
  expect(h.table.defaultView.view.filter).toBeUndefined();
});

it("offers sort choices only when the server marks a field sortable", async () => {
  const user = userEvent.setup();
  setup(undefined, false, undefined, table => {
    table.fields.push({ ...table.fields[1], id: "tags", name: "Tags", kind: "multiSelect", sortable: false, config: { options: [{ id: "opt_a", name: "A", color: "default" }] } });
    table.defaultView.view.fieldOrder.push("tags");
  });
  await user.click(await screen.findByRole("button", { name: /Sort|排序/ }));
  const picker = within(screen.getByRole("dialog")).getByRole("combobox");
  expect(within(picker).queryByRole("option", { name: "Tags" })).toBeNull();
});

it("writes table settings by property ID and uses the refreshed full-text selection", async () => {
  const user = userEvent.setup();
  const { table, tableQueries } = setup(undefined, false, undefined, definition => {
    definition.fields[0].fullTextEligible = true;
    definition.fields[0].operators = ["text.search"];
    definition.fields[1].orderedIndex = true;
  });
  const settings = vi.mocked(client.PATCH as (path: string, options: { body: { name?: string; primary?: string | null; indexes?: Table["indexes"]; fullText?: string[]; requestID: string } }) => Promise<never>);
  let etagSeq = 1;
  settings.mockImplementation(async (_path, { body }) => {
    etagSeq++;
    const nextETag = `d${etagSeq}`;
    Object.assign(table, {
      ...(body.name !== undefined ? { name: body.name } : {}),
      ...(body.primary !== undefined ? { primary: body.primary } : {}),
      ...(body.indexes !== undefined ? { indexes: body.indexes } : {}),
      ...(body.fullText !== undefined ? { fullText: body.fullText } : {}),
      definitionETag: nextETag,
    });
    table.fields[0].fullTextSelected = table.fullText.includes("name");
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, status: "applied", action: "tableSettings", definitionETag: nextETag }] });
  });
  await screen.findByText("Dune");
  await user.click(screen.getByRole("button", { name: wt("TableSettings") }));
  const dialog = within(await screen.findByRole("dialog"));
  const nameInput = dialog.getByRole("textbox", { name: workspaceText("Name") });
  await user.clear(nameInput);
  await user.type(nameInput, "Shipments{Enter}");
  await waitFor(() => expect(settings).toHaveBeenCalledTimes(1));
  await user.click(dialog.getByRole("combobox", { name: workspaceText("Primary") }));
  await user.click(await screen.findByRole("option", { name: workspaceText("NoPrimary") }));
  await user.click(dialog.getByRole("tab", { name: new RegExp(workspaceText("SettingsTabSearchIndex")) }));
  await user.click(dialog.getByRole("switch", { name: `${workspaceText("FullText")} Name` }));
  const indexes = within(dialog.getByRole("group", { name: workspaceText("Indexes") }));
  await user.click(indexes.getByRole("button", { name: workspaceText("Add") }));
  await user.type(indexes.getByRole("textbox", { name: workspaceText("Name") }), "by amount");
  await user.click(indexes.getByRole("combobox", { name: workspaceText("Fields") }));
  await user.click(await screen.findByRole("option", { name: "Amount" }));
  await user.click(dialog.getByRole("button", { name: workspaceText("SettingsApplyChanges") }));
  await waitFor(() => expect(settings).toHaveBeenCalledTimes(2));
  await user.keyboard("{Escape}");
  await screen.findByRole("grid", { name: "Shipments" });
  expect(settings.mock.calls[0]).toEqual(["/api/v1/workspace/tables/{id}", expect.objectContaining({ body: {
    name: "Shipments", ifDefinitionETag: "d1", requestID: expect.any(String),
  } })]);
  expect(settings.mock.calls[1]).toEqual(["/api/v1/workspace/tables/{id}", expect.objectContaining({ body: {
    primary: null, fullText: ["name"], indexes: [{ name: "by amount", fields: ["amount"] }], ifDefinitionETag: "d2", requestID: expect.any(String),
  } })]);
  await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
  await user.type(screen.getByRole("textbox", { name: wt("SearchTable") }), "Dune");
  await waitFor(() => expect(tableQueries.at(-1)?.filter).toEqual({ field: "name", op: "text.search", value: "Dune" }));
});

it("resizes a column with one view write on pointer release and stops following the pointer after release", async () => {
  const { table, writes } = setup(undefined, false, undefined, current => { current.defaultView.view.widths = { amount: 150 }; });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    const width = this.tagName === "TH" && this.dataset.field === "amount" ? 150.328125 : 800;
    return { width, height: 34, top: 0, left: 0, right: width, bottom: 34, x: 0, y: 0, toJSON: () => ({}) };
  });
  const grid = await screen.findByRole("grid");
  const handle = within(grid.querySelector<HTMLElement>('th[data-field="amount"]')!).getByRole("separator", { name: wt("ResizeColumn") });
  fireEvent.pointerDown(handle, { clientX: 0, button: 0, buttons: 1, pointerId: 1 });
  fireEvent.pointerMove(window, { clientX: 70, buttons: 1, pointerId: 1 });
  expect(screen.getByTestId("column-resize-guide")).toBeTruthy();
  expect(writes).toHaveLength(0);
  fireEvent.pointerUp(window, { clientX: 70, pointerId: 1 });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  expect(writes[0].widths).toEqual({ amount: 220 });
  expect(table.defaultView.view.widths.amount).toBe(220);
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("220px");

  fireEvent.pointerMove(window, { clientX: 200, buttons: 0, pointerId: 1 });
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("220px");
  expect(writes).toHaveLength(1);
});

it("does not resize on single click or sub-3px jitter and ends cleanly on pointercancel/blur", async () => {
  const { writes } = setup(undefined, false, undefined, current => { current.defaultView.view.widths = { amount: 150 }; });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    const width = this.tagName === "TH" && this.dataset.field === "amount" ? 150 : 800;
    return { width, height: 34, top: 0, left: 0, right: width, bottom: 34, x: 0, y: 0, toJSON: () => ({}) };
  });
  const grid = await screen.findByRole("grid");
  const handle = within(grid.querySelector<HTMLElement>('th[data-field="amount"]')!).getByRole("separator", { name: wt("ResizeColumn") });

  fireEvent.pointerDown(handle, { clientX: 100, button: 2, buttons: 2, pointerId: 1 });
  fireEvent.pointerMove(window, { clientX: 200, buttons: 2, pointerId: 1 });
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("150px");

  fireEvent.pointerDown(handle, { clientX: 100, button: 0, buttons: 1, pointerId: 2 });
  fireEvent.pointerMove(window, { clientX: 102, buttons: 1, pointerId: 2 });
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  fireEvent.pointerUp(window, { clientX: 102, pointerId: 2 });
  fireEvent.pointerMove(window, { clientX: 260, buttons: 0, pointerId: 2 });
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("150px");
  expect(writes).toHaveLength(0);

  fireEvent.pointerDown(handle, { clientX: 100, button: 0, buttons: 1, pointerId: 3 });
  fireEvent.pointerMove(window, { clientX: 140, buttons: 1, pointerId: 3 });
  expect(screen.getByTestId("column-resize-guide")).toBeTruthy();
  fireEvent.pointerCancel(window, { pointerId: 3 });
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].widths).toEqual({ amount: 190 });
  fireEvent.pointerMove(window, { clientX: 300, buttons: 1, pointerId: 3 });
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("190px");

  fireEvent.pointerDown(handle, { clientX: 100, button: 0, buttons: 1, pointerId: 4 });
  fireEvent.pointerMove(window, { clientX: 130, buttons: 1, pointerId: 4 });
  expect(screen.getByTestId("column-resize-guide")).toBeTruthy();
  fireEvent.blur(window);
  expect(screen.queryByTestId("column-resize-guide")).toBeNull();
  await waitFor(() => expect(writes).toHaveLength(2));
  fireEvent.pointerMove(window, { clientX: 320, buttons: 1, pointerId: 4 });
  expect(writes).toHaveLength(2);
});

it("opens the core filter editor with the property-menu field selected", async () => {
  const user = userEvent.setup();
  const { writes } = setup(undefined, false, undefined, table => { table.fields[0].operators = ["contains"]; });
  const header = await screen.findByRole("columnheader", { name: /^Name/ });
  await user.click(within(header).getByRole("button", { name: new RegExp(wt("FieldSettings")) }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Filter") }));
  expect((await screen.findByRole("button", { name: wt("Field") })).textContent).toBe("Name");
  expect(writes).toHaveLength(0);
});

it.each(["trigger", "right-click", "Shift+F10"])("opens the same unified view settings popover from the active tab with %s and renames on double-click without opening popover on plain click", async entry => {
  const user = userEvent.setup();
  setup();
  const tab = await screen.findByRole("tab", { name: "Orders" });
  if (entry === "trigger") {
    await user.click(tab);
    expect(screen.queryByRole("dialog", { name: wt("ViewSettings") })).toBeNull();
    await user.click(screen.getByRole("button", { name: wt("ViewSettings") }));
  } else if (entry === "right-click") fireEvent.contextMenu(tab);
  else { tab.focus(); await user.keyboard("{Shift>}{F10}{/Shift}"); }
  const popover = within(await screen.findByRole("dialog", { name: wt("ViewSettings") }));
  expect((popover.getByRole("textbox", { name: wt("ViewName") }) as HTMLInputElement).value).toBe("Orders");
  expect(popover.getByRole("group", { name: wt("ViewLayout") })).toBeTruthy();
  expect(popover.getByRole("group", { name: wt("OpenRecordWholeTable") })).toBeTruthy();
  await user.keyboard("{Escape}");
  await user.dblClick(tab);
  expect((screen.getByRole("tab", { name: wt("RenameView") }) as HTMLInputElement).value).toBe("Orders");
});

it("removes a visible list operand without losing the surviving ID of a hidden filter property", async () => {
  const user = userEvent.setup();
  const { writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_enterprise" } }], false, undefined, table => {
    withOptions(table);
    table.fields[1].operators = ["in"];
    table.defaultView.view.hidden = ["status"];
    table.defaultView.view.filter = { op: "in", field: "status", values: ["opt_pilot", "opt_enterprise"] };
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  expect(screen.queryByRole("columnheader", { name: /Status/ })).toBeNull();
  await user.click(screen.getByRole("button", { name: wt("Filter") }));
  const editor = within(await screen.findByRole("dialog", { name: wt("Filter") }));
  expect(editor.getByRole("button", { name: `${wt("Value")} 1` }).textContent).toContain("Pilot");
  expect(editor.getByRole("button", { name: `${wt("Value")} 2` }).textContent).toContain("Enterprise");
  const removeButtons = editor.getAllByRole("button", { name: wt("Remove") });
  await user.click(removeButtons[0]);
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]).toEqual({ requestID: expect.any(String), ifViewETag: "dv1", filter: { op: "in", field: "status", values: ["opt_enterprise"] } });
  expect(editor.getByRole("button", { name: `${wt("Value")} 1` }).textContent).toContain("Enterprise");
});

it("shows aria-sort on sorted column headers but does not offer F2 header rename", async () => {
  const { writes } = setup(undefined, false, undefined, table => { table.defaultView.view.sort = [{ field: "amount", desc: true }]; });
  const header = await screen.findByRole("columnheader", { name: /Amount/ });
  expect(header.getAttribute("aria-sort")).toBe("descending");
  expect(header.getAttribute("aria-description")).toBe(`${wt("SortPriority")} 1`);
  expect(screen.getByRole("columnheader", { name: /Name/ }).getAttribute("aria-sort")).toBeNull();
  fireEvent.keyDown(within(header).getByRole("button"), { key: "F2" });
  expect(within(header).queryByRole("textbox")).toBeNull();
  expect(writes).toEqual([]);
});

it("fits a column to its widest loaded cell on double-click", async () => {
  const { writes } = setup();
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ measureText: (value: string) => ({ width: value.length * 10.03 }) } as CanvasRenderingContext2D);
  const grid = await screen.findByRole("grid");
  const handle = within(grid.querySelector<HTMLElement>('th[data-field="name"]')!).getByRole("separator", { name: wt("ResizeColumn") });
  fireEvent.doubleClick(handle);
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].widths).toEqual({ name: 89 });
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("89px");
});

it("reorders columns without moving rows", async () => {
  const { table, rows, writes } = setup();
  const grid = await screen.findByRole("grid");
  const drag = within(grid).getByRole("button", { name: `Score · ${wt("FieldSettings")}` });
  const target = grid.querySelector<HTMLElement>('th[data-field="amount"]')!;
  fireEvent.dragStart(drag, { dataTransfer: { setData: vi.fn(), effectAllowed: "" } });
  fireEvent.dragOver(target, { clientX: 0 });
  fireEvent.drop(target);
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].fieldOrder).toEqual(["name", "score", "amount"]);
  expect(rows.map(row => row.rowID)).toEqual(["r1", "r2", "r3"]);
  expect(table.defaultView.view.fieldOrder).toEqual(["name", "score", "amount"]);
});

it("reformats currency and date cells live when switching interface language without reloading", async () => {
  const initial: Row[] = [{
    rowID: "r1",
    etag: "e1",
    values: { name: "Acme", revenue: 10931.25, signed: "2026-03-15", scheduled: "2026-01-01T00:15:00Z" },
  }];
  setup(initial, false, undefined, current => {
    current.fields = [
      { ...current.fields[0], id: "name", name: "Name", kind: "text" },
      { ...current.fields[1], id: "revenue", name: "Revenue", kind: "number", config: { format: "currency", currency: "CNY", decimals: 2 } },
      { ...current.fields[1], id: "signed", name: "Signed", kind: "date", config: {} },
      { ...current.fields[1], id: "scheduled", name: "Scheduled", kind: "date", config: { withTime: true } },
    ];
    current.defaultView.view.fieldOrder = ["name", "revenue", "signed", "scheduled"];
  });
  const revenueCell = await screen.findByRole("gridcell", { name: "Revenue · r1" });
  const signedCell = screen.getByRole("gridcell", { name: "Signed · r1" });
  const scheduledCell = screen.getByRole("gridcell", { name: "Scheduled · r1" });
  const expectedEnMoney = new Intl.NumberFormat("en-US", { style: "currency", currency: "CNY", minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(10931.25);
  const expectedZhMoney = new Intl.NumberFormat("zh-CN", { style: "currency", currency: "CNY", minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(10931.25);
  expect(revenueCell.textContent).toContain(expectedEnMoney);
  expect(signedCell.textContent).toContain("15 Mar 2026");
  expect(scheduledCell.textContent).toContain("1 Jan 2026 00:15");
  act(() => { chooseLocale("zh-Hans"); });
  await waitFor(() => expect(revenueCell.textContent).toContain(expectedZhMoney));
  expect(signedCell.textContent).toContain("2026年3月15日");
  expect(scheduledCell.textContent).toContain("2026年1月1日 00:15");
  act(() => { chooseLocale("en"); });
  await waitFor(() => expect(revenueCell.textContent).toContain(expectedEnMoney));
  expect(signedCell.textContent).toContain("15 Mar 2026");
  expect(scheduledCell.textContent).toContain("1 Jan 2026 00:15");
});

it("renders singular 1 row count, preserves duplicate relation chip name width, unifies peek icons and full multiSelect chips, and hides raw field IDs", async () => {
  const user = userEvent.setup();
  const duplicateRows: Row[] = [{
    rowID: "r1",
    etag: "e1",
    values: {
      name: "Deal",
      due: "2026-03-15",
      contacts: ["row_lin001", "row_lin002"],
      tags: ["opt_a", "opt_b", "opt_c"],
    },
  }];
  setup(duplicateRows, false, undefined, current => {
    current.fields = [
      current.fields[0],
      { ...current.fields[1], id: "due", name: "Due", kind: "date", config: {} },
      { ...current.fields[1], id: "contacts", name: "Contacts", kind: "relation", config: { table: "people", multiple: true } },
      { ...current.fields[1], id: "tags", name: "Tags", kind: "multiSelect", config: { options: [
        { id: "opt_a", name: "Alpha", color: "blue" },
        { id: "opt_b", name: "Beta", color: "green" },
        { id: "opt_c", name: "Gamma", color: "red" },
      ] }, optionsPage: { offset: 0, total: 3, complete: true } },
    ];
    current.defaultView.view.fieldOrder = ["name", "due", "contacts", "tags"];
  }, false, undefined, undefined, {
    rows: {
      row_lin001: { tableID: "people", title: "林晓" },
      row_lin002: { tableID: "people", title: "林晓" },
    },
  });

  await screen.findByText("Deal");
  expect(screen.getByText(wt("RecordCountOne"))).toBeTruthy();

  const contactsCell = screen.getByRole("gridcell", { name: "Contacts · r1" });
  const nameSpans = within(contactsCell).getAllByText("林晓");
  expect(nameSpans).toHaveLength(2);
  expect(nameSpans[0].className).toContain("min-w-");
  const detailSpan = within(contactsCell).getByText("lin001");
  expect(detailSpan.className).not.toContain("shrink-0");

  const tagsCell = screen.getByRole("gridcell", { name: "Tags · r1" });
  expect(within(tagsCell).getByText("+1")).toBeTruthy();

  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = await screen.findByRole("region", { name: wt("Details") });
  expect(peek.className).toContain("sm:absolute");
  expect(peek.className).toContain("w-[min(var(--peek-width),100vw)]");
  expect(peek.className).toContain("@max-[1000px]/row-peek:shadow-peek");
  expect(within(peek).getByText("Alpha")).toBeTruthy();
  expect(within(peek).getByText("Beta")).toBeTruthy();
  expect(within(peek).getByText("Gamma")).toBeTruthy();
  expect(within(peek).queryByText("+1")).toBeNull();
  const dueHeaderIcon = screen.getByRole("columnheader", { name: /^Due/ }).querySelector("svg")?.getAttribute("class");
  expect(within(peek).getByTitle("Due").querySelector("svg")).toBeNull();
  expect(dueHeaderIcon?.includes("lucide-calendar")).toBe(true);
});

it("omits raw field IDs from the table field-hit location banner", async () => {
  const fieldID = "field_00000000000000000000000009";
  const table = structuredClone(tableFixture);
  table.fields = [table.fields[0], { ...table.fields[1], id: fieldID, name: "Budget", kind: "number", description: "Annual budget" }];
  table.defaultView.view.fieldOrder = ["name", fieldID];
  table.defaultView.view.hidden = [];
  vi.spyOn(client, "GET").mockResolvedValue(ok(table));
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { rows?: string[]; fields: string[] } }).body;
    if (body.rows) return ok({ tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields), kind: "exact", items: [] });
    return windowReply(table, body.fields, [], { viewID: "default", viewETag: "dv1", queryRev: "dq1", total: 0 });
  });
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={cache}><TableCoreGrid node={gridNode} fieldPath={fieldID} /></QueryClientProvider>);
  const banner = await screen.findByText("Budget", { selector: "strong" });
  const location = banner.closest('[aria-current="location"]')!;
  expect(location.textContent).toContain("Budget");
  expect(location.textContent).toContain("Number");
  expect(location.textContent).not.toContain(fieldID);
});

it("does not schedule background skeleton pagination through requestIdleCallback on mount", async () => {
  const originalRequestIdle = window.requestIdleCallback;
  const idleSpy = vi.fn(() => 1);
  window.requestIdleCallback = idleSpy as unknown as typeof window.requestIdleCallback;
  try {
    const initial = numberedRows(502);
    const { tableQueries } = setup(initial);
    await screen.findByText("Order 1");
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 40)); });
    expect(tableQueries).toHaveLength(1);
    expect(idleSpy).not.toHaveBeenCalled();
  } finally {
    window.requestIdleCallback = originalRequestIdle;
  }
});

it.each([
  { row: "order-500", expectedPages: 2, expectedNext: "order-501" },
  { row: "order-10", expectedPages: 1, expectedNext: "order-11" },
])("pages full-page initialRow $row at boundary without over-fetching", async ({ row, expectedPages, expectedNext }) => {
  const user = userEvent.setup();
  const openRow = vi.fn();
  const initial = numberedRows(1200);
  const { tableQueries } = setup(initial, false, openRow, undefined, false, row);
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  const next = peek.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") });
  const prev = peek.getByRole<HTMLButtonElement>("button", { name: wt("PreviousRow") });
  await waitFor(() => expect(next.disabled).toBe(false));
  expect(prev.disabled).toBe(false);
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 40)); });
  expect(tableQueries).toHaveLength(expectedPages);
  await user.click(next);
  expect(openRow).toHaveBeenCalledWith(expectedNext);
});

it("does not eagerly crawl pages for full-page initialRow beyond page 1 and loads neighbors on demand", async () => {
  const user = userEvent.setup();
  const openRow = vi.fn();
  const initial = numberedRows(1200);
  const { tableQueries } = setup(initial, false, openRow, undefined, false, "order-505");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek.findByRole("button", { name: "Order 505" });
  const next = peek.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") });
  const prev = peek.getByRole<HTMLButtonElement>("button", { name: wt("PreviousRow") });
  await waitFor(() => expect(next.disabled).toBe(false));
  expect(prev.disabled).toBe(false);
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 40)); });
  expect(tableQueries).toHaveLength(1);
  await user.click(next);
  await waitFor(() => expect(openRow).toHaveBeenCalledWith("order-506"));
  expect(tableQueries).toHaveLength(2);
});

it("keeps normal grid mode at page 1 without eager crawl and navigates full-page initialRow across three pages", async () => {
  const user = userEvent.setup();
  const initial = numberedRows(1200);
  const first = setup(initial);
  await screen.findByText("Order 1");
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 40)); });
  expect(first.tableQueries).toHaveLength(1);
  cleanup();

  const openRow = vi.fn();
  const page3 = setup(initial, false, openRow, undefined, false, "order-1100");
  const peek3 = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek3.findByRole("button", { name: "Order 1100" });
  await waitFor(() => expect(peek3.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") }).disabled).toBe(false));
  expect(page3.tableQueries).toHaveLength(1);
  await user.keyboard("{Meta>}{ArrowDown}{/Meta}");
  await waitFor(() => expect(openRow).toHaveBeenCalledWith("order-1101"));
  expect(page3.tableQueries).toHaveLength(3);
  cleanup();

  const openBoundary = vi.fn();
  const page2End = setup(initial, false, openBoundary, undefined, false, "order-1000");
  const peek2End = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek2End.findByRole("button", { name: "Order 1000" });
  await waitFor(() => expect(peek2End.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") }).disabled).toBe(false));
  await user.click(peek2End.getByRole("button", { name: wt("NextRow") }));
  await waitFor(() => expect(openBoundary).toHaveBeenCalledWith("order-1001"));
  expect(page2End.tableQueries).toHaveLength(3);
  cleanup();

  const openMissing = vi.fn();
  const missingInitial = [...numberedRows(1200), { rowID: "order-hidden", etag: "eh", values: { name: "Hidden row" } }];
  const missing = setup(missingInitial, false, openMissing, table => {
    table.defaultView.view.filter = { field: "name", op: "contains", value: "Order" };
  }, false, "order-hidden");
  const peekMissing = within(await screen.findByRole("region", { name: wt("Details") }));
  await peekMissing.findByRole("button", { name: "Hidden row" });
  const nextMissing = peekMissing.getByRole<HTMLButtonElement>("button", { name: wt("NextRow") });
  await waitFor(() => expect(nextMissing.disabled).toBe(false));
  await user.click(nextMissing);
  await waitFor(() => expect(missing.tableQueries).toHaveLength(3));
  await waitFor(() => expect(nextMissing.disabled).toBe(true));
  expect(openMissing).not.toHaveBeenCalled();
});

it("uses 180px default width for date fields with time, 130px for date-only fields, and injects 40px gutter width", async () => {
  setup([{ rowID: "r1", etag: "e1", values: { name: "Schedule", due: "2026-12-01", meeting: "2026-12-01T14:30:00Z" } }], false, undefined, table => {
    withKinds(table);
    table.fields = [
      table.fields[0],
      table.fields.find(field => field.id === "due")!,
      table.fields.find(field => field.id === "meeting")!,
    ];
    table.defaultView.view.fieldOrder = ["name", "due", "meeting"];
    table.defaultView.view.widths = {};
  });
  const grid = await screen.findByRole("grid");
  expect(grid.querySelector("thead tr")?.getAttribute("style")).toContain("var(--table-gutter-width) 260px 130px 180px");
  expect(grid.style.getPropertyValue("--table-gutter-width")).toBe("40px");
});

it("applies overscroll-none to the grid scroller and immediately toggles frozen shadow without 60ms lag on clamped scroll", async () => {
  setup();
  const grid = await screen.findByRole("grid");
  const scroller = grid.parentElement!;
  expect(scroller.className).toContain("overscroll-none");

  Object.defineProperty(scroller, "scrollWidth", { value: 1200, configurable: true });
  Object.defineProperty(scroller, "clientWidth", { value: 500, configurable: true });
  Object.defineProperty(scroller, "scrollHeight", { value: 900, configurable: true });
  Object.defineProperty(scroller, "clientHeight", { value: 400, configurable: true });

  const frozenHeader = grid.querySelector<HTMLElement>('th[data-field="name"]')!;
  expect(frozenHeader.className).not.toContain("shadow-[");

  scroller.scrollLeft = -30;
  fireEvent.scroll(scroller);
  expect(frozenHeader.className).not.toContain("shadow-[");

  scroller.scrollLeft = 48;
  fireEvent.scroll(scroller);
  expect(frozenHeader.className).toContain("shadow-[");

  scroller.scrollLeft = 0;
  fireEvent.scroll(scroller);
  expect(frozenHeader.className).not.toContain("shadow-[");
});

it("excludes hidden fullTextSelected columns and sends only visible text.search clauses when visible full-text fields exist", async () => {
  const user = userEvent.setup();
  const h = setup(undefined, false, undefined, table => {
    table.fields[0].operators = ["text.search", "contains"];
    table.fields[0].fullTextEligible = true;
    table.fields[0].fullTextSelected = true;
    table.fields[1].operators = ["eq"];
    table.fields.push({
      ...table.fields[0],
      id: "summary",
      name: "Summary",
      fullTextEligible: false,
      fullTextSelected: false,
      operators: ["contains"],
    });
    table.fields.push({
      ...table.fields[0],
      id: "hidden_notes",
      name: "Hidden Notes",
      fullTextEligible: true,
      fullTextSelected: true,
      operators: ["text.search"],
    });
    table.fullText = ["name", "hidden_notes"];
    table.defaultView.view.fieldOrder = ["name", "amount", "summary", "hidden_notes", "score"];
    table.defaultView.view.hidden = ["hidden_notes", "score"];
  });

  await screen.findByText("Dune");
  await user.click(screen.getByRole("button", { name: wt("SearchTable") }));
  const input = screen.getByRole("textbox", { name: wt("SearchTable") });
  await user.type(input, "12");
  await waitFor(() => expect(h.tableQueries.some(query => query.filter)).toBe(true));
  expect(h.tableQueries.at(-1)?.filter).toEqual({
    field: "name",
    op: "text.search",
    value: "12",
  });
});

it("mounts RecordPageDesigner directly inside the table section container without fixed positioning", async () => {
  const user = userEvent.setup();
  setup();
  await screen.findByText("Dune");

  const section = screen.getByRole("region", { name: "Orders" });
  const titleCell = screen.getByRole("gridcell", { name: "Name · r1" });
  await user.click(titleCell);
  await user.keyboard(" ");

  const peek = await screen.findByRole("region", { name: wt("Details") });
  await user.click(within(peek).getByRole("button", { name: wt("CustomizeRecordPage") }));

  const designer = await screen.findByRole("dialog", { name: wt("CustomizeRecordPageTitle") });
  expect(designer.parentElement).toBe(section);
  expect(peek.contains(designer)).toBe(false);
  const designerClasses = designer.className.split(/\s+/);
  expect(designerClasses).toContain("absolute");
  expect(designerClasses).toContain("inset-0");
  expect(designerClasses).not.toContain("fixed");
});
