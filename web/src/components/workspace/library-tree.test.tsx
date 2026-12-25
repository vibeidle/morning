import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { LibraryTree } from "./library-tree";
import { shellText, wt } from "@/locales/workspace";

const mocks = vi.hoisted(() => ({ navigate: vi.fn() }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => mocks.navigate }));

const note: Record<string, unknown> = { id: "draft", path: "/Notes/Draft note.md", kind: "document", etag: "e1" };
const notes: Record<string, unknown> = { id: "notes", path: "/Notes", kind: "directory", etag: "f1" };
const response = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() });
beforeEach(() => chooseLocale("en"));
afterEach(() => { cleanup(); localStorage.clear(); chooseLocale(""); vi.useRealTimers(); vi.restoreAllMocks(); mocks.navigate.mockClear(); });

function mount() {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const open = vi.fn();
  render(<QueryClientProvider client={cache}><LibraryTree actions onOpen={open} /></QueryClientProvider>);
  return { cache, open };
}

function mockListing() {
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (path.endsWith("/list")) return response(query?.path === "/" ? [notes] : query?.path === "/Notes" ? [note] : []) as never;
    return response(query?.nodeID === "notes" || query?.path === "/Notes" ? notes : note) as never;
  });
}

it("F2 renames inline without appending a suffix", async () => {
  mockListing();
  const move = vi.spyOn(client, "POST").mockResolvedValue(response({ requestID: "r", status: "committed", items: [] }) as never);
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Expand Notes" }));
  const row = await screen.findByRole("treeitem", { name: "Draft note" });
  fireEvent.keyDown(row, { key: "F2" });
  const input = await screen.findByRole<HTMLInputElement>("textbox", { name: shellText("Rename") });
  expect(input.value).toBe("Draft note");
  expect(input.value).not.toContain(".md");
  fireEvent.change(input, { target: { value: "Plan" } });
  fireEvent.keyDown(input, { key: "Enter" });
  await waitFor(() => expect(move).toHaveBeenCalled());
  const body = (move.mock.calls[0][1] as { body: { destination: string; ref: { nodeID: string }; expectedPath: string } }).body;
  expect(body.destination).toBe("/Notes/Plan");
  expect(body.ref.nodeID).toBe("draft");
  expect(body.expectedPath).toBe("/Notes/Draft note.md");
});

it("Esc cancels inline rename without sending a write", async () => {
  mockListing();
  const move = vi.spyOn(client, "POST");
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Expand Notes" }));
  const row = await screen.findByRole("treeitem", { name: "Draft note" });
  fireEvent.keyDown(row, { key: "F2" });
  fireEvent.change(await screen.findByRole("textbox", { name: shellText("Rename") }), { target: { value: "Plan" } });
  await act(async () => { fireEvent.keyDown(screen.getByRole("textbox", { name: shellText("Rename") }), { key: "Escape" }); });
  await waitFor(() => expect(screen.getByRole("treeitem", { name: "Draft note" })).toBeTruthy());
  expect(move).not.toHaveBeenCalled();
});

it("searches nested titles and full-text workspace content in one tree result list", async () => {
  const nested = { id: "nested", path: "/Projects/Nested needle.md", kind: "document", name: "Nested needle" };
  const content = {
    items: [{ kind: "row", title: "Invoice body hit", path: "/Projects/invoices.data", rowID: "row_1", reference: "morning://tables/table_1/rows/row_1", hits: [{ field: "Notes", snippet: "needle in body", terms: ["needle"] }] }],
    pagination: { has_more_after: false, has_more_before: false },
  };
  const get = vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string } } })?.params?.query;
    if (path.endsWith("/nodes")) return response([nested]) as never;
    if (path.endsWith("/list")) return response(query?.path === "/" ? [notes] : []) as never;
    return response(notes) as never;
  });
  const post = vi.spyOn(client, "POST").mockResolvedValue(response(content) as never);
  mount();
  fireEvent.click(await screen.findByRole("button", { name: shellText("ShellFilterLibrary") }));
  fireEvent.change(screen.getByRole("textbox", { name: shellText("ShellFilterLibrary") }), { target: { value: "needle" } });

  expect(await screen.findByRole("treeitem", { name: "Nested needle" })).toBeTruthy();
  expect(await screen.findByRole("treeitem", { name: "Invoice body hit" })).toBeTruthy();
  await waitFor(() => {
    expect(get).toHaveBeenCalledWith("/api/v1/workspace/nodes", expect.objectContaining({ params: { query: { nameContains: "needle", limit: 20 } } }));
    expect(post).toHaveBeenCalledWith("/api/v1/workspace/search", expect.objectContaining({ body: { query: "needle", kinds: ["document", "row", "table", "dashboard"], limit: 100 } }));
  });
  const input = screen.getByRole("textbox", { name: shellText("ShellFilterLibrary") });
  expect(input.getAttribute("type")).toBe("text");
  expect(screen.getAllByRole("button", { name: shellText("ClearSearch") })).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "Library actions" })).toBeNull();
  expect(screen.queryByText(wt("ReceiptLookup"))).toBeNull();
  expect(screen.queryByText(shellText("QuickOpenFullText"))).toBeNull();
});

it("right click and Shift+F10 expose the same row menu", async () => {
  mockListing();
  mount();
  const row = await screen.findByRole("treeitem", { name: "Notes" });
  fireEvent.contextMenu(row);
  expect(await screen.findByRole("menuitem", { name: shellText("Rename") })).toBeTruthy();
  fireEvent.keyDown(row, { key: "Escape" });
  fireEvent.keyDown(row, { key: "F10", shiftKey: true });
  expect(await screen.findByRole("menuitem", { name: shellText("MoveTo") })).toBeTruthy();
});

