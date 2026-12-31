import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createBrowserHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { ChatWorkspaceResult } from "@/components/chat-workspace-result";
import { tableKeys } from "@/components/table/window";
import { fieldHeaders, gridNode, tableFixture } from "@/test/row-fixtures";
import { TableCoreGrid } from "@/components/table/grid";
import { ApiError, client } from "@/lib/api";
import type { Table } from "@/lib/workspace-rows";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { shellText, tableText, wt } from "@/locales/workspace";
import WorkspacePage from "./workspace";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({
    matches: media.includes("reduce"),
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() });
const mockGet = () => vi.mocked(client.GET as (endpoint: string, options: unknown) => Promise<never>);
const dataDirectory = { id: "data", path: "/data", kind: "directory" };
const folder = { id: "review", path: "/data/Review", kind: "directory" };
const button = (name: string) => screen.getByRole("button", { name });
let history: ReturnType<typeof createBrowserHistory>;
function library(nodeID?: string, staleTime = 0, queries = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime } } })) {
  window.history.replaceState(null, "", "/workspace" + (nodeID ? "?nodeID=" + nodeID : ""));
  history = createBrowserHistory({ window });
  const root = createRootRoute();
  const lib = createRoute({
    getParentRoute: () => root,
    path: "/workspace",
    validateSearch: (search) => search,
    component: WorkspacePage,
  });
  const router = createRouter({ history, routeTree: root.addChildren([lib]) });
  render(
    <QueryClientProvider client={queries}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}
beforeEach(() => chooseLocale("en"));
afterEach(() => {
  cleanup();
  chooseLocale("");
  history?.destroy();
  vi.restoreAllMocks();
});

it.each(["dv2", "dv3"])("opens the current view after reload and protects Back (initial: %s)", async initial => {
  const table = structuredClone(tableFixture);
  table.defaultView.viewETag = table.views[0].viewETag = "dv3";
  const search = `${table.id}&view=default&viewETag=${initial}`;
  const name = new URL(`/workspace?nodeID=${search}`, location.origin).href;
  vi.spyOn(window.performance, "getEntriesByType").mockReturnValue([{ type: "reload", name } as PerformanceNavigationTiming]);
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options) => {
    if (endpoint.endsWith("/list")) return reply([]) as never;
    if (endpoint.endsWith("/files")) {
      const nodeID = (options as { params: { query: { nodeID?: string } } }).params.query.nodeID;
      return reply(nodeID === table.id ? { ...gridNode, definition: table } : dataDirectory) as never;
    }
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const { fields, view } = (options as { body: { fields: string[]; view: string } }).body;
    return reply({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields), viewID: view, viewETag: table.defaultView.viewETag, queryRev: table.defaultView.queryRev, items: [], pagination: { has_more_before: false, has_more_after: false } }) as never;
  });
  const router = library(search);
  await screen.findByRole("region", { name: "Orders" });
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("dv3"));
  expect(screen.getByRole("columnheader", { name: /^Amount/ })).toBeTruthy();
  expect(screen.queryByText(shellText("ReadMismatch"))).toBeNull();
  await act(() => router.navigate({ href: `/workspace?nodeID=${dataDirectory.id}` }));
  await waitFor(() => expect(screen.queryByRole("grid", { name: "Orders" })).toBeNull());
  table.defaultView.viewETag = table.views[0].viewETag = "dv4";
  await act(() => history.back());
  await screen.findByText(shellText("ReadMismatch"));
  expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("dv3");
  await act(() => history.forward());
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("nodeID")).toBe(dataDirectory.id));
});

it("keeps the sort popover open after a newly selected sort commits", async () => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  table.defaultView.view.hidden = [];
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
    if (endpoint.endsWith("/list")) return reply([]) as never;
    if (endpoint.endsWith("/files")) return reply({ ...gridNode, definition: table }) as never;
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const { fields, view } = (options as { body: { fields: string[]; view: string } }).body;
    return reply({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields), viewID: view, viewETag: table.defaultView.viewETag, queryRev: table.defaultView.queryRev, items: [], pagination: { has_more_before: false, has_more_after: false } }) as never;
  });
  vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
    const { requestID, sort } = (options as { body: { requestID: string; sort: Table["defaultView"]["view"]["sort"] } }).body;
    table.defaultView.view.sort = sort;
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    table.defaultView.queryRev = table.views[0].queryRev = "dq2";
    return reply({ status: "committed", committed: true, requestID, items: [{ action: "updateView", status: "applied", nodeID: table.id, viewID: "default", viewETag: "dv2" }] }) as never;
  });
  const router = library(`${table.id}&view=default`);
  await screen.findByRole("grid", { name: "Orders" });
  await user.click(screen.getByRole("button", { name: /Sort|排序/ }));
  const picker = within(screen.getByRole("dialog")).getByRole("combobox");
  await user.click(picker);
  await user.click(await screen.findByRole("option", { name: "Amount" }));
  await waitFor(() => expect(table.defaultView.view.sort).toEqual([{ field: "amount" }]));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("dv2"));
  expect(within(screen.getByRole("dialog")).getByRole("button", { name: tableText("SortDirNumberDesc") })).toBeTruthy();
});

it.each(["default", "follow"])("selects and routes to a surviving view after deleting the current %s view", async removed => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  const follow = { ...structuredClone(table.defaultView), isDefault: false, viewETag: "v1", queryRev: "fq1", view: { ...table.defaultView.view, id: "follow", name: "Follow-up" } };
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options: unknown) => {
    if (path.endsWith("/files")) return reply(gridNode) as never;
    if (path.endsWith("/list")) return reply([]) as never;
    if (path.endsWith("/{vid}")) {
      const { vid } = (options as { params: { path: { vid: string } } }).params.path;
      if (!table.views.some(view => view.id === vid)) return { response: new Response(null, { status: 404 }) } as never;
      return reply(follow) as never;
    }
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options: { body: { rows?: string[]; view?: string; fields: string[] } }) => {
    const { fields, rows, view } = options.body;
    const id = rows?.[0] ?? `${view}-row`;
    const row = { rowID: id, etag: "row-etag", values: fields.includes("name") ? { name: id } : {} };
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields) };
    return reply(rows ? { ...base, kind: "exact", items: [{ row }] } : { ...base, kind: "rows", viewID: view, viewETag: table.views.find(item => item.id === view)?.viewETag, queryRev: table.views.find(item => item.id === view)?.queryRev, items: [row], pagination: { has_more_before: false, has_more_after: false } }) as never;
  });
  const remove = vi.spyOn(client, "DELETE").mockImplementation(async (_path: string, options: { params: { path: { vid: string }; header: Record<string, string> } }) => {
    const { path, header } = options.params;
    expect(path.vid).toBe(removed);
    table.views = table.views.filter(item => item.id !== removed);
    if (removed === "default") {
      table.views[0] = { ...table.views[0], isDefault: true, viewETag: "promoted" };
      table.defaultView = { ...follow, isDefault: true, viewETag: "promoted" };
    }
    return reply({ requestID: header["Idempotency-Key"], status: "committed", committed: true, items: [{ nodeID: table.id, action: "deleteView", status: "applied", viewID: removed, ...(removed === "default" ? { defaultViewID: "follow", defaultViewETag: "promoted" } : {}) }] }) as never;
  });
  const router = library(`${table.id}&view=${removed}`);
  await screen.findByText(`${removed}-row`);
  await user.click(screen.getByRole("button", { name: tableText("ViewSettings") }));
  const settingsPopover = await screen.findByRole("dialog", { name: tableText("ViewSettings") });
  await user.click(within(settingsPopover).getByRole("button", { name: tableText("DeleteViewAction") }));
  await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: /Delete|删除/ }));
  const survivor = removed === "default" ? "follow" : "default";
  await screen.findByText(`${survivor}-row`);
  expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe(survivor);
  expect(screen.getByRole("tab", { selected: true }).textContent).toBe(removed === "default" ? "Follow-up" : "Orders");
  expect(screen.queryByText(`${removed}-row`)).toBeNull();
  expect(remove).toHaveBeenCalledTimes(1);
});

it.each([false, true])("opens the view named by the create receipt after its name is reused (duplicate: %s)", async duplicate => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  table.views[1].name = formatMessage(tableText("NewViewDefault"), { n: 2 });
  table.defaultView.view.widths = { amount: 320 };
  table.defaultView.view.sort = [{ field: "amount", desc: true }];
  const created = { ...structuredClone(table.defaultView), isDefault: false, viewETag: "created-v2", view: { ...table.defaultView.view, id: "created", name: "Renamed concurrently" } };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options: unknown) => {
    if (endpoint.endsWith("/list")) return reply([]) as never;
    if (endpoint.endsWith("/files")) return reply(gridNode) as never;
    if (endpoint.endsWith("/{vid}")) {
      const { vid } = (options as { params: { path: { vid: string } } }).params.path;
      const summary = table.views.find(view => view.id === vid)!;
      return reply({ ...created, viewETag: summary.viewETag, queryRev: summary.queryRev, view: { ...created.view, id: vid, name: summary.name } }) as never;
    }
    return reply(structuredClone(table)) as never;
  });
  const writes: Record<string, unknown>[] = [];
  vi.spyOn(client, "POST").mockImplementation(async (endpoint: string, options: unknown) => {
    const { body } = options as { body: { view: string; fields: string[]; requestID: string; name: string; rows?: string[] } };
    if (endpoint.endsWith("/views")) {
      writes.push(JSON.parse(JSON.stringify(body)));
      table.views.push(
        { id: "created", name: created.view.name, viewETag: created.viewETag, queryRev: "created-q1", isDefault: false, status: "ready" },
        { id: "namesake", name: body.name, viewETag: "namesake-v1", queryRev: "namesake-q1", isDefault: false, status: "ready" },
      );
      return reply({ status: "committed", committed: true, requestID: body.requestID, items: [{ nodeID: table.id, action: "createView", status: "applied", viewID: "created", viewETag: "created-v1" }] }) as never;
    }
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields) };
    const row = { rowID: body.rows?.[0] ?? body.view, etag: "e1", values: body.fields.includes("name") ? { name: `Rows of ${body.rows?.[0] ?? body.view}` } : {} };
    return reply(body.rows ? { ...base, kind: "exact", items: [{ row }] } : {
      ...base, kind: "rows", viewID: body.view, viewETag: table.views.find(view => view.id === body.view)?.viewETag, queryRev: table.views.find(view => view.id === body.view)?.queryRev,
      items: [row], pagination: { has_more_before: false, has_more_after: false },
    }) as never;
  });
  const router = library(`${table.id}&view=default`);
  await screen.findByText("Rows of default");
  if (duplicate) {
    await user.click(screen.getByRole("button", { name: tableText("ViewSettings") }));
    const settingsPopover = await screen.findByRole("dialog", { name: tableText("ViewSettings") });
    await user.click(within(settingsPopover).getByRole("button", { name: tableText("DuplicateView") }));
  } else {
    await user.click(screen.getByRole("button", { name: tableText("NewView") }));
    await user.click(await screen.findByRole("menuitem", { name: tableText("NewTableView") }));
  }
  await screen.findByText("Rows of created");
  expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("created");
  expect(screen.getByRole("tab", { selected: true }).getAttribute("id")).toMatch(/-created$/);
  expect(screen.queryByText("Rows of namesake")).toBeNull();
  const queries = vi.mocked(client.POST).mock.calls as unknown as [string, { body: { view?: string } }][];
  expect(new Set(queries.filter(([endpoint, { body }]) => (endpoint.endsWith("/rows/query") || endpoint.endsWith("/rows/window")) && body.view).map(([, { body }]) => body.view))).toEqual(new Set(["default", "created"]));
  expect(writes).toEqual([{
    name: formatMessage(tableText("NewViewDefault"), { n: 3 }),
    requestID: expect.any(String),
    fieldOrder: table.defaultView.view.fieldOrder,
    hidden: table.defaultView.view.hidden,
    ...(duplicate ? {
      widths: { amount: 320 }, sort: [{ field: "amount", desc: true }],
    } : {}),
  }]);
});

