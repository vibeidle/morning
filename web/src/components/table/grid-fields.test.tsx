import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { tableText as wt, wt as workspaceText } from "@/locales/workspace";
import { tableFixture } from "@/test/row-fixtures";
import type { FieldInfo } from "@/lib/workspace-rows";
import {
  changeImpact,
  handbook,
  mockGet,
  mockPost,
  ok,
  registerGridTestHooks,
  rowsReply,
  setup,
  withKinds,
  withOptions,
} from "./__fixtures__/grid-test-helpers";

registerGridTestHooks();

it("types a date-only value and reads a localized date without a timestamp", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library" } }], false, undefined, withKinds);
  const due = await screen.findByRole("gridcell", { name: "Due · r1" });
  await user.click(due);
  await user.keyboard("{Enter}2026-12-01{Enter}");
  expect(rows[0].values.due).toBe("2026-12-01");
  expect(due.textContent).toBe("1 Dec 2026");
  expect(writes[0].updates?.[0]).toMatchObject({ row: "r1", set: { due: "2026-12-01" }, expectMissing: ["due"] });
});

it("toggles a checkbox with Space in one guarded write and no popover", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library", done: false } }], false, undefined, withKinds);
  const done = await screen.findByRole("gridcell", { name: "Done · r1" });
  await user.click(screen.getByRole("gridcell", { name: "Assignee · r1" }));
  await user.keyboard("{ArrowRight}");
  expect(done.getAttribute("aria-selected")).toBe("true");
  const writesBeforeSpace = writes.length;
  await user.keyboard(" ");
  expect(writes.slice(writesBeforeSpace)).toHaveLength(1);
  expect(rows[0].values.done).toBe(true);
  expect(writes.at(-1)?.updates?.[0]).toMatchObject({ row: "r1", set: { done: true }, expect: { done: false } });
  expect(within(done).getByRole("checkbox").getAttribute("aria-checked")).toBe("true");
  expect(screen.queryByRole("dialog")).toBeNull();
});

it("shows the pending checkbox and ignores the second Space while writing", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library", done: false } }], false, undefined, withKinds);
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: unknown) => ReturnType<typeof client.PATCH>;
  let release!: () => void;
  const reply = new Promise<void>(resolve => { release = resolve; });
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: unknown) => {
    await reply;
    return patch(path, options);
  });
  const done = await screen.findByRole("gridcell", { name: "Done · r1" });
  await user.click(screen.getByRole("gridcell", { name: "Assignee · r1" }));
  await user.keyboard("{ArrowRight}  ");
  expect(done.getAttribute("aria-busy")).toBe("true");
  expect(within(done).getByRole("checkbox").getAttribute("aria-checked")).toBe("true");
  expect(vi.mocked(client.PATCH)).toHaveBeenCalledTimes(1);
  await act(async () => { release(); });
  await waitFor(() => expect(done.getAttribute("aria-busy")).toBeNull());
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(rows[0].values.done).toBe(true);
});

it("does not open an editor or write when typing in an audit cell", async () => {
  const user = userEvent.setup();
  const updatedAt = "2026-11-26T19:30:00+08:00";
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Northstar Studio", updated: updatedAt } }], false, undefined, withKinds);
  const updated = await screen.findByRole("gridcell", { name: "Updated · r1" });
  await user.click(updated);
  await user.keyboard("x");
  expect(rows[0].values.updated).toBe(updatedAt);
  expect(writes).toHaveLength(0);
  expect(within(updated).queryByRole("textbox")).toBeNull();
  expect(screen.queryByRole("dialog")).toBeNull();
  await user.keyboard("{Enter}");
  const audit = screen.getByRole("dialog", { name: "Updated" });
  expect(within(audit).getByText("26 Nov 2026 19:30")).toBeTruthy();
  await user.click(within(audit).getByRole("button", { name: wt("Copy") }));
  expect(await navigator.clipboard.readText()).toBe(updatedAt);
  expect(writes).toHaveLength(0);
});

it("edits a URL inline and opens only a web URL", async () => {
  const user = userEvent.setup();
  const open = vi.spyOn(window, "open").mockReturnValue(null);
  const originalPlatform = Object.getOwnPropertyDescriptor(window.navigator, "platform");
  const originalUAData = Object.getOwnPropertyDescriptor(window.navigator, "userAgentData");
  const setPlatform = (platform: string) => {
    Object.defineProperty(window.navigator, "userAgentData", { configurable: true, value: undefined });
    Object.defineProperty(window.navigator, "platform", { configurable: true, value: platform });
  };
  try {
    const { rows } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library", site: "https://example.test/notes#section" } }], false, undefined, withKinds);
    const website = await screen.findByRole("gridcell", { name: "Website · r1" });
    const openLink = await within(website).findByRole("link", { name: wt("Open"), hidden: true });
    expect(openLink.getAttribute("href")).toBe("https://example.test/notes#section");
    setPlatform("Win32");
    await user.keyboard("{Control>}");
    await user.click(website);
    await user.keyboard("{/Control}");
    expect(open).toHaveBeenCalledWith("https://example.test/notes#section", "_blank", "noopener,noreferrer");
    open.mockClear();
    setPlatform("MacIntel");
    await user.keyboard("{Meta>}");
    await user.click(website);
    await user.keyboard("{/Meta}");
    expect(open).toHaveBeenCalledWith("https://example.test/notes#section", "_blank", "noopener,noreferrer");
    await user.keyboard("{Enter}");
    expect(within(website).getByRole("textbox").getAttribute("value")).toBe("https://example.test/notes#section");
    await user.clear(within(website).getByRole("textbox"));
    await user.keyboard("javascript:alert(1){Enter}");
    expect(rows[0].values.site).toBe("javascript:alert(1)");
    expect(within(website).queryByRole("link", { hidden: true })).toBeNull();
  } finally {
    if (originalPlatform) Object.defineProperty(window.navigator, "platform", originalPlatform);
    else delete (window.navigator as unknown as Record<string, unknown>).platform;
    if (originalUAData) Object.defineProperty(window.navigator, "userAgentData", originalUAData);
    else delete (window.navigator as unknown as Record<string, unknown>).userAgentData;
  }
});

