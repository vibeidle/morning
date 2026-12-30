import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { focusManager } from "@tanstack/react-query";
import { expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/workspace";
import type { Row } from "@/lib/workspace-rows";
import {
  handbook,
  holdNextPeekRead,
  mockGet,
  ok,
  people,
  refreshRows,
  registerGridTestHooks,
  setup,
  withKinds,
} from "./__fixtures__/grid-test-helpers";

registerGridTestHooks();

it("preserves the original on Enter and commits appended text with Tab", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const first = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(first);
  await user.keyboard("{Enter} Messiah{Tab}");
  await waitFor(() => expect(rows[0].values.name).toBe("Dune Messiah"));
  expect(screen.getByRole("gridcell", { name: "Amount · r1" }).getAttribute("aria-selected")).toBe("true");
});

it("discards Escape without writing", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard("X{Escape}");
  expect(rows[0].values.name).toBe("Dune");
  expect(writes).toHaveLength(0);
  expect(document.activeElement?.getAttribute("aria-label")).toBe(wt("TableSelectionProxy"));
});

it("moves three cells with Tab without focusing the row action", async () => {
  const user = userEvent.setup();
  const openRow = vi.fn();
  setup(undefined, false, openRow);
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard("{Tab}");
  await user.keyboard("{Tab}");
  await user.keyboard("{Tab}");
  expect(screen.getByRole("gridcell", { name: "Name · r2" }).getAttribute("aria-selected")).toBe("true");
  expect(document.activeElement?.getAttribute("aria-label")).toBe(wt("TableSelectionProxy"));
  expect(openRow).not.toHaveBeenCalled();
});

it("keeps an invalid number in the editor and sends no write", async () => {
  const user = userEvent.setup();
  const { writes } = setup();
  await user.click(await screen.findByRole("gridcell", { name: "Amount · r1" }));
  await user.keyboard("12x{Enter}");
  expect(writes).toHaveLength(0);
  expect((await screen.findByRole("alert")).textContent).toBe(wt("InvalidNumber"));
  act(() => chooseLocale("zh-Hans"));
  await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(wt("InvalidNumber")));
  expect(writes).toHaveLength(0);
  expect((screen.getByRole("textbox", { name: "Amount" }) as HTMLInputElement).value).toBe("12x");
});

it("selects the last row's last cell with Meta+End", async () => {
  const user = userEvent.setup();
  setup();
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Meta>}{End}{/Meta}");
  const destination = screen.getByRole("gridcell", { name: "Score · r3", selected: true });
  expect(destination.textContent).toContain("0.1");
});

it("keeps a pending cell draft on its row after the number sort moves it", async () => {
  const user = userEvent.setup();
  const { failNext, writes, rows } = setup();
  failNext(new TypeError("network down"));
  await user.click(await screen.findByText("Dune"));
  await user.keyboard("{Enter}!{Enter}");
  const status = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(within(status).getByText(wt("UnknownCellWrite"))).toBeTruthy();
  await user.keyboard("{Escape}");
  await user.click(screen.getByRole("button", { name: /^(Sort|排序)$/ }));
  await user.click(within(screen.getByRole("dialog")).getByRole("combobox"));
  await user.click(await screen.findByRole("option", { name: "Amount" }));
  const titles = () => screen.getAllByRole("gridcell", { name: /^Name ·/ }).map(cell => cell.querySelector("[data-cell-value]")?.textContent);
  await waitFor(() => expect(titles()).toEqual(["Later", "", "Dune!"]));
  expect(writes.filter(write => write.updates).flatMap(write => write.updates)).toMatchObject([{ row: "r1", set: { name: "Dune!" } }]);
  expect(rows[0].values.name).toBe("Dune");
  expect(screen.getByRole("gridcell", { name: "Name · r1" }).getAttribute("title")).toBe(wt("WriteFailed"));
});

it("keeps rows at 34px while editing", async () => {
  const user = userEvent.setup();
  setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  expect(title.closest("tr")?.style.height).toBe("34px");
  await user.dblClick(title);
  expect(screen.getByRole("textbox", { name: "Name" }).closest("tr")?.style.height).toBe("34px");
});

