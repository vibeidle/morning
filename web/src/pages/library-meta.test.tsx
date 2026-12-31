// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LibraryShell } from "@/components/workspace/library-shell";
import { DocumentEditor } from "@/components/workspace/document";
import WorkspacePage from "@/pages/workspace";
import { client } from "@/lib/api";
import { parseWorkspaceTagSearch } from "@/lib/workspace-listing";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";
import { filesText } from "@/locales/files";

function ok(data: unknown) {
  return {
    data: { code: "ok", data },
    response: new Response(JSON.stringify({ code: "ok", data }), {
      status: 200,
      headers: { "content-type": "application/json" },
    }),
  } as never;
}

function stubBrowserAPIs() {
  vi.stubGlobal("matchMedia", (media: string) => ({
    media,
    matches: media.includes("min-width: 960px"),
    addEventListener() {},
    removeEventListener() {},
  }));
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
}

function makeQueryClient() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  qc.setQueryData(["me"], { kind: "apikey", apiKeyID: "admin", admin: true });
  return qc;
}

describe("Wave 2 library metadata, tags, summary rail, and document property strip", () => {
  beforeEach(() => {
    chooseLocale("en");
    stubBrowserAPIs();
  });

  afterEach(() => {
    cleanup();
    chooseLocale("");
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    localStorage.clear();
  });

  it("renders summary counts, multi-select tag rail, list tag/summary columns, and patches node metadata without touching content", async () => {
    const metaPatches: Array<Record<string, unknown>> = [];
    const nodeQueries: Array<Record<string, unknown>> = [];

    let nodes = [
      {
        nodeID: "wsn_doc1",
        parentID: "wsn_root",
        path: "/Specs/Q4 Plan",
        kind: "document",
        name: "Q4 Plan",
        description: "Quarterly roadmap and milestones",
        tags: ["Q4"],
        updatedAt: "2026-12-31T08:00:00Z",
        sizeBytes: 256,
      },
      {
        nodeID: "wsn_tbl1",
        parentID: "wsn_root",
        path: "/Ops/Orders",
        kind: "table",
        name: "Orders",
        description: "Customer order ledger",
        tags: ["Ops"],
        updatedAt: "2026-12-30T08:00:00Z",
        itemCount: 12,
      },
    ];

    vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
      const query = ((options as { params?: { query?: Record<string, unknown> } } | undefined)?.params?.query ?? {}) as Record<string, unknown>;
      if (endpoint === "/api/v1/me") {
        return ok({ kind: "apikey", apiKeyID: "admin", admin: true });
      }
      if (endpoint === "/api/v1/plugins") {
        return ok({ items: [] });
      }
      if (endpoint === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_slack", name: "Slack Team", platform: "slack" }], pagination: {} });
      }
      if (endpoint === "/api/v1/workspace/summary") {
        return ok({
          counts: { all: 42, document: 30, table: 12 },
          tags: [
            { name: "Q4", count: 5 },
            { name: "Ops", count: 3 },
          ],
        });
      }
      if (endpoint === "/api/v1/workspace/files") {
        return ok({ id: "wsn_root", path: "/", kind: "directory", etag: "wsn_root-1" });
      }
      if (endpoint === "/api/v1/workspace/files/list") {
        return ok({ items: [], pagination: { has_more_after: false } });
      }
      if (endpoint === "/api/v1/workspace/nodes") {
        nodeQueries.push(query);
        const kind = query.kind as string | undefined;
        const rawTag = query.tag;
        const tags = Array.isArray(rawTag) ? (rawTag as string[]) : typeof rawTag === "string" ? [rawTag] : [];
        if (kind === "directory") return ok([]);
        const filtered = nodes.filter((item) => {
          if (kind && item.kind !== kind) return false;
          if (tags.length > 0 && !tags.every((t) => item.tags.includes(t))) return false;
          return true;
        });
        return ok(filtered);
      }
      return ok({});
    });

    vi.spyOn(client, "PATCH").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/files/meta") {
        const body = (options as { body: { nodeID?: string; description?: string; tags?: string[] } }).body;
        metaPatches.push(body);
        nodes = nodes.map((item) =>
          item.nodeID === body.nodeID
            ? {
                ...item,
                ...(body.description !== undefined ? { description: body.description } : {}),
                ...(body.tags !== undefined ? { tags: body.tags } : {}),
              }
            : item,
        );
        const updated = nodes.find((item) => item.nodeID === body.nodeID);
        return ok({
          id: updated?.nodeID,
          path: updated?.path,
          kind: updated?.kind,
          description: updated?.description,
          tags: updated?.tags,
        });
      }
      return ok({});
    });

    const rootRoute = createRootRoute({ component: Outlet });
    const libraryLayout = createRoute({
      getParentRoute: () => rootRoute,
      id: "library",
      component: LibraryShell,
    });
    const workspaceRoute = createRoute({
      getParentRoute: () => libraryLayout,
      path: "/workspace",
      component: WorkspacePage,
    });
    const uploadsRoute = createRoute({
      getParentRoute: () => libraryLayout,
      path: "/uploads",
      component: () => <div data-testid="uploads-placeholder">Uploads</div>,
    });
    const router = createRouter({
      routeTree: rootRoute.addChildren([libraryLayout.addChildren([workspaceRoute, uploadsRoute])]),
      history: createMemoryHistory({ initialEntries: ["/workspace"] }),
    });

    const qc = makeQueryClient();
    render(
      <QueryClientProvider client={qc}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const rail = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
    await waitFor(() => expect(within(rail).getByText("42")).toBeTruthy());
    const tagsSection = rail.querySelector("[data-library-tags-section]") as HTMLElement;
    expect(tagsSection).toBeTruthy();
    expect(within(tagsSection).getByText("Q4")).toBeTruthy();

    await screen.findByText("Q4 Plan");
    expect(screen.getByText(/Specs · Quarterly roadmap and milestones/)).toBeTruthy();

    fireEvent.click(within(tagsSection).getByRole("button", { name: /Q4/ }));
    await waitFor(() =>
      expect(nodeQueries.some((q) => Array.isArray(q.tag) && q.tag.includes("Q4"))).toBe(true),
    );
    expect(document.querySelector("[data-library-active-tags]")).toBeTruthy();

    const editTagsBtn = await screen.findByRole("button", { name: `${shellText("LibraryEditTags")} Q4 Plan` });
    fireEvent.click(editTagsBtn);
    const tagInput = await screen.findByLabelText(shellText("LibraryAddTagPlaceholder"));
    fireEvent.change(tagInput, { target: { value: "Roadmap" } });
    fireEvent.keyDown(tagInput, { key: "Enter" });
    await waitFor(() =>
      expect(metaPatches.some((p) => p.nodeID === "wsn_doc1" && Array.isArray(p.tags) && p.tags.includes("Roadmap"))).toBe(true),
    );

    await act(async () => {
      await router.navigate({ href: "/uploads" });
    });
    const sourcesNav = await waitFor(() => {
      const el = document.querySelector("[data-files-source-nav]") as HTMLElement | null;
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(sourcesNav).getByText(filesText.sourceLocal)).toBeTruthy();
    expect(within(sourcesNav).getByText("Slack Team")).toBeTruthy();
    expect(within(sourcesNav).getByText(filesText.sourceUnknown)).toBeTruthy();
  });

  it("edits document tags and summary in DocumentEditor property strip via /files/meta without sending content PATCH", async () => {
    const patchCalls: Array<{ path: string; body: unknown }> = [];
    const postSpy = vi.spyOn(client, "POST").mockImplementation(async () => ok({}));
    const putSpy = vi.spyOn(client, "PUT").mockImplementation(async () => ok({}));
    vi.spyOn(client, "GET").mockImplementation(async (endpoint) => {
      if (endpoint === "/api/v1/workspace/summary") {
        return ok({ counts: { all: 1, document: 1, table: 0 }, tags: [{ name: "RFC", count: 1 }] });
      }
      return ok({});
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (endpoint, options) => {
      const body = (options as { body?: unknown } | undefined)?.body;
      patchCalls.push({ path: String(endpoint), body });
      if (endpoint === "/api/v1/workspace/files/meta") {
        return ok({
          id: "wsn_doc_meta",
          path: "/Specs/RFC",
          kind: "document",
          description: (body as { description?: string } | undefined)?.description ?? "",
          tags: (body as { tags?: string[] } | undefined)?.tags ?? ["RFC"],
        });
      }
      return ok({});
    });

    const qc = makeQueryClient();
    render(
      <QueryClientProvider client={qc}>
        <DocumentEditor
          initial={{
            id: "wsn_doc_meta",
            path: "/Specs/RFC",
            kind: "document",
            etag: "etag_content_v1",
            content: "# Hello\n\nBody text",
            description: "Original summary",
            tags: ["RFC"],
            updatedAt: "2026-12-31T08:00:00Z",
          }}
          readOnly={false}
          renderHeader={() => null}
          navigate={() => {}}
        />
      </QueryClientProvider>,
    );

    const strip = document.querySelector("[data-doc-meta-strip]") as HTMLElement;
    expect(strip).toBeTruthy();
    const summaryInput = within(strip).getByLabelText(shellText("LibrarySummaryLabel")) as HTMLInputElement;
    expect(summaryInput.value).toBe("Original summary");

    fireEvent.change(summaryInput, { target: { value: "Updated concise summary" } });
    fireEvent.blur(summaryInput);

    await waitFor(() =>
      expect(
        patchCalls.some(
          (c) =>
            c.path === "/api/v1/workspace/files/meta" &&
            (c.body as { description?: string }).description === "Updated concise summary",
        ),
      ).toBe(true),
    );
    expect(patchCalls.some((c) => c.path === "/api/v1/workspace/files")).toBe(false);
    expect(postSpy).not.toHaveBeenCalled();
    expect(putSpy).not.toHaveBeenCalled();
  });

  it("M1: multi-selects tags through TanStack Router without collapsing to a JSON string, preserves across reload, and removes one cleanly", async () => {
    expect(parseWorkspaceTagSearch("?tag=One&tag=two")).toEqual(["One", "two"]);
    expect(parseWorkspaceTagSearch("?tag=%5B%22One%22%2C%22two%22%5D")).toEqual(["One", "two"]);

    const nodeQueries: Array<{ tag?: unknown; kind?: unknown }> = [];
    const nodes = [
      { nodeID: "doc_alpha", parentID: "wsn_root", path: "/Alpha", kind: "document", name: "Alpha", description: "", tags: ["One", "two"], updatedAt: "2026-12-31T08:00:00Z" },
      { nodeID: "doc_main", parentID: "wsn_root", path: "/Main", kind: "document", name: "Main", description: "", tags: ["One", "two"], updatedAt: "2026-12-31T07:00:00Z" },
      { nodeID: "doc_beta", parentID: "wsn_root", path: "/Beta", kind: "document", name: "Beta", description: "", tags: ["One"], updatedAt: "2026-12-31T06:00:00Z" },
    ];

    vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
      const query = ((options as { params?: { query?: Record<string, unknown> } } | undefined)?.params?.query ?? {}) as Record<string, unknown>;
      if (endpoint === "/api/v1/me") return ok({ kind: "apikey", apiKeyID: "admin", admin: true });
      if (endpoint === "/api/v1/plugins") return ok({ items: [] });
      if (endpoint === "/api/v1/channels") return ok({ items: [], pagination: {} });
      if (endpoint === "/api/v1/workspace/summary") {
        return ok({
          counts: { all: 3, document: 3, table: 0 },
          tags: [
            { name: "One", count: 3 },
            { name: "two", count: 2 },
          ],
        });
      }
      if (endpoint === "/api/v1/workspace/files") {
        return ok({ id: "wsn_root", path: "/", kind: "directory", etag: "wsn_root-1", description: "", tags: [] });
      }
      if (endpoint === "/api/v1/workspace/files/list") {
        return ok({ items: [], pagination: { has_more_after: false } });
      }
      if (endpoint === "/api/v1/workspace/nodes") {
        if (query.kind === "directory") return ok([]);
        nodeQueries.push({ tag: query.tag, kind: query.kind });
        const rawTag = query.tag;
        const tags = Array.isArray(rawTag) ? (rawTag as string[]) : typeof rawTag === "string" ? [rawTag] : [];
        const filtered = nodes.filter((item) => tags.every((t) => item.tags.includes(t)));
        return ok(filtered);
      }
      return ok({});
    });

    const mountAt = (initialEntry: string) => {
      const rootRoute = createRootRoute({ component: Outlet });
      const libraryLayout = createRoute({ getParentRoute: () => rootRoute, id: "library", component: LibraryShell });
      const workspaceRoute = createRoute({ getParentRoute: () => libraryLayout, path: "/workspace", component: WorkspacePage });
      const router = createRouter({
        routeTree: rootRoute.addChildren([libraryLayout.addChildren([workspaceRoute])]),
        history: createMemoryHistory({ initialEntries: [initialEntry] }),
      });
      const qc = makeQueryClient();
      const view = render(
        <QueryClientProvider client={qc}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );
      return { router, ...view };
    };

    const first = mountAt("/workspace");
    const rail = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
    await screen.findByText("Alpha");
    await screen.findByText("Beta");

    const tagsSection = rail.querySelector("[data-library-tags-section]") as HTMLElement;
    fireEvent.click(within(tagsSection).getByRole("button", { name: /One/ }));
    await waitFor(() => expect(nodeQueries.some((q) => Array.isArray(q.tag) && q.tag.length === 1 && q.tag[0] === "One")).toBe(true));

    fireEvent.click(within(tagsSection).getByRole("button", { name: /two/ }));
    await waitFor(() =>
      expect(nodeQueries.some((q) => Array.isArray(q.tag) && q.tag.length === 2 && q.tag[0] === "One" && q.tag[1] === "two")).toBe(true),
    );

    const activeBar = document.querySelector("[data-library-active-tags]") as HTMLElement;
    expect(within(activeBar).getByText("One")).toBeTruthy();
    expect(within(activeBar).getByText("two")).toBeTruthy();
    expect(activeBar.textContent).not.toContain('["One","two"]');
    expect(within(tagsSection).getByRole("button", { name: /One/ }).getAttribute("aria-pressed")).toBe("true");
    expect(within(tagsSection).getByRole("button", { name: /two/ }).getAttribute("aria-pressed")).toBe("true");
    await waitFor(() => {
      expect(screen.queryByText("Alpha")).toBeTruthy();
      expect(screen.queryByText("Main")).toBeTruthy();
      expect(screen.queryByText("Beta")).toBeNull();
    });

    const reloadedHref = first.router.state.location.href;
    first.unmount();

    const reloaded = mountAt(reloadedHref);
    const reloadedRail = await screen.findByRole("complementary", { name: shellText("ShellLibrary") });
    await waitFor(() => {
      const reloadedTagsSection = reloadedRail.querySelector("[data-library-tags-section]") as HTMLElement | null;
      expect(reloadedTagsSection).not.toBeNull();
      expect(within(reloadedTagsSection!).getByRole("button", { name: /One/ }).getAttribute("aria-pressed")).toBe("true");
      expect(within(reloadedTagsSection!).getByRole("button", { name: /two/ }).getAttribute("aria-pressed")).toBe("true");
      expect(screen.queryByText("Alpha")).toBeTruthy();
      expect(screen.queryByText("Main")).toBeTruthy();
      expect(screen.queryByText("Beta")).toBeNull();
    });

    const reloadedBar = document.querySelector("[data-library-active-tags]") as HTMLElement;
    fireEvent.click(within(reloadedBar).getByRole("button", { name: `${shellText("Remove")} two` }));
    await waitFor(() => {
      expect(screen.queryByText("Alpha")).toBeTruthy();
      expect(screen.queryByText("Main")).toBeTruthy();
      expect(screen.queryByText("Beta")).toBeTruthy();
    });
    reloaded.unmount();
  });

  it("M2: serializes consecutive document tag removals so a delayed first PATCH never restores deleted tags", async () => {
    let releaseFirst!: () => void;
    const firstGate = new Promise<void>((resolve) => {
      releaseFirst = resolve;
    });
    const sentPatches: Array<string[]> = [];
    let serverTags = ["two", "One", "Roadmap"];

    vi.spyOn(client, "GET").mockImplementation(async (endpoint) => {
      if (endpoint === "/api/v1/workspace/summary") {
        return ok({ counts: { all: 1, document: 1, table: 0 }, tags: [] });
      }
      return ok({});
    });
    vi.spyOn(client, "PATCH").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/files/meta") {
        const body = (options as { body: { tags?: string[] } }).body;
        const submitted = [...(body.tags ?? [])];
        sentPatches.push(submitted);
        if (sentPatches.length === 1) {
          await firstGate;
        }
        serverTags = submitted;
        return ok({
          id: "wsn_doc_serial",
          path: "/Specs/Serial",
          kind: "document",
          description: "",
          tags: [...serverTags],
        });
      }
      return ok({});
    });

    const qc = makeQueryClient();
    render(
      <QueryClientProvider client={qc}>
        <DocumentEditor
          initial={{
            id: "wsn_doc_serial",
            path: "/Specs/Serial",
            kind: "document",
            etag: "etag_v1",
            content: "# Serial\n",
            description: "",
            tags: ["two", "One", "Roadmap"],
            updatedAt: "2026-12-31T08:00:00Z",
          }}
          readOnly={false}
          renderHeader={() => null}
          navigate={() => {}}
        />
      </QueryClientProvider>,
    );

    const strip = document.querySelector("[data-doc-meta-strip]") as HTMLElement;
    fireEvent.click(within(strip).getByRole("button", { name: `${shellText("Remove")} two` }));
    await waitFor(() => expect(sentPatches).toHaveLength(1));
    expect(sentPatches[0]).toEqual(["One", "Roadmap"]);

    fireEvent.click(within(strip).getByRole("button", { name: `${shellText("Remove")} One` }));
    expect(sentPatches).toHaveLength(1);
    expect(within(strip).queryByText("two")).toBeNull();
    expect(within(strip).queryByText("One")).toBeNull();
    expect(within(strip).getByText("Roadmap")).toBeTruthy();

    releaseFirst();
    await waitFor(() => expect(sentPatches).toHaveLength(2));
    expect(sentPatches[1]).toEqual(["Roadmap"]);
    expect(serverTags).toEqual(["Roadmap"]);
    expect(within(strip).queryByText("two")).toBeNull();
    expect(within(strip).queryByText("One")).toBeNull();
    expect(within(strip).getByText("Roadmap")).toBeTruthy();
  });
});