it("copies a Chat preview row link that opens independently in Library", async () => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  const row = { rowID: "picked", etag: "r1", values: { name: "Picked order" } };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => reply(path.endsWith("/files") ? gridNode : path.endsWith("/list") ? [] : table) as never);
  vi.spyOn(client, "POST").mockImplementation(async (_path: string, options: { body: { view?: string; fields: string[]; rows?: string[] } }) => {
    const { view, fields, rows } = options.body;
    const projected = { ...row, values: fields.includes("name") ? row.values : {} };
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields) };
    return reply(rows ? { ...base, kind: "exact", items: rows.filter(id => id === row.rowID).map(() => ({ row: projected })) } : { ...base, kind: "rows", viewID: view, viewETag: "dv1", queryRev: "dq1", items: [projected], pagination: { has_more_before: false, has_more_after: false } }) as never;
  });
  window.history.replaceState(null, "", "/assistant/chat");
  const preview = render(<QueryClientProvider client={new QueryClient()}><TableCoreGrid node={gridNode} preview pageSize={10} /></QueryClientProvider>);
  await user.click(await screen.findByText("Picked order"));
  await user.keyboard(" ");
  const peek = await screen.findByRole("region", { name: tableText("Details") });
  await user.click(within(peek).getByRole("button", { name: tableText("RowMenu") }));
  await user.click(await screen.findByRole("menuitem", { name: tableText("CopyLink") }));
  const copied = new URL(await navigator.clipboard.readText());
  expect(copied.pathname).toBe("/workspace");
  expect(copied.searchParams.get("nodeID")).toBe(table.id);
  expect(copied.searchParams.get("row")).toBe(row.rowID);
  preview.unmount();
  expect(copied.search.startsWith(`?nodeID=${table.id}`)).toBe(true);
  library(copied.search.slice("?nodeID=".length));
  expect(await within(await screen.findByRole("region", { name: tableText("Details") })).findByRole("button", { name: "Picked order" })).toBeTruthy();
});

it.each(["Chat", "Library"])("re-admits a newer saved view after a stale cursor before editing in %s", async surface => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  const follow = { ...structuredClone(table.defaultView), isDefault: false, viewETag: "dv1", queryRev: "fq1", view: { ...table.defaultView.view, id: "follow", name: "Follow-up" } };
  table.defaultView.viewETag = table.views[0].viewETag = "default-v1";
  table.views[1].viewETag = follow.viewETag;
  table.views[1].queryRev = follow.queryRev;
  const serviceRows = Array.from({ length: 13 }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}`, amount: index + 1 } }));
  let releaseCursor!: () => void, releaseView!: () => void, releaseRows!: () => void;
  const cursorReply = new Promise<void>(resolve => { releaseCursor = resolve; });
  const viewReply = new Promise<void>(resolve => { releaseView = resolve; });
  const rowsReply = new Promise<void>(resolve => { releaseRows = resolve; });
  const admission: string[] = [];
  const pages: string[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
    if (endpoint.endsWith("/list")) return reply([]) as never;
    if (endpoint.endsWith("/files")) return reply(gridNode) as never;
    if (endpoint.endsWith("/{vid}")) {
      if (follow.viewETag === "dv2") { admission.push("view:dv2"); await viewReply; }
      return reply(structuredClone(follow)) as never;
    }
    if (follow.viewETag === "dv2") admission.push("definition:dv2");
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const { view, fields, after, rows } = (options as { body: { view?: string; fields: string[]; after?: string; rows?: string[] } }).body;
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields) };
    const projection = fields ?? [];
    const project = (row: typeof serviceRows[number]) => ({ ...row, values: Object.fromEntries(Object.entries(row.values).filter(([field]) => projection.includes(field))) });
    if (rows) return reply({ ...base, kind: "exact", items: rows.map(id => ({ row: project(serviceRows.find(row => row.rowID === id)!) })) }) as never;
    const current = view === "follow" ? follow : table.defaultView;
    pages.push(`${current.viewETag}:${after ?? "first"}`);
    if (after === "cursor-dv1") {
      await cursorReply;
      throw new ApiError(409, "Cursor expired", "", { code: "cursor_stale" });
    }
    if (versionRetryStarted && current.viewETag === "dv2" && !after) await rowsReply;
    const ordered = current.view.sort[0]?.desc ? [...serviceRows].reverse() : serviceRows;
    const more = view === "follow" && !after;
    return reply({ ...base, kind: "rows", viewID: view, viewETag: current.viewETag, queryRev: current.queryRev, items: (more ? ordered.slice(0, 10) : after ? ordered.slice(10) : ordered.slice(0, 10)).map(project),
      total: ordered.length, pagination: { has_more_before: !!after, has_more_after: more, after_cursor: more ? `cursor-${current.viewETag}` : undefined } }) as never;
  });
  let versionRetryStarted = false;
  const patch = vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
    const { updates } = (options as unknown as { body: { updates: { row: string; set: { name: string } }[] } }).body;
    const update = updates[0];
    return reply({ status: "committed", items: [{ rowID: update.row, values: update.set, etag: "written" }] }) as never;
  });
  if (surface === "Chat") {
    const output = JSON.stringify({ requestID: "historical", status: "committed", items: [{ status: "applied", action: "insert", nodeID: table.id, rowID: "r1" }] });
    render(<QueryClientProvider client={new QueryClient()}><ChatWorkspaceResult name="table.upsert" status="succeeded" sessionID="chat" output={output} /></QueryClientProvider>);
    await user.click(await screen.findByRole("tab", { name: "Follow-up" }));
  } else library(`${table.id}&view=follow`);
  await user.click(await screen.findByText("Order 1"));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  expect(screen.getByRole("textbox", { name: tableText("TableSelectionProxy") }).getAttribute("aria-activedescendant")).toBe("table-cell-r2-name");
  if (surface === "Chat") await user.click(button(tableText("More")));
  await waitFor(() => expect(pages).toContain("dv1:cursor-dv1"));
  follow.viewETag = table.views[1].viewETag = "dv2";
  follow.queryRev = table.views[1].queryRev = "fq2";
  follow.view.sort = [{ field: "amount", desc: true }];
  follow.view.hidden = ["score", "amount"];
  await act(async () => { releaseCursor(); });
  const failure = await screen.findByRole("alert");
  expect(pages).toContain("dv2:first");
  expect(screen.queryByRole("grid")).toBeNull();
  expect(admission).toEqual([]);
  versionRetryStarted = true;
  await user.click(within(failure).getByRole("button", { name: tableText("Retry") }));
  await waitFor(() => expect(admission).toEqual(["definition:dv2", "view:dv2"]));
  expect(screen.queryByRole("grid")).toBeNull();
  expect(patch).not.toHaveBeenCalled();
  const firstReads = pages.filter(page => page === "dv2:first").length;
  await act(async () => { releaseView(); });
  await waitFor(() => expect(pages.filter(page => page === "dv2:first")).toHaveLength(firstReads + 1));
  expect(screen.queryByRole("grid")).toBeNull();
  expect(screen.queryByRole("button", { name: tableText("NewRow") })).toBeNull();
  await act(async () => { releaseRows(); });
  const grid = await screen.findByRole("grid");
  await within(grid).findByText("Order 13");
  expect(within(grid).getAllByRole("gridcell")[0].getAttribute("aria-label")).toBe("Name · r13");
  expect(within(grid).queryByRole("columnheader", { name: /Amount/ })).toBeNull();
  expect(screen.getByRole("textbox", { name: tableText("TableSelectionProxy") }).hasAttribute("aria-activedescendant")).toBe(false);
  expect(within(grid).queryByRole("gridcell", { selected: true })).toBeNull();
  const cell = within(grid).getByRole("gridcell", { name: "Name · r13" });
  await user.dblClick(cell);
  const editor = screen.getByRole("textbox", { name: "Name" });
  await user.clear(editor);
  await user.type(editor, "Newly selected{Enter}");
  await waitFor(() => expect(cell.textContent).toContain("Newly selected"));
  expect(patch).toHaveBeenCalledExactlyOnceWith("/api/v1/workspace/tables/{id}/rows", expect.objectContaining({ body: expect.objectContaining({ updates: [{ row: "r13", expect: { name: "Order 13" }, set: { name: "Newly selected" } }] }) }));
});

it("keeps a Chat Retry's accepted version with its saved view when switching tabs", async () => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  const follow = { ...structuredClone(table.defaultView), isDefault: false, viewETag: "dv1", queryRev: "fq1", view: { ...table.defaultView.view, id: "follow", name: "Follow-up" } };
  table.defaultView.viewETag = table.views[0].viewETag = "default-v1";
  table.views[1].viewETag = follow.viewETag;
  table.views[1].queryRev = follow.queryRev;
  const serviceRows = Array.from({ length: 13 }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}`, amount: index + 1 } }));
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
    if (endpoint.endsWith("/files")) return reply(gridNode) as never;
    return reply(structuredClone(endpoint.endsWith("/{vid}") ? follow : table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const { view, fields, after, limit } = (options as { body: { view: string; fields: string[]; after?: string; limit: number } }).body;
    if (view === "follow" && after === "cursor-dv1") {
      follow.viewETag = table.views[1].viewETag = "dv2";
      follow.queryRev = table.views[1].queryRev = "fq2";
      follow.view.sort = [{ field: "amount", desc: true }];
      throw new ApiError(409, "Cursor expired", "", { code: "cursor_stale" });
    }
    const current = view === "follow" ? follow : table.defaultView;
    const ordered = current.view.sort[0]?.desc ? [...serviceRows].reverse() : serviceRows;
    const hasMore = !after && ordered.length > limit;
    const items = (after ? ordered.slice(limit) : ordered.slice(0, limit)).map(row => ({ ...row, values: Object.fromEntries(Object.entries(row.values).filter(([field]) => fields.includes(field))) }));
    return reply({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, viewID: view, viewETag: current.viewETag, queryRev: current.queryRev, fields: fieldHeaders(table, fields), items, total: ordered.length,
      pagination: { has_more_before: !!after, has_more_after: hasMore, after_cursor: hasMore ? `cursor-${current.viewETag}` : undefined } }) as never;
  });
  const output = JSON.stringify({ requestID: "historical", status: "committed", items: [{ status: "applied", action: "insert", nodeID: table.id, rowID: "r1" }] });
  render(<QueryClientProvider client={new QueryClient()}><ChatWorkspaceResult name="table.upsert" status="succeeded" sessionID="chat" output={output} /></QueryClientProvider>);
  await user.click(await screen.findByRole("tab", { name: "Follow-up" }));
  await screen.findByText("Order 1");
  await user.click(button(tableText("More")));
  const failure = await screen.findByRole("alert");
  expect(failure.textContent).toContain(shellText("ReadMismatch"));
  await user.click(within(failure).getByRole("button", { name: tableText("Retry") }));

  async function expectView(name: string, firstRow: string) {
    await waitFor(() => {
      const grid = screen.queryByRole("grid");
      const firstCell = grid && within(grid).queryAllByRole("gridcell")[0];
      expect([
        screen.queryByRole("tab", { selected: true })?.textContent,
        !!firstCell && !!within(firstCell).queryByText(firstRow),
        screen.queryByRole("alert")?.textContent,
      ]).toEqual([name, true, undefined]);
    });
  }
  await expectView("Follow-up", "Order 13");
  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await expectView("Orders", "Order 1");
  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await expectView("Follow-up", "Order 13");
});

