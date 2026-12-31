import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { TableCoreGrid } from "@/components/table/grid";
import { fieldHeaders, gridNode, rowField, tableFixture } from "@/test/row-fixtures";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shellText, wt } from "@/locales/workspace";
import WorkspacePage, { WorkspaceSearch } from "./workspace";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({ matches: query.includes("reduce"), media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const route = vi.hoisted(() => ({ searchStr: "", navigate: vi.fn() }));
vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  useLocation: () => ({ searchStr: route.searchStr }),
  useNavigate: () => route.navigate,
  useBlocker: () => {},
}));
beforeEach(() => chooseLocale("en"));
afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
  route.searchStr = "";
});
function page(view = <WorkspacePage />, queries = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  return render(view, { wrapper: ({ children }) => <QueryClientProvider client={queries}>{children}</QueryClientProvider> });
}

const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() });
it("keeps input typed after a read starts and accepts the next clean document re-read", async () => {
  const doc = { id: "doc", path: "/data/draft.md", kind: "document", content: "original", etag: "old" };
  const updated = { ...doc, path: "/data/moved.md", content: "updated", etag: "new" };
  let reads = 0;
  vi.spyOn(client, "GET").mockImplementation(async (endpoint) => {
    if (endpoint === "/api/v1/workspace/files/list") return reply([]) as never;
    if (endpoint === "/api/v1/workspace/backlinks") return reply({ items: [], total: 0, hasMore: false }) as never;
    return reply(reads++ === 0 ? doc : updated) as never;
  });
  route.searchStr = "?nodeID=doc";
  const queries = new QueryClient();
  page(<WorkspacePage />, queries);
  await screen.findByRole("textbox", { name: shellText("DocVisualBody") });
  const more = screen.getByRole("button", { name: shellText("ShellPageActions") });
  more.focus();
  fireEvent.keyDown(more, { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("ViewMarkdownSource") }));
  const source = screen.getByRole<HTMLTextAreaElement>("textbox", { name: shellText("Document") });

  const reread = () => queries.invalidateQueries({ queryKey: ["workspace-node"] });
  await act(async () => {
    const reading = reread();
    expect(reads).toBe(2);
    fireEvent.change(source, { target: { value: "edited after GET" } });
    fireEvent.change(source, { target: { value: "original" } });
    await reading;
  });
  expect(document.querySelector("details")).toBeNull();
  expect(screen.queryByText(updated.path)).toBeNull();
  more.focus();
  fireEvent.keyDown(more, { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("PageInfo") }));
  await screen.findByText(updated.path);
  expect(source.value).toBe("original");
  fireEvent.click(screen.getByRole("button", { name: shellText("Close") }));
  await act(reread);
  await waitFor(() => expect(source.value).toBe("updated"));
});

it("opens front matter unchanged in Markdown source without writing", async () => {
  const content = "---\ntitle: x\n---\n\n# Doc";
  vi.spyOn(client, "GET").mockImplementation(async (endpoint) => reply(endpoint === "/api/v1/workspace/files/list" ? [] : {
    id: "doc", path: "/data/doc.md", kind: "document", content, etag: "v1",
  }) as never);
  const put = vi.spyOn(client, "PUT");
  route.searchStr = "?nodeID=doc";
  page();
  const source = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: shellText("Document") });
  expect(source.value).toBe(content);
  expect(screen.getByRole("status").textContent).toContain(shellText("RoundTripNotice"));
  expect(put).not.toHaveBeenCalled();
});

it("opens a plain table link in the main grid with its default view toolbar", async () => {
  const table = tableFixture;
  const view = table.defaultView;
  vi.spyOn(client, "GET").mockImplementation(async (resource) => reply(resource === "/api/v1/workspace/files" ? gridNode : resource === "/api/v1/workspace/tables/{id}" ? table : view) as never);
  vi.spyOn(client, "POST").mockResolvedValue(reply({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, viewID: view.view.id, viewETag: view.viewETag, queryRev: view.queryRev, fields: [], items: [], pagination: { has_more_after: false, has_more_before: false } }) as never);
  route.searchStr = "?nodeID=orders";
  page();
  await screen.findByRole("grid", { name: "Orders" });
  expect(screen.getByRole("tab", { name: view.view.name, selected: true })).toBeTruthy();
  expect(screen.getByRole("button", { name: shellText("Filter") })).toBeTruthy();
});

