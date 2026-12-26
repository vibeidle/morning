import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { translateWorkspaceError } from "@/locales/errors";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt, wt as workspaceText } from "@/locales/workspace";
import { fieldHeaders, gridNode } from "@/test/row-fixtures";
import type { Row } from "@/lib/workspace-rows";
import {
  mockGet,
  mockPost,
  ok,
  refreshRows,
  registerGridTestHooks,
  setup,
  windowReply,
  withOptions,
} from "./__fixtures__/grid-test-helpers";

registerGridTestHooks();

it("keeps unknown edits beside the cell and retries with the same request ID", async () => {
  const user = userEvent.setup();
  const { rows, writes, requestKeys, failNext } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  failNext(new TypeError("network down"));
  await user.click(title);
  await user.keyboard("{Enter}!{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(popover).getByText(wt("UnknownCellWrite"))).toBeTruthy();
  expect(title.textContent).toContain("Dune!");
  expect(screen.getByRole("gridcell", { name: "Name · r1", selected: true })).toBe(title);
  expect(title.querySelector(`[aria-label="${wt("NotSaved")}"]`)).toBeTruthy();
  await user.tab();
  expect(document.activeElement).toBe(within(popover).getByRole("button", { name: wt("CheckResult") }));
  await user.click(within(popover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe("Dune!") );
  expect(writes).toHaveLength(2);
  expect(requestKeys[0]).toBe(requestKeys[1]);
});

it("checks an unknown receipt by request ID without issuing another write", async () => {
  const user = userEvent.setup();
  const { writes, receiptLookups, failNext, requestKeys } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  failNext(new TypeError("network down"));
  await user.click(title);
  await user.keyboard("{Enter}!{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(popover).getByRole("button", { name: wt("CheckResult") }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("WriteStatus") })).toBeNull());
  expect(receiptLookups).toEqual([requestKeys[0]]);
  expect(writes).toHaveLength(1);
});

it("keeps a schema-changed draft separate from its same-name replacement until explicit reselection", async () => {
  const user = userEvent.setup();
  const { table, rows, writes } = setup();
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: { body?: unknown }) => ReturnType<typeof client.PATCH>;
  const attempted: unknown[] = [];
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: { body?: unknown }) => {
    attempted.push(options.body);
    if (attempted.length !== 1) return patch(path, options);
    table.fields[0] = { ...table.fields[0], id: "replacement" };
    table.primary = "replacement";
    table.defaultView.view.fieldOrder[0] = "replacement";
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    table.definitionETag = "d2";
    rows[0].values = { replacement: "Fresh Name", amount: 15 };
    return ok({ status: "failed", items: [], error: { code: "schema_changed", message: "Name was removed" } });
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = within(screen.getByRole("region", { name: wt("Details") }));
  await user.click(await peek.findByRole("button", { name: "Dune" }));
  await user.clear(peek.getByRole("textbox", { name: "Name" }));
  await user.type(peek.getByRole("textbox", { name: "Name" }), "Keep this text{Enter}");
  const replacement = await peek.findByRole("button", { name: "Fresh Name" });
  const recovery = within(await peek.findByRole("alert"));
  expect(recovery.getByText(text => text.includes(translateWorkspaceError("schema_changed", "Name was removed")))).toBeTruthy();
  expect(recovery.getByText("Keep this text")).toBeTruthy();
  expect(recovery.queryByRole("button", { name: wt("Retry") })).toBeNull();
  expect(attempted).toEqual([expect.objectContaining({ ifDefinitionETag: "d1", updates: [{ row: "r1", set: { name: "Keep this text" }, expect: { name: "Dune" } }] })]);
  await user.click(recovery.getByRole("button", { name: wt("Discard") }));
  await user.click(replacement);
  await user.clear(peek.getByRole("textbox", { name: "Name" }));
  await user.type(peek.getByRole("textbox", { name: "Name" }), "Selected again{Enter}");
  await peek.findByRole("button", { name: "Selected again" });
  expect(writes).toEqual([expect.objectContaining({ ifDefinitionETag: "d2", updates: [{ row: "r1", set: { replacement: "Selected again" }, expect: { replacement: "Fresh Name" } }] })]);
});

it("compares a removed option by its original ID, then compares missing only after Keep my value", async () => {
  const user = userEvent.setup();
  const { table, rows, writes, returnNext } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_pilot" } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = within(screen.getByRole("region", { name: wt("Details") }));
  await user.click(await peek.findByRole("button", { name: "Pilot" }));
  await user.keyboard("Enterprise");
  table.fields[1].config.options = table.fields[1].config.options!.filter(option => option.id !== "opt_pilot");
  delete rows[0].values.status;
  returnNext({ status: "failed", items: [], error: { code: "cell_conflict", message: "Option was removed", current: {}, currentMissing: ["status"] } });
  await user.keyboard("{Enter}");
  expect(writes).toHaveLength(1);
  await user.click(await peek.findByRole("button", { name: "Enterprise" }));
  const conflict = within(await screen.findByRole("dialog", { name: wt("WriteStatus") }));
  expect(conflict.getByText("opt_pilot")).toBeTruthy();
  expect(conflict.getByText(wt("EmptyValue"))).toBeTruthy();
  expect(writes[0].updates).toEqual([{ row: "r1", set: { status: "opt_enterprise" }, expect: { status: "opt_pilot" } }]);
  expect(writes).toHaveLength(1);
  await user.click(conflict.getByRole("button", { name: wt("KeepMine") }));
  await peek.findByRole("button", { name: "Enterprise" });
  expect(writes).toHaveLength(2);
  expect(writes[1].updates).toEqual([{ row: "r1", set: { status: "opt_enterprise" }, expectMissing: ["status"] }]);
});

it("requires a new selection when an option in an open editor is replaced by a namesake", async () => {
  const user = userEvent.setup();
  const { table, rows, writes, cache } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", tags: ["opt_pilot"] } }], false, undefined, withOptions);
  const cell = await screen.findByRole("gridcell", { name: "Tags · r1" });
  await user.click(cell);
  await user.keyboard("{Enter}Enterprise{Enter}");
  expect(screen.getByRole("button", { name: `${wt("Remove")} Enterprise` })).toBeTruthy();
  table.fields[2].config.options = [table.fields[2].config.options![0], { id: "opt_replacement", name: "Enterprise", color: "blue" }];
  table.definitionETag = "d2";
  await act(() => cache.invalidateQueries({ queryKey: ["table-core", table.id, "table"], exact: true }));
  await screen.findByRole("button", { name: `${wt("Remove")} opt_enterprise` });
  await user.keyboard("{Escape}");
  expect(await screen.findByText(wt("ChooseAgain"))).toBeTruthy();
  expect(writes).toEqual([]);
  const current = screen.getByRole("gridcell", { name: "Tags · r1" });
  await user.click(await within(current).findByText("Pilot"));
  await user.keyboard("{Enter}Enterprise");
  await user.click(await within(screen.getByRole("listbox", { name: "Tags" })).findByRole("button", { name: "Enterprise" }));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(rows[0].values.tags).toEqual(["opt_pilot", "opt_replacement"]));
  expect(writes).toEqual([expect.objectContaining({ ifDefinitionETag: "d2", updates: [{ row: "r1", set: { tags: ["opt_pilot", "opt_replacement"] }, expect: { tags: ["opt_pilot"] } }] })]);
});

it("keeps a validation refusal in the cell with the service reason", async () => {
  const user = userEvent.setup();
  const { returnNext, writes } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  returnNext({ status: "failed", error: { code: "invalid_value", message: "Enter a number." }, items: [] });
  await user.click(title);
  await user.keyboard("{Enter}bad{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(popover).getByText(translateWorkspaceError("invalid_value", "Enter a number."))).toBeTruthy();
  expect(title.className).toContain("ring-destructive");
  expect(title.textContent).toContain("Dunebad");
  expect(writes).toHaveLength(1);
});

it("shows a properties-changed banner when the definition ETag advances", async () => {
  const user = userEvent.setup();
  const { table, cache } = setup();
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Enter}Kept draft");
  table.definitionETag = "d2";
  cache.setQueryData(["table-core", table.id, "table"], table);
  expect((await screen.findByText(wt("PropertiesChangedElsewhere"))).textContent).toContain(wt("PropertiesChangedElsewhere"));
  expect(await screen.findByRole("textbox", { name: "Name" })).toHaveProperty("value", "DuneKept draft");
});

it("shows conflicts with three values and lets the user use current or keep mine", async () => {
  const user = userEvent.setup();
  const { rows, writes, returnNext } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  const conflict = (name: string) => ({ status: "failed", error: { code: "cell_conflict", message: "Observed cells differ", current: { name } }, items: [] });
  returnNext(conflict("A changed title"));
  await user.click(title);
  await user.keyboard("{Enter}Mine{Enter}");
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(popover).getByText(wt("ChangedWhileEditing"))).toBeTruthy();
  expect(within(popover).getByText("Original")).toBeTruthy();
  expect(within(popover).getByText("Dune")).toBeTruthy();
  expect(within(popover).getByText("Yours")).toBeTruthy();
  expect(within(popover).getByText("Current")).toBeTruthy();
  expect(within(popover).getByText("DuneMine")).toBeTruthy();
  expect(within(popover).getAllByText("A changed title")).toHaveLength(1);
  expect(title.className).toContain("after:bg-warning");
  await user.click(within(popover).getByRole("button", { name: wt("UseCurrent") }));
  expect(title.textContent).toContain("A changed title");
  expect(writes).toHaveLength(1);

  returnNext(conflict("Another title"));
  await user.click(title);
  await user.keyboard("{Enter}Kept{Enter}");
  const secondPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(secondPopover).getByRole("button", { name: wt("KeepMine") }));
  await waitFor(() => expect(rows[0].values.name).toBe("A changed titleKept"));
  expect(writes.at(-1)?.updates?.[0]).toMatchObject({ expect: { name: "Another title" }, set: { name: "A changed titleKept" } });
});

