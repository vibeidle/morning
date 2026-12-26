import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { errorsChinese, errorsEnglish } from "@/locales/errors";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import { fieldHeaders } from "@/test/row-fixtures";
import type { Row } from "@/lib/workspace-rows";
import {
  countLabel,
  loadedCountLabel,
  mockGet,
  mockPost,
  numberedRows,
  ok,
  registerGridTestHooks,
  setup,
  windowReply,
} from "./__fixtures__/grid-test-helpers";

registerGridTestHooks();

it("inserts below the selected row and starts editing the new title", async () => {
  const user = userEvent.setup();
  const { rows, releaseInsert, insertStarted } = setup(undefined, true);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Brand new task");
  expect((screen.getByRole("textbox", { name: "Name" }) as HTMLInputElement).value).toBe("Brand new task");
  await waitFor(() => expect(insertStarted()).toBe(true));
  await user.keyboard("{Enter}");
  releaseInsert();
  await waitFor(() => expect(rows[1].rowID).toBe("r-new"));
  expect(rows[1].values.name).toBe("Brand new task");
  expect(rows).toHaveLength(4);
});

it("inserts exactly one row after the last view row via bottom NewRow and edits its title", async () => {
  const user = userEvent.setup();
  const { rows } = setup(undefined, false, undefined, table => {
    table.defaultView.view.sort = [{ field: "amount", desc: false }];
  });
  await user.click(await screen.findByRole("button", { name: wt("NewRow") }));
  const title = await screen.findByRole("textbox", { name: /^Name$/ });
  await waitFor(() => expect(document.activeElement).toBe(title));
  await user.keyboard("New title{Enter}");
  await waitFor(() => expect(rows).toHaveLength(4));
  expect(rows.map(row => row.rowID)).toEqual(["r1", "r-new", "r2", "r3"]);
  await waitFor(() => expect(rows[1].values.name).toBe("New title"));
  const inserts = mockPost().mock.calls.filter(([path]) => path.endsWith("/rows"));
  expect(inserts.map(([, { body }]) => body)).toEqual([{ rows: [{}], ifDefinitionETag: "d1", position: { after: "r1" } }]);
});

it.each([
  { view: "default", count: 3, anchor: "r3" },
  { view: "filtered", count: 3, anchor: "r2" },
  { view: "multi-page", count: 502, anchor: "r502" },
].flatMap(view => ["double click", "repeated Enter"].map(gesture => ({ ...view, gesture }))))("sends one NewRow request during $gesture in a $view view", async ({ view, count, anchor, gesture }) => {
  const user = userEvent.setup();
  const initial = Array.from({ length: count }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}`, amount: count - index } }));
  const { rows, insertStarted, releaseInsert } = setup(initial, true, undefined, table => {
    if (view === "filtered") table.defaultView.view.filter = { field: "amount", op: "gt", value: 1 };
  });
  const add = await screen.findByRole<HTMLButtonElement>("button", { name: wt("NewRow") });
  await waitFor(() => expect(add.disabled).toBe(false));
  if (view === "multi-page") expect(screen.getByText(loadedCountLabel("500", "502"))).toBeTruthy();
  if (gesture === "repeated Enter") {
    add.focus();
    await user.keyboard("{Enter>3/}");
  } else await user.dblClick(add);
  await waitFor(() => expect(insertStarted()).toBe(true));

  const inserts = () => mockPost().mock.calls.filter(([path]) => path.endsWith("/rows")).map(([, { body }]) => body);
  const expected = [view === "multi-page" ? { rows: [{}], ifDefinitionETag: "d1" } : { rows: [{}], ifDefinitionETag: "d1", position: { after: anchor } }];
  expect(rows).toHaveLength(count);
  expect(inserts()).toEqual(expected);
  await act(async () => releaseInsert());
  await waitFor(() => expect(rows).toHaveLength(count + 1));
  expect(inserts()).toEqual(expected);
  expect(rows[rows.findIndex(row => row.rowID === "r-new") - 1].rowID).toBe(anchor);
});

it("inserts from the first page of a preview without loading the next page", async () => {
  const user = userEvent.setup();
  const initial = Array.from({ length: 11 }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}` } }));
  const { rows } = setup(initial, false, undefined, undefined, true);
  await screen.findByRole("button", { name: wt("More") });
  const add = screen.getByRole<HTMLButtonElement>("button", { name: wt("NewRow") });
  expect(add.disabled).toBe(false);
  await user.click(add);
  await waitFor(() => expect(rows.map(row => row.rowID).slice(-3)).toEqual(["r10", "r-new", "r11"]));
  expect(screen.queryByRole("gridcell", { name: "Name · r11" })).toBeNull();
});