it.each(["", "&table" + "Core=1"])("opens the routed view in the main grid and rejects a different version (URL suffix: %j)", async (suffix) => {
  const table = structuredClone(tableFixture);
  const selected = { ...table.defaultView, view: { ...table.defaultView.view, id: "follow", name: "Follow-up", hidden: ["amount"] }, viewETag: "v1", queryRev: "fq1", isDefault: false };
  const get = vi.spyOn(client, "GET").mockImplementation(async (resource) => reply(resource === "/api/v1/workspace/files" ? gridNode : resource === "/api/v1/workspace/tables/{id}" ? table : selected) as never);
  const query = vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const body = (options as { body?: { aggregate?: unknown } } | undefined)?.body;
    if (body?.aggregate) return reply({ kind: "aggregate", items: [{ total: 0 }], pagination: { has_more_after: false, has_more_before: false } }) as never;
    return reply({ kind: "rows", tableID: table.id, definitionETag: table.definitionETag, viewID: "follow", viewETag: "v1", queryRev: "fq1", fields: fieldHeaders(table, ["name", "score"]), items: [], pagination: { has_more_after: false, has_more_before: false } }) as never;
  });
  route.searchStr = "?nodeID=orders&view=follow&viewETag=v1" + suffix;
  const mounted = page();
  await screen.findByRole("grid", { name: "Orders" });
  expect(screen.getByRole("tab", { name: "Follow-up", selected: true })).toBeTruthy();
  expect(screen.getByRole("columnheader", { name: /Score/ })).toBeTruthy();
  expect(screen.queryByRole("columnheader", { name: /Amount/ })).toBeNull();
  expect(get).toHaveBeenCalledWith("/api/v1/workspace/tables/{id}/views/{vid}", expect.objectContaining({ params: { path: { id: table.id, vid: "follow" } } }));
  const rowQueries = () => (query.mock.calls as unknown[][]).filter(call => !((call[1] as { body?: { aggregate?: unknown } } | undefined)?.body?.aggregate));
  expect(rowQueries()).toHaveLength(1);
  route.searchStr = "?nodeID=orders&view=follow&viewETag=stale" + suffix;
  mounted.rerender(<WorkspacePage />);
  await screen.findByRole("alert");
  expect(rowQueries()).toHaveLength(1);
});

it("shows an empty folder page in the selected browser language", async () => {
  route.searchStr = "?path=%2Fdata";
  vi.spyOn(client, "GET").mockImplementation(async (path) => reply(path === "/api/v1/workspace/files" ? { id: "data", path: "/data", kind: "directory" } : []) as never);
  page();
  expect(await screen.findByText(shellText("ThisFolderEmpty"))).toBeTruthy();
  expect(screen.getByRole("button", { name: shellText("NewDocument") })).toBeTruthy();
  expect(screen.getByRole("button", { name: shellText("NewTable") })).toBeTruthy();
  expect(screen.getByRole("button", { name: shellText("NewFolder") })).toBeTruthy();
});