it("creates an untitled document and opens its receipt identity before inline rename", async () => {
  const project = { id: "projects", path: "/Projects", kind: "directory", etag: "p1" };
  let kickoff = { id: "kickoff", path: "/Projects/Untitled", kind: "document", etag: "k1", content: "" };
  let created = false;
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (path.endsWith("/list")) return response(query?.path === "/" ? [project] : created ? [kickoff] : []) as never;
    return response(query?.path === kickoff.path || query?.nodeID === kickoff.id ? kickoff : project) as never;
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (endpoint, options) => {
    if (endpoint === "/api/v1/workspace/files/apply-patch") {
      created = true;
      expect((options as { body: string }).body).toContain("*** Add File: /Projects/Untitled\n");
      return response({ requestID: "r", status: "committed", items: [{ action: "add", status: "applied", nodeID: kickoff.id }] }) as never;
    }
    kickoff = { ...kickoff, path: "/Projects/Kickoff", etag: "k3" };
    return response({ requestID: "r2", status: "committed", items: [] }) as never;
  });
  mount();
  fireEvent.keyDown(await screen.findByRole("button", { name: `${shellText("New")} Projects` }), { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("Document") }));
  const input = await screen.findByRole<HTMLInputElement>("textbox", { name: shellText("Rename") });
  fireEvent.change(input, { target: { value: "Kickoff" } });
  fireEvent.keyDown(input, { key: "Enter" });
  await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
  expect((post.mock.calls[1][1] as { body: { destination: string } }).body.destination).toBe("/Projects/Kickoff");
  expect(mocks.navigate).toHaveBeenCalledWith({ href: "/workspace?nodeID=kickoff" });
  expect((await screen.findByRole("treeitem", { name: "Kickoff" })).textContent).toContain("Kickoff");
});

it("keeps Cancel focused on delete and Enter does not issue a write", async () => {
  mockListing();
  const post = vi.spyOn(client, "POST");
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Expand Notes" }));
  await screen.findByRole("treeitem", { name: "Draft note" });
  fireEvent.keyDown(screen.getByRole("button", { name: `${shellText("Actions")} Draft note` }), { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("DeleteEllipsis") }));
  const cancel = await screen.findByRole("button", { name: shellText("Cancel") });
  expect(document.activeElement).toBe(cancel);
  await userEvent.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(post).not.toHaveBeenCalled();
  expect(screen.getByRole("treeitem", { name: "Draft note" })).toBeTruthy();
});

it("deletes the confirmed document with its ETag and removes the stale tree row", async () => {
  let deleted = false;
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (path.endsWith("/list")) return response(query?.path === "/" ? [notes] : query?.path === "/Notes" && !deleted ? [note] : []) as never;
    if (deleted) return { error: { code: "common.not_found", message: "Not found" }, response: new Response(null, { status: 404 }) } as never;
    return response(note) as never;
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async () => {
    deleted = true;
    return response({ requestID: "r", status: "committed", items: [] }) as never;
  });
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Expand Notes" }));
  fireEvent.keyDown(await screen.findByRole("button", { name: `${shellText("Actions")} Draft note` }), { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("DeleteEllipsis") }));
  expect(await screen.findByRole("heading", { name: formatMessage(shellText("DeleteItemTitle"), { name: "Draft note" }) })).toBeTruthy();
  expect(within(screen.getByRole("dialog")).getByText("Notes / Draft note.md")).toBeTruthy();
  fireEvent.click(await screen.findByRole("button", { name: shellText("DeleteDocument") }));
  await waitFor(() => expect(post).toHaveBeenCalled());
  expect((post.mock.calls[0][1] as { body: string }).body).toContain("*** Delete File: /Notes/Draft note.md\n*** If Match: e1");
  await waitFor(() => expect(screen.queryByRole("treeitem", { name: "Draft note" })).toBeNull());
});

it("moves a dropped tree row by its stable ID and refuses its descendants", async () => {
  const projects = { id: "projects", path: "/Projects", kind: "directory", etag: "p1" };
  const reading = { id: "reading", path: "/Projects/Reading", kind: "directory", etag: "r1" };
  const tasks = { id: "tasks", path: "/Tasks.data", kind: "table", etag: "t1" };
  const archive = { id: "archive", path: "/Archive", kind: "directory", etag: "a1" };
  let moved = false;
  const movedTasks = { ...tasks, path: "/Archive/Tasks.data" };
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (path.endsWith("/list")) return response(query?.path === "/" ? moved ? [projects, archive] : [projects, tasks, archive] : query?.path === "/Projects" ? [reading] : query?.path === "/Archive" && moved ? [movedTasks] : []) as never;
    return response(query?.nodeID === "tasks" ? tasks : query?.nodeID === "archive" ? archive : query?.path === reading.path ? reading : projects) as never;
  });
  const move = vi.spyOn(client, "POST").mockImplementation(async () => {
    moved = true;
    return response({ requestID: "r", status: "committed", items: [] }) as never;
  });
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Expand Projects" }));
  await screen.findByRole("treeitem", { name: "Reading" });
  const taskRow = await screen.findByRole("treeitem", { name: "Tasks" });
  const archiveRow = screen.getByRole("treeitem", { name: "Archive" });
  fireEvent.dragStart(taskRow, { dataTransfer: { setData: vi.fn() } });
  fireEvent.dragOver(archiveRow);
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  fireEvent.dragEnter(archiveRow);
  await act(async () => { await vi.advanceTimersByTimeAsync(600); });
  expect(archiveRow.getAttribute("aria-expanded")).toBe("true");
  vi.useRealTimers();
  fireEvent.drop(archiveRow);
  await waitFor(() => expect(move).toHaveBeenCalled());
  expect((move.mock.calls[0][1] as { body: { destination: string; destinationParentID: string } }).body).toMatchObject({ destination: "/Archive/Tasks.data", destinationParentID: "archive" });
  await screen.findByRole("treeitem", { name: "Tasks" });
  const projectRow = screen.getByRole("treeitem", { name: "Projects" });
  const readingRow = screen.getByRole("treeitem", { name: "Reading" });
  fireEvent.dragStart(projectRow, { dataTransfer: { setData: vi.fn() } });
  fireEvent.dragOver(readingRow);
  fireEvent.drop(readingRow);
  expect(move).toHaveBeenCalledTimes(1);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(reading.path).toBe("/Projects/Reading");
});