it("re-prompts stale row deletion with updated version when a selected row changes before confirming", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup(numberedRows(3));
  await screen.findByText("Order 1");
  const gutters = Array.from(document.querySelectorAll<HTMLElement>("[data-row-gutter]"));
  fireEvent.pointerDown(gutters[0], { button: 0, buttons: 1, clientY: 44 });
  fireEvent.pointerUp(window, { button: 0, clientY: 44 });
  fireEvent.pointerDown(gutters[1], { button: 0, buttons: 1, shiftKey: true, clientY: 78 });
  fireEvent.pointerUp(window, { button: 0, clientY: 78 });
  await user.click(screen.getByRole("button", { name: "Row actions order-1" }));
  await user.click(await screen.findByRole("menuitem", { name: formatMessage(wt("DeleteRows"), { count: 2 }) }));
  const dialog = within(await screen.findByRole("dialog"));
  const listed = dialog.getAllByRole("listitem");
  expect(listed).toHaveLength(2);
  expect(within(listed[0]).getByText("Order 1 · order-1")).toBeTruthy();
  expect(within(listed[1]).getByText("Order 2 · order-2")).toBeTruthy();
  rows[1] = { ...rows[1], etag: "e-peer", values: { name: "Order renamed" } };
  await user.click(dialog.getByRole("button", { name: "Delete" }));
  await dialog.findByText("Order renamed · order-2", { exact: true });
  expect(dialog.getByRole("alert").textContent).toContain("confirm again");
  expect(document.activeElement).toBe(dialog.getByRole("button", { name: "Cancel" }));
  expect(deletions).toEqual([[{ row: "order-1", etag: "e1" }, { row: "order-2", etag: "e2" }]]);
  expect(rows.map(row => row.rowID)).toEqual(["order-1", "order-2", "order-3"]);
  await user.click(dialog.getByRole("button", { name: "Delete" }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["order-3"]));
  expect(deletions[1]).toEqual([{ row: "order-1", etag: "e1" }, { row: "order-2", etag: "e-peer" }]);
});

it.each(["filtered", "sorted"])("keeps the inserted title editor below its anchor after a %s view reload", async mode => {
  const user = userEvent.setup();
  const startingRows = [
    { rowID: "r1", etag: "e1", values: { name: "Order 1", amount: 2 } },
    { rowID: "r2", etag: "e2", values: { name: "Order 2", amount: 1 } },
  ];
  const { rows, writes, tableQueries, releaseInsert, insertStarted } = setup(startingRows, true, undefined, table => {
    if (mode === "filtered") table.defaultView.view.filter = { field: "name", op: "contains", value: "Order" };
    else table.defaultView.view.sort = [{ field: "amount", desc: false }];
  });
  await user.click(await screen.findByRole("button", { name: "Row actions r1" }));
  await user.click(await screen.findByRole("menuitem", { name: "Insert below" }));
  await waitFor(() => expect(insertStarted()).toBe(true));
  const reads = tableQueries.length;
  await act(async () => { releaseInsert(); });
  await waitFor(() => expect(tableQueries.slice(reads).some(query => query.includeCount)).toBe(true));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: /^Name · pending-/ })).toBeNull());
  const title = screen.queryByRole("textbox", { name: "Name" });
  expect(title).not.toBeNull();
  expect(title!.closest("tr")?.previousElementSibling?.querySelector('[data-field="name"]')?.getAttribute("data-row")).toBe("r1");
  expect(document.activeElement).toBe(title);
  await user.keyboard("Order inserted{Enter}");
  expect(writes.flatMap(write => write.updates ?? [])).toEqual([{ row: "r-new", expectMissing: ["name"], set: { name: "Order inserted" } }]);
  expect(rows.map(row => [row.rowID, row.values.name])).toEqual([["r1", "Order 1"], ["r-new", "Order inserted"], ["r2", "Order 2"]]);
});

