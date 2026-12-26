// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { toast, Toaster } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DeleteMCPServerDialog } from "@/components/mcp/delete-dialog";
import { MagpieDialog } from "@/components/mcp/magpie-dialog";
import { MCPServerDetailPanel } from "@/components/mcp/server-detail";
import { MCPServerForm } from "@/components/mcp/server-form";
import { MCPServerResourcesPanel } from "@/components/mcp/server-resources-panel";
import { MCPServersPanel } from "@/components/mcp/servers-panel";
import { MCPServerToolsPanel } from "@/components/mcp/server-tools-panel";
import { ToolsPanel } from "@/components/settings/tools-panel";
import {
  client,
  type DiscoverMagpieResp,
  type MCPServer,
  type MCPServerDetail,
  type ProbeMCPServerResp,
  type ReadMCPResourceResp,
} from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import MCPImportPage from "@/pages/mcp-import";
import { MCPServerEditPage, MCPServerNewPage } from "@/pages/mcp-server-form";

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("reduce"),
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

function okResp<T>(data: T, status = 200) {
  return {
    data: { code: "ok", data },
    error: undefined,
    response: new Response(JSON.stringify({ code: "ok", data }), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  };
}

function errResp(status: number, code: string, message: string, data?: unknown) {
  const body = { code, message, ...(data !== undefined ? { data } : {}) };
  return {
    data: undefined,
    error: body,
    response: new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  };
}

function makeServer(overrides: Partial<MCPServer> = {}): MCPServer {
  return {
    id: "mcp_kb",
    slug: "kb",
    name: "Knowledge Base",
    description: "Company knowledge base",
    url: "https://kb.example.com/mcp",
    mode: "on_demand",
    headers: { Authorization: "Bearer ****1234" },
    timeoutSeconds: 60,
    configVersion: 1,
    toolCount: 2,
    onDemandToolCount: 2,
    toolOverrideCount: 0,
    resourceCount: 3,
    resourceTemplateCount: 1,
    resourcesSupported: true,
    referenceCount: 3,
    lastSyncedAt: "2026-12-26T00:00:00Z",
    createdAt: "2026-12-26T00:00:00Z",
    updatedAt: "2026-12-26T00:00:00Z",
    ...overrides,
  };
}

function makeDetail(overrides: Partial<MCPServerDetail> = {}): MCPServerDetail {
  return {
    ...makeServer(),
    protocolVersion: "2025-11-25",
    serverName: "kb-mcp",
    serverVersion: "1.2.0",
    instructions: "Use kb_search for docs.",
    toolModes: {},
    tools: [
      {
        name: "kb_search",
        description: "Search internal docs",
        effectiveMode: "on_demand",
        readOnlyHint: true,
        inputSchema: { type: "object", properties: { q: { type: "string" } } },
      },
      {
        name: "doc_write",
        description: "Create or update docs",
        effectiveMode: "on_demand",
      },
    ],
    resources: [
      {
        uri: "kb://docs/readme.md",
        name: "README",
        mimeType: "text/markdown",
        description: "Overview markdown",
      },
      {
        uri: "kb://docs/report.html",
        name: "Report HTML",
        mimeType: "text/html",
        description: "Raw html",
      },
      {
        uri: "kb://blobs/archive.zip",
        name: "Archive",
        mimeType: "application/zip",
        description: "Binary archive",
      },
    ],
    resourceTemplates: [
      {
        uriTemplate: "ticket://issues/{issue_id}",
        name: "Issue Lookup",
        mimeType: "application/json",
        description: "Fetch issue by ID",
      },
    ],
    bots: [{ id: "bot_1", name: "Support Bot", allTools: true }],
    automations: [{ id: "auto_1", name: "Daily Sync", allTools: false, tools: ["kb_search"] }],
    ...overrides,
  };
}

async function renderInRouter(
  initialPath: string,
  routes: Record<string, () => ReactNode>,
  options?: { includeToaster?: boolean },
) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: 0 },
      mutations: { retry: false },
    },
  });
  const rootRoute = createRootRoute({ component: Outlet });
  const childRoutes = Object.entries(routes).map(([path, component]) =>
    createRoute({
      getParentRoute: () => rootRoute,
      path,
      component,
    }),
  );
  const router = createRouter({
    routeTree: rootRoute.addChildren(childRoutes),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
      {options?.includeToaster && <Toaster />}
    </QueryClientProvider>,
  );
  await router.load();
  return { ...view, queryClient, router };
}

