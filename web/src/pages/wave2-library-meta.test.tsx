// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LibraryShell } from "@/components/workspace/library-shell";
import { DocumentEditor } from "@/components/workspace/document";
import WorkspacePage from "@/pages/workspace";
import { client } from "@/lib/api";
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
});
