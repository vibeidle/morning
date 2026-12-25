// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DEFAULT_SUBNAV_WIDTH, LibraryShell, MAX_SUBNAV_WIDTH, MIN_SUBNAV_WIDTH } from "@/components/workspace/library-shell";
import { client } from "@/lib/api";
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

function mountShell() {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "admin", admin: true });
  const root = createRootRoute();
  const layout = createRoute({ getParentRoute: () => root, id: "library", component: LibraryShell });
  const workspace = createRoute({ getParentRoute: () => layout, path: "/workspace", component: () => <div>Workspace Content</div> });
  const uploads = createRoute({ getParentRoute: () => layout, path: "/uploads", component: () => <div>Uploads Content</div> });
  const router = createRouter({
    routeTree: root.addChildren([layout.addChildren([workspace, uploads])]),
    history: createMemoryHistory({ initialEntries: ["/workspace"] }),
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

describe("LibraryShell resizable subnav", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
    localStorage.clear();
    vi.spyOn(client, "GET").mockResolvedValue({ data: { code: "ok", data: [] }, response: new Response(null) } as never);
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("defaults to 260px, supports clamped drag resizing with localStorage persistence, and resets on double click", async () => {
    mountShell();
    const aside = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
    expect(aside.style.width).toBe(`${DEFAULT_SUBNAV_WIDTH}px`);

    const handle = screen.getByRole("separator", { name: shellText("ShellLibrary") });
    fireEvent.mouseDown(handle, { clientX: 260 });
    fireEvent.mouseMove(window, { clientX: 360 });
    expect(aside.style.width).toBe("360px");
    fireEvent.mouseMove(window, { clientX: 900 });
    expect(aside.style.width).toBe(`${MAX_SUBNAV_WIDTH}px`);
    fireEvent.mouseMove(window, { clientX: 50 });
    expect(aside.style.width).toBe(`${MIN_SUBNAV_WIDTH}px`);
    fireEvent.mouseMove(window, { clientX: 320 });
    fireEvent.mouseUp(window);
    expect(aside.style.width).toBe("320px");
    expect(localStorage.getItem("morning-library-sidebar-width")).toBe("320");

    fireEvent.doubleClick(handle);
    expect(aside.style.width).toBe(`${DEFAULT_SUBNAV_WIDTH}px`);
    expect(localStorage.getItem("morning-library-sidebar-width")).toBe(String(DEFAULT_SUBNAV_WIDTH));
  });

  it("restores stored subnav width from localStorage on mount", async () => {
    localStorage.setItem("morning-library-sidebar-width", "380");
    mountShell();
    const aside = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
    expect(aside.style.width).toBe("380px");
  });

  it("cleans up global body styles and window listeners on unmount and window blur during resize (M13)", async () => {
    const view = mountShell();
    const aside = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
    const handle = screen.getByRole("separator", { name: shellText("ShellLibrary") });

    fireEvent.mouseDown(handle, { clientX: 260 });
    expect(document.body.style.userSelect).toBe("none");
    expect(document.body.style.cursor).toBe("col-resize");
    fireEvent.mouseMove(window, { clientX: 310 });
    expect(aside.style.width).toBe("310px");
    fireEvent.blur(window);
    expect(document.body.style.userSelect).toBe("");
    expect(document.body.style.cursor).toBe("");
    fireEvent.mouseMove(window, { clientX: 440 });
    expect(aside.style.width).toBe("310px");

    localStorage.removeItem("morning-library-sidebar-width");
    fireEvent.mouseDown(handle, { clientX: 310 });
    expect(document.body.style.userSelect).toBe("none");
    view.unmount();
    expect(document.body.style.userSelect).toBe("");
    expect(document.body.style.cursor).toBe("");
    fireEvent.mouseMove(window, { clientX: 460 });
    fireEvent.mouseUp(window);
    expect(localStorage.getItem("morning-library-sidebar-width")).toBeNull();
  });

  it("keeps main content area constrained when subnav is narrowed to 200px with horizontally scrollable tree (M14)", async () => {
    localStorage.setItem("morning-library-sidebar-width", "200");
    mountShell();
    const aside = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
    expect(aside.style.width).toBe("200px");
    expect(aside.className).toContain("shrink-0");
    const scroller = aside.querySelector("[data-library-tree-scroll]");
    expect(scroller?.className).toContain("overflow-x-auto");
    const mainPane = screen.getByText("Workspace Content").parentElement!;
    expect(mainPane.className).toContain("min-w-0");
    expect(mainPane.className).toContain("flex-1");
  });

  it("does not re-request files/list or flash Loading when switching files inside /workspace, but refreshes when re-entering /workspace", async () => {
    const folder = { id: "folder_1", path: "/Notes", kind: "directory" };
    const docA = { id: "doc_a", path: "/Notes/Alpha", kind: "document" };
    const docB = { id: "doc_b", path: "/Notes/Beta", kind: "document" };
    const listCalls: string[] = [];
    vi.spyOn(client, "GET").mockImplementation(async (endpoint: string, options?: unknown) => {
      const query = (options as { params?: { query?: { path?: string; nodeID?: string } } })?.params?.query;
      if (endpoint === "/api/v1/workspace/files/list") {
        const p = query?.path ?? "";
        listCalls.push(p);
        if (p === "/") return { data: { code: "ok", data: [folder] }, response: new Response(null) } as never;
        if (p === "/Notes") return { data: { code: "ok", data: [docA, docB] }, response: new Response(null) } as never;
        return { data: { code: "ok", data: [] }, response: new Response(null) } as never;
      }
      if (query?.nodeID === "doc_a") return { data: { code: "ok", data: docA }, response: new Response(null) } as never;
      if (query?.nodeID === "doc_b") return { data: { code: "ok", data: docB }, response: new Response(null) } as never;
      return { data: { code: "ok", data: folder }, response: new Response(null) } as never;
    });

    const { router } = mountShell();
    fireEvent.click(await screen.findByRole("button", { name: `${shellText("Expand")} Notes` }));
    const alphaBtn = await screen.findByRole("button", { name: "Alpha" });
    const betaBtn = screen.getByRole("button", { name: "Beta" });

    const countAfterExpand = listCalls.length;
    fireEvent.click(alphaBtn);
    await waitFor(() => expect(router.state.location.searchStr).toContain("nodeID=doc_a"));
    fireEvent.click(betaBtn);
    await waitFor(() => expect(router.state.location.searchStr).toContain("nodeID=doc_b"));

    expect(listCalls).toHaveLength(countAfterExpand);
    expect(screen.queryByRole("status")).toBeNull();

    await router.navigate({ to: "/uploads" });
    await screen.findByText("Uploads Content");
    await router.navigate({ to: "/workspace" });
    await waitFor(() => expect(listCalls.length).toBeGreaterThan(countAfterExpand));
  });
});