it("opens multiline grid text in a readable anchored editor and commits it once", async () => {
  const user = userEvent.setup();
  const original = "Long first line\nA second paragraph with exact spacing.";
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: original } }]);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Enter}");
  const editor = await screen.findByRole("textbox", { name: "Name" });
  const panel = editor.closest("[role=dialog]") as HTMLElement;
  expect(panel).toBeTruthy();
  expect(within(panel).getByText("Shift+Enter for a new line · Esc to cancel")).toBeTruthy();
  expect(panel.textContent).toContain("Ctrl ↵ Done");
  await user.clear(editor);
  await user.type(editor, "Long first line\nA second paragraph with exact spacing.\nFinal paragraph");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[0].values.name).toBe("Long first line\nA second paragraph with exact spacing.\nFinal paragraph"));
  expect(writes.filter(write => write.updates)).toHaveLength(1);
});

it.each([
  ["en", "Shift+Enter for a new line · Esc to cancel", "Ctrl ↵ Done"],
  ["zh-Hans", "Shift+Enter 换行 · Esc 取消", "Ctrl ↵ 完成"],
] as const)("shows the long-text editor footer in %s and Esc cancels without writing", async (locale, hint, done) => {
  chooseLocale(locale);
  const user = userEvent.setup();
  const original = "Line one\nLine two";
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: original } }]);
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Enter}");
  const editor = await screen.findByRole("textbox", { name: "Name" });
  const panel = editor.closest("[role=dialog]") as HTMLElement;
  expect(within(panel).getByText(hint)).toBeTruthy();
  expect(panel.textContent).toContain(done);
  await user.type(editor, " changed");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull());
  expect(rows[0].values.name).toBe(original);
  expect(writes.filter(write => write.updates)).toHaveLength(0);
});

it.each([
  ["en", "No rows yet. Press Shift+Enter or click + Add record to add the first one."],
  ["zh-Hans", "还没有行。按 Shift+Enter 或点“添加记录”添加第一行。"],
] as const)("explains how to add the first row of an empty table in %s", async (locale, sentence) => {
  chooseLocale(locale);
  setup([]);
  expect(await screen.findByText(sentence)).toBeTruthy();
});

it("composes IME text into the active editor and commits it", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r2" });
  fireEvent.click(title);
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  fireEvent.compositionStart(proxy);
  fireEvent.compositionEnd(proxy, { data: "沙丘" });
  expect((screen.getByRole("textbox", { name: "Name" }) as HTMLInputElement).value).toBe("沙丘");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[1].values.name).toBe("沙丘"));
});

it("refetches a changed row without replacing another row's pending draft", async () => {
  const user = userEvent.setup();
  const { rows, cache } = setup();
  let finish!: (result: never) => void;
  vi.spyOn(client, "PATCH").mockImplementation(() => new Promise(resolve => { finish = resolve as typeof finish; }) as never);
  const title = await screen.findByRole("gridcell", { name: "Name · r3" });
  await user.click(title);
  await user.keyboard("My draft{Enter}");
  expect(finish).toBeTypeOf("function");

  rows[0].values.name = "Changed elsewhere";
  await refreshRows(cache);
  await waitFor(() => expect(screen.getByRole("gridcell", { name: "Name · r1" }).querySelector("[data-cell-value]")?.textContent).toBe("Changed elsewhere"));
  expect(title.querySelector("[data-cell-value]")?.textContent).toBe("My draft");
  finish(ok({ status: "committed", items: [] }));
});

it("does not move a fresh editor back to a rejected write after a row refresh", async () => {
  const user = userEvent.setup();
  const { rows, writes, cache } = setup();
  let finish!: (receipt: never) => void;
  vi.mocked(client.PATCH).mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }));
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("First draft{Enter}");
  rows[1].values.name = "Refreshed peer";
  await refreshRows(cache);
  const peer = await screen.findByRole("gridcell", { name: "Name · r2" });
  await within(peer).findByText("Refreshed peer");
  await user.click(peer);
  await user.keyboard("Current draft");
  await act(async () => finish(ok({ status: "failed", items: [], error: { code: "invalid_value", message: "First edit was refused" } })));
  expect((within(peer).getByRole("textbox", { name: "Name" }) as HTMLInputElement).value).toBe("Current draft");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[1].values.name).toBe("Current draft"));
  expect(writes[0].updates).toEqual([{ row: "r2", set: { name: "Current draft" }, expect: { name: "Refreshed peer" } }]);
});