it("blocks deletion of a referenced table with a human-readable relation", async () => {
  const people = { id: "people", path: "/People.data", kind: "table", etag: "p1", definition: { definitionETag: "d1", tableETag: "t1", fields: [{ id: "name", name: "Name", kind: "text" }] } };
  const tasks = { id: "tasks", path: "/Tasks.data", kind: "table", etag: "t1", definition: { fields: [{ id: "assignee", name: "Assignee", kind: "relation" }] } };
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (path.endsWith("/list")) return response(query?.path === "/" ? [people, tasks] : []) as never;
    return response(query?.nodeID === "tasks" ? tasks : people) as never;
  });
  const remove = vi.spyOn(client, "DELETE").mockResolvedValue(response({ kind: "preview", action: "dropTable", tableID: "people", path: people.path, definitionETag: "d1", tableETag: "t1", counts: { rows: 0 }, dependents: [{ tableID: "tasks", fieldID: "assignee", reason: "relation" }], blockers: [{ code: "reference_in_use", message: "linked" }] }) as never);
  mount();
  fireEvent.keyDown(await screen.findByRole("button", { name: `${shellText("Actions")} People` }), { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("DeleteEllipsis") }));
  expect(await screen.findByText(/People.*Tasks › Assignee/)).toBeTruthy();
  expect(screen.getByRole("link", { name: formatMessage(shellText("OpenItem"), { name: "Tasks" }) })).toBeTruthy();
  expect(screen.queryByRole("button", { name: shellText("DeleteTable") })).toBeNull();
  expect(remove).toHaveBeenCalledTimes(1);
  expect((remove.mock.calls[0][1] as { params: { query: { preview?: boolean } } }).params.query.preview).toBe(true);
});

const archive = { id: "node_archive", path: "/Archive", kind: "directory", etag: "node_archive-1" };
const archivePreview = { kind: "preview", nodeID: archive.id, path: archive.path, etag: "subtree-1", count: 4, samples: [
  { name: "Design handbook.md", kind: "document" }, { name: "Reading", kind: "directory" }, { name: "Customers.data", kind: "table" },
] };
type SubtreeQuery = { nodeID: string; expectedPath: string; ifMatch?: string; preview?: boolean };

async function openFolderDelete(name: string) {
  fireEvent.keyDown(await screen.findByRole("button", { name: `${shellText("Actions")} ${name}` }), { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("DeleteEllipsis") }));
  return within(await screen.findByRole("dialog"));
}

it("confirms the server's recursive count and sends one guarded delete without exposing IDs", async () => {
  let deleted = false;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => response(path.endsWith("/list") ? deleted ? [] : [archive] : archive) as never);
  const remove = vi.spyOn(client, "DELETE").mockImplementation(async (_path: string, options: unknown) => {
    if ((options as { params: { query: SubtreeQuery } }).params.query.preview) return response(archivePreview) as never;
    deleted = true;
    return response({ requestID: "r", status: "committed", items: [{ count: 4 }] }) as never;
  });
  mount();
  const dialog = await openFolderDelete("Archive");
  expect(dialog.getByRole("heading").textContent).toBe("Delete “Archive” and 3 items in it?");
  expect(screen.getByRole("dialog").textContent).not.toMatch(/node_|etag|subtree-1/i);
  expect(dialog.getByText("Design handbook")).toBeTruthy();
  expect(dialog.getByText("Customers")).toBeTruthy();
  expect(document.activeElement).toBe(dialog.getByRole("button", { name: "Cancel" }));
  fireEvent.click(dialog.getByRole("button", { name: "Delete 4 items" }));
  await waitFor(() => expect(screen.queryByRole("treeitem", { name: "Archive" })).toBeNull());
  expect(remove).toHaveBeenCalledTimes(2);
  expect(remove.mock.calls[1]).toMatchObject(["/api/v1/workspace/files/subtree", { params: {
    query: { nodeID: archive.id, expectedPath: archive.path, ifMatch: archivePreview.etag },
    header: { "Idempotency-Key": expect.any(String) },
  } }]);
});

it("names the blocked descendant and opens its outside referrer after a refused confirmation", async () => {
  const projects = { ...archive, id: "node_projects", path: "/Projects" };
  const blocker = { targetName: "People.data", targetKind: "table", sourceNodeID: "node_tasks", sourcePath: "/Archive/Tasks.data", fieldName: "Assignee" };
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => response(path.endsWith("/list") ? [projects] : projects) as never);
  const remove = vi.spyOn(client, "DELETE").mockImplementation(async (_path: string, options: unknown) => {
    if ((options as { params: { query: SubtreeQuery } }).params.query.preview) return response({ ...archivePreview, nodeID: projects.id, path: projects.path }) as never;
    return response({ requestID: "r", status: "failed", error: { code: "reference_in_use", message: "Blocked", subtreeReference: blocker } }) as never;
  });
  const { open } = mount();
  const dialog = await openFolderDelete("Projects");
  fireEvent.click(dialog.getByRole("button", { name: "Delete 4 items" }));
  await dialog.findByText("“People” can’t be deleted: Tasks › Assignee links to it.");
  expect(dialog.queryByRole("button", { name: /^Delete/ })).toBeNull();
  fireEvent.click(dialog.getByRole("link", { name: "Open Tasks" }));
  expect(open).toHaveBeenCalledWith({ id: "node_tasks", kind: "table" });
  expect(remove).toHaveBeenCalledTimes(2);
  expect(remove.mock.calls[0]).toMatchObject(["/api/v1/workspace/files/subtree", { params: { query: { preview: true } } }]);
});