it("keeps the Library shell and names a deleted page without exposing its ID", async () => {
  route.searchStr = "?nodeID=deleted";
  let deleted = false;
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path.endsWith("/list")) return reply([]) as never;
    if (deleted) return { error: { code: "workspace.not_found", message: "Not found", data: { code: "not_found" } }, response: new Response(null, { status: 404 }) } as never;
    return reply({ id: "deleted", path: "/Design handbook.md", kind: "document", etag: "e1", content: "" }) as never;
  });
  page(<WorkspacePage />, queries);
  await screen.findByRole("heading", { name: "Design handbook" });
  deleted = true;
  await act(async () => { await queries.invalidateQueries({ queryKey: ["workspace-node"] }); });
  expect(await screen.findByText(shellText("ThisPageDeleted"))).toBeTruthy();
  expect(screen.getByRole("button", { name: shellText("BackToLibrary") })).toBeTruthy();
  expect(screen.queryByText("deleted", { exact: true })).toBeNull();
});
it("shows actual top-level Library children and opens an ordinary directory", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (endpoint) => reply(endpoint === "/api/v1/workspace/files/list" ? [{ id: "node_topic", path: "/topic", kind: "directory" }] : { id: "root", path: "/", kind: "directory" }) as never);
  page();
  expect(screen.getByRole("heading", { name: "Library" })).toBeTruthy();
  expect(screen.queryByText("文档与数据表")).toBeNull();
  expect(await screen.findByRole("button", { name: "topic" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "system" })).toBeNull();
  expect(screen.queryByRole("button", { name: "plugins" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "topic" }));
  expect(route.navigate).toHaveBeenCalledWith({ href: "/workspace?nodeID=node_topic" });
});
// L-983-3 drops the raw reference-ID display; the field and row destination remain.
it.each(["hidden", "deleted"])("locates the clicked row rather than its sibling and handles the %s matched field", async availability => {
  const field = "field_00000000000000000000000001";
  const table = structuredClone(tableFixture);
  table.fields = [rowField("name", "Name", "text"), rowField(field, "Need", "text")];
  table.defaultView.view.fieldOrder = ["name", field];
  table.defaultView.view.hidden = [field];
  const items = [
    { rowID: "row_first", title: "Acme" },
    { rowID: "row_second", title: "Globex" },
  ].map((row) => ({
    ...row,
    kind: "row",
    path: table.path,
    reference: `morning://tables/${table.id}/rows/${row.rowID}`,
    hits: [{ field: "Need", fieldID: field, terms: ["needle"], snippet: "same needle" }],
  }));
  const rows = items.map(({ rowID, title }) => ({ rowID, etag: `${rowID}-1`, values: { name: title, [field]: "same needle" } }));
  const pagination = { has_more_before: false, has_more_after: false };
  const encoded = (data: unknown) =>
    ({ data: JSON.stringify({ code: "ok", data }), response: new Response() }) as never;
  vi.spyOn(client, "GET").mockImplementation(async resource => encoded(resource === "/api/v1/workspace/tables/{id}/views/{vid}" ? table.defaultView : table));
  const reads: unknown[] = [];
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    if (path === "/api/v1/workspace/search")
      return { data: { code: "ok", data: { items, pagination } }, response: new Response() } as never;
    const { body } = JSON.parse(JSON.stringify(options));
    expect(path).toBe(body.rows ? "/api/v1/workspace/tables/{id}/rows/query" : "/api/v1/workspace/tables/{id}/rows/window");
    reads.push(body);
    const envelope = { tableID: table.id, definitionETag: table.definitionETag, fields: fieldHeaders(table, body.fields) };
    if (body.rows)
      return encoded({
        ...envelope,
        kind: "exact",
        items: [{ row: rows.filter(row => row.rowID === body.rows[0]).map(row => ({ ...row, values: Object.fromEntries(Object.entries(row.values).filter(([id]) => body.fields.includes(id))) }))[0] }],
      });
    return encoded({
      ...envelope,
      kind: "rows",
      viewID: "default",
      viewETag: "dv1",
      queryRev: "dq1",
      items: Array.from({ length: 100 }, (_, index) => ({ rowID: `before${index}`, etag: "1", values: body.fields.includes("name") ? { name: `Earlier ${index}` } : {} })),
      pagination: { ...pagination, has_more_after: true, after_cursor: "next" },
    });
  });
  const navigate = vi.fn();
  const view = page(<WorkspaceSearch navigate={navigate} />);
  fireEvent.change(screen.getByRole("textbox", { name: wt("SearchText") }), { target: { value: "needle" } });
  fireEvent.click(screen.getByRole("button", { name: wt("Search") }));
  const results = await screen.findAllByRole("article");
  expect(results).toHaveLength(2);
  const clicked = items[0];
  const hit = within(results[0]);
  expect(hit.getByText(clicked.title)).toBeTruthy();
  expect(hit.getByText("Need")).toBeTruthy();
  expect(hit.queryByText(field)).toBeNull();
  expect(hit.queryByText(/\.data$/)).toBeNull();
  expect(within(results[1]).queryByText(field)).toBeNull();
  fireEvent.click(hit.getByRole("button", { name: wt("Locate") }));
  const target = new URL(navigate.mock.calls[0][0], "http://fixture.local").searchParams;
  if (availability === "deleted") {
    table.fields = table.fields.filter(item => item.id !== field);
    table.defaultView.view.fieldOrder = ["name"];
    table.defaultView.view.hidden = [];
  }
  view.rerender(<TableCoreGrid node={gridNode} rowID={target.get("row")!} fieldPath={target.get("field")!} />);
  const region = await screen.findByRole("region", { name: /Row details|行详情/ });
  const details = within(region);
  await details.findByText("Acme", { exact: true });
  expect(details.queryByText("Globex", { exact: true })).toBeNull();
  if (availability === "hidden") {
    const match = (await details.findByText("same needle", { exact: true })).closest('[aria-current="location"]');
    expect(match?.textContent).not.toContain(field);
    expect(within(match as HTMLElement).getByText("Need", { exact: true })).toBeTruthy();
  } else {
    expect(details.getByRole("alert").textContent).toBe(wt("MissingField"));
    expect(details.getByRole("alert").textContent).not.toContain(field);
    expect(details.queryByText("same needle", { exact: true })).toBeNull();
  }
  expect(target.get("nodeID")).toBe(table.id);
  expect(target.get("field")).toBe(field);
  expect(target.get("row")).toBe(clicked.rowID);
  expect(details.queryByText(clicked.reference, { exact: true })).toBeNull();
  expect(screen.queryByRole("columnheader", { name: "Need" })).toBeNull();
  const coreReads = reads.filter((entry) => {
    const rec = entry as Record<string, unknown> | null;
    return !(rec && rec.limit === 50 && !("view" in rec));
  });
  expect(coreReads).toEqual([
    { view: "default", fields: ["name"], offset: 0, limit: 500, includeCount: true, includeRefs: true, cellPreviewBytes: 512 },
    { rows: [clicked.rowID], fields: availability === "hidden" ? ["name", field] : ["name"], includeMeta: true },
  ]);
});