it("opens row details from the title and the same row menu from keyboard and mouse", async () => {
  const user = userEvent.setup();
  const openRow = vi.fn();
  setup([
    { rowID: "r1", etag: "e1", values: { name: "星澜科技 001", amount: 15 } },
    { rowID: "r2", etag: "e2", values: { name: "Northwind Studio 002", amount: 3 } },
  ], false, openRow);
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard(" ");
  const peek = await screen.findByRole("region", { name: wt("Details") });
  expect(within(peek).getByRole("button", { name: "星澜科技 001" })).toBeTruthy();
  expect(within(peek).getByText("Amount")).toBeTruthy();
  expect(within(peek).queryByRole("button", { name: /save/i })).toBeNull();
  await user.keyboard("{Meta>}{ArrowDown}{/Meta}");
  expect(await within(peek).findByRole("button", { name: "Northwind Studio 002" })).toBeTruthy();
  expect(within(peek).queryByRole("button", { name: "星澜科技 001" })).toBeNull();
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());
  expect(screen.getByRole("gridcell", { name: "Name · r2" }).getAttribute("aria-selected")).toBe("true");
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("textbox", { name: wt("TableSelectionProxy") })));
  await user.keyboard(" ");
  await screen.findByRole("region", { name: wt("Details") });
  await user.click(screen.getByRole("button", { name: wt("FullPage") }));
  expect(openRow).toHaveBeenCalledWith("r2");
  await user.click(title);
  await user.keyboard("{Shift>}{F10}{/Shift}");
  expect(await screen.findByRole("menuitem", { name: wt("Below") })).toBeTruthy();
  await user.keyboard("{Escape}");
  fireEvent.contextMenu(title);
  expect(await screen.findByRole("menuitem", { name: wt("Below") })).toBeTruthy();
});

it("saves a late-row number with the exact original token after a peek refresh", async () => {
  const user = userEvent.setup();
  const rawNumber = (source: string) => (JSON as JSON & { rawJSON: (text: string) => unknown }).rawJSON(source);
  const { rows } = setup([
    { rowID: "first", etag: "e1", values: { name: "First row", amount: 1000, score: 0.1 } },
    { rowID: "late", etag: "e2", values: { name: "Late row", amount: rawNumber("12345678901234567889"), score: 0.1 } },
  ], false, undefined, undefined, false, undefined, 1);
  const amount = await screen.findByRole("gridcell", { name: "Amount · first" });
  await within(amount).findByText("1,000");
  const title = await screen.findByRole("gridcell", { name: "Name · late" });
  await within(title).findByText("Late row");
  await user.click(title);
  await user.keyboard(" ");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek.findByRole("button", { name: "12345678901234567889" });

  rows[1] = { ...rows[1], etag: "e3", values: { ...rows[1].values, amount: rawNumber("12345678901234567890") } };
  await act(async () => { focusManager.setFocused(false); focusManager.setFocused(true); });
  await user.click(await peek.findByRole("button", { name: "12345678901234567890" }));
  const editor = peek.getByRole<HTMLInputElement>("textbox", { name: "Amount" });
  expect(editor.value).toBe("12345678901234567890");
  const outgoing: string[] = [];
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: unknown) => ReturnType<typeof client.PATCH>;
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: unknown) => {
    const body = (options as { body: { updates: unknown[] } }).body;
    outgoing.push(JSON.stringify(body.updates));
    return patch(path, options);
  });
  await user.clear(editor);
  await user.type(editor, "0.1{Enter}");
  await waitFor(() => expect(outgoing).toEqual(['[{"row":"late","set":{"amount":0.1},"expect":{"amount":12345678901234567890}}]']));
  expect(rows[1].values.amount).toBe(0.1);
});

it("writes a peek select edit through the cell writer without a save action", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup(undefined, false, undefined, table => {
    table.fields = [table.fields[0], { ...table.fields[1], id: "industry", name: "Industry", kind: "select", config: { options: [{ id: "technology", name: "Technology", color: "default" }, { id: "finance", name: "Finance", color: "blue" }] } }, table.fields[2]];
    table.defaultView.view.fieldOrder = ["name", "industry", "score"];
  });
  for (const row of rows) delete row.values.amount;
  rows[0].values.industry = "technology";
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const peek = await screen.findByRole("region", { name: wt("Details") });
  expect(within(peek).queryByRole("listbox")).toBeNull();
  await user.click(within(peek).getByRole("button", { name: "Technology" }));
  await user.keyboard("Finance{Enter}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toMatchObject([{ row: "r1", set: { industry: "finance" }, expect: { industry: "technology" } }]);
  await waitFor(() => expect(rows[0].values.industry).toBe("finance"));
  expect(await within(peek).findByRole("button", { name: "Finance" })).toBeTruthy();
  expect(screen.getByRole("gridcell", { name: "Industry · r1" }).textContent).toBe("Finance");
});