it("keeps the old preview across refetch, then shows the new count and requires another confirmation", async () => {
  let changed = false;
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    const node = changed ? { ...archive, etag: "node_archive-2" } : archive;
    return response(path.endsWith("/list") ? [node] : node) as never;
  });
  const current = { ...archivePreview, etag: "subtree-2", count: 5, samples: [...archivePreview.samples, { name: "New.md", kind: "document" }] };
  const remove = vi.spyOn(client, "DELETE").mockImplementation(async (_path: string, options: unknown) => {
    const query = (options as { params: { query: SubtreeQuery } }).params.query;
    if (query.preview) return response(changed ? current : archivePreview) as never;
    return response(query.ifMatch === archivePreview.etag
      ? { requestID: "r", status: "failed", error: { code: "etag_conflict", message: "Changed" } }
      : { requestID: "r2", status: "committed", items: [{ count: 5 }] }) as never;
  });
  const { cache } = mount();
  const dialog = await openFolderDelete("Archive");
  changed = true;
  await act(async () => { await cache.invalidateQueries({ queryKey: ["workspace-children"] }); });
  expect(dialog.getByRole("heading").textContent).toBe("Delete “Archive” and 3 items in it?");
  expect(remove).toHaveBeenCalledTimes(1);

  fireEvent.click(dialog.getByRole("button", { name: "Delete 4 items" }));
  await dialog.findByRole("heading", { name: "Delete “Archive” and 4 items in it?" });
  expect(dialog.getByText("New")).toBeTruthy();
  expect(dialog.getByRole("alert").textContent).toBe("This item changed. Please confirm again.");
  await waitFor(() => expect(document.activeElement).toBe(dialog.getByRole("button", { name: "Cancel" })));
  expect(remove).toHaveBeenCalledTimes(3);
  expect((remove.mock.calls[1][1] as { params: { query: SubtreeQuery } }).params.query.ifMatch).toBe(archivePreview.etag);

  fireEvent.click(dialog.getByRole("button", { name: "Delete 5 items" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect((remove.mock.calls[3][1] as { params: { query: SubtreeQuery } }).params.query.ifMatch).toBe(current.etag);
});

it("confirms table deletion only against the displayed row count and ETags", async () => {
  const table = { id: "design", path: "/Design handbook.data", kind: "table", etag: "n1", definition: { definitionETag: "d1", tableETag: "t1", fields: [] } };
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (path.endsWith("/list")) return response(query?.path === "/" ? [table] : []) as never;
    return response(table) as never;
  });
  const remove = vi.spyOn(client, "DELETE").mockImplementation(async (_path, options) => {
    const query = (options as { params: { query: { preview?: boolean; ifDefinitionETag: string; ifTableMatch: string } } }).params.query;
    return response(query.preview
      ? { kind: "preview", action: "dropTable", tableID: table.id, path: table.path, definitionETag: "d1", tableETag: "t1", counts: { rows: 17 }, dependents: [], blockers: [] }
      : { requestID: "r", status: "committed", items: [] }) as never;
  });
  mount();
  fireEvent.keyDown(await screen.findByRole("button", { name: `${shellText("Actions")} Design handbook` }), { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("DeleteEllipsis") }));
  expect(await screen.findByText(formatMessage(shellText("DeleteTableEffect"), { count: 17 }))).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: shellText("DeleteTable") }));
  await waitFor(() => expect(remove).toHaveBeenCalledTimes(2));
  expect((remove.mock.calls[0][1] as { params: { query: { preview?: boolean } } }).params.query.preview).toBe(true);
  expect((remove.mock.calls[1][1] as { params: { query: { preview?: boolean; ifDefinitionETag: string; ifTableMatch: string } } }).params.query).toMatchObject({ ifDefinitionETag: "d1", ifTableMatch: "t1" });
});

it("refreshes a table preview after its ETag changes while confirmation is open", async () => {
  let revision = 1;
  const table = () => ({ id: "design", path: "/Design.data", kind: "table", etag: `n${revision}`, definition: { definitionETag: `d${revision}`, tableETag: `t${revision}`, fields: [] } });
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (path.endsWith("/list")) return response(query?.path === "/" ? [table()] : []) as never;
    return response(table()) as never;
  });
  const remove = vi.spyOn(client, "DELETE").mockImplementation(async (_path, options) => {
    const query = (options as { params: { query: { preview?: boolean } } }).params.query;
    const version = query.preview && revision === 1 ? 1 : revision;
    return response(query.preview
      ? { kind: "preview", action: "dropTable", tableID: "design", path: "/Design.data", definitionETag: `d${version}`, tableETag: `t${version}`, counts: { rows: version === 1 ? 4 : 8 }, dependents: [], blockers: [] }
      : { requestID: "r", status: "committed", items: [] }) as never;
  });
  mount();
  fireEvent.keyDown(await screen.findByRole("button", { name: `${shellText("Actions")} Design` }), { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("DeleteEllipsis") }));
  await screen.findByText(formatMessage(shellText("DeleteTableEffect"), { count: 4 }));
  revision = 2;
  fireEvent.click(screen.getByRole("button", { name: shellText("DeleteTable") }));
  await screen.findByText(shellText("ChangedWhileConfirming"));
  await screen.findByText(formatMessage(shellText("DeleteTableEffect"), { count: 8 }));
  expect(remove).toHaveBeenCalledTimes(2);
  fireEvent.click(screen.getByRole("button", { name: shellText("DeleteTable") }));
  await waitFor(() => expect(remove).toHaveBeenCalledTimes(3));
  expect((remove.mock.calls[2][1] as { params: { query: { ifDefinitionETag: string; ifTableMatch: string } } }).params.query).toMatchObject({ ifDefinitionETag: "d2", ifTableMatch: "t2" });
});

