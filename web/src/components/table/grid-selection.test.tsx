import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt, wt as workspaceText } from "@/locales/workspace";
import { fieldHeaders, tableFixture, gridNode } from "@/test/row-fixtures";
import type { Row } from "@/lib/workspace-rows";
import { TableCoreGrid } from "./grid";
import {
  mockPost,
  numberedRows,
  ok,
  registerGridTestHooks,
  setup,
  windowReply,
  withOptions,
} from "./__fixtures__/grid-test-helpers";

registerGridTestHooks();

it("offers gutter full-row selection without row checkboxes and insert-below in the row menu", async () => {
  const user = userEvent.setup();
  const { rows, releaseInsert, insertStarted } = setup(undefined, true);
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  const firstRow = title.closest("tr")!;
  expect(screen.queryByRole("checkbox")).toBeNull();
  const gutter = firstRow.querySelector<HTMLElement>("[data-row-gutter]")!;
  fireEvent.pointerDown(gutter, { button: 0, buttons: 1, clientY: 44 });
  fireEvent.pointerUp(window, { button: 0, clientY: 44 });
  expect(gutter.getAttribute("data-row-selected")).toBe("true");
  expect(screen.getByText(/3 records · 1 selected/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Delete…" })).toBeNull();
  await user.click(within(firstRow).getByRole("button", { name: "Row actions r1" }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Below") }));
  await waitFor(() => expect(insertStarted()).toBe(true));
  expect(screen.getByRole("textbox", { name: "Name" })).toBeTruthy();
  await user.keyboard("Inserted");
  await user.keyboard("{Enter}");
  releaseInsert();
  await waitFor(() => expect(rows).toHaveLength(4));
  expect(rows[1].values.name).toBe("Inserted");
});

it("selects contiguous full rows via gutter Shift+click and pointer drag, then batch copies and deletes from the row menu", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup(numberedRows(5));
  await screen.findByText("Order 1");
  const gutters = () => Array.from(document.querySelectorAll<HTMLElement>("[data-row-gutter]"));
  expect(screen.queryByRole("checkbox")).toBeNull();

  fireEvent.pointerDown(gutters()[0], { button: 0, buttons: 1, clientY: 44 });
  fireEvent.pointerUp(window, { button: 0, clientY: 44 });
  fireEvent.pointerDown(gutters()[2], { button: 0, buttons: 1, shiftKey: true, clientY: 112 });
  fireEvent.pointerUp(window, { button: 0, clientY: 112 });
  expect(gutters().slice(0, 3).every(el => el.getAttribute("data-row-selected") === "true")).toBe(true);
  expect(gutters()[3].getAttribute("data-row-selected")).toBe("false");
  expect(screen.getByText(/5 records · 3 selected/)).toBeTruthy();

  fireEvent.pointerDown(gutters()[1], { button: 0, buttons: 1, clientY: 78 });
  fireEvent.pointerMove(window, { buttons: 1, clientY: 146 });
  fireEvent.pointerUp(window, { button: 0, clientY: 146 });
  expect(gutters()[0].getAttribute("data-row-selected")).toBe("false");
  expect(gutters().slice(1, 4).every(el => el.getAttribute("data-row-selected") === "true")).toBe(true);
  expect(gutters()[4].getAttribute("data-row-selected")).toBe("false");

  const row2 = (await screen.findByRole("gridcell", { name: "Name · order-2" })).closest("tr")!;
  await user.click(within(row2).getByRole("button", { name: "Row actions order-2" }));
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("CopyRows"), { count: 3 }) }));
  expect(await navigator.clipboard.readText()).toBe("Order 2\t\t\nOrder 3\t\t\nOrder 4\t\t");

  await user.click(within(row2).getByRole("button", { name: "Row actions order-2" }));
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 3 }) }));
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByText("Delete 3 rows?", { exact: true })).toBeTruthy();
  expect(dialog.getAllByRole("listitem").map(item => item.textContent)).toEqual(["Order 2 · order-2", "Order 3 · order-3", "Order 4 · order-4"]);
  await user.click(dialog.getByRole("button", { name: "Delete" }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["order-1", "order-5"]));
  expect(deletions).toEqual([[{ row: "order-2", etag: "e2" }, { row: "order-3", etag: "e3" }, { row: "order-4", etag: "e4" }]]);
});

