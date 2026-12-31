// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import { useContext, useEffect } from "react";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useLibraryRename } from "@/components/workspace/library-rename";
import { LIBRARY_SUBNAV_WIDTH, LibraryLeafModeContext, LibraryShell } from "@/components/workspace/library-shell";
import { CreateLibraryChild, RequestLibraryAction } from "@/components/workspace/library-tree";
import { WorkspacePending, useWorkspacePending } from "@/components/workspace/write";
import { client } from "@/lib/api";
import { PINNED_FOLDERS_STORAGE_KEY } from "@/lib/workspace-pins";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("min-width: 960px"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

function LeafStub({ isLeaf }: { isLeaf: boolean }) {
  const setLeaf = useContext(LibraryLeafModeContext);
  useEffect(() => {
    setLeaf(isLeaf);
    return () => setLeaf(false);
  }, [isLeaf, setLeaf]);
  return <div>{isLeaf ? "Leaf Document" : "Workspace Content"}</div>;
}

function mountShell(initialEntry = "/workspace", isLeaf = false) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "admin", admin: true });
  const root = createRootRoute();
  const layout = createRoute({ getParentRoute: () => root, id: "library", component: LibraryShell });
  const workspace = createRoute({ getParentRoute: () => layout, path: "/workspace", component: () => <LeafStub isLeaf={isLeaf} /> });
  const uploads = createRoute({ getParentRoute: () => layout, path: "/uploads", component: () => <div>Uploads Content</div> });
  const router = createRouter({
    routeTree: root.addChildren([layout.addChildren([workspace, uploads])]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  });
  return {
    router,
    ...render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  };
}