it("names the open directory without repeating the Library subtitle", async () => {
  route.searchStr = "?path=%2Fdata";
  vi.spyOn(client, "GET").mockImplementation(async (path) => ({
    data: { code: "ok", data: path === "/api/v1/workspace/files" ? { id: "data", path: "/data", kind: "directory" } : [] },
    response: new Response(null),
  }) as never);
  page();
  expect(await screen.findByText(shellText("ThisFolderEmpty"))).toBeTruthy();
  expect(screen.getByRole("heading", { name: "data", level: 1 })).toBeTruthy();
  expect(screen.queryByText("文档与数据表")).toBeNull();
});

it("does not show an unread directory as empty after going offline", async () => {
  let release!: () => void;
  const listing = new Promise<void>((resolve) => { release = resolve; });
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    if (path === "/api/v1/workspace/files") {
      const query = (options as { params: { query: { path?: string; nodeID?: string } } }).params.query;
      const node = query.path === "/" ? { id: "root", path: "/", kind: "directory" } : { id: "data", path: "/data", kind: "directory" };
      return { data: { code: "ok", data: node }, response: new Response() };
    }
    const folder = (options as { params: { query: { path?: string } } }).params.query.path;
    if (folder === "/") return { data: { code: "ok", data: [{ id: "data", path: "/data", kind: "directory" }] }, response: new Response() };
    await listing;
    return { data: { code: "ok", data: [{ id: "receipt", path: "/data/receipt.md", kind: "document" }] }, response: new Response() };
  });
  route.searchStr = "?path=%2Fdata";
  page();
  fireEvent(window, new Event("offline"));
  try {
    expect(screen.queryByText(wt("Empty"))?.textContent).toBeUndefined();
    expect(screen.getByRole("status").textContent).toBe(wt("Loading"));
  } finally {
    fireEvent(window, new Event("online"));
    release();
  }
  expect(await screen.findByRole("button", { name: "receipt" })).toBeTruthy();
  expect(screen.queryByText(shellText("ThisFolderEmpty"))).toBeNull();
});

// The missing-path envelope is also checked against the real handler in Go.
it("shows the missing-page state for a legacy path bookmark", async () => {
  route.searchStr = "?path=%2Fsystem";
  vi.spyOn(client, "GET").mockResolvedValue({
    error: { code: "workspace.not_found", message: "Target path is missing", data: { code: "not_found", message: "Target path is missing" } },
    response: new Response(null, { status: 404 }),
  } as never);
  page();
  expect(await screen.findByText(shellText("ThisPageDeleted"))).toBeTruthy();
  expect(screen.getByRole("heading", { name: "Library" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: shellText("BackToLibrary") }));
  expect(route.navigate).toHaveBeenCalledWith({ href: "/workspace" });
});