it("keeps an older Library history entry pinned after retrying a newer entry", async () => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  const follow = { ...structuredClone(table.defaultView), isDefault: false, viewETag: "dv1", queryRev: "fq1", view: { ...table.defaultView.view, id: "follow", name: "Follow-up" } };
  table.defaultView.viewETag = table.views[0].viewETag = "default-v1";
  table.views[1].viewETag = follow.viewETag;
  table.views[1].queryRev = follow.queryRev;
  const serviceRows = Array.from({ length: 13 }, (_, index) => ({ rowID: `r${index + 1}`, etag: `e${index + 1}`, values: { name: `Order ${index + 1}`, amount: index + 1 } }));
  let releaseCursor!: () => void, releaseView!: () => void, releaseRows!: () => void;
  const cursorReply = new Promise<void>(resolve => { releaseCursor = resolve; });
  const viewReply = new Promise<void>(resolve => { releaseView = resolve; });
  const rowsReply = new Promise<void>(resolve => { releaseRows = resolve; });
  const admission: string[] = [];
  const pages: string[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
    if (endpoint.endsWith("/list")) return reply([]) as never;
    if (endpoint.endsWith("/files")) return reply(gridNode) as never;
    if (endpoint.endsWith("/{vid}")) {
      if (follow.viewETag === "dv2") { admission.push("view:dv2"); await viewReply; }
      return reply(structuredClone(follow)) as never;
    }
    if (follow.viewETag === "dv2") admission.push("definition:dv2");
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const { view, fields, after, rows } = (options as { body: { view?: string; fields: string[]; after?: string; rows?: string[] } }).body;
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields) };
    const project = (row: typeof serviceRows[number]) => ({ ...row, values: Object.fromEntries(Object.entries(row.values).filter(([field]) => fields.includes(field))) });
    if (rows) return reply({ ...base, kind: "exact", items: rows.map(id => ({ row: project(serviceRows.find(row => row.rowID === id)!) })) }) as never;
    const current = view === "follow" ? follow : table.defaultView;
    pages.push(`${current.viewETag}:${after ?? "first"}`);
    if (after === "cursor-dv1") {
      await cursorReply;
      throw new ApiError(409, "Cursor expired", "", { code: "cursor_stale" });
    }
    if (versionRetryStarted && current.viewETag === "dv2" && !after) await rowsReply;
    const ordered = current.view.sort[0]?.desc ? [...serviceRows].reverse() : serviceRows;
    const more = view === "follow" && !after;
    return reply({ ...base, kind: "rows", viewID: view, viewETag: current.viewETag, queryRev: current.queryRev, items: (more ? ordered.slice(0, 10) : after ? ordered.slice(10) : ordered.slice(0, 10)).map(project), total: ordered.length,
      pagination: { has_more_before: !!after, has_more_after: more, after_cursor: more ? `cursor-${current.viewETag}` : undefined } }) as never;
  });
  let versionRetryStarted = false;
  const router = library(`${table.id}&view=follow&viewETag=dv1`);
  await screen.findByText("Order 1");
  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await waitFor(() => expect(screen.getByRole("tab", { selected: true }).textContent).toBe("Orders"));
  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(screen.getByRole("tab", { selected: true }).textContent).toBe("Follow-up"));
  expect(router.state.location.searchStr).not.toContain("viewETag");
  await user.click(await screen.findByText("Order 1"));
  await user.keyboard("{Shift>}{ArrowDown}{/Shift}");
  await waitFor(() => expect(pages).toContain("dv1:cursor-dv1"));
  follow.viewETag = table.views[1].viewETag = "dv2";
  follow.queryRev = table.views[1].queryRev = "fq2";
  follow.view.sort = [{ field: "amount", desc: true }];
  follow.view.hidden = ["score", "amount"];
  await act(async () => { releaseCursor(); });
  const failure = await screen.findByRole("alert");
  expect(pages).toContain("dv2:first");
  expect(screen.queryByRole("grid")).toBeNull();
  versionRetryStarted = true;
  await user.click(within(failure).getByRole("button", { name: tableText("Retry") }));
  await waitFor(() => expect(admission).toEqual(["definition:dv2", "view:dv2"]));
  const firstReads = pages.filter(page => page === "dv2:first").length;
  await act(async () => { releaseView(); });
  await waitFor(() => expect(pages.filter(page => page === "dv2:first")).toHaveLength(firstReads + 1));
  await act(async () => { releaseRows(); });
  const grid = await screen.findByRole("grid");
  await within(grid).findByText("Order 13");
  expect(within(grid).getAllByRole("gridcell")[0].getAttribute("aria-label")).toBe("Name · r13");
  await act(() => history.back());
  await waitFor(() => expect(screen.getByRole("tab", { selected: true }).textContent).toBe("Orders"));
  await act(() => history.back());
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("follow"));
  await waitFor(() => expect([new URLSearchParams(router.state.location.searchStr).get("viewETag"), !!screen.queryByRole("grid"), screen.queryByRole("alert")?.textContent]).toEqual(["dv1", false, shellText("ReadMismatch")]));
  await act(() => history.forward());
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("view")).not.toBe("follow"));
  await act(() => history.forward());
  await waitFor(() => expect(screen.getByRole("grid")).toBeTruthy());
  expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("dv2");
});