it("keeps the receipt value in the grid and peek when an older exact read completes", async () => {
  const user = userEvent.setup();
  const { returnNext } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard(" ");
  const peek = screen.getByRole("region", { name: wt("Details") });
  await within(peek).findByRole("button", { name: "Dune" });

  const read = holdNextPeekRead();
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  await waitFor(() => expect(read.started()).toBe(true));

  returnNext({ status: "committed", items: [{ rowID: "r1", etag: "e4", values: { name: "Arrakis" } }] });
  await user.click(within(peek).getByRole("button", { name: "Dune" }));
  await user.keyboard("New title{Enter}");
  await within(peek).findByRole("button", { name: "Arrakis" });
  expect(title.querySelector("[data-cell-value]")?.textContent).toBe("Arrakis");

  vi.useFakeTimers();
  await act(async () => {
    read.release();
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(title.querySelector("[data-cell-value]")?.textContent).toBe("Arrakis");
  expect(within(peek).getByRole("button", { name: /^(Arrakis|Dune)$/ }).textContent).toBe("Arrakis");
});

it("refetches a cold peek after its first exact read is cancelled by a receipt", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  let releasePatch!: () => void;
  let patchStarted = false;
  const patchBarrier = new Promise<void>(resolve => { releasePatch = resolve; });
  const patch = vi.mocked(client.PATCH);
  const originalPatch = patch.getMockImplementation()!;
  patch.mockImplementation(async (...args) => {
    const response = await originalPatch(...args);
    patchStarted = true;
    await patchBarrier;
    return response;
  });
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard("New title{Enter}");
  await waitFor(() => expect(patchStarted).toBe(true));
  expect(rows[0].values.name).toBe("New title");

  const read = holdNextPeekRead();
  await user.click(within(title).getByRole("button", { name: wt("Open"), hidden: true }));
  const peek = await screen.findByRole("region", { name: wt("Details") });
  await waitFor(() => expect(read.started()).toBe(true));

  await act(async () => releasePatch());
  expect(await within(peek).findByRole("button", { name: "New title" })).toBeTruthy();
  expect(within(peek).getByText("Amount")).toBeTruthy();
  expect(within(peek).getByRole("button", { name: "15" })).toBeTruthy();
  await act(async () => read.release());
  expect(within(peek).getByRole("button", { name: "New title" })).toBeTruthy();
});

it("sets a hidden missing property to null from About this value", async () => {
  const user = userEvent.setup();
  const { writes, rows } = setup(undefined, false, undefined, table => {
    table.fields.push({ ...table.fields[0], id: "note", name: "Note" });
    table.defaultView.view.fieldOrder.push("note");
    table.defaultView.view.hidden = ["note"];
  });
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const panel = await screen.findByRole("region", { name: wt("Details") });
  expect(within(panel).queryByText("Note", { exact: true })).toBeNull();
  await user.click(within(panel).getByRole("button", { name: wt("HiddenProperty") }));
  expect(within(panel).getByText("Note", { exact: true })).toBeTruthy();
  await user.click(within(panel).getByRole("button", { name: wt("RowMenu") }));
  await user.click(await screen.findByRole("menuitem", { name: wt("AboutValue") }));
  const about = await screen.findByRole("dialog", { name: wt("AboutValue") });
  await user.click(within(about).getByRole("combobox", { name: wt("Field") }));
  await user.click(await screen.findByRole("option", { name: "Note" }));
  expect(within(about).getByText(wt("MissingValue"))).toBeTruthy();
  await user.click(within(about).getByRole("button", { name: wt("SetNull") }));
  expect(await within(about).findByText(wt("ValueIsNull"))).toBeTruthy();
  await user.click(within(about).getByRole("button", { name: `${wt("Copy")} ${wt("PropertyID")}` }));
  expect(await navigator.clipboard.readText()).toBe("note");
  expect(writes[0].updates).toMatchObject([{ row: "r1", set: { note: null }, expectMissing: ["note"] }]);
  expect(rows[0].values.note).toBeNull();
});

it("keeps the first row's unresolved peek edit through another row's write and refocus, then retries its own request", async () => {
  const user = userEvent.setup();
  const { failNext, requestKeys, writes, rows } = setup();
  const createdAt = new Date().toISOString();
  rows[1].meta = { createdAt, createdBy: "local_admin", updatedAt: createdAt, updatedBy: "local_admin" };
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard(" ");
  const panel = await screen.findByRole("region", { name: wt("Details") });
  expect(within(panel).getByRole("button", { name: wt("PreviousRow") }).querySelector("svg")?.getAttribute("class")).toContain("lucide-arrow-up");
  expect(within(panel).getByRole("button", { name: wt("NextRow") }).querySelector("svg")?.getAttribute("class")).toContain("lucide-arrow-down");
  expect(panel.querySelector("h3")).toBeNull();
  await user.click(within(panel).getByRole("button", { name: "Dune" }));
  failNext(new Error("offline"));
  await user.keyboard("{End} draft{Enter}");
  const failure = await screen.findByRole("dialog", { name: wt("WriteStatus") });
  expect(screen.getAllByRole("dialog", { name: wt("WriteStatus") })).toHaveLength(1);
  expect(within(failure).getByText(wt("UnknownCellWrite"))).toBeTruthy();
  await user.keyboard("{Escape}");
  await user.click(within(panel).getByRole("button", { name: wt("NextRow") }));
  const unnamedCaption = await within(panel).findByRole("heading", { level: 3 });
  expect(unnamedCaption.textContent).toMatch(/^Orders · Today \d{2}:\d{2}$/);
  expect(unnamedCaption.className).toContain("text-xs");
  expect(unnamedCaption.className).toContain("text-muted-foreground");
  await user.click(await within(panel).findByRole("button", { name: wt("Untitled") }));
  await user.keyboard("Other row{Enter}");
  expect(await within(panel).findByRole("button", { name: "Other row" })).toBeTruthy();
  rows[0].values.name = "Readback without receipt";
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  await user.click(within(panel).getByRole("button", { name: wt("PreviousRow") }));
  await user.click(await within(panel).findByRole("button", { name: "Dune draft" }));
  await user.click(within(await screen.findByRole("dialog", { name: wt("WriteStatus") })).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe("Dune draft"));
  expect(requestKeys).toHaveLength(3);
  expect(requestKeys[2]).toBe(requestKeys[0]);
  expect(requestKeys[2]).not.toBe(requestKeys[1]);
  expect(writes[2]).toEqual(writes[0]);
});

it("keeps the same pending write through peek row buttons, closing and the grid while its receipt is checked", async () => {
  const user = userEvent.setup();
  const { rows, writes, requestKeys } = setup();
  let loseWrite!: () => void;
  vi.mocked(client.PATCH).mockImplementationOnce(() => new Promise((_resolve, reject) => {
    loseWrite = () => reject(new TypeError("write response lost"));
  }));
  const get = mockGet().getMockImplementation()!;
  let loseCheck!: () => void;
  const checked: string[] = [];
  mockGet().mockImplementation((path, options) => {
    if (!path.endsWith("/writes/{requestID}")) return get(path, options);
    checked.push((options as { params: { path: { requestID: string } } }).params.path.requestID);
    return new Promise((_resolve, reject) => { loseCheck = () => reject(new TypeError("receipt response lost")); });
  });
  const patch = vi.mocked(client.PATCH);
  const peek = () => within(screen.getByRole("region", { name: wt("Details") }));
  const reopen = async () => {
    await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
    await user.keyboard(" ");
  };
  await reopen();
  await user.click(await peek().findByRole("button", { name: "Dune" }));
  await user.keyboard(" draft{Enter}");
  expect(loseWrite).toBeTypeOf("function");
  await user.click(peek().getByRole("button", { name: wt("NextRow") }));
  await peek().findByRole("button", { name: wt("Untitled") });
  await user.click(peek().getByRole("button", { name: wt("PreviousRow") }));
  await peek().findByRole("button", { name: "Dune draft" });
  await act(async () => loseWrite());
  await user.click(peek().getByRole("button", { name: "Dune draft" }));
  const recovery = () => within(screen.getByRole("dialog", { name: wt("WriteStatus") }));
  await user.click(recovery().getByRole("button", { name: wt("CheckResult") }));
  expect(loseCheck).toBeTypeOf("function");
  await user.keyboard("{Escape}");
  await user.click(peek().getByRole("button", { name: wt("Close") }));
  await user.dblClick(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("Peer draft");
  await act(async () => loseCheck());
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveProperty("value", "Peer draft");
  await user.keyboard("{Escape}");
  expect(patch).toHaveBeenCalledTimes(1);
  expect(checked).toEqual([(patch.mock.calls[0][1] as { headers: Record<string, string> }).headers["Idempotency-Key"]]);
  await reopen();
  await user.click(await peek().findByRole("button", { name: "Dune draft" }));
  await user.click(recovery().getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(rows[0].values.name).toBe("Dune draft"));
  expect(requestKeys).toEqual(checked);
  expect(writes[0].updates).toEqual([{ row: "r1", set: { name: "Dune draft" }, expect: { name: "Dune" } }]);
});

it("moves to grid edges and pages, while edit arrows move the caret", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const active = () => screen.getAllByRole("gridcell").find(cell => cell.getAttribute("aria-selected") === "true")?.getAttribute("aria-label");
  await user.click(await screen.findByRole("gridcell", { name: "Name · r1" }));
  for (const [key, label] of [["{End}", "Score · r1"], ["{Home}", "Name · r1"], ["{Control>}{ArrowDown}{/Control}", "Name · r3"],
    ["{PageUp}", "Name · r2"], ["{Control>}{End}{/Control}", "Score · r3"], ["{Control>}{Home}{/Control}", "Name · r1"]]) {
    await user.keyboard(key);
    expect(active()).toBe(label);
  }
  await user.keyboard("{F2}{ArrowLeft}X{Control>}{Enter}{/Control}");
  await waitFor(() => expect(rows[0].values.name).toBe("DunXe"));
  expect(active()).toBe("Name · r1");
});

it.each(["peek", "full page"])("makes stored relation and Page link targets independently openable in the %s", async entry => {
  const user = userEvent.setup();
  setup(
    [{ rowID: "r1", etag: "e1", values: { name: "Plan", assignee: "row_otherxyz", brief: handbook.id } }],
    false, undefined, withKinds, false, entry === "full page" ? "r1" : undefined, undefined,
    { rows: { row_otherxyz: { tableID: "people", title: "Ada" } }, files: { [handbook.id]: { path: handbook.path, kind: "document" } } },
  );
  if (entry === "peek") {
    await user.click(await screen.findByText("Plan"));
    await user.keyboard(" ");
  }
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  expect((await peek.findByRole("link", { name: "Ada" })).getAttribute("href")).toBe("/workspace?nodeID=people&row=row_otherxyz");
  expect(peek.getByRole("link", { name: "Design handbook" }).getAttribute("href")).toBe(`/workspace?nodeID=${handbook.id}`);
  expect(peek.getByRole("button", { name: `${wt("Edit")} Assignee` })).toBeTruthy();
});

it("preserves the order and duplicate relation occurrences when removing one chip by position", async () => {
  const user = userEvent.setup();
  const original = ["row_firstabc", "row_lin", "row_firstabc", "row_otherxyz"];
  const { rows, writes } = setup(
    [{ rowID: "r1", etag: "e1", values: { name: "Plan", assignee: original } }],
    false, undefined, table => {
      withKinds(table);
      table.fields.find(field => field.id === "assignee")!.config.multiple = true;
    }, false, undefined, undefined,
    { rows: Object.fromEntries(people.map(row => [row.rowID, { tableID: "people", title: row.values.name }])) },
  );
  await user.click(await screen.findByText("Plan"));
  await user.keyboard(" ");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  const edit = await peek.findByRole("button", { name: `${wt("Edit")} Assignee` });
  expect(peek.getAllByRole("link", { name: "Ada" })).toHaveLength(3);
  await user.click(edit);
  const picker = within(await screen.findByRole("dialog", { name: "Assignee" }));
  const occurrences = picker.getAllByRole("button", { name: `${wt("Remove")} Ada` });
  expect(occurrences).toHaveLength(3);
  await user.click(occurrences[0]);
  await user.tab();
  if (!writes.length) fireEvent.keyDown(picker.getByRole("combobox"), { key: "Tab" });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toEqual([{ row: "r1", expect: { assignee: original }, set: { assignee: ["row_lin", "row_firstabc", "row_otherxyz"] } }]);
  expect(rows[0].values.assignee).toEqual(["row_lin", "row_firstabc", "row_otherxyz"]);
});

it("shows multiline text literally, auto-saves dirty Escape in peek, and commits on Enter", async () => {
  const user = userEvent.setup();
  const original = "# Notes\r\n- one\r\n- two";
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: original } }]);
  const title = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(title);
  await user.keyboard(" ");
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  const reader = await peek.findByRole("button", { name: /# Notes/ });
  expect(reader.textContent).toBe(original);
  expect(reader.querySelector("h1, ul")).toBeNull();
  await user.click(reader);
  const editor = peek.getByRole("textbox", { name: "Name" });
  expect(editor).toHaveProperty("value", "# Notes\n- one\n- two");
  await user.keyboard("{Escape}");
  expect(writes).toEqual([]);
  expect(rows[0].values.name).toBe(original);
  await user.click(await peek.findByRole("button", { name: /# Notes/ }));
  await user.keyboard("{Shift>}{Enter}{/Shift}- three");
  expect(writes).toEqual([]);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].updates).toEqual([{ row: "r1", expect: { name: original }, set: { name: `${original}\n- three` } }]);
  expect((await peek.findByRole("button", { name: /three/ })).textContent).toBe(`${original}\n- three`);
  await user.click(await peek.findByRole("button", { name: /three/ }));
  await user.keyboard("{Shift>}{Enter}{/Shift}- four{Enter}");
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1].updates).toEqual([{ row: "r1", expect: { name: `${original}\n- three` }, set: { name: `${original}\n- three\n- four` } }]);
  expect((await peek.findByRole("button", { name: /four/ })).textContent).toBe(`${original}\n- three\n- four`);
});