it("searches relation titles with real input and stores the chosen row ID", async () => {
  const user = userEvent.setup();
  const { rows, writes, relationSearches } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library" } }], false, undefined, withKinds);
  const assignee = await screen.findByRole("gridcell", { name: "Assignee · r1" });
  await user.click(assignee);
  await user.keyboard("{Enter}林");
  const choice = await screen.findByRole("option", { name: "林晓 Design" });
  expect(choice.textContent).not.toContain("row_");
  expect(relationSearches.at(-1)).toEqual({ field: "name", op: "contains", value: "林" });
  await user.keyboard("{Enter}");
  expect(rows[0].values.assignee).toBe("row_lin");
  expect(writes[0].updates?.[0]).toMatchObject({ set: { assignee: "row_lin" }, expectMissing: ["assignee"] });
  expect(assignee.textContent).toBe("林晓");
});

it("picks a Library document and displays a name instead of its path or ID", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Northstar Studio" } }], false, undefined, withKinds);
  const brief = await screen.findByRole("gridcell", { name: "Brief · r1" });
  await user.click(brief);
  await user.keyboard("{Enter}");
  const tree = within(await screen.findByRole("dialog", { name: wt("PageLinkProperty") }));
  await user.click(await tree.findByRole("button", { name: `${wt("Expand")} Projects` }));
  await user.click(await tree.findByRole("button", { name: "Design handbook" }));
  expect(rows[0].values.brief).toBe(handbook.id);
  expect(writes[0].updates?.[0]).toMatchObject({ set: { brief: handbook.id }, expectMissing: ["brief"] });
  expect(brief.textContent).toBe("Design handbook");
});

it("disambiguates distinct related rows with the same title and commits multiple choices once", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library" } }], false, undefined, withKinds);
  const owners = await screen.findByRole("gridcell", { name: "Owners · r1" });
  await user.click(owners);
  await user.keyboard("{Enter}Ada");
  expect(await screen.findByRole("option", { name: "Ada rstabc Engineering" })).toBeTruthy();
  expect(screen.getByRole("option", { name: "Ada herxyz Research" })).toBeTruthy();
  await user.keyboard("{ArrowDown}{Enter}林");
  await screen.findByRole("option", { name: "林晓 Design" });
  await user.keyboard("{Enter}");
  expect(writes).toHaveLength(0);
  await user.keyboard("{Tab}");
  expect(writes).toHaveLength(1);
  expect(rows[0].values.owners).toEqual(["row_otherxyz", "row_lin"]);
  expect(owners.textContent).toBe("Adaherxyz林晓");
});

it("uses the month calendar from the keyboard, Escape cancels, and Clear removes the date", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Ship the library", due: "2026-12-01" } }], false, undefined, withKinds);
  const due = await screen.findByRole("gridcell", { name: "Due · r1" });
  await user.click(due);
  await user.keyboard("{Enter}{ArrowDown}{ArrowRight}{Enter}");
  expect(rows[0].values.due).toBe("2026-12-02");
  await user.keyboard("{Enter}{Control>}a{/Control}2027-01-01{Escape}");
  expect(rows[0].values.due).toBe("2026-12-02");
  expect(writes).toHaveLength(1);
  await user.keyboard("{Enter}");
  await user.click(screen.getByRole("button", { name: wt("Clear") }));
  expect(rows[0].values).not.toHaveProperty("due");
  expect(writes[1].updates).toEqual([{ row: "r1", unset: ["due"], expect: { due: "2026-12-02" } }]);
});

it("clears date, relation, checkbox and page link in one removal while leaving audit alone", async () => {
  const user = userEvent.setup();
  const initial = { name: "One task", due: "2026-12-01", assignee: "row_lin", done: null, brief: handbook.id, updated: "2026-11-26T19:30:00+08:00" };
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { ...initial } }], false, undefined, withKinds);
  await user.click(await screen.findByRole("gridcell", { name: "Due · r1" }));
  await user.keyboard("{Shift>}{ArrowRight>5/}{/Shift}{Backspace}");
  expect(writes).toHaveLength(1);
  expect(writes[0].updates).toEqual([{ row: "r1", unset: ["due", "assignee", "done", "brief"], expect: { due: initial.due, assignee: initial.assignee, done: null, brief: handbook.id } }]);
  expect(rows[0].values).toEqual({ name: initial.name, updated: initial.updated });
});