it("does not overwrite a third change when Keep my value compared an earlier one", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: { body?: unknown }) => ReturnType<typeof client.PATCH>;
  const compared: unknown[] = [];
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: { body?: unknown }) => {
    const { updates: [update] } = options.body as { updates: { expect?: Record<string, unknown> }[] };
    const expected = update.expect?.name;
    compared.push(expected);
    return rows[0].values.name === expected ? patch(path, options) : ok({ status: "failed", items: [], error: { code: "cell_conflict", current: { name: rows[0].values.name } } });
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  rows[0].values.name = "First remote edit";
  await user.keyboard("Mine{Enter}");
  const conflict = within(await screen.findByRole("dialog", { name: wt("WriteStatus") }));
  await conflict.findByText("First remote edit");
  rows[0].values.name = "Second remote edit";
  await user.click(conflict.getByRole("button", { name: wt("KeepMine") }));
  const refused = within(await screen.findByRole("dialog", { name: wt("WriteStatus") }));
  await refused.findByText("Second remote edit");
  expect(compared).toEqual(["Dune", "First remote edit"]);
  expect(writes).toEqual([]);
  expect(rows[0].values.name).toBe("Second remote edit");
});

it("refuses deleting a range with an unresolved cell without moving the selection", async () => {
  const user = userEvent.setup();
  const { rows, deletions, writes, failNext } = setup();
  failNext(new TypeError("offline"));
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{F2}{Control>}a{/Control}Changed{Enter}");
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(screen.getByRole("gridcell", { name: "Amount · r1" }));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}{Shift>}{F10}{/Shift}");
  const deleteRows = formatMessage(wt("DeleteRows"), { count: 2 });
  await user.click(await screen.findByRole("menuitem", { name: deleteRows }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  expect((await screen.findByRole("alert")).textContent).toContain(`${wt("Row")} 1 · Name: ${wt("RangeWriteBlocked")}`);
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  await waitFor(() => expect(document.activeElement).toBe(proxy));
  expect(rows.map(row => row.rowID)).toEqual(["r1", "r2", "r3"]);
  expect(deletions).toEqual([]);
  expect(writes).toHaveLength(1);
  expect(proxy.getAttribute("aria-activedescendant")).toBe("table-cell-r2-amount");
  expect(screen.getByRole("gridcell", { name: "Amount · r2" }).getAttribute("aria-selected")).toBe("true");
  for (const row of ["r1", "r2"]) expect(screen.getByRole("gridcell", { name: `Amount · ${row}` }).getAttribute("aria-description")).toBe(wt("RangeSelected"));
  expect(screen.queryByRole("button", { name: deleteRows })).toBeNull();
});

it.each(["retry", "check"])("recovers the original bulk deletion from the grid after the targets disappear (%s)", async action => {
  const user = userEvent.setup();
  const { rows, cache, receiptLookups } = setup([
    { rowID: "r1", etag: "e1", values: { name: "Dune" } },
    { rowID: "r2", etag: "e2", values: { name: "Arrival" } },
    { rowID: "r3", etag: "e3", values: { name: "Later" } },
  ]);
  const post = vi.mocked(client.POST).getMockImplementation()! as (path: string, options: unknown) => Promise<never>;
  const sent: unknown[] = [];
  const keys: string[] = [];
  vi.mocked(client.POST).mockImplementation(async (path: string, options: { body: unknown; headers: Record<string, string> }) => {
    if (!path.endsWith("/rows/delete")) return post(path, options);
    sent.push(options.body);
    keys.push(options.headers["Idempotency-Key"]);
    if (sent.length === 1) { rows.splice(0, 2); throw new TypeError("lost reply"); }
    return ok({ status: "committed", requestID: keys[0], items: [] });
  });
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  const title = formatMessage(wt("DeleteRows"), { count: 2 });
  expect(screen.queryByRole("button", { name: title })).toBeNull();
  await user.keyboard("{Shift>}{F10}{/Shift}");
  await user.click(await screen.findByRole("menuitem", { name: title }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  await act(() => cache.invalidateQueries({ queryKey: ["table-core"] }));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: "Name · r1" })).toBeNull());
  const status = await screen.findByRole("alert");
  expect(status.textContent).toContain("Delete 2 rows?");
  expect(within(status).getAllByRole("listitem").map(item => item.textContent)).toEqual(["Dune · r1", "Arrival · r2"]);
  if (action === "retry") {
    await user.click(within(status).getByRole("button", { name: wt("Retry") }));
    const dialog = await screen.findByRole("dialog", { name: "Delete 2 rows?" });
    expect(within(dialog).getAllByRole("listitem").map(item => item.textContent)).toEqual(["Dune · r1", "Arrival · r2"]);
    await user.click(within(dialog).getByRole("button", { name: wt("Delete") }));
    expect(keys).toEqual([keys[0], keys[0]]);
    expect(sent).toEqual(Array(2).fill({ rows: [{ row: "r1", etag: "e1" }, { row: "r2", etag: "e2" }] }));
  } else {
    await user.click(within(status).getByRole("button", { name: wt("CheckReceipt") }));
    expect(receiptLookups).toEqual(keys);
    expect(sent).toHaveLength(1);
  }
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
});