it.each(["peek", "full page"])("shows restrained updated-at timestamp without raw key IDs in %s", async entry => {
  const user = userEvent.setup();
  const meta = { createdAt: "2026-11-01T00:00:00Z", createdBy: "key_creator", updatedAt: "2026-11-02T00:00:00Z", updatedBy: "key_writer" };
  setup([{ rowID: "r1", etag: "e1", values: { name: "Plan" }, meta }], false, undefined, undefined, false, entry === "full page" ? "r1" : undefined, undefined, { principals: { key_writer: { name: "Ada" } } });
  if (entry === "peek") {
    await user.click(await screen.findByText("Plan"));
    await user.keyboard(" ");
  }
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  const attribution = await peek.findByText(/Updated|更新于/);
  expect(attribution.querySelector("time")?.getAttribute("datetime")).toBe(meta.updatedAt);
  expect(attribution.querySelector("time")?.getAttribute("title")).toBe(meta.updatedAt);
  expect(peek.queryByText(meta.createdBy)).toBeNull();
  expect(peek.queryByText(meta.updatedBy)).toBeNull();
  expect(peek.queryByText(/MORNING_ADMIN_KEY/)).toBeNull();
  expect(mockGet()).not.toHaveBeenCalledWith("/api/v1/apikeys/{apiKeyID}", expect.anything());
});