it("types into an empty title, commits and moves down", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup();
  const title = await screen.findByRole("gridcell", { name: "Name · r2" });
  await user.click(title);
  await user.keyboard("Dune{Enter}");
  await waitFor(() => expect(rows[1].values.name).toBe("Dune"));
  expect(writes[0].updates?.[0]).toMatchObject({ row: "r2", set: { name: "Dune" } });
  expect(writes[0].updates?.[0].expect?.name).toBe("");
  expect(screen.getByRole("gridcell", { name: "Name · r3" }).getAttribute("aria-selected")).toBe("true");
  expect(screen.queryByRole("region", { name: wt("Receipt") })).toBeNull();
  expect(screen.queryByRole("status")).toBeNull();
});

it("creates a property only after its type and name are chosen", async () => {
  const user = userEvent.setup();
  const { fieldAdds } = setup();
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: wt("AddField") }));
  await user.click(screen.getByRole("menuitem", { name: "Date" }));
  expect(fieldAdds).toHaveLength(0);
  await user.type(screen.getByRole("textbox", { name: wt("PropertyName") }), "Kickoff");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(fieldAdds).toEqual([{ name: "Kickoff", kind: "date" }]));
});

it.each([
  ["InsertLeft", { before: "amount" }],
  ["InsertRight", { after: "amount" }],
  ["DuplicateField", { after: "amount" }],
] as const)("%s keeps its relative position and opens the field from the receipt after concurrent rename", async (entry, position) => {
  const user = userEvent.setup();
  const { table } = setup();
  const post = mockPost().getMockImplementation()!;
  const requests: unknown[] = [];
  mockPost().mockImplementation(async (path, options) => {
    if (!path.endsWith("/fields")) return post(path, options);
    const body = options.body as { field: FieldInfo; requestID: string };
    requests.push(body);
    table.fields.push({ ...table.fields[1], id: "created-field", name: "Renamed by another editor", kind: body.field.kind }, { ...table.fields[1], id: "namesake-field", name: body.field.name });
    table.defaultView.view.fieldOrder.splice("before" in position ? 1 : 2, 0, "created-field");
    table.defaultView.view.fieldOrder.push("namesake-field");
    table.definitionETag = "d3";
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, fieldID: "created-field", definitionETag: "d2", action: "add", status: "applied" }] });
  });
  await user.click(await screen.findByRole("button", { name: `Amount · ${wt("FieldSettings")}` }));
  await user.click(await screen.findByRole("menuitem", { name: entry === "DuplicateField" ? wt("DuplicatePropertyMenu") : wt(entry) }));
  const editor = await screen.findByRole("textbox", { name: `${wt("Name")} · Renamed by another editor` });
  expect(document.activeElement).toBe(editor);
  expect(requests).toEqual([expect.objectContaining({ ifDefinitionETag: "d1", position, field: expect.objectContaining({ kind: entry === "DuplicateField" ? "number" : "text" }) })]);
  const columns = screen.getAllByRole("columnheader").map(header => header.dataset.field);
  expect(columns.indexOf("created-field") - columns.indexOf("amount")).toBe("before" in position ? -1 : 1);
  await user.keyboard("{Escape}");
  expect(vi.mocked(client.PATCH)).not.toHaveBeenCalled();
});

it("previews a lossless type change before applying it without confirmation", async () => {
  const user = userEvent.setup();
  const { table } = setup();
  const calls: Record<string, unknown>[] = [];
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    const body = JSON.parse(JSON.stringify(options)).body as Record<string, unknown> & { fields: string[] };
    if (!String(path).endsWith("/convert")) return rowsReply(table, body);
    calls.push(body);
    if (body.preview) return ok(changeImpact(table, 0, "amount"));
    table.definitionETag = "d2";
    table.fields[1].kind = "text";
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action: "convertField", status: "applied", fieldID: "amount", definitionETag: "d2" }] });
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: /Amount/ }));
  await user.click(screen.getByRole("menuitem", { name: /Number/ }));
  await user.click(screen.getByRole("menuitemradio", { name: "Text" }));
  expect(calls).toHaveLength(2);
  expect(calls[0]).toMatchObject({ preview: true, to: { kind: "text" } });
  expect(calls[1]).toMatchObject({ to: { kind: "text" } });
  expect(calls[1]).not.toHaveProperty("force");
  expect(screen.queryByRole("dialog")).toBeNull();
  const header = await screen.findByRole("button", { name: /Amount/ });
  expect(header.textContent).toBe("Amount");
  expect(header.querySelector("svg.lucide-text-align-start")).not.toBeNull();
});