it("does not resend an unresolved cell write when deleting a different row", async () => {
  const user = userEvent.setup();
  const { rows, deletions, writes, requestKeys, failNext } = setup();
  failNext(new TypeError("offline"));
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{F2}{Control>}a{/Control}Changed{Enter}");
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(screen.getByRole("button", { name: `${wt("RowMenu")} r2` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r1", "r3"]));
  expect(writes).toHaveLength(1);
  expect(requestKeys).toHaveLength(1);
  expect(deletions).toEqual([[{ row: "r2", etag: "e2" }]]);
});

it("retries an unknown row deletion with the original idempotency key and ETag", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const endpoint = "/api/v1/workspace/tables/{id}/rows/delete";
  const deletionCalls: { path: string; options: unknown }[] = [];
  const remove = vi.fn().mockRejectedValueOnce(new Error("offline")).mockImplementationOnce(async () => {
    rows.shift();
    return ok({ status: "committed", items: [{ rowID: "r1", action: "delete" }] });
  });
  const post = vi.mocked(client.POST).getMockImplementation()!;
  vi.mocked(client.POST).mockImplementation((path, options) => {
    if (path !== endpoint) return (post as (path: string, options: unknown) => Promise<unknown>)(path, options) as never;
    deletionCalls.push({ path, options });
    return remove() as never;
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = screen.getByRole("region", { name: wt("Details") });
  await within(peek).findByRole("button", { name: "Dune" });
  await user.click(within(peek).getByRole("button", { name: wt("RowMenu") }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  const confirm = async () => user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: wt("DeleteSingleRow") }));
  await confirm();
  const unknown = await within(peek).findByRole("alert");
  expect(unknown.textContent).toContain(wt("DeleteRowUnknown"));
  await user.click(within(unknown).getByRole("button", { name: wt("Retry") }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: "Name · r1" })).toBeNull());

  expect(deletionCalls).toHaveLength(2);
  expect(deletionCalls[0]).toMatchObject({ path: endpoint, options: expect.objectContaining({
    params: { path: { id: gridNode.id } }, headers: { "Idempotency-Key": expect.stringMatching(/\S/) },
    body: { rows: [{ row: "r1", etag: "e1" }] },
  }) });
  expect(deletionCalls[1]).toEqual(deletionCalls[0]);
});

it("keeps the grid closed after dismissing an incompatible Exact until a compatible read", async () => {
  chooseLocale("zh-Hans");
  const user = userEvent.setup();
  const { table, rows } = setup();
  const post = mockPost().getMockImplementation()!;
  let incompatible = true;
  mockPost().mockImplementation(async (path, options) => {
    const body = options.body as { includeMeta?: boolean; fields: string[] };
    if (path.endsWith("/query") && body.includeMeta && incompatible) return ok({
      kind: "exact", tableID: table.id, definitionETag: "other-definition", fields: fieldHeaders(table, body.fields), items: [{ row: rows[0] }],
    });
    return post(path, options);
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  await screen.findByText(workspaceText("ReadMismatch"), { exact: false });
  await user.click(screen.getByRole("button", { name: wt("Close") }));
  expect(screen.getByRole("alert").textContent).toContain(workspaceText("ReadMismatch"));
  expect(screen.queryByRole("grid")).toBeNull();
  expect(screen.queryByRole("button", { name: wt("NewRow") })).toBeNull();
  expect(vi.mocked(client.PATCH)).not.toHaveBeenCalled();
  expect(mockPost().mock.calls.filter(([path]) => !path.endsWith("/query") && !path.endsWith("/window"))).toEqual([]);
  incompatible = false;
  await user.click(screen.getByRole("button", { name: wt("Retry") }));
  await user.click(await screen.findByRole("button", { name: wt("NewRow") }));
  await waitFor(() => expect(rows.map(row => row.rowID)).toEqual(["r1", "r2", "r3", "r-new"]));
});

it("quarantines an unknown deletion across a mismatched view page but keeps its original receipt lookup", async () => {
  chooseLocale("zh-Hans");
  const user = userEvent.setup();
  const { table, rows, cache } = setup();
  const get = mockGet().getMockImplementation()!;
  const checked: string[] = [];
  mockGet().mockImplementation(async (path, options) => {
    if (path.endsWith("/{vid}")) return ok({ ...table.defaultView, isDefault: false, viewETag: "v1", queryRev: "fq1", view: { ...table.defaultView.view, id: "follow", name: "Follow-up" } });
    if (path.endsWith("/writes/{requestID}")) {
      const { requestID } = (options as { params: { path: { requestID: string } } }).params.path;
      checked.push(requestID);
      return ok({ status: "failed", requestID, items: [], error: { message: "Original delete refused" } });
    }
    return get(path, options);
  });
  const post = mockPost().getMockImplementation()!;
  const deleteKeys: string[] = [];
  let incompatible = false;
  mockPost().mockImplementation(async (path, options) => {
    const { body, headers } = options as { body: { rows?: string[]; fields: string[]; view?: string }; headers: Record<string, string> };
    if (path.endsWith("/delete")) {
      deleteKeys.push(headers["Idempotency-Key"]);
      throw new TypeError("response lost");
    }
    if (body.view === "follow") {
      const row = rows.find(item => item.rowID === "r3")!;
      return windowReply(table, body.fields, [{ rowID: row.rowID, etag: row.etag, values: Object.fromEntries(Object.entries(row.values).filter(([key]) => body.fields.includes(key))) }], { viewID: "follow", viewETag: "v1", queryRev: "fq1", total: 1 });
    }
    if (incompatible && !body.rows) return windowReply(table, body.fields, [], { viewID: "default", viewETag: "other-view-version", queryRev: "other-query-version", total: 0 });
    return post(path, options);
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: `${wt("RowMenu")} r1` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("DeleteRow") }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Delete") }));
  const unknown = () => screen.queryAllByRole("alert").find(alert => alert.textContent?.includes(wt("DeleteRowUnknown")));
  await waitFor(() => expect(unknown()).toBeTruthy());
  expect(within(unknown()!).getByRole("button", { name: wt("Retry") })).toBeTruthy();
  incompatible = true;
  await refreshRows(cache);
  await screen.findByText(workspaceText("ReadMismatch"), { exact: false });
  await waitFor(() => expect(within(unknown()!).queryByRole("button", { name: wt("Retry") })).toBeNull());
  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await screen.findByText("Later");
  expect(screen.getByRole("tab", { name: "Follow-up", selected: true })).toBeTruthy();
  expect(screen.queryByRole("gridcell", { name: "Name · r1" })).toBeNull();
  expect(screen.getByRole("gridcell", { name: "Name · r3" }).getAttribute("aria-selected")).toBe("false");
  expect(within(unknown()!).queryByRole("button", { name: wt("Retry") })).toBeNull();
  await user.click(within(unknown()!).getByRole("button", { name: wt("CheckReceipt") }));
  await waitFor(() => expect(unknown()).toBeUndefined());
  expect(await screen.findByText("Original delete refused")).toBeTruthy();
  expect(deleteKeys).toEqual([expect.any(String)]);
  expect(checked).toEqual(deleteKeys);
  expect(rows.map(row => row.rowID)).toEqual(["r1", "r2", "r3"]);
});

it.each(["return", "tab", "click-away"] as const)("keeps a failed cell write reachable by mark, click, and keyboard after %s commit", async commitPath => {
  const user = userEvent.setup();
  const { rows, writes, requestKeys, failNext } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  const other = screen.getByRole("gridcell", { name: "Amount · r2" });
  failNext(new TypeError("service stopped"));
  await user.dblClick(title);
  const editor = screen.getByRole("textbox", { name: "Name" });
  await user.clear(editor);
  await user.type(editor, `Draft ${commitPath}`);
  if (commitPath === "return") await user.keyboard("{Enter}");
  else if (commitPath === "tab") await user.keyboard("{Tab}");
  else await user.click(other);

  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(title.textContent).toContain(`Draft ${commitPath}`);
  const mark = within(title).getByRole("button", { name: wt("NotSaved") });
  expect(mark).toBeTruthy();

  await user.click(other);
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("WriteStatus") })).toBeNull());
  await user.click(mark);
  const viaMark = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(viaMark).getByRole("button", { name: wt("Retry") })).toBeTruthy();
  expect(within(viaMark).getByRole("button", { name: wt("DiscardShort") })).toBeTruthy();

  await user.click(other);
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("WriteStatus") })).toBeNull());
  await user.click(title);
  const viaCell = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(viaCell).getByRole("button", { name: wt("Retry") })).toBeTruthy();

  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog", { name: wt("WriteStatus") })).toBeNull());
  await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("{ArrowUp}");
  const viaKeyboard = await screen.findByRole("dialog", { name: wt("WriteStatus") });

  await user.click(within(viaKeyboard).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe(`Draft ${commitPath}`));
  await waitFor(() => expect(within(title).queryByRole("button", { name: wt("NotSaved") })).toBeNull());
  expect(writes).toHaveLength(2);
  expect(requestKeys[0]).toBe(requestKeys[1]);

  failNext(new TypeError("service stopped"));
  await user.dblClick(title);
  const second = screen.getByRole("textbox", { name: "Name" });
  await user.clear(second);
  await user.type(second, "Will discard");
  await user.click(other);
  const discardDialog = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(discardDialog).getByRole("button", { name: wt("DiscardShort") }));
  await waitFor(() => expect(title.textContent).toContain(`Draft ${commitPath}`));
  expect(title.textContent).not.toContain("Will discard");
  expect(rows[0].values.name).toBe(`Draft ${commitPath}`);
  expect(writes).toHaveLength(3);
});