it("keeps cell values visible while date, relation, file and audit floating editors are open", async () => {
  const user = userEvent.setup();
  const initial: Row[] = [{
    rowID: "r1",
    etag: "e1",
    values: { name: "Task", due: "2026-03-15", owner: "row_lin", doc: handbook.id, created: "2026-01-02T03:04:00Z" },
  }];
  setup(initial, false, undefined, current => {
    current.fields = [
      current.fields[0],
      { ...current.fields[1], id: "due", name: "Due", kind: "date", config: {} },
      { ...current.fields[1], id: "owner", name: "Owner", kind: "relation", config: { table: "people" } },
      { ...current.fields[1], id: "doc", name: "Doc", kind: "file", config: {} },
      { ...current.fields[1], id: "created", name: "Created", kind: "createdAt", writable: false, config: {} },
    ];
    current.defaultView.view.fieldOrder = ["name", "due", "owner", "doc", "created"];
  }, false, undefined, undefined, {
    rows: { row_lin: { tableID: "people", title: "林晓" } },
    files: { [handbook.id]: { path: handbook.path, kind: "document" } },
  });

  const dueCell = await screen.findByRole("gridcell", { name: "Due · r1" });
  expect(dueCell.textContent).toContain("15 Mar 2026");
  await user.click(dueCell);
  await user.keyboard("{Enter}");
  await screen.findByRole("dialog", { name: "Due" });
  expect(dueCell.textContent).toContain("15 Mar 2026");
  await user.keyboard("{Escape}");

  const ownerCell = screen.getByRole("gridcell", { name: "Owner · r1" });
  expect(ownerCell.textContent).toContain("林晓");
  await user.click(ownerCell);
  await user.keyboard("{Enter}");
  await screen.findByRole("dialog", { name: "Owner" });
  expect(ownerCell.textContent).toContain("林晓");
  await user.keyboard("{Escape}");

  const docCell = screen.getByRole("gridcell", { name: "Doc · r1" });
  expect(docCell.textContent).toContain("Design handbook");
  await user.click(docCell);
  await user.keyboard("{Enter}");
  await screen.findByRole("dialog", { name: wt("PageLinkProperty") });
  expect(docCell.textContent).toContain("Design handbook");
  await user.keyboard("{Escape}");

  const createdCell = screen.getByRole("gridcell", { name: "Created · r1" });
  expect(createdCell.textContent).toContain("2 Jan 2026 03:04");
  await user.click(createdCell);
  await user.keyboard("{Enter}");
  await screen.findByRole("dialog", { name: "Created" });
  expect(createdCell.textContent).toContain("2 Jan 2026 03:04");
});