it.each([{ locale: "en", name: "Name" }, { locale: "zh-Hans", name: "名称" }] as const)("uses Untitled 2 and opens only the recovered table receipt identity ($name)", async ({ locale, name }) => {
  chooseLocale(locale);
  const untitled = shellText("Untitled");
  const existing = { id: "occupied", path: `/${untitled}`, kind: "table" };
  const created = { id: "actual", path: `/${untitled} 2`, kind: "table" };
  let id: string;
  let collidingID: string;
  const get = vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
    if (endpoint.endsWith("/{requestID}")) {
      expect((options as { params: { path: { requestID: string } } }).params.path.requestID).toBe(id);
      return response({ requestID: id, status: "committed", items: [
        { action: "insert", status: "applied", nodeID: "wrong" },
        { action: "createTable", status: "applied", nodeID: created.id, defaultViewID: "default", defaultViewETag: "V/1+" },
      ] }) as never;
    }
    if (endpoint.endsWith("/list")) return response(id ? [existing, created] : [existing]) as never;
    return response(created) as never;
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (_endpoint, options) => {
    const body = (options as { body: { requestID: string; path: string } }).body;
    if (body.path === existing.path) {
      collidingID = body.requestID;
      return response({ requestID: collidingID, status: "failed", items: [], error: { code: "key_conflict", message: "Destination already exists" } }) as never;
    }
    id = body.requestID;
    throw new TypeError("Lost reply");
  });
  mount();
  fireEvent.keyDown(screen.getByRole("button", { name: shellText("New") }), { key: "Enter" });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("Table") }));
  const check = await screen.findByRole("button", { name: wt("CheckReceipt") });
  expect(mocks.navigate).not.toHaveBeenCalled();
  fireEvent.click(check);
  await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith({ href: "/workspace?nodeID=actual&view=default&viewETag=V%2F1%2B", state: { newTableID: "actual" } }));
  expect(await screen.findByDisplayValue(`${untitled} 2`)).toBeTruthy();
  expect(get).toHaveBeenCalledWith("/api/v1/workspace/writes/{requestID}", expect.objectContaining({ params: { path: { requestID: id! } } }));
  expect(post).toHaveBeenCalledTimes(2);
  expect(id!).not.toBe(collidingID!);
  expect(post).toHaveBeenNthCalledWith(2, "/api/v1/workspace/tables", { body: { requestID: id!, path: created.path, fields: [{ name, kind: "text", primary: true }] } });
});

it("pages the tree in batches of 200 without hiding the following child", async () => {
  const entries = Array.from({ length: 201 }, (_, index) => ({ id: `doc-${index}`, path: `/Doc ${String(index).padStart(3, "0")}.md`, kind: "document" }));
  const cursors: (string | undefined)[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (_endpoint, options) => {
    const { after, limit } = (options as { params: { query: { after?: string; limit: number } } }).params.query;
    cursors.push(after);
    const start = after ? entries.findIndex(entry => entry.path.slice(1) === after) + 1 : 0;
    return response(entries.slice(start, start + limit)) as never;
  });
  mount();
  expect(await screen.findByRole("treeitem", { name: "Doc 199" })).toBeTruthy();
  expect(screen.getAllByRole("treeitem")).toHaveLength(200);
  fireEvent.click(screen.getByRole("button", { name: shellText("MoreLibraryItems") }));
  expect(await screen.findByRole("treeitem", { name: "Doc 200" })).toBeTruthy();
  expect(cursors).toEqual([undefined, "Doc 099.md", "Doc 199.md"]);
});

it("never offers Delete table for a preview missing its row count", async () => {
  const table = { id: "people", path: "/People.data", kind: "table", etag: "n1", definition: { definitionETag: "d1", tableETag: "t1" } };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => response(endpoint.endsWith("/list") ? [table] : table) as never);
  const remove = vi.spyOn(client, "DELETE").mockResolvedValue(response({ kind: "preview", action: "dropTable", tableID: table.id, path: table.path, definitionETag: "d1", tableETag: "t1", counts: {}, dependents: [], blockers: [] }) as never);
  mount();
  fireEvent.keyDown(await screen.findByRole("treeitem", { name: "People" }), { key: "Delete" });
  expect(await screen.findByRole("alert")).toHaveProperty("textContent", shellText("CountUnavailable"));
  expect(screen.queryByRole("button", { name: shellText("DeleteTable") })).toBeNull();
  expect(remove).toHaveBeenCalledTimes(1);
});