it("keeps a failed cell draft and Retry reachable across a failed focus refresh", async () => {
  const user = userEvent.setup();
  const { rows, requestKeys, failNext, cache } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  const other = screen.getByRole("gridcell", { name: "Amount · r2" });
  failNext(new TypeError("service stopped"));
  await user.dblClick(title);
  const editor = screen.getByRole("textbox", { name: "Name" });
  await user.clear(editor);
  await user.type(editor, "Survives outage refresh");
  await user.click(other);
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(other);

  const post = mockPost().getMockImplementation()!;
  let outage = true;
  mockPost().mockImplementation(async (path, options) => {
    if (outage) throw new TypeError("service stopped");
    return post(path, options);
  });
  await refreshRows(cache);
  await screen.findByRole("alert");
  expect(screen.getByRole("grid")).toBeTruthy();
  expect(title.textContent).toContain("Survives outage refresh");

  outage = false;
  await user.click(within(title).getByRole("button", { name: wt("NotSaved") }));
  const popover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(popover).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe("Survives outage refresh"));
  expect(requestKeys[0]).toBe(requestKeys[1]);
});

it("suppresses the properties-changed banner for own edits and clears it after Refresh", async () => {
  const user = userEvent.setup();
  const { table, cache } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task" } }], false, undefined, current => {
    current.fields = [
      current.fields[0],
      { ...current.fields[1], id: "status", name: "Status", kind: "select", config: { options: [{ id: "opt_a", name: "Alpha", color: "blue" }] }, optionsPage: { offset: 0, total: 1, complete: true } },
    ];
    current.defaultView.view.fieldOrder = ["name", "status"];
  });
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: unknown) => ReturnType<typeof client.PATCH>;
  vi.spyOn(client, "PATCH").mockImplementation(async (path: string, options: unknown) => {
    const body = (options as { body?: { createOptions?: boolean; name?: string } }).body;
    if (path.includes("/fields/") && body?.name) {
      const field = table.fields.find(item => item.id === "status")!;
      field.name = body.name;
    }
    const response = await patch(path, options);
    if (body?.createOptions) table.definitionETag = "d2";
    return response;
  });

  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("AuditCustom{Enter}");
  await waitFor(() => expect(table.definitionETag).toBe("d2"));
  expect(screen.queryByText(wt("PropertiesChangedElsewhere"))).toBeNull();

  await user.click(screen.getByRole("button", { name: /^Status/ }));
  const renameInput = await screen.findByRole("textbox", { name: wt("PropertyName") });
  await user.clear(renameInput);
  await user.type(renameInput, "Stage{Enter}");
  await screen.findByRole("button", { name: /^Stage/ });
  expect(screen.queryByText(wt("PropertiesChangedElsewhere"))).toBeNull();

  table.definitionETag = "d99";
  cache.setQueryData(["table-core", table.id, "table"], structuredClone(table));
  const banner = await screen.findByText(wt("PropertiesChangedElsewhere"));
  expect(banner).toBeTruthy();
  await user.click(within(banner.closest('[role="status"]')!).getByRole("button", { name: wt("Refresh") }));
  await waitFor(() => expect(screen.queryByText(wt("PropertiesChangedElsewhere"))).toBeNull());
});