it("offers a first row in an empty table and edits its title from the grid", async () => {
  const user = userEvent.setup();
  const { rows } = setup([]);
  expect(await screen.findByText("No rows yet. Press Shift+Enter or click + Add record to add the first one.")).toBeTruthy();
  expect(screen.getByText(countLabel("0"))).toBeTruthy();
  const blank = screen.getByRole("gridcell", { name: "Name" });
  await user.click(blank);
  await user.keyboard("{Shift>}{Enter}{/Shift}");
  const editor = await screen.findByRole("textbox", { name: "Name" });
  expect(document.activeElement).toBe(editor);
  await waitFor(() => expect(rows).toHaveLength(1));
  expect(rows[0].values).toEqual({});
  await user.keyboard("First{Enter}");
  await waitFor(() => expect(rows.map(row => row.values.name)).toEqual(["First"]));
});

it("copies the visible row as one TSV line from its row menu", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(within(title.closest("tr")!).getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("CopyRow") }));
  expect(await navigator.clipboard.readText()).toBe("Dune\t15\t0.5");
  expect(rows).toHaveLength(3);
});

it("duplicates a row immediately below with the visible values", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(within(title.closest("tr")!).getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Duplicate") }));
  await waitFor(() => expect(rows).toHaveLength(4));
  expect(rows[1].values).toEqual({ name: "Dune", amount: 15, score: 0.5 });
});