it("omits removed host roots when opening the root by identity", async () => {
  route.searchStr = "?nodeID=root";
  vi.spyOn(client, "GET").mockImplementation(async (endpoint) => reply(endpoint === "/api/v1/workspace/files/list" ? [{ id: "folder", path: "/Folder", kind: "directory" }] : { id: "root", path: "/", kind: "directory" }) as never);
  page();
  expect(await screen.findByRole("button", {name:"Folder"})).toBeTruthy();
  expect(screen.queryByRole("button", {name:"plugins"})).toBeNull();
});

it("lists folder children without the replaced per-row action controls", async () => {
  route.searchStr = "?path=%2Fdata";
  vi.spyOn(client, "GET").mockImplementation(async (endpoint) => reply(endpoint === "/api/v1/workspace/files/list" ? [
    { id: "doc", path: "/data/handbook.md", kind: "document" },
    { id: "table", path: "/data/People.data", kind: "table" },
  ] : { id: "data", path: "/data", kind: "directory" }) as never);
  page();
  expect(await screen.findByRole("button", { name: "handbook" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "People" })).toBeTruthy();
  expect(screen.getByText(shellText("Document"))).toBeTruthy();
  expect(screen.getByText(shellText("Table"))).toBeTruthy();
  expect(screen.queryByRole("button", { name: wt("Rename") })).toBeNull();
  expect(screen.queryByRole("button", { name: wt("Move") })).toBeNull();
  expect(screen.queryByRole("button", { name: wt("Delete") })).toBeNull();
});

it("retries a failed directory continuation from the last child without losing or duplicating entries", async () => {
  route.searchStr = "?nodeID=folder";
  const folder = { id: "folder", path: "/plugins/retained", kind: "directory" };
  const names = Array.from({ length: 101 }, (_, index) => `doc-${String(index).padStart(3, "0")}.md`);
  const children = names.map((name) => ({ id: name, path: `${folder.path}/${name}`, kind: "document" }));
  const requests: (string | undefined)[] = [];
  let fail = true;
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    if (path === "/api/v1/workspace/files") return { data: { code: "ok", data: folder }, response: new Response() };
    const { after, path: directory } = (options as { params: { query: { after?: string; path?: string } } }).params.query;
    if (directory === "/") return { data: { code: "ok", data: [] }, response: new Response() };
    requests.push(after);
    if (after && fail) {
      fail = false;
      return { error: { code: "common.unavailable", message: "Directory unavailable" }, response: new Response(null, { status: 503 }) };
    }
    const start = after ? names.indexOf(after) + 1 : 0;
    return { data: { code: "ok", data: children.slice(start, start + 100) }, response: new Response() };
  });
  page();
  expect(screen.getByRole("status").textContent).toBe(wt("Loading"));
  fireEvent.click(await screen.findByRole("button", { name: wt("More") }));
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain("Directory unavailable");
  expect(screen.getByRole("button", { name: names[99].replace(/\.md$/, "") })).toBeTruthy();
  const retry = within(alert).queryByRole("button", { name: wt("Retry") });
  expect(retry, "the failed page must offer Retry").not.toBeNull();
  fireEvent.click(retry!);
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  const buttons = screen.getAllByRole("button").map((button) => button.textContent);
  expect(buttons.filter((name) => name.startsWith("doc-"))).toEqual(names.map(name => name.replace(/\.md$/, "")));
  expect(requests).toEqual([undefined, names[99], names[99]]);
  expect(buttons).not.toContain(wt("More"));
});

it("keeps the directory opened by identity when its first list fails, then retries to empty", async () => {
  route.searchStr = "?nodeID=folder";
  let fail = true;
  vi.spyOn(client, "GET").mockImplementation(async (path, options) => {
    if (path === "/api/v1/workspace/files") return { data: { code: "ok", data: { id: "folder", path: "/data/inbox", kind: "directory" } }, response: new Response() };
    const directory = (options as { params: { query: { path?: string } } }).params.query.path;
    if (directory === "/") return { data: { code: "ok", data: [] }, response: new Response() };
    if (fail) {
      fail = false;
      return { error: { code: "common.unavailable", message: "Cannot list inbox" }, response: new Response(null, { status: 503 }) };
    }
    return { data: { code: "ok", data: [] }, response: new Response() };
  });
  page();
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain("Cannot list inbox");
  const path = screen.getByRole("navigation", { name: shellText("ShellBreadcrumb") });
  expect(path.textContent).toBe("Library/data/inbox");
  expect(screen.getByRole("heading").textContent).toBe("inbox");
  fireEvent.click(within(alert).getByRole("button", { name: wt("Retry") }));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  expect(screen.getByText(shellText("ThisFolderEmpty"))).toBeTruthy();
});