it("scopes multi-row cell_conflict to the reported row and preserves sibling drafts on Use current and Discard", async () => {
  const user = userEvent.setup();
  const initial: Row[] = [
    { rowID: "r1", etag: "e1", values: { name: "A1", amount: 1 } },
    { rowID: "r2", etag: "e2", values: { name: "A2", amount: 2 } },
    { rowID: "r3", etag: "e3", values: { name: "A3", amount: 3 } },
  ];
  const { writes, returnNext } = setup(initial);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  returnNext({
    status: "failed",
    items: [],
    error: { code: "cell_conflict", message: "Observed cells differ", rowID: "r1", current: { name: "Remote R1" } },
  });
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), {
    clipboardData: { getData: () => "New1\t10\nNew2\t20\nNew3\t30" },
  });
  const conflictPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(conflictPopover).getByText("Remote R1")).toBeTruthy();

  const r1Name = screen.getByRole("gridcell", { name: "Name · r1" });
  const r1Amount = screen.getByRole("gridcell", { name: "Amount · r1" });
  const r2Name = screen.getByRole("gridcell", { name: "Name · r2" });
  const r2Amount = screen.getByRole("gridcell", { name: "Amount · r2" });
  const r3Name = screen.getByRole("gridcell", { name: "Name · r3" });
  const r3Amount = screen.getByRole("gridcell", { name: "Amount · r3" });
  expect(r1Name.className).toContain("after:bg-warning");
  expect(r1Amount.className).toContain("ring-destructive");
  expect(r2Name.className).toContain("ring-destructive");
  expect(r2Name.className).not.toContain("after:bg-warning");
  expect(r3Name.className).not.toContain("after:bg-warning");

  await user.click(within(conflictPopover).getByRole("button", { name: wt("UseCurrent") }));
  await waitFor(() => expect(r1Name.textContent).toContain("Remote R1"));
  expect(r1Amount.textContent).toContain("10");
  expect(r2Name.textContent).toContain("New2");
  expect(r2Amount.textContent).toContain("20");
  expect(r3Name.textContent).toContain("New3");
  expect(r3Amount.textContent).toContain("30");

  await user.click(r2Name);
  const rejectedPopover = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(rejectedPopover).queryByText("Remote R1")).toBeNull();
  await user.click(within(rejectedPopover).getByRole("button", { name: wt("Discard") }));
  await waitFor(() => expect(r2Name.textContent).toContain("A2"));
  expect(r2Amount.textContent).toContain("20");
  expect(r3Name.textContent).toContain("New3");
  expect(r3Amount.textContent).toContain("30");
  expect(writes).toHaveLength(1);
});