it("confirms and deletes one row through the guarded delete request", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(within(title.closest("tr")!).getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  expect(await screen.findByRole("dialog")).toBeTruthy();
  await user.click(screen.getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r2", "r3"]));
  expect(deletions).toEqual([[{ row: "r1", etag: "e1" }]]);
});

it("does not delete a row whose version changes while the confirmation is open", async () => {
  const user = userEvent.setup();
  const { rows, deletions } = setup();
  await screen.findByText("Dune");
  await user.click(screen.getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  const confirm = within(await screen.findByRole("dialog"));
  expect(confirm.getByText("Dune · r1")).toBeTruthy();
  rows[0] = { rowID: "r1", etag: "new-version", values: { name: "Remote edit" } };
  await user.click(confirm.getByRole("button", { name: wt("Delete") }));
  expect(await confirm.findByText(wt("ChangedWhileConfirming"))).toBeTruthy();
  expect(confirm.getByText("Remote edit · r1")).toBeTruthy();
  expect(deletions).toEqual([[{ row: "r1", etag: "e1" }]]);
  expect(rows[0].values.name).toBe("Remote edit");
});

it("shows the pending Insert above row above the source and sends before", async () => {
  const user = userEvent.setup();
  const { insertStarted, releaseInsert } = setup(undefined, true);
  const title = await screen.findByText("Dune");
  fireEvent.contextMenu(title);
  await user.click(await screen.findByRole("menuitem", { name: wt("Above") }));
  await waitFor(() => expect(insertStarted()).toBe(true));
  expect(within(screen.getAllByRole("row")[1]).getByRole("textbox", { name: "Name" })).toBe(screen.getByRole("textbox", { name: "Name" }));
  const sent = vi.mocked(client.POST).mock.calls as unknown as [string, { body: unknown }][];
  expect(sent.find(([path]) => path.endsWith("/{id}/rows"))?.[1].body).toMatchObject({ position: { before: "r1" } });
  await act(async () => { releaseInsert(); });
});

it.each(["failed receipt", "lost reply"])("handles Duplicate %s without inserting an extra row", async error => {
  const user = userEvent.setup();
  const { rows } = setup();
  const post = vi.mocked(client.POST).getMockImplementation()! as (path: string, options: unknown) => Promise<never>;
  const sent: { key: string; body: unknown }[] = [];
  vi.mocked(client.POST).mockImplementation(async (path: string, options: { body: unknown; headers: Record<string, string> }) => {
    if (!path.endsWith("/{id}/rows")) return post(path, options);
    const key = options.headers["Idempotency-Key"];
    const previous = sent.find(item => item.key === key);
    sent.push({ key, body: options.body });
    if (error === "failed receipt") return ok({ status: "failed", requestID: key, items: [], error: { code: "schema_changed", message: "Starting definition has changed" } });
    if (previous) return ok({ status: "committed", requestID: key, items: [{ rowID: "r-new" }] });
    if (sent.length > 1) {
      rows.splice(1, 0, { ...rows[0], rowID: "extra-copy" });
      return ok({ status: "committed", requestID: key, items: [{ rowID: "extra-copy" }] });
    }
    await post(path, options);
    throw new TypeError("response lost");
  });
  fireEvent.contextMenu(await screen.findByText("Dune"));
  await user.click(await screen.findByRole("menuitem", { name: wt("Duplicate") }));
  const alert = await screen.findByRole("alert");
  if (error === "failed receipt") {
    expect(alert.textContent).toContain(errorsEnglish["workspace.schema_changed"]);
    act(() => { chooseLocale("zh-Hans"); });
    expect(alert.textContent).toContain(errorsChinese["workspace.schema_changed"]);
    expect(rows).toHaveLength(3);
    expect(sent).toHaveLength(1);
  } else {
    await user.click(within(alert).getByRole("button", { name: wt("Retry") }));
    await screen.findByRole("gridcell", { name: "Name · r-new" });
    expect(rows.map(row => row.rowID)).toEqual(["r1", "r-new", "r2", "r3"]);
    expect(sent).toEqual([sent[0], sent[0]]);
  }
});

it("shows the stored row name literally in the row details delete confirmation", async () => {
  const user = userEvent.setup();
  const name = "A $& B $' C $$ D";
  setup([{ rowID: "r1", etag: "e1", values: { name } }]);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek.findByRole("button", { name });
  await user.click(peek.getByRole("button", { name: wt("RowMenu") }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  const confirm = within(await screen.findByRole("alertdialog"));
  expect(confirm.getByRole("heading").textContent).toBe(`Delete “${name}”?`);
});

it("keeps New and New row enabled while later skeleton pages load and omits position on end insert", async () => {
  const user = userEvent.setup();
  const { table } = setup([], false);
  let releasePage2!: () => void;
  const page2 = new Promise<void>(resolve => { releasePage2 = resolve; });
  const rows = numberedRows(500);
  const insertBodies: Record<string, unknown>[] = [];
  vi.mocked(client.POST).mockImplementation(async (_path: string, options: { body: { fields?: string[]; rows?: (string | Record<string, unknown>)[]; offset?: number; position?: unknown } }) => {
    const body = options.body;
    if (Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertBodies.push(body);
      return ok({ status: "committed", items: [{ action: "insert", rowID: "r-appended", etag: "e-new" }] });
    }
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields ?? []) };
    if (Array.isArray(body.rows)) return ok({ ...base, kind: "exact", items: rows.filter(row => body.rows!.includes(row.rowID)).map(row => ({ row })) });
    const offset = body.offset ?? 0;
    if (offset > 0) await page2;
    return windowReply(table, body.fields ?? [], offset > 0 ? [] : rows, { viewID: "default", viewETag: "dv1", queryRev: "dq1", total: 600, offset, hasMore: offset === 0, nextOffset: 500 });
  });
  await screen.findByText("Order 1");
  const newButton = screen.getByRole<HTMLButtonElement>("button", { name: wt("AddRecord") });
  const newRowButton = screen.getByRole<HTMLButtonElement>("button", { name: wt("NewRow") });
  expect(newButton.disabled).toBe(false);
  expect(newRowButton.disabled).toBe(false);
  await user.click(newRowButton);
  await waitFor(() => expect(insertBodies).toHaveLength(1));
  expect(insertBodies[0]).not.toHaveProperty("position");
  await act(async () => { releasePage2(); });
});

it("preserves an unsubmitted open-editor draft on a failed insert across ReadMismatch recovery and toolbar New", async () => {
  const user = userEvent.setup();
  const { rows, cache, table } = setup();
  const post = mockPost().getMockImplementation()!;
  let failInsert = true;
  let mismatchView = false;
  let insertSeq = 0;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; fields?: string[]; position?: { after?: string }; view?: string };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      if (failInsert) throw new TypeError("service unreachable");
      const id = `r-saved-${++insertSeq}`;
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, { rowID: id, etag: `e-${id}`, values: {} });
      return ok({ status: "committed", items: [{ action: "insert", rowID: id, etag: `e-${id}` }] });
    }
    if (mismatchView && (path.endsWith("/rows/query") || path.endsWith("/rows/window")) && !body.rows) {
      return windowReply(table, body.fields ?? [], [], { viewID: "default", viewETag: "other-version", queryRev: "other-query-rev", total: 0 });
    }
    return post(path, options);
  });

  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Open draft");
  const failedCellBeforeMismatch = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  await within(failedCellBeforeMismatch).findByRole("button", { name: wt("NotSaved") });

  mismatchView = true;
  await act(() => cache.invalidateQueries({ queryKey: ["table-core", table.id], predicate: query => query.queryKey[4] === "skeleton" }));
  const alert = await screen.findByRole("alert");
  mismatchView = false;
  await user.click(within(alert).getByRole("button", { name: wt("Retry") }));

  const recoveredCell = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  expect(recoveredCell.textContent).toContain("Open draft");
  failInsert = false;
  await user.click(within(recoveredCell).getByRole("button", { name: wt("NotSaved") }));
  const retryPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(retryPopover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-saved-1")?.values.name).toBe("Open draft"));

  failInsert = true;
  await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Draft before New");
  const secondFailedCell = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  await within(secondFailedCell).findByRole("button", { name: wt("NotSaved") });

  failInsert = false;
  await user.click(screen.getByRole("button", { name: wt("NewRow") }));
  await waitFor(() => expect(rows.some(row => row.rowID === "r-saved-2")).toBe(true));
  await user.keyboard("Second row{Enter}");
  await waitFor(() => expect(rows.find(row => row.rowID === "r-saved-2")?.values.name).toBe("Second row"));

  const remainingFailedCell = screen.getByRole("gridcell", { name: /^Name · pending-/ });
  expect(remainingFailedCell.textContent).toContain("Draft before New");
  await user.click(within(remainingFailedCell).getByRole("button", { name: wt("NotSaved") }));
  const secondPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(secondPopover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-saved-3")?.values.name).toBe("Draft before New"));
});

