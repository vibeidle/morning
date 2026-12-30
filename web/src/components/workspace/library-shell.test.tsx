// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useContext, useEffect } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LIBRARY_SUBNAV_WIDTH, LibraryLeafModeContext, LibraryShell } from "@/components/workspace/library-shell";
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
});