it("confirms only the service-reported losses and sends force after review", async () => {
  const user = userEvent.setup();
  const initialRows = Array.from({ length: 50 }, (_, index) => ({
    rowID: `r${index + 1}`,
    etag: `e${index + 1}`,
    values: { notes: index < 11 ? `about ${index + 1}h` : String(index + 1), amount: index + 10, score: (index + 1) / 100 },
  }));
  const { rows, table } = setup(initialRows, false, undefined, current => {
    current.fields[0] = { ...current.fields[0], id: "notes", name: "Notes", kind: "text" };
    current.defaultView.view.fieldOrder[0] = "notes";
    current.primary = "notes";
  });
  const unchangedValues = rows.map(row => ({ amount: row.values.amount, score: row.values.score }));
  const calls: Record<string, unknown>[] = [];
  let commits = 0;
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    const request = JSON.parse(JSON.stringify(options)) as { body: Record<string, unknown> & { fields: string[]; preview?: boolean; force?: boolean; to: { kind: string } }; params: { path: { fid: string } } };
    const { body } = request;
    const fieldID = request.params.path.fid;
    if (!String(path).endsWith("/convert")) return rowsReply(table, body);
    calls.push({ ...body, fid: fieldID });
    if (body.preview) return ok({ ...changeImpact(table, 11, fieldID), samples: initialRows.slice(0, 3).map(row => ({ rowID: row.rowID, before: row.values.notes, afterMissing: true })) });
    commits++;
    table.definitionETag = "d2";
    const field = table.fields.find(item => item.id === fieldID)!;
    field.kind = body.to.kind;
    for (const row of rows) {
      const value = row.values[fieldID];
      if (typeof value !== "string") continue;
      const numeric = Number(value);
      if (Number.isFinite(numeric)) row.values[fieldID] = numeric;
      else delete row.values[fieldID];
    }
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action: "convertField", status: "applied", fieldID, definitionETag: "d2" }] });
  });
  await screen.findByRole("gridcell", { name: "Notes · r1" });
  await user.click(screen.getByRole("button", { name: /Notes/ }));
  await user.click(screen.getByRole("menuitem", { name: /Text/ }));
  expect(screen.getByRole("menu", { name: "Notes" })).toBeTruthy();
  const types = within(screen.getByRole("menu", { name: wt("Type") }));
  expect(types.getByRole("menuitemradio", { name: "Text", checked: true })).toBeTruthy();
  await user.click(types.getByRole("menuitemradio", { name: "Number" }));
  const confirm = await screen.findByRole("button", { name: /^Clear \d+ cells and change$/ });
  const dialog = screen.getByRole("dialog", { name: "Change Notes to Number?" });
  expect(within(dialog).getAllByText("Change Notes to Number?")).toHaveLength(1);
  expect(document.activeElement).toBe(within(dialog).getByRole("button", { name: "Cancel" }));
  expect(confirm.textContent).toBe("Clear 11 cells and change");
  expect(screen.getByRole("dialog").textContent).toContain("11 of 50 rows");
  expect(screen.getByRole("dialog").textContent).toContain("8 more…");
  expect(screen.getByRole("dialog").textContent).not.toMatch(/convertField|field_[a-z0-9]+|invalid_number/);
  await user.click(confirm);
  await waitFor(() => expect(commits).toBe(1));
  expect(calls).toHaveLength(2);
  expect(calls[1]).toMatchObject({ force: true, ifTableMatch: table.tableETag });
  expect(calls[1]).toHaveProperty("fid", "notes");
  expect(rows.slice(0, 11).every(row => !Object.hasOwn(row.values, "notes"))).toBe(true);
  expect(rows.slice(11).map(row => row.values.notes)).toEqual(Array.from({ length: 39 }, (_, index) => index + 12));
  expect(rows.map(row => ({ amount: row.values.amount, score: row.values.score }))).toEqual(unchangedValues);
});