it("shows WriteFailed while editing a refused insert and discards the failed row on Escape focusing the survivor", async () => {
  const user = userEvent.setup();
  const { rows } = setup([
    { rowID: "r-anchor", etag: "e1", values: { name: "Anchor" } },
    { rowID: "r-survivor", etag: "e2", values: { name: "Survivor" } },
  ]);
  const post = mockPost().getMockImplementation()!;
  let releaseRefusal!: () => void;
  const refusalGate = new Promise<void>(resolve => { releaseRefusal = resolve; });
  let insertStarted = false;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[] };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertStarted = true;
      await refusalGate;
      return ok({ status: "failed", items: [], error: { code: "not_found", message: "anchor row deleted" } });
    }
    return post(path, options);
  });

  const anchorCell = await screen.findByRole("gridcell", { name: "Name · r-anchor" });
  await user.hover(anchorCell);
  await user.click(within(anchorCell.closest("tr")!).getByRole("button", { name: "Row actions r-anchor" }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Below") }));
  await waitFor(() => expect(insertStarted).toBe(true));
  const editor = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Name" });
  expect(document.activeElement).toBe(editor);
  await user.type(editor, "Draft entered before receipt");
  await act(async () => { releaseRefusal(); });

  const failure = await screen.findByRole("alert");
  expect(failure.textContent).toContain(wt("WriteFailed"));
  expect(editor.value).toBe("Draft entered before receipt");
  expect(document.activeElement).toBe(editor);

  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull());
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.queryByRole("gridcell", { name: /^Name · pending-/ })).toBeNull();
  expect(screen.getByRole("gridcell", { name: "Name · r-survivor" }).getAttribute("aria-selected")).toBe("true");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  expect(document.activeElement).toBe(proxy);
  expect(proxy.getAttribute("aria-activedescendant")).toBe("table-cell-r-survivor-name");
  expect(rows.map(row => row.rowID)).toEqual(["r-anchor", "r-survivor"]);
});