it("searches only on submit and keeps the latest search and its cursor when an older reply arrives", async () => {
  let release!: () => void;
  const slow = new Promise<void>((resolve) => { release = resolve; });
  const requests: { query: string; path?: string; after?: string }[] = [];
  vi.spyOn(client, "POST").mockImplementation(async (_path, options) => {
    const { body } = options as { body: (typeof requests)[number] };
    requests.push(body);
    if (body.query === "a") await slow;
    const title = `${body.query}-${body.after ? "second" : "first"}.md`;
    return { data: { code: "ok", data: {
      items: [{ kind: "document", title, path: `/data/${title}`, reference: `morning://files/${title}`,
        hits: [{ field: "body", terms: [body.query], snippet: title }] }],
      pagination: { has_more_before: !!body.after, has_more_after: !body.after,
        ...(body.after ? { before_cursor: "before" } : { after_cursor: `${body.query}-next` }) },
    } }, response: new Response() };
  });
  page(<WorkspaceSearch navigate={() => {}} />);
  const text = screen.getByRole("textbox", { name: wt("SearchText") });
  const submit = screen.getByRole<HTMLButtonElement>("button", { name: wt("Search") });
  fireEvent.change(text, { target: { value: "a" } });
  fireEvent.change(screen.getByRole("textbox", { name: wt("SearchPath") }), { target: { value: "/data" } });
  expect(requests).toEqual([]);
  fireEvent.click(submit);
  await waitFor(() => expect(submit.disabled).toBe(true));
  fireEvent.change(text, { target: { value: "ab" } });
  expect(requests.map((request) => request.query)).toEqual(["a"]);
  fireEvent.click(submit);
  expect((await screen.findByRole("article")).textContent).toContain("ab-first.md");
  await act(async () => { release(); });
  fireEvent.click(screen.getByRole("button", { name: wt("More") }));
  await waitFor(() => expect(screen.getAllByRole("article")).toHaveLength(2));
  expect(screen.getAllByRole("strong").map((title) => title.textContent)).toEqual(["ab-first.md", "ab-second.md"]);
  fireEvent.click(submit);
  await waitFor(() => expect(screen.getAllByRole("strong").map((title) => title.textContent)).toEqual(["ab-first.md"]));
  expect(requests.map(({ query, path, after }) => [query, path, after])).toEqual([
    ["a", "/data", undefined], ["ab", "/data", undefined], ["ab", "/data", "ab-next"], ["ab", "/data", undefined],
  ]);
});

it("shows the search error until resubmitting succeeds with an empty result", async () => {
  vi.spyOn(client, "POST").mockResolvedValueOnce({ error: { code: "common.unavailable", message: "Search unavailable" }, response: new Response(null, { status: 503 }) })
    .mockResolvedValue({ data: { code: "ok", data: { items: [], pagination: { has_more_before: false, has_more_after: false } } }, response: new Response() });
  page(<WorkspaceSearch navigate={() => {}} />);
  expect(screen.queryByText(wt("NoMatches"))).toBeNull();
  fireEvent.change(screen.getByRole("textbox", { name: wt("SearchText") }), { target: { value: "missing" } });
  const submit = screen.getByRole("button", { name: wt("Search") });
  fireEvent.click(submit);
  expect((await screen.findByRole("alert")).textContent).toContain("Search unavailable");
  fireEvent.click(submit);
  expect(await screen.findByText(wt("NoMatches"))).toBeTruthy();
  expect(screen.queryByRole("alert")).toBeNull();
});