it("replaces stale loss counts and blocks confirmation for one second", async () => {
  const user = userEvent.setup();
  const { table } = setup();
  const commits: Record<string, unknown>[] = [], calls: Record<string, unknown>[] = [];
  let settleCell!: () => void;
  vi.spyOn(client, "PATCH").mockImplementationOnce(() => new Promise<never>(resolve => {
    settleCell = () => resolve(ok({ status: "failed", error: { code: "cell_conflict" } }));
  }));
  let serverVersion = "table-v1";
  let losses = 11;
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    const request = JSON.parse(JSON.stringify(options)) as { body: Record<string, unknown> & { fields: string[]; preview?: boolean; force?: boolean; ifTableMatch?: string }; params: { path: { fid: string } } };
    const body = request.body;
    if (!String(path).endsWith("/convert")) return rowsReply(table, body);
    calls.push({ ...body, fid: request.params.path.fid });
    if (body.preview) {
      const impact = changeImpact(table, losses, "name");
      impact.tableETag = serverVersion;
      return ok(impact);
    }
    if (body.ifTableMatch && body.ifTableMatch !== serverVersion) return ok({ status: "failed", committed: false, requestID: body.requestID, items: [], error: { code: "etag_conflict", currentETag: serverVersion } });
    commits.push(body);
    table.definitionETag = "d2";
    return ok({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action: "convertField", status: "applied", fieldID: "name", definitionETag: "d2" }] });
  });
  const amount = await screen.findByRole("gridcell", { name: "Amount · r1" });
  await user.click(amount);
  await user.keyboard("27{Enter}");
  await waitFor(() => expect(amount.textContent).toContain("27"));
  await user.click(screen.getByRole("button", { name: /Name/ }));
  await user.click(screen.getByRole("menuitem", { name: /Text/ }));
  await user.click(screen.getByRole("menuitemradio", { name: "Number" }));
  const first = await screen.findByRole("button", { name: /Clear 11 cells and change/ });
  serverVersion = "table-v2";
  losses = 12;
  vi.useFakeTimers();
  await act(async () => { fireEvent.click(first); await Promise.resolve(); await Promise.resolve(); });
  expect(commits).toHaveLength(0);
  expect(calls).toHaveLength(3);
  expect(calls[1]).toMatchObject({ force: true, ifTableMatch: "table-v1", fid: "name" });
  expect(calls[2]).toMatchObject({ preview: true, fid: "name" });
  expect(amount.textContent).toContain("27");
  const updated = screen.getByRole("button", { name: /Clear 12 cells and change/ });
  expect((updated as HTMLButtonElement).disabled).toBe(true);
  await act(async () => { vi.advanceTimersByTime(999); });
  expect((updated as HTMLButtonElement).disabled).toBe(true);
  await act(async () => { vi.advanceTimersByTime(1); });
  expect((updated as HTMLButtonElement).disabled).toBe(false);
  fireEvent.click(updated);
  await act(async () => { await Promise.resolve(); await Promise.resolve(); });
  expect(commits).toHaveLength(1);
  expect(commits[0]).toMatchObject({ force: true, ifTableMatch: "table-v2" });
  expect(calls).toHaveLength(4);
  await act(async () => { settleCell(); });
  const kept = screen.getByRole("gridcell", { name: "Amount · r1" });
  expect(kept.textContent).toContain("27");
  expect(kept.getAttribute("title")).toBe(wt("Conflict"));
});

it("previews deleted cells when the confirmation opens", async () => {
  const user = userEvent.setup();
  const { table } = setup();
  const calls: Record<string, unknown>[] = [];
  vi.spyOn(client, "DELETE").mockImplementation(async (_path, options) => {
    const request = JSON.parse(JSON.stringify(options)) as { params: { query: Record<string, unknown>; header: Record<string, string> } };
    calls.push(request.params.query);
    if (request.params.query.preview) return ok(changeImpact(table, 13, "score", "removeField"));
    table.definitionETag = "d2";
    table.fields = table.fields.filter(field => field.id !== "score");
    table.defaultView.view.fieldOrder = table.defaultView.view.fieldOrder.filter(id => id !== "score");
    return ok({ status: "committed", committed: true, requestID: request.params.header["Idempotency-Key"], items: [{ nodeID: table.id, action: "removeField", status: "applied", fieldID: "score", definitionETag: "d2" }] });
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: /Score/ }));
  await user.click(screen.getByRole("menuitem", { name: wt("EditProperty") }));
  const sidePanel = within(await screen.findByRole("complementary", { name: `${wt("EditProperty")}: Score` }));
  await user.click(sidePanel.getByRole("button", { name: wt("DeleteFieldConfirm") }));
  await waitFor(() => expect(calls).toEqual([expect.objectContaining({ preview: true })]));
  expect(sidePanel.getByText(/13 cells will be deleted/)).toBeTruthy();
  const confirm = sidePanel.getByRole("button", { name: wt("DeleteFieldConfirm") });
  await user.click(confirm);
  await waitFor(() => expect(calls).toHaveLength(2));
  expect(calls[1]).not.toHaveProperty("preview");
  expect(calls[1]).toMatchObject({ force: true, ifTableMatch: table.tableETag });
});