it("uses the folder picked by keyboard without displaying node IDs", async () => {
  const doc = { id: "original", path: "/Draft note.md", kind: "document", etag: "e1" };
  const projects = { id: "node_projects", path: "/Projects", kind: "directory" };
  const reading = { id: "node_reading", path: "/Projects/Reading", kind: "directory" };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string } } })?.params?.query;
    return response(endpoint.endsWith("/list") ? query?.path === "/" ? [doc, projects] : [reading] : doc) as never;
  });
  const move = vi.spyOn(client, "POST").mockResolvedValue(response({ requestID: "r", status: "failed", items: [], error: { code: "path_conflict", message: "The destination directory changed" } }) as never);
  mount();
  fireEvent.keyDown(await screen.findByRole("treeitem", { name: "Draft note" }), { key: "F10", shiftKey: true });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("MoveTo") }));
  const picker = within(await screen.findByRole("dialog"));
  fireEvent.keyDown(await picker.findByRole("treeitem", { name: "Projects" }), { key: "ArrowRight" });
  fireEvent.keyDown(await picker.findByRole("treeitem", { name: "Reading" }), { key: "Enter" });
  expect(picker.queryByText(/node_/)).toBeNull();
  fireEvent.click(picker.getByRole("button", { name: shellText("Move") }));
  await waitFor(() => expect(move).toHaveBeenCalledExactlyOnceWith("/api/v1/workspace/files/move", { body: {
    requestID: expect.any(String), ref: { nodeID: doc.id, admissionPath: doc.path }, expectedPath: doc.path, ifMatch: doc.etag,
    destination: "/Projects/Reading/Draft note.md", destinationParentID: reading.id,
  } }));
  await picker.findByText("The destination directory changed");
  expect((picker.getByRole("button", { name: shellText("Move") }) as HTMLButtonElement).disabled).toBe(true);
});

it("indents No items and No matches under their parent folder in the Move chooser while keeping move working", async () => {
  const doc = { id: "doc1", path: "/Notes/Draft.md", kind: "document", etag: "e1" };
  const notesDir = { id: "node_notes", path: "/Notes", kind: "directory" };
  const projects = { id: "node_projects", path: "/Projects", kind: "directory" };
  const reading = { id: "node_reading", path: "/Projects/Reading", kind: "directory" };
  const archiveDir = { id: "node_archive", path: "/Archive", kind: "directory" };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string } } })?.params?.query;
    if (!endpoint.endsWith("/list")) return response(doc) as never;
    if (query?.path === "/") return response([notesDir, projects, archiveDir]) as never;
    if (query?.path === "/Notes") return response([doc]) as never;
    if (query?.path === "/Projects") return response([reading]) as never;
    return response([]) as never;
  });
  const move = vi.spyOn(client, "POST").mockResolvedValue(response({ requestID: "r", status: "committed", items: [] }) as never);
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Expand Notes" }));
  fireEvent.keyDown(await screen.findByRole("treeitem", { name: "Draft" }), { key: "F10", shiftKey: true });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("MoveTo") }));
  const picker = within(await screen.findByRole("dialog"));
  const moveButton = picker.getByRole("button", { name: shellText("Move") }) as HTMLButtonElement;
  expect(moveButton.disabled).toBe(true);

  fireEvent.click(await picker.findByRole("button", { name: "Expand Archive" }));
  const emptyItem = await picker.findByText(wt("Empty"));
  expect(Number.parseInt(emptyItem.style.paddingInlineStart, 10)).toBe(40);
  expect(moveButton.disabled).toBe(true);

  fireEvent.click(picker.getByRole("button", { name: "Expand Notes" }));
  const noMatchesItem = await picker.findByText(wt("NoMatches"));
  expect(Number.parseInt(noMatchesItem.style.paddingInlineStart, 10)).toBe(40);
  expect(moveButton.disabled).toBe(true);

  fireEvent.click(picker.getByRole("button", { name: "Expand Projects" }));
  const readingItem = await picker.findByRole("treeitem", { name: "Reading" });
  fireEvent.click(within(readingItem).getByRole("button", { name: "Expand Reading" }));
  const nestedEmpty = await within(readingItem).findByText(wt("Empty"));
  expect(Number.parseInt(nestedEmpty.style.paddingInlineStart, 10)).toBe(52);

  fireEvent.click(within(readingItem).getByRole("button", { name: "Reading" }));
  expect(readingItem.getAttribute("aria-selected")).toBe("true");
  expect(moveButton.disabled).toBe(false);

  fireEvent.click(moveButton);
  await waitFor(() => expect(move).toHaveBeenCalledExactlyOnceWith("/api/v1/workspace/files/move", { body: {
    requestID: expect.any(String),
    ref: { nodeID: doc.id, admissionPath: doc.path },
    expectedPath: doc.path,
    ifMatch: doc.etag,
    destination: "/Projects/Reading/Draft.md",
    destinationParentID: reading.id,
  } }));
});

it("shows the full title tooltip on hover and keyboard focus for truncated long siblings", async () => {
  const prefix = "Quarterly engineering architecture review — ";
  const firstTitle = `${prefix}platform capacity forecast alpha variant report`;
  const secondTitle = `${prefix}platform capacity forecast beta variant report`;
  const first = { id: "long-1", path: `/${firstTitle}.md`, kind: "document", etag: "e1" };
  const second = { id: "long-2", path: `/${secondTitle}.md`, kind: "document", etag: "e2" };
  const short = { id: "short-1", path: "/Brief.md", kind: "document", etag: "e3" };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => response(endpoint.endsWith("/list") ? [first, second, short] : first) as never);
  const user = userEvent.setup();
  mount();
  const firstRow = await screen.findByRole("treeitem", { name: firstTitle });
  const secondRow = screen.getByRole("treeitem", { name: secondTitle });
  const shortRow = screen.getByRole("treeitem", { name: "Brief" });
  const setWidth = (row: HTMLElement, scrollWidth: number, clientWidth: number) => {
    const label = row.querySelector("[data-library-label]");
    expect(label).not.toBeNull();
    Object.defineProperty(label!, "scrollWidth", { value: scrollWidth, configurable: true });
    Object.defineProperty(label!, "clientWidth", { value: clientWidth, configurable: true });
  };
  setWidth(firstRow, 420, 140);
  setWidth(secondRow, 420, 140);
  setWidth(shortRow, 60, 140);

  act(() => { firstRow.focus(); });
  expect((await screen.findByRole("tooltip")).textContent).toBe(firstTitle);

  act(() => { secondRow.focus(); });
  await waitFor(() => expect(screen.getByRole("tooltip").textContent).toBe(secondTitle));

  act(() => { shortRow.focus(); });
  await waitFor(() => expect(screen.queryByRole("tooltip")).toBeNull());

  await user.hover(within(firstRow).getByRole("button", { name: firstTitle }));
  expect((await screen.findByRole("tooltip")).textContent).toBe(firstTitle);

  act(() => { secondRow.focus(); });
  await waitFor(() => expect(screen.getAllByRole("tooltip").map(node => node.textContent)).toEqual([secondTitle]));

  const tooltipContent = screen.getByRole("tooltip");
  expect(tooltipContent.getAttribute("data-slot")).toBe("tooltip-content");
  expect(tooltipContent.className).toContain("pointer-events-none");
  expect(tooltipContent.parentElement?.hasAttribute("data-radix-popper-content-wrapper")).toBe(true);

  fireEvent.dragStart(secondRow, { dataTransfer: { setData: vi.fn() } });
  await waitFor(() => expect(screen.queryByRole("tooltip")).toBeNull());

  fireEvent.contextMenu(firstRow);
  const menu = await screen.findByRole("menu");
  expect(menu.getAttribute("data-slot")).toBeNull();
  expect(menu.parentElement?.hasAttribute("data-radix-popper-content-wrapper")).toBe(true);
});