it("keeps the search alert visible while the same search is retrying", async () => {
  chooseLocale("zh-Hans");
  let release!: () => void;
  const retry = new Promise<void>((resolve) => { release = resolve; });
  vi.spyOn(client, "POST")
    .mockResolvedValueOnce({ error: { code: "common.unavailable", message: "Search unavailable" }, response: new Response(null, { status: 503 }) })
    .mockImplementationOnce(async () => {
      await retry;
      return { data: { code: "ok", data: { items: [], pagination: { has_more_before: false, has_more_after: false } } }, response: new Response() };
    });
  page(<WorkspaceSearch navigate={() => {}} />);
  fireEvent.change(screen.getByRole("textbox", { name: wt("SearchText") }), { target: { value: "inbox" } });
  const submit = screen.getByRole<HTMLButtonElement>("button", { name: wt("Search") });
  fireEvent.click(submit);
  const alert = await screen.findByRole("alert");
  expect(within(alert).getByText("没能读取搜索结果")).toBeTruthy();
  expect(alert.querySelector("details pre")?.textContent).toBe("Search unavailable");
  fireEvent.click(submit);
  await waitFor(() => expect(submit.disabled).toBe(true));
  expect(screen.getByRole("alert").querySelector("details pre")?.textContent).toBe("Search unavailable");
  expect(screen.queryByText(wt("NoMatches"))).toBeNull();
  await act(async () => { release(); });
  expect(await screen.findByText(wt("NoMatches"))).toBeTruthy();
  expect(screen.queryByRole("alert")).toBeNull();
});

it("filters full-text search by kind chips and renders non-admin documents read-only", async () => {
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
    data: { code: "ok", data: { items: [], pagination: { has_more_before: false, has_more_after: false } } },
    response: new Response(),
  } as never);
  page(<WorkspaceSearch navigate={() => {}} />);
  fireEvent.change(screen.getByRole("textbox", { name: wt("SearchText") }), { target: { value: "spec" } });
  fireEvent.click(screen.getByRole("button", { name: shellText("Document") }));
  fireEvent.click(screen.getByRole("button", { name: wt("Search") }));
  await waitFor(() => expect(postSpy).toHaveBeenCalled());
  const body = (postSpy.mock.calls[0]?.[1] as { body?: { kinds?: string[] } } | undefined)?.body;
  expect(body?.kinds).toEqual(["document"]);
  cleanup();

  route.searchStr = "?nodeID=doc_ro";
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queries.setQueryData(["me"], { kind: "api_key", admin: false, workspaceRead: true });
  vi.spyOn(client, "GET").mockImplementation(async (endpoint) => reply(
    endpoint === "/api/v1/workspace/files"
      ? { id: "doc_ro", path: "/notes/Spec", kind: "document", content: "## Hello\n\nRead only body.", etag: "e1", updatedAt: "2026-12-30T10:00:00Z" }
      : [],
  ) as never);
  page(<WorkspacePage />, queries);
  expect(await screen.findByText("Read only body.")).toBeTruthy();
  expect(screen.queryByRole("textbox", { name: shellText("DocVisualBody") })).toBeNull();
  expect(screen.getByText(shellText("ReadOnly"))).toBeTruthy();
});

it("keeps top-level folders visible in All items, searches server nodes, uses 数据表 in Chinese, and hides plugin chip for non-admin", async () => {
  chooseLocale("zh-Hans");
  const nodeRequests: Array<Record<string, unknown>> = [];
  vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
    const q = (options as { params?: { query?: Record<string, unknown> } } | undefined)?.params?.query ?? {};
    if (endpoint === "/api/v1/workspace/files") {
      return reply({ id: "root", path: "/", kind: "directory", etag: "r1" }) as never;
    }
    if (endpoint === "/api/v1/workspace/files/list") {
      return reply([
        { id: "dir_top", path: "/产品手册", kind: "directory", etag: "d1", itemCount: 3, updatedAt: "2026-12-01T00:00:00Z" },
      ]) as never;
    }
    if (endpoint === "/api/v1/workspace/nodes") {
      nodeRequests.push(q);
      if (q.nameContains === "远端") {
        return reply([
          { nodeID: "doc_far", parentID: "dir_top", path: "/产品手册/远端规范", kind: "document", name: "远端规范", updatedAt: "2026-12-30T10:00:00Z" },
        ]) as never;
      }
      return reply([
        { nodeID: "tbl_1", parentID: "dir_top", path: "/产品手册/里程碑", kind: "table", name: "里程碑", itemCount: 4, updatedAt: "2026-12-30T12:00:00Z" },
      ]) as never;
    }
    return reply([]) as never;
  });

  route.searchStr = "";
  const adminQueries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  adminQueries.setQueryData(["me"], { kind: "admin", admin: true });
  page(<WorkspacePage />, adminQueries);

  expect(await screen.findByRole("button", { name: "产品手册" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "里程碑" })).toBeTruthy();
  expect(screen.getByText("数据表")).toBeTruthy();

  const filterInput = screen.getByPlaceholderText(shellText("LibrarySearchPlaceholder"));
  fireEvent.change(filterInput, { target: { value: "远端" } });
  expect(await screen.findByRole("button", { name: "远端规范" })).toBeTruthy();
  expect(nodeRequests.some((q) => q.nameContains === "远端")).toBe(true);
  cleanup();

  const roQueries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  roQueries.setQueryData(["me"], { kind: "api_key", admin: false, workspaceRead: true });
  page(<WorkspaceSearch navigate={() => {}} />, roQueries);
  expect(screen.queryByRole("button", { name: shellText("Plugins") })).toBeNull();
  expect(screen.getByRole("button", { name: "数据表" })).toBeTruthy();
});