it.each(["amount", ""])('replaces a stale primary deletion preview on row refresh and commits the reviewed replacement "%s"', async replacement => {
  const user = userEvent.setup();
  const { table, rows, cache } = setup();
  const requests: Record<string, unknown>[] = [];
  let finishStale!: (response: never) => void;
  vi.spyOn(client, "DELETE").mockImplementation(async (_path, options) => {
    const { params } = options as { params: { query: Record<string, unknown>; header: Record<string, string> } };
    const query = JSON.parse(JSON.stringify(params.query)) as typeof params.query;
    requests.push(query);
    if (query.preview) {
      if (requests.length === 1) return ok(changeImpact(table, 3, "name", "removeField"));
      if (requests.length === 2) return new Promise(resolve => { finishStale = resolve; });
      return ok({ ...changeImpact(table, 4, "name", "removeField"), views: [{ id: "follow", name: "Follow-up", part: "filter", effect: "needsRepair" }] });
    }
    table.primary = replacement || null;
    table.fields = table.fields.filter(field => field.id !== "name");
    table.defaultView.view.fieldOrder = table.defaultView.view.fieldOrder.filter(field => field !== "name");
    table.definitionETag = "d2";
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    return ok({ status: "committed", committed: true, requestID: params.header["Idempotency-Key"], items: [{ nodeID: table.id, fieldID: "name", definitionETag: "d2", action: "removeField", status: "applied" }] });
  });
  await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.click(screen.getByRole("button", { name: `Name · ${wt("FieldSettings")}` }));
  await user.click(await screen.findByRole("menuitem", { name: wt("EditProperty") }));
  const panel = within(await screen.findByRole("complementary", { name: `${wt("EditProperty")}: Name` }));
  await user.click(panel.getByRole("button", { name: wt("DeleteFieldConfirm") }));
  await panel.findByText(/3 cells will be deleted/);
  const primary = panel.getByRole("combobox", { name: wt("Replacement") });
  expect(primary.textContent).toContain(wt("NoPrimary"));
  await user.click(primary);
  await user.click(await screen.findByRole("option", { name: "Amount" }));
  await waitFor(() => expect(requests).toHaveLength(2));
  if (!replacement) {
    await user.click(primary);
    await user.click(await screen.findByRole("option", { name: wt("NoPrimary") }));
    await panel.findByText(/4 cells will be deleted/);
  }
  const requestsBeforeRefresh = requests.length;
  table.tableETag = "t2";
  rows[0].etag = "e-refreshed";
  await act(async () => { await cache.refetchQueries({ queryKey: ["table-core"] }); });
  await waitFor(() => expect(requests).toHaveLength(requestsBeforeRefresh + 1));
  await act(async () => finishStale(ok({ ...changeImpact(table, 99, "name", "removeField"), tableETag: "t1", views: [{ id: "gone", name: "Stale view", part: "filter", effect: "needsRepair" }] })));
  expect(panel.queryByText(/99 cells will be deleted/)).toBeNull();
  expect(panel.getByText(/4 cells will be deleted/)).toBeTruthy();
  expect(within(panel.getByRole("list", { name: wt("Views") })).getByText(`Follow-up · ${wt("RepairView")}`)).toBeTruthy();
  expect(panel.queryByText(/Stale view/)).toBeNull();
  expect(vi.mocked(client.PATCH)).not.toHaveBeenCalled();
  await user.click(panel.getByRole("button", { name: wt("DeleteFieldConfirm") }));
  await waitFor(() => expect(screen.queryByRole("complementary")).toBeNull());
  const wire = replacement ? { replacementPrimary: replacement } : {};
  expect(requests.at(-2)).toEqual({ ifDefinitionETag: "d1", preview: true, ...wire });
  expect(requests.at(-1)).toEqual({ ifDefinitionETag: "d1", force: true, ifTableMatch: "t2", ...wire });
});

it("creates and selects an option in one guarded row write", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", tags: ["opt_pilot"] } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("Review{Enter}");
  await waitFor(() => expect(rows[0].values.status).toBe("opt_review"));
  const cellWrite = writes.find(body => body.updates);
  expect(cellWrite?.createOptions).toBe(true);
  expect(cellWrite?.updates?.[0].set).toEqual({ status: "Review" });
  expect(rows[0].values.status).toBe("opt_review");
});

it("shows one proposed option name and lets a user remove a current single selection", async () => {
  const user = userEvent.setup();
  const { rows } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_priority" } }], false, undefined, withOptions);
  await user.click(await within(await screen.findByRole("grid")).findByText("Priority"));
  await user.keyboard("{Enter}New");
  const option = await screen.findByRole("option", { name: "Create “New”" });
  expect(option.textContent?.match(/New/g)).toHaveLength(1);
  await user.click(screen.getByRole("button", { name: "Remove Priority" }));
  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await waitFor(() => expect(rows[0].values.status).toBeUndefined());
});

it("commits multi-select toggles once on Escape using option IDs", async () => {
  const user = userEvent.setup();
  const { rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", tags: ["opt_pilot"] } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Tags · r1" }));
  await user.keyboard("{Enter}");
  expect(screen.queryByText("opt_pilot", { exact: true })).toBeNull();
  await user.keyboard("ent{Enter}{Escape}");
  await waitFor(() => expect(rows[0].values.tags).toEqual(["opt_pilot", "opt_enterprise"]));
  const cellWrites = writes.filter(body => body.updates);
  expect(cellWrites).toHaveLength(1);
  expect(cellWrites[0].updates?.[0].set).toEqual({ tags: ["opt_pilot", "opt_enterprise"] });
});