it("does not override moved focus when a deferred delete-cancel restore frame runs", async () => {
  const people = { id: "people", path: "/People.data", kind: "table", etag: "p1", definition: { definitionETag: "d1", tableETag: "t1", fields: [{ id: "name", name: "Name", kind: "text" }] } };
  const handbook = { id: "handbook", path: "/Design handbook.md", kind: "document", etag: "h1" };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (endpoint.endsWith("/list")) return response(query?.path === "/" ? [people, handbook] : []) as never;
    return response(query?.nodeID === "handbook" || query?.path === handbook.path ? handbook : people) as never;
  });
  vi.spyOn(client, "DELETE").mockResolvedValue(response({
    kind: "preview", action: "dropTable", tableID: "people", path: people.path, definitionETag: "d1", tableETag: "t1",
    counts: { rows: 0 }, dependents: [], blockers: [],
  }) as never);
  const { open } = mount();
  const peopleRow = await screen.findByRole("treeitem", { name: "People" });
  const handbookRow = screen.getByRole("treeitem", { name: "Design handbook" });

  let nextID = 1;
  const frames = new Map<number, FrameRequestCallback>();
  vi.spyOn(window, "requestAnimationFrame").mockImplementation(cb => {
    const id = nextID++;
    frames.set(id, cb);
    return id;
  });
  vi.spyOn(window, "cancelAnimationFrame").mockImplementation(id => { frames.delete(id); });
  const flushFrames = () => {
    const queued = [...frames.values()];
    frames.clear();
    act(() => { for (const cb of queued) cb(0); });
  };

  fireEvent.keyDown(peopleRow, { key: "F10", shiftKey: true });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("DeleteEllipsis") }));
  const cancel = await screen.findByRole("button", { name: shellText("Cancel") });
  expect(document.activeElement).toBe(cancel);
  fireEvent.click(cancel);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(frames.size).toBeGreaterThan(0);

  act(() => { handbookRow.focus(); });
  expect(document.activeElement).toBe(handbookRow);
  flushFrames();
  expect(document.activeElement).toBe(handbookRow);
  fireEvent.keyDown(handbookRow, { key: "Enter" });
  expect(open).toHaveBeenLastCalledWith(expect.objectContaining({ id: "handbook" }));

  fireEvent.keyDown(peopleRow, { key: "F10", shiftKey: true });
  fireEvent.click(await screen.findByRole("menuitem", { name: shellText("DeleteEllipsis") }));
  const secondCancel = await screen.findByRole("button", { name: shellText("Cancel") });
  fireEvent.click(secondCancel);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(frames.size).toBeGreaterThan(0);
  flushFrames();
  expect(document.activeElement).toBe(peopleRow);
});

it("refreshes the node guard after a concurrent table rename conflict so an explicit retry succeeds", async () => {
  const root = { id: "root", path: "/", kind: "directory", etag: "r1" };
  let current = { id: "tbl1", path: "/Untitled", kind: "table", etag: "e1", definition: { name: "Untitled", definitionETag: "d1", tableETag: "t1" } };
  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (endpoint.endsWith("/list")) return response(query?.path === "/" ? [current] : []) as never;
    if (query?.path === "/") return response(root) as never;
    return response(current) as never;
  });
  let attempts = 0;
  const move = vi.spyOn(client, "POST").mockImplementation(async () => {
    attempts++;
    if (attempts === 1) {
      current = { ...current, path: "/Concurrent display name", etag: "e2", definition: { name: "Concurrent display name", definitionETag: "d1", tableETag: "t2" } };
      return response({ requestID: "req-1", status: "failed", items: [], error: { code: "path_conflict", message: "The source moved; select its current location again" } }) as never;
    }
    current = { ...current, path: "/Conflicted table", etag: "e3", definition: { name: "Conflicted table", definitionETag: "d1", tableETag: "t3" } };
    return response({ requestID: "req-2", status: "committed", items: [{ action: "move", status: "applied", nodeID: "tbl1", path: "/Concurrent display name", etag: "e3" }] }) as never;
  });
  mount();
  const row = await screen.findByRole("treeitem", { name: "Untitled" });
  fireEvent.keyDown(row, { key: "F2" });
  const input = await screen.findByRole<HTMLInputElement>("textbox", { name: shellText("Rename") });
  fireEvent.change(input, { target: { value: "Conflicted table" } });
  fireEvent.keyDown(input, { key: "Enter" });

  expect((await screen.findByRole("alert")).textContent).toContain("The source moved; select its current location again");
  expect(input.value).toBe("Conflicted table");

  fireEvent.keyDown(input, { key: "Enter" });
  await waitFor(() => expect(move).toHaveBeenCalledTimes(2));
  const firstBody = (move.mock.calls[0][1] as { body: { ifMatch: string; expectedPath: string; destination: string } }).body;
  const secondBody = (move.mock.calls[1][1] as { body: { ifMatch: string; expectedPath: string; destination: string } }).body;
  expect(firstBody).toMatchObject({ ifMatch: "e1", expectedPath: "/Untitled", destination: "/Conflicted table" });
  expect(secondBody).toMatchObject({ ifMatch: "e2", expectedPath: "/Concurrent display name", destination: "/Conflicted table" });
  await waitFor(() => expect(screen.queryByRole("textbox", { name: shellText("Rename") })).toBeNull());
});