it.each([
  ["&view=default&viewETag=dv1", "layout"],
  ["", "layout"],
  ["", "add-on-A"],
  ["", "add-on-B"],
  ["", "external-before-back"],
])(
  "Back reopens the edited view at its committed version and width (initial: %s, scenario: %s)",
  async (initial, scenario) => {
    let table = structuredClone(tableFixture);
    let alternate = {
      ...structuredClone(table.defaultView),
      isDefault: false,
      viewETag: "v1",
      queryRev: "fq1",
      view: { ...table.defaultView.view, id: "follow", name: "Follow-up" },
    };
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
      if (endpoint.endsWith("/list")) return reply([]) as never;
      if (endpoint.endsWith("/files")) return reply({ ...gridNode, definition: table }) as never;
      return reply(endpoint.endsWith("/{vid}") ? alternate : table) as never;
    });
    vi.spyOn(client, "POST").mockImplementation(async (path: string, opts) => {
      if (path.endsWith("/fields")) {
        const { requestID, field } = (opts as { body: { requestID: string; field: { name: string } } }).body;
        table = structuredClone(table);
        table.fields.push({ ...table.fields[0], id: "created", name: field.name });
        table.definitionETag = "d2";
        table.tableETag = "t2";
        table.defaultView.view.fieldOrder.push("created");
        table.defaultView.viewETag = table.views[0].viewETag = "dv3";
        alternate = structuredClone(alternate);
        alternate.view.fieldOrder.push("created");
        alternate.viewETag = table.views[1].viewETag = "follow2";
        return reply({
          status: "committed", committed: true, requestID,
          items: [{ action: "add", status: "applied", nodeID: table.id, fieldID: "created", definitionETag: "d2" }],
        }) as never;
      }
      const { view, fields } = (opts as { body: { view: string; fields: string[] } }).body;
      return reply({
        kind: "rows",
        tableID: table.id,
        definitionETag: table.definitionETag,
        fields: fieldHeaders(table, fields),
        viewID: view,
        viewETag: view === "follow" ? alternate.viewETag : table.defaultView.viewETag,
        queryRev: view === "follow" ? alternate.queryRev : table.defaultView.queryRev,
        items: [],
        pagination: { has_more_before: false, has_more_after: false },
      }) as never;
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (_path, opts) => {
      const { requestID, widths } = (opts as { body: { requestID: string; widths: Record<string, number> } })
        .body;
      table = structuredClone(table);
      table.defaultView.view.widths = widths;
      table.defaultView.viewETag = table.views[0].viewETag = "dv2";
      return reply({
        status: "committed",
        committed: true,
        requestID,
        items: [
          { action: "updateView", status: "applied", nodeID: table.id, viewID: "default", viewETag: "dv2" },
        ],
      }) as never;
    });
    const router = library(table.id + initial, 15_000);
    await screen.findByRole("columnheader", { name: /^Amount/ });
    const depth = history.length;
    const amount = screen.getByRole("grid").querySelector<HTMLElement>('th[data-field="amount"] [role="separator"]')!;
    fireEvent.pointerDown(amount, { clientX: 0, button: 0, buttons: 1, pointerId: 1 });
    fireEvent.pointerMove(window, { clientX: 240, buttons: 1, pointerId: 1 });
    fireEvent.pointerUp(window, { clientX: 240, pointerId: 1 });
    await waitFor(() => expect(screen.getByRole("grid").querySelector("thead tr")?.getAttribute("style")).toContain("240px"));
    const add = async () => {
      const plus = await screen.findByRole<HTMLButtonElement>("button", { name: shellText("AddField") });
      await waitFor(() => expect(plus.disabled).toBe(false));
      plus.focus();
      fireEvent.keyDown(plus, { key: "Enter" });
      const menu = await screen.findAllByRole("menu");
      fireEvent.click(within(menu.at(-1)!).getAllByRole("menuitem", { name: /^Text$/ }).at(-1)!);
      const input = await screen.findByRole("textbox", { name: shellText("PropertyName") });
      fireEvent.change(input, { target: { value: "created" } });
      fireEvent.keyDown(input, { key: "Enter" });
      await screen.findByRole("columnheader", { name: /^created/ });
    };
    if (scenario === "add-on-A" || scenario === "external-before-back") await add();
    fireEvent.keyDown(screen.getByRole("tab", { name: "Follow-up" }), { key: "Enter" });
    await waitFor(() => expect(screen.getByRole("tab", { selected: true }).textContent).toBe("Follow-up"));
    if (scenario === "add-on-B") await add();
    if (scenario === "external-before-back") {
      table = structuredClone(table);
      table.defaultView.viewETag = table.views[0].viewETag = "external";
    }
    await act(() => history.back());
    await waitFor(() =>
      expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("default"),
    );
    if (scenario === "external-before-back") {
      await screen.findByText(shellText("ReadMismatch"));
      expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("dv3");
      expect(screen.queryByRole("columnheader", { name: /^Amount/ })).toBeNull();
      return;
    }
    await waitFor(() =>
      expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe(table.defaultView.viewETag),
    );
    await screen.findByRole("columnheader", { name: /^Amount/ });
    expect(screen.getByRole("grid").querySelector("thead tr")?.getAttribute("style")).toContain("240px");
    expect(history.length).toBe(depth + 1);
    if (scenario !== "layout") {
      expect(screen.getByRole("columnheader", { name: /^created/ })).toBeTruthy();
      await act(() => router.navigate({ href: `/workspace?nodeID=${table.id}&view=default&viewETag=dv2` }));
      await screen.findByText(shellText("ReadMismatch"));
      expect(screen.queryByRole("columnheader", { name: /^Amount/ })).toBeNull();
    }
    await act(() => router.navigate({ href: `/workspace?nodeID=${table.id}&view=default&viewETag=wrong` }));
    await screen.findByText(shellText("ReadMismatch"));
    expect(screen.queryByRole("columnheader", { name: /^Amount/ })).toBeNull();
  },
);

it.each([false, true])("preserves a document draft through a failed refresh and Retry (rejected write: %s)", async (rejected) => {
  const doc = { id: "a", path: folder.path + "/a.md", kind: "document", etag: "a1", content: "First draft" };
  let status = 200;
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
    if (endpoint.endsWith("/list")) return reply([]);
    if (status !== 200) return { error: { message: `Read failed ${status}` }, response: new Response(null, { status }) };
    return reply(doc);
  });
  const save = vi.spyOn(client, "PUT").mockResolvedValue(reply({ status: "failed", error: { code: "etag_conflict", message: "Stale edit" }, items: [] }) as never);
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  library(doc.id, 0, queries);
  await screen.findByRole("textbox", { name: shellText("DocVisualBody") });
  const more = screen.getByRole("button", { name: shellText("ShellPageActions") });
  more.focus();
  fireEvent.keyDown(more, { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("ViewMarkdownSource") }));
  fireEvent.change(await screen.findByRole("textbox", { name: shellText("Document") }), { target: { value: "Unsaved draft" } });
  if (rejected) {
    fireEvent.keyDown(window, { key: "s", metaKey: true });
    await screen.findByText(shellText("DocumentConflict"));
  }
  status = 503;
  await act(() => queries.invalidateQueries({ queryKey: ["workspace-node"] }));
  await screen.findByText("Read failed 503");
  if (rejected) {
    status = 404;
    fireEvent.click(button(wt("Retry")));
    await screen.findByText("Read failed 404");
    expect(screen.queryByRole("textbox", { name: shellText("Document") })).toBeNull();
    expect(screen.queryByRole("button", { name: wt("Save") })).toBeNull();
  }
  status = 200;
  fireEvent.click(button(wt("Retry")));
  expect((await screen.findByRole<HTMLTextAreaElement>("textbox", { name: shellText("Document") })).value).toBe("Unsaved draft");
  expect(doc.content).toBe("First draft");
  expect(save).toHaveBeenCalledTimes(rejected ? 1 : 0);
  expect(!!screen.queryByRole("button", { name: shellText("LoadLatest") })).toBe(rejected);
});

it.each(["discard", "save", "reject", "unknown"])(
  "saves an edited document before leaving for its folder and asks on failure: %s",
  async (decision) => {
    const created = {
      id: "a",
      path: folder.path + "/a.md",
      kind: "document",
      content: "First draft",
      etag: "a1",
    };
    const draft = "Never saved";
    let requestID = "";
    const committed = () => ({
      requestID,
      status: "committed",
      items: [{ nodeID: created.id, etag: created.etag }],
    });
    const get = vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
      if (endpoint.endsWith("/{requestID}")) return reply(committed());
      const target = (options as { params?: { query?: { nodeID?: string } } })?.params?.query;
      return reply(endpoint.endsWith("/list") ? [created] : target?.nodeID === created.id ? created : folder);
    });
    const put = vi.spyOn(client, "PUT").mockImplementation(async (_path, options) => {
      requestID = (options as { body: { requestID: string } }).body.requestID;
      if (decision === "unknown") throw new TypeError("Lost reply");
      return reply(decision === "save" ? committed() : { status: "failed", error: { code: "etag_conflict", message: "Changed" }, items: [] }) as never;
    });
    const router = library(created.id);
    await screen.findByRole("textbox", { name: shellText("DocVisualBody") });
    const more = screen.getByRole("button", { name: shellText("ShellPageActions") });
    more.focus();
    fireEvent.keyDown(more, { key: "Enter" });
    fireEvent.click(await screen.findByRole("menuitem", { name: shellText("ViewMarkdownSource") }));
    fireEvent.change(await screen.findByRole("textbox", { name: shellText("Document") }), {
      target: { value: draft },
    });
    const parent = within(screen.getByRole("navigation", { name: shellText("ShellBreadcrumb") })).getByRole("button", {
      name: "Review",
    });
    expect(put).not.toHaveBeenCalled();
    fireEvent.click(parent);
    if (decision !== "save") {
      const first = within(await screen.findByRole("dialog"));
      for (const label of ["KeepEditing", "Discard", "SaveLeave"] as const)
        expect(first.getByRole("button", { name: wt(label) })).toBeTruthy();
      expect(put).toHaveBeenCalledTimes(1);
      fireEvent.click(first.getByRole("button", { name: wt("KeepEditing") }));
      expect(screen.getByDisplayValue(draft)).toBeTruthy();
      expect(router.state.location.href).toBe(`/workspace?nodeID=${created.id}`);
    }
    if (decision === "unknown") {
      const check = await screen.findByRole("button", { name: wt("CheckReceipt") });
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(screen.getByDisplayValue(draft)).toBeTruthy();
      fireEvent.click(check);
      await waitFor(() =>
        expect(get).toHaveBeenCalledWith(
          "/api/v1/workspace/writes/{requestID}",
          expect.objectContaining({ params: { path: { requestID } } }),
        ),
      );
      await waitFor(() => expect(screen.queryByRole("button", { name: wt("CheckReceipt") })).toBeNull());
      fireEvent.click(parent);
    } else if (decision === "discard") {
      fireEvent.click(parent);
      fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Discard") }));
    }
    if (decision === "reject") {
      await screen.findByRole("button", { name: shellText("LoadLatest") });
      expect(screen.getByDisplayValue(draft)).toBeTruthy();
    } else {
      await screen.findByRole("button", { name: shellText("New") });
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(screen.queryByRole("textbox", { name: shellText("Document") })).toBeNull();
      expect(await screen.findByRole("button", { name: "a" })).toBeTruthy();
    }
    expect(put).toHaveBeenCalledWith("/api/v1/workspace/files", {
      body: {
        requestID: expect.any(String),
        ref: { nodeID: created.id, admissionPath: created.path },
        content: draft,
        ifMatch: created.etag,
      },
    });
    expect(put).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(router.state.location.href).toBe("/workspace?nodeID=" + (decision === "reject" ? created.id : folder.id)));
  },
);

it("asks before history leaves an unsaved document draft", async () => {
  const doc = { id: "a", path: folder.path + "/a.md", kind: "document", etag: "a1", content: "First draft" };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => reply(endpoint.endsWith("/list") ? [doc] : doc));
  const put = vi.spyOn(client, "PUT").mockResolvedValue(reply({ status: "committed", items: [] }) as never);
  const router = library(doc.id);
  await screen.findByRole("textbox", { name: shellText("DocVisualBody") });
  await act(() => router.navigate({ href: "/workspace" }));
  await act(() => router.navigate({ href: `/workspace?nodeID=${doc.id}` }));
  await act(() => router.navigate({ href: "/workspace" }));
  await act(() => router.history.back());
  await waitFor(() => expect(router.state.location.href).toBe(`/workspace?nodeID=${doc.id}`));
  await screen.findByRole("textbox", { name: shellText("DocVisualBody") });
    const more = screen.getByRole("button", { name: shellText("ShellPageActions") });
  more.focus();
  fireEvent.keyDown(more, { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("ViewMarkdownSource") }));
  const draft = "History draft stays local";
  fireEvent.change(await screen.findByRole("textbox", { name: shellText("Document") }), { target: { value: draft } });
  await act(() => router.history.back());
  const firstPrompt = within(await screen.findByRole("dialog"));
  expect(put).not.toHaveBeenCalled();
  fireEvent.click(firstPrompt.getByRole("button", { name: wt("KeepEditing") }));
  expect(screen.getByDisplayValue(draft)).toBeTruthy();
  expect(router.state.location.href).toBe(`/workspace?nodeID=${doc.id}`);
  await waitFor(() => expect(window.history.state.__TSR_index).toBe(2));
  await act(() => router.history.back());
  fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: wt("Discard") }));
  await waitFor(() => expect(router.state.location.href).toBe("/workspace"));
  expect(put).not.toHaveBeenCalled();
});