it("does not drop rapid Shift+Enter insertions while an earlier insert is in flight", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const post = mockPost().getMockImplementation()!;
  const pendingInserts: { key: string; body: unknown; resolve: () => void }[] = [];
  let seq = 0;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; position?: { after?: string } };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      const id = `r-new-${++seq}`;
      const key = (options as { headers?: Record<string, string> }).headers?.["Idempotency-Key"] ?? "";
      await new Promise<void>(resolve => { pendingInserts.push({ key, body, resolve }); });
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, { rowID: id, etag: `e-${id}`, values: {} });
      return ok({ status: "committed", items: [{ action: "insert", rowID: id, etag: `e-${id}` }] });
    }
    return post(path, options);
  });

  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}First new{Enter}");
  await waitFor(() => expect(pendingInserts).toHaveLength(1));
  await user.keyboard("{Shift>}{Enter}{/Shift}Second new{Enter}");
  await waitFor(() => expect(pendingInserts).toHaveLength(2));
  expect(pendingInserts[0].key).not.toBe(pendingInserts[1].key);
  await act(async () => {
    pendingInserts[0].resolve();
    pendingInserts[1].resolve();
  });
  await waitFor(() => expect(rows.find(row => row.rowID === "r-new-1")?.values.name).toBe("First new"));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-new-2")?.values.name).toBe("Second new"));
});

it("preserves a typed draft when optimistic row creation fails, retries with the same idempotency key and payload, guards unload, and supports Discard", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const post = mockPost().getMockImplementation()!;
  const insertAttempts: { key: string; body: unknown }[] = [];
  let failInsert = true;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; position?: { after?: string } };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      const key = (options as { headers?: Record<string, string> }).headers?.["Idempotency-Key"] ?? "";
      insertAttempts.push({ key, body: JSON.parse(JSON.stringify(body)) });
      if (failInsert) throw new TypeError("service unreachable");
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, { rowID: "r-recovered", etag: "e-recovered", values: {} });
      return ok({ status: "committed", items: [{ action: "insert", rowID: "r-recovered", etag: "e-recovered" }] });
    }
    return post(path, options);
  });

  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Saved draft{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(popover).getByRole("button", { name: wt("Retry") })).toBeTruthy();
  expect(within(popover).getByRole("button", { name: wt("Discard") })).toBeTruthy();
  const failedCell = screen.getByRole("gridcell", { name: /^Name · pending-/ });
  expect(failedCell.textContent).toContain("Saved draft");
  expect(within(failedCell).getByRole("button", { name: wt("NotSaved") })).toBeTruthy();

  const reloadEvent = new Event("morning:reload", { cancelable: true });
  await act(async () => { window.dispatchEvent(reloadEvent); });
  expect(reloadEvent.defaultPrevented).toBe(true);
  const leaveDialog = await screen.findByRole("alertdialog");
  await user.click(within(leaveDialog).getByRole("button", { name: wt("KeepEditing") }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());

  failInsert = false;
  await user.click(within(failedCell).getByRole("button", { name: wt("NotSaved") }));
  const retryPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(retryPopover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-recovered")?.values.name).toBe("Saved draft"));
  expect(insertAttempts).toHaveLength(2);
  expect(insertAttempts[1]).toEqual(insertAttempts[0]);
  expect(insertAttempts[0].body).toMatchObject({ rows: [{}], position: { after: "r1" } });

  failInsert = true;
  await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Typed before fail");
  await waitFor(() => expect(insertAttempts).toHaveLength(3));
  await user.keyboard("{Enter}");
  const discardPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("Typed before fail");
  await user.click(within(discardPopover).getByRole("button", { name: wt("Discard") }));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: /^Name · pending-/ })).toBeNull());
  expect(rows.some(row => row.values.name === "Typed before fail")).toBe(false);
});