it("clears a keyboard-selected rectangle in one guarded write", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{ArrowRight}{ArrowDown}{/Shift}{Delete}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toMatchObject([
    { row: "r1", unset: ["name", "amount"], expect: { name: "Dune", amount: 15 } },
    { row: "r2", unset: ["name", "amount"], expect: { name: "", amount: 3 } },
  ]);
  expect(rows[0].values).toEqual({ score: 0.5 });
});

it.each(["dots", "right-click", "keyboard"])("deletes the same range once from the %s row menu", async method => {
  const user = userEvent.setup();
  const { rows, deletions } = setup();
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  if (method === "dots") await user.click(screen.getByRole("button", { name: `${wt("RowMenu")} r2` }));
  if (method === "right-click") fireEvent.contextMenu(screen.getByRole("gridcell", { name: "Name · r2" }));
  if (method === "keyboard") await user.keyboard("{Shift>}{F10}{/Shift}");
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 2 }) }));
  expect(screen.getAllByRole("dialog")).toHaveLength(1);
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r3"]));
  expect(deletions).toEqual([[{ row: "r1", etag: "e1" }, { row: "r2", etag: "e2" }]]);
});

it("opens the keyboard row menu and explains the 100-row limit with the range end unmounted", async () => {
  const user = userEvent.setup();
  const { deletions } = setup(Array.from({ length: 101 }, (_, index) => ({ rowID: `r${index}`, etag: "e1", values: { name: `Order ${index}` } })));
  await screen.findByText("Order 0");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  for (let step = 0; step < 30 && document.activeElement !== proxy; step++) await user.tab();
  expect(document.activeElement).toBe(proxy);
  await user.keyboard("{ArrowDown}{Meta>}a{/Meta}");
  expect(screen.queryByRole("gridcell", { name: "Name · r100" })).toBeNull();
  await user.keyboard("{Shift>}{F10}{/Shift}");
  const menu = await screen.findByRole("menu");
  expect(within(menu).getByText(`101 ${wt("SelectionLimit")}`)).toBeTruthy();
  expect(within(menu).getByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 101 }) }).getAttribute("aria-disabled")).toBe("true");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(deletions).toEqual([]);
});

it.each(["fill", "paste", "delete"])("requires reselection before %s when a peer row enters a range", async action => {
  const user = userEvent.setup();
  const { rows, cache, writes, deletions } = setup();
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  rows.splice(1, 0, { rowID: "peer", etag: "peer1", values: { name: "Peer value" } });
  await act(() => cache.invalidateQueries({ queryKey: ["table-core"] }));
  await screen.findByText("Peer value");
  if (action === "fill") await user.keyboard("{Control>}d{/Control}");
  if (action === "paste") fireEvent.paste(document.activeElement!, { clipboardData: { getData: () => "Pasted" } });
  if (action === "delete" && screen.queryByRole("button", { name: formatMessage(wt("DeleteRows"), { count: 3 }) })) {
    await user.click(screen.getByRole("button", { name: formatMessage(wt("DeleteRows"), { count: 3 }) }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  }
  expect(writes).toEqual([]);
  expect(deletions).toEqual([]);
  expect((await screen.findByRole("alert")).textContent).toContain(wt("ChooseAgain"));
});

it("sends CAS for the equal cell as well as the changed cell in a two-cell paste", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  await user.click(await screen.findByText("Dune"));
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: { body?: unknown }) => ReturnType<typeof client.PATCH>;
  rows[0].values.name = "Peer edit";
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: { body?: unknown }) => {
    const body = JSON.parse(JSON.stringify(options.body)) as typeof writes[number];
    if (body.updates?.[0].expect?.name === "Dune") {
      writes.push(body);
      return ok({ status: "failed", items: [], error: { code: "cell_conflict", current: { name: "Peer edit" } } });
    }
    return patch(path, options);
  });
  fireEvent.paste(document.activeElement!, { clipboardData: { getData: () => "Dune\t16" } });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toEqual([{ row: "r1", expect: { name: "Dune", amount: 15 }, set: { amount: 16 } }]);
  expect(rows[0].values).toMatchObject({ name: "Peer edit", amount: 15 });
});