it("shows the exact numeric literal and original key in a standalone receipt lookup", async () => {
  const id = "01a20177-f034-7825-acab-94bb7b5ea1a7";
  const envelope = `{"code":"ok","data":{"requestID":"${id}","status":"committed","items":[{"status":"applied","values":{"quantity":9007199254740993}}]}}`;
  const get = vi
    .spyOn(client, "GET")
    .mockImplementation(async (_path, options?: { parseAs?: string }) => ({
      data: options?.parseAs === "text" ? envelope : JSON.parse(envelope),
      response: new Response(),
    }));
  const post = vi.spyOn(client, "POST");
  const router = library();
  await act(async () => { await router.navigate({ href: "/workspace?receipt=1" }); });
  fireEvent.change(await screen.findByRole("textbox", { name: wt("ReceiptLookup") }), {
    target: { value: id },
  });
  fireEvent.click(button(wt("Open")));
  const receipt = await screen.findByRole("region", { name: wt("Receipt") });
  expect(within(receipt).getByText(id)).toBeTruthy();
  expect(receipt.textContent).toContain('"quantity": 9007199254740993');
  expect(get).toHaveBeenCalledWith(
    "/api/v1/workspace/writes/{requestID}",
    expect.objectContaining({ params: { path: { requestID: id } } }),
  );
  expect(post).not.toHaveBeenCalled();
});

it.each([["row", "clean"], ["view", "clean"], ["row", "dirty"], ["row", "pending"]])(
  "restores the Library table and its opened %s through Back and Forward (%s)",
  async (target, draft) => {
    const table = { ...tableFixture, path: folder.path + "/orders.data" },
      rowID = "r101";
    const tableNode = { ...gridNode, path: table.path, definition: table };
    const alternate = {
      ...table.defaultView,
      viewETag: "v1",
      queryRev: "fq1",
      isDefault: false,
      view: { ...table.defaultView.view, id: "follow", name: "Follow-up", hidden: ["amount"] },
    };
    const row = { rowID, etag: "r1", values: { name: "One" } };
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options) => {
      if (endpoint.endsWith("/list")) {
        const path = (options as { params: { query: { path: string } } }).params.query.path;
        return reply(path === "/" ? [dataDirectory] : path === "/data" ? [folder] : [tableNode]);
      }
      if (endpoint.endsWith("/files"))
        return reply(
          (options as { params: { query: { nodeID?: string } } }).params.query.nodeID === table.id
            ? tableNode
            : folder,
        );
      return reply(endpoint.endsWith("/{vid}") ? alternate : table) as never;
    });
    vi.spyOn(client, "POST").mockImplementation(async (_endpoint, options) => {
      const { view, fields, rows } = (
        options as { body: { view?: string; fields: string[]; rows?: string[] } }
      ).body;
      const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields) };
      const projectedRow = { ...row, values: Object.fromEntries(Object.entries(row.values).filter(([field]) => fields.includes(field))) };
      return reply(
        rows
          ? { ...base, kind: "exact", items: rows.map(() => ({ row })) }
          : {
              ...base,
              kind: "rows",
              viewID: view,
              viewETag: view === "follow" ? "v1" : "dv1",
              queryRev: view === "follow" ? "fq1" : "dq1",
              items: [projectedRow],
              pagination: { has_more_before: false, has_more_after: false },
            },
      ) as never;
    });
    const router = library(folder.id);
    const patch = vi.spyOn(client, "PATCH");
    const entry = await screen.findByRole("button", { name: "orders" });
    const depth = history.length;
    expect(history.length).toBe(depth);
    fireEvent.click(entry);
    const view = () => screen.getByRole("tab", { selected: true }).textContent;
    const route = () => new URL(router.state.location.href, window.location.origin).searchParams;
    const inspectOpenedRow = async () => {
      const panel = within(await screen.findByRole("region", { name: shellText("Details") }));
      fireEvent.click(await panel.findByRole("button", { name: "One" }));
      return panel.findByDisplayValue("One");
    };
    await screen.findByRole("columnheader", { name: /^Amount/ });
    expect(view()).toBe(table.defaultView.view.name);
    if (target === "row") {
      await screen.findByRole("gridcell", { name: `Name · ${rowID}` });
      const menu = await screen.findByRole<HTMLButtonElement>("button", {
        name: `${shellText("RowMenu")} ${rowID}`,
      });
      await waitFor(() => expect(menu.disabled).toBe(false));
      fireEvent.click(menu);
      fireEvent.click(screen.getByRole("menuitem", { name: shellText("Details") }));
      fireEvent.click(await screen.findByRole("button", { name: tableText("FullPage") }));
      const editor = await inspectOpenedRow();
      if (draft === "dirty") fireEvent.change(editor, { target: { value: "One unsent edit" } });
      if (draft === "pending") {
        let loseWrite!: () => void;
        patch.mockImplementationOnce(() => new Promise((_resolve, reject) => { loseWrite = () => reject(new TypeError("response lost")); }));
        const get = mockGet().getMockImplementation()!;
        let finishCheck!: (response: never) => void;
        const checked: string[] = [];
        mockGet().mockImplementation((endpoint, options) => {
          if (!endpoint.endsWith("/writes/{requestID}")) return get(endpoint, options);
          checked.push((options as { params: { path: { requestID: string } } }).params.path.requestID);
          return new Promise(resolve => { finishCheck = resolve; });
        });
        fireEvent.change(editor, { target: { value: "Full page draft" } });
        fireEvent.keyDown(editor, { key: "Enter" });
        expect(patch).toHaveBeenCalledTimes(1);
        const requestID = (patch.mock.calls[0][1] as { headers: Record<string, string> }).headers["Idempotency-Key"];
        const tableHref = new URL(router.state.location.href, window.location.origin);
        tableHref.searchParams.delete("row");
        const leaveRow = async () => { history.push(tableHref.pathname + tableHref.search); };
        await act(leaveRow);
        expect(route().get("row")).toBe(rowID);
        await act(async () => loseWrite());
        const recovery = await screen.findByRole("dialog", { name: tableText("WriteStatus") });
        fireEvent.click(within(recovery).getByRole("button", { name: tableText("CheckResult") }));
        await act(leaveRow);
        expect(route().get("row")).toBe(rowID);
        expect(screen.getByRole("button", { name: "Full page draft" })).toBeTruthy();
        expect(checked).toEqual([requestID]);
        expect(patch).toHaveBeenCalledTimes(1);
        row.values.name = "Full page draft";
        await act(async () => finishCheck(reply({ status: "committed", requestID, items: [{ rowID, values: row.values }] }) as never));
        await waitFor(() => expect(screen.queryByRole("dialog", { name: tableText("WriteStatus") })).toBeNull());
        await act(() => history.back());
        await waitFor(() => expect([route().get("nodeID"), route().get("row")]).toEqual([table.id, null]));
        await screen.findByText("Full page draft");
        await act(() => history.forward());
        const panel = within(await screen.findByRole("region", { name: shellText("Details") }));
        await panel.findByRole("button", { name: "Full page draft" });
        expect(patch).toHaveBeenCalledTimes(1);
        return;
      }
    } else {
      fireEvent.keyDown(screen.getByRole("tab", { name: "Follow-up" }), { key: "Enter" });
      await screen.findByRole("columnheader", { name: /^Score/ });
    }
    const opened = route();
    await act(() => history.back());
    if (draft === "dirty") {
      const dialog = await screen.findByRole("alertdialog", { name: tableText("Unsaved") });
      const keep = within(dialog).getByRole("button", { name: tableText("KeepEditing") });
      await waitFor(() => expect(document.activeElement).toBe(keep));
      fireEvent.click(keep);
      await waitFor(() => expect(document.activeElement).toBe(screen.getByDisplayValue("One unsent edit")));
      expect(route().toString()).toBe(opened.toString());
      expect(patch).not.toHaveBeenCalled();
      await act(() => history.back());
      const confirm = await screen.findByRole("alertdialog");
      fireEvent.click(within(confirm).getByRole("button", { name: tableText("Discard") }));
    }
    await waitFor(() => expect(route().get("row"), router.state.location.href).not.toBe(rowID));
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: shellText("Details") }) ?? screen.queryByRole("columnheader", { name: /^Score/ })).toBeNull(),
    );
    expect(route().get("nodeID"), "Back returns to the table, not its directory").toBe(table.id);
    expect(view()).toBe(table.defaultView.view.name);
    expect(screen.getByRole("columnheader", { name: /^Amount/ })).toBeTruthy();
    expect(opened.get(target)).toBe(target === "row" ? rowID : "follow");
    if (draft === "dirty") {
      await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("textbox", { name: tableText("TableSelectionProxy") })));
      expect(patch).not.toHaveBeenCalled();
    }
    await act(() => history.forward());
    if (target === "row") {
      await inspectOpenedRow();
    } else {
      await screen.findByRole("columnheader", { name: /^Score/ });
      expect(view()).toBe(alternate.view.name);
    }
    expect(route().toString()).toBe(opened.toString());
  },
);