it("preserves in-flight optimistic inserts and cell writes across view switches while resetting old view selection", async () => {
  const user = userEvent.setup();
  const initialRows: Row[] = [
    { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 3, score: 0.25 } },
    { rowID: "r3", etag: "e3", values: { name: "Gamma", amount: 1, score: 0.1 } },
    { rowID: "r4", etag: "e4", values: { name: "Delta", amount: 4, score: 0.4 } },
    { rowID: "r5", etag: "e5", values: { name: "Epsilon", amount: 5, score: 0.9 } },
  ];
  const { rows, table } = setup(initialRows);
  const followView = {
    ...structuredClone(table.defaultView),
    isDefault: false,
    viewETag: table.views[1].viewETag,
    queryRev: table.views[1].queryRev,
    view: {
      ...structuredClone(table.defaultView.view),
      id: "follow",
      name: "Follow-up",
      hidden: ["score"],
    },
  };
  const baseGet = mockGet().getMockImplementation()!;
  mockGet().mockImplementation(async (path, options) => {
    const params = (options as { params?: { path?: { vid?: string } } })?.params?.path;
    if (String(path).endsWith("/{vid}") && params?.vid === "follow") return ok(followView);
    return baseGet(path, options);
  });
  let releaseInsert!: () => void;
  let insertStarted = false;
  const insertGate = new Promise<void>(resolve => { releaseInsert = resolve; });
  const basePost = mockPost().getMockImplementation()!;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; fields?: string[]; view?: string; position?: { after?: string } };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertStarted = true;
      await insertGate;
      const created: Row = { rowID: "r-new-inflight", etag: "e-new", values: {} };
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, created);
      return ok({ status: "committed", items: [{ action: "insert", rowID: created.rowID, etag: created.etag }] });
    }
    if (!body.rows && body.view === "follow") {
      const fields = body.fields ?? [];
      const items = rows.map(row => ({
        rowID: row.rowID,
        etag: row.etag,
        values: Object.fromEntries(Object.entries(row.values).filter(([key]) => fields.includes(key))),
      }));
      return windowReply(table, fields, items, { viewID: "follow", viewETag: followView.viewETag, queryRev: followView.queryRev, total: rows.length });
    }
    return basePost(path, options);
  });
  let releaseCellWrite!: () => void;
  let cellWriteHeld = false;
  const cellWriteGate = new Promise<void>(resolve => { releaseCellWrite = resolve; });
  const basePatch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: unknown) => ReturnType<typeof client.PATCH>;
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: unknown) => {
    const body = (options as { body?: { updates?: { row: string; set?: Record<string, unknown> }[] } }).body;
    if (!cellWriteHeld && body?.updates?.some(update => update.row === "r1" && update.set?.name === "Updated Dune")) {
      cellWriteHeld = true;
      await cellWriteGate;
    }
    return basePatch(path, options);
  });

  await screen.findByText("Epsilon");
  await user.dblClick(screen.getByRole("gridcell", { name: "Name · r1" }));
  const nameEditor = await screen.findByRole("textbox", { name: "Name" });
  await user.clear(nameEditor);
  await user.type(nameEditor, "Updated Dune{Enter}");
  await waitFor(() => expect(cellWriteHeld).toBe(true));

  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}In-flight across views{Enter}");
  await waitFor(() => expect(insertStarted).toBe(true));
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("In-flight across views");

  const viewACell = screen.getByRole("gridcell", { name: "Score · r5" });
  await user.click(viewACell);
  expect(viewACell.getAttribute("aria-selected")).toBe("true");
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  expect(proxy.getAttribute("aria-activedescendant")).toBe("table-cell-r5-score");
  const viewport = screen.getByRole("grid").parentElement!;
  viewport.scrollTop = 180;
  viewport.scrollLeft = 95;
  expect(viewport.scrollTop).toBe(180);
  expect(viewport.scrollLeft).toBe(95);

  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Follow-up" }).getAttribute("aria-selected")).toBe("true"));
  expect(viewport.scrollTop).toBe(0);
  expect(viewport.scrollLeft).toBe(0);
  expect(screen.queryByRole("gridcell", { name: "Score · r5" })).toBeNull();
  expect(screen.getAllByRole("gridcell").some(cell => cell.getAttribute("aria-selected") === "true")).toBe(false);
  expect(proxy.getAttribute("aria-activedescendant")).toBeNull();
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("In-flight across views");
  expect(screen.getByRole("gridcell", { name: "Name · r1" }).textContent).toContain("Updated Dune");

  await act(async () => {
    releaseInsert();
    releaseCellWrite();
  });
  await waitFor(() => expect(rows.find(row => row.rowID === "r-new-inflight")?.values.name).toBe("In-flight across views"));
  await waitFor(() => expect(rows.find(row => row.rowID === "r1")?.values.name).toBe("Updated Dune"));

  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Orders" }).getAttribute("aria-selected")).toBe("true"));
  expect(await screen.findByText("In-flight across views")).toBeTruthy();
  expect(screen.getByText("Updated Dune")).toBeTruthy();
});