it.each(["layout", "definition"])("lists destructive paste losses and invalidates the confirmation when %s changes", async change => {
  const user = userEvent.setup();
  const { cache, table, writes, rows } = setup();
  await user.click(await screen.findByText("Dune"));
  fireEvent.paste(document.activeElement!, { clipboardData: { getData: () => '""' } });
  const dialog = await screen.findByRole("dialog", { name: wt("PasteLosses") });
  expect(dialog.textContent).toContain('Dune · r1 · Name: "Dune" → ""');
  if (change === "layout") {
    table.defaultView.view.hidden = ["amount"];
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
  } else table.definitionETag = "d2";
  await act(() => cache.invalidateQueries({ queryKey: ["table-core"] }));
  await waitFor(() => expect(screen.getByRole("button", { name: wt("Paste") })).toHaveProperty("disabled", true));
  expect(screen.getByRole("dialog", { name: wt("PasteLosses") }).textContent).toContain(wt("ChooseAgain"));
  expect(writes).toEqual([]);
  expect(rows[0].values.name).toBe("Dune");
});

it("cancels or confirms text, numeric and explicit-null paste losses as one rectangle", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup(undefined, false, undefined, table => {
    Object.assign(table.fields[2], { name: "Stage", kind: "select", config: { options: [] } });
  });
  rows[0].values.score = null;
  rows[1].values = { name: "" };
  const name = await screen.findByText("Dune");
  await user.click(name);
  const paste = () => fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "\t\t\n\t\t" } });
  paste();
  const dialog = await screen.findByRole("dialog", { name: wt("PasteLosses") });
  expect(within(dialog).getAllByRole("listitem").map(item => item.textContent)).toEqual([
    'Dune · r1 · Name: "Dune" → ""', `Dune · r1 · Amount: 15 → ${workspaceText("NotSet")}`, `Dune · r1 · Stage: null → ${workspaceText("NotSet")}`,
  ]);
  await user.click(within(dialog).getByRole("button", { name: wt("Cancel") }));
  expect(rows[0].values.score).toBeNull();
  expect(writes).toEqual([]);
  paste();
  await user.click(within(await screen.findByRole("dialog", { name: wt("PasteLosses") })).getByRole("button", { name: wt("Paste") }));
  expect(writes).toHaveLength(1);
  expect(writes[0].updates).toEqual([
    { row: "r1", set: { name: "" }, unset: ["amount", "score"], expect: { name: "Dune", amount: 15, score: null } },
    { row: "r2", set: { name: "" }, expect: { name: "" }, expectMissing: ["amount", "score"] },
  ]);
  expect(rows[0].values).toEqual({ name: "" });
});

it("deletes selected rows together in one guarded request via gutter selection", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup();
  await screen.findByRole("gridcell", { name: "Name · r1" });
  const gutters = Array.from(document.querySelectorAll<HTMLElement>("[data-row-gutter]"));
  fireEvent.pointerDown(gutters[0], { button: 0, buttons: 1, clientY: 44 });
  fireEvent.pointerUp(window, { button: 0, clientY: 44 });
  fireEvent.pointerDown(gutters[1], { button: 0, buttons: 1, shiftKey: true, clientY: 78 });
  fireEvent.pointerUp(window, { button: 0, clientY: 78 });
  await user.click(screen.getByRole("button", { name: "Row actions r1" }));
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 2 }) }));
  await user.click(screen.getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r3"]));
  expect(deletions).toEqual([[{ row: "r1", etag: "e1" }, { row: "r2", etag: "e2" }]]);
});

it("copies a selected range as TSV and cuts it in one guarded write", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{ArrowRight}{/Shift}{Control>}c{/Control}");
  expect(await navigator.clipboard.readText()).toBe("Dune\t15");
  expect(writes).toHaveLength(0);
  await user.keyboard("{Control>}x{/Control}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(await navigator.clipboard.readText()).toBe("Dune\t15");
  expect(rows[0].values).toEqual({ score: 0.5 });
});

it("pastes a 3 by 3 TSV through one cell-write receipt", async () => {
  const user = userEvent.setup();
  const { rows, writes, requestKeys } = setup([
    { rowID: "r1", etag: "e1", values: { name: "Before 1", amount: 1, score: 0.01 } },
    { rowID: "r2", etag: "e2", values: { name: "Before 2", amount: 2, score: 0.02 } },
    { rowID: "r3", etag: "e3", values: { name: "Before 3", amount: 3, score: 0.03 } },
  ]);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "Dune\t15\t0.5\nArrakis\t20\t0.2\nSpice\t30\t0.1" } });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toHaveLength(3);
  expect(writes[0].updates?.reduce((sum, update) => sum + Object.keys(update.set ?? {}).length, 0)).toBe(9);
  expect(requestKeys).toHaveLength(1);
  expect(rows.map(row => row.values.name)).toEqual(["Dune", "Arrakis", "Spice"]);
  expect(rows.map(row => row.values.amount)).toEqual([15, 20, 30]);
});