it("previews row use before deleting an option and removes it from those values", async () => {
  const user = userEvent.setup();
  const initial = Array.from({ length: 12 }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Task ${index + 1}`, status: "opt_priority" } }));
  const { rows, writes, table } = setup(initial, false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}");
  await user.click(await screen.findByRole("button", { name: "Option actions Priority" }));
  await user.click(await screen.findByRole("button", { name: wt("DeleteOption") }));
  expect(await screen.findByText("12 rows use Priority. Removing it will remove it from those cells.")).toBeTruthy();
  await user.click(screen.getByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows.every(row => row.values.status === undefined)).toBe(true));
  expect(writes.some(body => body.preview && body.optionOps?.[0].op === "remove")).toBe(true);
  expect(writes.some(body => !body.preview && body.force && body.ifTableMatch === table.tableETag && body.optionOps?.[0].op === "remove")).toBe(true);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});

it("recolors an option by ID so every matching chip uses its new semantic color", async () => {
  const user = userEvent.setup();
  const { writes } = setup([
    { rowID: "r1", etag: "e1", values: { name: "One", status: "opt_pilot" } },
    { rowID: "r2", etag: "e2", values: { name: "Two", status: "opt_pilot" } },
  ], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}");
  await user.click(await screen.findByRole("button", { name: "Option actions Pilot" }));
  await user.click(await screen.findByRole("button", { name: "Green" }));
  await waitFor(() => expect(within(screen.getByRole("grid")).getAllByText("Pilot").filter(chip => chip.className.includes("bg-option-5-bg"))).toHaveLength(2));
  expect(writes.some(body => body.optionOps?.[0].op === "patch" && body.optionOps[0].id === "opt_pilot" && body.optionOps[0].color === "green")).toBe(true);
});

it("renames and recolors only the option opened in the side menu", async () => {
  const user = userEvent.setup();
  const { table, rows, writes } = setup([
    { rowID: "r1", etag: "e1", values: { name: "One", status: "opt_pilot" } },
    { rowID: "r2", etag: "e2", values: { name: "Two", status: "opt_enterprise" } },
  ], false, undefined, withOptions);
  const field = table.fields.find(value => value.id === "status")!;
  const otherOptions = structuredClone(field.config.options!.filter(option => option.id !== "opt_pilot"));
  const title = await within(await screen.findByRole("grid")).findByText("Pilot");
  await user.click(title);
  await user.keyboard("{Enter}");
  await user.click(await screen.findByRole("button", { name: "Option actions Pilot" }));
  const side = within(await screen.findByRole("dialog", { name: "Option actions Pilot" }));
  expect(side.getAllByRole("button").map(button => button.textContent)).toEqual(["Delete option…", "Auto", "Gray", "Brown", "Orange", "Yellow", "Green", "Blue", "Purple", "Pink", "Red"]);
  const name = side.getByRole("textbox", { name: "Rename Pilot" });
  await user.clear(name);
  await user.type(name, "Trial{Enter}");
  await waitFor(() => expect(field.config.options!.find(option => option.id === "opt_pilot")?.name).toBe("Trial"));
  if (!screen.queryByRole("button", { name: "Green" })) await user.click(await screen.findByRole("button", { name: "Option actions Trial" }));
  await user.click(await screen.findByRole("button", { name: "Green" }));
  await waitFor(() => expect(field.config.options!.find(option => option.id === "opt_pilot")).toEqual({ id: "opt_pilot", name: "Trial", color: "green" }));
  expect(field.config.options!.filter(option => option.id !== "opt_pilot")).toEqual(otherOptions);
  expect(rows.map(row => row.values.status)).toEqual(["opt_pilot", "opt_enterprise"]);
  expect(writes.flatMap(write => write.optionOps ?? [])).toEqual([{ op: "patch", id: "opt_pilot", name: "Trial" }, { op: "patch", id: "opt_pilot", color: "green" }]);
});

it("renames and drags options by stable ID", async () => {
  const user = userEvent.setup();
  const { writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_pilot" } }], false, undefined, withOptions);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}");
  await user.click(await screen.findByRole("button", { name: "Option actions Pilot" }));
  const name = screen.getByRole("textbox", { name: "Rename Pilot" });
  await user.clear(name);
  await user.type(name, "Trial");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(writes.some(body => body.optionOps?.[0].op === "patch" && body.optionOps[0].id === "opt_pilot" && body.optionOps[0].name === "Trial")).toBe(true));
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}");
  const options = await screen.findByRole("listbox", { name: "Status" });
  const renamed = within(options).getByRole("option", { name: /Trial/ });
  const target = within(options).getByRole("option", { name: /Enterprise/ });
  fireEvent.dragStart(renamed);
  fireEvent.dragOver(target);
  fireEvent.drop(target);
  await waitFor(() => expect(writes.some(body => body.optionOps?.[0].op === "move" && body.optionOps[0].id === "opt_pilot" && body.optionOps[0].before === "opt_enterprise")).toBe(true));
});

it("searches past the first page of a large option list", async () => {
  const user = userEvent.setup();
  const optionsTable = (table: typeof tableFixture) => {
    withOptions(table);
    table.fields[1].config.options = Array.from({ length: 250 }, (_, index) => ({ id: `opt_${index}`, name: `Choice ${index}`, color: "default" }));
  };
  const { rows } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task" } }], false, undefined, optionsTable);
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}Choice 220");
  expect(await screen.findByRole("option", { name: /Choice 220/ })).toBeTruthy();
  await user.keyboard("{Enter}");
  await waitFor(() => expect(rows[0].values.status).toBe("opt_220"));
});

it("refreshes a partial option dictionary before offering creation and selects its 101st existing ID", async () => {
  const user = userEvent.setup();
  const allOptions = Array.from({ length: 101 }, (_, index) => ({ id: `opt_${index + 1}`, name: `Choice ${index + 1}`, color: "blue" }));
  const { table, rows, writes } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task" } }], false, undefined, definition => {
    withOptions(definition);
    definition.fields[1].config.options = allOptions.slice(0, 100);
    definition.fields[1].optionsPage = { offset: 0, total: 101, complete: false };
  });
  await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
  await user.keyboard("{Enter}Choice 101");
  const dictionaryStatus = screen.getByRole("status");
  expect(dictionaryStatus.textContent).toContain("101");
  expect(screen.queryByRole("option", { name: /Create.*Choice 101/ })).toBeNull();
  expect(writes).toEqual([]);
  const get = mockGet().getMockImplementation()!;
  mockGet().mockImplementation(async (path, options) => path === "/api/v1/workspace/tables/{id}" ? ok({
    ...table, fields: table.fields.map(field => field.id === "status" ? {
      ...field, config: { ...field.config, options: allOptions }, optionsPage: { offset: 0, total: 101, complete: true },
    } : field),
  }) : get(path, options));
  await user.click(within(dictionaryStatus).getByRole("button", { name: wt("More") }));
  const list = screen.getByRole("listbox", { name: "Status" });
  await user.click(await within(list).findByRole("button", { name: "Choice 101" }));
  expect(mockGet().mock.calls.filter(([path]) => path === "/api/v1/workspace/tables/{id}")).toHaveLength(2);
  await waitFor(() => expect(rows[0].values.status).toBe("opt_101"));
  expect(writes).toHaveLength(1);
  expect(writes[0].updates?.[0].set).toEqual({ status: "opt_101" });
  expect(writes[0]).not.toHaveProperty("createOptions");
});

it("refuses to duplicate an incomplete field dictionary, then duplicates all 101 names and colors without IDs", async () => {
  const user = userEvent.setup();
  const all = Array.from({ length: 101 }, (_, index) => ({ id: `opt_${index + 1}`, name: `Choice ${index + 1}`, color: "blue" }));
  const { table, fieldAdds, cache } = setup(undefined, false, undefined, definition => {
    withOptions(definition);
    definition.fields[1].config.options = all.slice(0, 100);
    definition.fields[1].optionsPage = { offset: 0, total: 101, complete: false };
  });
  const get = mockGet().getMockImplementation()!;
  let complete = false;
  mockGet().mockImplementation(async (path, options) => {
    if (path !== "/api/v1/workspace/tables/{id}" || !complete) return get(path, options);
    return ok({ ...table, fields: table.fields.map(field => field.id === "status" ? {
      ...field, config: { ...field.config, options: all }, optionsPage: { offset: 0, total: 101, complete: true },
    } : field) });
  });
  const duplicate = async () => {
    await user.click(await screen.findByRole("button", { name: `Status · ${wt("FieldSettings")}` }));
    await user.click(await screen.findByRole("menuitem", { name: wt("DuplicatePropertyMenu") }));
  };
  await duplicate();
  await screen.findByText(workspaceText("PartialOptions"));
  expect(fieldAdds).toEqual([]);
  complete = true;
  await act(async () => { await cache.invalidateQueries({ queryKey: ["table-core", "orders", "table"], exact: true }); });
  await duplicate();
  await waitFor(() => expect(fieldAdds).toHaveLength(1));
  const calls = vi.mocked(client.POST).mock.calls as unknown as [string, { body: { field?: { config: { options: unknown[] } } } }][];
  expect(calls.find(([path]) => path.endsWith("/fields"))?.[1].body.field?.config.options).toEqual(all.map(({ name, color }) => ({ name, color })));
});

it("previews removal of option 101 and respects blockers before sending only its ID", async () => {
  const user = userEvent.setup();
  const { table, writes, rows } = setup([{ rowID: "r1", etag: "e1", values: { name: "Task", status: "opt_101" } }], false, undefined, definition => {
    withOptions(definition);
    definition.fields[1].config.options = Array.from({ length: 101 }, (_, index) => ({ id: `opt_${index + 1}`, name: `Choice ${index + 1}`, color: "blue" }));
  });
  const patch = vi.mocked(client.PATCH).getMockImplementation()! as (path: string, options: { body?: unknown }) => ReturnType<typeof client.PATCH>;
  let blocked = true;
  vi.mocked(client.PATCH).mockImplementation(async (path: string, options: { body?: unknown }) => {
    const body = options.body as Record<string, unknown>;
    if (blocked && body.preview) return ok({ ...changeImpact(table, 1, "status", "removeOption"), blockers: [{ code: "invalid_config", message: "Option cannot be removed" }] });
    return patch(path, options);
  });
  const open = async () => {
    await user.click(await screen.findByRole("gridcell", { name: "Status · r1" }));
    await user.keyboard("{Enter}Choice 101");
    await user.click(await screen.findByRole("button", { name: `${wt("OptionActions")} Choice 101` }));
    await user.click(await screen.findByRole("button", { name: wt("DeleteOption") }));
  };
  await open();
  await screen.findByText(wt("PropertyChangeBlocked"));
  expect(screen.getByRole("button", { name: wt("Delete") })).toHaveProperty("disabled", true);
  expect(writes).toEqual([]);
  await user.click(screen.getByRole("button", { name: wt("Cancel") }));
  blocked = false;
  await open();
  await user.click(await screen.findByRole("button", { name: wt("Delete") }));
  await waitFor(() => expect(rows[0].values.status).toBeUndefined());
  expect(writes.filter(body => !body.preview)[0]).toMatchObject({ force: true, optionOps: [{ op: "remove", id: "opt_101" }] });
  expect(writes[0]).not.toHaveProperty("config");
});