it("guards reload, Back, and leaving a table with a failed cell draft and keeps the draft on Keep editing", async () => {
  const user = userEvent.setup();
  const table = { ...tableFixture, path: folder.path + "/orders.data" };
  const tableNode = { ...gridNode, path: table.path, definition: table };
  const row = { rowID: "r1", etag: "e1", values: { name: "Original", amount: 10 } };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options) => {
    if (endpoint.endsWith("/list")) return reply([tableNode]) as never;
    if (endpoint.endsWith("/files")) {
      const nodeID = (options as { params: { query: { nodeID?: string } } }).params.query.nodeID;
      return reply(nodeID === table.id ? tableNode : folder) as never;
    }
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_endpoint, options) => {
    const { view, fields, rows } = (options as { body: { view?: string; fields: string[]; rows?: string[] } }).body;
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields) };
    const projectedRow = { ...row, values: Object.fromEntries(Object.entries(row.values).filter(([field]) => fields.includes(field))) };
    return reply(rows ? { ...base, kind: "exact", items: [{ row: projectedRow }] } : {
      ...base, kind: "rows", viewID: view, viewETag: "dv1", queryRev: "dq1", items: [projectedRow], pagination: { has_more_before: false, has_more_after: false },
    }) as never;
  });
  vi.spyOn(client, "PATCH").mockRejectedValue(new TypeError("service stopped"));

  const router = library(folder.id);
  fireEvent.click(await screen.findByRole("button", { name: "orders" }));
  const cell = await screen.findByRole("gridcell", { name: "Name · r1" });
  await user.dblClick(cell);
  const editor = screen.getByRole("textbox", { name: "Name" });
  await user.clear(editor);
  await user.type(editor, "Unsaved failed draft");
  await user.click(screen.getByRole("gridcell", { name: "Amount · r1" }));
  await screen.findByRole("dialog", { name: tableText("WriteStatus") });
  await user.keyboard("{Escape}");

  const reloadEvent = new Event("morning:reload", { cancelable: true });
  act(() => { window.dispatchEvent(reloadEvent); });
  expect(reloadEvent.defaultPrevented).toBe(true);
  const reloadDialog = await screen.findByRole("alertdialog");
  await user.click(within(reloadDialog).getByRole("button", { name: tableText("KeepEditing") }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(cell.textContent).toContain("Unsaved failed draft");

  await act(() => router.history.back());
  const backDialog = await screen.findByRole("alertdialog");
  await user.click(within(backDialog).getByRole("button", { name: tableText("KeepEditing") }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(router.state.location.href).toBe(`/workspace?nodeID=${table.id}`);
  expect(cell.textContent).toContain("Unsaved failed draft");

  await act(() => router.history.back());
  const discardDialog = await screen.findByRole("alertdialog");
  await user.click(within(discardDialog).getByRole("button", { name: tableText("Discard") }));
  await waitFor(() => expect(router.state.location.href).toBe(`/workspace?nodeID=${folder.id}`));
});

it("guards morning:reload for an unsaved document draft and keeps it on Keep editing", async () => {
  const doc = { id: "a", path: folder.path + "/a.md", kind: "document", etag: "a1", content: "First draft" };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => reply(endpoint.endsWith("/list") ? [doc] : doc) as never);
  const put = vi.spyOn(client, "PUT").mockRejectedValue(new TypeError("service stopped"));
  library(doc.id);
  await screen.findByRole("textbox", { name: shellText("DocVisualBody") });
  const more = screen.getByRole("button", { name: shellText("ShellPageActions") });
  more.focus();
  fireEvent.keyDown(more, { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("ViewMarkdownSource") }));
  const draft = "Reload guarded doc draft";
  fireEvent.change(await screen.findByRole("textbox", { name: shellText("Document") }), { target: { value: draft } });

  const reloadEvent = new Event("morning:reload", { cancelable: true });
  act(() => { window.dispatchEvent(reloadEvent); });
  expect(reloadEvent.defaultPrevented).toBe(true);
  const dialog = within(await screen.findByRole("dialog"));
  expect(put).not.toHaveBeenCalled();
  fireEvent.click(dialog.getByRole("button", { name: wt("KeepEditing") }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(screen.getByDisplayValue(draft)).toBeTruthy();
});

it("allows Library view tab switches with in-flight optimistic inserts and cell writes while still blocking leaving the table", async () => {
  const user = userEvent.setup();
  const table = structuredClone({ ...tableFixture, path: folder.path + "/orders.data" });
  table.defaultView.view.hidden = [];
  const follow = {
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
  const tableNode = { ...gridNode, path: table.path, definition: table };
  const rows = [
    { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } as Record<string, unknown> },
    { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 3, score: 0.25 } as Record<string, unknown> },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options: unknown) => {
    if (endpoint.endsWith("/list")) return reply([tableNode]) as never;
    if (endpoint.endsWith("/files")) {
      const query = (options as { params?: { query?: { nodeID?: string; path?: string } } })?.params?.query;
      return reply(query?.nodeID === table.id || query?.path === table.path ? tableNode : folder) as never;
    }
    if (endpoint.endsWith("/{vid}")) return reply(structuredClone(follow)) as never;
    return reply(structuredClone(table)) as never;
  });
  let releaseInsert!: () => void;
  let insertStarted = false;
  const insertGate = new Promise<void>(resolve => { releaseInsert = resolve; });
  vi.spyOn(client, "POST").mockImplementation(async (endpoint: string, options: unknown) => {
    const body = (options as { body: { view?: string; fields?: string[]; rows?: (string | Record<string, unknown>)[]; position?: { after?: string } } }).body;
    if (endpoint.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertStarted = true;
      await insertGate;
      const created = { rowID: "r-new-library", etag: "e-new", values: {} as Record<string, unknown> };
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, created);
      return reply({ status: "committed", items: [{ action: "insert", rowID: created.rowID, etag: created.etag }] }) as never;
    }
    const fields = body.fields ?? [];
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields) };
    const project = (row: typeof rows[number]) => ({ ...row, values: Object.fromEntries(Object.entries(row.values).filter(([key]) => fields.includes(key))) });
    if (Array.isArray(body.rows)) {
      return reply({ ...base, kind: "exact", items: body.rows.filter((id): id is string => typeof id === "string").map(id => ({ row: project(rows.find(item => item.rowID === id)!) })) }) as never;
    }
    return reply({
      ...base,
      kind: "rows",
      viewID: body.view,
      viewETag: body.view === "follow" ? follow.viewETag : table.defaultView.viewETag,
      queryRev: body.view === "follow" ? follow.queryRev : table.defaultView.queryRev,
      items: rows.map(project),
      total: rows.length,
      pagination: { has_more_before: false, has_more_after: false },
    }) as never;
  });
  let releaseCellWrite!: () => void;
  let cellWriteHeld = false;
  const cellWriteGate = new Promise<void>(resolve => { releaseCellWrite = resolve; });
  vi.spyOn(client, "PATCH").mockImplementation(async (_endpoint: string, options: unknown) => {
    const { updates } = (options as { body: { updates: { row: string; set?: Record<string, unknown> }[] } }).body;
    const update = updates[0];
    if (!cellWriteHeld && update.row === "r1" && update.set?.name === "Updated in Library") {
      cellWriteHeld = true;
      await cellWriteGate;
    }
    const target = rows.find(item => item.rowID === update.row)!;
    Object.assign(target.values, update.set);
    target.etag = `${target.etag}-next`;
    return reply({ status: "committed", items: [{ rowID: target.rowID, values: target.values, etag: target.etag }] }) as never;
  });

  const router = library(folder.id);
  fireEvent.click(await screen.findByRole("button", { name: "orders" }));
  await screen.findByRole("gridcell", { name: "Name · r1" });

  await user.dblClick(screen.getByRole("gridcell", { name: "Name · r1" }));
  const cellEditor = await screen.findByRole("textbox", { name: "Name" });
  await user.clear(cellEditor);
  await user.type(cellEditor, "Updated in Library{Enter}");
  await waitFor(() => expect(cellWriteHeld).toBe(true));

  await user.click(screen.getByRole("gridcell", { name: "Name · r1" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Pending library row{Enter}");
  await waitFor(() => expect(insertStarted).toBe(true));
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("Pending library row");

  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("follow"));
  expect(screen.getByRole("tab", { selected: true }).textContent).toBe("Follow-up");
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("Pending library row");
  expect(screen.getByRole("gridcell", { name: "Name · r1" }).textContent).toContain("Updated in Library");

  const parentFolder = within(screen.getByRole("navigation", { name: shellText("ShellBreadcrumb") })).getByRole("button", { name: "Review" });
  await user.click(parentFolder);
  expect(new URLSearchParams(router.state.location.searchStr).get("nodeID")).toBe(table.id);
  expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("follow");

  await act(async () => {
    releaseInsert();
    releaseCellWrite();
  });
  await waitFor(() => expect(rows.find(row => row.rowID === "r-new-library")?.values.name).toBe("Pending library row"));
  await waitFor(() => expect(rows.find(row => row.rowID === "r1")?.values.name).toBe("Updated in Library"));

  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("default"));
  expect(await screen.findByText("Pending library row")).toBeTruthy();
  expect(screen.getByText("Updated in Library")).toBeTruthy();
});