describe("LibraryShell 216px subnav rail", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    localStorage.clear();
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string) => {
      if (endpoint === "/api/v1/workspace/summary") {
        return {
          data: {
            code: "ok",
            data: { counts: { all: 2, document: 1, table: 1 }, tags: [] },
          },
          response: new Response(null),
        } as never;
      }
      if (endpoint === "/api/v1/workspace/nodes") {
        return {
          data: {
            code: "ok",
            data: [
              { nodeID: "dir_1", parentID: "root", path: "/产品研发", kind: "directory", name: "产品研发", updatedAt: "2026-12-30T10:00:00Z", itemCount: 2 },
              { nodeID: "dir_sub", parentID: "dir_1", path: "/产品研发/周报", kind: "directory", name: "周报", updatedAt: "2026-12-30T10:00:00Z", itemCount: 1 },
              { nodeID: "doc_1", parentID: "dir_sub", path: "/产品研发/周报/W52", kind: "document", name: "W52", updatedAt: "2026-12-30T10:00:00Z", sizeBytes: 120 },
              { nodeID: "tbl_1", parentID: "dir_1", path: "/产品研发/话题表", kind: "table", name: "话题表", updatedAt: "2026-12-30T10:00:00Z", itemCount: 5 },
            ],
          },
          response: new Response(null),
        } as never;
      }
      return { data: { code: "ok", data: [] }, response: new Response(null) } as never;
    });
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders fixed 216px subnav with views & types counts, no drag resize handle, and no dashboard nav item", async () => {
    expect(LIBRARY_SUBNAV_WIDTH).toBe(216);
    mountShell();
    const aside = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
    expect(aside.className).toContain("w-[216px]");
    expect(aside.className).toContain("shrink-0");
    expect(screen.queryByRole("separator")).toBeNull();
    expect(aside.querySelector("[data-subnav-resize-handle]")).toBeNull();

    await waitFor(() => {
      expect(screen.getByRole("button", { name: new RegExp(shellText("LibraryAllItems")) }).textContent).toContain("2");
    });
    expect(screen.getByRole("button", { name: new RegExp(shellText("LibraryDocuments")) }).textContent).toContain("1");
    expect(screen.getByRole("button", { name: new RegExp(shellText("LibraryTables")) }).textContent).toContain("1");
    expect(screen.getByRole("link", { name: shellText("ShellFilesAttachments") })).toBeTruthy();
    expect(screen.queryByText(shellText("Dashboard"))).toBeNull();
  });

  it("lists only folders in Pinned folders with 12px guide strips and no leaf nodes", async () => {
    localStorage.setItem(PINNED_FOLDERS_STORAGE_KEY, JSON.stringify(["dir_1"]));
    mountShell();
    const folderBtn = await screen.findByRole("button", { name: "产品研发" });
    expect(screen.queryByRole("button", { name: "W52" })).toBeNull();
    expect(screen.queryByRole("button", { name: "话题表" })).toBeNull();

    fireEvent.click(folderBtn);
    const childBtn = await screen.findByRole("button", { name: "周报" });
    const childRow = childBtn.closest("[data-library-folder-row]");
    expect(childRow?.getAttribute("data-depth")).toBe("1");
    expect(childRow?.querySelectorAll(".library-folder-guide")).toHaveLength(1);
  });

  it("auto-collapses the subnav on wide screens when entering a document or table", async () => {
    mountShell("/workspace?nodeID=doc_1", true);
    await waitFor(() => {
      expect(screen.queryByRole("complementary", { name: shellText("ShellLibrary") })).toBeNull();
    });
  });

  it("navigates between views without flashing loading status", async () => {
    const { router } = mountShell();
    const docsBtn = await screen.findByRole("button", { name: new RegExp(shellText("LibraryDocuments")) });
    fireEvent.click(docsBtn);
    await waitFor(() => expect(router.state.location.searchStr).toContain("view=document"));
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("renames list items without etag by reading fresh etag once and still blocks stale etags", async () => {
    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const moveCalls: Array<{ ifMatch?: string; destination?: string }> = [];
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
      if (endpoint === "/api/v1/workspace/files") {
        const q = (options as { params?: { query?: { nodeID?: string; path?: string } } })?.params?.query;
        if (q?.nodeID === "doc_1") {
          return { data: { code: "ok", data: { id: "doc_1", path: "/notes/Draft", kind: "document", etag: "doc_1-7" } }, response: new Response(null) } as never;
        }
        if (q?.nodeID === "tbl_1") {
          return { data: { code: "ok", data: { id: "tbl_1", path: "/notes/Tasks", kind: "table", etag: "tbl_1-3" } }, response: new Response(null) } as never;
        }
        if (q?.nodeID === "dir_1") {
          return { data: { code: "ok", data: { id: "dir_1", path: "/notes", kind: "directory", etag: "dir_1-2" } }, response: new Response(null) } as never;
        }
        if (q?.path === "/notes") {
          return { data: { code: "ok", data: { id: "dir_1", path: "/notes", kind: "directory", etag: "dir_1-2" } }, response: new Response(null) } as never;
        }
        if (q?.path === "/") {
          return { data: { code: "ok", data: { id: "root_1", path: "/", kind: "directory", etag: "root-1" } }, response: new Response(null) } as never;
        }
      }
      return { data: { code: "ok", data: [] }, response: new Response(null) } as never;
    });
    vi.spyOn(client, "POST").mockImplementation(async (endpoint: string, options?: unknown) => {
      if (endpoint === "/api/v1/workspace/files/move") {
        const body = (options as { body?: { ifMatch?: string; destination?: string; ref?: { nodeID?: string; admissionPath?: string }; requestID?: string } })?.body;
        moveCalls.push({ ifMatch: body?.ifMatch, destination: body?.destination });
        return {
          data: {
            code: "ok",
            data: {
              requestID: body?.requestID ?? "req-1",
              status: "committed",
              items: [{ action: "move", status: "applied", nodeID: body?.ref?.nodeID, path: body?.ref?.admissionPath, etag: `${body?.ref?.nodeID}-next` }],
            },
          },
          response: new Response(null),
        } as never;
      }
      return { data: { code: "ok", data: { status: "committed", items: [] } }, response: new Response(null) } as never;
    });

    const Wrapper = ({ children }: { children: React.ReactNode }) => {
      const pending = useWorkspacePending();
      return (
        <QueryClientProvider client={query}>
          <WorkspacePending.Provider value={pending}>{children}</WorkspacePending.Provider>
        </QueryClientProvider>
      );
    };
    const { result } = renderHook(() => useLibraryRename(), { wrapper: Wrapper });

    const docRes = await result.current.rename({ id: "doc_1", path: "/notes/Draft", kind: "document" }, "Spec");
    expect(docRes.error).toBeUndefined();
    const tblRes = await result.current.rename({ id: "tbl_1", path: "/notes/Tasks", kind: "table" }, "Roadmap");
    expect(tblRes.error).toBeUndefined();
    const dirRes = await result.current.rename({ id: "dir_1", path: "/notes", kind: "directory" }, "Archive");
    expect(dirRes.error).toBeUndefined();

    expect(moveCalls).toEqual([
      { ifMatch: "doc_1-7", destination: "/notes/Spec" },
      { ifMatch: "tbl_1-3", destination: "/notes/Roadmap" },
      { ifMatch: "dir_1-2", destination: "/Archive" },
    ]);

    const staleRes = await result.current.rename({ id: "doc_1", path: "/notes/Draft", kind: "document", etag: "doc_1-stale" }, "Blocked");
    expect(staleRes.error).toBe(shellText("ChangedWhileConfirming"));
    expect(moveCalls).toHaveLength(3);
  });

  it("never shows a moved success toast when dialog Move fails with 409 key_conflict", async () => {
    const successSpy = vi.spyOn(toast, "success");
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
      if (endpoint === "/api/v1/workspace/nodes") {
        return {
          data: {
            code: "ok",
            data: [
              { nodeID: "dir_1", parentID: "root", path: "/产品研发", kind: "directory", name: "产品研发", updatedAt: "2026-12-30T10:00:00Z", itemCount: 0 },
            ],
          },
          response: new Response(null),
        } as never;
      }
      if (endpoint === "/api/v1/workspace/files") {
        const q = (options as { params?: { query?: { nodeID?: string; path?: string } } })?.params?.query;
        if (q?.nodeID === "doc_1") return { data: { code: "ok", data: { id: "doc_1", path: "/Spec", kind: "document", etag: "doc_1-1" } }, response: new Response(null) } as never;
        if (q?.nodeID === "dir_1") return { data: { code: "ok", data: { id: "dir_1", path: "/产品研发", kind: "directory", etag: "dir_1-1" } }, response: new Response(null) } as never;
        if (q?.path === "/") return { data: { code: "ok", data: { id: "root", path: "/", kind: "directory", etag: "root-1" } }, response: new Response(null) } as never;
      }
      return { data: { code: "ok", data: [] }, response: new Response(null) } as never;
    });
    vi.spyOn(client, "POST").mockImplementation(async (endpoint: string) => {
      if (endpoint === "/api/v1/workspace/files/move") {
        return {
          error: {
            code: "conflict",
            message: "already exists",
            data: {
              requestID: "req-conflict",
              status: "failed",
              error: { code: "key_conflict", message: "already exists" },
            },
          },
          response: new Response(null, { status: 409 }),
        } as never;
      }
      return { data: { code: "ok", data: { status: "committed", items: [] } }, response: new Response(null) } as never;
    });

    function MoveTrigger() {
      const requestAction = useContext(RequestLibraryAction);
      return (
        <button
          type="button"
          onClick={() => requestAction({ op: "move", node: { id: "doc_1", path: "/Spec", kind: "document" } })}
        >
          Trigger Move
        </button>
      );
    }

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    query.setQueryData(["me"], { kind: "admin", admin: true });
    const root = createRootRoute();
    const layout = createRoute({ getParentRoute: () => root, id: "library", component: LibraryShell });
    const workspace = createRoute({ getParentRoute: () => layout, path: "/workspace", component: MoveTrigger });
    const router = createRouter({
      routeTree: root.addChildren([layout.addChildren([workspace])]),
      history: createMemoryHistory({ initialEntries: ["/workspace"] }),
    });
    render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByRole("button", { name: "Trigger Move" }));
    const option = await screen.findByRole("option", { name: /产品研发/ });
    fireEvent.click(option);
    fireEvent.click(screen.getByRole("button", { name: shellText("Move") }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain(shellText("NameTaken")));
    expect(successSpy).not.toHaveBeenCalled();
  });

  it("shows receipt recovery outside the action dialog when creating a document loses its response and unlocks once committed", async () => {
    let savedReqID = "";
    vi.spyOn(client, "POST").mockImplementation(async (endpoint: string, options?: unknown) => {
      if (endpoint === "/api/v1/workspace/files/apply-patch") {
        const body = String((options as { body?: string })?.body ?? "");
        savedReqID = body.match(/Request ID: ([^\n]+)/)?.[1] ?? "";
        throw new TypeError("network lost");
      }
      return { data: { code: "ok", data: { status: "committed", items: [] } }, response: new Response(null) } as never;
    });
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
      if (endpoint === "/api/v1/workspace/writes/{requestID}") {
        return {
          data: JSON.stringify({
            code: "ok",
            data: {
              requestID: savedReqID,
              status: "committed",
              items: [{ action: "add", status: "applied", nodeID: "doc_new", path: "/无标题", etag: "doc_new-1" }],
            },
          }),
          response: new Response(null, { status: 200 }),
        } as never;
      }
      if (endpoint === "/api/v1/workspace/files") {
        const q = (options as { params?: { query?: { nodeID?: string } } })?.params?.query;
        if (q?.nodeID === "doc_new") {
          return { data: { code: "ok", data: { id: "doc_new", path: "/无标题", kind: "document", etag: "doc_new-1" } }, response: new Response(null) } as never;
        }
      }
      return { data: { code: "ok", data: [] }, response: new Response(null) } as never;
    });

    function CreateTrigger() {
      const createChild = useContext(CreateLibraryChild);
      return (
        <button type="button" onClick={() => createChild({ parent: { path: "/", kind: "directory" }, kind: "Document" })}>
          Trigger Create
        </button>
      );
    }

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    query.setQueryData(["me"], { kind: "admin", admin: true });
    const root = createRootRoute();
    const layout = createRoute({ getParentRoute: () => root, id: "library", component: LibraryShell });
    const workspace = createRoute({ getParentRoute: () => layout, path: "/workspace", component: CreateTrigger });
    const router = createRouter({
      routeTree: root.addChildren([layout.addChildren([workspace])]),
      history: createMemoryHistory({ initialEntries: ["/workspace"] }),
    });
    render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByRole("button", { name: "Trigger Create" }));
    const checkBtn = await screen.findByRole("button", { name: shellText("CheckReceipt") });
    fireEvent.click(checkBtn);
    await waitFor(() => expect(router.state.location.searchStr).toContain("nodeID=doc_new"));
    await waitFor(() => expect(screen.queryByRole("button", { name: shellText("CheckReceipt") })).toBeNull());
  });

  it("reads exact sidebar counts from /workspace/summary without legacy nodes queries, resolves missing pinned folders, and searches folders on server in Move dialog", async () => {
    localStorage.setItem(PINNED_FOLDERS_STORAGE_KEY, JSON.stringify(["dir_missing_pin"]));
    const nodeQueries: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
      const q = (options as { params?: { query?: Record<string, unknown> } })?.params?.query ?? {};
      if (endpoint === "/api/v1/workspace/summary") {
        return {
          data: {
            code: "ok",
            data: { counts: { all: 250, document: 240, table: 10 }, tags: [] },
          },
          response: new Response(null),
        } as never;
      }
      if (endpoint === "/api/v1/workspace/nodes") {
        nodeQueries.push(q);
        if (q.kind === "directory" && q.nameContains === "Archive") {
          return {
            data: {
              code: "ok",
              data: [{ nodeID: "dir_archive", parentID: "root", path: "/Archive", kind: "directory", name: "Archive", updatedAt: "2026-12-30T10:00:00Z" }],
            },
            response: new Response(null),
          } as never;
        }
        return { data: { code: "ok", data: [] }, response: new Response(null) } as never;
      }
      if (endpoint === "/api/v1/workspace/files") {
        if (q.nodeID === "dir_missing_pin") {
          return { data: { code: "ok", data: { id: "dir_missing_pin", parentID: "root", path: "/PinnedDeep", kind: "directory", etag: "p-1" } }, response: new Response(null) } as never;
        }
        if (q.nodeID === "doc_1") {
          return { data: { code: "ok", data: { id: "doc_1", path: "/Doc 1", kind: "document", etag: "d-1" } }, response: new Response(null) } as never;
        }
      }
      return { data: { code: "ok", data: [] }, response: new Response(null) } as never;
    });

    function MoveSearchStub() {
      const requestAction = useContext(RequestLibraryAction);
      return (
        <button type="button" onClick={() => requestAction({ op: "move", node: { id: "doc_1", path: "/Doc 1", kind: "document" } })}>
          Open Move
        </button>
      );
    }

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    query.setQueryData(["me"], { kind: "admin", admin: true });
    const root = createRootRoute();
    const layout = createRoute({ getParentRoute: () => root, id: "library", component: LibraryShell });
    const workspace = createRoute({ getParentRoute: () => layout, path: "/workspace", component: MoveSearchStub });
    const router = createRouter({
      routeTree: root.addChildren([layout.addChildren([workspace])]),
      history: createMemoryHistory({ initialEntries: ["/workspace"] }),
    });
    render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByRole("button", { name: new RegExp(shellText("LibraryDocuments")) }).textContent).toContain("240");
    });
    expect(screen.getByRole("button", { name: new RegExp(shellText("LibraryAllItems")) }).textContent).toContain("250");
    expect(nodeQueries.some(q => q.kind === "document" || q.kind === "table")).toBe(false);
    expect(await screen.findByRole("button", { name: "PinnedDeep" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Open Move" }));
    const searchInput = await screen.findByRole("searchbox", { name: shellText("LibraryFindFolderPlaceholder") });
    fireEvent.change(searchInput, { target: { value: "Archive" } });
    expect(await screen.findByRole("option", { name: /Archive/ })).toBeTruthy();
    expect(nodeQueries.some(q => q.kind === "directory" && q.nameContains === "Archive")).toBe(true);
  });

  it("passes newTableID history state when creating a table so TableCoreGrid enters first-cell edit once", async () => {
    vi.spyOn(client, "POST").mockImplementation(async (endpoint: string) => {
      if (endpoint === "/api/v1/workspace/tables") {
        return {
          data: {
            code: "ok",
            data: {
              requestID: "req-tbl",
              status: "committed",
              items: [{ action: "createTable", status: "applied", nodeID: "tbl_new", defaultViewID: "v1", defaultViewETag: "ve1" }],
            },
          },
          response: new Response(null),
        } as never;
      }
      return { data: { code: "ok", data: { status: "committed", items: [] } }, response: new Response(null) } as never;
    });
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
      const q = (options as { params?: { query?: Record<string, unknown> } })?.params?.query ?? {};
      if (endpoint === "/api/v1/workspace/files" && q.nodeID === "tbl_new") {
        return { data: { code: "ok", data: { id: "tbl_new", path: "/无标题", kind: "table", etag: "tbl_new-1" } }, response: new Response(null) } as never;
      }
      return { data: { code: "ok", data: [] }, response: new Response(null) } as never;
    });

    function CreateTableTrigger() {
      const createChild = useContext(CreateLibraryChild);
      return (
        <button type="button" onClick={() => createChild({ parent: { path: "/", kind: "directory" }, kind: "Table" })}>
          Create Table
        </button>
      );
    }

    const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    query.setQueryData(["me"], { kind: "admin", admin: true });
    const root = createRootRoute();
    const layout = createRoute({ getParentRoute: () => root, id: "library", component: LibraryShell });
    const workspace = createRoute({ getParentRoute: () => layout, path: "/workspace", component: CreateTableTrigger });
    const router = createRouter({
      routeTree: root.addChildren([layout.addChildren([workspace])]),
      history: createMemoryHistory({ initialEntries: ["/workspace"] }),
    });
    render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByRole("button", { name: "Create Table" }));
    await waitFor(() => expect(router.state.location.searchStr).toContain("nodeID=tbl_new"));
    expect(router.state.location.state.newTableID).toBe("tbl_new");
  });
});