it("loads top-level dirs even when root files/list page 1 is full of docs, keeps parent-path search matches, and focuses rename input after menu closes", async () => {
  chooseLocale("zh-Hans");
  vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
    const q = (options as { params?: { query?: Record<string, unknown> } } | undefined)?.params?.query ?? {};
    if (endpoint === "/api/v1/workspace/files") {
      return reply({ id: "root", path: "/", kind: "directory", etag: "r1" }) as never;
    }
    if (endpoint === "/api/v1/workspace/files/list") {
      return reply([
        { id: "doc_000", path: "/Item000", kind: "document", etag: "d0", updatedAt: "2026-12-01T00:00:00Z" },
      ]) as never;
    }
    if (endpoint === "/api/v1/workspace/nodes") {
      if (q.kind === "directory") {
        return reply([
          { nodeID: "dir_yi", parentID: "root", path: "/一", kind: "directory", name: "一", itemCount: 1, updatedAt: "2026-12-01T00:00:00Z" },
          { nodeID: "dir_er", parentID: "dir_yi", path: "/一/二", kind: "directory", name: "二", itemCount: 1, updatedAt: "2026-12-01T00:00:00Z" },
        ]) as never;
      }
      if (q.nameContains === "一/二") {
        return reply([]) as never;
      }
      if (q.nameContains === "Item001") {
        return reply([
          { nodeID: "doc_001", parentID: "root", path: "/Item001", kind: "document", name: "Item001", updatedAt: "2026-12-02T00:00:00Z" },
        ]) as never;
      }
      return reply([
        { nodeID: "doc_deep", parentID: "dir_er", path: "/一/二/三/四/深度实施计划", kind: "document", name: "深度实施计划", updatedAt: "2026-12-30T12:00:00Z" },
      ]) as never;
    }
    return reply([]) as never;
  });

  route.searchStr = "";
  const adminQueries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  adminQueries.setQueryData(["me"], { kind: "admin", admin: true });
  page(<WorkspacePage />, adminQueries);

  expect(await screen.findByRole("button", { name: "一" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "二" })).toBeNull();
  expect(screen.getByRole("button", { name: "深度实施计划" })).toBeTruthy();

  const filterInput = screen.getByPlaceholderText(shellText("LibrarySearchPlaceholder"));
  fireEvent.change(filterInput, { target: { value: "一/二" } });
  await waitFor(() => expect(screen.getByRole("button", { name: "深度实施计划" })).toBeTruthy());

  fireEvent.change(filterInput, { target: { value: "Item001" } });
  expect(await screen.findByRole("button", { name: "Item001" })).toBeTruthy();

  const row = screen.getByRole("button", { name: "Item001" }).closest("tr")!;
  const actionsBtn = within(row).getByRole("button", { name: `${shellText("Actions")} Item001` });
  fireEvent.pointerDown(actionsBtn);
  fireEvent.click(actionsBtn);
  const renameItem = await screen.findByRole("menuitem", { name: shellText("Rename") });
  fireEvent.click(renameItem);
  const renameInput = await within(row).findByRole<HTMLInputElement>("textbox", { name: shellText("Name") });
  await waitFor(() => expect(document.activeElement).toBe(renameInput));
});