it("allows Library view tab switches with failed retryable inserts and cell writes while guarding folder leave and reload", async () => {
  const user = userEvent.setup();
  const table = structuredClone({ ...tableFixture, path: folder.path + "/orders.data" });
  table.defaultView.view.hidden = [];
  const follow = {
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
  const tableNode = { ...gridNode, path: table.path, definition: table };
  const rows = [
    { rowID: "r1", etag: "e1", values: { name: "Dune", amount: 15, score: 0.5 } as Record<string, unknown> },
    { rowID: "r2", etag: "e2", values: { name: "Beta", amount: 3, score: 0.25 } as Record<string, unknown> },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options: unknown) => {
    if (endpoint.endsWith("/list")) return reply([tableNode]) as never;
    if (endpoint.endsWith("/files")) {
      const query = (options as { params?: { query?: { nodeID?: string; path?: string } } })?.params?.query;
      return reply(query?.nodeID === table.id || query?.path === table.path ? tableNode : folder) as never;
    }
    if (endpoint.endsWith("/{vid}")) return reply(structuredClone(follow)) as never;
    return reply(structuredClone(table)) as never;
  });
  let failInsert = true;
  let failCell = true;
  const insertKeys: string[] = [];
  vi.spyOn(client, "POST").mockImplementation(async (endpoint: string, options: unknown) => {
    const body = (options as { body: { view?: string; fields?: string[]; rows?: (string | Record<string, unknown>)[]; position?: { after?: string } }; headers?: Record<string, string> }).body;
    if (endpoint.endsWith("/{id}/rows") && Array.isArray(body.rows) && typeof body.rows[0] !== "string") {
      insertKeys.push((options as { headers?: Record<string, string> }).headers?.["Idempotency-Key"] ?? "");
      if (failInsert) throw new TypeError("insert offline");
      const created = { rowID: "r-retried-library", etag: "e-retried", values: {} as Record<string, unknown> };
      const afterID = body.position?.after;
      const at = afterID ? rows.findIndex(item => item.rowID === afterID) + 1 : rows.length;
      rows.splice(at, 0, created);
      return reply({ status: "committed", items: [{ action: "insert", rowID: created.rowID, etag: created.etag }] }) as never;
    }
    const fields = body.fields ?? [];
    const base = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, fields) };
    const project = (row: typeof rows[number]) => ({ ...row, values: Object.fromEntries(Object.entries(row.values).filter(([key]) => fields.includes(key))) });
    if (Array.isArray(body.rows)) {
      return reply({ ...base, kind: "exact", items: body.rows.filter((id): id is string => typeof id === "string").map(id => ({ row: project(rows.find(item => item.rowID === id)!) })) }) as never;
    }
    return reply({
      ...base,
      kind: "rows",
      viewID: body.view,
      viewETag: body.view === "follow" ? follow.viewETag : table.defaultView.viewETag,
      queryRev: body.view === "follow" ? follow.queryRev : table.defaultView.queryRev,
      items: rows.map(project),
      total: rows.length,
      pagination: { has_more_before: false, has_more_after: false },
    }) as never;
  });
  vi.spyOn(client, "PATCH").mockImplementation(async (_endpoint: string, options: unknown) => {
    if (failCell) throw new TypeError("cell offline");
    const { updates } = (options as { body: { updates: { row: string; set?: Record<string, unknown> }[] } }).body;
    const update = updates[0];
    const target = rows.find(item => item.rowID === update.row)!;
    Object.assign(target.values, update.set);
    target.etag = `${target.etag}-next`;
    return reply({ status: "committed", items: [{ rowID: target.rowID, values: target.values, etag: target.etag }] }) as never;
  });

  const router = library(folder.id);
  fireEvent.click(await screen.findByRole("button", { name: "orders" }));
  await screen.findByRole("gridcell", { name: "Name · r1" });

  await user.dblClick(screen.getByRole("gridcell", { name: "Name · r1" }));
  const cellEditor = await screen.findByRole("textbox", { name: "Name" });
  await user.clear(cellEditor);
  await user.type(cellEditor, "Failed library cell{Enter}");
  await screen.findByRole("dialog", { name: tableText("WriteStatus") });
  await user.keyboard("{Escape}");

  await user.click(screen.getByRole("gridcell", { name: "Name · r2" }));
  await user.keyboard("{Shift>}{Enter}{/Shift}Failed library insert{Enter}");
  const failedInsertCell = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  await within(failedInsertCell).findByRole("button", { name: tableText("NotSaved") });
  expect(insertKeys).toHaveLength(1);

  await user.click(screen.getByRole("tab", { name: "Follow-up" }));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("follow"));
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(screen.getByRole("tab", { selected: true }).textContent).toBe("Follow-up");
  expect(screen.getByRole("gridcell", { name: /^Name · pending-/ }).textContent).toContain("Failed library insert");
  expect(screen.getByRole("gridcell", { name: "Name · r1" }).textContent).toContain("Failed library cell");

  const reloadEvent = new Event("morning:reload", { cancelable: true });
  act(() => { window.dispatchEvent(reloadEvent); });
  expect(reloadEvent.defaultPrevented).toBe(true);
  const reloadDialog = await screen.findByRole("alertdialog");
  await user.click(within(reloadDialog).getByRole("button", { name: tableText("KeepEditing") }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());

  const parentFolder = within(screen.getByRole("navigation", { name: shellText("ShellBreadcrumb") })).getByRole("button", { name: "Review" });
  await user.click(parentFolder);
  const leaveDialog = await screen.findByRole("alertdialog");
  await user.click(within(leaveDialog).getByRole("button", { name: tableText("KeepEditing") }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(new URLSearchParams(router.state.location.searchStr).get("nodeID")).toBe(table.id);
  expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("follow");

  await user.click(screen.getByRole("tab", { name: "Orders" }));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("view")).toBe("default"));
  expect(screen.queryByRole("alertdialog")).toBeNull();
  const preservedInsert = await screen.findByRole("gridcell", { name: /^Name · pending-/ });
  expect(preservedInsert.textContent).toContain("Failed library insert");
  expect(screen.getByRole("gridcell", { name: "Name · r1" }).textContent).toContain("Failed library cell");

  failInsert = false;
  failCell = false;
  await user.click(within(preservedInsert).getByRole("button", { name: tableText("NotSaved") }));
  const insertPopover = await screen.findByRole("dialog", { name: tableText("WriteStatus") });
  await user.click(within(insertPopover).getByRole("button", { name: tableText("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r-retried-library")?.values.name).toBe("Failed library insert"));
  expect(insertKeys).toEqual([insertKeys[0], insertKeys[0]]);

  const preservedCell = screen.getByRole("gridcell", { name: "Name · r1" });
  await user.click(within(preservedCell).getByRole("button", { name: tableText("NotSaved") }));
  const cellPopover = await screen.findByRole("dialog", { name: tableText("WriteStatus") });
  await user.click(within(cellPopover).getByRole("button", { name: tableText("Retry") }));
  await waitFor(() => expect(rows.find(row => row.rowID === "r1")?.values.name).toBe("Failed library cell"));
});

it("advances pinned route viewETag on ViewSession row height change without ReadMismatch or row data requests (Opus M1)", async () => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  table.defaultView.view.hidden = [];
  table.defaultView.viewETag = table.views[0].viewETag = "dv1";
  table.defaultView.queryRev = table.views[0].queryRev = "dq1";
  let rowPostCount = 0;

  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
    if (endpoint.endsWith("/list")) return reply([]) as never;
    if (endpoint.endsWith("/files")) return reply({ ...gridNode, definition: table }) as never;
    if (endpoint.endsWith("/{vid}")) return reply(structuredClone(table.defaultView)) as never;
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { fields?: string[]; view?: string; aggregate?: unknown[] } }).body;
    if (body.aggregate) {
      return reply({ kind: "aggregate", items: [{ total: 1 }], pagination: { has_more_before: false, has_more_after: false } }) as never;
    }
    rowPostCount += 1;
    const fields = body.fields ?? [];
    const rawValues: Record<string, unknown> = { name: "Alpha", amount: 10, score: 5 };
    const values = Object.fromEntries(fields.filter(id => id in rawValues).map(id => [id, rawValues[id]]));
    return reply({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 0,
      fields: fieldHeaders(table, fields),
      viewID: body.view ?? "default",
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      items: [{ rowID: "r1", etag: "e1", values }],
      total: 1,
      offset: 0,
      hasMore: false,
    }) as never;
  });
  vi.spyOn(client, "PATCH").mockImplementation(async (_path, options) => {
    const body = (options as { body: { ifViewETag?: string; rowHeight?: string } }).body;
    expect(body.ifViewETag).toBe("dv1");
    expect(body.rowHeight).toBe("medium");
    table.defaultView.view.rowHeight = "medium";
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    return reply({
      status: "committed",
      committed: true,
      requestID: "req-row-height",
      items: [{ action: "updateView", status: "applied", nodeID: table.id, viewID: "default", viewETag: "dv2" }],
    }) as never;
  });

  const queries = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0 } } });
  const router = library(`${table.id}&view=default&viewETag=dv1`, 0, queries);
  await screen.findByRole("grid", { name: "Orders" });
  await waitFor(() => expect(rowPostCount).toBeGreaterThan(0));
  const postsBeforeDensity = rowPostCount;

  await user.click(screen.getByRole("button", { name: tableText("RowHeight") }));
  await user.click(await screen.findByRole("menuitem", { name: tableText("RowHeightMedium") }));

  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("dv2"));
  expect(screen.getByRole("grid", { name: "Orders" })).toBeTruthy();
  expect(screen.queryByText(shellText("ReadMismatch"))).toBeNull();
  expect(rowPostCount).toBe(postsBeforeDensity);
  await waitFor(() => expect(queries.getQueryData(tableKeys.view(table.id, "default", "dv1"))).toBeUndefined());
});

it("shows a warning toast when ViewSession presentation retry still conflicts (Opus C1)", async () => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  table.defaultView.view.hidden = [];
  table.defaultView.viewETag = table.views[0].viewETag = "dv1";
  table.defaultView.queryRev = table.views[0].queryRev = "dq1";
  const warnSpy = vi.spyOn(toast, "warning").mockImplementation(() => "" as never);

  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
    if (endpoint.endsWith("/list")) return reply([]) as never;
    if (endpoint.endsWith("/files")) return reply({ ...gridNode, definition: table }) as never;
    if (endpoint.endsWith("/{vid}")) {
      return reply({
        ...structuredClone(table.defaultView),
        viewETag: "dv2",
        view: { ...table.defaultView.view, rowHeight: "tall" },
      }) as never;
    }
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { fields?: string[]; view?: string; aggregate?: unknown[] } }).body;
    if (body.aggregate) {
      return reply({ kind: "aggregate", items: [{ total: 1 }], pagination: { has_more_before: false, has_more_after: false } }) as never;
    }
    const fields = body.fields ?? [];
    const rawValues: Record<string, unknown> = { name: "Alpha", amount: 10, score: 5 };
    const values = Object.fromEntries(fields.filter(id => id in rawValues).map(id => [id, rawValues[id]]));
    return reply({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 0,
      fields: fieldHeaders(table, fields),
      viewID: body.view ?? "default",
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      items: [{ rowID: "r1", etag: "e1", values }],
      total: 1,
      offset: 0,
      hasMore: false,
    }) as never;
  });
  vi.spyOn(client, "PATCH").mockImplementation(async () => ({
    data: undefined,
    error: { code: "workspace.etag_conflict", message: "View changed", data: { code: "etag_conflict", currentETag: "dv2" } },
    response: new Response(
      JSON.stringify({ code: "workspace.etag_conflict", message: "View changed", data: { code: "etag_conflict", currentETag: "dv2" } }),
      { status: 409, headers: { "content-type": "application/json" } },
    ),
  }) as never);

  const router = library(`${table.id}&view=default&viewETag=dv1`);
  await screen.findByRole("grid", { name: "Orders" });

  await user.click(screen.getByRole("button", { name: tableText("RowHeight") }));
  await user.click(await screen.findByRole("menuitem", { name: tableText("RowHeightMedium") }));

  await waitFor(() => expect(warnSpy).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("dv2"));
  expect(screen.getByRole("grid", { name: "Orders" })).toBeTruthy();
  expect(screen.queryByText(shellText("ReadMismatch"))).toBeNull();
});