it("resends only remaining non-discarded cells with updated expect on Keep mine after partial discard", async () => {
  const user = userEvent.setup();
  const initial: Row[] = [
    { rowID: "r1", etag: "e1", values: { name: "A1", amount: 1 } },
    { rowID: "r2", etag: "e2", values: { name: "A2", amount: 2 } },
  ];
  const { rows, writes, returnNext } = setup(initial);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  returnNext({
    status: "failed",
    items: [],
    error: { code: "cell_conflict", message: "Observed cells differ", rowID: "r1", current: { name: "Remote R1" } },
  });
  fireEvent.paste(screen.getByRole("textbox", { name: wt("TableSelectionProxy") }), {
    clipboardData: { getData: () => "Mine1\t10\nMine2\t20" },
  });
  await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.keyboard("{Escape}");

  await user.click(screen.getByRole("gridcell", { name: "Amount · r2" }));
  const rejected = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(rejected).getByRole("button", { name: wt("Discard") }));

  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  const conflict = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  await user.click(within(conflict).getByRole("button", { name: wt("KeepMine") }));
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1].updates).toEqual([
    { row: "r1", set: { name: "Mine1", amount: 10 }, expect: { name: "Remote R1", amount: 1 } },
    { row: "r2", set: { name: "Mine2" }, expect: { name: "A2" } },
  ]);
  expect(rows[0].values).toEqual({ name: "Mine1", amount: 10 });
  expect(rows[1].values).toEqual({ name: "Mine2", amount: 2 });
});