it("allows deep long filenames to expand inside a horizontally scrollable tree without truncate clipping (M14)", async () => {
  const dir1 = { id: "d1", path: "/LevelOneFolder", kind: "directory" };
  const dir2 = { id: "d2", path: "/LevelOneFolder/LevelTwoFolder", kind: "directory" };
  const longName = "2026-12-09_超长深度嵌套分析报告文件名末尾标识END999";
  const deepDoc = { id: "doc_deep", path: `/LevelOneFolder/LevelTwoFolder/${longName}.md`, kind: "document" };
  vi.spyOn(client, "GET").mockImplementation(async (_endpoint: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string } } })?.params?.query;
    if (query?.path === "/") return response([dir1]) as never;
    if (query?.path === "/LevelOneFolder") return response([dir2]) as never;
    if (query?.path === "/LevelOneFolder/LevelTwoFolder") return response([deepDoc]) as never;
    return response([]) as never;
  });

  mount();
  const level1 = await screen.findByRole("treeitem", { name: "LevelOneFolder" });
  fireEvent.click(within(level1).getByRole("button", { name: `${shellText("Expand")} LevelOneFolder` }));
  const level2 = await screen.findByRole("treeitem", { name: "LevelTwoFolder" });
  fireEvent.click(within(level2).getByRole("button", { name: `${shellText("Expand")} LevelTwoFolder` }));
  const deepItem = await screen.findByRole("treeitem", { name: longName });

  const scroller = document.querySelector("[data-library-tree-scroll]");
  expect(scroller).not.toBeNull();
  expect(scroller!.className).toContain("overflow-x-auto");
  expect(scroller!.className).toContain("min-w-0");

  const tree = screen.getByRole("tree", { name: shellText("ShellLibrary") });
  expect(tree.className).toContain("min-w-full");
  expect(tree.className).toContain("w-max");

  const openBtn = within(deepItem).getByRole("button", { name: longName });
  expect(openBtn.className).not.toContain("min-w-0");
  expect(openBtn.className).toContain("text-[13px]");
  const label = deepItem.querySelector("[data-library-label]")!;
  expect(label).not.toBeNull();
  expect(label.textContent).toBe(longName);
  expect(label.className).not.toContain("truncate");
  expect(label.className).toContain("whitespace-nowrap");
});

it("does not flash Loading during background refetch and does not re-request files/list when switching selected files", async () => {
  const docA = { id: "doc_a", path: "/Notes/Alpha.md", kind: "document", etag: "a1" };
  const docB = { id: "doc_b", path: "/Notes/Beta.md", kind: "document", etag: "b1" };
  let holdNotesRefetch = false;
  let releaseNotesRefetch: (() => void) | undefined;
  const listCalls: string[] = [];

  vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
    const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
    if (endpoint.endsWith("/list")) {
      const targetPath = query?.path ?? "";
      listCalls.push(targetPath);
      if (targetPath === "/") return response([notes]) as never;
      if (targetPath === "/Notes") {
        if (holdNotesRefetch) {
          await new Promise<void>(resolve => { releaseNotesRefetch = resolve; });
        }
        return response([docA, docB]) as never;
      }
      return response([]) as never;
    }
    if (query?.nodeID === "doc_a" || query?.path === docA.path) return response(docA) as never;
    if (query?.nodeID === "doc_b" || query?.path === docB.path) return response(docB) as never;
    return response(notes) as never;
  });

  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const open = vi.fn();
  const { rerender } = render(
    <QueryClientProvider client={cache}>
      <LibraryTree actions selected={{ id: docA.id, path: docA.path }} onOpen={open} />
    </QueryClientProvider>,
  );

  await screen.findByRole("treeitem", { name: "Alpha" });
  expect(screen.getByRole("treeitem", { name: "Beta" })).toBeTruthy();
  const callsAfterInitialExpand = listCalls.length;

  rerender(
    <QueryClientProvider client={cache}>
      <LibraryTree actions selected={{ id: docB.id, path: docB.path }} onOpen={open} />
    </QueryClientProvider>,
  );
  await waitFor(() => {
    expect(screen.getByRole("treeitem", { name: "Beta" }).getAttribute("aria-selected")).toBe("true");
  });
  expect(listCalls).toHaveLength(callsAfterInitialExpand);
  expect(screen.queryByRole("status")).toBeNull();

  holdNotesRefetch = true;
  void cache.invalidateQueries({ queryKey: ["workspace-children", "/Notes"] });
  await waitFor(() => expect(listCalls.filter(p => p === "/Notes").length).toBeGreaterThan(1));
  expect(screen.queryByRole("status")).toBeNull();
  expect(screen.getByRole("treeitem", { name: "Alpha" })).toBeTruthy();
  expect(screen.getByRole("treeitem", { name: "Beta" })).toBeTruthy();

  releaseNotesRefetch?.();
  await waitFor(() => expect(screen.queryByRole("status")).toBeNull());
});