describe("MCP Pages & Components", () => {
  beforeEach(() => {
    chooseLocale("en");
    toast.dismiss();
  });

  afterEach(() => {
    toast.dismiss();
    cleanup();
    vi.restoreAllMocks();
  });

  it("U-1: empty list shows 3 entry cards; create form probes without writing and saves into detail route", async () => {
    const getSpy = vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers") return okResp({ items: [] });
      if (path === "/api/v1/mcp-servers/{id}") return okResp(makeDetail({ id: "mcp_new", slug: "notes", name: "Notes" }));
      return okResp({});
    }) as never);

    const probeResp: ProbeMCPServerResp = {
      ok: true,
      protocolVersion: "2025-11-25",
      serverName: "notes-mcp",
      serverVersion: "0.1.0",
      resourcesSupported: false,
      tools: [{ name: "search_notes", description: "Search notes" }],
      resources: [],
      resourceTemplates: [],
      latencyMs: 42,
    };

    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers/probe") return okResp(probeResp);
      if (path === "/api/v1/mcp-servers") {
        return okResp(makeDetail({ id: "mcp_new", slug: "notes", name: "Notes" }), 201);
      }
      return okResp({});
    }) as never);

    const { router } = await renderInRouter("/ai/mcp", {
      "/ai/mcp": () => <MCPServersPanel />,
      "/ai/mcp/new": () => <MCPServerNewPage />,
      "/ai/mcp/import": () => <MCPImportPage />,
      "/ai/mcp/$serverID": () => <div data-testid="detail-landing">Detail Page</div>,
    });

    expect(await screen.findByText("No MCP servers connected yet")).toBeTruthy();
    expect(screen.getByText("Add server")).toBeTruthy();
    expect(screen.getByText("Discover Magpie")).toBeTruthy();
    expect(screen.getByText("Import JSON")).toBeTruthy();
    expect(getSpy).toHaveBeenCalled();

    fireEvent.click(screen.getByRole("link", { name: /Add server/i }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/mcp/new"));

    fireEvent.change(screen.getByLabelText(/Name/i), { target: { value: "Notes" } });
    fireEvent.change(screen.getByLabelText(/Server URL/i), {
      target: { value: "https://notes.example.com/mcp" },
    });

    fireEvent.click(screen.getByRole("button", { name: /Test connection/i }));
    expect(await screen.findByText("Connection succeeded")).toBeTruthy();
    expect(screen.getByText("search_notes")).toBeTruthy();
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(postSpy.mock.calls[0]?.[0]).toBe("/api/v1/mcp-servers/probe");

    fireEvent.click(screen.getByRole("button", { name: /^Add server$/i }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/mcp/mcp_new"));
    expect(postSpy).toHaveBeenCalledTimes(2);
    expect(postSpy.mock.calls[1]?.[0]).toBe("/api/v1/mcp-servers");
  });

  it("U-2: editing only name preserves saved headers by omitting headers from PUT payload", async () => {
    const existing = makeDetail();
    const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(
      okResp({ ...existing, name: "Knowledge Hub" }) as never,
    );
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okResp(existing) as never);
    const onSaved = vi.fn();

    await renderInRouter("/ai/mcp/mcp_kb/edit", {
      "/ai/mcp/mcp_kb/edit": () => (
        <MCPServerForm server={existing} onCancel={() => {}} onSaved={onSaved} />
      ),
      "/ai/mcp/$serverID": () => <div />,
    });

    expect(screen.getByText("Saved")).toBeTruthy();
    fireEvent.change(screen.getByLabelText(/^Name/i), { target: { value: "Knowledge Hub" } });
    fireEvent.click(screen.getByRole("button", { name: /Save server/i }));

    await waitFor(() => expect(putSpy).toHaveBeenCalledTimes(1));
    const putBody = (putSpy.mock.calls[0]?.[1] as { body: Record<string, unknown> }).body;
    expect(putBody).toEqual({ name: "Knowledge Hub" });
    expect("headers" in putBody).toBe(false);
    expect(postSpy).not.toHaveBeenCalled();
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("U-3: changing URL invalidates saved headers, blocks Save and Probe, and never sends mask", async () => {
    const existing = makeDetail();
    const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(okResp(existing) as never);
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okResp(existing) as never);

    await renderInRouter("/ai/mcp/mcp_kb/edit", {
      "/ai/mcp/mcp_kb/edit": () => (
        <MCPServerForm server={existing} onCancel={() => {}} onSaved={() => {}} />
      ),
      "/ai/mcp/$serverID": () => <div />,
    });

    fireEvent.change(screen.getByLabelText(/Server URL/i), {
      target: { value: "https://new-kb.example.com/mcp" },
    });

    expect(
      screen.getByText("URL changed. Saved credentials won't be sent to the new address."),
    ).toBeTruthy();
    const saveBtn = screen.getByRole("button", { name: /Save server/i }) as HTMLButtonElement;
    const probeBtn = screen.getByRole("button", { name: /Test connection/i }) as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(true);
    expect(probeBtn.disabled).toBe(true);

    const passwordInput = screen.getByLabelText(/Authorization Header value/i) as HTMLInputElement;
    expect(passwordInput.type).toBe("password");
    expect(passwordInput.value).toBe("");

    fireEvent.click(screen.getByRole("button", { name: /Restore original URL/i }));
    expect(screen.getByText("Saved")).toBeTruthy();
    expect(saveBtn.disabled).toBe(false);
    expect(putSpy).not.toHaveBeenCalled();
    expect(postSpy).not.toHaveBeenCalled();
  });

  it("U-4: list mode segmented control sends mode-only PUT, Undo restores previous mode, and table aligns with prototype", async () => {
    let currentServer = makeServer({ mode: "on_demand" });
    const zeroResourceServer = makeServer({
      id: "mcp_notes",
      slug: "obsidian",
      name: "Obsidian Notes",
      url: "http://127.0.0.1:27123/mcp",
      mode: "enabled",
      toolCount: 66,
      toolOverrideCount: 2,
      resourceCount: 0,
      resourceTemplateCount: 0,
      resourcesSupported: true,
      referenceCount: 0,
    });
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers") {
        return okResp({ items: [currentServer, zeroResourceServer] });
      }
      return okResp({});
    }) as never);

    const putSpy = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init: { body: { mode?: MCPServer["mode"] } }) => {
      if (init.body.mode) {
        currentServer = { ...currentServer, mode: init.body.mode };
      }
      return okResp(makeDetail(currentServer));
    }) as never);

    await renderInRouter("/ai/mcp", {
      "/ai/mcp": () => (
        <>
          <MCPServersPanel />
          <Toaster />
        </>
      ),
      "/ai/mcp/new": () => <div />,
      "/ai/mcp/import": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/tools": () => <div />,
      "/ai/mcp/$serverID/resources": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
    });

    const modeGroup = await screen.findByRole("radiogroup", {
      name: /Knowledge Base Default availability/i,
    });
    const radios = within(modeGroup).getAllByRole("radio");
    expect(radios.map((r) => r.textContent)).toEqual(["Off", "On", "On demand"]);
    expect(radios[2].getAttribute("aria-checked")).toBe("true");

    const kbRow = document.querySelector<HTMLElement>('[data-mcp-server-row="mcp_kb"]')!;
    expect(kbRow.textContent).toContain("kb.example.com/mcp");
    expect(within(kbRow).getAllByText("Resources").length).toBeGreaterThan(0);

    const obsRow = document.querySelector<HTMLElement>('[data-mcp-server-row="mcp_notes"]')!;
    expect(obsRow.textContent).toContain("127.0.0.1:27123/mcp");
    expect(obsRow.textContent).toContain("2 tool overrides");
    expect(obsRow.textContent).not.toContain("0 resources, 0 templates");
    expect(within(obsRow).queryByText("Resources")).toBeNull();
    expect(within(obsRow).getAllByText("—").length).toBeGreaterThan(0);

    const actionsBtn = within(kbRow).getByRole("button", { name: /Knowledge Base/i });
    expect(actionsBtn.className).not.toContain("opacity-0");
    fireEvent.pointerDown(actionsBtn);
    expect(await screen.findByRole("menuitem", { name: "Overview" })).toBeTruthy();
    expect(screen.getByRole("menuitem", { name: "Tools" })).toBeTruthy();
    expect(screen.getByRole("menuitem", { name: "Resources" })).toBeTruthy();

    fireEvent.click(radios[0]);

    await waitFor(() => expect(putSpy).toHaveBeenCalledTimes(1));
    const firstBody = (putSpy.mock.calls[0]?.[1] as { body: Record<string, unknown> }).body;
    expect(firstBody).toEqual({ mode: "disabled" });
    expect("headers" in firstBody).toBe(false);

    const undoBtn = await screen.findByRole("button", { name: "Undo" });
    fireEvent.click(undoBtn);
    await waitFor(() => expect(putSpy).toHaveBeenCalledTimes(2));
    const secondBody = (putSpy.mock.calls[1]?.[1] as { body: Record<string, unknown> }).body;
    expect(secondBody).toEqual({ mode: "on_demand" });
  });

  it("U-9: tools subpage expands details, removes read-only noise, preserves toolModes, pauses when disabled, and resumes", async () => {
    let currentDetail = makeDetail({
      mode: "on_demand",
      toolModes: { orphan_tool: "disabled" },
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers/{id}") return okResp(currentDetail);
      return okResp({ items: [currentDetail] });
    }) as never);

    const putSpy = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init: { body: { mode?: MCPServer["mode"]; toolModes?: Record<string, string> } }) => {
      if (init.body.mode) {
        currentDetail = { ...currentDetail, mode: init.body.mode };
      }
      if (init.body.toolModes) {
        currentDetail = { ...currentDetail, toolModes: { ...init.body.toolModes } };
      }
      return okResp(currentDetail);
    }) as never);

    await renderInRouter("/ai/mcp/mcp_kb/tools", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/tools": () => <MCPServerToolsPanel serverID="mcp_kb" />,
      "/ai/mcp/$serverID/resources": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    });

    expect(await screen.findByText("kb_search")).toBeTruthy();
    expect(screen.queryByText(/Declared by the server/i)).toBeNull();
    expect(screen.queryByText("mcp.kb.kb_search")).toBeNull();
    expect(screen.getByText("orphan_tool")).toBeTruthy();

    fireEvent.click(document.querySelector<HTMLButtonElement>('[data-mcp-tool-toggle="kb_search"]')!);
    expect(screen.getByText("mcp.kb.kb_search")).toBeTruthy();
    expect(screen.getByText("inputSchema")).toBeTruthy();

    const trigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="kb_search"]')!;
    fireEvent.pointerDown(trigger);
    const radioItems = await screen.findAllByRole("menuitemradio");
    expect(radioItems).toHaveLength(4);
    fireEvent.click(radioItems[1]);

    await waitFor(() => expect(putSpy).toHaveBeenCalledTimes(1));
    expect((putSpy.mock.calls[0]?.[1] as { body: unknown }).body).toEqual({
      toolModes: { orphan_tool: "disabled", kb_search: "enabled" },
    });

    const modeGroup = screen.getByRole("radiogroup", { name: "Default availability" });
    fireEvent.click(within(modeGroup).getByRole("radio", { name: "Off" }));

    await waitFor(() => expect(document.querySelector('[data-server-disabled-banner]')).not.toBeNull());
    const pausedTrigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="kb_search"]')!;
    expect(pausedTrigger.getAttribute("data-paused")).toBe("true");
    expect(pausedTrigger.disabled).toBe(false);

    fireEvent.click(within(modeGroup).getByRole("radio", { name: "On demand" }));
    await waitFor(() => expect(document.querySelector('[data-server-disabled-banner]')).toBeNull());
    const resumedTrigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="kb_search"]')!;
    expect(resumedTrigger.getAttribute("data-overridden")).toBe("true");
    expect(resumedTrigger.getAttribute("data-paused")).toBe("false");
    expect(resumedTrigger.textContent).toContain("On");
  });

  it("U-11: delete dialog transitions in-place on 409 conflict without nested modal and force deletes", async () => {
    const deleteSpy = vi.spyOn(client, "DELETE").mockImplementation((async (_path: string, init: { params?: { query?: { force?: boolean } } }) => {
      if (!init?.params?.query?.force) {
        return errResp(409, "mcp.in_use", "Server is in use", {
          botIDs: ["bot_1"],
          automationIDs: ["auto_1"],
          bots: [{ id: "bot_1", name: "Support Bot", allTools: true }],
          automations: [{ id: "auto_1", name: "Nightly Job", allTools: false, tools: ["kb_search"] }],
        });
      }
      return okResp({});
    }) as never);

    const onDeleted = vi.fn();
    const queryClient = new QueryClient();

    render(
      <QueryClientProvider client={queryClient}>
        <DeleteMCPServerDialog
          server={{ id: "mcp_kb", name: "Knowledge Base" }}
          open
          onOpenChange={() => {}}
          onDeleted={onDeleted}
        />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: /^Delete$/i }));

    expect(await screen.findByText('"Knowledge Base" is still bound')).toBeTruthy();
    expect(screen.getByText("Support Bot")).toBeTruthy();
    expect(screen.getByText("Nightly Job")).toBeTruthy();
    expect(screen.getAllByRole("alertdialog")).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: /Unbind and force delete/i }));
    await waitFor(() => expect(onDeleted).toHaveBeenCalledWith("mcp_kb"));
    expect(deleteSpy).toHaveBeenCalledTimes(2);
    expect((deleteSpy.mock.calls[1]?.[1] as { params?: { query?: { force?: boolean } } }).params?.query).toEqual({
      force: true,
    });
  });

  it("U-14 & U-15: JSON import parses in real time, skips stdio/SSE/existing, blocks missing env headers, and guards dirty leave", async () => {
    vi.spyOn(client, "GET").mockResolvedValue(
      okResp({ items: [makeServer({ id: "mcp_existing", slug: "existing", name: "Existing" })] }) as never,
    );
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(
      okResp(makeDetail({ id: "mcp_docs", slug: "docs", name: "docs" }), 201) as never,
    );

    const { router } = await renderInRouter("/ai/mcp/import", {
      "/ai/mcp": () => <div data-testid="list-page">List</div>,
      "/ai/mcp/import": () => <MCPImportPage />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
    });

    const sampleJSON = JSON.stringify({
      mcpServers: {
        docs: {
          url: "https://docs.example.com/mcp",
          headers: { Authorization: "Bearer ${DOCS_TOKEN}" },
        },
        local_cli: { command: "npx", args: ["-y", "mcp-server"] },
        legacy: { type: "sse", url: "https://legacy.example.com/sse" },
        existing: { url: "https://existing.example.com/mcp" },
      },
    });

    fireEvent.change(screen.getByLabelText(/Configuration JSON/i), { target: { value: sampleJSON } });

    expect(await screen.findByText(/Ready to import \(1\)/i)).toBeTruthy();
    expect(screen.getByRole("heading", { name: /Will skip \(3\)/i })).toBeTruthy();
    expect(screen.getByText(/Morning does not launch local commands/i)).toBeTruthy();
    expect(screen.getByText(/Legacy SSE endpoints are not supported/i)).toBeTruthy();
    expect(screen.getByText(/already exists/i)).toBeTruthy();
    expect(postSpy).not.toHaveBeenCalled();

    const importBtn = screen.getByRole("button", { name: /Import \(1\)/i }) as HTMLButtonElement;
    expect(importBtn.disabled).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: /^Cancel$/i }));
    expect(await screen.findByText("Discard unsaved changes?")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /^Cancel$/i }));

    const secretInput = screen.getByLabelText(/Authorization/i);
    fireEvent.change(secretInput, { target: { value: "Bearer real-token" } });
    expect(importBtn.disabled).toBe(false);

    fireEvent.click(importBtn);
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/mcp"));
    expect(postSpy).toHaveBeenCalledTimes(1);
    const body = (postSpy.mock.calls[0]?.[1] as { body: { headers?: Record<string, string> } }).body;
    expect(body.headers).toEqual({ Authorization: "Bearer real-token" });
  });

  it("U-17 & U-18: resources do not auto-fetch, render safe Markdown/HTML/binary, and templates encode params & collapse stale preview", async () => {
    const detail = makeDetail();
    vi.spyOn(client, "GET").mockResolvedValue(okResp(detail) as never);

    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (path: string, init: { body: { uri: string } }) => {
      if (path !== "/api/v1/mcp-servers/{id}/resources/read") return okResp({});
      const uri = init.body.uri;
      if (uri === "kb://docs/readme.md") {
        const resp: ReadMCPResourceResp = {
          uri,
          latencyMs: 18,
          items: [
            {
              uri,
              kind: "text",
              mimeType: "text/markdown",
              sizeBytes: 64,
              text: "# Hello\n\n![Remote](https://evil.example.com/pixel.png)",
            },
          ],
        };
        return okResp(resp);
      }
      if (uri === "kb://docs/report.html") {
        const resp: ReadMCPResourceResp = {
          uri,
          latencyMs: 12,
          items: [
            {
              uri,
              kind: "text",
              mimeType: "text/html",
              sizeBytes: 40,
              text: "<script>window.__xss=1</script><b>Raw</b>",
            },
          ],
        };
        return okResp(resp);
      }
      if (uri === "kb://blobs/archive.zip") {
        const resp: ReadMCPResourceResp = {
          uri,
          latencyMs: 9,
          items: [
            {
              uri,
              kind: "binary",
              mimeType: "application/zip",
              sizeBytes: 4096,
            },
          ],
        };
        return okResp(resp);
      }
      const resp: ReadMCPResourceResp = {
        uri,
        latencyMs: 25,
        items: [
          {
            uri,
            kind: "text",
            mimeType: "application/json",
            sizeBytes: 24,
            text: '{"ok":true}',
          },
        ],
      };
      return okResp(resp);
    }) as never);

    await renderInRouter("/ai/mcp/mcp_kb/resources", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/tools": () => <div />,
      "/ai/mcp/$serverID/resources": () => <MCPServerResourcesPanel serverID="mcp_kb" />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    });

    expect(await screen.findByText("Resources and templates")).toBeTruthy();
    expect(postSpy).not.toHaveBeenCalled();

    const mdRow = document.querySelector<HTMLElement>('[data-mcp-static-resource="kb://docs/readme.md"]')!;
    fireEvent.click(within(mdRow).getByRole("button", { name: "View content" }));
    expect(await within(mdRow).findByText("Hello")).toBeTruthy();
    expect(mdRow.querySelector("img")).toBeNull();
    fireEvent.click(within(mdRow).getByRole("button", { name: "Source" }));
    expect(within(mdRow).getByText(/!\[Remote\]/)).toBeTruthy();

    const htmlRow = document.querySelector<HTMLElement>('[data-mcp-static-resource="kb://docs/report.html"]')!;
    fireEvent.click(within(htmlRow).getByRole("button", { name: "View content" }));
    expect(await within(htmlRow).findByText("<script>window.__xss=1</script><b>Raw</b>")).toBeTruthy();
    expect(htmlRow.querySelector("script")).toBeNull();

    const binRow = document.querySelector<HTMLElement>('[data-mcp-static-resource="kb://blobs/archive.zip"]')!;
    fireEvent.click(within(binRow).getByRole("button", { name: "View content" }));
    expect(await within(binRow).findByText("Binary file. No preview.")).toBeTruthy();
    expect(within(binRow).getByText("application/zip · 4.0 KiB")).toBeTruthy();
    expect(within(binRow).queryByRole("button", { name: "Copy content" })).toBeNull();

    const tplRow = document.querySelector<HTMLElement>('[data-mcp-resource-template="ticket://issues/{issue_id}"]')!;
    fireEvent.click(within(tplRow).getByRole("button", { name: /Enter parameters/i }));
    const readBtn = within(tplRow).getByRole("button", { name: "Read preview" }) as HTMLButtonElement;
    expect(readBtn.disabled).toBe(true);

    const paramInput = within(tplRow).getByLabelText(/issue_id/i);
    fireEvent.change(paramInput, { target: { value: "a/b" } });
    expect(readBtn.disabled).toBe(false);
    expect(within(tplRow).getByText("a%2Fb")).toBeTruthy();

    fireEvent.click(readBtn);
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith(
        "/api/v1/mcp-servers/{id}/resources/read",
        expect.objectContaining({ body: { uri: "ticket://issues/a%2Fb" } }),
      ),
    );
    expect(await within(tplRow).findByText(/"ok": true/)).toBeTruthy();

    fireEvent.change(paramInput, { target: { value: "42" } });
    expect(within(tplRow).queryByText(/"ok": true/)).toBeNull();
  });

  it("U-19: disabled server disables resource preview buttons and never sends /resources/read", async () => {
    vi.spyOn(client, "GET").mockResolvedValue(
      okResp(makeDetail({ mode: "disabled" })) as never,
    );
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okResp({}) as never);

    await renderInRouter("/ai/mcp/mcp_kb/resources", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/tools": () => <div />,
      "/ai/mcp/$serverID/resources": () => <MCPServerResourcesPanel serverID="mcp_kb" />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    });

    expect(await screen.findByText("This server is off. Content can't be read.")).toBeTruthy();
    const mdRow = document.querySelector<HTMLElement>('[data-mcp-static-resource="kb://docs/readme.md"]')!;
    const viewBtn = within(mdRow).getByRole("button", { name: "View content" }) as HTMLButtonElement;
    expect(viewBtn.disabled).toBe(true);
    fireEvent.click(viewBtn);
    expect(postSpy).not.toHaveBeenCalled();
  });

  it("MagpieDialog discovers endpoints, warns on Hub + server overlap, and handles requiresKey/notFound", async () => {
    const discoverFound: DiscoverMagpieResp = {
      found: true,
      baseURL: "http://127.0.0.1:3425",
      version: "0.9.0",
      mcpHub: true,
      servers: [
        { kind: "server", name: "Filesystem", slug: "fs", url: "http://127.0.0.1:3425/mcp/fs" },
        {
          kind: "server",
          name: "ConnectedOne",
          slug: "conn",
          url: "http://127.0.0.1:3425/mcp/conn",
          existingServerID: "mcp_conn",
        },
      ],
      signedIn: [
        { kind: "signed_in", name: "Linear", slug: "linear", url: "http://127.0.0.1:3425/mcp/linear" },
      ],
      hub: {
        kind: "hub",
        name: "Magpie MCP Hub",
        slug: "magpie-hub",
        url: "http://127.0.0.1:3425/mcp/magpie/hub",
        suggestedMode: "on_demand",
      },
    };

    vi.spyOn(client, "POST").mockResolvedValue(okResp(discoverFound) as never);
    const queryClient = new QueryClient();

    render(
      <QueryClientProvider client={queryClient}>
        <MagpieDialog open onOpenChange={() => {}} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Built-in servers")).toBeTruthy();
    expect(screen.getByText("Signed-in servers")).toBeTruthy();
    expect(screen.getByText("Aggregated hub")).toBeTruthy();
    expect(screen.getByText("Already connected")).toBeTruthy();

    fireEvent.click(screen.getByRole("checkbox", { name: "Filesystem" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Magpie MCP Hub" }));
    expect(
      screen.getByText("Selecting both Magpie MCP Hub and individual servers exposes duplicate tools."),
    ).toBeTruthy();
  });

  it("ToolsPanel supports read-only MCP source filter, domainKeys.mcp grouping, effective scopes, and Manage server link", async () => {
    const server = makeServer({ id: "mcp_kb", slug: "kb", name: "Knowledge Base", mode: "on_demand" });
    const detail = makeDetail({
      toolModes: { kb_search: "enabled" },
      tools: [
        {
          name: "kb_search",
          description: "Search docs",
          overrideMode: "enabled",
          effectiveMode: "enabled",
          readOnlyHint: true,
        },
        {
          name: "doc_write",
          description: "Write docs",
          effectiveMode: "on_demand",
        },
      ],
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/tools") {
        return okResp({
          items: [
            {
              id: "mcp.list",
              name: "List MCP servers",
              description: "List visible MCP servers",
              builtin: true,
              domain: "mcp",
              readOnly: true,
            },
          ],
          pagination: { has_more_after: false },
        });
      }
      if (path === "/api/v1/channels") return okResp({ items: [], pagination: { has_more_after: false } });
      if (path === "/api/v1/channel-tools") return okResp({ items: [], pagination: { has_more_after: false } });
      if (path === "/api/v1/plugins") return okResp({ items: [], pagination: { has_more_after: false } });
      if (path === "/api/v1/mcp-servers") return okResp({ items: [server] });
      if (path === "/api/v1/mcp-servers/{id}") return okResp(detail);
      return okResp({ items: [] });
    }) as never);

    await renderInRouter("/ai/tools", {
      "/ai/tools": () => <ToolsPanel />,
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
    });

    const mcpFilterBtn = await screen.findByRole("button", { name: /^MCP\s*2$/i });
    fireEvent.click(mcpFilterBtn);

    expect(await screen.findByText("mcp.kb.kb_search")).toBeTruthy();
    expect(screen.getByText("mcp.kb.doc_write")).toBeTruthy();
    expect(screen.getByText("Overridden")).toBeTruthy();
    expect(screen.queryByText(/Declared by the server/i)).toBeNull();
    expect(screen.getByRole("link", { name: "Manage server" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /^Built-in/i }));
    expect(await screen.findByText("List MCP servers")).toBeTruthy();
    expect(screen.getByRole("heading", { name: "MCP" })).toBeTruthy();
  });

  it("MCPServerEditPage loads detail and renders shared edit form", async () => {
    vi.spyOn(client, "GET").mockResolvedValue(okResp(makeDetail()) as never);

    await renderInRouter("/ai/mcp/mcp_kb/edit", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/edit": () => <MCPServerEditPage />,
    });

    expect(await screen.findByDisplayValue("Knowledge Base")).toBeTruthy();
    const slugInput = screen.getByLabelText(/Slug/i) as HTMLInputElement;
    expect(slugInput.readOnly).toBe(true);
  });

  it("M1: Magpie gateway key is isolated across gateways on scan, rescan, and create", async () => {
    const discoverCalls: Record<string, unknown>[] = [];
    const createCalls: Record<string, unknown>[] = [];
    let discoverCount = 0;

    vi.spyOn(client, "POST").mockImplementation((async (path: string, init?: { body?: Record<string, unknown> }) => {
      if (path === "/api/v1/mcp-servers/discover-magpie") {
        discoverCount += 1;
        const body = init?.body ?? {};
        discoverCalls.push(body);
        if (discoverCount === 1) {
          return okResp<DiscoverMagpieResp>({
            found: true,
            requiresKey: true,
            baseURL: "http://gateway-a.local:3425",
          });
        }
        if (discoverCount === 2) {
          return errResp(504, "mcp.timeout", "Gateway A timed out");
        }
        return okResp<DiscoverMagpieResp>({
          found: true,
          requiresKey: false,
          baseURL: "http://gateway-b.local:3425",
          version: "1.0.0",
          servers: [
            {
              kind: "server",
              name: "Gateway B Notes",
              slug: "b-notes",
              url: "http://gateway-b.local:3425/mcp/notes",
            },
          ],
        });
      }
      if (path === "/api/v1/mcp-servers") {
        const body = init?.body ?? {};
        createCalls.push(body);
        return okResp(makeDetail({ id: "mcp_b_notes", slug: "b-notes", name: "Gateway B Notes" }), 201);
      }
      return okResp({});
    }) as never);

    const queryClient = new QueryClient();
    const onOpenChange = vi.fn();

    render(
      <QueryClientProvider client={queryClient}>
        <MagpieDialog open onOpenChange={onOpenChange} />
      </QueryClientProvider>,
    );

    const keyInput = await screen.findByLabelText(/Gateway Key/i);
    fireEvent.change(keyInput, { target: { value: "secret-key-a" } });
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));

    expect(await screen.findByText("Gateway A timed out")).toBeTruthy();
    expect(discoverCalls[1]).toEqual({
      baseURL: "http://gateway-a.local:3425",
      apiKey: "secret-key-a",
    });

    const urlInput = screen.getByLabelText(/Magpie URL/i);
    fireEvent.change(urlInput, { target: { value: "http://gateway-b.local:3425" } });
    fireEvent.click(screen.getByRole("button", { name: /Scan again/i }));

    expect(await screen.findByText("Gateway B Notes")).toBeTruthy();
    expect(discoverCalls[2]).toEqual({ baseURL: "http://gateway-b.local:3425" });
    expect("apiKey" in discoverCalls[2]).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: /Scan again/i }));
    expect(await screen.findByText("Gateway B Notes")).toBeTruthy();
    expect(discoverCalls[3]).toEqual({ baseURL: "http://gateway-b.local:3425" });
    expect("apiKey" in discoverCalls[3]).toBe(false);

    fireEvent.click(screen.getByRole("checkbox", { name: "Gateway B Notes" }));
    fireEvent.click(screen.getByRole("button", { name: /Import selected \(1\)/i }));

    await waitFor(() => expect(createCalls).toHaveLength(1));
    expect("headers" in createCalls[0]).toBe(false);
  });

  it("M2: Server edit clears replaced credentials on every URL change and rejects original mask", async () => {
    const existing = makeDetail({
      url: "https://a.example.com/mcp",
      headers: { Authorization: "Bearer ****1234" },
    });
    const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(okResp(existing) as never);
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okResp(existing) as never);

    await renderInRouter("/ai/mcp/mcp_kb/edit", {
      "/ai/mcp/mcp_kb/edit": () => (
        <MCPServerForm server={existing} onCancel={() => {}} onSaved={() => {}} />
      ),
      "/ai/mcp/$serverID": () => <div />,
    });

    fireEvent.click(screen.getByRole("button", { name: "Replace" }));
    const valueInput = screen.getByLabelText(/Authorization Header value/i) as HTMLInputElement;
    fireEvent.change(valueInput, { target: { value: "Bearer draft-for-a" } });
    expect(valueInput.value).toBe("Bearer draft-for-a");

    const urlInput = screen.getByLabelText(/Server URL/i);
    fireEvent.change(urlInput, { target: { value: "https://b.example.com/mcp" } });

    const saveBtn = screen.getByRole("button", { name: /Save server/i }) as HTMLButtonElement;
    const probeBtn = screen.getByRole("button", { name: /Test connection/i }) as HTMLButtonElement;
    expect(valueInput.value).toBe("");
    expect(saveBtn.disabled).toBe(true);
    expect(probeBtn.disabled).toBe(true);

    fireEvent.change(valueInput, { target: { value: "Bearer ****1234" } });
    expect(saveBtn.disabled).toBe(true);
    expect(probeBtn.disabled).toBe(true);
    expect(
      screen.getByText("Re-enter this credential for the new URL or remove the header."),
    ).toBeTruthy();

    fireEvent.change(valueInput, { target: { value: "Bearer fresh-for-b" } });
    expect(saveBtn.disabled).toBe(false);
    expect(probeBtn.disabled).toBe(false);

    fireEvent.change(urlInput, { target: { value: "https://c.example.com/mcp" } });
    expect(valueInput.value).toBe("");
    expect(saveBtn.disabled).toBe(true);
    expect(probeBtn.disabled).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: /Restore original URL/i }));
    expect(screen.getByText("Saved")).toBeTruthy();
    expect(saveBtn.disabled).toBe(false);
    expect(probeBtn.disabled).toBe(false);
    expect(putSpy).not.toHaveBeenCalled();
    expect(postSpy).not.toHaveBeenCalled();
  });

  it("M3: JSON import scopes env-var values by URL and blocks residual ${VAR} placeholders", async () => {
    vi.spyOn(client, "GET").mockResolvedValue(okResp({ items: [] }) as never);
    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (_path: string, init: { body: { slug: string; name: string } }) => {
      return okResp(makeDetail({ id: `mcp_${init.body.slug}`, slug: init.body.slug, name: init.body.name }), 201);
    }) as never);

    const { router } = await renderInRouter("/ai/mcp/import", {
      "/ai/mcp": () => <div data-testid="list-page">List</div>,
      "/ai/mcp/import": () => <MCPImportPage />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
    });

    const textarea = screen.getByLabelText(/Configuration JSON/i);
    const jsonA = JSON.stringify({
      mcpServers: {
        docs: {
          url: "https://a.example.com/mcp",
          headers: { Authorization: "Bearer ${DOCS_TOKEN}" },
        },
        other: {
          url: "https://other.example.com/mcp",
        },
      },
    });
    fireEvent.change(textarea, { target: { value: jsonA } });

    const authInputA = (await screen.findByLabelText(/Authorization/i)) as HTMLInputElement;
    fireEvent.change(authInputA, { target: { value: "Bearer secret-a" } });
    expect(authInputA.value).toBe("Bearer secret-a");

    const jsonASameURL = JSON.stringify({
      mcpServers: {
        docs: {
          name: "Docs Renamed",
          url: "https://a.example.com/mcp",
          headers: { Authorization: "Bearer ${DOCS_TOKEN}" },
        },
        other: {
          url: "https://other.example.com/mcp",
        },
      },
    });
    fireEvent.change(textarea, { target: { value: jsonASameURL } });
    expect((screen.getByLabelText(/Authorization/i) as HTMLInputElement).value).toBe("Bearer secret-a");

    const jsonB = JSON.stringify({
      mcpServers: {
        docs: {
          url: "https://b.example.com/mcp",
          headers: { Authorization: "Bearer ${DOCS_TOKEN}" },
        },
        other: {
          url: "https://other.example.com/mcp",
        },
      },
    });
    fireEvent.change(textarea, { target: { value: jsonB } });

    const authInputB = screen.getByLabelText(/Authorization/i) as HTMLInputElement;
    const importBtn = screen.getByRole("button", { name: /Import \(2\)/i }) as HTMLButtonElement;
    expect(authInputB.value).toBe("");
    expect(importBtn.disabled).toBe(true);

    fireEvent.change(authInputB, { target: { value: "Bearer ${NEW_KEY}" } });
    expect(importBtn.disabled).toBe(true);
    expect(
      screen.getByText("Morning does not substitute variables. Enter the real value."),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("checkbox", { name: "docs" }));
    const importSingleBtn = screen.getByRole("button", { name: /Import \(1\)/i }) as HTMLButtonElement;
    expect(importSingleBtn.disabled).toBe(false);

    fireEvent.click(importSingleBtn);
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/mcp"));
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect((postSpy.mock.calls[0]?.[1] as { body: { slug: string } }).body.slug).toBe("other");
  });

  it("M4: Server detail tool override Undo applies delta and preserves subsequent overrides and orphan keys", async () => {
    let currentDetail = makeDetail({
      mode: "on_demand",
      toolModes: { orphan: "disabled" },
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers/{id}") return okResp(currentDetail);
      return okResp({ items: [currentDetail] });
    }) as never);

    const putBodies: Record<string, unknown>[] = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init: { body: { toolModes?: Record<string, string> } }) => {
      putBodies.push(init.body);
      if (init.body.toolModes) {
        currentDetail = { ...currentDetail, toolModes: { ...init.body.toolModes } };
      }
      return okResp(currentDetail);
    }) as never);

    await renderInRouter("/ai/mcp/mcp_kb/tools", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/tools": () => (
        <>
          <MCPServerToolsPanel serverID="mcp_kb" />
          <Toaster />
        </>
      ),
      "/ai/mcp/$serverID/resources": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    });

    expect(await screen.findByText("kb_search")).toBeTruthy();

    const kbTrigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="kb_search"]')!;
    fireEvent.pointerDown(kbTrigger);
    const kbItems = await screen.findAllByRole("menuitemradio");
    fireEvent.click(kbItems[1]);
    await waitFor(() => expect(putBodies).toHaveLength(1));
    expect(putBodies[0]).toEqual({
      toolModes: { orphan: "disabled", kb_search: "enabled" },
    });

    const docTrigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="doc_write"]')!;
    fireEvent.pointerDown(docTrigger);
    const docItems = await screen.findAllByRole("menuitemradio");
    fireEvent.click(docItems[3]);
    await waitFor(() => expect(putBodies).toHaveLength(2));
    expect(putBodies[1]).toEqual({
      toolModes: { orphan: "disabled", kb_search: "enabled", doc_write: "disabled" },
    });

    const kbToast = await screen.findByText('Updated availability for "kb_search".');
    const kbToastContainer = kbToast.closest("[data-sonner-toast]") as HTMLElement;
    fireEvent.click(within(kbToastContainer).getByRole("button", { name: "Undo" }));

    await waitFor(() => expect(putBodies).toHaveLength(3));
    expect(putBodies[2]).toEqual({
      toolModes: { orphan: "disabled", doc_write: "disabled" },
    });
  });

  it("M5: Server detail mode switch Undo emits PUT sequence [{mode:'disabled'}, {mode:'on_demand'}]", async () => {
    let currentDetail = makeDetail({ mode: "on_demand" });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers/{id}") return okResp(currentDetail);
      return okResp({ items: [currentDetail] });
    }) as never);

    const putBodies: Record<string, unknown>[] = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init: { body: { mode?: MCPServer["mode"] } }) => {
      putBodies.push(init.body);
      if (init.body.mode) {
        currentDetail = { ...currentDetail, mode: init.body.mode };
      }
      return okResp(currentDetail);
    }) as never);

    await renderInRouter("/ai/mcp/mcp_kb", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => (
        <>
          <MCPServerDetailPanel serverID="mcp_kb" />
          <Toaster />
        </>
      ),
      "/ai/mcp/$serverID/tools": () => <div />,
      "/ai/mcp/$serverID/resources": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    });

    const modeGroup = await screen.findByRole("radiogroup", { name: "Default availability" });
    expect(within(modeGroup).getByRole("radio", { name: "On demand" }).getAttribute("aria-checked")).toBe("true");

    fireEvent.click(within(modeGroup).getByRole("radio", { name: "Off" }));
    await waitFor(() => expect(putBodies).toHaveLength(1));
    expect(putBodies[0]).toEqual({ mode: "disabled" });
    await waitFor(() => expect(document.querySelector('[data-server-disabled-banner]')).not.toBeNull());

    const undoBtn = await screen.findByRole("button", { name: "Undo" });
    fireEvent.click(undoBtn);

    await waitFor(() => expect(putBodies).toHaveLength(2));
    expect(putBodies).toEqual([{ mode: "disabled" }, { mode: "on_demand" }]);
    await waitFor(() => expect(document.querySelector('[data-server-disabled-banner]')).toBeNull());
    expect(within(modeGroup).getByRole("radio", { name: "On demand" }).getAttribute("aria-checked")).toBe("true");
  });

  it("M6: Server tools subpage Overridden filter auto-exits when last override is reset or reverted to inherit", async () => {
    let currentDetail = makeDetail({
      mode: "on_demand",
      toolModes: { kb_search: "enabled" },
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers/{id}") return okResp(currentDetail);
      return okResp({ items: [currentDetail] });
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init: { body: { toolModes?: Record<string, string> } }) => {
      if (init.body.toolModes) {
        currentDetail = { ...currentDetail, toolModes: { ...init.body.toolModes } };
      }
      return okResp(currentDetail);
    }) as never);

    await renderInRouter("/ai/mcp/mcp_kb/tools", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/tools": () => <MCPServerToolsPanel serverID="mcp_kb" />,
      "/ai/mcp/$serverID/resources": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    });

    expect(await screen.findByText("kb_search")).toBeTruthy();
    expect(screen.getByText("doc_write")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Overridden (1)" }));
    expect(screen.getByText("kb_search")).toBeTruthy();
    expect(screen.queryByText("doc_write")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /Reset all to inherit/i }));
    await waitFor(() => expect(screen.getByText("doc_write")).toBeTruthy());
    expect(screen.getByText("kb_search")).toBeTruthy();
    expect(screen.queryByText("No tools reported in the latest sync.")).toBeNull();

    const kbTrigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="kb_search"]')!;
    fireEvent.pointerDown(kbTrigger);
    const itemsAdd = await screen.findAllByRole("menuitemradio");
    fireEvent.click(itemsAdd[1]);
    await waitFor(() => expect(screen.getByRole("button", { name: "Overridden (1)" })).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "Overridden (1)" }));
    expect(screen.queryByText("doc_write")).toBeNull();

    const kbTrigger2 = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="kb_search"]')!;
    fireEvent.pointerDown(kbTrigger2);
    const itemsRevert = await screen.findAllByRole("menuitemradio");
    fireEvent.click(itemsRevert[0]);

    await waitFor(() => expect(screen.getByText("doc_write")).toBeTruthy());
    expect(screen.getByText("kb_search")).toBeTruthy();
    expect(screen.queryByText("No tools reported in the latest sync.")).toBeNull();
  });

  it("M9: JSON import preserves Edit link for sync-failed rows after refetch and stays on page after partial retry", async () => {
    const storedServers: MCPServer[] = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers") return okResp({ items: [...storedServers] });
      return okResp({});
    }) as never);

    const postAttempts: Record<string, number> = {};
    vi.spyOn(client, "POST").mockImplementation((async (path: string, init: { body: { slug: string; name: string; url: string } }) => {
      if (path !== "/api/v1/mcp-servers") return okResp({});
      const slug = init.body.slug;
      postAttempts[slug] = (postAttempts[slug] ?? 0) + 1;
      if (slug === "syncfail") {
        const detail = makeDetail({
          id: "mcp_syncfail",
          slug: "syncfail",
          name: "syncfail",
          url: init.body.url,
          lastError: "dial tcp refused",
        });
        storedServers.push(detail);
        return okResp(detail, 201);
      }
      if (slug === "first" && postAttempts[slug] === 1) {
        return errResp(500, "internal", "First temporary failure");
      }
      if (slug === "second") {
        return errResp(500, "internal", "Second persistent failure");
      }
      const detail = makeDetail({
        id: `mcp_${slug}`,
        slug,
        name: slug,
        url: init.body.url,
        lastError: undefined,
      });
      storedServers.push(detail);
      return okResp(detail, 201);
    }) as never);

    const { router } = await renderInRouter("/ai/mcp/import", {
      "/ai/mcp": () => <div data-testid="list-page">List</div>,
      "/ai/mcp/import": () => <MCPImportPage />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
    });

    const textarea = screen.getByLabelText(/Configuration JSON/i);
    fireEvent.change(textarea, {
      target: {
        value: JSON.stringify({
          mcpServers: {
            syncfail: { url: "https://syncfail.example.com/mcp" },
          },
        }),
      },
    });

    fireEvent.click(await screen.findByRole("button", { name: /Import \(1\)/i }));
    expect(await screen.findByText("Added, sync failed")).toBeTruthy();
    const editLink = screen.getByRole("link", { name: "Edit" }) as HTMLAnchorElement;
    expect(editLink.getAttribute("href")).toBe("/ai/mcp/mcp_syncfail/edit");
    expect(router.state.location.pathname).toBe("/ai/mcp/import");

    await waitFor(() => expect(storedServers).toHaveLength(1));
    expect(screen.getByRole("link", { name: "Edit" }).getAttribute("href")).toBe(
      "/ai/mcp/mcp_syncfail/edit",
    );

    cleanup();
    storedServers.length = 0;

    const secondRender = await renderInRouter("/ai/mcp/import", {
      "/ai/mcp": () => <div data-testid="list-page">List</div>,
      "/ai/mcp/import": () => <MCPImportPage />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
    });

    fireEvent.change(screen.getByLabelText(/Configuration JSON/i), {
      target: {
        value: JSON.stringify({
          mcpServers: {
            first: { url: "https://first.example.com/mcp" },
            second: { url: "https://second.example.com/mcp" },
          },
        }),
      },
    });

    fireEvent.click(await screen.findByRole("button", { name: /Import \(2\)/i }));
    expect(await screen.findByText("First temporary failure")).toBeTruthy();
    expect(screen.getByText("Second persistent failure")).toBeTruthy();

    const firstRow = document.querySelector<HTMLElement>('[data-import-candidate="first"]')!;
    fireEvent.click(within(firstRow).getByRole("button", { name: "Retry" }));

    expect(await within(firstRow).findByText("Imported")).toBeTruthy();
    expect(within(firstRow).getByRole("link", { name: "Manage server" }).getAttribute("href")).toBe(
      "/ai/mcp/mcp_first",
    );
    expect(secondRender.router.state.location.pathname).toBe("/ai/mcp/import");
    expect(screen.getByText("Second persistent failure")).toBeTruthy();
  });

  it("M10: Empty server list keeps MagpieDialog mounted without rescanning when 1st endpoint succeeds and 2nd returns 409", async () => {
    const servers: MCPServer[] = [];
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers") return okResp({ items: [...servers] });
      return okResp({});
    }) as never);

    let discoverCalls = 0;
    const postSpy = vi.spyOn(client, "POST").mockImplementation((async (path: string, init: { body?: { slug?: string; name?: string; url?: string } }) => {
      if (path === "/api/v1/mcp-servers/discover-magpie") {
        discoverCalls += 1;
        return okResp<DiscoverMagpieResp>({
          found: true,
          baseURL: "http://127.0.0.1:3425",
          version: "0.9.0",
          servers: [
            { kind: "server", name: "Alpha", slug: "alpha", url: "http://127.0.0.1:3425/mcp/alpha" },
            { kind: "server", name: "Beta", slug: "beta", url: "http://127.0.0.1:3425/mcp/beta" },
          ],
        });
      }
      if (path === "/api/v1/mcp-servers") {
        if (init.body?.slug === "alpha") {
          const created = makeDetail({
            id: "mcp_alpha",
            slug: "alpha",
            name: "Alpha",
            url: init.body.url ?? "http://127.0.0.1:3425/mcp/alpha",
          });
          servers.push(created);
          return okResp(created, 201);
        }
        return errResp(409, "mcp.slug_exists", "Slug beta already exists");
      }
      return okResp({});
    }) as never);

    await renderInRouter("/ai/mcp", {
      "/ai/mcp": () => <MCPServersPanel />,
      "/ai/mcp/new": () => <div />,
      "/ai/mcp/import": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
    });

    expect(await screen.findByText("No MCP servers connected yet")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /Discover Magpie/i }));

    expect(await screen.findByText("Alpha")).toBeTruthy();
    expect(screen.getByText("Beta")).toBeTruthy();
    expect(discoverCalls).toBe(1);

    fireEvent.click(screen.getByRole("checkbox", { name: "Alpha" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Beta" }));
    fireEvent.click(screen.getByRole("button", { name: /Import selected \(2\)/i }));

    expect(await screen.findByText("Slug beta already exists")).toBeTruthy();
    expect(screen.getByText("Already connected")).toBeTruthy();
    await waitFor(() => expect(servers).toHaveLength(1));
    expect(discoverCalls).toBe(1);
    expect(postSpy).toHaveBeenCalledTimes(3);
  });

  it("M2-R2: Create form clears header draft on URL change and Edit rejects old mask on recreated same-name row", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(okResp({ ok: true, tools: [], resources: [], resourceTemplates: [], latencyMs: 5 }) as never);
    const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(okResp(makeDetail()) as never);

    const { unmount } = await renderInRouter("/ai/mcp/new", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/new": () => <MCPServerForm onSaved={() => {}} onCancel={() => {}} />,
    });

    fireEvent.change(screen.getByLabelText(/^Name/i), { target: { value: "Docs" } });
    fireEvent.change(screen.getByLabelText(/^Server URL/i), { target: { value: "https://a.example/mcp" } });
    fireEvent.click(screen.getByRole("button", { name: /Add header/i }));
    fireEvent.change(screen.getByPlaceholderText(/Header name/i), { target: { value: "Authorization" } });
    fireEvent.change(screen.getByPlaceholderText("Header value"), { target: { value: "Bearer secret-a" } });

    fireEvent.change(screen.getByLabelText(/^Server URL/i), { target: { value: "https://b.example/mcp" } });
    expect((screen.getByPlaceholderText("Header value") as HTMLInputElement).value).toBe("");
    expect((screen.getByRole("button", { name: /Test connection/i }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /Add server/i }) as HTMLButtonElement).disabled).toBe(true);
    expect(postSpy).not.toHaveBeenCalled();

    unmount();

    const saved = makeDetail({
      url: "https://a.example/mcp",
      headers: { Authorization: "Bea****1234" },
    });
    await renderInRouter("/ai/mcp/mcp_kb/edit", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID/edit": () => <MCPServerForm server={saved} onSaved={() => {}} onCancel={() => {}} />,
    });

    fireEvent.change(screen.getByLabelText(/^Server URL/i), { target: { value: "https://b.example/mcp" } });
    fireEvent.click(screen.getByRole("button", { name: /Remove header/i }));
    fireEvent.click(screen.getByRole("button", { name: /Add header/i }));
    fireEvent.change(screen.getByPlaceholderText(/Header name/i), { target: { value: "authorization" } });
    fireEvent.change(screen.getByPlaceholderText("Header value"), { target: { value: "Bea****1234" } });

    expect((screen.getByRole("button", { name: /Test connection/i }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /Save server/i }) as HTMLButtonElement).disabled).toBe(true);
    expect(postSpy).not.toHaveBeenCalled();
    expect(putSpy).not.toHaveBeenCalled();
  });

  it("M2-R3: Create form filled header-first binds to URL A and clears header when changed to URL B", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue(
      okResp({ ok: true, tools: [], resources: [], resourceTemplates: [], latencyMs: 5 }) as never,
    );

    await renderInRouter("/ai/mcp/new", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/new": () => <MCPServerForm onSaved={() => {}} onCancel={() => {}} />,
    });

    fireEvent.change(screen.getByLabelText(/^Name/i), { target: { value: "Docs" } });
    fireEvent.click(screen.getByRole("button", { name: /Add header/i }));
    fireEvent.change(screen.getByPlaceholderText(/Header name/i), { target: { value: "Authorization" } });
    fireEvent.change(screen.getByPlaceholderText("Header value"), { target: { value: "Bearer secret-a" } });

    fireEvent.change(screen.getByLabelText(/^Server URL/i), { target: { value: "https://a.example/mcp" } });
    expect((screen.getByPlaceholderText("Header value") as HTMLInputElement).value).toBe("Bearer secret-a");
    fireEvent.click(screen.getByRole("button", { name: /Test connection/i }));
    await waitFor(() => expect(postSpy).toHaveBeenCalledTimes(1));

    fireEvent.change(screen.getByLabelText(/^Server URL/i), { target: { value: "https://b.example/mcp" } });
    expect((screen.getByPlaceholderText("Header value") as HTMLInputElement).value).toBe("");
    expect((screen.getByRole("button", { name: /Test connection/i }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /Add server/i }) as HTMLButtonElement).disabled).toBe(true);
    expect(postSpy).toHaveBeenCalledTimes(1);
  });

  it("M4-R2: Cross-navigation Undo on server detail reads latest QueryClient cache and preserves subsequent disable", async () => {
    let currentDetail = makeDetail({
      mode: "on_demand",
      toolModes: { orphan: "disabled" },
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers/{id}") return okResp(currentDetail);
      return okResp({ items: [currentDetail] });
    }) as never);

    const putBodies: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init: { body: { toolModes?: Record<string, string> } }) => {
      putBodies.push(init.body);
      if (init.body.toolModes) {
        currentDetail = { ...currentDetail, toolModes: { ...init.body.toolModes } };
      }
      return okResp(currentDetail);
    }) as never);

    const { router } = await renderInRouter("/ai/mcp/mcp_kb/tools", {
      "/ai/mcp": () => <div>List page</div>,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/tools": () => <MCPServerToolsPanel serverID="mcp_kb" />,
      "/ai/mcp/$serverID/resources": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    }, { includeToaster: true });

    expect(await screen.findByText("kb_search")).toBeTruthy();
    const kbTrigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="kb_search"]')!;
    fireEvent.pointerDown(kbTrigger);
    const kbItems = await screen.findAllByRole("menuitemradio");
    fireEvent.click(kbItems[1]);
    await waitFor(() => expect(putBodies).toHaveLength(1));

    await router.navigate({ to: "/ai/mcp" });
    expect(await screen.findByText("List page")).toBeTruthy();

    await router.navigate({ to: "/ai/mcp/$serverID/tools", params: { serverID: "mcp_kb" } });
    expect(await screen.findByText("doc_write")).toBeTruthy();
    const docTrigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="doc_write"]')!;
    fireEvent.pointerDown(docTrigger);
    const docItems = await screen.findAllByRole("menuitemradio");
    fireEvent.click(docItems[3]);
    await waitFor(() => expect(putBodies).toHaveLength(2));
    expect(putBodies[1]).toEqual({
      toolModes: { orphan: "disabled", kb_search: "enabled", doc_write: "disabled" },
    });

    const kbToast = await screen.findByText('Updated availability for "kb_search".');
    const kbToastContainer = kbToast.closest("[data-sonner-toast]") as HTMLElement;
    fireEvent.click(within(kbToastContainer).getByRole("button", { name: "Undo" }));

    await waitFor(() => expect(putBodies).toHaveLength(3));
    expect(putBodies[2]).toEqual({
      toolModes: { orphan: "disabled", doc_write: "disabled" },
    });
  });

  it("M9-R2: Renaming a failed slug in JSON import clears stale failure and navigates back to /ai/mcp on clean import", async () => {
    vi.spyOn(client, "GET").mockResolvedValue(okResp({ items: [] }) as never);
    vi.spyOn(client, "POST").mockImplementation((async (_path: string, init: { body: { slug: string; name: string; url: string } }) => {
      if (init.body.slug === "docs") {
        return errResp(409, "mcp.slug_exists", "Slug already exists");
      }
      return okResp(makeDetail({ id: "mcp_fixed", slug: init.body.slug, name: init.body.name, url: init.body.url }), 201);
    }) as never);

    const { router } = await renderInRouter("/ai/mcp/import", {
      "/ai/mcp": () => <div>MCP list target</div>,
      "/ai/mcp/import": () => <MCPImportPage />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
    });

    const textarea = await screen.findByLabelText(/Configuration JSON/i);
    fireEvent.change(textarea, {
      target: {
        value: JSON.stringify({ mcpServers: { docs: { url: "https://docs.example/mcp" } } }),
      },
    });
    fireEvent.click(screen.getByRole("button", { name: /Import \(1\)/i }));
    expect(await screen.findByText("Slug already exists")).toBeTruthy();

    fireEvent.change(textarea, {
      target: {
        value: JSON.stringify({ mcpServers: { fixed: { url: "https://docs.example/mcp" } } }),
      },
    });
    fireEvent.click(screen.getByRole("button", { name: /Import \(1\)/i }));

    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/mcp"));
    expect(await screen.findByText("MCP list target")).toBeTruthy();
  });

  it("Detail overview shows prototype header, omits long descriptions/inputSchema, truncates 7867-char JWT mask, and links to tools/resources subpages", async () => {
    chooseLocale("zh-Hans");
    const longFeishuJWTMask = `eyJh${"*".repeat(7859)}9c1f`;
    const longDocDesc = `创建飞书云文档的详细说明。${"长段落内容".repeat(300)}`;
    const tools = Array.from({ length: 12 }, (_, idx) => ({
      name: idx === 11 ? "create_doc" : `tool_${idx + 1}`,
      title: idx === 11 ? "创建文档" : undefined,
      description: idx === 11 ? longDocDesc : `Tool ${idx + 1} description`,
      effectiveMode: "on_demand" as const,
      readOnlyHint: idx === 0,
      inputSchema: { type: "object", properties: { title: { type: "string" } } },
    }));
    const detail = makeDetail({
      name: "飞书云文档",
      slug: "feishu",
      url: "https://mcp.feishu.cn/mcp",
      headers: { "X-Lark-MCP-UAT": longFeishuJWTMask },
      toolModes: { create_doc: "enabled" },
      tools,
    });

    vi.spyOn(client, "GET").mockResolvedValue(okResp(detail) as never);

    const { router } = await renderInRouter("/ai/mcp/mcp_kb", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <MCPServerDetailPanel serverID="mcp_kb" />,
      "/ai/mcp/$serverID/tools": () => (
        <MCPServerToolsPanel
          serverID="mcp_kb"
          initialTool={new URLSearchParams(router.state.location.searchStr).get("tool") ?? undefined}
        />
      ),
      "/ai/mcp/$serverID/resources": () => <MCPServerResourcesPanel serverID="mcp_kb" />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    });

    const header = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-mcp-server-header]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(header).getByText("飞书云文档")).toBeTruthy();
    expect(within(header).getByText("feishu")).toBeTruthy();
    expect(within(header).getByRole("button", { name: "立即同步" })).toBeTruthy();
    expect(within(header).getByRole("link", { name: "编辑" })).toBeTruthy();
    expect(within(header).getByRole("button", { name: "删除" })).toBeTruthy();

    const modeGroup = within(header).getByRole("radiogroup", { name: "默认范围" });
    expect(within(modeGroup).getAllByRole("radio").map((r) => r.textContent)).toEqual([
      "关闭",
      "开启",
      "按需",
    ]);

    const summaryRows = document.querySelectorAll<HTMLElement>("[data-mcp-tool-summary-row]");
    expect(summaryRows).toHaveLength(10);
    expect(summaryRows[0].dataset.mcpToolSummaryRow).toBe("create_doc");
    expect(screen.queryByText(longDocDesc)).toBeNull();
    expect(screen.queryByText("inputSchema")).toBeNull();
    expect(screen.queryByText(/由服务器声明/)).toBeNull();
    expect(screen.getByRole("link", { name: "查看全部 12 个工具 →" })).toBeTruthy();

    const maskedDisplay = document.querySelector<HTMLElement>("[data-masked-header-display]")!;
    expect(maskedDisplay.textContent).toBe("eyJh••••9c1f");
    expect(maskedDisplay.textContent!.length).toBeLessThanOrEqual(20);
    expect(document.body.textContent).not.toContain(longFeishuJWTMask);

    fireEvent.click(within(summaryRows[0]).getByRole("link", { name: "create_doc" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/mcp/mcp_kb/tools"));

    const expanded = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-mcp-tool-details="create_doc"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(expanded).getByText("mcp.feishu.create_doc")).toBeTruthy();
    expect(within(expanded).getByText(longDocDesc)).toBeTruthy();
    expect(within(expanded).getByText("inputSchema")).toBeTruthy();
    expect(screen.queryByText(/由服务器声明/)).toBeNull();

    const tabs = document.querySelector<HTMLElement>("[data-mcp-detail-tabs]")!;
    fireEvent.click(within(tabs).getByRole("link", { name: /资源/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/mcp/mcp_kb/resources"));
    expect(await screen.findByText("资源与模板")).toBeTruthy();
  });

  it("Edit form shortens 7867-char Feishu JWT mask for display while submitting original savedMask and keeping URL-change guard", async () => {
    const longFeishuJWTMask = `eyJh${"*".repeat(7859)}9c1f`;
    const existing = makeDetail({
      name: "Feishu Docs",
      url: "https://mcp.feishu.cn/mcp",
      headers: { "X-Lark-MCP-UAT": longFeishuJWTMask },
    });

    const putBodies: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init: { body: Record<string, unknown> }) => {
      putBodies.push(init.body);
      return okResp(existing);
    }) as never);
    vi.spyOn(client, "POST").mockResolvedValue(okResp(existing) as never);

    await renderInRouter("/ai/mcp/mcp_kb/edit", {
      "/ai/mcp/mcp_kb/edit": () => (
        <MCPServerForm server={existing} onCancel={() => {}} onSaved={() => {}} />
      ),
      "/ai/mcp/$serverID": () => <div />,
    });

    const maskedDisplay = document.querySelector<HTMLElement>("[data-masked-header-display]")!;
    expect(maskedDisplay.textContent).toBe("eyJh••••9c1f");
    expect(maskedDisplay.textContent!.length).toBeLessThanOrEqual(20);
    expect(document.body.textContent).not.toContain(longFeishuJWTMask);

    fireEvent.click(screen.getByRole("button", { name: /Add header/i }));
    const nameInputs = screen.getAllByPlaceholderText(/Header name/i);
    fireEvent.change(nameInputs[1], { target: { value: "X-Region" } });
    fireEvent.change(screen.getByPlaceholderText("Header value"), { target: { value: "cn" } });
    fireEvent.click(screen.getByRole("button", { name: /Save server/i }));

    await waitFor(() => expect(putBodies).toHaveLength(1));
    expect(putBodies[0]).toEqual({
      headers: {
        "X-Lark-MCP-UAT": longFeishuJWTMask,
        "X-Region": "cn",
      },
    });

    fireEvent.change(screen.getByLabelText(/Server URL/i), {
      target: { value: "https://other.feishu.cn/mcp" },
    });
    const saveBtn = screen.getByRole("button", { name: /Save server/i }) as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(true);

    const uatInput = screen.getByLabelText(/X-Lark-MCP-UAT Header value/i) as HTMLInputElement;
    fireEvent.change(uatInput, { target: { value: longFeishuJWTMask } });
    expect(saveBtn.disabled).toBe(true);
  });

  it("saving an override on another tool does not re-expand or scroll back to initialTool", async () => {
    let currentDetail = makeDetail({
      mode: "on_demand",
      toolModes: {},
      tools: [
        { name: "kb_search", title: "Search KB", description: "Search docs", effectiveMode: "on_demand", readOnlyHint: true },
        { name: "doc_write", title: "Write Doc", description: "Write docs", effectiveMode: "on_demand" },
      ],
    });

    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/mcp-servers/{id}") return okResp(currentDetail);
      return okResp({ items: [currentDetail] });
    }) as never);

    vi.spyOn(client, "PUT").mockImplementation((async (_path: string, init: { body: { toolModes?: Record<string, "disabled" | "enabled" | "on_demand"> } }) => {
      const nextModes = init.body.toolModes ?? (currentDetail.toolModes as Record<string, "disabled" | "enabled" | "on_demand">);
      currentDetail = {
        ...currentDetail,
        toolModes: { ...nextModes },
        tools: currentDetail.tools.map((tool) => ({
          ...tool,
          overrideMode: nextModes[tool.name],
        })),
      };
      return okResp(currentDetail);
    }) as never);

    const scrollSpy = vi.fn();
    HTMLElement.prototype.scrollIntoView = scrollSpy;

    await renderInRouter("/ai/mcp/mcp_kb/tools", {
      "/ai/mcp": () => <div />,
      "/ai/mcp/$serverID": () => <div />,
      "/ai/mcp/$serverID/tools": () => <MCPServerToolsPanel serverID="mcp_kb" initialTool="kb_search" />,
      "/ai/mcp/$serverID/resources": () => <div />,
      "/ai/mcp/$serverID/edit": () => <div />,
      "/bots/$botID/mcp": () => <div />,
      "/automations/$automationID": () => <div />,
    });

    const kbRow = await waitFor(() => {
      const el = document.querySelector<HTMLElement>('[data-mcp-tool-row="kb_search"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(within(kbRow).getByText("mcp.kb.kb_search")).toBeTruthy();
    expect(scrollSpy).toHaveBeenCalledTimes(1);

    const kbToggle = kbRow.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    fireEvent.click(kbToggle);
    expect(kbToggle.getAttribute("aria-expanded")).toBe("false");
    expect(within(kbRow).queryByText("mcp.kb.kb_search")).toBeNull();

    const docTrigger = document.querySelector<HTMLButtonElement>('[data-tool-scope-trigger="doc_write"]')!;
    fireEvent.pointerDown(docTrigger);
    const items = await screen.findAllByRole("menuitemradio");
    fireEvent.click(items[1]);

    await waitFor(() => expect(currentDetail.toolModes.doc_write).toBe("enabled"));
    expect(kbToggle.getAttribute("aria-expanded")).toBe("false");
    expect(within(kbRow).queryByText("mcp.kb.kb_search")).toBeNull();
    expect(scrollSpy).toHaveBeenCalledTimes(1);
  });
});