it("anchors inline number validation beside the cell with destructive ring without duplicating it in the footer", async () => {
  const user = userEvent.setup();
  setup();
  const amountCell = await screen.findByRole("gridcell", { name: "Amount · r1" });
  await user.click(amountCell);
  await user.keyboard("12x{Enter}");
  const alerts = await screen.findAllByRole("alert");
  expect(alerts).toHaveLength(1);
  expect(alerts[0].textContent).toBe(wt("InvalidNumber"));
  const input = screen.getByRole("textbox", { name: "Amount" });
  expect(input.getAttribute("aria-describedby")).toBe(alerts[0].id);
  expect(amountCell.className).toContain("var(--destructive)");
  expect(amountCell.closest("tr")?.getAttribute("style")).toContain("height: 34px");
});

it("preserves navigated Side Peek row in the origin column on close and falls back if filtered out", async () => {
  const user = userEvent.setup();
  const { rows, cache } = setup([
    { rowID: "r1", etag: "e1", values: { name: "Alpha", amount: 10, score: 0.5 } },
    { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 20, score: 0.2 } },
    { rowID: "r3", etag: "e3", values: { name: "Gamma", amount: 30, score: 0.1 } },
  ], false, undefined, table => {
    table.defaultView.view.filter = { field: "amount", op: "gt", value: 5 };
  });
  await user.click(await screen.findByRole("gridcell", { name: "Amount · r1" }));
  fireEvent.contextMenu(screen.getByRole("gridcell", { name: "Amount · r1" }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Details") }));
  const peek = within(await screen.findByRole("region", { name: wt("Details") }));
  await peek.findByRole("button", { name: "Alpha" });
  await user.click(peek.getByRole("button", { name: wt("NextRow") }));
  await peek.findByRole("button", { name: "Beta" });
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());
  expect(screen.getByRole("gridcell", { name: "Amount · r2" }).getAttribute("aria-selected")).toBe("true");

  fireEvent.contextMenu(screen.getByRole("gridcell", { name: "Amount · r2" }));
  await user.click(await screen.findByRole("menuitem", { name: wt("Details") }));
  await screen.findByRole("region", { name: wt("Details") });
  rows[1].values.amount = 1;
  await act(() => cache.invalidateQueries({ queryKey: ["table-core"] }));
  await waitFor(() => expect(screen.queryByRole("gridcell", { name: "Name · r2" })).toBeNull());
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("region", { name: wt("Details") })).toBeNull());
  const proxy = screen.getByRole("textbox", { name: wt("TableSelectionProxy") });
  expect(proxy.getAttribute("aria-activedescendant")).not.toBe("table-cell-r2-amount");
  expect(screen.getByRole("gridcell", { name: "Amount · r1" }).getAttribute("aria-selected")).toBe("true");
});

it("starts editing from non-keydown proxy input without duplicating characters and clears proxy value", async () => {
  const user = userEvent.setup();
  const { rows } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r2" });
  await user.click(title);
  const proxy = screen.getByRole<HTMLTextAreaElement>("textbox", { name: wt("TableSelectionProxy") });
  fireEvent.input(proxy, { target: { value: "Dictated" } });
  expect(proxy.value).toBe("");
  const editor = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Name" });
  expect(editor.value).toBe("Dictated");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[1].values.name).toBe("Dictated"));
});