it("refuses paste past the last loaded row without updating the prefix or appending", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const last = within(await screen.findByRole("gridcell", { name: "Name · r3" }));
  await user.click(await last.findByText("Later"));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "Overwrite\nAppend" } });
  expect(writes).toEqual([]);
  expect(mockPost().mock.calls.filter(([path]) => path.endsWith("/rows"))).toEqual([]);
  expect(rows.map(row => row.values.name)).toEqual(["Dune", "", "Later"]);
  expect((await screen.findByRole("alert")).textContent).toContain(wt("PasteRowsExisting"));
});

it("asks before creating unknown options and pasting them", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Dune", status: "opt_pilot" } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "New status" } });
  const dialog = await screen.findByRole("dialog", { name: wt("NewOptions") });
  expect(within(dialog).getByText("Status · New status")).toBeTruthy();
  expect(writes).toHaveLength(0);
  await user.click(within(dialog).getByRole("button", { name: wt("CreatePaste") }));
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].createOptions).toBe(true);
  expect(rows[0].values.status).toBe("opt_new_status");
});

it("rejects an invalid pasted number before sending any write", async () => {
  chooseLocale("zh-Hans");
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const original = structuredClone(rows);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), { clipboardData: { getData: () => "Changed\tnot-a-number" } });
  expect((await screen.findByRole("alert")).textContent).toMatch(/行 1 · Amount/);
  expect(writes).toHaveLength(0);
  expect(rows).toEqual(original);
});

it("fills a selected title range down with one write", async () => {
  const user = userEvent.setup();
  const initial = [
    { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "Arrakis", amount: 3, score: 0.25 } },
    { rowID: "r3", etag: "e3", values: { name: "Spice", amount: 1, score: 0.1 } },
    { rowID: "r4", etag: "e4", values: { name: "Guild", amount: 2, score: 0.2 } },
  ];
  const { rows, writes, requestKeys } = setup(initial);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{ArrowDown}{ArrowDown}{ArrowDown}{/Shift}");
  await user.keyboard("{Control>}d{/Control}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(requestKeys).toHaveLength(1);
  expect(rows.map(row => row.values.name)).toEqual(["Dune", "Dune", "Dune", "Dune"]);
  expect(writes[0].updates).toHaveLength(3);
});

it.each(["paste", "fill"])("names the unresolved cell that blocks a range %s without writing or moving the selection", async action => {
  const user = userEvent.setup();
  const { rows, writes, failNext } = setup();
  const original = structuredClone(rows);
  const blocked = await screen.findByRole("gridcell", { name: "Name · r3" });
  failNext(new TypeError("network down"));
  await user.click(blocked);
  await user.keyboard("{Enter}!{Enter}");
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(writes).toHaveLength(1);

  const start = screen.getByRole("gridcell", { name: "Name · r1" });
  await user.click(start);
  await user.keyboard("{Shift>}{ArrowDown}{ArrowDown}{/Shift}");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  if (action === "paste") {
    fireEvent.paste(proxy, { clipboardData: { getData: () => "Replacement" } });
  } else {
    await user.keyboard("{Control>}d{/Control}");
  }

  expect((await screen.findByRole("alert")).textContent).toBe("Row 3 · Name: Nothing was written. Resolve the pending edit and try again.");
  expect(writes).toHaveLength(1);
  expect(rows).toEqual(original);
  expect(blocked.textContent).toContain("Later!");
  expect(blocked.getAttribute("title")).toBe(wt("WriteFailed"));
  expect(blocked.getAttribute("aria-selected")).toBe("true");
  expect(start.getAttribute("aria-description")).toBe(wt("RangeSelected"));
  expect(document.activeElement).toBe(proxy);
});