it("preserves failed optimistic inserts for retry across view switches without committing abandoned drafts", async () => {
  const user = userEvent.setup();
  const { rows, writes, table } = setup();
  const followView = {
    ...structuredClone(table.defaultView),
    isDefault: false,
    viewETag: table.views[1].viewETag,
    queryRev: table.views[1].queryRev,
    view: {
      ...structuredClone(table.defaultView.view),
      id: "follow",
      name: "Follow-up",
      hidden: ["score"],
    },
  };
  const baseGet = mockGet().getMockImplementation()!;
  mockGet().mockImplementation(async (path, options) => {
    const params = (options as { params?: { path?: { vid?: string } } })?.params?.path;
    if (String(path).endsWith("/{vid}") && params?.vid === "follow") return ok(followView);
    return baseGet(path, options);
  });
  const insertKeys: string[] = [];
  let failInsert = true;
  const basePost = mockPost().getMockImplementation()!;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { rows?: (string | Record<string, unknown>)[]; fields?: string[]; view?: string; position?: { after?: string } };
    if (path.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertKeys.push((options as { headers?: Record<string, string> }).headers?.["Idempotency-Key"] ?? "");
      if (failInsert) throw new TypeError("service unreachable");
      const created: Row = { rowID: "r-retried-after-switch", etag: "e-retried", values: {} };
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, created);
      return ok({ status: "committed", items: [{ action: "insert", rowID: created.rowID, etag: created.etag }] });
    }
    if (!body.rows && body.view === "follow") {
      const fields = body.fields ?? [];
      const items = rows.map(row => ({
        rowID: row.rowID,
        etag: row.etag,
        values: Object.fromEntries(Object.entries(row.values).filter(([key]) => fields.includes(key))),
      }));
      return windowReply(table, fields, items, { viewID: "follow", viewETag: followView.viewETag, queryRev: followView.queryRev, total: rows.length });
    }
    return basePost(path, options);
  });

  await screen.findByText("Dune");
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Failed across views{Enter}");
  const failedCell = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  await within(failedCell).findByRole("button", { name: wt("NotSaved") });
  expect(insertKeys).toHaveLength(1);

  await user.dblClick(screen.getByRole("gridcell", { name: "Name · r3" }));
  const abandonedEditor = await screen.findByRole("textbox", { name: "Name" });
  await user.type(abandonedEditor, " abandoned draft");

  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Follow-up" }).getAttribute("aria-selected")).toBe("true"));
  expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull();
  expect(writes).toEqual([]);

  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await waitFor(() => expect(screen.getByRole("tab", { name: "Orders" }).getAttribute("aria-selected")).toBe("true"));
  const preservedFailed = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  expect(preservedFailed.textContent).toContain("Failed across views");

  failInsert = false;
  await user.click(within(preservedFailed).getByRole("button", { name: wt("NotSaved") }));
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(popover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-retried-after-switch")?.values.name).toBe("Failed across views"));
  expect(insertKeys).toEqual([insertKeys[0], insertKeys[0]]);
});