it("notifies onViewETagChange without a router when ViewSession persists presentation changes (Opus M1)", async () => {
  const user = userEvent.setup();
  const table = structuredClone(tableFixture);
  table.defaultView.view.hidden = [];
  table.defaultView.viewETag = table.views[0].viewETag = "dv1";
  table.defaultView.queryRev = table.views[0].queryRev = "dq1";
  const changed: Array<[string, string]> = [];

  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
    if (endpoint.endsWith("/{vid}")) return reply(structuredClone(table.defaultView)) as never;
    return reply(structuredClone(table)) as never;
  });
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body: { fields?: string[]; view?: string; aggregate?: unknown[] } }).body;
    if (body.aggregate) {
      return reply({ kind: "aggregate", items: [{ total: 1 }], pagination: { has_more_before: false, has_more_after: false } }) as never;
    }
    const fields = body.fields ?? [];
    const rawValues: Record<string, unknown> = { name: "Alpha", amount: 10, score: 5 };
    const values = Object.fromEntries(fields.filter(id => id in rawValues).map(id => [id, rawValues[id]]));
    return reply({
      tableID: table.id,
      definitionETag: table.definitionETag,
      optionsRev: 0,
      fields: fieldHeaders(table, fields),
      viewID: body.view ?? "default",
      viewETag: table.defaultView.viewETag,
      queryRev: table.defaultView.queryRev,
      items: [{ rowID: "r1", etag: "e1", values }],
      total: 1,
      offset: 0,
      hasMore: false,
    }) as never;
  });
  vi.spyOn(client, "PATCH").mockImplementation(async () => {
    table.defaultView.view.rowHeight = "medium";
    table.defaultView.viewETag = table.views[0].viewETag = "dv2";
    return reply({
      status: "committed",
      committed: true,
      requestID: "req-no-router",
      items: [{ action: "updateView", status: "applied", nodeID: table.id, viewID: "default", viewETag: "dv2" }],
    }) as never;
  });

  function StandaloneGridHarness() {
    const [pins, setPins] = useState<Record<string, string>>({ default: "dv1" });
    return (
      <TableCoreGrid
        node={gridNode}
        viewID="default"
        viewETags={pins}
        onViewETagChange={(vid, etag) => {
          changed.push([vid, etag]);
          setPins(prev => ({ ...prev, [vid]: etag }));
        }}
      />
    );
  }

  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queries}>
      <StandaloneGridHarness />
    </QueryClientProvider>,
  );

  await screen.findByRole("grid", { name: "Orders" });
  await user.click(screen.getByRole("button", { name: tableText("RowHeight") }));
  await user.click(await screen.findByRole("menuitem", { name: tableText("RowHeightMedium") }));

  await waitFor(() => expect(changed).toEqual([["default", "dv2"]]));
  expect(screen.getByRole("grid", { name: "Orders" })).toBeTruthy();
  expect(screen.queryByText(shellText("ReadMismatch"))).toBeNull();
});

it("advances pinned route viewETag without ReadMismatch or redundant /rows/window refetches across Board, Calendar, and Gantt UI-only PATCHes", async () => {
  const user = userEvent.setup();
  const baseTable = structuredClone(tableFixture);
  const fields: Table["fields"] = [
    ...baseTable.fields,
    { id: "fld_status", name: "Status", kind: "select", description: "", writable: true, sortable: true, groupable: true, operators: ["eq", "in", "isEmpty"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: { options: [{ id: "opt_a", name: "Todo", color: "blue" }] } },
    { id: "fld_start", name: "Start", kind: "date", description: "", writable: true, sortable: true, groupable: false, operators: ["eq", "isEmpty"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: {} },
    { id: "fld_end", name: "End", kind: "date", description: "", writable: true, sortable: true, groupable: false, operators: ["eq", "isEmpty"], fullTextEligible: false, fullTextSelected: false, orderedIndex: true, membershipIndex: false, config: {} },
    { id: "fld_cover", name: "Cover", kind: "attachment", description: "", writable: true, sortable: false, groupable: false, operators: ["isEmpty"], fullTextEligible: false, fullTextSelected: false, orderedIndex: false, membershipIndex: true, config: {} },
  ];
  const fieldOrder = fields.map(f => f.id);
  const viewsByID: Record<string, Table["defaultView"]> = {
    default: {
      ...structuredClone(baseTable.defaultView),
      view: { ...baseTable.defaultView.view, fieldOrder, hidden: [] },
    },
    v_board: {
      isDefault: false,
      status: "ready",
      viewETag: "vb1",
      queryRev: "qb1",
      issues: [],
      view: { id: "v_board", name: "Board", layout: "board", groupByFieldID: "fld_status", fieldOrder, hidden: [], widths: {}, sort: [] },
    },
    v_cal: {
      isDefault: false,
      status: "ready",
      viewETag: "vc1",
      queryRev: "qc1",
      issues: [],
      view: { id: "v_cal", name: "Calendar", layout: "calendar", dateFieldID: "fld_start", endDateFieldID: "fld_end", calendarMode: "month", fieldOrder, hidden: [], widths: {}, sort: [] },
    },
    v_gantt: {
      isDefault: false,
      status: "ready",
      viewETag: "vg1",
      queryRev: "qg1",
      issues: [],
      view: { id: "v_gantt", name: "Gantt", layout: "gantt", dateFieldID: "fld_start", endDateFieldID: "fld_end", ganttScale: "month", ganttRowMode: "all_rows", fieldOrder, hidden: [], widths: {}, sort: [] },
    },
  };
  const table: Table = {
    ...baseTable,
    fields,
    defaultView: viewsByID.default,
    views: [
      { id: "default", name: "Orders", viewETag: "dv1", queryRev: "dq1", isDefault: true, status: "ready" },
      { id: "v_board", name: "Board", viewETag: "vb1", queryRev: "qb1", isDefault: false, status: "ready" },
      { id: "v_cal", name: "Calendar", viewETag: "vc1", queryRev: "qc1", isDefault: false, status: "ready" },
      { id: "v_gantt", name: "Gantt", viewETag: "vg1", queryRev: "qg1", isDefault: false, status: "ready" },
    ],
  };

  let windowCalls = 0;
  let patchSeq = 1;

  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options) => {
    if (endpoint.endsWith("/list")) return reply([]) as never;
    if (endpoint.endsWith("/files")) return reply({ ...gridNode, definition: structuredClone(table) }) as never;
    if (endpoint.endsWith("/{vid}")) {
      const { vid } = (options as { params: { path: { vid: string } } }).params.path;
      return reply(structuredClone(viewsByID[vid])) as never;
    }
    return reply(structuredClone(table)) as never;
  });

  vi.spyOn(client, "POST").mockImplementation(async (endpoint: string, options) => {
    const body = (options as { body: { fields?: string[]; aggregate?: unknown[]; groupBy?: string[]; offset?: number; dateRange?: unknown } }).body;
    if (body.aggregate) {
      return reply({
        kind: "aggregate",
        items: body.groupBy ? [{ group: { fld_status: "opt_a" }, count: 1 }] : [{ total: 1 }],
        pagination: { has_more_before: false, has_more_after: false },
      }) as never;
    }
    if (endpoint === "/api/v1/workspace/tables/{id}/rows/window") {
      windowCalls++;
      const fieldsArg = body.fields ?? [];
      const rowValues: Record<string, unknown> = {
        name: "Alpha",
        fld_status: "opt_a",
        fld_start: "2026-03-10",
        fld_end: "2026-03-12",
      };
      const projected = Object.fromEntries(fieldsArg.filter(id => id in rowValues).map(id => [id, rowValues[id]]));
      return reply({
        tableID: table.id,
        definitionETag: table.definitionETag,
        optionsRev: 0,
        fields: fieldHeaders(table, fieldsArg),
        items: [{ rowID: "r1", etag: "e1", values: projected }],
        total: 1,
        offset: body.offset ?? 0,
        hasMore: false,
      }) as never;
    }
    return reply({
      kind: "rows",
      tableID: table.id,
      definitionETag: table.definitionETag,
      fields: fieldHeaders(table, body.fields ?? []),
      items: [],
      pagination: { has_more_before: false, has_more_after: false },
    }) as never;
  });

  vi.spyOn(client, "PATCH").mockImplementation(async (_path: string, options) => {
    const { vid } = (options as { params: { path: { vid: string } } }).params.path;
    const body = (options as { body: Record<string, unknown> }).body;
    patchSeq++;
    const nextETag = `${vid}_v${patchSeq}`;
    const target = viewsByID[vid];
    target.viewETag = nextETag;
    if ("coverFieldID" in body) target.view.coverFieldID = (body.coverFieldID as string | null) || undefined;
    if ("calendarMode" in body) target.view.calendarMode = body.calendarMode as "month" | "week" | "day";
    if ("ganttScale" in body) target.view.ganttScale = body.ganttScale as "day" | "week" | "month" | "quarter" | "year";
    if ("ganttRowMode" in body) target.view.ganttRowMode = body.ganttRowMode as "all_rows" | "visible_horizon";
    const summary = table.views.find(v => v.id === vid);
    if (summary) summary.viewETag = nextETag;
    return reply({
      status: "committed",
      committed: true,
      requestID: `req-${patchSeq}`,
      items: [{ action: "updateView", status: "applied", nodeID: table.id, viewID: vid, viewETag: nextETag }],
    }) as never;
  });

  const router = library(`${table.id}&view=v_board&viewETag=vb1`);
  await screen.findByRole("region", { name: "Todo" });
  const boardWindowBefore = windowCalls;
  await user.click(screen.getByRole("button", { name: tableText("ViewSettings") }));
  await user.click(await screen.findByRole("combobox", { name: tableText("CoverField") }));
  await user.click(await screen.findByRole("option", { name: "Cover" }));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("v_board_v2"));
  expect(screen.queryByText(shellText("ReadMismatch"))).toBeNull();
  expect(windowCalls).toBe(boardWindowBefore);

  await act(() => router.navigate({ href: `/workspace?nodeID=${table.id}&view=v_cal&viewETag=vc1` }));
  await screen.findByRole("button", { name: tableText("CalendarModeWeek") });
  await waitFor(() => expect(windowCalls).toBeGreaterThan(boardWindowBefore));
  const calWindowBefore = windowCalls;
  await user.click(screen.getByRole("button", { name: tableText("CalendarModeWeek") }));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("v_cal_v3"));
  expect(screen.queryByText(shellText("ReadMismatch"))).toBeNull();
  expect(windowCalls).toBe(calWindowBefore);

  await act(() => router.navigate({ href: `/workspace?nodeID=${table.id}&view=v_gantt&viewETag=vg1` }));
  await screen.findByRole("button", { name: tableText("GanttScaleWeek") });
  await waitFor(() => expect(windowCalls).toBeGreaterThan(calWindowBefore));
  const ganttWindowBefore = windowCalls;
  await user.click(screen.getByRole("button", { name: tableText("GanttScaleWeek") }));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("v_gantt_v4"));
  expect(screen.queryByText(shellText("ReadMismatch"))).toBeNull();
  expect(windowCalls).toBe(ganttWindowBefore);

  await user.click(screen.getByRole("button", { name: tableText("GanttRowModeVisible") }));
  await waitFor(() => expect(new URLSearchParams(router.state.location.searchStr).get("viewETag")).toBe("v_gantt_v5"));
  expect(screen.queryByText(shellText("ReadMismatch"))).toBeNull();
});