it.each(["paste", "fill"])("blocks a range %s when its unchanged destination has an unresolved draft", async action => {
  const user = userEvent.setup();
  const { table, rows, writes, failNext } = setup([
    { rowID: "r1", etag: "e1", values: { name: "Dune", industry: "Shared", amount: 15, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "Arrakis", industry: "Different", amount: 3, score: 0.25 } },
    { rowID: "r3", etag: "e3", values: { name: "Spice", industry: "Shared", amount: 1, score: 0.1 } },
  ], false, undefined, current => {
    current.fields[1] = { ...current.fields[1], id: "industry", name: "Industry", kind: "text" };
    current.defaultView.view.fieldOrder[1] = "industry";
  });
  const blocked = await screen.findByRole("gridcell", { name: "Industry · r3" });
  failNext(new TypeError("network down"));
  await user.click(blocked);
  await user.keyboard("{Enter}!{Enter}");
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  const priorWrites = writes.length;

  const start = screen.getByRole("gridcell", { name: "Industry · r1" });
  await user.click(start);
  await user.keyboard("{Shift>}{ArrowDown}{ArrowDown}{/Shift}");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  if (action === "paste") {
    fireEvent.paste(proxy, { clipboardData: { getData: () => "Shared" } });
  } else {
    await user.keyboard("{Control>}d{/Control}");
  }

  expect((await screen.findByRole("alert")).textContent).toBe("Row 3 · Industry: Nothing was written. Resolve the pending edit and try again.");
  expect(writes).toHaveLength(priorWrites);
  expect(rows[1].values.industry).toBe("Different");
  expect(rows[2].values.industry).toBe("Shared");
  expect(blocked.textContent).toContain("Shared!");
  expect(blocked.getAttribute("aria-selected")).toBe("true");
  expect(start.getAttribute("aria-description")).toBe(wt("RangeSelected"));
  expect(document.activeElement).toBe(proxy);
  expect(table.fields[1].name).toBe("Industry");
});

it("pastes a 3 by 2 CJK and English TSV into A9:B11 of a 12-row table without touching other cells", async () => {
  const user = userEvent.setup();
  const initial = Array.from({ length: 12 }, (_, index) => ({
    rowID: `r${index + 1}`,
    etag: `e${index + 1}`,
    values: { name: `A${index + 1}`, colB: `B${index + 1}`, colC: `C${index + 1}` },
  }));
  const { rows, writes } = setup(initial, false, undefined, current => {
    current.fields = [
      { ...current.fields[0], id: "name", name: "A", kind: "text" },
      { ...current.fields[0], id: "colB", name: "B", kind: "text", primary: false },
      { ...current.fields[0], id: "colC", name: "C", kind: "text", primary: false },
    ];
    current.defaultView.view.fieldOrder = ["name", "colB", "colC"];
  });
  await user.click(await screen.findByRole("gridcell", { name: "A · r9" }));
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), {
    clipboardData: { getData: () => "b2中文\tEnglish-α\n第二行\tvalue-2\nlast中文\tEN-3" },
  });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(rows[8].values).toEqual({ name: "b2中文", colB: "English-α", colC: "C9" });
  expect(rows[9].values).toEqual({ name: "第二行", colB: "value-2", colC: "C10" });
  expect(rows[10].values).toEqual({ name: "last中文", colB: "EN-3", colC: "C11" });
  expect(rows[7].values).toEqual({ name: "A8", colB: "B8", colC: "C8" });
  expect(rows[11].values).toEqual({ name: "A12", colB: "B12", colC: "C12" });
});

it("shows a localized message without raw codes for an oversize paste and updates live on language change", async () => {
  const user = userEvent.setup();
  const { writes } = setup();
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  const huge = Array.from({ length: 114 }, (_, index) => `row-${index + 1}`).join("\n");
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), {
    clipboardData: { getData: () => huge },
  });
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain("100");
  expect(alert.textContent).toContain("114");
  expect(alert.textContent).not.toMatch(/limit_exceeded/i);
  expect(writes).toHaveLength(0);
  act(() => { chooseLocale("zh-Hans"); });
  await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("一次最多粘贴 100 行"));
  expect(screen.getByRole("alert").textContent).not.toMatch(/limit_exceeded/i);
});

it("rejects fillDown over more than 100 rows with a limit alert and zero writes", async () => {
  const user = userEvent.setup();
  const initial: Row[] = Array.from({ length: 110 }, (_, index) => ({
    rowID: `r${index + 1}`,
    etag: `e${index + 1}`,
    values: { name: `Row ${index + 1}`, amount: index + 1 },
  }));
  const exactCalls: string[][] = [];
  const { writes } = setup(initial, false, undefined, undefined, false, undefined, undefined, undefined, true);
  const post = mockPost().getMockImplementation()!;
  mockPost().mockImplementation(async (path, options) => {
    const body = (options as { body?: { rows?: string[] } }).body;
    if (Array.isArray(body?.rows) && typeof body.rows[0] === "string") exactCalls.push(body.rows);
    return post(path, options);
  });

  await screen.findByText("Row 1");
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Control>}a{/Control}");
  await user.keyboard("{Control>}d{/Control}");
  expect((await screen.findByRole("alert")).textContent).toContain("100");
  expect(writes).toHaveLength(0);
});

it("hydrates unhydrated cross-chunk rows before fillDown and sends complete atomic updates", async () => {
  const user = userEvent.setup();
  const initial: Row[] = Array.from({ length: 105 }, (_, index) => ({
    rowID: `r${index + 1}`,
    etag: `e${index + 1}`,
    values: { name: `Row ${index + 1}`, amount: index + 1 },
  }));
  const exactCalls: string[][] = [];
  const { writes } = setup(initial, false, undefined, undefined, false, undefined, undefined, undefined, true);
  const post = mockPost().getMockImplementation()!;
  mockPost().mockImplementation(async (path, options) => {
    const body = (options as { body?: { rows?: string[] } }).body;
    if (Array.isArray(body?.rows) && typeof body.rows[0] === "string") exactCalls.push(body.rows);
    return post(path, options);
  });

  await screen.findByText("Row 1");
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{ArrowDown}{ArrowDown}{/Shift}");
  await user.keyboard("{Meta>}{End}{/Meta}");
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  for (let step = 0; step < 100; step++) {
    await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  }
  await user.keyboard("{Control>}d{/Control}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(exactCalls.some(ids => ids.includes("r101"))).toBe(true);
  expect(writes[0].updates).toHaveLength(100);
  expect(writes[0].updates?.find(update => update.row === "r101")).toMatchObject({
    row: "r101",
    set: { name: "Row 1" },
    expect: { name: "Row 101" },
  });
});

it("resets full-row selection across view and table switches", async () => {
  const user = userEvent.setup();
  const tableA = structuredClone(tableFixture);
  tableA.defaultView.view.hidden = [];
  const tableB = structuredClone(tableFixture);
  tableB.id = "invoices";
  tableB.name = "Invoices";
  tableB.path = "/Invoices";
  tableB.defaultView.view.hidden = [];
  const followView = { ...structuredClone(tableA.defaultView), isDefault: false, viewETag: tableA.views[1].viewETag, queryRev: tableA.views[1].queryRev, view: { ...structuredClone(tableA.defaultView.view), id: "follow", name: "Follow-up" } };
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({ width: 800, height: 600, top: 0, left: 0, right: 800, bottom: 600, x: 0, y: 0, toJSON: () => ({}) });
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    const params = (options as { params?: { path?: { id?: string; vid?: string } } })?.params?.path;
    if (String(path).endsWith("/{vid}") && params?.vid === "follow") return ok(followView);
    return ok(params?.id === "invoices" ? tableB : tableA);
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const params = (options as { params?: { path?: { id?: string } }; body: { rows?: string[]; fields: string[]; view?: string } });
    const active = params.params?.path?.id === "invoices" ? tableB : tableA;
    if (Array.isArray(params.body.rows)) {
      return ok({ kind: "exact", tableID: active.id, definitionETag: active.definitionETag, fields: fieldHeaders(active, params.body.fields), items: params.body.rows.map(id => ({ row: { rowID: id, etag: `e-${id}`, values: { name: `Row ${id}` } } })) });
    }
    return windowReply(active, params.body.fields, [
      { rowID: "r1", etag: "e-r1", values: { name: "Row r1" } },
      { rowID: "r2", etag: "e-r2", values: { name: "Row r2" } },
    ], {
      viewID: params.body.view ?? "default",
      viewETag: params.body.view === "follow" ? followView.viewETag : active.defaultView.viewETag,
      queryRev: params.body.view === "follow" ? followView.queryRev : active.defaultView.queryRev,
      total: 2,
    });
  });
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000 } } });
  const { rerender } = render(<QueryClientProvider client={cache}><TableCoreGrid node={gridNode} /></QueryClientProvider>);
  await screen.findByText("Row r1");
  await user.click(screen.getByRole("button", { name: wt("SelectAllRows") }));
  expect(screen.getByText(/2 records · 2 selected/)).toBeTruthy();

  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Follow-up" }).getAttribute("aria-selected")).toBe("true"));
  expect(screen.queryByText(/selected/)).toBeNull();

  rerender(<QueryClientProvider client={cache}><TableCoreGrid node={{ ...gridNode, id: "invoices", path: "/Invoices" }} /></QueryClientProvider>);
  await screen.findByRole("grid", { name: "Invoices" });
  expect(screen.queryByText(/selected/)).toBeNull();
});
